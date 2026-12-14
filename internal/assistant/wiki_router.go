package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

const (
	wikiRouteAutoApplyThreshold = 0.75
	wikiRouteReviewThreshold    = 0.45
	wikiQueryMultiLabelMinProb  = 0.30
)

// WikiRouteRequest specifies a knowledge item or capture to classify and optionally file into a federated wiki.
type WikiRouteRequest struct {
	Title        string   `json:"title"`
	Content      string   `json:"content"`
	Kind         string   `json:"kind,omitempty"`
	Source       string   `json:"source,omitempty"`
	Tags         []string `json:"tags,omitempty"`
	TargetWiki   string   `json:"target_wiki,omitempty"`
	TrustProfile string   `json:"trust_profile,omitempty"`
	Apply        bool     `json:"apply,omitempty"`
}

// WikiRouteResult describes the chosen wiki destination, calibrated confidence, and optional ingest outcome.
type WikiRouteResult struct {
	TargetWiki     string             `json:"target_wiki"`
	TargetName     string             `json:"target_name,omitempty"`
	Confidence     float64            `json:"confidence"`
	Probabilities  map[string]float64 `json:"probabilities,omitempty"`
	DecisionSource string             `json:"decision_source"` // "explicit" | "rule" | "jev" | "heuristic"
	Status         string             `json:"status"`          // "routed" | "ingested" | "needs_review" | "ignored"
	Path           string             `json:"path,omitempty"`
	Reason         string             `json:"reason,omitempty"`
}

func wikiToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec("wiki_search", "Search across all registered federated wikis (primary agent wiki plus plugin wikis such as personal notes) in parallel, gated by trust profile.", schemaObj(map[string]any{
			"query":         strProp("Search query terms"),
			"wikis":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Optional wiki IDs to filter (e.g. [\"agent\", \"personal\"])"},
			"trust_profile": strProp("Caller trust profile filter: personal (default) | work"),
			"limit":         intProp("Max hits per wiki (default 5, max 20)"),
		}, "query")),
		makeToolSpec("wiki_route", "Classify a note or capture via rules + Jev Decisions API to the right federated wiki (agent vs personal vs others) and optionally ingest it.", schemaObj(map[string]any{
			"title":         strProp("Note or capture title"),
			"content":       strProp("Note or capture body content"),
			"kind":          strProp("Optional kind hint (note | signal | reference)"),
			"source":        strProp("Optional event/origin source (e.g. bigboi.imessage.message, fleet.session)"),
			"tags":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"target_wiki":   strProp("Optional explicit wiki ID override"),
			"trust_profile": strProp("Caller trust profile filter: personal (default) | work"),
			"apply":         boolProp("When true and confidence >= 0.75, write/ingest into the winning wiki"),
		}, "content")),
	}
}

func isVaultOrWikiTool(name string) bool {
	return strings.HasPrefix(name, "vault_") || strings.HasPrefix(name, "wiki_")
}

func (e *Engine) dispatchWikiTool(ctx context.Context, name string, args map[string]any, tctx *toolExecContext) (any, error) {
	switch name {
	case "wiki_search":
		hits := e.SearchFederatedWikis(
			ctx,
			strArg(args, "query"),
			strSliceArg(args, "wikis"),
			strArg(args, "trust_profile"),
			intArg(args, "limit", 5),
		)
		return map[string]any{
			"hits":  hits,
			"wikis": e.RegisteredWikis(),
		}, nil
	case "wiki_route":
		return e.RouteWikiItem(ctx, WikiRouteRequest{
			Title:        strArg(args, "title"),
			Content:      strArg(args, "content"),
			Kind:         strArg(args, "kind"),
			Source:       strArg(args, "source"),
			Tags:         strSliceArg(args, "tags"),
			TargetWiki:   strArg(args, "target_wiki"),
			TrustProfile: strArg(args, "trust_profile"),
			Apply:        boolArg(args, "apply"),
		}, isUntrustedEventTurn(tctx))
	default:
		return nil, newErr("unknown wiki tool "+name, http.StatusBadRequest)
	}
}

// RouteWikiItem classifies a note/signal via Tier 0 rules + Jev Decisions API and optionally ingests it into the winning wiki.
func (e *Engine) RouteWikiItem(ctx context.Context, req WikiRouteRequest, untrusted bool) (WikiRouteResult, error) {
	if e == nil {
		return WikiRouteResult{}, errors.New("assistant engine is nil")
	}
	if strings.TrimSpace(req.Title) == "" && strings.TrimSpace(req.Content) == "" {
		return WikiRouteResult{}, newErr("title or content is required", http.StatusBadRequest)
	}

	eligible := EligibleWikisForProfile(e.RegisteredWikis(), req.TrustProfile)
	if len(eligible) == 0 {
		return WikiRouteResult{}, newErr("no eligible wikis registered", http.StatusBadRequest)
	}
	byID := make(map[string]FederatedWiki, len(eligible))
	for _, w := range eligible {
		byID[w.ID] = w
	}

	res, err := e.classifyWikiRoute(ctx, req, eligible, byID)
	if err != nil {
		return WikiRouteResult{}, err
	}
	if !req.Apply {
		return res, nil
	}
	return e.applyWikiRouteIngest(ctx, req, res, byID, untrusted)
}

func (e *Engine) classifyWikiRoute(
	ctx context.Context,
	req WikiRouteRequest,
	eligible []FederatedWiki,
	byID map[string]FederatedWiki,
) (WikiRouteResult, error) {
	if explicit := strings.ToLower(strings.TrimSpace(req.TargetWiki)); explicit != "" {
		wk, ok := byID[explicit]
		if !ok {
			return WikiRouteResult{}, newErr(fmt.Sprintf("target_wiki %q is not eligible or registered", req.TargetWiki), http.StatusBadRequest)
		}
		return WikiRouteResult{
			TargetWiki:     wk.ID,
			TargetName:     wk.Name,
			Confidence:     1.0,
			DecisionSource: "explicit",
			Status:         "routed",
		}, nil
	}
	if res, ok := classifyWikiBySourcePrefix(req.Source, byID); ok {
		return res, nil
	}
	return e.classifyWikiTargetWithJev(ctx, req, eligible, byID), nil
}

func classifyWikiBySourcePrefix(source string, byID map[string]FederatedWiki) (WikiRouteResult, bool) {
	src := strings.ToLower(strings.TrimSpace(source))
	if hasAnySourcePrefix(src, "bigboi.imessage.", "bigboi.signal.", "bigboi.gmessages.", "bigboi.doordash.", "bigboi.gsuite.") {
		if wk, ok := byID["personal"]; ok {
			return WikiRouteResult{
				TargetWiki:     wk.ID,
				TargetName:     wk.Name,
				Confidence:     0.98,
				DecisionSource: "rule",
				Status:         "routed",
				Reason:         "personal source prefix rule",
			}, true
		}
	}
	if hasAnySourcePrefix(src, "agent.", "fleet.") {
		if wk, ok := byID[primaryAgentWikiID]; ok {
			return WikiRouteResult{
				TargetWiki:     wk.ID,
				TargetName:     wk.Name,
				Confidence:     0.98,
				DecisionSource: "rule",
				Status:         "routed",
				Reason:         "fleet agent source prefix rule",
			}, true
		}
	}
	return WikiRouteResult{}, false
}

func (e *Engine) applyWikiRouteIngest(
	ctx context.Context,
	req WikiRouteRequest,
	res WikiRouteResult,
	byID map[string]FederatedWiki,
	untrusted bool,
) (WikiRouteResult, error) {
	if untrusted {
		res.Status = "needs_review"
		res.Reason = "untrusted turn requires review before writing to wiki"
		return res, nil
	}
	if res.TargetWiki == "ignore" || res.Confidence < wikiRouteReviewThreshold {
		res.Status = "ignored"
		return res, nil
	}
	if res.Confidence < wikiRouteAutoApplyThreshold {
		res.Status = "needs_review"
		res.Reason = "confidence below auto-ingest threshold"
		return res, nil
	}
	wk, ok := byID[res.TargetWiki]
	if !ok {
		res.Status = "needs_review"
		return res, nil
	}
	if wk.IsPrimary {
		return e.ingestIntoPrimaryWiki(req, res)
	}
	return e.ingestIntoRemoteWiki(ctx, wk, req, res)
}

func (e *Engine) ingestIntoPrimaryWiki(req WikiRouteRequest, res WikiRouteResult) (WikiRouteResult, error) {
	v, _, err := e.ResolveVault(PrimaryVaultName)
	if err != nil {
		return res, err
	}
	stem := sanitizeWikiCaptureSlug(cmp.Or(req.Title, "wiki-capture-"+time.Now().UTC().Format("20060102-150405")))
	relPath := "Inbox/" + stem + ".md"
	var body strings.Builder
	if req.Title != "" {
		fmt.Fprintf(&body, "# %s\n\n", strings.TrimSpace(req.Title))
	}
	body.WriteString(strings.TrimSpace(req.Content))
	body.WriteByte('\n')
	if _, err := v.WriteFile(relPath, body.String()); err != nil {
		return res, err
	}
	res.Status = "ingested"
	res.Path = relPath
	return res, nil
}

func (e *Engine) ingestIntoRemoteWiki(ctx context.Context, wk FederatedWiki, req WikiRouteRequest, res WikiRouteResult) (WikiRouteResult, error) {
	if strings.TrimSpace(wk.IngestURL) == "" {
		res.Status = "routed"
		res.Reason = "target wiki has no ingest_url configured"
		return res, nil
	}
	ingestPayload, err := json.Marshal(map[string]any{
		"title":   req.Title,
		"content": req.Content,
		"kind":    req.Kind,
		"source":  cmp.Or(req.Source, "fleet-wiki-router"),
		"tags":    req.Tags,
	})
	if err != nil {
		return res, err
	}
	ingCtx, cancel := context.WithTimeout(ctx, wikiHTTPDefaultTimeout)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(ingCtx, http.MethodPost, wk.IngestURL, bytes.NewReader(ingestPayload))
	if err != nil {
		return res, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := e.wikiHTTPClient().Do(httpReq)
	if err != nil {
		return res, err
	}
	defer func() { _ = resp.Body.Close() }()
	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return res, err
	}
	if resp.StatusCode >= 400 {
		return res, newErr(fmt.Sprintf("wiki %q ingest returned %d: %s", wk.ID, resp.StatusCode, strings.TrimSpace(string(rawResp))), http.StatusBadGateway)
	}
	var ingResp struct {
		Status string `json:"status"`
		Path   string `json:"path"`
	}
	_ = json.Unmarshal(rawResp, &ingResp)
	res.Status = "ingested"
	res.Path = ingResp.Path
	return res, nil
}

func (e *Engine) classifyWikiTargetWithJev(
	ctx context.Context,
	req WikiRouteRequest,
	eligible []FederatedWiki,
	byID map[string]FederatedWiki,
) WikiRouteResult {
	cfg := e.Config()
	if e.llm == nil || strings.TrimSpace(cfg.APIKey) == "" || strings.TrimSpace(cfg.Models.Decision) == "" {
		return fallbackWikiRouteHeuristic(req, eligible)
	}
	criteria := make(map[string]string, len(eligible)+1)
	for _, w := range eligible {
		criteria[w.ID] = w.Domain
	}
	criteria["ignore"] = "Spam, ephemeral noise, or content that should not be saved to any wiki"

	state := map[string]any{
		"title":   strings.TrimSpace(req.Title),
		"source":  strings.TrimSpace(req.Source),
		"kind":    strings.TrimSpace(req.Kind),
		"tags":    strings.Join(req.Tags, ", "),
		"excerpt": truncateText(strings.TrimSpace(req.Content), 1800),
	}
	answers, err := e.llm.DecideState(ctx, cfg, state, []DecisionQuestion{
		{
			ID:           "target_wiki",
			Type:         "choice",
			Instructions: "Select the single best wiki destination for storing this item based on each wiki's domain.",
			Criteria:     criteria,
		},
	})
	if err != nil {
		return fallbackWikiRouteHeuristic(req, eligible)
	}
	ans, ok := answers["target_wiki"]
	if !ok {
		return fallbackWikiRouteHeuristic(req, eligible)
	}
	choice := strings.ToLower(strings.TrimSpace(ans.Value))
	if choice == "" {
		return fallbackWikiRouteHeuristic(req, eligible)
	}
	conf := ans.Confidence
	if conf == 0 && len(ans.Probabilities) > 0 {
		conf = ans.Probabilities[choice]
	}
	name := ""
	if wk, found := byID[choice]; found {
		name = wk.Name
	}
	return WikiRouteResult{
		TargetWiki:     choice,
		TargetName:     name,
		Confidence:     conf,
		Probabilities:  ans.Probabilities,
		DecisionSource: "jev",
		Status:         "routed",
	}
}

func fallbackWikiRouteHeuristic(req WikiRouteRequest, eligible []FederatedWiki) WikiRouteResult {
	text := strings.ToLower(req.Title + " " + req.Content + " " + strings.Join(req.Tags, " "))
	best := eligible[0]
	bestScore := -1
	for _, w := range eligible {
		score := 0
		for word := range strings.FieldsSeq(strings.ToLower(w.Domain)) {
			clean := strings.Trim(word, ",.;:()")
			if len(clean) >= 4 && strings.Contains(text, clean) {
				score++
			}
		}
		if w.ID == "personal" && (strings.Contains(text, "friend") || strings.Contains(text, "dinner") || strings.Contains(text, "trip") || strings.Contains(text, "grocery")) {
			score += 3
		}
		if w.ID == primaryAgentWikiID && (strings.Contains(text, "kubernetes") || strings.Contains(text, "nebula") || strings.Contains(text, "runbook") || strings.Contains(text, "fleet")) {
			score += 3
		}
		if score > bestScore {
			bestScore = score
			best = w
		}
	}
	conf := 0.60
	if bestScore >= 2 {
		conf = 0.80
	}
	return WikiRouteResult{
		TargetWiki:     best.ID,
		TargetName:     best.Name,
		Confidence:     conf,
		DecisionSource: "heuristic",
		Status:         "routed",
	}
}

// SelectWikisForQuery uses multi-label Jev probabilities (>= 0.30) to prune federated query fan-out when >4 wikis exist.
func (e *Engine) SelectWikisForQuery(ctx context.Context, query string, eligible []FederatedWiki) []FederatedWiki {
	if len(eligible) <= 4 || e == nil || e.llm == nil {
		return eligible
	}
	cfg := e.Config()
	if strings.TrimSpace(cfg.APIKey) == "" || strings.TrimSpace(cfg.Models.Decision) == "" {
		return eligible
	}

	criteria := make(map[string]string, len(eligible))
	byID := make(map[string]FederatedWiki, len(eligible))
	for _, w := range eligible {
		criteria[w.ID] = w.Domain
		byID[w.ID] = w
	}
	answers, err := e.llm.DecideState(ctx, cfg, map[string]any{"query": query}, []DecisionQuestion{
		{
			ID:           "wikis",
			Type:         "choice",
			Instructions: "Score which wikis are relevant to answering this search query.",
			Criteria:     criteria,
		},
	})
	if err != nil {
		return eligible
	}
	ans, ok := answers["wikis"]
	if !ok || len(ans.Probabilities) == 0 {
		return eligible
	}
	var selected []FederatedWiki
	for id, prob := range ans.Probabilities {
		if prob >= wikiQueryMultiLabelMinProb {
			if wk, found := byID[strings.ToLower(strings.TrimSpace(id))]; found {
				selected = append(selected, wk)
			}
		}
	}
	if len(selected) == 0 {
		return eligible
	}
	sort.Slice(selected, func(i, j int) bool { return selected[i].ID < selected[j].ID })
	return selected
}

func hasAnySourcePrefix(src string, prefixes ...string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(src, p) {
			return true
		}
	}
	return false
}

func sanitizeWikiCaptureSlug(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		switch r {
		case '/', '\\', ':', '*', '?', '"', '<', '>', '|':
			b.WriteByte('-')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return "wiki-capture"
	}
	return out
}
