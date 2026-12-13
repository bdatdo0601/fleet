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
	unitSeconds      persesUnit = "seconds"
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

type dashVarSpec struct {
	Name        string
	DisplayName string
	LabelName   string
	Matcher     string
}

type dashQuerySpec struct {
	Query            string
	SeriesNameFormat string
}

type dashPanelSpec struct {
	Key     string
	Title   string
	Kind    persesPanelKind
	Query   string
	Queries []dashQuerySpec
	Unit    persesUnit
	X       int
	Y       int
	W       int
	H       int
	LogsQL  string
}

func buildDashboardVariables(vars []dashVarSpec) []map[string]any {
	if len(vars) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(vars))
	for _, v := range vars {
		var matchers []string
		if v.Matcher != "" {
			matchers = []string{v.Matcher}
		}
		out = append(out, map[string]any{
			"kind": "ListVariable",
			"spec": map[string]any{
				"name":          v.Name,
				"display":       map[string]any{"name": v.DisplayName},
				"allowAllValue": true,
				"allowMultiple": true,
				"plugin": map[string]any{
					"kind": "PrometheusLabelValuesVariable",
					"spec": map[string]any{
						"datasource": map[string]any{"kind": "PrometheusDatasource", "name": "victoriametrics"},
						"labelName":  v.LabelName,
						"matchers":   matchers,
					},
				},
			},
		})
	}
	return out
}

func assembleDashboard(slug, title, duration string, vars []dashVarSpec, specPanels []dashPanelSpec) map[string]any {
	panels := make(map[string]any, len(specPanels))
	items := make([]map[string]any, 0, len(specPanels))
	for _, p := range specPanels {
		panels[p.Key] = buildPanelObject(p)
		items = append(items, map[string]any{
			"x": p.X, "y": p.Y, "width": p.W, "height": p.H,
			"content": map[string]any{"$ref": "#/spec/panels/" + p.Key},
		})
	}
	spec := map[string]any{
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
	}
	if builtVars := buildDashboardVariables(vars); len(builtVars) > 0 {
		spec["variables"] = builtVars
	}
	return map[string]any{
		"kind": "Dashboard",
		"metadata": map[string]any{
			"name":    slug,
			"project": "fleet",
		},
		"spec": spec,
	}
}

func buildTimeSeriesQueries(p dashPanelSpec) []map[string]any {
	specs := p.Queries
	if len(specs) == 0 && p.Query != "" {
		specs = []dashQuerySpec{{Query: p.Query}}
	}
	out := make([]map[string]any, 0, len(specs))
	for _, q := range specs {
		qSpec := map[string]any{
			"datasource": map[string]any{"kind": "PrometheusDatasource", "name": "victoriametrics"},
			"query":      q.Query,
		}
		if q.SeriesNameFormat != "" {
			qSpec["seriesNameFormat"] = q.SeriesNameFormat
		}
		out = append(out, map[string]any{
			"kind": "TimeSeriesQuery",
			"spec": map[string]any{
				"plugin": map[string]any{
					"kind": "PrometheusTimeSeriesQuery",
					"spec": qSpec,
				},
			},
		})
	}
	return out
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
			"queries": buildTimeSeriesQueries(p),
		},
	}
}
