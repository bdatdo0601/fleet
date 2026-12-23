package obsplugin

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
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

func isVMUIRequestPath(p string) bool {
	return p == "/vmui" || strings.HasPrefix(p, "/vmui/") || p == "/select/vmui" || strings.HasPrefix(p, "/select/vmui/")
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
		ModifyResponse: func(resp *http.Response) error {
			fleetDomain := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(os.Getenv("FLEET_DOMAIN"))), ".")
			if fleetDomain != "" && resp.Request != nil && isVMUIRequestPath(resp.Request.URL.Path) {
				resp.Header.Del("X-Frame-Options")
				resp.Header.Set("Content-Security-Policy", "frame-ancestors 'self' https://"+fleetDomain)
			}
			return nil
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

func isObsIngestPath(p string) bool {
	return p == "/insert/jsonline" || strings.HasPrefix(p, "/api/v1/import/")
}

func wrapObsACL(next http.Handler) (http.Handler, error) {
	required, pub, err := auth.LoadPluginAuthFromEnv()
	if err != nil {
		return nil, err
	}
	if !required {
		return next, nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		if isObsIngestPath(r.URL.Path) && auth.IsProxiedRequest(r) {
			http.Error(w, "forbidden: telemetry ingest is loopback-only", http.StatusForbidden)
			return
		}
		if auth.IsProxiedRequest(r) || strings.TrimSpace(r.Header.Get(auth.HeaderIdentity)) != "" {
			claims, present, vErr := auth.VerifyIdentityHeader(r, pub, time.Now().UTC())
			if !present || vErr != nil || claims.Device.Name == "" {
				http.Error(w, "unauthorized: valid X-Fleet-Identity required", http.StatusUnauthorized)
				return
			}
			if !strings.EqualFold(claims.Device.Group, "admin") &&
				!strings.EqualFold(claims.Device.Group, "lighthouse") &&
				!strings.EqualFold(claims.Device.Profile, "personal") {
				http.Error(w, "forbidden: personal or admin device required for observability", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	}), nil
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
	mcpClient := &http.Client{Timeout: 5 * time.Second}
	mcpHandler := NewMCPHandler(opts, mcpClient)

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
	aclWrapped, err := wrapObsACL(h)
	if err != nil {
		return nil, err
	}
	return auth.WrapPluginAuthFromEnv(aclWrapped, "/healthz", "/mcp")
}
