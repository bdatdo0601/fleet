package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func TestTelemetryInferenceEndpointAndOverviewSummary(t *testing.T) {
	f, eng, bridge, srv, _ := setupTestAssistantServer(t)
	f.AdminToken = "test-admin-secret-telemetry-0123456"

	now := time.Now().UTC()
	if err := eng.Store().RecordInferenceCall(telemetry.InferenceCall{
		CreatedAt:        now.Add(-5 * time.Minute).Format(time.RFC3339),
		Lane:             "foreground",
		Module:           "chat",
		Stream:           "chat.web",
		CallKind:         "stream_chat",
		Provider:         "openrouter",
		UpstreamProvider: "Anthropic",
		Model:            "anthropic/claude-sonnet-4.5",
		Status:           "ok",
		DurationMS:       1400,
		TTFTMS:           220,
		PromptTokens:     4000,
		CachedTokens:     3000,
		CompletionTokens: 120,
		CostUSD:          0.015,
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.Memory.RecordInferenceCall(telemetry.InferenceCall{
		CreatedAt:        now.Add(-2 * time.Minute).Format(time.RFC3339),
		Lane:             "background",
		Module:           "memory_curator",
		Stream:           "memory_curator.curate",
		CallKind:         "complete_text",
		Provider:         "openrouter",
		Model:            "anthropic/claude-haiku-4.5",
		Status:           "error",
		HTTPStatus:       502,
		ErrorText:        "bad gateway",
		DurationMS:       450,
		PromptTokens:     500,
		CompletionTokens: 0,
		CostUSD:          0.002,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Unauthenticated request is rejected when AdminToken is set.
	st, _, _ := doRawReq(t, srv.URL+"/v1/telemetry/inference", http.MethodGet, "", nil, "")
	if st != http.StatusUnauthorized {
		t.Fatalf("expected 401 without admin token, got %d", st)
	}

	// 2. Admin GET /v1/telemetry/inference merges assistant + memory records and builds operational health.
	headers := map[string]string{adminTokenHeader: f.AdminToken}
	st, _, body := doRawReq(t, srv.URL+"/v1/telemetry/inference?window=24h", http.MethodGet, "", headers, "")
	if st != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", st, body)
	}
	var dash telemetry.Dashboard
	if err := json.Unmarshal(body, &dash); err != nil {
		t.Fatal(err)
	}
	if dash.Totals.Calls != 2 || dash.Totals.ErrorCalls != 1 {
		t.Fatalf("unexpected totals: %+v", dash.Totals)
	}
	if !dash.Health.AssistantReachable {
		t.Fatalf("expected AssistantReachable=true, got %+v", dash.Health)
	}
	if dash.Health.Status != "unhealthy" {
		// 50% error rate (1/2) triggers fail reliability threshold.
		t.Fatalf("expected unhealthy due to 50%% error rate, got %q (%+v)", dash.Health.Status, dash.Health.Subsystems)
	}

	// 3. Filtering by lane narrows results.
	st, _, body = doRawReq(t, srv.URL+"/v1/telemetry/inference?window=24h&lane=foreground", http.MethodGet, "", headers, "")
	if st != http.StatusOK {
		t.Fatalf("expected 200 on filtered query, got %d", st)
	}
	var fgDash telemetry.Dashboard
	if err := json.Unmarshal(body, &fgDash); err != nil {
		t.Fatal(err)
	}
	if fgDash.Totals.Calls != 1 || fgDash.Modules[0].Module != "chat" {
		t.Fatalf("unexpected filtered dashboard: %+v", fgDash)
	}

	// 4. Overview includes merged 24h telemetry rollup for admin.
	st, _, ovBody := doRawReq(t, srv.URL+"/v1/overview", http.MethodGet, "", headers, "")
	if st != http.StatusOK {
		t.Fatalf("expected 200 for /v1/overview, got %d", st)
	}
	var ov struct {
		Telemetry telemetry.QuickSummary `json:"telemetry"`
	}
	if err := json.Unmarshal(ovBody, &ov); err != nil {
		t.Fatal(err)
	}
	if ov.Telemetry.Calls != 2 || ov.Telemetry.ErrorCount != 1 {
		t.Fatalf("unexpected overview telemetry summary: %+v", ov.Telemetry)
	}

	// 5. Graceful degradation when assistant bridge socket is unreachable.
	badBridge := NewAssistantBridge(AssistantBridgeOpts{SocketPath: "/nonexistent/assistant.sock"})
	_ = bridge
	degradedSrv := httptest.NewServer(NewHandler(f, true, badBridge))
	defer degradedSrv.Close()

	st, _, degBody := doRawReq(t, degradedSrv.URL+"/v1/telemetry/inference?window=24h", http.MethodGet, "", headers, "")
	if st != http.StatusOK {
		t.Fatalf("expected 200 even when assistant bridge unreachable, got %d: %s", st, degBody)
	}
	var degDash telemetry.Dashboard
	if err := json.Unmarshal(degBody, &degDash); err != nil {
		t.Fatal(err)
	}
	if degDash.Health.AssistantReachable || degDash.Health.Status != "unhealthy" || degDash.Totals.Calls != 1 {
		t.Fatalf("expected degraded memory-only dashboard when assistant unreachable, got %+v", degDash)
	}
}
