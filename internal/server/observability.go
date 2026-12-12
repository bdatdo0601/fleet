package server

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/obsplugin"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
)

type observabilityDashboardLink struct {
	Slug  string `json:"slug"`
	Title string `json:"title"`
	Path  string `json:"path"`
	URL   string `json:"url,omitempty"`
}

type observabilityStatusResponse struct {
	Installed        bool                         `json:"installed"`
	Running          bool                         `json:"running"`
	URL              string                       `json:"url,omitempty"`
	Domain           string                       `json:"domain,omitempty"`
	VMOK             bool                         `json:"vm_ok"`
	VLOK             bool                         `json:"vl_ok"`
	PersesRunning    bool                         `json:"perses_running"`
	IdleTimeout      string                       `json:"idle_timeout,omitempty"`
	LastActivity     string                       `json:"last_activity,omitempty"`
	Dashboards       []observabilityDashboardLink `json:"dashboards,omitempty"`
	PluginDashboards []string                     `json:"plugin_dashboards,omitempty"`
	TailedLogs       []string                     `json:"tailed_logs,omitempty"`
	ScrapedPlugins   []string                     `json:"scraped_plugins,omitempty"`
	SpoolPath        string                       `json:"spool_path,omitempty"`
	SpoolBytes       int64                        `json:"spool_bytes"`
	SpoolFiles       int                          `json:"spool_files"`
	Error            string                       `json:"error,omitempty"`
}

func registerObservabilityRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/telemetry/observability/status", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, buildObservabilityStatus(r.Context(), fleet))
		return nil
	}))

	mux.HandleFunc("POST /v1/telemetry/observability/perses/stop", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if fleet == nil {
			return &core.FleetError{Msg: "fleet unavailable", Status: http.StatusServiceUnavailable}
		}
		upstream, ok := plugins.ResolveObservabilityEndpoints(fleet.Root)
		if !ok {
			return &core.FleetError{Msg: "observability plugin is not installed", Status: http.StatusNotFound}
		}
		reqCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, upstream+"/internal/perses/stop", nil)
		if err != nil {
			return err
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return &core.FleetError{Msg: "observability runtime unreachable: " + err.Error(), Status: http.StatusBadGateway}
		}
		defer func() { _ = resp.Body.Close() }()
		var payload map[string]any
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&payload); err != nil {
			payload = map[string]any{"ok": resp.StatusCode < 300}
		}
		writeJSON(w, resp.StatusCode, payload)
		return nil
	}))
}

func wrapServerWithObservability(fleet *core.Fleet, next http.Handler) http.Handler {
	if fleet == nil || strings.TrimSpace(fleet.Root) == "" {
		return next
	}
	return observability.WrapHTTPHandler("serve", func(r *http.Request) (string, string) {
		return "serve", observability.SubdomainFromHost(r.Host)
	}, observability.DefaultHose(fleet.Root), next)
}

func buildObservabilityStatus(ctx context.Context, fleet *core.Fleet) observabilityStatusResponse {
	var stateDir, domain string
	if fleet != nil {
		stateDir = fleet.Root
		if tlsCfg, err := fleet.TLSConfig(); err == nil && tlsCfg != nil {
			domain = strings.ToLower(strings.TrimSpace(tlsCfg.Domain))
		}
	}
	spool := observability.InspectSpool(stateDir)
	resp := observabilityStatusResponse{
		Domain:     domain,
		SpoolPath:  spool.Path,
		SpoolBytes: spool.SizeBytes,
		SpoolFiles: spool.FileCount,
	}
	if stateDir == "" {
		return resp
	}
	inst, err := plugins.LoadOne(stateDir, plugins.ObservabilityPluginName)
	if err != nil {
		return resp
	}
	resp.Installed = true

	sub := plugins.ObservabilityPluginName
	if inst.Manifest.Edge != nil && strings.TrimSpace(inst.Manifest.Edge.Subdomain) != "" {
		sub = strings.ToLower(strings.TrimSpace(inst.Manifest.Edge.Subdomain))
	}
	upstream := "http://127.0.0.1:18429"
	if inst.Manifest.Service != nil && strings.TrimSpace(inst.Manifest.Service.Upstream) != "" {
		upstream = strings.TrimRight(strings.TrimSpace(inst.Manifest.Service.Upstream), "/")
	}
	if domain != "" {
		resp.URL = "https://" + sub + "." + domain
	} else {
		resp.URL = upstream
	}

	probeHealthz(ctx, upstream, &resp)
	return resp
}

type pluginHealthzPayload struct {
	OK               bool                      `json:"ok"`
	VMOK             bool                      `json:"vm_ok"`
	VLOK             bool                      `json:"vl_ok"`
	PersesRunning    bool                      `json:"perses_running"`
	IdleTimeout      string                    `json:"idle_timeout"`
	LastActivity     string                    `json:"last_activity"`
	Dashboards       []obsplugin.DashboardMeta `json:"dashboards"`
	PluginDashboards []string                  `json:"plugin_dashboards"`
	TailedLogs       []string                  `json:"tailed_logs"`
	ScrapedPlugins   []string                  `json:"scraped_plugins"`
}

func probeHealthz(ctx context.Context, upstream string, out *observabilityStatusResponse) {
	reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, upstream+"/healthz", nil)
	if err != nil {
		out.Error = err.Error()
		return
	}
	httpResp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		out.Error = err.Error()
		return
	}
	defer func() { _ = httpResp.Body.Close() }()

	var hp pluginHealthzPayload
	if decErr := json.NewDecoder(io.LimitReader(httpResp.Body, 1<<20)).Decode(&hp); decErr != nil {
		out.Error = decErr.Error()
		return
	}
	out.Running = hp.OK || httpResp.StatusCode == http.StatusOK
	out.VMOK = hp.VMOK
	out.VLOK = hp.VLOK
	out.PersesRunning = hp.PersesRunning
	out.IdleTimeout = cmp.Or(hp.IdleTimeout, "10m")
	out.LastActivity = hp.LastActivity
	out.PluginDashboards = hp.PluginDashboards
	out.TailedLogs = hp.TailedLogs
	out.ScrapedPlugins = hp.ScrapedPlugins

	dashes := hp.Dashboards
	if len(dashes) == 0 {
		dashes = obsplugin.DefaultDashboards()
	}
	out.Dashboards = make([]observabilityDashboardLink, 0, len(dashes))
	for _, d := range dashes {
		link := observabilityDashboardLink{Slug: d.Slug, Title: d.Title, Path: d.Path}
		if out.URL != "" {
			link.URL = strings.TrimRight(out.URL, "/") + d.Path
		}
		out.Dashboards = append(out.Dashboards, link)
	}
}
