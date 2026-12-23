package server

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const maxInferenceVLRows = 50000

func registerInferenceTelemetryRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	bridge *AssistantBridge,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/telemetry/inference", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		now := time.Now().UTC()
		winLabel, winDur, _ := telemetry.ParseWindow(q.Get("window"))
		since := now.Add(-winDur)

		cli, ok := newObsQueryClient(fleet)
		var allCalls []telemetry.InferenceCall
		var truncated bool
		if ok {
			rows, err := cli.QueryVLLogs(r.Context(), "source:inference_call", since.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), maxInferenceVLRows)
			if err != nil {
				return &core.FleetError{Msg: "query inference logs: " + err.Error(), Status: http.StatusBadGateway}
			}
			truncated = len(rows) >= maxInferenceVLRows
			allCalls = make([]telemetry.InferenceCall, 0, len(rows))
			for _, row := range rows {
				allCalls = append(allCalls, decodeVLInferenceCall(row))
			}
		}

		dash := telemetry.BuildDashboard(allCalls, telemetry.QueryOpts{
			Window:    winLabel,
			Now:       now,
			Lane:      q.Get("lane"),
			Module:    q.Get("module"),
			Stream:    q.Get("stream"),
			Model:     q.Get("model"),
			Status:    q.Get("status"),
			Truncated: truncated,
		})

		todaySpend := sumTodaySpend(allCalls, now)
		if winDur < 24*time.Hour {
			if vlToday := queryVLTodaySpend(r.Context(), fleet); vlToday > todaySpend {
				todaySpend = vlToday
			}
		}
		dash.Health = collectOperationalHealth(r.Context(), fleet, bridge, dash, todaySpend)
		writeJSONForRequest(w, r, http.StatusOK, dash)
		return nil
	}))
}

func sumTodaySpend(calls []telemetry.InferenceCall, now time.Time) float64 {
	dayStart := now.UTC().Truncate(24 * time.Hour)
	var total float64
	for _, c := range calls {
		if ts, err := time.Parse(time.RFC3339Nano, c.CreatedAt); err == nil && !ts.UTC().Before(dayStart) {
			total += max(c.CostUSD, 0)
		}
	}
	return total
}

func queryVLTodaySpend(ctx context.Context, fleet *core.Fleet) float64 {
	cli, ok := newObsQueryClient(fleet)
	if !ok {
		return 0
	}
	dayStart := time.Now().UTC().Truncate(24 * time.Hour).Format(time.RFC3339)
	rows, err := cli.QueryVLLogs(ctx, "source:inference_call | stats sum(cost_usd) as total", dayStart, "", 5)
	if err != nil || len(rows) == 0 {
		return 0
	}
	return rowFloat(rows[0], "total")
}

func collectOperationalHealth(
	ctx context.Context,
	fleet *core.Fleet,
	bridge *AssistantBridge,
	dash telemetry.Dashboard,
	vlTodaySpend float64,
) telemetry.OperationalHealth {
	assistantReachable := bridge != nil
	var assistantErr string
	var asstSummary map[string]any
	if bridge != nil {
		sCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		s, err := bridge.Summary(sCtx)
		cancel()
		if err != nil {
			assistantReachable = false
			assistantErr = err.Error()
		} else {
			asstSummary = s
		}
	} else {
		assistantErr = "assistant bridge not configured"
	}
	return buildOperationalHealth(ctx, fleet, dash, assistantReachable, assistantErr, asstSummary, vlTodaySpend)
}

func buildOperationalHealth(
	ctx context.Context,
	fleet *core.Fleet,
	dash telemetry.Dashboard,
	assistantReachable bool,
	assistantErr string,
	asstSummary map[string]any,
	vlTodaySpend float64,
) telemetry.OperationalHealth {
	dailySpend := max(readFloatFromMap(asstSummary, "daily_spend_usd"), vlTodaySpend)
	dailyCap := readFloatFromMap(asstSummary, "daily_soft_cap_usd")
	activeRuns := int(readFloatFromMap(asstSummary, "active_runs"))
	localLLMEnabled := readBoolFromMap(asstSummary, "local_llm_enabled")

	subsystems := []telemetry.SubsystemHealth{
		assistantDaemonHealth(assistantReachable, assistantErr, activeRuns, dailySpend, dailyCap),
		inferenceReliabilityHealth(dash.Totals),
		foregroundLatencyHealth(dash.Lanes),
		curatorSubsystemHealth(ctx, fleet),
		embedderSubsystemHealth(fleet),
		localLLMSubsystemHealth(localLLMEnabled, dash.Models),
	}

	overall := "healthy"
	var warnNames, failNames []string
	for _, s := range subsystems {
		switch s.Status {
		case "fail":
			overall = "unhealthy"
			failNames = append(failNames, s.Name)
		case "warn":
			if overall == "healthy" {
				overall = "degraded"
			}
			warnNames = append(warnNames, s.Name)
		}
	}
	if !assistantReachable {
		overall = "unhealthy"
	}

	summary := "All inference subsystems operating normally"
	switch {
	case len(failNames) > 0:
		summary = "Unhealthy: " + strings.Join(failNames, ", ")
	case len(warnNames) > 0:
		summary = "Degraded: " + strings.Join(warnNames, ", ")
	case dash.Totals.Calls == 0:
		summary = "No inference calls recorded in this window"
	}

	return telemetry.OperationalHealth{
		Status:             overall,
		Summary:            summary,
		AssistantReachable: assistantReachable,
		AssistantError:     assistantErr,
		DailySpendUSD:      dailySpend,
		DailySoftCapUSD:    dailyCap,
		ActiveRuns:         activeRuns,
		Subsystems:         subsystems,
	}
}

func assistantDaemonHealth(reachable bool, errText string, activeRuns int, dailySpend, dailyCap float64) telemetry.SubsystemHealth {
	if !reachable {
		return telemetry.SubsystemHealth{
			Name:   "Assistant Daemon",
			Status: "fail",
			Detail: cmp.Or(errText, "assistant daemon unreachable"),
			Metric: "offline",
		}
	}
	status := "ok"
	detail := fmt.Sprintf("%d active run(s)", activeRuns)
	if dailyCap > 0 {
		detail += fmt.Sprintf(" · $%.4f / $%.2f daily cap", dailySpend, dailyCap)
		if dailySpend >= dailyCap {
			status = "warn"
		}
	}
	return telemetry.SubsystemHealth{
		Name:   "Assistant Daemon",
		Status: status,
		Detail: detail,
		Metric: fmt.Sprintf("%d active", activeRuns),
	}
}

func inferenceReliabilityHealth(totals telemetry.MetricGroup) telemetry.SubsystemHealth {
	if totals.Calls == 0 {
		return telemetry.SubsystemHealth{
			Name:   "Inference Reliability",
			Status: "ok",
			Detail: "No calls in selected window",
			Metric: "0 calls",
		}
	}
	failures := totals.ErrorCalls + totals.TimeoutCalls
	status := "ok"
	if totals.ErrorRatePct >= 10 {
		status = "fail"
	} else if totals.ErrorRatePct >= 2 {
		status = "warn"
	}
	return telemetry.SubsystemHealth{
		Name:   "Inference Reliability",
		Status: status,
		Detail: fmt.Sprintf("%d/%d failed or timed out (%d timeouts, %d fallbacks)", failures, totals.Calls, totals.TimeoutCalls, totals.FallbackCalls),
		Metric: fmt.Sprintf("%.1f%% err", totals.ErrorRatePct),
	}
}

func foregroundLatencyHealth(lanes []telemetry.LaneProfile) telemetry.SubsystemHealth {
	var fg telemetry.LaneProfile
	for _, l := range lanes {
		if l.Lane == "foreground" {
			fg = l
			break
		}
	}
	if fg.Calls == 0 {
		return telemetry.SubsystemHealth{
			Name:   "Foreground Latency",
			Status: "ok",
			Detail: "No foreground calls in window",
			Metric: "—",
		}
	}
	status := "ok"
	if fg.P95MS >= 15000 {
		status = "fail"
	} else if fg.P95MS >= 8000 {
		status = "warn"
	}
	detail := fmt.Sprintf("p50 %dms · p95 %dms across %d call(s)", fg.P50MS, fg.P95MS, fg.Calls)
	if fg.TTFTP95MS > 0 {
		detail += fmt.Sprintf(" · TTFT p95 %dms", fg.TTFTP95MS)
	}
	return telemetry.SubsystemHealth{
		Name:   "Foreground Latency",
		Status: status,
		Detail: detail,
		Metric: fmt.Sprintf("p95 %dms", fg.P95MS),
	}
}

func curatorSubsystemHealth(ctx context.Context, fleet *core.Fleet) telemetry.SubsystemHealth {
	if fleet == nil || fleet.Reflector == nil {
		return telemetry.SubsystemHealth{Name: "Memory Reflector", Status: "off", Detail: "Not initialized", Metric: "off"}
	}
	st := fleet.Reflector.Status(ctx)
	if !st.Enabled {
		detail := "Disabled"
		if st.Configured {
			detail = "Configured (disabled)"
		}
		return telemetry.SubsystemHealth{Name: "Memory Reflector", Status: "off", Detail: detail, Metric: "off"}
	}
	status := "ok"
	detail := fmt.Sprintf("%s · %d unreflected · %d failed", st.Model, st.UnreflectedObservations, st.FailedJobs)
	if st.LastError != "" || st.FailedJobs > 0 {
		status = "warn"
		if st.LastError != "" {
			detail = st.LastError
		}
	}
	return telemetry.SubsystemHealth{
		Name:   "Memory Reflector",
		Status: status,
		Detail: detail,
		Metric: fmt.Sprintf("%d obs", st.UnreflectedObservations),
	}
}

func embedderSubsystemHealth(fleet *core.Fleet) telemetry.SubsystemHealth {
	if fleet == nil || fleet.Embedder == nil {
		return telemetry.SubsystemHealth{Name: "Memory Embedder", Status: "off", Detail: "Not initialized", Metric: "off"}
	}
	st := fleet.Embedder.Status()
	if !st.Enabled {
		return telemetry.SubsystemHealth{Name: "Memory Embedder", Status: "off", Detail: "Disabled", Metric: "off"}
	}
	status := "ok"
	detail := fmt.Sprintf("%s · %d/%d embedded (%d pending)", st.Model, st.EmbeddedCount, st.TotalCount, st.PendingCount)
	if st.LastError != "" {
		status = "warn"
		detail = st.LastError
	}
	return telemetry.SubsystemHealth{
		Name:   "Memory Embedder",
		Status: status,
		Detail: detail,
		Metric: fmt.Sprintf("%d/%d", st.EmbeddedCount, st.TotalCount),
	}
}

func localLLMSubsystemHealth(enabled bool, models []telemetry.ModelProfile) telemetry.SubsystemHealth {
	var localCalls, localErrs int
	for _, m := range models {
		if !m.IsLocal {
			continue
		}
		localCalls += m.Calls
		localErrs += m.ErrorCalls + m.TimeoutCalls
	}
	if !enabled && localCalls == 0 {
		return telemetry.SubsystemHealth{Name: "Local LLM", Status: "off", Detail: "Disabled", Metric: "off"}
	}
	status := "ok"
	if localCalls > 0 {
		errPct := float64(localErrs) * 100 / float64(localCalls)
		if errPct >= 20 {
			status = "fail"
		} else if errPct >= 5 {
			status = "warn"
		}
	}
	return telemetry.SubsystemHealth{
		Name:   "Local LLM",
		Status: status,
		Detail: fmt.Sprintf("%d local call(s), %d failure(s)", localCalls, localErrs),
		Metric: fmt.Sprintf("%d calls", localCalls),
	}
}

func decodeVLInferenceCall(row map[string]any) telemetry.InferenceCall {
	return telemetry.InferenceCall{
		Source:           rowStr(row, "service"),
		CreatedAt:        rowStr(row, "_time"),
		Lane:             rowStr(row, "lane"),
		Module:           rowStr(row, "module"),
		Stream:           rowStr(row, "stream"),
		CallKind:         rowStr(row, "call_kind"),
		Provider:         rowStr(row, "provider"),
		UpstreamProvider: rowStr(row, "upstream_provider"),
		Model:            rowStr(row, "model"),
		ChannelID:        rowStr(row, "channel_id"),
		TopicID:          rowStr(row, "topic_id"),
		RoundNum:         int(rowInt(row, "round_num")),
		IsLocal:          rowBool(row, "is_local"),
		IsFallback:       rowBool(row, "is_fallback"),
		Status:           rowStr(row, "status"),
		HTTPStatus:       int(rowInt(row, "http_status")),
		FinishReason:     rowStr(row, "finish_reason"),
		ErrorText:        rowStr(row, "error_text"),
		DurationMS:       rowInt(row, "duration_ms"),
		TTFTMS:           rowInt(row, "ttft_ms"),
		PromptTokens:     int(rowInt(row, "prompt_tokens")),
		CachedTokens:     int(rowInt(row, "cached_tokens")),
		CompletionTokens: int(rowInt(row, "completion_tokens")),
		ReasoningTokens:  int(rowInt(row, "reasoning_tokens")),
		CostUSD:          rowFloat(row, "cost_usd"),
	}
}

func rowStr(row map[string]any, key string) string {
	v, ok := row[key]
	if !ok || v == nil {
		return ""
	}
	s, ok := v.(string)
	if ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func rowInt(row map[string]any, key string) int64 {
	v, ok := row[key]
	if !ok || v == nil {
		return 0
	}
	switch x := v.(type) {
	case float64:
		return int64(x)
	case int64:
		return x
	case int:
		return int64(x)
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		if err == nil {
			return n
		}
		if f, fErr := strconv.ParseFloat(strings.TrimSpace(x), 64); fErr == nil {
			return int64(f)
		}
	}
	return 0
}

func rowFloat(row map[string]any, key string) float64 {
	v, ok := row[key]
	if !ok || v == nil {
		return 0
	}
	switch x := v.(type) {
	case float64:
		return x
	case int64:
		return float64(x)
	case int:
		return float64(x)
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f
	}
	return 0
}

func rowBool(row map[string]any, key string) bool {
	v, ok := row[key]
	if !ok || v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		b, _ := strconv.ParseBool(strings.TrimSpace(x))
		return b
	case float64:
		return x != 0
	}
	return false
}

func readFloatFromMap(m map[string]any, key string) float64 {
	if m == nil {
		return 0
	}
	return rowFloat(m, key)
}

func readBoolFromMap(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	return rowBool(m, key)
}
