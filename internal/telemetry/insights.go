package telemetry

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

func buildInsights(totals MetricGroup, lanes []LaneProfile, streams []StreamProfile, models []ModelProfile, calls []InferenceCall) []Insight {
	var out []Insight
	out = append(out, backgroundSpendInsight(totals, lanes, streams)...)
	out = append(out, streamInsights(streams)...)
	out = append(out, modelReliabilityInsights(models, streams)...)
	out = append(out, roundAmplificationInsights(calls)...)

	sevRank := map[string]int{"danger": 0, "warn": 1, "info": 2}
	slices.SortStableFunc(out, func(a, b Insight) int {
		return cmp.Compare(sevRank[a.Severity], sevRank[b.Severity])
	})
	if len(out) > 6 {
		out = out[:6]
	}
	if out == nil {
		return []Insight{}
	}
	return out
}

func backgroundSpendInsight(totals MetricGroup, lanes []LaneProfile, streams []StreamProfile) []Insight {
	if totals.CostUSD < 0.05 {
		return nil
	}
	var bg LaneProfile
	for _, l := range lanes {
		if l.Lane == "background" {
			bg = l
			break
		}
	}
	if bg.CostSharePct <= 50 {
		return nil
	}
	topStream := ""
	topCost := -1.0
	topModule := ""
	for _, s := range streams {
		if s.Lane == "background" && s.CostUSD > topCost {
			topCost = s.CostUSD
			topStream = s.Stream
			topModule = s.Module
		}
	}
	detail := fmt.Sprintf("Background streams represent %.1f%% ($%.4f) of window spend.", bg.CostSharePct, bg.CostUSD)
	if topStream != "" {
		detail += fmt.Sprintf(" Highest driver: %s ($%.4f across %d calls).", topStream, topCost, findStreamCalls(streams, topStream))
	}
	return []Insight{{
		Severity: "warn",
		Category: "cost",
		Title:    "Background inference drives majority of spend",
		Detail:   detail,
		Module:   topModule,
		Stream:   topStream,
	}}
}

func findStreamCalls(streams []StreamProfile, name string) int {
	for _, s := range streams {
		if s.Stream == name {
			return s.Calls
		}
	}
	return 0
}

func streamInsights(streams []StreamProfile) []Insight {
	var out []Insight
	for _, s := range streams {
		if s.CallKind != "embedding" && s.LocalCalls < s.Calls && s.Calls >= 3 && s.PromptTokens >= 25000 && s.CacheHitPct < 30 {
			out = append(out, Insight{
				Severity: "info",
				Category: "cache",
				Title:    fmt.Sprintf("Low prompt cache hit rate on %s", s.Stream),
				Detail:   fmt.Sprintf("%.1f%% cached across %d prompt tokens (%d calls). Stabilize system/tool prefixes or check cache breakpoints.", s.CacheHitPct, s.PromptTokens, s.Calls),
				Module:   s.Module,
				Stream:   s.Stream,
				Model:    s.TopModel,
			})
		}
		failures := s.ErrorCalls + s.TimeoutCalls
		if failures >= 2 && s.ErrorRatePct >= 5 {
			sev := "warn"
			if s.ErrorRatePct >= 15 {
				sev = "danger"
			}
			out = append(out, Insight{
				Severity: sev,
				Category: "reliability",
				Title:    fmt.Sprintf("Elevated failures on %s", s.Stream),
				Detail:   fmt.Sprintf("%d/%d calls failed or timed out (%.1f%%). Latest: %s", failures, s.Calls, s.ErrorRatePct, cmp.Or(s.LastError, "error")),
				Module:   s.Module,
				Stream:   s.Stream,
				Model:    s.TopModel,
			})
		}
		isCriticalRoute := strings.HasPrefix(s.Stream, "routing.") || s.Stream == "topics.classify"
		if isCriticalRoute && s.Calls >= 3 && s.P95MS >= 1500 {
			out = append(out, Insight{
				Severity: "warn",
				Category: "latency",
				Title:    fmt.Sprintf("Slow foreground gating on %s", s.Stream),
				Detail:   fmt.Sprintf("p95 latency is %dms (p50 %dms) across %d calls, delaying user message start.", s.P95MS, s.P50MS, s.Calls),
				Module:   s.Module,
				Stream:   s.Stream,
				Model:    s.TopModel,
			})
		}
	}
	return out
}

func modelReliabilityInsights(models []ModelProfile, streams []StreamProfile) []Insight {
	streamWithErr := make(map[string]bool, len(streams))
	for _, s := range streams {
		if s.ErrorCalls+s.TimeoutCalls >= 2 && s.ErrorRatePct >= 5 {
			streamWithErr[s.TopModel] = true
		}
	}
	var out []Insight
	for _, m := range models {
		failures := m.ErrorCalls + m.TimeoutCalls
		if failures >= 2 && m.ErrorRatePct >= 5 && !streamWithErr[m.Model] {
			out = append(out, Insight{
				Severity: "warn",
				Category: "reliability",
				Title:    fmt.Sprintf("Elevated error rate on model %s", m.Model),
				Detail:   fmt.Sprintf("%d/%d calls failed or timed out (%.1f%%). Latest: %s", failures, m.Calls, m.ErrorRatePct, cmp.Or(m.LastError, "error")),
				Model:    m.Model,
			})
		}
		if m.FallbackCalls >= 2 && m.Calls > 0 && float64(m.FallbackCalls)*100/float64(m.Calls) >= 10 {
			out = append(out, Insight{
				Severity: "warn",
				Category: "reliability",
				Title:    fmt.Sprintf("Frequent fallbacks involving %s", m.Model),
				Detail:   fmt.Sprintf("%d/%d calls were fallback retries, indicating upstream instability or truncation on primary models.", m.FallbackCalls, m.Calls),
				Model:    m.Model,
			})
		}
	}
	return out
}

func roundAmplificationInsights(calls []InferenceCall) []Insight {
	type chatStats struct {
		totalCalls int
		highRounds int
		cost       float64
		module     string
	}
	byStream := make(map[string]*chatStats)
	for _, c := range calls {
		if !strings.HasPrefix(c.Stream, "chat.") {
			continue
		}
		st, ok := byStream[c.Stream]
		if !ok {
			st = &chatStats{module: c.Module}
			byStream[c.Stream] = st
		}
		st.totalCalls++
		st.cost += c.CostUSD
		if c.RoundNum >= 5 {
			st.highRounds++
		}
	}
	var out []Insight
	for stream, st := range byStream {
		if st.totalCalls >= 4 && st.highRounds >= 2 && float64(st.highRounds)*100/float64(st.totalCalls) >= 25 {
			out = append(out, Insight{
				Severity: "info",
				Category: "cost",
				Title:    fmt.Sprintf("High multi-round amplification in %s", stream),
				Detail:   fmt.Sprintf("%d/%d calls occurred at round >= 5 (total stream spend $%.4f). Consider tighter tool loops or prompt caching.", st.highRounds, st.totalCalls, st.cost),
				Module:   st.module,
				Stream:   stream,
			})
		}
	}
	return out
}
