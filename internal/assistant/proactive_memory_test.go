package assistant

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bdatdo0601/fleet/internal/memory"
)

type memoryTestDeps struct {
	*fakeDeps
	mem         *memory.Store
	mu          sync.Mutex
	searchErr   error
	searchCalls int
	lastQuery   string
}

func newMemoryTestDeps(t *testing.T) *memoryTestDeps {
	t.Helper()
	st, err := memory.Open(filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return &memoryTestDeps{
		fakeDeps: &fakeDeps{},
		mem:      st,
	}
}

func (d *memoryTestDeps) MemorySearch(query, scope, kind, tier string, limit int) (any, error) {
	d.mu.Lock()
	d.searchCalls++
	d.lastQuery = query
	sErr := d.searchErr
	d.mu.Unlock()
	if sErr != nil {
		return nil, sErr
	}
	if strings.EqualFold(strings.TrimSpace(scope), "all") {
		scope = ""
	}
	return d.mem.Search(memory.SearchFilter{
		Query: query,
		Scope: scope,
		Kind:  kind,
		Tier:  tier,
		Limit: limit,
	})
}

func (d *memoryTestDeps) MemoryGet(scope, key string) (any, error) {
	return d.mem.Get(scope, key, false)
}

func (d *memoryTestDeps) MemoryContext(repo, device string) (string, error) {
	res, err := d.mem.RenderContext(repo, device)
	if err != nil {
		return "", err
	}
	return res.Rendered, nil
}

func seedSpawnMergeMemories(t *testing.T, st *memory.Store) {
	t.Helper()
	entries := []memory.UpsertParams{
		{
			Scope:   "global",
			Key:     "spawn-merge-proactively",
			Kind:    "preference",
			Tier:    "always",
			Summary: "Let spawned Fleet sessions merge their PRs proactively unless told otherwise",
			Body:    "When the assistant spawns a Fleet session for code work, the session should merge its own PR once it is ready (CI green, mergeable), without waiting for a separate user go-ahead. Pass 'merge when ready' in spawn prompts. Hold only for explicit no-merge instruction, risky changes, unresolved review threads, or failing CI.",
			Source:  "fleet",
			Device:  "lighthouse",
		},
		{
			Scope:   "global",
			Key:     "kill-session-after-merge",
			Kind:    "preference",
			Tier:    "always",
			Summary: "When a spawned Fleet session's work is done and merged, kill it; ask before killing if not merged.",
			Body:    "When a spawned Fleet session's work is done and merged, kill it. If the work is not clearly merged or still in progress, ask the user before killing.",
			Source:  "fleet",
			Device:  "lighthouse",
		},
		{
			Scope:   "global",
			Key:     "espresso-grind-setting",
			Kind:    "reference",
			Tier:    "searchable",
			Summary: "Espresso grinder baseline is setting 14 on Niche Zero",
			Body:    "Use 18g dose in, 36g espresso out in 28 seconds on Niche Zero setting 14.",
			Source:  "human",
			Device:  "laptop",
		},
	}
	for _, p := range entries {
		if _, err := st.Upsert(p); err != nil {
			t.Fatalf("seed memory %s/%s failed: %v", p.Scope, p.Key, err)
		}
	}
}

func TestProactiveMemoryTurnInjectionAndToolHints(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	deps := newMemoryTestDeps(t)
	seedSpawnMergeMemories(t, deps.mem)

	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	ch, err := eng.Store().GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Replay the miss: user asks to spawn a session; prompt must include full spawn-merge-proactively body + exceptions.
	msgs := eng.buildPromptMessages(t.Context(), *ch, []Message{{
		Role:    "user",
		Content: "spawn a session to do X",
	}}, DefaultAliases())
	if len(msgs) != 2 {
		t.Fatalf("expected system + user messages, got %d", len(msgs))
	}
	sysText := fmt.Sprint(msgs[0].Content)
	if !strings.Contains(sysText, "Pre-flight memory check") {
		t.Fatalf("expected pre-flight memory check rule in system prompt, got: %s", sysText)
	}
	userText, ok := msgs[1].Content.(string)
	if !ok {
		t.Fatalf("expected string user content, got %T", msgs[1].Content)
	}
	if !strings.Contains(userText, "[Relevant Fleet Memory") {
		t.Fatalf("expected [Relevant Fleet Memory] block in user message, got: %q", userText)
	}
	if !strings.Contains(userText, "global/spawn-merge-proactively") {
		t.Fatalf("expected spawn-merge-proactively in user message, got: %q", userText)
	}
	if !strings.Contains(userText, "unresolved review threads") || !strings.Contains(userText, "merge when ready") {
		t.Fatalf("expected full spawn-merge-proactively body with exception list in user message, got: %q", userText)
	}
	if strings.Contains(userText, "espresso-grind-setting") {
		t.Fatalf("did not expect unrelated espresso memory in spawn turn, got: %q", userText)
	}

	// 2. fleet_spawn_agent tool result includes top relevant_memory hints with merge guidance.
	tctx := &toolExecContext{ChannelID: "general", Source: "approval", Config: eng.Config(), BypassHITL: true, ApprovedReplay: true}
	spawnOut, err := eng.executeTool(t.Context(), ToolCall{
		ID:   "sp-mem-1",
		Type: "function",
		Function: ToolCallFunction{
			Name:      "fleet_spawn_agent",
			Arguments: `{"harness":"claude","device":"laptop","name":"fix-x","prompt":"do X"}`,
		},
	}, tctx)
	if err != nil {
		t.Fatalf("fleet_spawn_agent failed: %v", err)
	}
	var spawnPayload struct {
		RelevantMemory []memoryHint `json:"relevant_memory"`
	}
	if err := json.Unmarshal([]byte(spawnOut), &spawnPayload); err != nil {
		t.Fatalf("decode spawn output failed: %v (%s)", err, spawnOut)
	}
	if len(spawnPayload.RelevantMemory) == 0 || len(spawnPayload.RelevantMemory) > proactiveToolMemoryLimit {
		t.Fatalf("expected 1..%d relevant_memory hints in spawn result, got %+v", proactiveToolMemoryLimit, spawnPayload.RelevantMemory)
	}
	var sawSpawnMerge bool
	for _, h := range spawnPayload.RelevantMemory {
		if h.Key == "spawn-merge-proactively" && strings.Contains(h.Body, "unresolved review threads") {
			sawSpawnMerge = true
		}
	}
	if !sawSpawnMerge {
		t.Fatalf("expected spawn-merge-proactively body in fleet_spawn_agent relevant_memory, got %+v", spawnPayload.RelevantMemory)
	}

	// 3. fleet_kill_agent tool result includes relevant_memory hints with kill-session-after-merge.
	killOut, err := eng.executeTool(t.Context(), ToolCall{
		ID:   "kill-mem-1",
		Type: "function",
		Function: ToolCallFunction{
			Name:      "fleet_kill_agent",
			Arguments: `{"session_id":"laptop:claude:fix-x"}`,
		},
	}, tctx)
	if err != nil {
		t.Fatalf("fleet_kill_agent failed: %v", err)
	}
	var killPayload struct {
		OK             bool         `json:"ok"`
		RelevantMemory []memoryHint `json:"relevant_memory"`
	}
	if err := json.Unmarshal([]byte(killOut), &killPayload); err != nil {
		t.Fatalf("decode kill output failed: %v (%s)", err, killOut)
	}
	if !killPayload.OK {
		t.Fatalf("expected kill ok=true preserved, got %s", killOut)
	}
	var sawKillPref bool
	for _, h := range killPayload.RelevantMemory {
		if h.Key == "kill-session-after-merge" {
			sawKillPref = true
		}
	}
	if !sawKillPref {
		t.Fatalf("expected kill-session-after-merge in fleet_kill_agent relevant_memory, got %+v", killPayload.RelevantMemory)
	}
}

func TestProactiveMemoryFailureSafetyNoHitsAndBudget(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	deps := newMemoryTestDeps(t)

	// Seed one very long memory (> proactiveShortBodyMaxBytes) and several extra matching entries.
	longBody := "Long rule prefix. " + strings.Repeat("Detailed step-by-step guidance for deployment verification. ", 30)
	if _, err := deps.mem.Upsert(memory.UpsertParams{
		Scope:   "global",
		Key:     "deploy-verification-long",
		Kind:    "preference",
		Tier:    "searchable",
		Summary: "Verify rollout health before closing deployment PRs.",
		Body:    longBody,
		Source:  "fleet",
		Device:  "lighthouse",
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		if _, err := deps.mem.Upsert(memory.UpsertParams{
			Scope:   "repo:fleet",
			Key:     fmt.Sprintf("deploy-extra-%d", i),
			Kind:    "project",
			Tier:    "searchable",
			Summary: fmt.Sprintf("Extra deployment note %d with rollout guidance", i),
			Body:    fmt.Sprintf("Extra deployment body %d: %s", i, strings.Repeat("check rollout metrics ", 12)),
			Source:  "fleet",
			Device:  "lighthouse",
		}); err != nil {
			t.Fatal(err)
		}
	}

	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	ch, _ := eng.Store().GetChannel("general")

	// 1. Long body + many hits stay strictly within proactiveTurnMemoryBudgetBytes and fall back to summary + hint.
	msgs := eng.buildPromptMessages(t.Context(), *ch, []Message{{
		Role:    "user",
		Content: "deploy rollout verification check",
	}}, DefaultAliases())
	userText := msgs[1].Content.(string)
	_, memSection, hasMem := strings.Cut(userText, "[Relevant Fleet Memory")
	if !hasMem {
		t.Fatalf("expected [Relevant Fleet Memory] section, got %q", userText)
	}
	if fullBlock := "[Relevant Fleet Memory" + memSection; len(fullBlock) > proactiveTurnMemoryBudgetBytes {
		t.Fatalf("expected injected memory block <= %d bytes, got %d: %s", proactiveTurnMemoryBudgetBytes, len(fullBlock), fullBlock)
	}
	if !strings.Contains(memSection, "Verify rollout health before closing deployment PRs.") {
		t.Fatalf("expected summary fallback for long body, got %q", memSection)
	}
	if strings.Contains(memSection, strings.Repeat("Detailed step-by-step guidance", 10)) {
		t.Fatalf("did not expect full long body injected into turn context, got %d bytes", len(memSection))
	}

	// 2. No hits: prompt is untouched.
	msgsNoHit := eng.buildPromptMessages(t.Context(), *ch, []Message{{
		Role:    "user",
		Content: "xylophone nebula quantum",
	}}, DefaultAliases())
	if got := msgsNoHit[1].Content.(string); got != "xylophone nebula quantum" {
		t.Fatalf("expected untouched user message when no memory hits, got %q", got)
	}

	// 3. Stopword-only message skips MemorySearch completely.
	deps.mu.Lock()
	callsBefore := deps.searchCalls
	deps.mu.Unlock()
	msgsStop := eng.buildPromptMessages(t.Context(), *ch, []Message{{
		Role:    "user",
		Content: "ok thanks please",
	}}, DefaultAliases())
	deps.mu.Lock()
	callsAfter := deps.searchCalls
	deps.mu.Unlock()
	if callsAfter != callsBefore {
		t.Fatalf("expected stopword-only prompt to skip MemorySearch, got %d -> %d calls", callsBefore, callsAfter)
	}
	if got := msgsStop[1].Content.(string); got != "ok thanks please" {
		t.Fatalf("expected untouched stopword user message, got %q", got)
	}

	// 4. MemorySearch error is failure-safe across prompt building, fleet_spawn_agent, and fleet_kill_agent.
	deps.mu.Lock()
	deps.searchErr = errors.New("memory db unavailable")
	deps.mu.Unlock()

	msgsErr := eng.buildPromptMessages(t.Context(), *ch, []Message{{
		Role:    "user",
		Content: "spawn a session to deploy",
	}}, DefaultAliases())
	if got := msgsErr[1].Content.(string); got != "spawn a session to deploy" {
		t.Fatalf("expected failure-safe user prompt on MemorySearch error, got %q", got)
	}
	tctx := &toolExecContext{ChannelID: "general", Source: "approval", Config: eng.Config(), BypassHITL: true, ApprovedReplay: true}
	spawnOut, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "sp-err",
		Type:     "function",
		Function: ToolCallFunction{Name: "fleet_spawn_agent", Arguments: `{"harness":"claude","device":"laptop","prompt":"deploy"}`},
	}, tctx)
	if err != nil || strings.Contains(spawnOut, "relevant_memory") {
		t.Fatalf("expected failure-safe spawn without relevant_memory on search error, err=%v out=%s", err, spawnOut)
	}
	killOut, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "kill-err",
		Type:     "function",
		Function: ToolCallFunction{Name: "fleet_kill_agent", Arguments: `{"session_id":"laptop:claude:1"}`},
	}, tctx)
	if err != nil || strings.Contains(killOut, "relevant_memory") {
		t.Fatalf("expected failure-safe kill without relevant_memory on search error, err=%v out=%s", err, killOut)
	}
}

func TestProactiveMemoryEndToEndTurnRequestIncludesMemory(t *testing.T) {
	t.Parallel()
	var seenUserPrompt string
	var mu sync.Mutex
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err == nil {
			for _, m := range req.Messages {
				if m.Role == "user" {
					if s, ok := m.Content.(string); ok {
						mu.Lock()
						seenUserPrompt = s
						mu.Unlock()
					}
				}
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Ready to spawn with merge when ready.\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	tmp := t.TempDir()
	deps := newMemoryTestDeps(t)
	seedSpawnMergeMemories(t, deps.mem)

	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := eng.Config()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "test-key"
	cfg.Routing.Mode = RoutingModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ch, err := eng.Store().GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	msg, err := eng.Store().AppendMessage(Message{
		ChannelID:    "general",
		ContextEpoch: ch.ContextEpoch,
		Role:         "user",
		Content:      "spawn a session to do X",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.runAgentTurn(t.Context(), eng.Config(), *ch, "chat", msg.Content, cfg.Models.DefaultChat, turnOptions{
		UserMessageID: msg.ID,
	}); err != nil {
		t.Fatalf("runAgentTurn failed: %v", err)
	}

	mu.Lock()
	gotPrompt := seenUserPrompt
	mu.Unlock()
	if !strings.Contains(gotPrompt, "global/spawn-merge-proactively") || !strings.Contains(gotPrompt, "unresolved review threads") {
		t.Fatalf("expected full spawn-merge-proactively memory in outbound LLM user prompt, got: %q", gotPrompt)
	}
}
