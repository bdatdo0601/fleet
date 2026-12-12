package server

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

const maxInferenceQueryRows = 50000

func registerTelemetryRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	bridge *AssistantBridge,
	startedAt time.Time,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	registerMachineTelemetryRoutes(mux, fleet, startedAt, route)
	mux.HandleFunc("GET /v1/telemetry/inference", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		now := time.Now().UTC()
		winLabel, winDur, _ := telemetry.ParseWindow(q.Get("window"))
		sinceISO := now.Add(-winDur).Format(time.RFC3339)

		var allCalls []telemetry.InferenceCall
		var truncated bool

		assistantReachable := bridge != nil
		var assistantErr string
		var asstSummary map[string]any
		if bridge != nil {
			asstCalls, asstTrunc, err := bridge.InferenceCalls(r.Context(), sinceISO, maxInferenceQueryRows)
			if err != nil {
				assistantReachable = false
				assistantErr = err.Error()
			} else {
				allCalls = append(allCalls, asstCalls...)
				truncated = truncated || asstTrunc
			}
			if s, sErr := bridge.Summary(r.Context()); sErr == nil && s != nil {
				asstSummary = s
			} else if assistantErr == "" && sErr != nil {
				assistantReachable = false
				assistantErr = sErr.Error()
			}
		} else {
			assistantErr = "assistant bridge not configured"
		}

		if fleet != nil && fleet.Memory != nil {
			memCalls, memTrunc, err := fleet.Memory.ListInferenceCallsSince(sinceISO, maxInferenceQueryRows)
			if err == nil {
				allCalls = append(allCalls, memCalls...)
				truncated = truncated || memTrunc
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
		dash.Health = buildOperationalHealth(fleet, dash, assistantReachable, assistantErr, asstSummary)
		writeJSON(w, http.StatusOK, dash)
		return nil
	}))
}

func buildOperationalHealth(
	fleet *core.Fleet,
	dash telemetry.Dashboard,
	assistantReachable bool,
	assistantErr string,
	asstSummary map[string]any,
) telemetry.OperationalHealth {
	dailySpend := readFloatFromMap(asstSummary, "daily_spend_usd")
	dailyCap := readFloatFromMap(asstSummary, "daily_soft_cap_usd")
	activeRuns := int(readFloatFromMap(asstSummary, "active_runs"))
	localLLMEnabled := readBoolFromMap(asstSummary, "local_llm_enabled")

	subsystems := []telemetry.SubsystemHealth{
		assistantDaemonHealth(assistantReachable, assistantErr, activeRuns, dailySpend, dailyCap),
		inferenceReliabilityHealth(dash.Totals),
		foregroundLatencyHealth(dash.Lanes),
		curatorSubsystemHealth(fleet),
		embedderSubsystemHealth(fleet),
		localLLMSubsystemHealth(localLLMEnabled, dash.Models),
	}

	overall := "healthy"
	var warnNames []string
	var failNames []string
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
		detail += fmt.Sprintf(" · $%.3f / $%.2f daily cap", dailySpend, dailyCap)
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

func curatorSubsystemHealth(fleet *core.Fleet) telemetry.SubsystemHealth {
	if fleet == nil || fleet.Curator == nil {
		return telemetry.SubsystemHealth{Name: "Memory Curator", Status: "off", Detail: "Not initialized", Metric: "off"}
	}
	st := fleet.Curator.Status()
	if !st.Enabled {
		detail := "Disabled"
		if st.Configured {
			detail = "Configured (disabled)"
		}
		return telemetry.SubsystemHealth{Name: "Memory Curator", Status: "off", Detail: detail, Metric: "off"}
	}
	status := "ok"
	detail := fmt.Sprintf("%s · %d pending · %d failed", st.Model, st.PendingJobs, st.FailedJobs)
	if st.LastError != "" || st.FailedJobs > 0 {
		status = "warn"
		if st.LastError != "" {
			detail = st.LastError
		}
	}
	return telemetry.SubsystemHealth{
		Name:   "Memory Curator",
		Status: status,
		Detail: detail,
		Metric: fmt.Sprintf("%d queued", st.PendingJobs),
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
	var errPct float64
	if localCalls > 0 {
		errPct = float64(localErrs) * 100 / float64(localCalls)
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

func extractQuickSummary(raw any) telemetry.QuickSummary {
	switch v := raw.(type) {
	case telemetry.QuickSummary:
		return v
	case *telemetry.QuickSummary:
		if v != nil {
			return *v
		}
	case map[string]any:
		encoded, err := json.Marshal(v)
		if err == nil {
			var out telemetry.QuickSummary
			if json.Unmarshal(encoded, &out) == nil {
				return out
			}
		}
	}
	return telemetry.QuickSummary{}
}

func readFloatFromMap(m map[string]any, key string) float64 {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	}
	return 0
}

func readBoolFromMap(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	b, _ := m[key].(bool)
	return b
}
