package transcript

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/agents"
)

func TestReadFullTranscriptAntigravityPrefersFullAndUncapped(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("FLEET_AGY_APP_DATA_DIR", tmp)

	convID := "conv-full-1234"
	logsDir := filepath.Join(tmp, "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Compact transcript.jsonl has clipped text; transcript_full.jsonl has >15k chars.
	compactPath := filepath.Join(logsDir, "transcript.jsonl")
	if err := os.WriteFile(compactPath, []byte(
		`{"type":"USER_INPUT","content":"<USER_REQUEST>\nRun weekly brag\n</USER_REQUEST>"}`+"\n"+
			`{"type":"PLANNER_RESPONSE","content":"clipped"}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	longReport := "HEADER " + strings.Repeat("pr-entry-line-", 1500) + " TAIL_END_MARKER"
	fullPath := filepath.Join(logsDir, "transcript_full.jsonl")
	if err := os.WriteFile(fullPath, []byte(
		`{"type":"USER_INPUT","content":"<USER_REQUEST>\nRun weekly brag\n</USER_REQUEST>"}`+"\n"+
			`{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command"}]}`+"\n"+
			`{"type":"PLANNER_RESPONSE","content":"`+longReport+`"}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	// Passing compactPath still resolves sibling transcript_full.jsonl automatically.
	res, err := ReadFull(agents.TranscriptRequest{
		SessionID:      "laptop:antigravity:conv-full-12",
		Harness:        "antigravity",
		FullRawID:      convID,
		TranscriptPath: compactPath,
		FinalOnly:      true,
	})
	if err != nil {
		t.Fatalf("ReadFull failed: %v", err)
	}
	if res.TranscriptPath != fullPath {
		t.Fatalf("expected transcript_full.jsonl, got %q", res.TranscriptPath)
	}
	if res.ReturnedItems != 1 || res.Items[0].Role != "assistant" || !strings.HasSuffix(res.Items[0].Text, "TAIL_END_MARKER") {
		t.Fatalf("expected full untruncated final reply, got len=%d items=%+v", len(res.Items), res.Items)
	}

	// Also verify discovery without TranscriptPath and role filtering.
	res2, err := ReadFull(agents.TranscriptRequest{
		Harness:   "antigravity",
		FullRawID: convID,
		Roles:     []string{"user", "assistant"},
	})
	if err != nil {
		t.Fatalf("ReadFull discovery failed: %v", err)
	}
	if res2.TotalItems != 2 || res2.Items[0].Role != "user" || res2.Items[1].Role != "assistant" {
		t.Fatalf("unexpected role-filtered transcript: %+v", res2)
	}
}

func TestReadFullTranscriptClaudePaginationAndBudget(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", tmp)
	projDir := filepath.Join(tmp, "projects", "test")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(projDir, "claude.jsonl")
	lines := []string{
		`{"type":"user","message":{"role":"user","content":"first question"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"Read","input":{"file":"a.go"}},{"type":"text","text":"answer one"}]}}`,
		`{"type":"user","message":{"role":"user","content":"second question"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"` + strings.Repeat("Z", 3000) + `"}]}}`,
	}
	if err := os.WriteFile(logPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := ReadFull(agents.TranscriptRequest{
		Harness:        "claude",
		TranscriptPath: logPath,
		Offset:         1,
		Limit:          2,
	})
	if err != nil {
		t.Fatalf("ReadFull failed: %v", err)
	}
	if res.TotalItems != 5 || res.Offset != 1 || res.ReturnedItems != 2 || !res.Truncated {
		t.Fatalf("unexpected pagination result: %+v", res)
	}

	budgetRes, err := ReadFull(agents.TranscriptRequest{
		Harness:        "claude",
		TranscriptPath: logPath,
		FinalOnly:      true,
		MaxChars:       1200,
	})
	if err != nil {
		t.Fatalf("ReadFull budget failed: %v", err)
	}
	if !budgetRes.Truncated || budgetRes.ReturnedItems != 1 || len(budgetRes.Items[0].Text) != 1200 {
		t.Fatalf("unexpected budget result: truncated=%v items=%d len=%d", budgetRes.Truncated, budgetRes.ReturnedItems, len(budgetRes.Items[0].Text))
	}
}

func TestResolvePathRejectsOutsideTranscriptRoots(t *testing.T) {
	tmp := t.TempDir()
	claudeCfg := filepath.Join(tmp, "claude")
	projectsDir := filepath.Join(claudeCfg, "projects", "p1")
	if err := os.MkdirAll(projectsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", claudeCfg)

	outside := filepath.Join(tmp, "outside.jsonl")
	if err := os.WriteFile(outside, []byte(`{"type":"user","message":{"content":"secret"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ResolvePath("claude", outside, "", ""); got != "" {
		t.Fatalf("expected ResolvePath to reject file outside CLAUDE_CONFIG_DIR/projects, got %q", got)
	}

	linkInside := filepath.Join(projectsDir, "link.jsonl")
	if err := os.Symlink(outside, linkInside); err != nil {
		t.Fatal(err)
	}
	if got := ResolvePath("claude", linkInside, "", ""); got != "" {
		t.Fatalf("expected ResolvePath to reject symlink escaping projects root, got %q", got)
	}

	nonJSONL := filepath.Join(projectsDir, "secret.txt")
	if err := os.WriteFile(nonJSONL, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := ResolvePath("claude", nonJSONL, "", ""); got != "" {
		t.Fatalf("expected ResolvePath to reject non-.jsonl file, got %q", got)
	}
}
