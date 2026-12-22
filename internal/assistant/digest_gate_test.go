package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestDigestGateWithholdsPureTelemetryWithoutCallingStage2(t *testing.T) {
	t.Parallel()
	stage2Calls := 0
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			stage2Calls++
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{}})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Triage.CompactionMode = CompactionModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 4001, Type: "agent.heartbeat", Severity: "info", Source: "agent",
		Subject: "agent:sess-1", Title: "heartbeat",
	}, now)

	eng.RunTriageSweep(t.Context(), now.Add(2*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	if stage2Calls != 0 {
		t.Fatalf("expected 0 Stage 2 LLM calls for pure telemetry heartbeat, got %d", stage2Calls)
	}
	page, err := eng.store.ListDigestPacketsPage(DigestListOptions{Outcome: TriageOutcomeDigestOnly, Limit: 10})
	if err != nil || len(page.Items) != 1 || page.DigestOnlyCount != 1 {
		t.Fatalf("expected 1 digest_only packet, got %+v err=%v", page, err)
	}
}

func TestDigestJevGroupingAndReadinessGate(t *testing.T) {
	t.Parallel()
	var mode string
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/alpha/decisions"):
			var req struct {
				Questions map[string]struct {
					Criteria map[string]string `json:"criteria"`
				} `json:"questions"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if q, ok := req.Questions["target_digest"]; ok {
				target := "new_digest"
				if mode == "attach" {
					for k := range q.Criteria {
						if k != "new_digest" {
							target = k
							break
						}
					}
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"answers": map[string]any{
						"target_digest": map[string]any{
							"choice":        target,
							"confidence":    0.92,
							"probabilities": map[string]float64{target: 0.92, "new_digest": 0.08},
						},
					},
				})
				return
			}
			if _, ok := req.Questions["triage_readiness"]; ok {
				val := "show_to_triage"
				if mode == "keep" {
					val = "keep_in_digest"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"answers": map[string]any{
						"triage_readiness": map[string]any{
							"choice":        val,
							"confidence":    0.93,
							"probabilities": map[string]float64{val: 0.93},
						},
					},
				})
				return
			}
			http.Error(w, "unknown question", http.StatusBadRequest)
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			t.Error("unexpected Stage 2 call during gate keep test")
		}
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Models.Decision = "typesafe/jev"
	cfg.Events.Triage.CompactionMode = CompactionModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC)
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 5001, Type: "slack.message", Severity: "info", Source: "plugin:slacker",
		Subject: "slack:T1:C1:100.1", Title: "ISO drawing thread", Summary: "Jayson asked about weld errors",
	}, now)

	// Second event has a different subject/trace_key; Jev groups it into the open Digest.
	mode = "attach"
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 5002, Type: "slack.message", Severity: "info", Source: "plugin:slacker",
		Subject: "slack:T1:C1:100.2", Title: "Follow-up on ISO drawing", Summary: "Pressed P to place on canvas",
	}, now.Add(2*time.Second))

	collecting, err := eng.store.ListOpenCollectingPackets("slack", 10)
	if err != nil || len(collecting) != 1 || collecting[0].EventCount != 2 {
		t.Fatalf("expected Jev to group 2 events into 1 open collecting digest, got %+v err=%v", collecting, err)
	}

	// Gate withholds packet when Jev returns keep_in_digest with prob >= 0.85.
	mode = "keep"
	eng.RunTriageSweep(t.Context(), now.Add(2*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	page, err := eng.store.ListDigestPacketsPage(DigestListOptions{Outcome: TriageOutcomeDigestOnly, Limit: 10})
	if err != nil || page.DigestOnlyCount != 1 {
		t.Fatalf("expected readiness gate to mark packet digest_only, got %+v err=%v", page, err)
	}
}
