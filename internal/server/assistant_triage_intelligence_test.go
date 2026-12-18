package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func openTestTriageIntelligenceServer(t *testing.T) (*assistant.Engine, *httptest.Server) {
	t.Helper()
	tmp := t.TempDir()
	eng, err := assistant.Open(
		filepath.Join(tmp, "assistant.db"),
		filepath.Join(tmp, "assistant.json"),
		filepath.Join(tmp, "vault"),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	mux := http.NewServeMux()
	route := func(_ bool, fn func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if err := fn(w, r, &registry.Device{Name: "admin-mac", Grp: "admin"}); err != nil {
				handleError(w, r, err, false)
			}
		}
	}
	registerAssistantTriageAndRuleRoutes(mux, eng, route)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return eng, srv
}

func TestAssistantTriageIntelligenceAndPolicyRoutes(t *testing.T) {
	t.Parallel()

	eng, srv := openTestTriageIntelligenceServer(t)

	// Configure a fake OpenRouter endpoint for manual policy distillation.
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "cmp-distill-http",
			"choices": []map[string]any{{
				"index":         0,
				"finish_reason": "stop",
				"message": map[string]any{
					"role":    "assistant",
					"content": "# Triage Editorial Policy\n\n## Noise & Mute Guidance\n- Demote low-engagement marketing digests.\n",
				},
			}},
		})
	}))
	defer llmSrv.Close()

	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	pkt, _, err := eng.Store().AppendEventToDigestPacket(assistant.AppendDigestEventInput{
		TraceKey:         "rss:example.com:post-1",
		Category:         "rss",
		Subject:          "interest:example",
		SuggestedChannel: "general",
		Title:            "Weekly digest",
		Severity:         "info",
		RawEvent: assistant.DigestRawEvent{
			RawEventID: 901,
			EventType:  "rss.synced",
			Source:     "rss",
			Title:      "Weekly digest",
			CreatedAt:  now.Format(time.RFC3339),
		},
		Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Record one surfaced Briefing and user snooze feedback so precision populates.
	br, err := eng.Store().CreateBriefingItem(assistant.BriefingItem{
		ID:         "br-rss-sig-1",
		ChannelID:  "general",
		TraceKey:   pkt.TraceKey,
		Category:   "rss",
		Archetype:  "rolling_digest",
		RollingKey: "rss:" + now.Format("2006-01-02"),
		Subject:    pkt.Subject,
		State:      assistant.BriefingStateActive,
		Urgency:    "fyi",
		Headline:   "Weekly digest",
	}, pkt.ID, assistant.BriefingDigestRoleCreated)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Store().RecordEventDecision(assistant.EventDecision{
		BriefingID: br.ID,
		DigestID:   pkt.ID,
		Stage:      assistant.DecisionStageUser,
		Outcome:    "snoozed",
		ActorType:  assistant.ActorTypeUser,
		ActorID:    "user",
		CreatedAt:  now.Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	// 1. GET /v1/assistant/triage/intelligence
	st, _, intelBody := doRawReq(t, srv.URL+"/v1/assistant/triage/intelligence?window_days=30", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("expected 200 on GET intelligence, got %d: %s", st, intelBody)
	}
	var intel assistant.TriageIntelligenceOverview
	if err := json.Unmarshal(intelBody, &intel); err != nil {
		t.Fatal(err)
	}
	if len(intel.StreamProfiles) == 0 || len(intel.SourceSignals) == 0 {
		t.Fatalf("expected stream_profiles and source_signals populated, got %+v", intel)
	}

	// 2. GET /v1/assistant/triage/digests/{id} hydrates source_signal
	st, _, digBody := doRawReq(t, srv.URL+"/v1/assistant/triage/digests/"+pkt.ID, http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("expected 200 on GET digest, got %d: %s", st, digBody)
	}
	var digResp struct {
		Digest assistant.DigestPacket `json:"digest"`
	}
	if err := json.Unmarshal(digBody, &digResp); err != nil {
		t.Fatal(err)
	}
	if digResp.Digest.SourceSignal == nil || digResp.Digest.SourceSignal.Snoozed != 1 {
		t.Fatalf("expected hydrated source_signal with snoozed=1, got %+v", digResp.Digest.SourceSignal)
	}

	// 3. PUT /v1/assistant/triage/policy/memory
	saveBody := `{"markdown":"# Triage Editorial Policy\n- Keep CI failures top priority.\n"}`
	st, _, putBody := doRawReq(t, srv.URL+"/v1/assistant/triage/policy/memory", http.MethodPut, saveBody, nil, "")
	if st != http.StatusOK || !strings.Contains(string(putBody), "Keep CI failures top priority") {
		t.Fatalf("expected saved policy markdown, got status=%d body=%s", st, putBody)
	}

	// 4. POST /v1/assistant/triage/policy/distill
	st, _, distillBody := doRawReq(t, srv.URL+"/v1/assistant/triage/policy/distill", http.MethodPost, `{}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(distillBody), "Demote low-engagement marketing digests") {
		t.Fatalf("expected distilled policy markdown, got status=%d body=%s", st, distillBody)
	}
}
