package server

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

type opsTimelinePoint struct {
	Timestamp         string  `json:"timestamp"`
	DailySpendUSD     float64 `json:"daily_spend_usd"`
	DailySoftCapUSD   float64 `json:"daily_soft_cap_usd"`
	AgentsLive        int     `json:"agents_live"`
	AgentsWaiting     int     `json:"agents_waiting"`
	NodesOnline       int     `json:"nodes_online"`
	NodesTotal        int     `json:"nodes_total"`
	CuratorPending    int     `json:"curator_pending"`
	CuratorFailed     int     `json:"curator_failed"`
	EmbedderEmbedded  int     `json:"embedder_embedded"`
	EmbedderPending   int     `json:"embedder_pending"`
	EmbedderTotal     int     `json:"embedder_total"`
	InferenceErrRate  float64 `json:"inference_err_rate"`
	StoreOpsRate      float64 `json:"store_ops_rate"`
	StoreAvgLatencyMS float64 `json:"store_avg_latency_ms"`
}

type opsDashboardResponse struct {
	Window      string                      `json:"window"`
	Since       string                      `json:"since"`
	GeneratedAt string                      `json:"generated_at"`
	Health      telemetry.OperationalHealth `json:"health"`
	Timeline    []opsTimelinePoint          `json:"timeline"`
	FailedCalls []telemetry.InferenceCall   `json:"failed_calls"`
}

func registerOpsTelemetryRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	bridge *AssistantBridge,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/telemetry/ops", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		now := time.Now().UTC()
		winLabel, winDur, bucketDur := telemetry.ParseMachineWindow(r.URL.Query().Get("window"))
		since := now.Add(-winDur)

		cli, ok := newObsQueryClient(fleet)
		var allCalls []telemetry.InferenceCall
		var timeline []opsTimelinePoint
		if ok {
			rows, err := cli.QueryVLLogs(r.Context(), "source:inference_call", since.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), maxInferenceVLRows)
			if err != nil {
				return &core.FleetError{Msg: "query inference logs: " + err.Error(), Status: http.StatusBadGateway}
			}
			for _, row := range rows {
				allCalls = append(allCalls, decodeVLInferenceCall(row))
			}
			timeline = queryOpsTimeline(r.Context(), cli, since, now, max(bucketDur, time.Minute))
		}
		if timeline == nil {
			timeline = []opsTimelinePoint{}
		}

		infDash := telemetry.BuildDashboard(allCalls, telemetry.QueryOpts{Window: winLabel, Now: now})
		todaySpend := sumTodaySpend(allCalls, now)
		if winDur < 24*time.Hour {
			if vlToday := queryVLTodaySpend(r.Context(), fleet); vlToday > todaySpend {
				todaySpend = vlToday
			}
		}
		health := collectOperationalHealth(r.Context(), fleet, bridge, infDash, todaySpend)

		failedCalls := infDash.FailedCalls
		if failedCalls == nil {
			failedCalls = []telemetry.InferenceCall{}
		}
		writeJSONForRequest(w, r, http.StatusOK, opsDashboardResponse{
			Window:      winLabel,
			Since:       since.Format(time.RFC3339),
			GeneratedAt: now.Format(time.RFC3339),
			Health:      health,
			Timeline:    timeline,
			FailedCalls: failedCalls,
		})
		return nil
	}))
}

func queryOpsTimeline(ctx context.Context, cli *obsQueryClient, since, now time.Time, step time.Duration) []opsTimelinePoint {
	byTS := map[int64]*opsTimelinePoint{}
	ensurePt := func(ts int64) *opsTimelinePoint {
		pt := byTS[ts]
		if pt == nil {
			pt = &opsTimelinePoint{Timestamp: time.Unix(ts, 0).UTC().Format(time.RFC3339)}
			byTS[ts] = pt
		}
		return pt
	}

	gaugeSeries, err := cli.QueryVMRange(ctx, `{__name__=~"fleet_assistant_.*|fleet_curator_.*|fleet_embedder_.*|fleet_nodes_.*|fleet_agents_.*"}`, since, now, step)
	if err == nil {
		for _, s := range gaugeSeries {
			name := s.Metric["__name__"]
			for _, p := range s.Values {
				assignOpsGauge(ensurePt(p.ts), name, p.val)
			}
		}
	}

	if errSeries, eErr := cli.QueryVMRange(ctx, `sum(rate(fleet_inference_errors_total[5m]))`, since, now, step); eErr == nil {
		for _, s := range errSeries {
			for _, p := range s.Values {
				ensurePt(p.ts).InferenceErrRate = p.val
			}
		}
	}
	if storeSeries, sErr := cli.QueryVMRange(ctx, `sum(rate(fleet_plugin_store_ops_total[5m]))`, since, now, step); sErr == nil {
		for _, s := range storeSeries {
			for _, p := range s.Values {
				ensurePt(p.ts).StoreOpsRate = p.val
			}
		}
	}
	if latSeries, lErr := cli.QueryVMRange(ctx, `1000 * sum(rate(fleet_plugin_store_op_duration_seconds_sum[5m])) / clamp_min(sum(rate(fleet_plugin_store_ops_total[5m])), 0.0001)`, since, now, step); lErr == nil {
		for _, s := range latSeries {
			for _, p := range s.Values {
				if ensurePt(p.ts).StoreOpsRate > 0 {
					ensurePt(p.ts).StoreAvgLatencyMS = p.val
				}
			}
		}
	}

	keys := make([]int64, 0, len(byTS))
	for k := range byTS {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	out := make([]opsTimelinePoint, 0, len(keys))
	for _, k := range keys {
		out = append(out, *byTS[k])
	}
	return out
}

func assignOpsGauge(pt *opsTimelinePoint, name string, val float64) {
	switch name {
	case "fleet_assistant_daily_spend_usd":
		pt.DailySpendUSD = val
	case "fleet_assistant_daily_cap_usd":
		pt.DailySoftCapUSD = val
	case "fleet_agents_live":
		pt.AgentsLive = int(val)
	case "fleet_agents_waiting":
		pt.AgentsWaiting = int(val)
	case "fleet_nodes_online":
		pt.NodesOnline = int(val)
	case "fleet_nodes_total":
		pt.NodesTotal = int(val)
	case "fleet_curator_pending_jobs":
		pt.CuratorPending = int(val)
	case "fleet_curator_failed_jobs":
		pt.CuratorFailed = int(val)
	case "fleet_embedder_embedded_count":
		pt.EmbedderEmbedded = int(val)
	case "fleet_embedder_pending_count":
		pt.EmbedderPending = int(val)
	case "fleet_embedder_total_count":
		pt.EmbedderTotal = int(val)
	}
}
