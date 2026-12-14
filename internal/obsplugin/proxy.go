package obsplugin

import (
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
	VMBaseURL string
	VLBaseURL string
	Tailer    *LogTailer
	Scraper   *PluginScraper
}

type healthSnapshot struct {
	OK             bool     `json:"ok"`
	VMOK           bool     `json:"vm_ok"`
	VLOK           bool     `json:"vl_ok"`
	VMUIPath       string   `json:"vmui_path"`
	VLUIPath       string   `json:"vlui_path"`
	TailedLogs     []string `json:"tailed_logs,omitempty"`
	ScrapedPlugins []string `json:"scraped_plugins,omitempty"`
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
	var tailed []string
	if opts.Tailer != nil {
		tailed = opts.Tailer.Targets()
	}
	var scraped []string
	if opts.Scraper != nil {
		scraped = opts.Scraper.ScrapedPlugins()
	}
	return healthSnapshot{
		OK:             vmOK && vlOK,
		VMOK:           vmOK,
		VLOK:           vlOK,
		VMUIPath:       "/vmui/",
		VLUIPath:       "/select/vmui/",
		TailedLogs:     tailed,
		ScrapedPlugins: scraped,
	}
}

// NewProxyHandler returns the multiplexed HTTP handler for VictoriaMetrics, VictoriaLogs, VMUI explorers, and MCP.
func NewProxyHandler(opts ProxyOpts) (http.Handler, error) {
	vmProxy, err := newSimpleReverseProxy(opts.VMBaseURL)
	if err != nil {
		return nil, err
	}
	vlProxy, err := newSimpleReverseProxy(opts.VLBaseURL)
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

		case path == "/":
			http.Redirect(w, r, "/vmui/", http.StatusFound)
			return

		case path == "/vmui" || strings.HasPrefix(path, "/vmui/"),
			strings.HasPrefix(path, "/api/v1/"),
			strings.HasPrefix(path, "/prometheus/"),
			strings.HasPrefix(path, "/metrics-ql/"),
			path == "/flags":
			vmProxy.ServeHTTP(w, r)
			return

		case path == "/insert/jsonline",
			path == "/select/vmui" || strings.HasPrefix(path, "/select/"):
			vlProxy.ServeHTTP(w, r)
			return

		default:
			http.NotFound(w, r)
			return
		}
	})
	return auth.WrapPluginAuthFromEnv(h, "/healthz", "/mcp")
}
