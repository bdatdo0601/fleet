package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	primaryAgentWikiID     = "agent"
	primaryAgentWikiName   = "Fleet Agent Wiki"
	primaryAgentWikiDomain = "Fleet ops, homelab, infrastructure, coding patterns, technical research, tool comparisons, and assistant runbooks."
	wikiHTTPDefaultTimeout = 3 * time.Second
)

// FederatedWiki describes one registered wiki (the primary agent wiki or a plugin-owned wiki).
type FederatedWiki struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	PluginName   string `json:"plugin_name,omitempty"`
	TrustProfile string `json:"trust_profile"`
	Domain       string `json:"domain"`
	SearchURL    string `json:"search_url,omitempty"`
	IndexURL     string `json:"index_url,omitempty"`
	IngestURL    string `json:"ingest_url,omitempty"`
	IsPrimary    bool   `json:"is_primary,omitempty"`
}

// FederatedWikiHit represents one search match returned by any federated wiki.
type FederatedWikiHit struct {
	WikiID   string  `json:"wiki_id"`
	WikiName string  `json:"wiki_name"`
	Path     string  `json:"path"`
	Heading  string  `json:"heading,omitempty"`
	Title    string  `json:"title,omitempty"`
	Snippet  string  `json:"snippet"`
	Score    float64 `json:"score"`
}

// RegisteredWikis returns the built-in primary agent wiki followed by any plugin-declared wikis.
func (e *Engine) RegisteredWikis() []FederatedWiki {
	out := []FederatedWiki{
		{
			ID:           primaryAgentWikiID,
			Name:         primaryAgentWikiName,
			TrustProfile: "shared",
			Domain:       primaryAgentWikiDomain,
			IsPrimary:    true,
		},
	}
	if e == nil {
		return out
	}
	snap := e.currentPluginSnapshot()
	seen := map[string]bool{primaryAgentWikiID: true}
	for _, mf := range snap.Plugins {
		if mf.Wiki == nil {
			continue
		}
		id := strings.ToLower(strings.TrimSpace(mf.Wiki.ID))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, FederatedWiki{
			ID:           id,
			Name:         cmp.Or(strings.TrimSpace(mf.Wiki.Name), mf.Name, id),
			PluginName:   mf.Name,
			TrustProfile: cmp.Or(strings.ToLower(strings.TrimSpace(mf.Wiki.TrustProfile)), "personal"),
			Domain:       strings.TrimSpace(mf.Wiki.Domain),
			SearchURL:    strings.TrimSpace(mf.Wiki.SearchURL),
			IndexURL:     strings.TrimSpace(mf.Wiki.IndexURL),
			IngestURL:    strings.TrimSpace(mf.Wiki.IngestURL),
		})
	}
	return out
}

// EligibleWikisForProfile filters wikis by caller trust profile ("work" excludes "personal" wikis).
func EligibleWikisForProfile(wikis []FederatedWiki, trustProfile string) []FederatedWiki {
	prof := strings.ToLower(strings.TrimSpace(trustProfile))
	out := make([]FederatedWiki, 0, len(wikis))
	for _, w := range wikis {
		wp := cmp.Or(strings.ToLower(strings.TrimSpace(w.TrustProfile)), "personal")
		if prof == "work" && wp == "personal" {
			continue
		}
		if prof == "personal" && wp == "work" {
			continue
		}
		out = append(out, w)
	}
	return out
}

func (e *Engine) wikiHTTPClient() *http.Client {
	return &http.Client{Timeout: wikiHTTPDefaultTimeout}
}

// SearchFederatedWikis fans out search queries concurrently across eligible wikis, failing open per wiki.
func (e *Engine) SearchFederatedWikis(
	ctx context.Context,
	query string,
	wikiIDs []string,
	trustProfile string,
	limitPerWiki int,
) []FederatedWikiHit {
	if e == nil || strings.TrimSpace(query) == "" {
		return nil
	}
	if limitPerWiki <= 0 {
		limitPerWiki = 5
	}
	if limitPerWiki > 20 {
		limitPerWiki = 20
	}

	eligible := EligibleWikisForProfile(e.RegisteredWikis(), trustProfile)
	if len(eligible) == 0 {
		return nil
	}

	targets := eligible
	if len(wikiIDs) > 0 {
		want := make(map[string]bool, len(wikiIDs))
		for _, id := range wikiIDs {
			if clean := strings.ToLower(strings.TrimSpace(id)); clean != "" {
				want[clean] = true
			}
		}
		var filtered []FederatedWiki
		for _, w := range eligible {
			if want[w.ID] {
				filtered = append(filtered, w)
			}
		}
		targets = filtered
	} else if len(eligible) > 4 {
		targets = e.SelectWikisForQuery(ctx, query, eligible)
	}

	if len(targets) == 0 {
		return nil
	}

	var (
		wg  sync.WaitGroup
		mu  sync.Mutex
		all []FederatedWikiHit
	)
	for _, wk := range targets {
		wg.Add(1)
		go func(wiki FederatedWiki) {
			defer wg.Done()
			hits := e.searchSingleFederatedWiki(ctx, wiki, query, limitPerWiki)
			if len(hits) == 0 {
				return
			}
			// Normalize scores within each wiki to [0..1] so different backends merge fairly.
			maxScore := 0.0
			for _, h := range hits {
				if h.Score > maxScore {
					maxScore = h.Score
				}
			}
			for i := range hits {
				if maxScore > 0 {
					hits[i].Score /= maxScore
				} else {
					hits[i].Score = 1.0 / float64(i+1)
				}
			}
			mu.Lock()
			all = append(all, hits...)
			mu.Unlock()
		}(wk)
	}
	wg.Wait()

	sort.SliceStable(all, func(i, j int) bool {
		if all[i].Score != all[j].Score {
			return all[i].Score > all[j].Score
		}
		if all[i].WikiID != all[j].WikiID {
			return all[i].WikiID < all[j].WikiID
		}
		return all[i].Path < all[j].Path
	})
	return all
}

func (e *Engine) searchSingleFederatedWiki(ctx context.Context, wiki FederatedWiki, query string, limit int) []FederatedWikiHit {
	if wiki.IsPrimary {
		rawHits, err := e.SearchVaultsWithOptions(ctx, PrimaryVaultName, query, limit, VaultSearchOptions{PathPrefix: "wiki"})
		if err != nil || len(rawHits) == 0 {
			return nil
		}
		out := make([]FederatedWikiHit, 0, len(rawHits))
		for _, h := range rawHits {
			if isWikiMetaFile(h.Path) {
				continue
			}
			out = append(out, FederatedWikiHit{
				WikiID:   wiki.ID,
				WikiName: wiki.Name,
				Path:     h.Path,
				Heading:  h.Heading,
				Title:    h.Title,
				Snippet:  h.Snippet,
				Score:    h.Score,
			})
		}
		return out
	}

	if strings.TrimSpace(wiki.SearchURL) == "" {
		return nil
	}
	body, err := json.Marshal(map[string]any{
		"query": query,
		"limit": limit,
	})
	if err != nil {
		return nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, wikiHTTPDefaultTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, wiki.SearchURL, bytes.NewReader(body))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := e.wikiHTTPClient().Do(req)
	if err != nil {
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 400 {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
	if err != nil {
		return nil
	}
	var payload struct {
		Hits []struct {
			Path    string  `json:"path"`
			Heading string  `json:"heading"`
			Title   string  `json:"title"`
			Snippet string  `json:"snippet"`
			Score   float64 `json:"score"`
		} `json:"hits"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil
	}
	out := make([]FederatedWikiHit, 0, len(payload.Hits))
	for _, h := range payload.Hits {
		if isWikiMetaFile(h.Path) {
			continue
		}
		out = append(out, FederatedWikiHit{
			WikiID:   wiki.ID,
			WikiName: wiki.Name,
			Path:     h.Path,
			Heading:  h.Heading,
			Title:    h.Title,
			Snippet:  h.Snippet,
			Score:    h.Score,
		})
	}
	return out
}
