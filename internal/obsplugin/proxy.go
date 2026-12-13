package obsplugin

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
)

// ProxyOpts configures the unified HTTP reverse proxy and MCP router.
type ProxyOpts struct {
	VMBaseURL        string
	VLBaseURL        string
	PersesBaseURL    string
	Perses           *PersesManager
	Tailer           *LogTailer
	Scraper          *PluginScraper
	PluginDashboards []string
}

type healthSnapshot struct {
	OK               bool            `json:"ok"`
	VMOK             bool            `json:"vm_ok"`
	VLOK             bool            `json:"vl_ok"`
	PersesRunning    bool            `json:"perses_running"`
	IdleTimeout      string          `json:"idle_timeout"`
	LastActivity     string          `json:"last_activity,omitempty"`
	Dashboards       []DashboardMeta `json:"dashboards"`
	PluginDashboards []string        `json:"plugin_dashboards,omitempty"`
	TailedLogs       []string        `json:"tailed_logs,omitempty"`
	ScrapedPlugins   []string        `json:"scraped_plugins,omitempty"`
}

func newSimpleReverseProxy(rawBase string) (*httputil.ReverseProxy, error) {
	u, err := url.Parse(strings.TrimRight(rawBase, "/"))
	if err != nil {
		return nil, fmt.Errorf("invalid proxy upstream %q: %w", rawBase, err)
	}
	return &httputil.ReverseProxy{
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(u)
		},
	}, nil
}

func probeBackendOK(client *http.Client, urlStr string) bool {
	if strings.TrimSpace(urlStr) == "" {
		return false
	}
	resp, err := client.Get(urlStr)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 400
}

func collectHealthSnapshot(opts ProxyOpts, client *http.Client) healthSnapshot {
	vmOK := probeBackendOK(client, strings.TrimRight(opts.VMBaseURL, "/")+"/health")
	vlOK := probeBackendOK(client, strings.TrimRight(opts.VLBaseURL, "/")+"/health")
	pStat := PersesStatus{IdleTimeout: defaultPersesIdleTimeout.String()}
	if opts.Perses != nil {
		pStat = opts.Perses.Status()
	}
	var tailed []string
	if opts.Tailer != nil {
		tailed = opts.Tailer.Targets()
	}
	var scraped []string
	if opts.Scraper != nil {
		scraped = opts.Scraper.ScrapedPlugins()
	}
	return healthSnapshot{
		OK:               vmOK && vlOK,
		VMOK:             vmOK,
		VLOK:             vlOK,
		PersesRunning:    pStat.Running,
		IdleTimeout:      pStat.IdleTimeout,
		LastActivity:     pStat.LastActivity,
		Dashboards:       DefaultDashboards(),
		PluginDashboards: opts.PluginDashboards,
		TailedLogs:       tailed,
		ScrapedPlugins:   scraped,
	}
}

// NewProxyHandler returns the multiplexed HTTP handler for VictoriaMetrics, VictoriaLogs, MCP, and scale-to-zero Perses.
func NewProxyHandler(opts ProxyOpts) (http.Handler, error) {
	vmProxy, err := newSimpleReverseProxy(opts.VMBaseURL)
	if err != nil {
		return nil, err
	}
	vlProxy, err := newSimpleReverseProxy(opts.VLBaseURL)
	if err != nil {
		return nil, err
	}
	persesProxy, err := newSimpleReverseProxy(opts.PersesBaseURL)
	if err != nil {
		return nil, err
	}

	probeClient := &http.Client{Timeout: 1200 * time.Millisecond}
	mcpHandler := NewMCPHandler(opts, probeClient)

	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == "/healthz":
			snap := collectHealthSnapshot(opts, probeClient)
			status := http.StatusOK
			if !snap.OK {
				status = http.StatusServiceUnavailable
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(snap)
			return

		case path == "/mcp":
			mcpHandler.ServeHTTP(w, r)
			return

		case path == "/api/v1/import/prometheus",
			path == "/api/v1/query",
			path == "/api/v1/query_range",
			path == "/api/v1/series",
			strings.HasPrefix(path, "/api/v1/label/"),
			strings.HasPrefix(path, "/api/v1/labels"):
			vmProxy.ServeHTTP(w, r)
			return

		case path == "/insert/jsonline",
			strings.HasPrefix(path, "/select/logsql/"):
			vlProxy.ServeHTTP(w, r)
			return

		case path == "/internal/perses/stop" && r.Method == http.MethodPost:
			stopped := opts.Perses != nil && opts.Perses.Stop()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "stopped": stopped})
			return
		}

		if opts.Perses == nil {
			http.Error(w, "perses supervisor unavailable", http.StatusServiceUnavailable)
			return
		}
		if err := opts.Perses.EnsureRunning(r.Context()); err != nil {
			http.Error(w, cmp.Or(err.Error(), "perses failed to start"), http.StatusBadGateway)
			return
		}
		opts.Perses.Touch()
		persesProxy.ServeHTTP(w, r)
	})
	return auth.WrapPluginAuthFromEnv(h, "/healthz", "/mcp")
}
