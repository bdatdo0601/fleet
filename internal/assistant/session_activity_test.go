package assistant

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestComposerOverlapOnlyOffersEligibleSessions(t *testing.T) {
	t.Parallel()
	peers := decodeLivePeerInfos([]map[string]any{
		{"session_id": "busy", "name": "builder", "live": true, "repo": "fleet", "state": "working", "title": "Repair chat search", "effective_capabilities": map[string]any{"queue_while_busy": map[string]bool{"ok": true}}},
		{"session_id": "idle", "state": "idle", "title": "Already done"},
		{"session_id": "closed", "live": false, "state": "working", "title": "Old work"},
		{"session_id": "blocked", "state": "working", "title": "Not reachable", "effective_capabilities": map[string]any{}},
		{"session_id": "sensitive", "state": "working", "title": "sk-proj-abcdefghijklmnopqrstuvwxyz12345678"},
	})
	q := overlapQuestion(peers)
	if q == nil {
		t.Fatal("expected overlap question")
	}
	choices, ok := q.Criteria.(map[string]string)
	if !ok || len(choices) != 2 || choices["busy"] == "" {
		t.Fatalf("unexpected choices: %+v", q)
	}
	actx := composerAssistContext{Fleet: composerFleetSnapshot{Peers: peers}}
	req := ComposerAssistRequest{Draft: "spawn a new agent to repair chat search"}
	answers := map[string]DecisionAnswer{
		"fast_path":           {Value: "spawn_session", Confidence: .94},
		"target_repo":         {Value: "~/workspace/fleet", Confidence: .91},
		"overlapping_session": {Value: "busy", Confidence: .93},
	}
	hint, nudges := interpretComposerFastPath(req, req.Draft, actx, answers, &ComposerAssistResponse{})
	if hint.Kind != "spawn_session" || !hint.AutoExecute || len(nudges) != 1 || nudges[0].Kind != "overlapping_session" || nudges[0].Options[0].Value != "busy" {
		t.Fatalf("expected optional follow-up alongside spawn, got %+v %+v", hint, nudges)
	}
	for _, a := range []DecisionAnswer{{Value: "unknown", Confidence: 1}, {Value: "busy", Confidence: .89}, {Value: "busy"}, {Value: "idle", Confidence: 1}, {Value: "none", Confidence: .99}} {
		answers["overlapping_session"] = a
		if n := overlappingSession(req, peers, hint, answers); n != nil {
			t.Errorf("unexpected suggestion for %+v", a)
		}
	}
	answers["overlapping_session"] = DecisionAnswer{Value: "busy", Confidence: .99}
	if overlappingSession(ComposerAssistRequest{PendingFileCount: 1}, peers, hint, answers) != nil {
		t.Error("attachment would be dropped")
	}
	hint.RepoPath = "~/workspace/other"
	if overlappingSession(req, peers, hint, answers) != nil {
		t.Error("repository mismatch")
	}
}

func TestSessionActivitySelectionAndSummary(t *testing.T) {
	t.Parallel()
	var decisions, completions atomic.Int32
	var malformed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		text := string(body)
		if strings.Contains(text, "private-data") || strings.Contains(text, "sk-proj-") {
			t.Error("sent unrelated or sensitive data to a model")
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/decisions"):
			decisions.Add(1)
			if !strings.Contains(text, "Routine output") || !strings.Contains(text, DefaultDecisionModel) {
				t.Error("expected batched Jev evaluation")
			}
			_, _ = io.WriteString(w, `{"answers":{"s0":{"type":"choice","choice":"milestone","confidence":0.93},"s1":{"type":"choice","choice":"routine","confidence":0.98},"s2":{"type":"choice","choice":"routine","confidence":0.99}}}`)
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			completions.Add(1)
			if strings.Contains(text, "Routine output") || !strings.Contains(text, "Build completed") || !strings.Contains(text, "test/fast") {
				t.Error("wrong fast model or activity selection")
			}
			content := `{"s0":"Build passed.","s1":"Bad match","s2":"Approved","s9":"Unknown"}`
			if malformed.Load() {
				content = "invalid"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": content}}}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	deps := &composerTestDeps{fakeDeps: &fakeDeps{}, agents: []map[string]any{
		{"session_id": "a", "state": "idle", "last_digest": map[string]string{"final_assistant": "Build completed", "user_prompt": "private-data"}},
		{"session_id": "b", "state": "working", "live_progress": map[string]any{"recent_text": "Routine output", "commands_run": []string{"private-data"}}},
		{"session_id": "c", "state": "waiting_permission", "title": "private-data"},
		{"session_id": "q", "state": "waiting_question", "summary": "private-data"},
		{"session_id": "d", "state": "closed", "summary": "private-data"},
		{"session_id": "e", "state": "working", "summary": "sk-proj-abcdefghijklmnopqrstuvwxyz12345678"},
		{"session_id": "f", "state": "working", "summary": "private-data"},
	}}
	dir := t.TempDir()
	eng, err := Open(filepath.Join(dir, "assistant.db"), filepath.Join(dir, "assistant.json"), filepath.Join(dir, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-test"
	cfg.BaseURL = srv.URL + "/api/v1"
	cfg.Models.Fast = "test/fast"
	cfg.Routing.Mode = RoutingModeAuto
	if _, err = eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	req := SessionActivityRequest{SessionIDs: []string{"a", "b", "c", "d", "e", "a"}}
	got, err := eng.SummarizeSessionActivity(t.Context(), req)
	if err != nil || len(got.Items) != 2 || got.Items[0].Text != "Build passed." || got.Items[1].Text != "Waiting for approval" || decisions.Load() != 1 || completions.Load() != 1 {
		t.Fatalf("unexpected summary %+v, err %v", got, err)
	}
	malformed.Store(true)
	got, err = eng.SummarizeSessionActivity(t.Context(), req)
	if err != nil || got.Notice == "" || len(got.Items) != 2 || got.Items[0].Text != "Build completed" {
		t.Fatalf("missing fallback: %+v, %v", got, err)
	}
	got, err = eng.SummarizeSessionActivity(t.Context(), SessionActivityRequest{SessionIDs: []string{"d", "missing"}})
	if err != nil || len(got.Items) != 0 || decisions.Load() != 2 || completions.Load() != 2 {
		t.Fatalf("no eligible evidence: %+v %v", got, err)
	}
	got, err = eng.SummarizeSessionActivity(t.Context(), SessionActivityRequest{SessionIDs: []string{"q", "c"}})
	if err != nil || len(got.Items) != 2 || got.Items[0].Text != "Waiting for an answer" || decisions.Load() != 2 || completions.Load() != 2 {
		t.Fatalf("pending requests must not use models: %+v %v", got, err)
	}
}
