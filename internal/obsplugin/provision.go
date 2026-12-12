package obsplugin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/plugins"
)

// PersesFiles locates generated Perses config and provisioning paths.
type PersesFiles struct {
	ConfigPath      string
	ProvisioningDir string
}

// DashboardMeta describes one pre-provisioned Perses dashboard.
type DashboardMeta struct {
	Slug  string `json:"slug"`
	Title string `json:"title"`
	Path  string `json:"path"`
}

// DefaultDashboards returns the six core Fleet dashboards provisioned inside Perses.
func DefaultDashboards() []DashboardMeta {
	return []DashboardMeta{
		{Slug: "machines", Title: "Fleet Machines", Path: "/projects/fleet/dashboards/machines"},
		{Slug: "inference", Title: "Inference & Cost", Path: "/projects/fleet/dashboards/inference"},
		{Slug: "calls", Title: "Inference Call Log", Path: "/projects/fleet/dashboards/calls"},
		{Slug: "ops", Title: "Ops & Health", Path: "/projects/fleet/dashboards/ops"},
		{Slug: "traffic", Title: "Ingress & Egress", Path: "/projects/fleet/dashboards/traffic"},
		{Slug: "logs", Title: "Logs Explorer", Path: "/projects/fleet/dashboards/logs"},
	}
}

// PreparePersesConfig writes Perses configuration, project, datasources, and dashboards.
func PreparePersesConfig(cfg Config) (PersesFiles, error) {
	baseDir := filepath.Join(cfg.DataDir, "perses")
	provDir := filepath.Join(baseDir, "provisioning")
	pluginDir := filepath.Join(baseDir, "plugins")
	for _, dir := range []string{baseDir, provDir, pluginDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return PersesFiles{}, err
		}
	}

	archiveDir := filepath.Join(cfg.RuntimeDir, "plugins-archive")
	configYAML := fmt.Sprintf(`security:
  readonly: false
datasource:
  proxy:
    allowed_networks:
      - "127.0.0.0/8"
      - "::1/128"
plugin:
  path: %q
  archive_paths:
    - %q
provisioning:
  folders:
    - %q
database:
  file:
    folder: %q
    extension: json
    case_sensitive: true
`, pluginDir, archiveDir, provDir, filepath.Join(baseDir, "db"))

	configPath := filepath.Join(baseDir, "config.yaml")
	if err := os.WriteFile(configPath, []byte(configYAML), 0o600); err != nil {
		return PersesFiles{}, err
	}

	if err := writeProvisionJSON(filepath.Join(provDir, "1-project.json"), []any{
		map[string]any{
			"kind": "Project",
			"metadata": map[string]any{
				"name": "fleet",
			},
			"spec": map[string]any{},
		},
	}); err != nil {
		return PersesFiles{}, err
	}

	vmProxy := fmt.Sprintf("http://127.0.0.1:%d", cfg.VMPort)
	vlProxy := fmt.Sprintf("http://127.0.0.1:%d", cfg.VLPort)
	if err := writeProvisionJSON(filepath.Join(provDir, "2-datasources.json"), []any{
		map[string]any{
			"kind":     "Datasource",
			"metadata": map[string]any{"name": "victoriametrics", "project": "fleet"},
			"spec": map[string]any{
				"default": true,
				"plugin": map[string]any{
					"kind": "PrometheusDatasource",
					"spec": map[string]any{
						"proxy": map[string]any{
							"kind": "HTTPProxy",
							"spec": map[string]any{"url": vmProxy},
						},
					},
				},
			},
		},
		map[string]any{
			"kind":     "Datasource",
			"metadata": map[string]any{"name": "victorialogs", "project": "fleet"},
			"spec": map[string]any{
				"default": false,
				"plugin": map[string]any{
					"kind": "VictoriaLogsDatasource",
					"spec": map[string]any{
						"proxy": map[string]any{
							"kind": "HTTPProxy",
							"spec": map[string]any{"url": vlProxy},
						},
					},
				},
			},
		},
	}); err != nil {
		return PersesFiles{}, err
	}

	dashFiles := map[string]any{
		"3-dashboard-machines.json":  buildMachinesDashboard(),
		"4-dashboard-inference.json": buildInferenceDashboard(),
		"5-dashboard-traffic.json":   buildTrafficDashboard(),
		"6-dashboard-logs.json":      buildLogsDashboard(),
		"7-dashboard-calls.json":     buildCallsDashboard(),
		"8-dashboard-ops.json":       buildOpsDashboard(),
	}
	for fname, payload := range dashFiles {
		if err := writeProvisionJSON(filepath.Join(provDir, fname), []any{payload}); err != nil {
			return PersesFiles{}, err
		}
	}

	return PersesFiles{ConfigPath: configPath, ProvisioningDir: provDir}, nil
}

// SyncPluginDashboards copies Perses dashboard JSON bundles declared by installed plugins into provDir.
func SyncPluginDashboards(stateDir, provDir string) []string {
	if strings.TrimSpace(stateDir) == "" || strings.TrimSpace(provDir) == "" {
		return nil
	}
	list, err := plugins.LoadAll(stateDir)
	if err != nil {
		return nil
	}
	var loaded []string
	cleanProv := filepath.Clean(provDir)
	for _, p := range list {
		if p.Manifest.Observability == nil || len(p.Manifest.Observability.Dashboards) == 0 {
			continue
		}
		pluginRoot := filepath.Clean(p.Dir)
		rootWithSep := pluginRoot + string(filepath.Separator)
		for idx, rel := range p.Manifest.Observability.Dashboards {
			src := filepath.Clean(filepath.Join(pluginRoot, rel))
			if !strings.HasPrefix(src, rootWithSep) {
				continue
			}
			raw, rErr := os.ReadFile(src)
			if rErr != nil {
				continue
			}
			dst := filepath.Join(cleanProv, fmt.Sprintf("plugin-%s-%d.json", p.Manifest.Name, idx))
			if wErr := os.WriteFile(dst, raw, 0o600); wErr == nil {
				loaded = append(loaded, p.Manifest.Name+"/"+filepath.Base(rel))
			}
		}
	}
	slices.Sort(loaded)
	return loaded
}

func writeProvisionJSON(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

type persesPanelKind string

const (
	panelTimeSeries persesPanelKind = "TimeSeriesChart"
	panelStat       persesPanelKind = "StatChart"
	panelBar        persesPanelKind = "BarChart"
)

type persesUnit string

const (
	unitNone         persesUnit = ""
	unitPercent      persesUnit = "percent"
	unitBytes        persesUnit = "bytes"
	unitBytesPerSec  persesUnit = "bytes/sec"
	unitReqsPerSec   persesUnit = "requests/sec"
	unitMilliseconds persesUnit = "milliseconds"
	unitUSD          persesUnit = "usd"
)

type persesFormat struct {
	Unit persesUnit `json:"unit"`
}

type persesYAxis struct {
	Format *persesFormat `json:"format,omitempty"`
}

type timeSeriesChartSpec struct {
	YAxis *persesYAxis `json:"yAxis,omitempty"`
}

type statChartSpec struct {
	Calculation string        `json:"calculation"`
	Format      *persesFormat `json:"format,omitempty"`
}

type barChartSpec struct {
	Calculation string        `json:"calculation"`
	Format      *persesFormat `json:"format,omitempty"`
}

type logsTableSpec struct {
	AllowWrap     bool `json:"allowWrap"`
	EnableDetails bool `json:"enableDetails"`
	ShowTime      bool `json:"showTime"`
}

type dashPanelSpec struct {
	Key    string
	Title  string
	Kind   persesPanelKind
	Query  string
	Unit   persesUnit
	X      int
	Y      int
	W      int
	H      int
	LogsQL string
}

func assembleDashboard(slug, title, duration string, specPanels []dashPanelSpec) map[string]any {
	panels := make(map[string]any, len(specPanels))
	items := make([]map[string]any, 0, len(specPanels))
	for _, p := range specPanels {
		panels[p.Key] = buildPanelObject(p)
		items = append(items, map[string]any{
			"x": p.X, "y": p.Y, "width": p.W, "height": p.H,
			"content": map[string]any{"$ref": "#/spec/panels/" + p.Key},
		})
	}
	return map[string]any{
		"kind": "Dashboard",
		"metadata": map[string]any{
			"name":    slug,
			"project": "fleet",
		},
		"spec": map[string]any{
			"display":  map[string]any{"name": title},
			"duration": duration,
			"layouts": []map[string]any{
				{
					"kind": "Grid",
					"spec": map[string]any{
						"display": map[string]any{"title": title, "collapse": map[string]any{"open": true}},
						"items":   items,
					},
				},
			},
			"panels": panels,
		},
	}
}

func buildPanelObject(p dashPanelSpec) map[string]any {
	if p.LogsQL != "" {
		return map[string]any{
			"kind": "Panel",
			"spec": map[string]any{
				"display": map[string]any{"name": p.Title},
				"plugin": map[string]any{
					"kind": "LogsTable",
					"spec": logsTableSpec{AllowWrap: true, EnableDetails: true, ShowTime: true},
				},
				"queries": []map[string]any{
					{
						"kind": "LogQuery",
						"spec": map[string]any{
							"plugin": map[string]any{
								"kind": "VictoriaLogsLogQuery",
								"spec": map[string]any{
									"datasource": map[string]any{"kind": "VictoriaLogsDatasource", "name": "victorialogs"},
									"query":      p.LogsQL,
								},
							},
						},
					},
				},
			},
		}
	}

	var fmtPtr *persesFormat
	if p.Unit != unitNone {
		fmtPtr = &persesFormat{Unit: p.Unit}
	}

	var pluginSpec any
	switch p.Kind {
	case panelTimeSeries:
		var yAxis *persesYAxis
		if fmtPtr != nil {
			yAxis = &persesYAxis{Format: fmtPtr}
		}
		pluginSpec = timeSeriesChartSpec{YAxis: yAxis}
	case panelStat:
		pluginSpec = statChartSpec{Calculation: "last-number", Format: fmtPtr}
	case panelBar:
		pluginSpec = barChartSpec{Calculation: "last-number", Format: fmtPtr}
	default:
		panic(fmt.Sprintf("unsupported Perses panel kind %q", p.Kind))
	}

	return map[string]any{
		"kind": "Panel",
		"spec": map[string]any{
			"display": map[string]any{"name": p.Title},
			"plugin": map[string]any{
				"kind": string(p.Kind),
				"spec": pluginSpec,
			},
			"queries": []map[string]any{
				{
					"kind": "TimeSeriesQuery",
					"spec": map[string]any{
						"plugin": map[string]any{
							"kind": "PrometheusTimeSeriesQuery",
							"spec": map[string]any{
								"datasource": map[string]any{"kind": "PrometheusDatasource", "name": "victoriametrics"},
								"query":      p.Query,
							},
						},
					},
				},
			},
		},
	}
}

func buildMachinesDashboard() map[string]any {
	return assembleDashboard("machines", "Fleet Machines", "6h", []dashPanelSpec{
		{Key: "cpu", Title: "Host CPU %", Kind: panelTimeSeries, Query: "fleet_machine_cpu_pct", Unit: unitPercent, X: 0, Y: 0, W: 12, H: 7},
		{Key: "mem", Title: "Host Memory Used %", Kind: panelTimeSeries, Query: "fleet_machine_mem_used_pct", Unit: unitPercent, X: 12, Y: 0, W: 12, H: 7},
		{Key: "proc_rss", Title: "Fleet Process RSS by Role", Kind: panelTimeSeries, Query: "fleet_process_rss_bytes", Unit: unitBytes, X: 0, Y: 7, W: 12, H: 7},
		{Key: "proc_cnt", Title: "Fleet Process Count by Role", Kind: panelTimeSeries, Query: "fleet_process_count", X: 12, Y: 7, W: 12, H: 7},
		{Key: "disk", Title: "Disk Used %", Kind: panelTimeSeries, Query: "fleet_machine_disk_used_pct", Unit: unitPercent, X: 0, Y: 14, W: 12, H: 6},
		{Key: "net", Title: "Host Network Bytes/s (Rx vs Tx)", Kind: panelTimeSeries, Query: "rate(fleet_machine_net_rx_bytes_total[5m]) + rate(fleet_machine_net_tx_bytes_total[5m])", Unit: unitBytesPerSec, X: 12, Y: 14, W: 12, H: 6},
	})
}

func buildInferenceDashboard() map[string]any {
	return assembleDashboard("inference", "Fleet Inference & Cost", "24h", []dashPanelSpec{
		{Key: "spend", Title: "24h Spend by Model (USD)", Kind: panelStat, Query: "sum by (model) (increase(fleet_inference_cost_usd_total[24h]))", Unit: unitUSD, X: 0, Y: 0, W: 8, H: 6},
		{Key: "spend_lane", Title: "24h Spend by Lane & Module (USD)", Kind: panelBar, Query: "sum by (lane, module) (increase(fleet_inference_cost_usd_total[24h]))", Unit: unitUSD, X: 8, Y: 0, W: 8, H: 6},
		{Key: "errors", Title: "Inference Errors Rate", Kind: panelTimeSeries, Query: "sum by (module, status) (rate(fleet_inference_errors_total[5m]))", X: 16, Y: 0, W: 8, H: 6},
		{Key: "calls", Title: "Call Rate by Lane & Stream", Kind: panelTimeSeries, Query: "sum by (lane, stream) (rate(fleet_inference_calls_total[5m]))", X: 0, Y: 6, W: 12, H: 7},
		{Key: "locality", Title: "Local vs Fallback Calls/s", Kind: panelTimeSeries, Query: "sum by (is_local, is_fallback) (rate(fleet_inference_calls_total[5m]))", X: 12, Y: 6, W: 12, H: 7},
		{Key: "tokens", Title: "Tokens/s by Type", Kind: panelTimeSeries, Query: "sum by (token_type) (rate(fleet_inference_tokens_total[5m]))", X: 0, Y: 13, W: 12, H: 7},
		{Key: "latency", Title: "Last Call Latency & TTFT (ms)", Kind: panelTimeSeries, Query: "fleet_inference_last_duration_ms", Unit: unitMilliseconds, X: 12, Y: 13, W: 12, H: 7},
	})
}

func buildCallsDashboard() map[string]any {
	return assembleDashboard("calls", "Inference Call Log", "24h", []dashPanelSpec{
		{Key: "recent_calls", Title: "Recent Inference Calls", LogsQL: "source:inference_call", X: 0, Y: 0, W: 24, H: 10},
		{Key: "error_calls", Title: "Errors & Timeouts", LogsQL: "source:inference_call AND (status:error OR status:timeout)", X: 0, Y: 10, W: 24, H: 7},
		{Key: "slow_calls", Title: "Slow Calls (>= 3000ms)", LogsQL: "source:inference_call AND duration_ms:>=3000", X: 0, Y: 17, W: 24, H: 7},
	})
}

func buildOpsDashboard() map[string]any {
	return assembleDashboard("ops", "Ops & Health", "6h", []dashPanelSpec{
		{Key: "asst_up", Title: "Assistant Reachable (1=up)", Kind: panelStat, Query: "fleet_assistant_reachable", X: 0, Y: 0, W: 6, H: 5},
		{Key: "asst_runs", Title: "Assistant Active Runs", Kind: panelTimeSeries, Query: "fleet_assistant_active_runs", X: 6, Y: 0, W: 6, H: 5},
		{Key: "spend_cap", Title: "Daily Spend vs Cap (USD)", Kind: panelTimeSeries, Query: "fleet_assistant_daily_spend_usd", Unit: unitUSD, X: 12, Y: 0, W: 12, H: 5},
		{Key: "curator", Title: "Memory Curator Queue & Failures", Kind: panelTimeSeries, Query: "fleet_curator_pending_jobs", X: 0, Y: 5, W: 12, H: 7},
		{Key: "embedder", Title: "Memory Embedder Embedded vs Pending", Kind: panelTimeSeries, Query: "fleet_embedder_embedded_count", X: 12, Y: 5, W: 12, H: 7},
		{Key: "inf_err_rate", Title: "Inference Errors / sec", Kind: panelTimeSeries, Query: "sum by (module, status) (rate(fleet_inference_errors_total[5m]))", X: 0, Y: 12, W: 24, H: 6},
	})
}

func buildTrafficDashboard() map[string]any {
	return assembleDashboard("traffic", "Fleet Ingress & Egress", "6h", []dashPanelSpec{
		{Key: "http_reqs", Title: "HTTP Requests/s by Service", Kind: panelTimeSeries, Query: "sum by (service, status_class) (rate(fleet_http_requests_total[5m]))", Unit: unitReqsPerSec, X: 0, Y: 0, W: 12, H: 7},
		{Key: "http_io", Title: "HTTP Ingress & Egress Bytes/s", Kind: panelTimeSeries, Query: "sum by (service) (rate(fleet_http_ingress_bytes_total[5m]) + rate(fleet_http_egress_bytes_total[5m]))", Unit: unitBytesPerSec, X: 12, Y: 0, W: 12, H: 7},
		{Key: "mesh_net", Title: "Nebula Mesh Rx/Tx Bytes/s", Kind: panelTimeSeries, Query: "rate(fleet_machine_mesh_net_rx_bytes_total[5m]) + rate(fleet_machine_mesh_net_tx_bytes_total[5m])", Unit: unitBytesPerSec, X: 0, Y: 7, W: 12, H: 7},
		{Key: "host_net", Title: "Host Rx/Tx Bytes/s", Kind: panelTimeSeries, Query: "rate(fleet_machine_net_rx_bytes_total[5m]) + rate(fleet_machine_net_tx_bytes_total[5m])", Unit: unitBytesPerSec, X: 12, Y: 7, W: 12, H: 7},
	})
}

func buildLogsDashboard() map[string]any {
	return assembleDashboard("logs", "Fleet Logs Explorer", "1h", []dashPanelSpec{
		{Key: "all_logs", Title: "All Service & Plugin Logs", LogsQL: "*", X: 0, Y: 0, W: 24, H: 10},
		{Key: "error_logs", Title: "Errors & Warnings", LogsQL: "level:error OR level:warn", X: 0, Y: 10, W: 24, H: 8},
	})
}
