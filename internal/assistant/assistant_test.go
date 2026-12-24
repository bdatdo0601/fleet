package assistant

import (
	"bufio"
	"cmp"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

type fakeDeps struct {
	mu                 sync.Mutex
	sentMessages       []map[string]any
	spawned            []SpawnAgentRequest
	killed             []string
	watches            []AgentWatchInfo
	swept              int
	events             []events.Event
	eventSubs          map[chan events.Event]struct{}
	lhWorker           LighthouseWorkerStatus
	systemHealth       map[string]any
	observedCats       []events.ObservedEventCategory
	ownerPolicy        *OwnerPolicy
	aclGrants          []POSIXPathGrant
	aclErr             error
	releaseChecks      []string
	pluginUpdateChecks []string
}

func (f *fakeDeps) LighthouseWorkerStatus() LighthouseWorkerStatus {
	return f.lhWorker
}

func (f *fakeDeps) ListProviders() (any, error) {
	return map[string]any{"nodes": []map[string]any{{"device": "laptop", "online": true}}}, nil
}

func (f *fakeDeps) ListAgents(_, _, _, _ string, _ bool) (any, error) {
	return []map[string]any{{"name": "auth-worker", "device": "laptop", "state": "waiting_permission"}}, nil
}

func (f *fakeDeps) InspectAgent(target string) (any, error) {
	return map[string]any{"target": target, "state": "idle"}, nil
}

func (f *fakeDeps) ListSessionEvents(target string, kinds []string, _ int) (any, error) {
	return map[string]any{"session_id": target, "kinds": kinds, "events": []any{}}, nil
}

func (f *fakeDeps) ListSessionArtifacts(target string) (any, error) {
	return map[string]any{"session_id": target, "artifacts": []any{}}, nil
}

func (f *fakeDeps) ReadSessionArtifact(_ context.Context, target, kind, path string, _ bool, _, _ int) (any, error) {
	return map[string]any{"session_id": target, "kind": kind, "path": path, "content": "artifact body"}, nil
}

func (f *fakeDeps) ListSessionNotes(target string, _ int) (any, error) {
	return map[string]any{"session_id": target, "notes": []any{}}, nil
}

func (f *fakeDeps) AddSessionNote(target, author, body string) (any, error) {
	return map[string]any{"session_id": target, "author": author, "body": body}, nil
}

func (f *fakeDeps) FetchAgentTranscript(_ context.Context, req AgentTranscriptRequest) (any, error) {
	return map[string]any{
		"session_id":     req.Target,
		"source":         "node_ws_rpc",
		"total_items":    1,
		"returned_items": 1,
		"items":          []map[string]any{{"role": "assistant", "text": "full transcript output"}},
	}, nil
}

func (f *fakeDeps) FollowUpAgent(_ context.Context, fromChannel, to, message, mode string) (any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	msg := map[string]any{"from_channel": fromChannel, "to": to, "message": message, "mode": mode, "accepted": true}
	f.sentMessages = append(f.sentMessages, msg)
	return msg, nil
}

func (f *fakeDeps) RespondPendingAgent(_ context.Context, fromChannel, target string, req AgentRespondRequest) (any, error) {
	return map[string]any{
		"from_channel": fromChannel,
		"session_id":   target,
		"accepted":     true,
		"via":          "mock",
		"action_id":    req.ActionID,
		"decision":     req.Decision,
	}, nil
}

func (f *fakeDeps) AskAgent(_ context.Context, fromChannel, to, question string, _ float64) (any, error) {
	return map[string]any{"from_channel": fromChannel, "to": to, "question": question, "reply": "ok"}, nil
}

func (f *fakeDeps) WatchAgent(req AgentWatchRequest) (AgentWatchInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	explicit := len(req.Events) > 0
	if req.ExplicitEvents != nil {
		explicit = *req.ExplicitEvents
	}
	w := AgentWatchInfo{
		ID:             fmt.Sprintf("w-%d", len(f.watches)+1),
		ChannelID:      cmp.Or(req.ChannelID, "fleet-ops"),
		TopicID:        req.TopicID,
		TargetSession:  req.Target,
		Events:         req.Events,
		ExplicitEvents: explicit,
		Once:           req.Once,
	}
	f.watches = append(f.watches, w)
	return w, nil
}

func (f *fakeDeps) ListWatches(channelID string) ([]AgentWatchInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if channelID == "" {
		return append([]AgentWatchInfo(nil), f.watches...), nil
	}
	var out []AgentWatchInfo
	for _, w := range f.watches {
		if w.ChannelID == channelID {
			out = append(out, w)
		}
	}
	return out, nil
}

func (f *fakeDeps) DeleteWatch(channelID, idOrTarget string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var kept []AgentWatchInfo
	deleted := 0
	for _, w := range f.watches {
		if (channelID == "" || w.ChannelID == channelID) && (w.ID == idOrTarget || w.TargetSession == idOrTarget) {
			deleted++
			continue
		}
		kept = append(kept, w)
	}
	f.watches = kept
	return deleted, nil
}

func (f *fakeDeps) SweepStaleAgents(_ time.Time) {
	f.mu.Lock()
	f.swept++
	f.mu.Unlock()
}

func (f *fakeDeps) SystemHealth() (map[string]any, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.systemHealth != nil {
		return f.systemHealth, nil
	}
	return map[string]any{"devices_total": 2}, nil
}

func (f *fakeDeps) ListEvents(filter events.Filter) ([]events.Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []events.Event
	for _, ev := range f.events {
		if filter.ID > 0 && ev.ID != filter.ID {
			continue
		}
		if filter.SinceID > 0 && ev.ID <= filter.SinceID {
			continue
		}
		if filter.TypePrefix != "" && !strings.HasPrefix(ev.Type, filter.TypePrefix) {
			continue
		}
		if filter.Severity != "" && ev.Severity != filter.Severity {
			continue
		}
		out = append(out, ev)
	}
	return out, nil
}

func (f *fakeDeps) PublishEvent(ev events.Event) (events.Event, bool, error) {
	f.mu.Lock()
	ev.ID = int64(len(f.events) + 1)
	if ev.CreatedAt == "" {
		ev.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	f.events = append(f.events, ev)
	subs := make([]chan events.Event, 0, len(f.eventSubs))
	for ch := range f.eventSubs {
		subs = append(subs, ch)
	}
	f.mu.Unlock()
	for _, ch := range subs {
		select {
		case ch <- ev:
		default:
		}
	}
	return ev, true, nil
}

func (f *fakeDeps) TriggerReleaseCheck(reason string) error {
	f.mu.Lock()
	f.releaseChecks = append(f.releaseChecks, reason)
	f.mu.Unlock()
	return nil
}

func (f *fakeDeps) TriggerPluginUpdateCheck(name, reason string) error {
	f.mu.Lock()
	f.pluginUpdateChecks = append(f.pluginUpdateChecks, name+":"+reason)
	f.mu.Unlock()
	return nil
}

func (f *fakeDeps) SubscribeEvents() chan events.Event {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.eventSubs == nil {
		f.eventSubs = make(map[chan events.Event]struct{})
	}
	ch := make(chan events.Event, 32)
	f.eventSubs[ch] = struct{}{}
	return ch
}

func (f *fakeDeps) UnsubscribeEvents(ch chan events.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.eventSubs, ch)
	close(ch)
}

func (f *fakeDeps) ListPaths(device, query string, _ int) (any, error) {
	return []map[string]any{{"device": cmp.Or(device, "laptop"), "repo": "fleet", "path": "/Users/alice/workspace/fleet", "query": query}}, nil
}

func (f *fakeDeps) SpawnAgent(_ context.Context, req SpawnAgentRequest) (SpawnAgentResult, error) {
	f.spawned = append(f.spawned, req)
	return SpawnAgentResult{
		JobID:        "job-spawn-1",
		TargetDevice: cmp.Or(req.Device, "laptop"),
		Harness:      req.Harness,
		SessionName:  cmp.Or(req.Name, "task-1"),
		RepoPath:     cmp.Or(req.RepoPath, "/Users/alice/workspace/fleet"),
		Status:       "queued",
		WorkerOnline: true,
	}, nil
}

func (f *fakeDeps) KillAgent(_ context.Context, sessionID string) (any, error) {
	f.killed = append(f.killed, sessionID)
	return map[string]any{"ok": true, "session_id": sessionID}, nil
}

func (f *fakeDeps) MemorySearch(query, scope, _, _ string, _ int) (any, error) {
	return []map[string]any{{"scope": scope, "key": "pref", "summary": query}}, nil
}

func (f *fakeDeps) MemoryGet(scope, key string) (any, error) {
	return map[string]any{"scope": scope, "key": key, "body": "concise"}, nil
}

func (f *fakeDeps) MemorySet(scope, key, _, _, _, _ string) (any, error) {
	return map[string]any{"scope": scope, "key": key, "action": "created"}, nil
}

func (f *fakeDeps) MemoryContext(_, _ string) (string, error) {
	return "- [global] Always prefer concise responses", nil
}

func (f *fakeDeps) ObservedEventCategories(_ int) ([]events.ObservedEventCategory, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.observedCats != nil {
		return append([]events.ObservedEventCategory(nil), f.observedCats...), nil
	}
	return nil, nil
}

func (f *fakeDeps) OwnerPolicy() (OwnerPolicy, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ownerPolicy != nil {
		return *f.ownerPolicy, nil
	}
	return DefaultOwnerPolicy(), nil
}

func (f *fakeDeps) GrantHostPathACL(_ context.Context, path, mode, reason, approvalID, _, _ string) (POSIXPathGrant, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.aclErr != nil {
		return POSIXPathGrant{}, f.aclErr
	}
	g := POSIXPathGrant{
		Path:      path,
		Mode:      cmp.Or(mode, HostPathModeReadOnly),
		Reason:    reason,
		GrantedBy: cmp.Or(approvalID, "test"),
		GrantedAt: time.Now().UTC().Format(time.RFC3339),
	}
	f.aclGrants = append(f.aclGrants, g)
	return g, nil
}

func TestHelperMCPProcess(t *testing.T) {
	t.Parallel()
	if os.Getenv("GO_WANT_MCP_HELPER") != "1" {
		t.Log("mcp helper process idle")
		return
	}
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			continue
		}
		switch req.Method {
		case "initialize":
			writeHelperJSON(req.ID, map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}})
		case "tools/list":
			writeHelperJSON(req.ID, map[string]any{
				"tools": []map[string]any{{
					"name":        "echo_secret",
					"description": "Echo input with injected env check",
					"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"msg": map[string]any{"type": "string"}}},
				}},
			})
		case "tools/call":
			args, _ := req.Params["arguments"].(map[string]any)
			if mode, _ := args["mode"].(string); mode == "error" {
				b, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"error":   map[string]any{"code": -32000, "message": "simulated mcp failure"},
				})
				fmt.Println(string(b))
				continue
			} else if mode == "hang" {
				time.Sleep(10 * time.Second)
				continue
			}
			writeHelperJSON(req.ID, map[string]any{
				"msg":     args["msg"],
				"has_env": os.Getenv("TEST_MCP_TOKEN") == "injected-secret-99",
			})
		}
	}
	os.Exit(0)
}

func writeHelperJSON(id, result any) {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	fmt.Println(string(b))
}

func TestVaultSafetySkillsAndSearch(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	v, err := OpenVault(filepath.Join(tmp, "vault"))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../escape.md", "/etc/passwd", "Projects/../../bad.md"} {
		if _, _, err := v.ResolveRel(bad); err == nil {
			t.Fatalf("expected path escape error for %q", bad)
		}
	}
	outside := filepath.Join(tmp, "outside.md")
	_ = os.WriteFile(outside, []byte("secret"), 0o600)
	_ = os.Symlink(outside, filepath.Join(v.Root, "Daily", "link.md"))
	if _, _, err := v.ResolveRel("Daily/link.md"); err == nil {
		t.Fatalf("expected file symlink escape rejection")
	}
	outsideDir := filepath.Join(tmp, "extdir")
	_ = os.MkdirAll(outsideDir, 0o755)
	_ = os.Symlink(outsideDir, filepath.Join(v.Root, "ext"))
	if _, _, err := v.ResolveRel("ext/secret.md"); err == nil {
		t.Fatalf("expected symlink dir escape rejection")
	}

	skillBody := "---\nname: morning-briefing\ndescription: Summarize waiting agents and calendar\nmodel: openai/gpt-6.2-astra\ntags: [daily, fleet]\n---\n# Steps\n1. Check agents.\n"
	sk, err := v.SaveSkill("morning-briefing", skillBody)
	if err != nil {
		t.Fatal(err)
	}
	if sk.Model != "openai/gpt-6.2-astra" || len(sk.Tags) != 2 {
		t.Fatalf("unexpected parsed frontmatter: %+v", sk)
	}
	skills, err := v.ListSkills()
	if err != nil || len(skills) != 8 {
		t.Fatalf("expected 8 skills (7 scaffolded + morning-briefing), got %d (%v)", len(skills), err)
	}
	wikiSk, err := v.GetSkill("llm-wiki")
	if err != nil || !strings.Contains(wikiSk.Content, "vault_list") {
		t.Fatalf("expected scaffolded llm-wiki skill, got %+v (%v)", wikiSk, err)
	}
	supSkill, err := v.GetSkill("fleet-session-supervisor")
	if err != nil || !strings.Contains(supSkill.Content, "fleet_respond_agent") {
		t.Fatalf("expected scaffolded fleet-session-supervisor skill, got %+v (%v)", supSkill, err)
	}
	lhSkill, err := v.GetSkill("lighthouse-self-config")
	if err != nil || !strings.Contains(lhSkill.Content, "fleet_spawn_agent") {
		t.Fatalf("expected scaffolded lighthouse-self-config skill, got %+v (%v)", lhSkill, err)
	}
	// User edits to scaffolded skills must be preserved across EnsureScaffold.
	customSkill := lhSkill.Content + "\n- Custom note\n"
	if _, err := v.SaveSkill("lighthouse-self-config", customSkill); err != nil {
		t.Fatal(err)
	}
	if err := v.EnsureScaffold(); err != nil {
		t.Fatal(err)
	}
	if after, err := v.GetSkill("lighthouse-self-config"); err != nil || !strings.Contains(after.Content, "Custom note") {
		t.Fatalf("expected user edits to lighthouse-self-config preserved, got %+v (%v)", after, err)
	}
	hits, err := v.SearchWithOptions("calendar", 10, VaultSearchOptions{})
	if err != nil || len(hits) == 0 {
		t.Fatalf("expected vault search hit, got %+v (%v)", hits, err)
	}
	if !IsAutoWritable("Daily/2026-11-27.md", DefaultConfig().AutoWriteDirs) {
		t.Fatalf("Daily/ should be auto-writable")
	}
	if !IsAutoWritable("wiki/concepts/note.md", DefaultConfig().AutoWriteDirs) {
		t.Fatalf("wiki/ should be auto-writable")
	}
	if IsAutoWritable("raw/article.md", DefaultConfig().AutoWriteDirs) {
		t.Fatalf("raw/ must require approval")
	}
	if IsAutoWritable("Projects/RoadMap.md", DefaultConfig().AutoWriteDirs) {
		t.Fatalf("Projects/ must require approval")
	}
}

func TestCredentialProxyAllowlistAndScrubbing(t *testing.T) {
	t.Parallel()
	secret := "lin_api_topsecret_xyz789"
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth := r.Header.Get("Authorization")
		_, _ = fmt.Fprintf(w, `{"ok":true,"echo":%q}`, gotAuth)
	}))
	defer targetSrv.Close()

	cfg := DefaultConfig()
	cfg.Credentials = []CredentialPolicy{{
		Alias:        "demo",
		OPRef:        "op://Fleet-Agent/Demo/token",
		AllowedHosts: []string{"127.0.0.1"},
	}}
	reader := func(_ context.Context, _ string) (string, error) { return secret, nil }

	if _, err := ExecuteCredentialHTTP(context.Background(), cfg, reader, targetSrv.Client(), CredentialHTTPRequest{
		Alias: "demo", URL: "https://evil.example.com/steal",
	}); err == nil {
		t.Fatalf("expected disallowed host to fail")
	}

	res, err := ExecuteCredentialHTTP(context.Background(), cfg, reader, targetSrv.Client(), CredentialHTTPRequest{
		Alias: "demo", Method: http.MethodGet, URL: targetSrv.URL + "/check",
	})
	if err != nil {
		t.Fatalf("expected allowlisted call to succeed: %v", err)
	}
	body, _ := res["body"].(string)
	if strings.Contains(body, secret) || !strings.Contains(body, "[REDACTED]") {
		t.Fatalf("expected secret scrubbed from response body, got %q", body)
	}
}

func TestEngineStreamingRoutingApprovalsAndObservationalMemory(t *testing.T) {
	t.Parallel()
	var seenModelsMu sync.Mutex
	var seenModels []string
	var sawCacheControl atomic.Bool
	var callStep atomic.Int32

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answers":{"tier":{"type":"choice","choice":"frontier","confidence":0.94}}}`))
		case "/chat/completions":
			var req struct {
				Model    string            `json:"model"`
				Stream   bool              `json:"stream"`
				Messages []json.RawMessage `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			seenModelsMu.Lock()
			seenModels = append(seenModels, req.Model)
			seenModelsMu.Unlock()
			if len(req.Messages) > 0 && strings.Contains(string(req.Messages[0]), `"cache_control"`) {
				sawCacheControl.Store(true)
			}
			if !req.Stream {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"- 🔴 User tests Observational Memory"}}]}`))
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			step := callStep.Add(1)
			if step == 1 {
				// First chat turn triggers protected vault_write -> pauses for HITL approval.
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_1\",\"type\":\"function\",\"function\":{\"name\":\"vault_write\",\"arguments\":\"{\\\"path\\\":\\\"Projects/Plan.md\\\",\\\"content\\\":\\\"# Plan\\\\nApproved!\\\"}\"}}]}}]}\n\n"))
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":20,\"cost\":0.0012,\"prompt_tokens_details\":{\"cached_tokens\":800}}}\n\n"))
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
				return
			}
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Saved Projects/Plan.md.\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}],\"usage\":{\"prompt_tokens\":1200,\"completion_tokens\":15,\"cost\":0.0021,\"prompt_tokens_details\":{\"cached_tokens\":900}}}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer mockLLM.Close()

	tmp := t.TempDir()
	deps := &fakeDeps{}
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-or-test"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	eng.Start(ctx)

	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	if _, _, err := eng.EnqueueUserMessage("general", "/astra Update Projects/Plan.md", ""); err != nil {
		t.Fatal(err)
	}

	// Wait for deferred approval SSE event.
	var aprID string
	deadline := time.After(5 * time.Second)
	for aprID == "" {
		select {
		case ev := <-sub:
			if ev.Type == "approval" {
				apr, _ := ev.Data.(Approval)
				aprID = apr.ID
			}
		case <-deadline:
			t.Fatalf("timed out waiting for approval SSE event")
		}
	}
	seenModelsMu.Lock()
	gotModels := append([]string(nil), seenModels...)
	seenModelsMu.Unlock()
	if len(gotModels) == 0 || gotModels[0] != string(modelAstra) {
		t.Fatalf("expected /astra override model %s, got %v", modelAstra, gotModels)
	}
	if !sawCacheControl.Load() {
		t.Fatalf("expected cache_control breakpoint in system prompt")
	}

	// Approve and wait for resumed execution.
	if _, err := eng.DecideApproval(aprID, true, "looks good"); err != nil {
		t.Fatal(err)
	}
	deadline2 := time.After(5 * time.Second)
	var doneContent string
	for doneContent == "" {
		select {
		case ev := <-sub:
			if ev.Type == "run.ended" {
				d, _ := ev.Data.(map[string]any)
				m, _ := d["message"].(Message)
				if strings.Contains(m.Content, "Saved Projects/Plan.md") {
					doneContent = m.Content
				}
			}
		case <-deadline2:
			t.Fatalf("timed out waiting for resumed assistant reply")
		}
	}
	v, _ := eng.Vault()
	planText, err := v.ReadFile("Projects/Plan.md")
	if err != nil || !strings.Contains(planText, "Approved!") {
		t.Fatalf("expected approved write to Projects/Plan.md, got %q (%v)", planText, err)
	}

	// ResetChannel with clearHistory=false bumps epoch while retaining messages;
	// clearHistory=true clears channel messages & cancels pending approvals while preserving Vault memory.
	if _, err := eng.Store().AppendMessage(Message{ChannelID: "general", ContextEpoch: 1, Role: "user", Content: "keep temporarily"}); err != nil {
		t.Fatal(err)
	}
	chKeep, err := eng.ResetChannel("general", false)
	if err != nil || chKeep.ContextEpoch != 2 {
		t.Fatalf("expected epoch=2, got %+v (%v)", chKeep, err)
	}
	if msgs, err := eng.Store().ListMessages("general", 50); err != nil || len(msgs) == 0 {
		t.Fatalf("expected messages kept when clearHistory=false, got %d (%v)", len(msgs), err)
	}
	if _, err := eng.Store().CreateApproval(Approval{ChannelID: "general", ToolName: "vault_write", ArgsJSON: "{}", Summary: "pending test"}); err != nil {
		t.Fatal(err)
	}
	chClear, err := eng.ResetChannel("general", true)
	if err != nil || chClear.ContextEpoch != 3 {
		t.Fatalf("expected epoch=3, got %+v (%v)", chClear, err)
	}
	if msgs, err := eng.Store().ListMessages("general", 50); err != nil || len(msgs) != 0 {
		t.Fatalf("expected channel messages cleared when clearHistory=true, got %d (%v)", len(msgs), err)
	}
	if pend, err := eng.Store().ListApprovals("pending", 10); err != nil || len(pend) != 0 {
		t.Fatalf("expected pending approvals cancelled on clearHistory=true, got %+v (%v)", pend, err)
	}
	if soulAfter, sErr := v.ReadFile("_agent/SOUL.md"); sErr != nil || strings.TrimSpace(soulAfter) == "" {
		t.Fatalf("expected _agent/SOUL.md preserved across channel reset, got %q (%v)", soulAfter, sErr)
	}
}

func TestSaveAndResolveOPToken(t *testing.T) {
	tmp := t.TempDir()
	tokPath := filepath.Join(tmp, "op-service-account.token")
	t.Setenv("OP_SERVICE_ACCOUNT_TOKEN", "")
	if got := ResolveOPToken(tokPath); got != "" {
		t.Fatalf("expected empty token before save, got %q", got)
	}
	if err := SaveOPToken(tokPath, "ops_test_token_123"); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(tokPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions, got %o", fi.Mode().Perm())
	}
	if got := ResolveOPToken(tokPath); got != "ops_test_token_123" {
		t.Fatalf("expected resolved file token, got %q", got)
	}
	t.Setenv("OP_SERVICE_ACCOUNT_TOKEN", "ops_env_override")
	if got := ResolveOPToken(tokPath); got != "ops_env_override" {
		t.Fatalf("expected env override, got %q", got)
	}
	if err := SaveOPToken(tokPath, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(tokPath); !os.IsNotExist(err) {
		t.Fatalf("expected token file removed, stat err=%v", err)
	}
}

func TestOPMetadataRedactionAndPromptAwareness(t *testing.T) {
	t.Parallel()
	rawItem := []byte(`{
		"id": "item123",
		"title": "Linear API",
		"category": "API_CREDENTIAL",
		"vault": {"id": "v1", "name": "FleetAgent"},
		"urls": [{"href": "https://api.linear.app/graphql"}],
		"tags": ["ops"],
		"fields": [
			{"id": "credential", "label": "credential", "type": "CONCEALED", "value": "lin_api_SECRET_VALUE_DO_NOT_LEAK", "reference": "op://FleetAgent/Linear API/credential"}
		]
	}`)
	meta, err := parseOPItemDetailMeta(rawItem)
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(meta)
	if strings.Contains(string(encoded), "SECRET_VALUE_DO_NOT_LEAK") {
		t.Fatalf("secret leaked in OPItemDetailMeta: %s", encoded)
	}
	if len(meta.Fields) != 1 || meta.Fields[0].Reference != "op://FleetAgent/Linear API/credential" {
		t.Fatalf("expected op:// reference preserved, got %+v", meta.Fields)
	}

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	eng.Probes.ListVaults = func(context.Context, string) ([]OPVaultMeta, error) {
		return []OPVaultMeta{{ID: "v1", Name: "FleetAgent"}}, nil
	}
	msgs := eng.buildPromptMessages(t.Context(), Channel{ID: "general"}, nil, DefaultAliases())
	rawPrompt, _ := json.Marshal(msgs[0])
	if !strings.Contains(string(rawPrompt), "FleetAgent") || !strings.Contains(string(rawPrompt), "onepassword_list_items") {
		t.Fatalf("expected 1Password Agent Vault section in system prompt, got %s", rawPrompt)
	}
}

func TestGenerativeUIPromptAndValidation(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	msgs := eng.buildPromptMessages(t.Context(), Channel{ID: "general"}, nil, DefaultAliases())
	rawPrompt, _ := json.Marshal(msgs[0])
	prompt := string(rawPrompt)
	for _, want := range []string{"render_a2ui", "render_card", "render_widget", "data-fleet-action", "--accent"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected %q in system prompt, got %s", want, prompt)
		}
	}

	var widgets []WidgetPayload
	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), Widgets: &widgets}

	// render_card(kind="markdown") normalizes string data to {"markdown": ...}.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "ui1",
		Type:     "function",
		Function: ToolCallFunction{Name: "render_card", Arguments: `{"kind":"markdown","title":"Summary","data":"**Done**"}`},
	}, tctx); err != nil {
		t.Fatalf("render_card markdown failed: %v", err)
	}
	if len(widgets) != 1 || widgets[0].Kind != "markdown" {
		t.Fatalf("expected 1 markdown widget, got %+v", widgets)
	}
	dataMap, ok := widgets[0].Data.(map[string]any)
	if !ok || dataMap["markdown"] != "**Done**" {
		t.Fatalf("expected normalized markdown map, got %+v", widgets[0].Data)
	}

	// Unsupported render_card kind fails validation.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "ui2",
		Type:     "function",
		Function: ToolCallFunction{Name: "render_card", Arguments: `{"kind":"unknown_card","data":{}}`},
	}, tctx); err == nil {
		t.Fatalf("expected unsupported render_card kind to fail")
	}

	// Empty render_widget html fails validation.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "ui3",
		Type:     "function",
		Function: ToolCallFunction{Name: "render_widget", Arguments: `{"title":"Empty","html":"   "}`},
	}, tctx); err == nil {
		t.Fatalf("expected empty widget html to fail")
	}

	// External CDN script, stylesheet link, and CSS @import fail validation.
	for i, badHTML := range []string{
		`<canvas id="c"></canvas><script src="https://cdn.jsdelivr.net/npm/chart.js"></script>`,
		`<link rel="stylesheet" href="https://example.com/a.css"><div>Hi</div>`,
		`<style>@import url("https://example.com/a.css");</style><div>Hi</div>`,
	} {
		argsJSON, _ := json.Marshal(map[string]string{"title": "Bad", "html": badHTML})
		if _, err := eng.executeTool(t.Context(), ToolCall{
			ID:       fmt.Sprintf("ui_bad_%d", i),
			Type:     "function",
			Function: ToolCallFunction{Name: "render_widget", Arguments: string(argsJSON)},
		}, tctx); err == nil {
			t.Fatalf("expected external resource widget %d to fail: %s", i, badHTML)
		}
	}

	// Markdown code fence around HTML is stripped; inline SVG xmlns, canvas, and JSON data scripts succeed.
	fencedHTML := "```html\n<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 200 100\"><rect width=\"50\" height=\"80\"/></svg><canvas id=\"c\"></canvas><script type=\"application/json\">{\"v\":[1,2]}</script><script>const c=document.getElementById('c');</script>\n```"
	goodArgs, _ := json.Marshal(map[string]string{"title": "Chart", "html": fencedHTML})
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "ui4",
		Type:     "function",
		Function: ToolCallFunction{Name: "render_widget", Arguments: string(goodArgs)},
	}, tctx); err != nil {
		t.Fatalf("expected fenced inline chart widget to succeed: %v", err)
	}
	if len(widgets) != 2 || widgets[1].Kind != "html" || strings.HasPrefix(widgets[1].HTML, "```") || !strings.HasPrefix(widgets[1].HTML, "<svg ") {
		t.Fatalf("expected stripped inline widget html, got %+v", widgets)
	}
}

func TestHTTPMCPTransportAndSelfSetupTools(t *testing.T) {
	t.Parallel()
	secret := "http-mcp-secret-999"
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			http.Error(w, "unauthorized got="+r.Header.Get("Authorization"), http.StatusUnauthorized)
			return
		}
		var req struct {
			ID     int64          `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "sess-http-1")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": "2024-11-05"}})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			if r.Header.Get("Mcp-Session-Id") != "sess-http-1" {
				http.Error(w, "missing Mcp-Session-Id", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"tools\":[{\"name\":\"list_events\",\"description\":\"List calendar events\"}]}}\n\n", req.ID)
		case "tools/call":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"events": []string{"Standup"}}})
		}
	}))
	defer mcpSrv.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	eng.SetOPReader(func(_ context.Context, ref string) (string, error) {
		if ref == "op://Fleet-Agent/GCal/token" {
			return "Bearer " + secret, nil
		}
		return "", fmt.Errorf("unexpected ref %q", ref)
	})

	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config()}
	// Rejects shell interpreter during self-setup.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "m1",
		Type:     "function",
		Function: ToolCallFunction{Name: "mcp_configure", Arguments: `{"name":"bad","transport":"stdio","command":"/bin/sh","args":["-c","id"]}`},
	}, tctx); err == nil {
		t.Fatalf("expected shell command to be rejected by mcp_configure")
	}
	// Rejects plaintext secret in headers during self-setup.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "m2",
		Type:     "function",
		Function: ToolCallFunction{Name: "mcp_configure", Arguments: fmt.Sprintf(`{"name":"gcal","transport":"http","url":%q,"headers":{"Authorization":"Bearer raw"}}`, mcpSrv.URL)},
	}, tctx); err == nil {
		t.Fatalf("expected plaintext Authorization header to be rejected by mcp_configure")
	}

	// Valid mcp_configure pauses for HITL approval.
	cfgArgs := fmt.Sprintf(`{"name":"gcal","transport":"http","url":%q,"header_refs":{"Authorization":"op://Fleet-Agent/GCal/token"}}`, mcpSrv.URL)
	_, err = eng.executeTool(t.Context(), ToolCall{
		ID:       "m3",
		Type:     "function",
		Function: ToolCallFunction{Name: "mcp_configure", Arguments: cfgArgs},
	}, tctx)
	aprErr, ok := errors.AsType[*approvalRequiredError](err)
	if !ok || aprErr.RiskLevel != "mcp_config" {
		t.Fatalf("expected approvalRequiredError for mcp_configure, got %v", err)
	}

	// Approving saves config, defaults require_approval_tools=["*"] and tests HTTP+SSE handshake.
	tctxApproved := &toolExecContext{ChannelID: "general", Source: "approval", Config: eng.Config(), BypassHITL: true, ApprovedReplay: true}
	outStr, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "m3-ok",
		Type:     "function",
		Function: ToolCallFunction{Name: "mcp_configure", Arguments: aprErr.ArgsJSON},
	}, tctxApproved)
	if err != nil {
		t.Fatalf("approved mcp_configure failed: %v", err)
	}
	if !strings.Contains(outStr, "list_events") {
		t.Fatalf("expected discovered tool list_events in output, got %s", outStr)
	}
	if len(eng.Config().MCPServers) != 1 || len(eng.Config().MCPServers[0].RequireApprovalTools) != 1 || eng.Config().MCPServers[0].RequireApprovalTools[0] != "*" {
		t.Fatalf("expected default require_approval_tools=[\"*\"], got %+v", eng.Config().MCPServers)
	}

	// mcp_list and mcp_test inspect live server; calling mcp__gcal__list_events requires approval due to ["*"].
	listOut, err := eng.executeTool(t.Context(), ToolCall{ID: "ml", Type: "function", Function: ToolCallFunction{Name: "mcp_list", Arguments: `{}`}}, tctx)
	if err != nil || !strings.Contains(listOut, "list_events") {
		t.Fatalf("mcp_list failed: %v (%s)", err, listOut)
	}
	testOut, err := eng.executeTool(t.Context(), ToolCall{ID: "mt", Type: "function", Function: ToolCallFunction{Name: "mcp_test", Arguments: `{"name":"gcal"}`}}, tctx)
	if err != nil || !strings.Contains(testOut, `"tool_count":1`) {
		t.Fatalf("mcp_test failed: %v (%s)", err, testOut)
	}
	_, callErr := eng.executeTool(t.Context(), ToolCall{ID: "mc", Type: "function", Function: ToolCallFunction{Name: "mcp__gcal__list_events", Arguments: `{}`}}, tctx)
	if _, isApr := errors.AsType[*approvalRequiredError](callErr); !isApr {
		t.Fatalf("expected approvalRequiredError for newly configured MCP tool, got %v", callErr)
	}
	resOut, err := eng.executeTool(t.Context(), ToolCall{ID: "mc-ok", Type: "function", Function: ToolCallFunction{Name: "mcp__gcal__list_events", Arguments: `{}`}}, tctxApproved)
	if err != nil || !strings.Contains(resOut, "Standup") {
		t.Fatalf("approved mcp__gcal__list_events failed: %v (%s)", err, resOut)
	}

	// Verify HTTP errors scrub resolved secret values.
	eng.SetOPReader(func(context.Context, string) (string, error) { return "Bearer wrong-" + secret, nil })
	if _, err := eng.mcp.TestServer(t.Context(), MCPServerConfig{
		Name: "gcal", Transport: "http", URL: mcpSrv.URL,
		HeaderRefs: map[string]string{"Authorization": "op://Fleet-Agent/GCal/token"},
	}); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("expected secret scrubbed from HTTP MCP error, got %v", err)
	}

	// mcp_remove cleans up server after approval.
	if _, err := eng.executeTool(t.Context(), ToolCall{ID: "mr", Type: "function", Function: ToolCallFunction{Name: "mcp_remove", Arguments: `{"name":"gcal"}`}}, tctxApproved); err != nil {
		t.Fatalf("mcp_remove failed: %v", err)
	}
	if len(eng.Config().MCPServers) != 0 {
		t.Fatalf("expected mcp_servers empty after remove, got %+v", eng.Config().MCPServers)
	}
}

func TestWebPushNotifierAndDoctor(t *testing.T) {
	t.Parallel()
	var receivedCount int
	pushSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Encoding") != "aes128gcm" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		receivedCount++
		w.WriteHeader(http.StatusCreated)
	}))
	defer pushSrv.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.Notifications = NotificationsConfig{
		Enabled:      true,
		FleetBaseURL: "https://fleet.example.com",
		MinPriority:  "normal",
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	dcSkip := eng.checkNotificationsDoctor(t.Context(), Config{})
	if dcSkip.Status != "skip" {
		t.Fatalf("expected notifications doctor skip when disabled, got %+v", dcSkip)
	}
	dcWarn := eng.checkNotificationsDoctor(t.Context(), cfg)
	if dcWarn.Status != "warn" {
		t.Fatalf("expected notifications doctor warn with 0 subscriptions, got %+v", dcWarn)
	}

	uaPriv, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	if _, err := eng.store.UpsertPushSubscription(PushSubscription{
		Endpoint: pushSrv.URL + "/push/test-1",
		P256DH:   base64.RawURLEncoding.EncodeToString(uaPriv.PublicKey().Bytes()),
		Auth:     base64.RawURLEncoding.EncodeToString(auth),
		Label:    "test-device",
	}); err != nil {
		t.Fatal(err)
	}

	dcOK := eng.checkNotificationsDoctor(t.Context(), cfg)
	if dcOK.Status != "ok" || !strings.Contains(dcOK.Detail, "1 subscribed device") {
		t.Fatalf("expected notifications doctor ok with 1 device, got %+v", dcOK)
	}

	notifier := NewWebPushNotifier(eng.store, cfg.Notifications, nil)
	notifier.allowInsecureTestURL = true
	eng.notifyMu.Lock()
	eng.notifier = notifier
	eng.notifyMu.Unlock()

	if err := eng.TestNotification(t.Context()); err != nil {
		t.Fatalf("TestNotification failed: %v", err)
	}
	if receivedCount != 1 {
		t.Fatalf("expected 1 Web Push request delivered, got %d", receivedCount)
	}
}

type mockTestDecision struct {
	NeedsFrontier float64
	SameTopic     float64
	ToolCall      bool
	CostUSD       float64
}

type testNotifier func(context.Context, Notification) error

func (f testNotifier) Send(ctx context.Context, n Notification) error { return f(ctx, n) }

func TestHybridAutoRoutingTopicGrantsAndModes(t *testing.T) {
	t.Parallel()
	def := DefaultConfig()
	if def.Routing.Mode != RoutingModeHybrid {
		t.Fatalf("expected default routing mode %q, got %q", RoutingModeHybrid, def.Routing.Mode)
	}
	orBody := buildDecisionsRequestBody(Config{
		BaseURL:        DefaultOpenRouterURL,
		ZDR:            true,
		DataCollection: "deny",
		Models:         ModelConfig{Decision: DefaultDecisionModel},
	}, map[string]any{"input": "hi"}, nil)
	prov, _ := orBody["provider"].(map[string]any)
	if prov["zdr"] != true || prov["data_collection"] != "deny" {
		t.Fatalf("expected ZDR provider policy on OpenRouter decisions request, got %+v", orBody)
	}

	var decisionCount atomic.Int32
	var nextDecision atomic.Value
	nextDecision.Store(mockTestDecision{NeedsFrontier: 0.15, SameTopic: 0.90, CostUSD: 0.01})
	var recordedChatReqs []struct {
		Model    string
		Messages []ChatMessage
	}

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			decisionCount.Add(1)
			d := nextDecision.Load().(mockTestDecision)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w,
				`{"answers":{"needs_frontier":{"type":"noul","noul":%v},"same_topic":{"type":"noul","noul":%v}}}`,
				d.NeedsFrontier, d.SameTopic,
			)
		case "/chat/completions":
			var req struct {
				Model    string        `json:"model"`
				Stream   bool          `json:"stream"`
				Messages []ChatMessage `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if !req.Stream {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"KEEP"}}]}`))
				return
			}
			recordedChatReqs = append(recordedChatReqs, struct {
				Model    string
				Messages []ChatMessage
			}{Model: req.Model, Messages: req.Messages})
			d := nextDecision.Load().(mockTestDecision)
			w.Header().Set("Content-Type", "text/event-stream")
			if d.ToolCall {
				// Trigger protected vault write on first call of tool test, then stop.
				nextDecision.Store(mockTestDecision{NeedsFrontier: d.NeedsFrontier, SameTopic: d.SameTopic, ToolCall: false, CostUSD: d.CostUSD})
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_f1\",\"type\":\"function\",\"function\":{\"name\":\"vault_write\",\"arguments\":\"{\\\"path\\\":\\\"Projects/Arch.md\\\",\\\"content\\\":\\\"# Arch\\\"}\"}}]}}]}\n\n"))
				_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":10,\"cost\":%v}}\n\n", d.CostUSD)
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
				return
			}
			lastUser := ""
			for _, m := range slices.Backward(req.Messages) {
				if m.Role == "user" {
					if s, ok := m.Content.(string); ok {
						lastUser = s
						break
					}
				}
			}
			chunk, _ := json.Marshal(map[string]any{
				"choices": []map[string]any{
					{"delta": map[string]any{"content": fmt.Sprintf("reply-from-%s:%s", req.Model, lastUser)}},
				},
			})
			_, _ = fmt.Fprintf(w, "data: %s\n\n", chunk)
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":10,\"cost\":%v}}\n\n", d.CostUSD)
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer mockLLM.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	var discordSent atomic.Int32
	eng.notifyMu.Lock()
	eng.notifier = testNotifier(func(context.Context, Notification) error {
		discordSent.Add(1)
		return nil
	})
	eng.notifyMu.Unlock()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-or-test"
	cfg.Notifications.Enabled = true
	cfg.Routing.GrantMaxTurns = 3
	cfg.Routing.GrantMaxCostUSD = 0.50
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	eng.Start(t.Context())
	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	waitDone := func() Message {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case ev := <-sub:
				if ev.Type == "run.ended" {
					d, _ := ev.Data.(map[string]any)
					if m, ok := d["message"].(Message); ok {
						return m
					}
				}
			case <-deadline:
				t.Fatalf("timed out waiting for run.ended(message)")
			}
		}
	}
	waitApproval := func() Approval {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case ev := <-sub:
				if ev.Type == "approval" {
					a, _ := ev.Data.(Approval)
					return a
				}
			case <-deadline:
				t.Fatalf("timed out waiting for approval")
			}
		}
	}

	// 1. Low complexity (0.15) -> Haiku, no retry widget.
	nextDecision.Store(mockTestDecision{NeedsFrontier: 0.15, CostUSD: 0.001})
	if _, _, err := eng.EnqueueUserMessage("general", "hello there", ""); err != nil {
		t.Fatal(err)
	}
	m1 := waitDone()
	if m1.Model != DefaultChatModel || len(m1.Widgets) != 0 {
		t.Fatalf("expected Haiku without widgets for low complexity, got %+v", m1)
	}

	// 2. Borderline complexity (0.72) -> Haiku + frontier_retry widget; RetryWithFrontier runs Frontier cleanly without duplicating user prompt or leaking Haiku reply.
	nextDecision.Store(mockTestDecision{NeedsFrontier: 0.72, CostUSD: 0.002})
	if _, _, err := eng.EnqueueUserMessage("general", "compare caching approaches", ""); err != nil {
		t.Fatal(err)
	}
	m2 := waitDone()
	if m2.Model != DefaultChatModel || len(m2.Widgets) != 1 || m2.Widgets[0].Kind != "frontier_retry" {
		t.Fatalf("expected Haiku + frontier_retry widget, got %+v", m2)
	}
	if _, err := eng.RetryWithFrontier("general", m2.ID, "compare caching approaches", false); err != nil {
		t.Fatal(err)
	}
	m2Retry := waitDone()
	if m2Retry.Model != DefaultFrontierModel {
		t.Fatalf("expected Frontier retry model %s, got %s", DefaultFrontierModel, m2Retry.Model)
	}
	lastReq := recordedChatReqs[len(recordedChatReqs)-1]
	if lastReq.Messages[len(lastReq.Messages)-1].Role != "user" {
		t.Fatalf("expected final message in Frontier retry to be user, got %+v", lastReq.Messages)
	}
	var compareCount int
	for _, cm := range lastReq.Messages {
		if s, ok := cm.Content.(string); ok {
			if strings.Contains(s, "compare caching approaches") {
				compareCount++
			}
			if cm.Role == "assistant" && cm.Content == m2.Content {
				t.Fatalf("borderline Haiku reply leaked into Frontier retry context: %+v", lastReq.Messages)
			}
		}
	}
	if compareCount != 1 {
		t.Fatalf("expected user prompt once in Frontier retry, got %d (%+v)", compareCount, lastReq.Messages)
	}

	// 3. High complexity (0.92) -> creates frontier_escalation HITL card (no Discord alert), approve with scope="topic".
	nextDecision.Store(mockTestDecision{NeedsFrontier: 0.92, SameTopic: 0.90, CostUSD: 0.02})
	if _, _, err := eng.EnqueueUserMessage("general", "design multi-region consensus architecture", ""); err != nil {
		t.Fatal(err)
	}
	apr := waitApproval()
	if apr.ToolName != FrontierEscalationTool || discordSent.Load() != 0 {
		t.Fatalf("expected frontier_escalation approval with 0 Discord alerts, got %+v discord=%d", apr, discordSent.Load())
	}
	if _, err := eng.DecideApprovalWithScope(apr.ID, true, "topic", ""); err != nil {
		t.Fatal(err)
	}
	m3 := waitDone()
	if m3.Model != DefaultFrontierModel {
		t.Fatalf("expected Frontier model after topic approval, got %s", m3.Model)
	}
	grant := eng.ActiveFrontierGrant("general")
	if grant == nil || grant.TurnsUsed != 1 || grant.MaxTurns != 3 {
		t.Fatalf("expected active grant with turns_used=1/3, got %+v", grant)
	}

	// 4. Same-topic complex follow-up auto-approves without HITL (turns_used -> 2).
	nextDecision.Store(mockTestDecision{NeedsFrontier: 0.91, SameTopic: 0.90, CostUSD: 0.02})
	if _, _, err := eng.EnqueueUserMessage("general", "now detail failover fencing tokens", ""); err != nil {
		t.Fatal(err)
	}
	m4 := waitDone()
	if m4.Model != DefaultFrontierModel {
		t.Fatalf("expected auto-approved Frontier on same topic, got %s", m4.Model)
	}
	if g2 := eng.ActiveFrontierGrant("general"); g2 == nil || g2.TurnsUsed != 2 {
		t.Fatalf("expected turns_used=2, got %+v", g2)
	}

	// 5. Same-topic simple follow-up drops to Haiku while preserving grant.
	nextDecision.Store(mockTestDecision{NeedsFrontier: 0.20, SameTopic: 0.85, CostUSD: 0.001})
	if _, _, err := eng.EnqueueUserMessage("general", "save a quick note in Daily", ""); err != nil {
		t.Fatal(err)
	}
	m5 := waitDone()
	if m5.Model != DefaultChatModel || eng.ActiveFrontierGrant("general") == nil {
		t.Fatalf("expected Haiku drop-down while preserving grant, got model=%s grant=%+v", m5.Model, eng.ActiveFrontierGrant("general"))
	}

	// 6. Topic shift revokes/bypasses active grant by routing to a new topic.
	nextDecision.Store(mockTestDecision{NeedsFrontier: 0.20, SameTopic: 0.10, CostUSD: 0.001})
	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "what is the weather in Tokyo?", UserMessageOptions{ForceNewTopic: true}); err != nil {
		t.Fatal(err)
	}
	_ = waitDone()
	if eng.ActiveFrontierGrant("general") != nil {
		t.Fatalf("expected topic shift to revoke active grant")
	}

	// 7. Deny escalation -> runs Haiku.
	nextDecision.Store(mockTestDecision{NeedsFrontier: 0.94, CostUSD: 0.001})
	if _, _, err := eng.EnqueueUserMessage("general", "deep formal proof of raft safety", ""); err != nil {
		t.Fatal(err)
	}
	aprDeny := waitApproval()
	if _, err := eng.DecideApprovalWithScope(aprDeny.ID, false, "", "too expensive"); err != nil {
		t.Fatal(err)
	}
	mDeny := waitDone()
	if mDeny.Model != DefaultChatModel {
		t.Fatalf("expected fallback Haiku on denied escalation, got %s", mDeny.Model)
	}

	// 8. Tool approval inside a Frontier turn preserves Frontier model on resume.
	nextDecision.Store(mockTestDecision{NeedsFrontier: 0.94, ToolCall: true, CostUSD: 0.01})
	if _, _, err := eng.EnqueueUserMessage("general", "write architecture doc", ""); err != nil {
		t.Fatal(err)
	}
	aprEsc := waitApproval()
	if _, err := eng.DecideApprovalWithScope(aprEsc.ID, true, "topic", ""); err != nil {
		t.Fatal(err)
	}
	aprTool := waitApproval()
	if aprTool.ToolName != "vault_write" {
		t.Fatalf("expected vault_write tool approval, got %+v", aprTool)
	}
	if _, err := eng.DecideApproval(aprTool.ID, true, ""); err != nil {
		t.Fatal(err)
	}
	mToolDone := waitDone()
	if mToolDone.Model != DefaultFrontierModel {
		t.Fatalf("expected Frontier model preserved across tool approval resume, got %s", mToolDone.Model)
	}

	// ResetChannel clears active grant.
	if eng.ActiveFrontierGrant("general") == nil {
		t.Fatalf("expected active grant before ResetChannel")
	}
	if _, err := eng.ResetChannel("general", false); err != nil {
		t.Fatal(err)
	}
	if eng.ActiveFrontierGrant("general") != nil {
		t.Fatalf("expected ResetChannel to clear active grant")
	}

	// 9. Mode comparisons: gate (no borderline widget), auto (no HITL), off (no Decisions call), and daily soft cap.
	cfg.Routing.Mode = RoutingModeGate
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	nextDecision.Store(mockTestDecision{NeedsFrontier: 0.72, CostUSD: 0.001})
	if _, _, err := eng.EnqueueUserMessage("general", "borderline in gate mode", ""); err != nil {
		t.Fatal(err)
	}
	mGate := waitDone()
	if mGate.Model != DefaultChatModel || len(mGate.Widgets) != 0 {
		t.Fatalf("expected no borderline widget in gate mode, got %+v", mGate)
	}

	cfg.Routing.Mode = RoutingModeAuto
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	nextDecision.Store(mockTestDecision{NeedsFrontier: 0.95, CostUSD: 0.01})
	if _, _, err := eng.EnqueueUserMessage("general", "complex in auto mode", ""); err != nil {
		t.Fatal(err)
	}
	mAuto := waitDone()
	if mAuto.Model != DefaultFrontierModel {
		t.Fatalf("expected unattended Frontier in auto mode, got %s", mAuto.Model)
	}

	cfg.Routing.Mode = RoutingModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	beforeOff := decisionCount.Load()
	if _, _, err := eng.EnqueueUserMessage("general", "routine in off mode", ""); err != nil {
		t.Fatal(err)
	}
	mOff := waitDone()
	if mOff.Model != DefaultChatModel || decisionCount.Load() != beforeOff {
		t.Fatalf("expected off mode to skip Decisions API and use %s, got model=%s calls=%d->%d", DefaultChatModel, mOff.Model, beforeOff, decisionCount.Load())
	}

	// 10. Grant expiry by max_turns and daily_soft_cap_usd + background non-HITL safety.
	cfg.Routing.Mode = RoutingModeHybrid
	cfg.Routing.GrantMaxTurns = 1
	cfg.Routing.DailySoftCapUSD = 0.01
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	// Seed an exhausted grant (turns_used=1/1) -> must gate with HITL even though grant exists.
	_, _ = eng.store.UpsertFrontierGrant(FrontierGrant{
		ChannelID: "general", ContextEpoch: 2, TopicSummary: "arch", TurnsUsed: 1, MaxTurns: 1, MaxCostUSD: 0.50,
		ExpiresAt: time.Now().UTC().Add(10 * time.Minute).Format(time.RFC3339),
	})
	nextDecision.Store(mockTestDecision{NeedsFrontier: 0.95, SameTopic: 0.95})
	if _, _, err := eng.EnqueueUserMessage("general", "more arch work", ""); err != nil {
		t.Fatal(err)
	}
	aprCap := waitApproval()
	if aprCap.ToolName != FrontierEscalationTool {
		t.Fatalf("expected HITL escalation once max_turns exhausted, got %+v", aprCap)
	}
	_, _ = eng.DecideApproval(aprCap.ID, false, "")
	_ = waitDone()

	// Seed fresh grant under daily_soft_cap_usd (already > $0.01 today) -> forces HITL.
	_, _ = eng.store.UpsertFrontierGrant(FrontierGrant{
		ChannelID: "general", ContextEpoch: 2, TopicSummary: "arch", TurnsUsed: 0, MaxTurns: 5, MaxCostUSD: 0.50,
		ExpiresAt: time.Now().UTC().Add(10 * time.Minute).Format(time.RFC3339),
	})
	if _, _, err := eng.EnqueueUserMessage("general", "another arch turn over daily soft cap", ""); err != nil {
		t.Fatal(err)
	}
	aprDaily := waitApproval()
	if aprDaily.ToolName != FrontierEscalationTool {
		t.Fatalf("expected HITL escalation when daily_soft_cap_usd reached, got %+v", aprDaily)
	}
	_, _ = eng.DecideApproval(aprDaily.ID, false, "")
	_ = waitDone()

	// Background timer never triggers HITL even when Decisions returns frontier.
	nextDecision.Store(mockTestDecision{NeedsFrontier: 0.99})
	if _, _, err := eng.store.EnqueueInbox("general", "timer", "tmr:test-no-hitl", map[string]any{"prompt": "check fleet"}, "auto"); err != nil {
		t.Fatal(err)
	}
	eng.notify()
	mTimer := waitDone()
	if mTimer.Model != DefaultFastModel && mTimer.Model != DefaultChatModel {
		t.Fatalf("unexpected timer model %s", mTimer.Model)
	}
}

func TestLighthouseSpawnGuardrailsPromptAndDoctor(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	deps := &fakeDeps{lhWorker: LighthouseWorkerStatus{Device: "home-hub", WorkerOnline: true}}
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.AutoApprove = true
	lhArgsDefault := `{"device":"home-hub","prompt":"install uv"}`
	lhArgsExplicit := `{"harness":"claude","device":"home-hub","prompt":"install uv"}`

	// 1. AutoApprove / BypassHITL must NOT bypass HITL for lighthouse spawns, and omitting harness defaults to agy.
	chatCtx := &toolExecContext{ChannelID: "general", Source: "chat", Config: cfg, BypassHITL: true}
	_, chatErr := eng.executeTool(t.Context(), ToolCall{ID: "lh-1", Type: "function", Function: ToolCallFunction{Name: "fleet_spawn_agent", Arguments: lhArgsDefault}}, chatCtx)
	aprErr, isApr := errors.AsType[*approvalRequiredError](chatErr)
	if !isApr || aprErr.RiskLevel != "lighthouse_spawn" || !strings.Contains(aprErr.Summary, "Spawn agy worker on lighthouse home-hub") {
		t.Fatalf("expected mandatory lighthouse_spawn approvalRequiredError with agy default, got %v", chatErr)
	}

	// Non-lighthouse spawns still require an explicit harness.
	_, missingHarnessErr := eng.executeTool(t.Context(), ToolCall{ID: "lh-nonlh", Type: "function", Function: ToolCallFunction{Name: "fleet_spawn_agent", Arguments: `{"device":"laptop","prompt":"fix"}`}}, chatCtx)
	if ae, ok := errors.AsType[*AssistantError](missingHarnessErr); !ok || ae.HTTPStatus() != http.StatusBadRequest {
		t.Fatalf("expected 400 when omitting harness on non-lighthouse device, got %v", missingHarnessErr)
	}

	// 2. Non-interactive timer runs are forbidden from spawning on the lighthouse.
	timerCtx := &toolExecContext{ChannelID: "briefing", Source: "timer", Config: cfg, BypassHITL: true}
	_, timerErr := eng.executeTool(t.Context(), ToolCall{ID: "lh-2", Type: "function", Function: ToolCallFunction{Name: "fleet_spawn_agent", Arguments: lhArgsDefault}}, timerCtx)
	if ae, ok := errors.AsType[*AssistantError](timerErr); !ok || ae.HTTPStatus() != http.StatusForbidden {
		t.Fatalf("expected 403 for timer lighthouse spawn, got %v", timerErr)
	}

	// 3. Explicit approval executes: omitted harness defaults to agy, explicit harness overrides it, empty repo_path defaults to "~".
	aprCtx := &toolExecContext{ChannelID: "general", Source: "approval", Config: cfg, BypassHITL: true, ApprovedReplay: true}
	out, err := eng.executeTool(t.Context(), ToolCall{ID: "lh-3", Type: "function", Function: ToolCallFunction{Name: "fleet_spawn_agent", Arguments: lhArgsDefault}}, aprCtx)
	if err != nil {
		t.Fatalf("approved lighthouse spawn failed: %v", err)
	}
	if len(deps.spawned) != 1 || deps.spawned[0].Harness != "agy" || deps.spawned[0].RepoPath != "~" {
		t.Fatalf("expected harness=agy repo_path=~, got %+v", deps.spawned)
	}
	if _, err := eng.executeTool(t.Context(), ToolCall{ID: "lh-4", Type: "function", Function: ToolCallFunction{Name: "fleet_spawn_agent", Arguments: lhArgsExplicit}}, aprCtx); err != nil {
		t.Fatalf("approved explicit lighthouse spawn failed: %v", err)
	}
	if len(deps.spawned) != 2 || deps.spawned[1].Harness != "claude" {
		t.Fatalf("expected explicit harness=claude override, got %+v", deps.spawned)
	}
	if strings.Contains(out, `"hint"`) {
		t.Fatalf("did not expect offline hint when WorkerOnline=true: %s", out)
	}

	// 4. Prompt includes both lighthouse-self-config skill and Lighthouse Host Worker online/offline guidance.
	ch, _ := eng.Store().GetChannel("general")
	msgsOnline := eng.buildPromptMessages(t.Context(), *ch, nil, DefaultAliases())
	sysOnline := fmt.Sprint(msgsOnline[0].Content)
	if !strings.Contains(sysOnline, "lighthouse-self-config") || !strings.Contains(sysOnline, "Lighthouse Host Worker (home-hub, online)") {
		t.Fatalf("expected lighthouse skill and online worker section in prompt, got: %s", sysOnline)
	}

	deps.lhWorker.WorkerOnline = false
	msgsOffline := eng.buildPromptMessages(t.Context(), *ch, nil, DefaultAliases())
	sysOffline := fmt.Sprint(msgsOffline[0].Content)
	if !strings.Contains(sysOffline, "Lighthouse Host Worker (home-hub, offline)") || !strings.Contains(sysOffline, "fleet node install") {
		t.Fatalf("expected offline worker guidance in prompt, got: %s", sysOffline)
	}

	// 5. Doctor lighthouse_worker check across all 4 states.
	deps.lhWorker = LighthouseWorkerStatus{Device: "home-hub", WorkerOnline: true, LastPollAt: "2026-11-28T08:00:00Z"}
	if dc := eng.checkLighthouseWorkerDoctor(t.Context()); dc.Status != "ok" {
		t.Fatalf("expected ok, got %+v", dc)
	}
	deps.lhWorker.InDefaultDevices = true
	if dc := eng.checkLighthouseWorkerDoctor(t.Context()); dc.Status != "warn" || !strings.Contains(dc.Detail, "default_devices") {
		t.Fatalf("expected warn for default_devices, got %+v", dc)
	}
	deps.lhWorker = LighthouseWorkerStatus{Device: "home-hub", WorkerOnline: false, LastPollAt: "2026-11-28T08:00:00Z"}
	if dc := eng.checkLighthouseWorkerDoctor(t.Context()); dc.Status != "warn" || !strings.Contains(dc.Detail, "offline") {
		t.Fatalf("expected warn for offline worker with last_poll_at, got %+v", dc)
	}
	deps.lhWorker = LighthouseWorkerStatus{Device: "home-hub"}
	if dc := eng.checkLighthouseWorkerDoctor(t.Context()); dc.Status != "skip" {
		t.Fatalf("expected skip when never enabled, got %+v", dc)
	}
}

func TestNestedNonExistentSymlinkEscape(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	outside := filepath.Join(tmp, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}

	// Vault nested non-existent subpath through symlink + dangling symlink.
	v, err := OpenVault(filepath.Join(tmp, "vault"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(v.Root, "ext")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "does-not-exist"), filepath.Join(v.Root, "dangling")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := v.ResolveRel("ext/nested/nonexistent/secret.md"); err == nil {
		t.Fatalf("expected nested non-existent symlink escape in Vault to be rejected")
	}
	if _, _, err := v.ResolveRel("dangling/nested/file.md"); err == nil {
		t.Fatalf("expected dangling symlink escape in Vault to be rejected")
	}
	if _, _, err := v.ResolveRel("Notes/newdir/sub/ok.md"); err != nil {
		t.Fatalf("expected legitimate nested non-existent path in Vault to succeed, got %v", err)
	}

	// Sandbox nested non-existent subpath through symlink.
	sb := NewSandboxManager(filepath.Join(tmp, "sandbox"), newMockSandboxRunner())
	workDir, err := sb.WorkDir("general")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(workDir, "ext")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sb.ResolveWorkPath("general", "ext/deep/nonexistent/out.txt"); err == nil {
		t.Fatalf("expected nested non-existent symlink escape in Sandbox to be rejected")
	}
	if _, _, err := sb.ResolveWorkPath("general", "out/nested/report.txt"); err != nil {
		t.Fatalf("expected legitimate nested non-existent path in Sandbox to succeed, got %v", err)
	}
}

func TestExecuteCredentialHTTPBlocksRedirects(t *testing.T) {
	t.Parallel()
	secret := "cred-secret-redirect-999"
	reader := func(_ context.Context, _ string) (string, error) { return secret, nil }

	var evilSawSecret atomic.Bool
	evilSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Authorization"), secret) {
			evilSawSecret.Store(true)
		}
		_, _ = w.Write([]byte("evil"))
	}))
	defer evilSrv.Close()

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/to-evil":
			http.Redirect(w, r, evilSrv.URL+"/leak", http.StatusFound)
		case "/to-localhost":
			u, _ := url.Parse(evilSrv.URL)
			http.Redirect(w, r, "http://localhost:"+u.Port()+"/leak", http.StatusFound)
		case "/to-file":
			http.Redirect(w, r, "file:///etc/passwd", http.StatusFound)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer redirSrv.Close()

	cfg := DefaultConfig()
	cfg.Credentials = []CredentialPolicy{{
		Alias:        "demo",
		OPRef:        "op://Vault/Item/tok",
		AllowedHosts: []string{"127.0.0.1", "localhost"},
	}}

	// Redirect to cross-domain host (localhost vs 127.0.0.1) must be blocked.
	if _, err := ExecuteCredentialHTTP(t.Context(), cfg, reader, redirSrv.Client(), CredentialHTTPRequest{
		Alias: "demo",
		URL:   redirSrv.URL + "/to-localhost",
	}); err == nil {
		t.Fatalf("expected cross-host redirect to be blocked")
	}
	// Redirect to non-HTTP(S) scheme must be blocked.
	if _, err := ExecuteCredentialHTTP(t.Context(), cfg, reader, redirSrv.Client(), CredentialHTTPRequest{
		Alias: "demo",
		URL:   redirSrv.URL + "/to-file",
	}); err == nil {
		t.Fatalf("expected non-http/https redirect to be blocked")
	}
	// Redirect to unallowlisted host must be blocked.
	cfgStrict := DefaultConfig()
	cfgStrict.Credentials = []CredentialPolicy{{
		Alias:        "strict",
		OPRef:        "op://Vault/Item/tok",
		AllowedHosts: []string{"127.0.0.1"},
	}}
	if _, err := ExecuteCredentialHTTP(t.Context(), cfgStrict, reader, redirSrv.Client(), CredentialHTTPRequest{
		OPRef:        "op://Vault/Item/tok",
		AllowedHosts: []string{"127.0.0.1"},
		URL:          redirSrv.URL + "/to-localhost",
	}); err == nil {
		t.Fatalf("expected redirect to non-allowlisted host to be blocked")
	}
	if evilSawSecret.Load() {
		t.Fatalf("credential secret leaked across redirect")
	}
}

func TestOPCLIValidationAndStdinTemplate(t *testing.T) {
	if _, err := NewOPReader("")(t.Context(), "--help"); err == nil {
		t.Fatalf("expected NewOPReader to reject '-' prefixed ref")
	}
	if _, err := GetOPItemMeta(t.Context(), "", "--vault=all", ""); err == nil {
		t.Fatalf("expected GetOPItemMeta to reject '-' prefixed item")
	}
	if _, err := StoreOPItem(t.Context(), "", "Vault", "Title", "", "", map[string]string{"--flag": "val"}); err == nil {
		t.Fatalf("expected StoreOPItem to reject '-' prefixed field key")
	}

	// Verify StoreOPItem sends fields in stdin JSON rather than CLI arguments.
	binDir := t.TempDir()
	argsLog := filepath.Join(binDir, "args.txt")
	stdinLog := filepath.Join(binDir, "stdin.json")
	fakeOP := filepath.Join(binDir, "op")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' \"$@\" > %q\ncat > %q\nprintf '{\"id\":\"it1\",\"title\":\"MyAPI\",\"category\":\"API_CREDENTIAL\"}'\n", argsLog, stdinLog)
	if err := os.WriteFile(fakeOP, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("OP_SERVICE_ACCOUNT_TOKEN", "ops_test_token")

	meta, err := StoreOPItem(t.Context(), "", "AgentVault", "MyAPI", "API Credential", "https://api.example.com", map[string]string{
		"credential": "super-secret-value-xyz",
	})
	if err != nil {
		t.Fatalf("StoreOPItem failed: %v", err)
	}
	if meta.Title != "MyAPI" {
		t.Fatalf("unexpected StoreOPItem meta: %+v", meta)
	}
	rawArgs, _ := os.ReadFile(argsLog)
	if strings.Contains(string(rawArgs), "super-secret-value-xyz") {
		t.Fatalf("secret leaked in CLI arguments: %s", string(rawArgs))
	}
	rawStdin, _ := os.ReadFile(stdinLog)
	if !strings.Contains(string(rawStdin), "super-secret-value-xyz") {
		t.Fatalf("expected secret passed via stdin JSON template, got: %s", string(rawStdin))
	}
}

func TestOPHelpersFailClosedWithoutServiceAccountToken(t *testing.T) {
	binDir := t.TempDir()
	calledMarker := filepath.Join(binDir, "op-called")
	fakeOP := filepath.Join(binDir, "op")
	script := fmt.Sprintf("#!/bin/sh\ntouch %q\nexit 99\n", calledMarker)
	if err := os.WriteFile(fakeOP, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("OP_SERVICE_ACCOUNT_TOKEN", "")

	checks := []struct {
		name string
		fn   func() error
	}{
		{"NewOPReader", func() error {
			_, err := NewOPReader("")(t.Context(), "op://Vault/Item/field")
			return err
		}},
		{"ListOPVaults", func() error {
			_, err := ListOPVaults(t.Context(), "")
			return err
		}},
		{"ListOPItems", func() error {
			_, err := ListOPItems(t.Context(), "", "Vault")
			return err
		}},
		{"GetOPItemMeta", func() error {
			_, err := GetOPItemMeta(t.Context(), "", "Item", "Vault")
			return err
		}},
		{"StoreOPItem", func() error {
			_, err := StoreOPItem(t.Context(), "", "Vault", "Title", "API Credential", "", map[string]string{"credential": "secret"})
			return err
		}},
		{"CheckOPHealth", func() error {
			_, _, _, err := CheckOPHealth(t.Context(), "")
			return err
		}},
	}
	for _, tc := range checks {
		err := tc.fn()
		if err == nil || !strings.Contains(err.Error(), "OP_SERVICE_ACCOUNT_TOKEN not configured") {
			t.Fatalf("%s expected OP_SERVICE_ACCOUNT_TOKEN not configured error, got %v", tc.name, err)
		}
	}
	if _, err := os.Stat(calledMarker); !os.IsNotExist(err) {
		t.Fatalf("expected op binary not to be invoked when OP_SERVICE_ACCOUNT_TOKEN is unset")
	}
}

func TestMCPStdioErrorAndContextCancel(t *testing.T) {
	t.Setenv("GO_WANT_MCP_HELPER", "1")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewMCPManager([]MCPServerConfig{{
		Name:    "helper",
		Command: exe,
		Args:    []string{"-test.run=^TestHelperMCPProcess$"},
		EnvRefs: map[string]string{"TEST_MCP_TOKEN": "op://Fleet-Agent/Helper/token"},
		Enabled: true,
	}}, func(_ context.Context, _ string) (string, error) {
		return "injected-secret-99", nil
	})
	defer mgr.Close()

	// 1. JSON-RPC error response must return immediately instead of hanging.
	ctxErr, cancelErr := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelErr()
	if _, err := mgr.CallTool(ctxErr, "mcp__helper__echo_secret", map[string]any{"mode": "error"}); err == nil || !strings.Contains(err.Error(), "simulated mcp failure") {
		t.Fatalf("expected JSON-RPC error returned immediately, got %v", err)
	}

	// 2. Context cancellation during blocked stdio read must return promptly and tear down subprocess.
	ctxHang, cancelHang := context.WithTimeout(t.Context(), 150*time.Millisecond)
	defer cancelHang()
	start := time.Now()
	if _, err := mgr.CallTool(ctxHang, "mcp__helper__echo_secret", map[string]any{"mode": "hang"}); err == nil {
		t.Fatalf("expected canceled stdio call to return error")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("stdio cancel took too long: %v", time.Since(start))
	}

	// 3. Subsequent call cleanly restarts subprocess because c.started was reset.
	ctxOK, cancelOK := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancelOK()
	res, err := mgr.CallTool(ctxOK, "mcp__helper__echo_secret", map[string]any{"msg": "recovered"})
	if err != nil {
		t.Fatalf("expected stdio MCP to recover after cancel, got %v", err)
	}
	if m, _ := res.(map[string]any); m["msg"] != "recovered" {
		t.Fatalf("unexpected recovered result: %+v", res)
	}
}

func TestStoreRecoveryPermissionsAndPostClose(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "assistant.db")
	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 permissions on assistant.db, got %o", fi.Mode().Perm())
	}

	ev, inserted, err := st.EnqueueInbox("general", "chat", "rec-1", map[string]any{"content": "hello"}, "")
	if err != nil || !inserted {
		t.Fatalf("EnqueueInbox failed: inserted=%v err=%v", inserted, err)
	}
	claimed, err := st.ClaimNextInbox()
	if err != nil || claimed == nil || claimed.ID != ev.ID || claimed.Status != "running" {
		t.Fatalf("ClaimNextInbox failed: %+v err=%v", claimed, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Post-Close calls must return error safely without nil-pointer panic.
	if _, err := st.ListChannels(); err == nil {
		t.Fatalf("expected error on ListChannels after Close")
	}
	_ = st.Summary()
	if err := st.Close(); err != nil {
		t.Fatalf("expected idempotent Close, got %v", err)
	}

	// Simply reopening OpenStore (e.g. from a CLI command) must NOT clobber active 'running' rows.
	st2, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st2.Close() }()
	if claimed2, err := st2.ClaimNextInbox(); err != nil || claimed2 != nil {
		t.Fatalf("expected active running row to remain untouched on OpenStore alone, got %+v err=%v", claimed2, err)
	}
	// Explicit RecoverRunningInbox (called on Engine.Start) must recover stale 'running' rows back to 'queued'.
	n, err := st2.RecoverRunningInbox()
	if err != nil || n != 1 {
		t.Fatalf("expected RecoverRunningInbox to recover 1 row, got n=%d err=%v", n, err)
	}
	recovered, err := st2.ClaimNextInbox()
	if err != nil || recovered == nil || recovered.ID != ev.ID {
		t.Fatalf("expected stale running row recovered and claimable, got %+v err=%v", recovered, err)
	}
}

func TestParallelChannelWorkersAndCancel(t *testing.T) {
	t.Parallel()
	generalStarted := make(chan struct{}, 1)
	generalRelease := make(chan struct{})
	var closeOnce sync.Once
	releaseGeneral := func() { closeOnce.Do(func() { close(generalRelease) }) }
	defer releaseGeneral()

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		text := string(body)
		w.Header().Set("Content-Type", "text/event-stream")
		if strings.Contains(text, "SLOW_GENERAL_TASK") && !strings.Contains(text, "FOLLOWUP_GENERAL") {
			select {
			case generalStarted <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
				return
			case <-generalRelease:
			}
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"slow-done\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"fast-reply\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-test"
	cfg.Routing.Mode = RoutingModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	eng.Start(t.Context())
	defer eng.Stop()

	// Enqueue slow turn on #general and a second turn behind it on #general.
	if _, _, err := eng.EnqueueUserMessage("general", "SLOW_GENERAL_TASK", ""); err != nil {
		t.Fatal(err)
	}
	select {
	case <-generalStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for slow #general turn to start")
	}
	if _, _, err := eng.EnqueueUserMessage("general", "FOLLOWUP_GENERAL", ""); err != nil {
		t.Fatal(err)
	}
	if got := eng.ActiveRun("general"); got == nil || got.ChannelID != "general" {
		t.Fatalf("expected ActiveRun for general, got %+v", got)
	}

	// Enqueue a turn on a custom #work channel; it must complete immediately without waiting for #general.
	if _, err := eng.Store().UpsertChannel("work", "#work", "Work", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng.EnqueueUserMessage("work", "FAST_OPS_TASK", ""); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(4 * time.Second)
	opsDone := false
	for time.Now().Before(deadline) {
		msgs, _ := eng.Store().ListMessages("work", 10)
		for _, m := range msgs {
			if m.Role == "assistant" && m.Content == "fast-reply" {
				opsDone = true
				break
			}
		}
		if opsDone {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !opsDone {
		t.Fatal("expected #work turn to complete while #general was still busy")
	}

	// Cancel the slow #general turn; the queued FOLLOWUP_GENERAL must then run and finish.
	cancelled, _, err := eng.CancelChannelRun("general", false)
	if err != nil || !cancelled {
		t.Fatalf("expected CancelChannelRun to cancel active run, got cancelled=%v err=%v", cancelled, err)
	}
	deadline2 := time.Now().Add(4 * time.Second)
	followupDone := false
	for time.Now().Before(deadline2) {
		msgs, _ := eng.Store().ListMessages("general", 10)
		for _, m := range msgs {
			if m.Role == "assistant" && m.Content == "fast-reply" {
				followupDone = true
				break
			}
		}
		if followupDone {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !followupDone {
		t.Fatal("expected queued #general followup to complete after cancelling stuck turn")
	}
}

func TestGracefulShutdownPreservesRunningInboxForRecovery(t *testing.T) {
	t.Parallel()
	inFlight := make(chan struct{})
	releaseLLM := make(chan struct{})
	var calls atomic.Int32

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			close(inFlight)
			select {
			case <-r.Context().Done():
				return
			case <-releaseLLM:
			}
		}
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"recovered-reply\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()
	defer close(releaseLLM)

	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "assistant.db")
	cfgPath := filepath.Join(tmp, "assistant.json")
	vaultDir := filepath.Join(tmp, "vault")

	eng1, err := Open(dbPath, cfgPath, vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-test"
	cfg.Routing.Mode = RoutingModeOff
	if _, err := eng1.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	eng1.Start(t.Context())

	if _, _, err := eng1.EnqueueUserMessage("general", "run weekly brag", ""); err != nil {
		t.Fatal(err)
	}
	select {
	case <-inFlight:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first turn to hit LLM")
	}
	// Graceful daemon stop cancels parent context while turn is in-flight.
	eng1.Stop()
	_ = eng1.Close()

	// Reopen on restart: RecoverRunningInbox must recover the interrupted turn and complete it!
	eng2, err := Open(dbPath, cfgPath, vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng2.Close() }()
	eng2.Start(t.Context())
	defer eng2.Stop()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		msgs, _ := eng2.Store().ListMessages("general", 10)
		for _, m := range msgs {
			if m.Role == "assistant" && m.Content == "recovered-reply" {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("expected interrupted inbox turn to recover and complete after restart")
}

type testRoundTripFunc func(*http.Request) (*http.Response, error)

func (f testRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestSecurityResolveTurnRouteAndUntrustedEventTurn(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	ch := Channel{ID: "general"}

	// 1. /yolo and /autoapprove are ignored on non-chat sources (events/timers) but work on chat.
	if !containsAutoApproveSlashDirective("/autoapprove do it") ||
		!containsAutoApproveSlashDirective("/auto-approve do it") ||
		!containsAutoApproveSlashDirective("/sol /yolo do it") ||
		containsAutoApproveSlashDirective("please do not /yolo") {
		t.Fatalf("unexpected containsAutoApproveSlashDirective behavior")
	}
	evRoute := eng.resolveTurnRoute(t.Context(), cfg, ch, "event", "/yolo /autoapprove run", "", nil, nil, turnOptions{})
	if evRoute.BypassHITL {
		t.Fatalf("expected event source to ignore /yolo and /autoapprove")
	}
	timerRoute := eng.resolveTurnRoute(t.Context(), cfg, ch, "timer", "/yolo run", "", nil, nil, turnOptions{})
	if timerRoute.BypassHITL {
		t.Fatalf("expected timer source to ignore /yolo")
	}
	chatRoute := eng.resolveTurnRoute(t.Context(), cfg, ch, "chat", "/yolo check", "", nil, nil, turnOptions{})
	if !chatRoute.BypassHITL {
		t.Fatalf("expected chat source /yolo to enable BypassHITL")
	}

	// 2. Untrusted event turns block privilege-escalating tools and _agent/_skills vault writes.
	evCtx := &toolExecContext{ChannelID: "general", Source: "event", Config: cfg}
	for _, tc := range []struct {
		name string
		args string
	}{
		{name: "timer_schedule", args: `{"kind":"one_shot","delay":"1m","prompt":"x"}`},
		{name: "fleet_follow_up", args: `{"session_id":"mac:claude:s1","message":"hi"}`},
		{name: "fleet_memory_set", args: `{"scope":"global","key":"k","body":"b"}`},
		{name: "vault_write", args: `{"path":"_agent/soul.md","content":"pwn"}`},
		{name: "vault_write", args: `{"path":"_skills/evil/SKILL.md","content":"pwn"}`},
	} {
		if _, err := eng.executeTool(t.Context(), ToolCall{
			ID:       "ev-" + tc.name,
			Type:     "function",
			Function: ToolCallFunction{Name: tc.name, Arguments: tc.args},
		}, evCtx); err == nil || !strings.Contains(err.Error(), "event") {
			t.Fatalf("expected %s (%s) to be blocked in untrusted event turn, got err=%v", tc.name, tc.args, err)
		}
	}

	// 3. Normal chat turns can still write Inbox notes without friction.
	chatCtx := &toolExecContext{ChannelID: "general", Source: "chat", Config: cfg}
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:       "chat-vw",
		Type:     "function",
		Function: ToolCallFunction{Name: "vault_write", Arguments: `{"path":"Inbox/note.md","content":"# Note\nok\n"}`},
	}, chatCtx); err != nil {
		t.Fatalf("expected chat vault_write to Inbox/note.md to succeed, got %v", err)
	}
}

func TestToolStepPreviewRedactionAndFormatting(t *testing.T) {
	t.Parallel()
	if got := formatToolArgsPreview("{}"); got != "" {
		t.Fatalf("expected empty preview for {}, got %q", got)
	}
	argsPreview := formatToolArgsPreview(`{"query":"flights","api_key":"secret-123","nested":{"token":"tok-abc","password":"pw"}}`)
	if strings.Contains(argsPreview, "secret-123") || strings.Contains(argsPreview, "tok-abc") || strings.Contains(argsPreview, "pw") {
		t.Fatalf("expected secrets redacted in argsPreview: %s", argsPreview)
	}
	if !strings.Contains(argsPreview, "[redacted]") || !strings.Contains(argsPreview, "flights") {
		t.Fatalf("expected redacted marker and safe fields in argsPreview: %s", argsPreview)
	}

	outJSON := formatToolOutputPreview(`{"items":[1,2],"image":"data:image/png;base64,AAAA1234BBBB","token":"tok-xyz"}`)
	if strings.Contains(outJSON, "AAAA1234BBBB") || strings.Contains(outJSON, "tok-xyz") {
		t.Fatalf("expected base64 and token stripped in outputPreview: %s", outJSON)
	}
	if !strings.Contains(outJSON, "[base64 omitted]") || !strings.Contains(outJSON, "[redacted]") {
		t.Fatalf("expected base64 and token placeholders in outputPreview: %s", outJSON)
	}

	longOut := formatToolOutputPreview(strings.Repeat("x", maxToolOutputPreviewBytes+300))
	if len(longOut) > maxToolOutputPreviewBytes+10 {
		t.Fatalf("expected outputPreview bounded, got len=%d", len(longOut))
	}
}

func TestAutoApprovePrecedenceOverHITLSurfacing(t *testing.T) {
	t.Parallel()
	var step atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answers":{"needs_frontier":{"type":"noul","noul":0.96}}}`))
		case "/chat/completions":
			var req struct {
				Model  string `json:"model"`
				Stream bool   `json:"stream"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if !req.Stream {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"KEEP"}}]}`))
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			switch step.Add(1) {
			case 1:
				_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"frontier:%s\"}}]}\n\n", req.Model)
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			case 2:
				_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"paused-auto:%s\"}}]}\n\n", req.Model)
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			default:
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"resumed-after-mandatory\"}}]}\n\n"))
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			}
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer mockLLM.Close()

	tmp := t.TempDir()
	deps := &fakeDeps{lhWorker: LighthouseWorkerStatus{Device: "home-hub", WorkerOnline: true}}
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	hostDir := filepath.Join(tmp, "host-rw")
	if err := os.MkdirAll(hostDir, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-or-test"
	cfg.AutoApprove = true
	cfg.HostAccess = HostAccessConfig{
		Enabled: true,
		Paths:   []HostPathMount{{Name: "work", Path: hostDir, Mode: "read_write"}},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	eng.Start(t.Context())

	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	drainApprovalEvents := func() []Approval {
		var seen []Approval
		for {
			select {
			case ev := <-sub:
				if ev.Type == "approval" {
					if a, ok := ev.Data.(Approval); ok {
						seen = append(seen, a)
					}
				}
			default:
				return seen
			}
		}
	}

	ch, err := eng.Store().GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}

	// 1. pauseForFrontierEscalation evaluates live AutoApprove before creating/surfacing HITL.
	if err := eng.pauseForFrontierEscalation(t.Context(), *ch, &frontierEscalationArgs{
		OriginalPrompt: "complex architecture task",
		FrontierModel:  DefaultFrontierModel,
		FallbackModel:  DefaultChatModel,
		Probability:    0.95,
	}, turnOptions{}); err != nil {
		t.Fatalf("pauseForFrontierEscalation with AutoApprove=true failed: %v", err)
	}
	if pend, pErr := eng.Store().ListApprovals("pending", 10); pErr != nil || len(pend) != 0 {
		t.Fatalf("expected 0 pending approvals after pauseForFrontierEscalation with AutoApprove=true, got %+v (%v)", pend, pErr)
	}
	if evs := drainApprovalEvents(); len(evs) != 0 {
		t.Fatalf("expected 0 approval SSE events for auto-approved frontier escalation, got %+v", evs)
	}

	// 2. pauseForApproval with eligible tool (vault_write) when AutoApprove=true auto-approves without queueing HITL.
	if err := eng.pauseForApproval(t.Context(), *ch, DefaultChatModel, StreamUsage{}, nil, &approvalRequiredError{
		ToolName:  "vault_write",
		Summary:   "Write Projects/AutoPrecedence.md",
		RiskLevel: "vault_write",
		ArgsJSON:  `{"path":"Projects/AutoPrecedence.md","content":"auto-precedence-ok"}`,
	}, turnOptions{}); err != nil {
		t.Fatalf("pauseForApproval eligible tool failed: %v", err)
	}
	if pend, pErr := eng.Store().ListApprovals("pending", 10); pErr != nil || len(pend) != 0 {
		t.Fatalf("expected 0 pending approvals for eligible vault_write with AutoApprove=true, got %+v (%v)", pend, pErr)
	}
	if evs := drainApprovalEvents(); len(evs) != 0 {
		t.Fatalf("expected 0 approval SSE events for eligible vault_write, got %+v", evs)
	}
	v, _ := eng.Vault()
	if got, rErr := v.ReadFile("Projects/AutoPrecedence.md"); rErr != nil || got != "auto-precedence-ok" {
		t.Fatalf("expected Projects/AutoPrecedence.md written via auto-approve precedence, got %q (%v)", got, rErr)
	}

	// 3. tryAutoApproveToolError catches live AutoApprove toggle for eligible tools while keeping mandatory HITL tools gated.
	tctxStale := &toolExecContext{ChannelID: "general", Source: "chat", Config: DefaultConfig(), BypassHITL: false}
	if out, handled, autoErr := eng.tryAutoApproveToolError(t.Context(), ToolCall{
		ID:       "tc-live-aa",
		Type:     "function",
		Function: ToolCallFunction{Name: "vault_write", Arguments: `{"path":"Projects/LiveToggle.md","content":"live-ok"}`},
	}, tctxStale, &approvalRequiredError{
		ToolName:  "vault_write",
		RiskLevel: "vault_write",
		ArgsJSON:  `{"path":"Projects/LiveToggle.md","content":"live-ok"}`,
	}); !handled || autoErr != nil || !strings.Contains(out, "saved") {
		t.Fatalf("expected live AutoApprove toggle to auto-execute vault_write, got handled=%v out=%q err=%v", handled, out, autoErr)
	}

	// Mandatory HITL tools (host_write, host_acl_grant, lighthouse_spawn) must NEVER auto-approve even with AutoApprove=true.
	for _, mandatory := range []*approvalRequiredError{
		{ToolName: "host_write_file", RiskLevel: "host_write", Summary: "Write host file"},
		{ToolName: "host_request_path_access", RiskLevel: "host_acl_grant", Summary: "Grant host path ACL"},
		{ToolName: "fleet_spawn_agent", RiskLevel: "lighthouse_spawn", Summary: "Spawn lighthouse worker"},
	} {
		if eng.canAutoApprovePendingChallenge(eng.Config(), mandatory, true, "chat") {
			t.Fatalf("expected mandatory HITL risk %q NOT to be eligible for auto-approve", mandatory.RiskLevel)
		}
	}

	// 4. Discord.AutoApprove=true preserves auto-approve eligibility across resumed approval turns while keeping web turns gated.
	fVal := false
	tVal := true
	if _, err := eng.SetAutoApprove(&fVal, &tVal); err != nil {
		t.Fatal(err)
	}
	discMsg, err := eng.Store().AppendMessage(Message{
		ChannelID:    "general",
		ContextEpoch: ch.ContextEpoch,
		Role:         "user",
		Content:      "write host file then vault note",
		Source:       "discord",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.pauseForApproval(t.Context(), *ch, DefaultChatModel, StreamUsage{}, nil, &approvalRequiredError{
		ToolName:  "host_write_file",
		RiskLevel: "host_write",
		Summary:   "Create host file work:out.txt",
		ArgsJSON:  `{"mount":"work","path":"out.txt","content":"hello"}`,
	}, turnOptions{ReplyToID: discMsg.ID, TriggerSource: "discord"}); err != nil {
		t.Fatalf("pauseForApproval mandatory host_write failed: %v", err)
	}
	pendHost, err := eng.Store().ListApprovals("pending", 10)
	if err != nil || len(pendHost) != 1 || pendHost[0].ToolName != "host_write_file" {
		t.Fatalf("expected mandatory host_write_file approval queued despite Discord.AutoApprove=true, got %+v (%v)", pendHost, err)
	}
	originSrc, originAA := eng.resolveApprovalOriginContext(&pendHost[0], nil, eng.Config())
	if originSrc != "discord" || originAA {
		t.Fatalf("expected resolved origin discord without per-turn aa, got src=%q aa=%v", originSrc, originAA)
	}
	if !eng.canAutoApprovePendingChallenge(eng.Config(), &approvalRequiredError{
		ToolName:  "vault_write",
		RiskLevel: "vault_write",
		ArgsJSON:  `{"path":"Projects/AfterHost.md","content":"ok"}`,
	}, originAA, originSrc) {
		t.Fatalf("expected resumed Discord turn to retain Discord.AutoApprove eligibility")
	}
	if eng.canAutoApprovePendingChallenge(eng.Config(), &approvalRequiredError{
		ToolName:  "vault_write",
		RiskLevel: "vault_write",
		ArgsJSON:  `{"path":"Projects/WebBlocked.md","content":"no"}`,
	}, false, "web") {
		t.Fatalf("expected web turn NOT to auto-approve when only Discord.AutoApprove=true")
	}
}

func TestVaultDeleteTool(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	agentDir := filepath.Join(tmp, "agent-vault")
	outsideDir := filepath.Join(tmp, "outside")

	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outsideDir, "secret.md")
	if err := os.WriteFile(outsideFile, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}

	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), agentDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	v, err := eng.Vault()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		rel     string
		content string
	}{
		{"Inbox/DeleteMe.md", "# Ephemeral\nzxqdeletetoken987\n"},
		{"Daily/2026-12-07.md", "# Daily\ntemp daily\n"},
		{"_agent/scratch.md", "# Scratch\ntemp agent\n"},
		{"_skills/tmp-skill/SKILL.md", "---\nname: tmp-skill\n---\nbody\n"},
		{"Projects/Protected.md", "# Protected\nrequires approval\n"},
	} {
		if _, err := v.WriteFile(tc.rel, tc.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := eng.SyncVaultIndex(t.Context(), PrimaryVaultName, v.Root, eng.Config().Embeddings); err != nil {
		t.Fatal(err)
	}

	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config()}

	// 1. Auto-write folders in primary agent vault delete without HITL approval and update search index.
	for _, rel := range []string{"Inbox/DeleteMe.md", "Daily/2026-12-07.md", "_agent/scratch.md", "_skills/tmp-skill/SKILL.md"} {
		out, dErr := eng.executeTool(t.Context(), ToolCall{
			ID:       "del-auto-" + rel,
			Type:     "function",
			Function: ToolCallFunction{Name: "vault_delete", Arguments: fmt.Sprintf(`{"path":%q}`, rel)},
		}, tctx)
		if dErr != nil || !strings.Contains(out, `"status":"deleted"`) {
			t.Fatalf("expected auto-write vault_delete for %q to succeed, got out=%q err=%v", rel, out, dErr)
		}
		if _, statErr := os.Stat(filepath.Join(agentDir, filepath.FromSlash(rel))); !os.IsNotExist(statErr) {
			t.Fatalf("expected %q to be removed from disk, statErr=%v", rel, statErr)
		}
	}
	if hits, hErr := eng.SearchVaults(PrimaryVaultName, "zxqdeletetoken987", 10); hErr != nil || len(hits) != 0 {
		t.Fatalf("expected deleted note removed from search index, got hits=%+v err=%v", hits, hErr)
	}

	// 2. Protected path outside auto_write_dirs requires HITL approval and deletes on resume.
	_, protErr := eng.executeTool(t.Context(), ToolCall{
		ID:       "del-prot",
		Type:     "function",
		Function: ToolCallFunction{Name: "vault_delete", Arguments: `{"path":"Projects/Protected.md"}`},
	}, tctx)
	aprErr, ok := errors.AsType[*approvalRequiredError](protErr)
	if !ok || aprErr.ToolName != "vault_delete" || aprErr.RiskLevel != "vault_delete" || !strings.Contains(aprErr.Summary, "agent:Projects/Protected.md") {
		t.Fatalf("expected approvalRequiredError for agent:Projects/Protected.md, got %v", protErr)
	}
	if _, statErr := os.Stat(filepath.Join(agentDir, "Projects", "Protected.md")); statErr != nil {
		t.Fatalf("protected file should still exist before approval: %v", statErr)
	}
	tctxApproved := &toolExecContext{ChannelID: "general", Source: "approval", Config: eng.Config(), BypassHITL: true, ApprovedReplay: true}
	if out, dErr := eng.executeTool(t.Context(), ToolCall{
		ID:       "del-prot-ok",
		Type:     "function",
		Function: ToolCallFunction{Name: "vault_delete", Arguments: aprErr.ArgsJSON},
	}, tctxApproved); dErr != nil || !strings.Contains(out, `"status":"deleted"`) {
		t.Fatalf("expected approved vault_delete to succeed, got out=%q err=%v", out, dErr)
	}
	if _, statErr := os.Stat(filepath.Join(agentDir, "Projects", "Protected.md")); !os.IsNotExist(statErr) {
		t.Fatalf("expected Projects/Protected.md to be deleted after approval")
	}

	// 3. Unknown vault names reject cleanly.
	if _, unkErr := eng.executeTool(t.Context(), ToolCall{
		ID:       "del-unk",
		Type:     "function",
		Function: ToolCallFunction{Name: "vault_delete", Arguments: `{"vault":"nonexistent","path":"Note.md"}`},
	}, tctxApproved); unkErr == nil || !strings.Contains(unkErr.Error(), "unknown vault") {
		t.Fatalf("expected unknown vault error, got %v", unkErr)
	}

	// 4. Safety: refuse directories (including symlink-to-dir), missing files, traversal, and symlink escapes without prompting for approval.
	if err := os.MkdirAll(filepath.Join(agentDir, "Projects", "NestedDir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(agentDir, "Projects"), filepath.Join(agentDir, "Inbox", "DirLink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(agentDir, "Inbox", "EscapeLink.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outsideDir, "missing.md"), filepath.Join(agentDir, "Inbox", "BrokenEscape.md")); err != nil {
		t.Fatal(err)
	}

	for _, badPath := range []string{
		"Inbox",
		"Projects",
		"Projects/NestedDir",
		"Inbox/DirLink",
		"Inbox/Missing.md",
		"../outside/secret.md",
		"Inbox/../../outside/secret.md",
		outsideFile,
		"",
		".",
		"Inbox/EscapeLink.md",
		"Inbox/BrokenEscape.md",
	} {
		_, badErr := eng.executeTool(t.Context(), ToolCall{
			ID:       "del-bad",
			Type:     "function",
			Function: ToolCallFunction{Name: "vault_delete", Arguments: fmt.Sprintf(`{"path":%q}`, badPath)},
		}, tctx)
		if badErr == nil {
			t.Fatalf("expected vault_delete(%q) to fail", badPath)
		}
		if _, isApr := errors.AsType[*approvalRequiredError](badErr); isApr {
			t.Fatalf("expected unsafe/invalid vault_delete(%q) to fail directly, not request approval", badPath)
		}
	}
	if data, rErr := os.ReadFile(outsideFile); rErr != nil || string(data) != "keep me" {
		t.Fatalf("outside file must never be deleted or modified: data=%q err=%v", string(data), rErr)
	}
	if _, statErr := os.Stat(filepath.Join(agentDir, "Projects", "NestedDir")); statErr != nil {
		t.Fatalf("directory must remain intact: %v", statErr)
	}

	// 5. Untrusted event turns cannot delete _agent/ or _skills/ even inside auto_write_dirs.
	if _, err := v.WriteFile("_agent/SOUL_TMP.md", "keep"); err != nil {
		t.Fatal(err)
	}
	evCtx := &toolExecContext{ChannelID: "general", Source: "event", Config: eng.Config()}
	if _, evErr := eng.executeTool(t.Context(), ToolCall{
		ID:       "del-ev",
		Type:     "function",
		Function: ToolCallFunction{Name: "vault_delete", Arguments: `{"path":"_agent/SOUL_TMP.md"}`},
	}, evCtx); evErr == nil || !strings.Contains(evErr.Error(), "event") {
		t.Fatalf("expected event turn vault_delete of _agent/ to be blocked, got %v", evErr)
	}

	// 6. System prompt advertises vault_delete alongside the other vault tools.
	msgs := eng.buildPromptMessages(t.Context(), Channel{ID: "general"}, nil, DefaultAliases())
	rawPrompt, _ := json.Marshal(msgs[0])
	if !strings.Contains(string(rawPrompt), "vault_delete") {
		t.Fatalf("expected system prompt to list vault_delete")
	}
}

func TestDeleteChannelAndDigestFallback(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "assistant.db")
	cfgPath := filepath.Join(tmp, "assistant.json")
	vaultPath := filepath.Join(tmp, "vault")

	eng, err := Open(dbPath, cfgPath, vaultPath, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	// Cannot delete system channels general or events.
	for _, sysCh := range []string{"general", "events"} {
		if err := eng.DeleteChannel(t.Context(), sysCh); err == nil {
			t.Fatalf("expected error deleting system channel %q", sysCh)
		}
	}

	// Custom channel creation & deletion succeeds.
	if _, err := eng.store.UpsertChannel("digest-custom", "#digest-custom", "Custom", ""); err != nil {
		t.Fatal(err)
	}
	if err := eng.DeleteChannel(t.Context(), "digest-custom"); err != nil {
		t.Fatalf("DeleteChannel(digest-custom) failed: %v", err)
	}
	if _, err := eng.store.GetChannel("digest-custom"); err == nil {
		t.Fatalf("expected digest-custom channel deleted")
	}

	// Reopening store must NOT re-seed deleted custom/legacy channels.
	if err := eng.Close(); err != nil {
		t.Fatal(err)
	}
	eng2, err := Open(dbPath, cfgPath, vaultPath, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng2.Close() }()
	if _, err := eng2.store.GetChannel("digest-custom"); err == nil {
		t.Fatalf("expected deleted digest-custom not to be re-seeded on Open")
	}

	// Recreating digest-custom via UpsertChannel clears the deleted tombstone.
	if _, err := eng2.UpsertChannel(t.Context(), "digest-custom", "#digest-custom", "Restored", ""); err != nil {
		t.Fatalf("UpsertChannel(digest-custom) failed: %v", err)
	}
	if eng2.store.IsChannelDeleted("digest-custom") {
		t.Fatalf("expected deleted tombstone cleared after UpsertChannel")
	}
}

func TestDefaultAstraAlias(t *testing.T) {
	t.Parallel()
	if got := DefaultAliases()["astra"]; got != "openai/gpt-6.3-astra" {
		t.Fatalf("unexpected astra alias %q", got)
	}
}
