package telemetry

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestParseWindowAndHelpers(t *testing.T) {
	cases := []struct {
		raw        string
		wantLabel  string
		wantDur    time.Duration
		wantBucket time.Duration
	}{
		{"1h", "1h", time.Hour, 5 * time.Minute},
		{"6h", "6h", 6 * time.Hour, 30 * time.Minute},
		{"24h", "24h", 24 * time.Hour, time.Hour},
		{"7d", "7d", 7 * 24 * time.Hour, 6 * time.Hour},
		{"30d", "30d", 30 * 24 * time.Hour, 24 * time.Hour},
		{"unknown", "24h", 24 * time.Hour, time.Hour},
	}
	for _, tc := range cases {
		lbl, dur, b := ParseWindow(tc.raw)
		if lbl != tc.wantLabel || dur != tc.wantDur || b != tc.wantBucket {
			t.Fatalf("ParseWindow(%q) = (%q,%v,%v), want (%q,%v,%v)", tc.raw, lbl, dur, b, tc.wantLabel, tc.wantDur, tc.wantBucket)
		}
	}

	if got := ClassifyErrorStatus(context.Background(), context.DeadlineExceeded); got != "timeout" {
		t.Fatalf("expected timeout, got %q", got)
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := ClassifyErrorStatus(canceledCtx, errors.New("aborted")); got != "canceled" {
		t.Fatalf("expected canceled, got %q", got)
	}
	if got := ClassifyErrorStatus(context.Background(), errors.New("boom")); got != "error" {
		t.Fatalf("expected error, got %q", got)
	}

	if got := InferProviderName("http://127.0.0.1:11434/v1", true, ""); got != "ollama" {
		t.Fatalf("expected ollama, got %q", got)
	}
	if got := InferProviderName("https://openrouter.ai/api/v1", false, ""); got != "openrouter" {
		t.Fatalf("expected openrouter, got %q", got)
	}
	if got := InferProviderName("https://api.openai.com/v1", false, ""); got != "openai" {
		t.Fatalf("expected openai, got %q", got)
	}
	if got := InferProviderName("http://127.0.0.1:8000/v1", true, ""); got != "local" {
		t.Fatalf("expected local, got %q", got)
	}

	if got := TruncateError("  hello   world  ", 8); got != "hello w…" {
		t.Fatalf("TruncateError got %q", got)
	}
}

func TestMergeQuickSummaries(t *testing.T) {
	a := QuickSummary{
		Calls:             10,
		CostUSD:           0.15,
		ForegroundCostUSD: 0.10,
		BackgroundCostUSD: 0.05,
		ErrorCount:        1,
		TimeoutCount:      1,
		AvgDurationMS:     1000,
	}
	b := QuickSummary{
		Calls:             30,
		CostUSD:           0.05,
		ForegroundCostUSD: 0,
		BackgroundCostUSD: 0.05,
		ErrorCount:        3,
		TimeoutCount:      0,
		AvgDurationMS:     200,
	}
	m := MergeQuickSummaries(a, b)
	if m.Calls != 40 || m.ErrorCount != 4 || m.TimeoutCount != 1 {
		t.Fatalf("unexpected counts: %+v", m)
	}
	if m.AvgDurationMS != 400 {
		t.Fatalf("expected weighted AvgDurationMS=400, got %d", m.AvgDurationMS)
	}
	if m.ErrorRatePct != 10 {
		t.Fatalf("expected ErrorRatePct=10, got %v", m.ErrorRatePct)
	}
	if m.CostUSD != 0.2 || m.BackgroundCostUSD != 0.1 {
		t.Fatalf("unexpected cost sum: %+v", m)
	}
}

func TestBuildDashboardAggregationFilteringAndInsights(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	ts := func(minsAgo int) string {
		return now.Add(-time.Duration(minsAgo) * time.Minute).Format(time.RFC3339)
	}

	calls := []InferenceCall{
		{
			ID: 1, Source: "assistant", CreatedAt: ts(30),
			Lane: "foreground", Module: "chat", Stream: "chat.web", CallKind: "stream_chat",
			Provider: "openrouter", UpstreamProvider: "Anthropic", Model: "anthropic/claude-sonnet-4.5",
			Status: "ok", DurationMS: 2200, TTFTMS: 200,
			PromptTokens: 10000, CachedTokens: 8000, CompletionTokens: 200, CostUSD: 0.02, RoundNum: 1,
		},
		{
			ID: 2, Source: "assistant", CreatedAt: ts(25),
			Lane: "foreground", Module: "routing", Stream: "routing.frontier_gate", CallKind: "decision",
			Provider: "openrouter", Model: "google/gemini-decision-1",
			Status: "ok", DurationMS: 1800, PromptTokens: 1000, CompletionTokens: 10, CostUSD: 0.001,
		},
		{
			ID: 3, Source: "assistant", CreatedAt: ts(20),
			Lane: "foreground", Module: "routing", Stream: "routing.frontier_gate", CallKind: "decision",
			Provider: "openrouter", Model: "google/gemini-decision-1",
			Status: "ok", DurationMS: 1900, PromptTokens: 1000, CompletionTokens: 10, CostUSD: 0.001,
		},
		{
			ID: 4, Source: "assistant", CreatedAt: ts(15),
			Lane: "foreground", Module: "routing", Stream: "routing.frontier_gate", CallKind: "decision",
			Provider: "openrouter", Model: "google/gemini-decision-1",
			Status: "ok", DurationMS: 1600, PromptTokens: 1000, CompletionTokens: 10, CostUSD: 0.001,
		},
		// Background observer with high spend, low cache hit, and 2 errors -> triggers cost, cache, reliability insights.
		{
			ID: 5, Source: "assistant", CreatedAt: ts(10),
			Lane: "background", Module: "memory_pipeline", Stream: "memory_pipeline.observer", CallKind: "complete_text",
			Provider: "openrouter", Model: "anthropic/claude-haiku-4.5",
			Status: "ok", DurationMS: 900, PromptTokens: 15000, CachedTokens: 1000, CompletionTokens: 300, CostUSD: 0.04,
		},
		{
			ID: 6, Source: "assistant", CreatedAt: ts(8),
			Lane: "background", Module: "memory_pipeline", Stream: "memory_pipeline.observer", CallKind: "complete_text",
			Provider: "openrouter", Model: "anthropic/claude-haiku-4.5",
			Status: "error", HTTPStatus: 502, ErrorText: "bad gateway", DurationMS: 400,
			PromptTokens: 15000, CachedTokens: 0, CompletionTokens: 0, CostUSD: 0.02, IsFallback: true,
		},
		{
			ID: 7, Source: "memory", CreatedAt: ts(5),
			Lane: "background", Module: "memory_curator", Stream: "memory_curator.curate", CallKind: "complete_text",
			Provider: "openrouter", Model: "anthropic/claude-haiku-4.5",
			Status: "timeout", ErrorText: "context deadline exceeded", DurationMS: 5000,
			PromptTokens: 2000, CachedTokens: 0, CompletionTokens: 0, CostUSD: 0.01, IsFallback: true,
		},
	}

	dash := BuildDashboard(calls, QueryOpts{Window: "1h", Now: now})
	if dash.Window != "1h" {
		t.Fatalf("expected window 1h, got %q", dash.Window)
	}
	if len(dash.Timeline) == 0 {
		t.Fatalf("expected non-empty timeline")
	}
	if dash.Totals.Calls != 7 || dash.Totals.ErrorCalls != 1 || dash.Totals.TimeoutCalls != 1 {
		t.Fatalf("unexpected totals: %+v", dash.Totals)
	}
	if dash.Totals.TTFTP50MS != 200 || dash.Totals.TokensPerSec != 100 {
		t.Fatalf("unexpected TTFT or tok/s: ttft_p50=%d tok_s=%v", dash.Totals.TTFTP50MS, dash.Totals.TokensPerSec)
	}
	if dash.Totals.P95MS != 5000 || dash.Totals.P50MS != 1800 {
		t.Fatalf("unexpected percentiles: p50=%d p95=%d", dash.Totals.P50MS, dash.Totals.P95MS)
	}
	if len(dash.Modules) != 4 {
		t.Fatalf("expected 4 modules, got %d", len(dash.Modules))
	}
	if len(dash.FailedCalls) != 2 {
		t.Fatalf("expected 2 failed calls, got %d", len(dash.FailedCalls))
	}
	if dash.SlowestCalls[0].ID != 7 {
		t.Fatalf("expected slowest call ID 7, got %d", dash.SlowestCalls[0].ID)
	}
	if len(dash.Insights) < 3 {
		t.Fatalf("expected at least 3 optimization insights, got %+v", dash.Insights)
	}

	// Filtering by lane should narrow totals/streams while preserving full filter options.
	fgDash := BuildDashboard(calls, QueryOpts{Window: "1h", Now: now, Lane: "foreground"})
	if fgDash.Totals.Calls != 4 {
		t.Fatalf("expected 4 foreground calls, got %d", fgDash.Totals.Calls)
	}
	if len(fgDash.Filters.Modules) != 4 {
		t.Fatalf("expected unfiltered module options (4), got %v", fgDash.Filters.Modules)
	}

	// Large call list truncation checks.
	var many []InferenceCall
	for i := range 70 {
		many = append(many, InferenceCall{
			ID: int64(i + 1), CreatedAt: ts(i % 50), Lane: "background", Module: "events", Stream: fmt.Sprintf("events.s%d", i%3),
			Model: "test/m", Status: "ok", DurationMS: int64(100 + i),
		})
	}
	manyDash := BuildDashboard(many, QueryOpts{Window: "1h", Now: now, Status: "ok"})
	if len(manyDash.RecentCalls) != 60 || len(manyDash.SlowestCalls) != 20 {
		t.Fatalf("unexpected list caps: recent=%d slowest=%d", len(manyDash.RecentCalls), len(manyDash.SlowestCalls))
	}
}
