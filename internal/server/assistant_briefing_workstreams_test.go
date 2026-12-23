package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func openTestBriefingReworkServer(t *testing.T) (*assistant.Engine, *httptest.Server) {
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

func doTestJSONRequest(t *testing.T, srv *httptest.Server, method, path string, body any) map[string]any {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequestWithContext(t.Context(), method, srv.URL+path, &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 {
		t.Fatalf("%s %s returned HTTP %d", method, path, resp.StatusCode)
	}
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAssistantBriefingWorkstreamsAndSurfaceRoutes(t *testing.T) {
	t.Parallel()
	eng, srv := openTestBriefingReworkServer(t)
	now := time.Now().UTC().Format(time.RFC3339)

	// 1. Create two workstreams and merge them.
	doTestJSONRequest(t, srv, http.MethodPost, "/v1/assistant/workstreams", map[string]any{
		"key":   "recruiting",
		"label": "Recruiting",
	})
	doTestJSONRequest(t, srv, http.MethodPost, "/v1/assistant/workstreams", map[string]any{
		"key":   "hiring",
		"label": "Hiring",
	})
	br, err := eng.Store().CreateBriefingItem(assistant.BriefingItem{
		ID:              "br-ws-1",
		ChannelID:       "general",
		Category:        "mail",
		CardKind:        "message_thread",
		AttentionKind:   assistant.AttentionFYI,
		WorkstreamKey:   "hiring",
		WorkstreamLabel: "Hiring",
		Headline:        "Sava JD attached",
		State:           assistant.BriefingStateActive,
		Urgency:         "fyi",
		CreatedAt:       now,
		UpdatedAt:       now,
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}

	mergeRes := doTestJSONRequest(t, srv, http.MethodPost, "/v1/assistant/workstreams/merge", map[string]any{
		"source_key": "hiring",
		"target_key": "recruiting",
	})
	if moved, _ := mergeRes["moved_count"].(float64); moved != 1 {
		t.Fatalf("expected 1 moved briefing, got %+v", mergeRes)
	}

	// 2. Generate cached A2UI surface on demand.
	surfRes := doTestJSONRequest(t, srv, http.MethodPost, "/v1/assistant/briefing/"+br.ID+"/surface", map[string]any{})
	itemMap, _ := surfRes["item"].(map[string]any)
	if itemMap["ui_surface"] == nil || itemMap["ui_surface_rev"] == "" {
		t.Fatalf("expected cached ui_surface, got %+v", itemMap)
	}

	// 3. Assign briefing to a new workstream with pin + clear by workstream scope (ack).
	doTestJSONRequest(t, srv, http.MethodPost, "/v1/assistant/briefing/"+br.ID+"/workstream", map[string]any{
		"workstream_key":   "interviews",
		"workstream_label": "Interviews",
		"pin":              true,
	})
	clearRes := doTestJSONRequest(t, srv, http.MethodPost, "/v1/assistant/briefing/clear", map[string]any{
		"scope":          "workstream",
		"workstream_key": "interviews",
	})
	if cleared, _ := clearRes["cleared"].(float64); cleared != 1 {
		t.Fatalf("expected 1 acknowledged item in interviews workstream, got %+v", clearRes)
	}
	reloaded, _ := eng.Store().GetBriefingItem(br.ID)
	if reloaded.State != assistant.BriefingStateAcknowledged {
		t.Fatalf("expected acknowledged state after workstream catch up, got %q", reloaded.State)
	}

	// 4. Reopen via action endpoint.
	doTestJSONRequest(t, srv, http.MethodPost, "/v1/assistant/briefing/"+br.ID+"/action", map[string]any{
		"action": "reopen",
	})
	restored, _ := eng.Store().GetBriefingItem(br.ID)
	if restored.State != assistant.BriefingStateActive {
		t.Fatalf("expected active state after reopen, got %q", restored.State)
	}
}
