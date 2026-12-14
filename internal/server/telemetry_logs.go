package server

import (
	"cmp"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

type logStatBucket struct {
	Service string `json:"service"`
	Plugin  string `json:"plugin,omitempty"`
	Level   string `json:"level"`
	Rows    int64  `json:"rows"`
}

type logsFilters struct {
	Services []string `json:"services"`
	Plugins  []string `json:"plugins"`
	Sources  []string `json:"sources"`
}

type logsExplorerResponse struct {
	Window      string           `json:"window"`
	Query       string           `json:"query"`
	Limit       int              `json:"limit"`
	GeneratedAt string           `json:"generated_at"`
	Rows        []map[string]any `json:"rows"`
	Stats       []logStatBucket  `json:"stats"`
	Filters     logsFilters      `json:"filters"`
}

func registerLogsTelemetryRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/telemetry/logs", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		win := normalizeLogsWindow(q.Get("window"))
		limit := 500
		if rawLim := strings.TrimSpace(q.Get("limit")); rawLim != "" {
			if n, err := strconv.Atoi(rawLim); err == nil {
				limit = min(max(n, 1), 2000)
			}
		}

		queryExpr := buildLogsQueryExpr(q.Get("service"), q.Get("source"), q.Get("level"), q.Get("plugin"), q.Get("q"))
		execExpr := queryExpr
		if !strings.Contains(execExpr, "|") {
			execExpr += " | sort by (_time desc)"
		}
		resp := logsExplorerResponse{
			Window:      win,
			Query:       queryExpr,
			Limit:       limit,
			GeneratedAt: time.Now().UTC().Format(time.RFC3339),
			Rows:        []map[string]any{},
			Stats:       []logStatBucket{},
			Filters: logsFilters{
				Services: []string{},
				Plugins:  []string{},
				Sources:  []string{},
			},
		}

		cli, ok := newObsQueryClient(fleet)
		if !ok {
			writeJSONForRequest(w, r, http.StatusOK, resp)
			return nil
		}

		rows, err := cli.QueryVLLogs(r.Context(), execExpr, win, "", limit)
		if err != nil {
			return &core.FleetError{Msg: "query logs: " + err.Error(), Status: http.StatusBadGateway}
		}
		for _, row := range rows {
			delete(row, "_stream_id")
		}
		resp.Rows = rows

		statRows, sErr := cli.QueryVLLogs(r.Context(), "* | stats by (service, plugin, level, source) count() as rows", win, "", 200)
		if sErr == nil {
			resp.Stats, resp.Filters = buildLogStatsAndFilters(statRows)
		}
		writeJSONForRequest(w, r, http.StatusOK, resp)
		return nil
	}))
}

func normalizeLogsWindow(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "15m", "1h", "6h", "24h", "7d":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "1h"
	}
}

func quoteLogsFilterValue(v string) string {
	escaped := strings.ReplaceAll(strings.TrimSpace(v), `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`
}

func buildLogsQueryExpr(service, source, level, plugin, freeQuery string) string {
	var parts []string
	if s := strings.TrimSpace(service); s != "" {
		parts = append(parts, "service:"+quoteLogsFilterValue(s))
	}
	if src := strings.TrimSpace(source); src != "" {
		parts = append(parts, "source:"+quoteLogsFilterValue(src))
	}
	if lvl := strings.TrimSpace(level); lvl != "" {
		parts = append(parts, "level:"+quoteLogsFilterValue(lvl))
	}
	if plg := strings.TrimSpace(plugin); plg != "" {
		parts = append(parts, "plugin:"+quoteLogsFilterValue(plg))
	}
	if fq := strings.TrimSpace(freeQuery); fq != "" && fq != "*" {
		if strings.ContainsAny(fq, ":|") {
			parts = append(parts, "("+fq+")")
		} else {
			parts = append(parts, quoteLogsFilterValue(fq))
		}
	}
	if len(parts) == 0 {
		return "*"
	}
	return strings.Join(parts, " AND ")
}

func buildLogStatsAndFilters(rawRows []map[string]any) ([]logStatBucket, logsFilters) {
	svcSet := map[string]struct{}{}
	plgSet := map[string]struct{}{}
	srcSet := map[string]struct{}{}
	stats := make([]logStatBucket, 0, len(rawRows))

	for _, r := range rawRows {
		svc := rowStr(r, "service")
		plg := rowStr(r, "plugin")
		lvl := cmp.Or(rowStr(r, "level"), "info")
		src := rowStr(r, "source")
		cnt := rowInt(r, "rows")
		if svc != "" {
			svcSet[svc] = struct{}{}
		}
		if plg != "" {
			plgSet[plg] = struct{}{}
		}
		if src != "" {
			srcSet[src] = struct{}{}
		}
		stats = append(stats, logStatBucket{
			Service: svc,
			Plugin:  plg,
			Level:   lvl,
			Rows:    cnt,
		})
	}
	slices.SortFunc(stats, func(a, b logStatBucket) int {
		if a.Rows != b.Rows {
			return cmp.Compare(b.Rows, a.Rows)
		}
		return cmp.Compare(a.Service, b.Service)
	})
	if len(stats) > 40 {
		stats = stats[:40]
	}
	return stats, logsFilters{
		Services: sortedStringSet(svcSet),
		Plugins:  sortedStringSet(plgSet),
		Sources:  sortedStringSet(srcSet),
	}
}

func sortedStringSet(set map[string]struct{}) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		if k != "" {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}
