package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
)

type observabilityStatusResponse struct {
	Installed               bool     `json:"installed"`
	Running                 bool     `json:"running"`
	URL                     string   `json:"url,omitempty"`
	Domain                  string   `json:"domain,omitempty"`
	VMOK                    bool     `json:"vm_ok"`
	VLOK                    bool     `json:"vl_ok"`
	VMUIURL                 string   `json:"vmui_url,omitempty"`
	VLUIURL                 string   `json:"vlui_url,omitempty"`
	VMUIExternal            string   `json:"vmui_external_url,omitempty"`
	VLUIExternal            string   `json:"vlui_external_url,omitempty"`
	TailedLogs              []string `json:"tailed_logs,omitempty"`
	ScrapedPlugins          []string `json:"scraped_plugins,omitempty"`
	SpoolPath               string   `json:"spool_path,omitempty"`
	SpoolBytes              int64    `json:"spool_bytes"`
	SpoolFiles              int      `json:"spool_files"`
	HoseOK                  bool     `json:"hose_ok"`
	HoseLastStatus          int      `json:"hose_last_status,omitempty"`
	HoseLastError           string   `json:"hose_last_error,omitempty"`
	HoseLastPushAt          string   `json:"hose_last_push_at,omitempty"`
	HoseConsecutiveFailures int      `json:"hose_consecutive_failures,omitempty"`
	HoseReplaying           bool     `json:"hose_replaying,omitempty"`
	HoseReplayedRecords     int64    `json:"hose_replayed_records,omitempty"`
	Error                   string   `json:"error,omitempty"`
}

func registerObservabilityRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	bridge *AssistantBridge,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/telemetry/observability/status", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, buildObservabilityStatus(r.Context(), fleet))
		return nil
	}))
	mux.HandleFunc("POST /v1/telemetry/observability/spool/replay", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if fleet == nil {
			return &core.FleetError{Msg: "fleet unavailable", Status: http.StatusServiceUnavailable}
		}
		if _, err := observability.DefaultHose(fleet.Root).TriggerSpoolReplay(); err != nil {
			return &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
		}
		writeJSON(w, http.StatusOK, buildObservabilityStatus(r.Context(), fleet))
		return nil
	}))
	mux.HandleFunc("POST /v1/telemetry/observability/spool/clear", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if fleet == nil {
			return &core.FleetError{Msg: "fleet unavailable", Status: http.StatusServiceUnavailable}
		}
		if _, err := observability.ClearSpool(fleet.Root); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, buildObservabilityStatus(r.Context(), fleet))
		return nil
	}))

	registerVMUIProxyRoutes(mux, fleet, route)
	registerInferenceTelemetryRoutes(mux, fleet, bridge, route)
	registerMachineTelemetryDashboardRoutes(mux, fleet, route)
	registerOpsTelemetryRoutes(mux, fleet, bridge, route)
	registerTrafficTelemetryRoutes(mux, fleet, route)
	registerLogsTelemetryRoutes(mux, fleet, route)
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
	delivery := observability.DefaultHose(stateDir).DeliveryStatus()
	resp := observabilityStatusResponse{
		Domain:                  domain,
		SpoolPath:               spool.Path,
		SpoolBytes:              spool.SizeBytes,
		SpoolFiles:              spool.FileCount,
		HoseOK:                  delivery.LastPushOK,
		HoseLastStatus:          delivery.LastPushStatus,
		HoseLastError:           delivery.LastPushError,
		HoseLastPushAt:          delivery.LastPushAt,
		HoseConsecutiveFailures: delivery.ConsecutiveFailures,
		HoseReplaying:           delivery.Replaying,
		HoseReplayedRecords:     delivery.ReplayedRecords,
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
	resp.VMUIURL = vmuiProxyPrefix + "/vmui/"
	resp.VLUIURL = vmuiProxyPrefix + "/select/vmui/"
	if resp.URL != "" {
		resp.VMUIExternal = strings.TrimRight(resp.URL, "/") + "/vmui/"
		resp.VLUIExternal = strings.TrimRight(resp.URL, "/") + "/select/vmui/"
	}

	probeHealthz(ctx, upstream, &resp)
	return resp
}

type pluginHealthzPayload struct {
	OK             bool     `json:"ok"`
	VMOK           bool     `json:"vm_ok"`
	VLOK           bool     `json:"vl_ok"`
	VMUIPath       string   `json:"vmui_path"`
	VLUIPath       string   `json:"vlui_path"`
	TailedLogs     []string `json:"tailed_logs"`
	ScrapedPlugins []string `json:"scraped_plugins"`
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
	out.TailedLogs = hp.TailedLogs
	out.ScrapedPlugins = hp.ScrapedPlugins
}
