package obsplugin

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/plugins"
)

const scraperTickInterval = 5 * time.Second

type scrapeTarget struct {
	name     string
	url      string
	interval time.Duration
}

// PluginScraper pulls Prometheus /metrics endpoints exposed by installed plugins into VictoriaMetrics.
type PluginScraper struct {
	stateDir  string
	vmBaseURL string
	client    *http.Client
	nowFn     func() time.Time

	mu          sync.Mutex
	lastScraped map[string]time.Time
	active      []string
}

// NewPluginScraper creates a dynamic Prometheus scraper for plugins declaring observability.metrics_path.
func NewPluginScraper(stateDir, vmBaseURL string) *PluginScraper {
	return &PluginScraper{
		stateDir:    strings.TrimSpace(stateDir),
		vmBaseURL:   strings.TrimRight(strings.TrimSpace(vmBaseURL), "/"),
		client:      &http.Client{Timeout: 4 * time.Second},
		nowFn:       func() time.Time { return time.Now().UTC() },
		lastScraped: map[string]time.Time{},
	}
}

// Run scrapes eligible plugin metric endpoints on schedule until ctx is canceled.
func (s *PluginScraper) Run(ctx context.Context) {
	s.ScrapeDue(ctx, true)
	ticker := time.NewTicker(scraperTickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.ScrapeDue(ctx, false)
		}
	}
}

// ScrapedPlugins returns the sorted names of plugins with active scrape endpoints.
func (s *PluginScraper) ScrapedPlugins() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.active...)
}

// ScrapeDue checks installed plugin manifests and scrapes endpoints whose interval has elapsed (or all when force is true).
func (s *PluginScraper) ScrapeDue(ctx context.Context, force bool) {
	if s == nil || s.stateDir == "" || s.vmBaseURL == "" {
		return
	}
	list, err := plugins.LoadAll(s.stateDir)
	if err != nil {
		return
	}
	targets := make([]scrapeTarget, 0)
	names := make([]string, 0)
	for _, p := range list {
		if p.Manifest.Name == plugins.ObservabilityPluginName || p.Manifest.Observability == nil || p.Manifest.Service == nil {
			continue
		}
		mp := strings.TrimSpace(p.Manifest.Observability.MetricsPath)
		up := strings.TrimRight(strings.TrimSpace(p.Manifest.Service.Upstream), "/")
		if mp == "" || up == "" {
			continue
		}
		if !strings.HasPrefix(mp, "/") {
			mp = "/" + mp
		}
		names = append(names, p.Manifest.Name)
		targets = append(targets, scrapeTarget{
			name:     p.Manifest.Name,
			url:      up + mp,
			interval: plugins.ParseScrapeInterval(p.Manifest.Observability),
		})
	}
	slices.Sort(names)
	now := s.nowFn()
	due := make([]scrapeTarget, 0, len(targets))
	s.mu.Lock()
	s.active = names
	for _, tgt := range targets {
		prev, ok := s.lastScraped[tgt.name]
		if force || !ok || now.Sub(prev) >= tgt.interval {
			s.lastScraped[tgt.name] = now
			due = append(due, tgt)
		}
	}
	s.mu.Unlock()

	for _, tgt := range due {
		s.scrapeTarget(ctx, tgt)
	}
}

func (s *PluginScraper) scrapeTarget(ctx context.Context, tgt scrapeTarget) {
	reqCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, tgt.url, nil)
	if err != nil {
		return
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	_ = resp.Body.Close()
	if readErr != nil || resp.StatusCode < 200 || resp.StatusCode >= 300 || len(body) == 0 {
		return
	}
	importURL := s.vmBaseURL + "/api/v1/import/prometheus?extra_label=" + url.QueryEscape("plugin="+tgt.name)
	postReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, importURL, bytes.NewReader(body))
	if err != nil {
		return
	}
	postReq.Header.Set("Content-Type", "text/plain; charset=utf-8")
	postResp, err := s.client.Do(postReq)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, postResp.Body)
	_ = postResp.Body.Close()
}
