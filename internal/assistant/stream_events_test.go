package assistant

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStreamEventSequencingAndSubscribeWithSeq(t *testing.T) {
	t.Parallel()
	eng := openTestAssistantEngine(t, nil)

	eng.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: "general"})
	eng.publishEvent(StreamEvent{Type: "topics_updated", ChannelID: "general"})

	sub, startSeq := eng.SubscribeWithSeq()
	defer eng.Unsubscribe(sub)
	if startSeq < 2 {
		t.Fatalf("expected startSeq >= 2 after two events, got %d", startSeq)
	}
	if cur := eng.CurrentEventSeq(); cur != startSeq {
		t.Fatalf("CurrentEventSeq=%d want startSeq=%d", cur, startSeq)
	}

	eng.publishEvent(StreamEvent{Type: "run.started", RunID: "ev-99", ChannelID: "general"})
	ev := <-sub
	if ev.Seq != startSeq+1 {
		t.Fatalf("expected next seq=%d, got %d", startSeq+1, ev.Seq)
	}
	if ev.RunID != "ev-99" {
		t.Fatalf("expected RunID=ev-99, got %q", ev.RunID)
	}
}

func TestStreamEventCleanSlateLifecycleAndTextTracking(t *testing.T) {
	t.Parallel()

	var roundCalls atomic.Int32
	eng := openTestAssistantEngine(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			round := roundCalls.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			if round == 1 {
				// Routing classifier returns empty/unknown or JSON route; handle both topic router & round 1.
				_, _ = ioWriteSSEToolRound(w)
				return
			}
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"Planning answer\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Final hello \"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"world\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		default:
			http.NotFound(w, r)
		}
	})

	if err := os.WriteFile(filepath.Join(eng.vaultDir, "note.txt"), []byte("hello vault"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Keep routing mode off so roundCalls deterministically tracks tool round 1 then final round 2.
	sub, startSeq := eng.SubscribeWithSeq()
	defer eng.Unsubscribe(sub)

	eng.Start(t.Context())
	defer eng.Stop()

	_, _, err := eng.EnqueueUserMessageWithTopic("general", "Read note.txt and greet me", UserMessageOptions{
		TopicID: "",
		Source:  "web",
	})
	if err != nil {
		t.Fatal(err)
	}

	var collected []StreamEvent
	deadline := time.After(8 * time.Second)
	for {
		select {
		case ev := <-sub:
			collected = append(collected, ev)
			if ev.Type == "run.ended" {
				if d, ok := ev.Data.(map[string]any); ok && d["status"] == "completed" {
					goto verify
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for run.ended; got events: %+v", collected)
		}
	}

verify:
	prevSeq := startSeq
	var runID string
	var seenTypes []string
	sawToolStart := false
	sawToolDone := false
	sawReasoningDelta := false
	sawTextDelta := false
	sawRoundReset := false
	sawNonEmptyActiveText := false
	var finalMsg Message

	for _, ev := range collected {
		if ev.Seq <= prevSeq {
			t.Fatalf("non-monotonic Seq: prev=%d cur=%d (type=%s)", prevSeq, ev.Seq, ev.Type)
		}
		prevSeq = ev.Seq
		seenTypes = append(seenTypes, ev.Type)

		if strings.HasPrefix(ev.Type, "run.") {
			if ev.RunID == "" {
				t.Fatalf("missing RunID on %s event: %+v", ev.Type, ev)
			}
			if runID == "" {
				runID = ev.RunID
			} else if ev.RunID != runID {
				t.Fatalf("RunID mutated on %s: want %q, got %q", ev.Type, runID, ev.RunID)
			}
		}

		switch ev.Type {
		case "run.updated":
			if ar, ok := ev.Data.(ActiveRun); ok && ar.Text != "" {
				sawNonEmptyActiveText = true
			}
		case "run.tool":
			if d, ok := ev.Data.(map[string]any); ok {
				switch d["state"] {
				case "start":
					sawToolStart = true
				case "done":
					sawToolDone = true
				}
			}
		case "run.delta":
			if d, ok := ev.Data.(map[string]any); ok {
				switch d["kind"] {
				case "reasoning":
					sawReasoningDelta = true
				case "text":
					sawTextDelta = true
				}
			}
		case "run.round":
			sawRoundReset = true
		case "run.ended":
			if d, ok := ev.Data.(map[string]any); ok {
				if m, ok := d["message"].(Message); ok {
					finalMsg = m
				}
			}
		}
	}

	if !sawToolStart || !sawToolDone {
		t.Fatalf("expected run.tool start & done, got types=%v", seenTypes)
	}
	if !sawReasoningDelta || !sawTextDelta {
		t.Fatalf("expected run.delta reasoning & text, got types=%v", seenTypes)
	}
	if !sawRoundReset {
		t.Fatalf("expected run.round boundary between tool round and final answer, got types=%v", seenTypes)
	}
	if !sawNonEmptyActiveText && finalMsg.ID == 0 {
		t.Fatalf("expected final message or active text")
	}
	if finalMsg.ID == 0 || !strings.Contains(finalMsg.Content, "Final hello world") {
		t.Fatalf("expected final message in run.ended, got %+v", finalMsg)
	}
	// Verify snapshot ActiveRun clears after run.ended.
	if runs := eng.ActiveRunsForChannel("general"); len(runs) != 0 {
		t.Fatalf("expected no remaining active runs, got %+v", runs)
	}
}

func ioWriteSSEToolRound(w http.ResponseWriter) (int, error) {
	toolArgs, _ := json.Marshal(map[string]any{"path": "note.txt"})
	chunk := map[string]any{
		"choices": []any{
			map[string]any{
				"delta": map[string]any{
					"content": "Let me check note.txt first.",
					"tool_calls": []any{
						map[string]any{
							"index": 0,
							"id":    "call_note_1",
							"type":  "function",
							"function": map[string]any{
								"name":      "vault_read",
								"arguments": string(toolArgs),
							},
						},
					},
				},
				"finish_reason": "tool_calls",
			},
		},
	}
	raw, _ := json.Marshal(chunk)
	_, err := w.Write([]byte("data: " + string(raw) + "\n\ndata: [DONE]\n\n"))
	return 0, err
}

func TestCodeBridgeApprovalEmitsAndRestoresRunUpdated(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available in PATH")
	}
	eng, _, _ := setupCodeModeTestEngine(t, false)
	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	var widgets []WidgetPayload
	tctx := &toolExecContext{
		ChannelID:     "general",
		TopicID:       "topic-cb",
		Source:        "web",
		Config:        eng.Config(),
		Widgets:       &widgets,
		Published:     &publishedPathTracker{},
		TriggerSource: "web",
	}
	activeKey := runKey(tctx.ChannelID, tctx.TopicID)
	eng.runMu.Lock()
	eng.activeRuns[activeKey] = &activeRunEntry{
		RunID:     "ev-cb-1",
		ChannelID: "general",
		TopicID:   "topic-cb",
		Phase:     "tool",
	}
	eng.runMu.Unlock()

	script := `vault.write(path="Projects/BridgeSeq.md", content="ok")`
	argsJSON, _ := json.Marshal(map[string]any{"code": script, "lang": "python"})

	doneCh := make(chan error, 1)
	go func() {
		_, err := eng.executeTool(t.Context(), ToolCall{
			ID:       "tc-cb-1",
			Type:     "function",
			Function: ToolCallFunction{Name: "code_exec", Arguments: string(argsJSON)},
		}, tctx)
		doneCh <- err
	}()

	evApr := waitForAssistantEvent(t, sub, 5*time.Second, func(ev StreamEvent) bool {
		return ev.Type == "approval"
	})
	apr, ok := evApr.Data.(Approval)
	if !ok || apr.ID == "" {
		t.Fatalf("expected Approval, got %#v", evApr.Data)
	}

	waitForAssistantEvent(t, sub, 2*time.Second, func(ev StreamEvent) bool {
		if ev.Type != "run.updated" || ev.RunID != "ev-cb-1" {
			return false
		}
		r, ok := ev.Data.(ActiveRun)
		return ok && r.Phase == "approval" && r.ApprovalID == apr.ID
	})

	if _, err := eng.DecideApproval(apr.ID, true, "approved"); err != nil {
		t.Fatal(err)
	}

	waitForAssistantEvent(t, sub, 3*time.Second, func(ev StreamEvent) bool {
		if ev.Type != "run.updated" || ev.RunID != "ev-cb-1" {
			return false
		}
		r, ok := ev.Data.(ActiveRun)
		return ok && r.Phase != "approval" && r.ApprovalID == ""
	})

	if err := <-doneCh; err != nil {
		t.Fatalf("executeTool failed: %v", err)
	}
}
