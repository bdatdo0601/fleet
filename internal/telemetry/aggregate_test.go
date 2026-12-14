package telemetry

import (
	"testing"
	"time"
)

func TestBuildDashboardAggregationAndInsights(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	calls := []InferenceCall{
		{
			ID:               1,
			Source:           "assistant",
			CreatedAt:        now.Add(-10 * time.Minute).Format(time.RFC3339Nano),
			Lane:             "foreground",
			Module:           "assistant",
			Stream:           "chat_reply",
			CallKind:         "stream_chat",
			Provider:         "openrouter",
			UpstreamProvider: "Anthropic",
			Model:            "anthropic/claude-sonnet-4",
			Status:           "ok",
			DurationMS:       400,
			TTFTMS:           120,
			PromptTokens:     1000,
			CachedTokens:     500,
			CompletionTokens: 200,
			CostUSD:          0.05,
		},
		{
			ID:               2,
			Source:           "memory",
			CreatedAt:        now.Add(-5 * time.Minute).Format(time.RFC3339Nano),
			Lane:             "background",
			Module:           "memory",
			Stream:           "curate",
			CallKind:         "chat",
			Provider:         "openrouter",
			Model:            "anthropic/claude-sonnet-4",
			IsFallback:       true,
			Status:           "error",
			DurationMS:       2200,
			PromptTokens:     500,
			CompletionTokens: 0,
			CostUSD:          0.25,
			ErrorText:        "rate limited",
		},
		{
			ID:               3,
			Source:           "assistant",
			CreatedAt:        now.Add(-2 * time.Minute).Format(time.RFC3339Nano),
			Lane:             "probe",
			Module:           "assistant",
			Stream:           "health_probe",
			CallKind:         "chat",
			Provider:         "ollama",
			Model:            "qwen3:8b",
			IsLocal:          true,
			Status:           "ok",
			DurationMS:       100,
			PromptTokens:     100,
			CompletionTokens: 20,
			CostUSD:          0,
		},
	}

	dash := BuildDashboard(calls, QueryOpts{Window: "24h", Now: now, Truncated: true})
	if !dash.Truncated || dash.TotalScanned != 3 {
		t.Fatalf("unexpected header metadata: truncated=%v total=%d", dash.Truncated, dash.TotalScanned)
	}
	if dash.Totals.Calls != 3 || dash.Totals.OKCalls != 2 || dash.Totals.ErrorCalls != 1 || dash.Totals.FallbackCalls != 1 || dash.Totals.LocalCalls != 1 {
		t.Fatalf("unexpected totals: %+v", dash.Totals)
	}
	if dash.Totals.CostUSD < 0.299 || dash.Totals.CostUSD > 0.301 {
		t.Fatalf("expected cost 0.30, got %v", dash.Totals.CostUSD)
	}
	if dash.Totals.P50MS != 400 || dash.Totals.MaxMS != 2200 || dash.Totals.TTFTP50MS != 120 {
		t.Fatalf("unexpected percentiles: %+v", dash.Totals)
	}
	if len(dash.FallbackCalls) != 1 || dash.FallbackCalls[0].ID != 2 {
		t.Fatalf("expected 1 fallback call, got %+v", dash.FallbackCalls)
	}
	if len(dash.FailedCalls) != 1 || dash.FailedCalls[0].ErrorText != "rate limited" {
		t.Fatalf("expected 1 failed call, got %+v", dash.FailedCalls)
	}
	if len(dash.Streams) != 3 || len(dash.Models) != 2 || len(dash.Insights) == 0 {
		t.Fatalf("expected streams/models/insights populated: streams=%d models=%d insights=%d", len(dash.Streams), len(dash.Models), len(dash.Insights))
	}
}
