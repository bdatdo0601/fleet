package assistant

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestMCPCodePrefersStructuredContentAndLLMUsesConcise(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	raw, _ := json.Marshal(map[string]any{
		"content":           []map[string]any{{"type": "text", "text": "count=1\n2026-12-12 | error | serve | boom"}},
		"structuredContent": map[string]any{"count": 1, "rows": []map[string]any{{"_msg": "boom"}}},
	})

	llmOut := eng.formatToolResultForLLM("general", "", "mcp__obs__query_logs", string(raw))
	if !strings.HasPrefix(llmOut, "count=1\n") {
		t.Fatalf("expected LLM path to use concise content text, got %q", llmOut)
	}

	codeOut := eng.unwrapToolOutputForCode("general", "", "mcp__obs__query_logs", string(raw), nil)
	if !strings.HasPrefix(codeOut, "{") || !strings.Contains(codeOut, `"_msg":"boom"`) {
		t.Fatalf("expected code path to prefer structuredContent JSON, got %q", codeOut)
	}
}

func TestJSONSpillIncludesSummaryAndReassemblesExact(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	rows := make([]map[string]any, 0, 200)
	for i := range 200 {
		rows = append(rows, map[string]any{
			"id":    i + 1,
			"title": strings.Repeat("x", 80),
		})
	}
	rawJSONBytes, _ := json.Marshal(map[string]any{"count": 200, "rows": rows})
	fullJSON := string(rawJSONBytes)
	if len(fullJSON) <= defaultToolResultMaxBytes {
		t.Fatalf("expected fixture > %d bytes, got %d", defaultToolResultMaxBytes, len(fullJSON))
	}

	shaped := eng.formatToolResultForLLM("general", "", "fleet_events_list", fullJSON)
	if !strings.HasPrefix(shaped, "[json object keys=count,rows; rows=200 items]\n") {
		t.Fatalf("expected JSON summary header, got prefix=%q", shaped[:min(120, len(shaped))])
	}
	m := regexp.MustCompile(`output_id="(out-[0-9a-f]{12})".*offset=(\d+)`).FindStringSubmatch(shaped)
	if len(m) != 3 {
		t.Fatalf("expected output_id and offset in footer, got tail=%q", shaped[max(0, len(shaped)-200):])
	}
	outID := m[1]
	var offset int
	_, _ = fmt.Sscanf(m[2], "%d", &offset)

	// Prefix in shaped already holds fullJSON[:offset]; paging from offset must reconstruct the tail.
	var tailBuf strings.Builder
	for {
		pageStr, err := eng.executeTool(t.Context(), ToolCall{
			ID:       "r1",
			Type:     "function",
			Function: ToolCallFunction{Name: "tool_output_read", Arguments: fmt.Sprintf(`{"output_id":%q,"offset":%d,"max_bytes":16384}`, outID, offset)},
		}, &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config()})
		if err != nil {
			t.Fatal(err)
		}
		var page struct {
			NextOffset int    `json:"next_offset"`
			HasMore    bool   `json:"has_more"`
			Content    string `json:"content"`
		}
		if err := json.Unmarshal([]byte(pageStr), &page); err != nil {
			t.Fatal(err)
		}
		tailBuf.WriteString(page.Content)
		if !page.HasMore {
			break
		}
		offset = page.NextOffset
	}

	// Verify offset + tail matches fullJSON exactly.
	var firstOffset int
	_, _ = fmt.Sscanf(m[2], "%d", &firstOffset)
	if fullJSON[:firstOffset]+tailBuf.String() != fullJSON {
		t.Fatalf("reassembled JSON mismatch: got %d bytes, want %d bytes", firstOffset+tailBuf.Len(), len(fullJSON))
	}
}

func TestFleetEventsListCompactAndEventPromptKV(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	deps := &fakeDeps{
		events: []events.Event{
			{
				ID:        7,
				Type:      "github.pr.opened",
				Severity:  "info",
				Source:    "github",
				DedupeKey: "gh:7",
				Title:     "PR #7",
				Summary:   "Opened PR",
				Payload:   map[string]any{"repo": "fleet", "empty": "", "count": 0},
				CreatedAt: "2026-12-12T10:00:00Z",
			},
		},
	}
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config()}
	conciseStr, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "ev-1",
		Type:     "function",
		Function: ToolCallFunction{Name: "fleet_events_list", Arguments: `{}`},
	}, tctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(conciseStr, "dedupe_key") || strings.Contains(conciseStr, `"repo":"fleet"`) {
		t.Fatalf("expected concise fleet_events_list to omit payload and dedupe_key, got %s", conciseStr)
	}
	if !strings.Contains(conciseStr, `"has_payload":true`) {
		t.Fatalf("expected has_payload=true in concise event, got %s", conciseStr)
	}

	fullStr, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "ev-2",
		Type:     "function",
		Function: ToolCallFunction{Name: "fleet_events_list", Arguments: `{"event_id":7}`},
	}, tctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fullStr, `"repo":"fleet"`) || !strings.Contains(fullStr, `"count":0`) {
		t.Fatalf("expected full event payload when event_id=7, got %s", fullStr)
	}

	prompt := buildEventInboxPromptWithTrust(deps.events[0], "general", false, true)
	if !strings.Contains(prompt, "Payload: count=0 repo=fleet") {
		t.Fatalf("expected KV formatted payload in event prompt, got %s", prompt)
	}

	watchPrompt := buildEventInboxPromptWithTrust(events.Event{
		Type: "agent.watch",
		Payload: map[string]any{
			"origin_trusted": true,
			"session_id":     "laptop:claude:1",
			"new_state":      "waiting_permission",
			"pending_action": map[string]any{"kind": "permission", "tool": "Bash", "empty": ""},
			"live_progress":  map[string]any{"phase": "testing", "step": 2},
		},
	}, "general", false, true)
	if !strings.Contains(watchPrompt, "Pending action: kind=permission tool=Bash") {
		t.Fatalf("expected KV formatted Pending action, got %s", watchPrompt)
	}
	if !strings.Contains(watchPrompt, "Live progress: phase=testing step=2") {
		t.Fatalf("expected KV formatted Live progress, got %s", watchPrompt)
	}
}
