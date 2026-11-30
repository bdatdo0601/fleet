package mcp

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/server"
	"github.com/bdatdo0601/fleet/internal/slacker"
)

func setupMCPServer(t *testing.T) (*core.Fleet, *httptest.Server) {
	t.Helper()
	tmp := t.TempDir()
	pubFile := filepath.Join(tmp, "lighthouse.pub")
	if err := pki.Keygen(filepath.Join(tmp, "lighthouse.key"), pubFile); err != nil {
		t.Skip("nebula-cert not installed")
	}
	miniPub, _ := os.ReadFile(pubFile)
	f, err := core.Initialize(core.InitOpts{
		Root: filepath.Join(tmp, "state"), Host: "h.example.com", Port: 443,
		Passphrase: "correct horse battery staple", LighthousePubkey: string(miniPub),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	srv := httptest.NewServer(server.NewHandler(f, true))
	t.Cleanup(srv.Close)
	return f, srv
}

func runMCPSequential(t *testing.T, opts ServeOpts, reqs []string) []string {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	opts.Stdin = inR
	opts.Stdout = outW

	type serveRes struct {
		rc  int
		err error
	}
	doneCh := make(chan serveRes, 1)
	go func() {
		rc, err := ServeStdio(opts)
		_ = outW.Close()
		doneCh <- serveRes{rc: rc, err: err}
	}()

	br := bufio.NewReader(outR)
	var lines []string
	for _, raw := range reqs {
		var meta struct {
			ID any `json:"id"`
		}
		_ = json.Unmarshal([]byte(raw), &meta)
		if _, err := io.WriteString(inW, raw+"\n"); err != nil {
			t.Fatalf("write req %s: %v", raw, err)
		}
		if meta.ID != nil {
			ln, err := br.ReadString('\n')
			if err != nil {
				t.Fatalf("read response for %s: %v", raw, err)
			}
			lines = append(lines, strings.TrimSpace(ln))
		}
	}
	_ = inW.Close()
	for {
		ln, err := br.ReadString('\n')
		if strings.TrimSpace(ln) != "" {
			lines = append(lines, strings.TrimSpace(ln))
		}
		if err != nil {
			break
		}
	}
	res := <-doneCh
	if res.err != nil || res.rc != 0 {
		t.Fatalf("ServeStdio failed: rc=%d err=%v", res.rc, res.err)
	}
	return lines
}

func TestMCPStdioV2ToolsAndCapabilityError(t *testing.T) {
	f, srv := setupMCPServer(t)

	if _, err := f.Agents.ApplyNodeEvent("lighthouse", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "antigravity",
			Backend: agents.BackendApp,
			RawID:   "conv-9999",
			CWD:     "/srv",
			Repo:    "infra",
			State:   "idle",
			Capabilities: agents.ComputeEffectiveCapabilities(
				agents.ProfileFor("antigravity", agents.BackendApp),
				false,
				"",
			),
			LastDigest: &agents.TurnDigest{
				TurnNumber:     1,
				StopReason:     "end_turn",
				UserPrompt:     "check logs",
				FinalAssistant: "port 7443 is healthy",
			},
			Artifacts: []agents.ArtifactInfo{
				{Path: "/tmp/plan.md", Kind: "plan", SizeBytes: 128, UpdatedAt: "2026-11-28T00:00:00Z"},
			},
		},
		EventKind: agents.EventTurnDigest,
		Summary:   "turn 1 finished",
	}); err != nil {
		t.Fatal(err)
	}

	reqs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fleet_providers","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"fleet_list_agents","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"fleet_inspect_agent","arguments":{"agent_id":"conv-9999"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"fleet_session_events","arguments":{"agent_id":"conv-9999"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"fleet_session_note","arguments":{"agent_id":"conv-9999","action":"add","body":"checked ok"}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"fleet_follow_up","arguments":{"to":"conv-9999","message":"continue please"}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"fleet_session_artifacts","arguments":{"agent_id":"conv-9999","action":"list"}}}`,
	}
	lines := runMCPSequential(t, ServeOpts{
		Harness: "claude",
		APIURL:  srv.URL,
	}, reqs)

	var resps []map[string]any
	for _, ln := range lines {
		var r map[string]any
		if err := json.Unmarshal([]byte(ln), &r); err != nil {
			t.Fatalf("bad response %q: %v", ln, err)
		}
		resps = append(resps, r)
	}
	if len(resps) != 9 {
		t.Fatalf("expected 9 responses, got %d: %v", len(resps), lines)
	}

	// Verify v2 tools exposed and legacy tools absent.
	listText := lines[1]
	for _, want := range []string{"fleet_providers", "fleet_follow_up", "fleet_session_events", "fleet_session_artifacts", "fleet_session_note"} {
		if !strings.Contains(listText, want) {
			t.Fatalf("expected %q in tools/list", want)
		}
	}
	for _, legacy := range []string{"fleet_send_message", "fleet_check_inbox", "fleet_listen", "fleet_agent_transcript"} {
		if strings.Contains(listText, legacy) {
			t.Fatalf("unexpected legacy tool %q in tools/list", legacy)
		}
	}

	// Verify fleet_session_note persisted note and fleet_session_artifacts listed plan.md.
	if !strings.Contains(lines[6], "checked ok") {
		t.Fatalf("expected note add response, got %s", lines[6])
	}
	if !strings.Contains(lines[8], "/tmp/plan.md") {
		t.Fatalf("expected artifact listing, got %s", lines[8])
	}

	// Verify fleet_follow_up surfaces structured CapabilityError JSON in MCP tool error.
	fuRes := resps[7]["result"].(map[string]any)
	if fuRes["isError"] != true {
		t.Fatalf("expected fleet_follow_up on idle antigravity:app to return isError=true, got %+v", fuRes)
	}
	fuErrText := fuRes["content"].([]any)[0].(map[string]any)["text"].(string)
	var capErr map[string]any
	if err := json.Unmarshal([]byte(fuErrText), &capErr); err != nil {
		t.Fatalf("expected structured JSON CapabilityError in MCP error, got %q (%v)", fuErrText, err)
	}
	if capErr["error"] != agents.ErrCodeDeviceOffline || capErr["capability"] != "node.follow_up" {
		t.Fatalf("unexpected CapabilityError JSON: %+v", capErr)
	}
}

func TestMCPMemoryToolsRoundtrip(t *testing.T) {
	_, srv := setupMCPServer(t)

	reqs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fleet_memory_set","arguments":{"scope":"global","key":"small-prs","kind":"preference","tier":"always","body":"Prefer small focused changes and few PRs."}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"fleet_memory_search","arguments":{"query":"focused changes","scope":"global"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"fleet_memory_get","arguments":{"scope":"global","key":"small-prs","include_history":true}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"fleet_memory_delete","arguments":{"scope":"global","key":"small-prs"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"fleet_memory_search","arguments":{"query":"focused changes","scope":"global"}}}`,
	}

	lines := runMCPSequential(t, ServeOpts{
		Harness: "antigravity",
		APIURL:  srv.URL,
	}, reqs)
	if len(lines) != 7 {
		t.Fatalf("expected 7 responses, got %d (%v)", len(lines), lines)
	}

	parseToolJSON := func(idx int) map[string]any {
		var r map[string]any
		if err := json.Unmarshal([]byte(lines[idx]), &r); err != nil {
			t.Fatalf("line %d json: %v", idx, err)
		}
		res := r["result"].(map[string]any)
		if isErr, _ := res["isError"].(bool); isErr {
			t.Fatalf("line %d returned tool error: %v", idx, res)
		}
		txt := res["content"].([]any)[0].(map[string]any)["text"].(string)
		var payload map[string]any
		if err := json.Unmarshal([]byte(txt), &payload); err != nil {
			t.Fatalf("line %d inner json %q: %v", idx, txt, err)
		}
		return payload
	}

	if !strings.Contains(lines[1], "fleet_memory_set") {
		t.Fatalf("expected fleet_memory_set in tools/list: %s", lines[1])
	}
	if setRes := parseToolJSON(2); setRes["action"] != "created" {
		t.Fatalf("expected created action, got %+v", setRes)
	}
	if search1 := parseToolJSON(3); len(search1["memories"].([]any)) != 1 {
		t.Fatalf("expected 1 search result, got %+v", search1)
	}
	if getRes := parseToolJSON(4); getRes["memory"].(map[string]any)["key"] != "small-prs" || len(getRes["history"].([]any)) != 1 {
		t.Fatalf("unexpected get response: %+v", getRes)
	}
	if delRes := parseToolJSON(5); delRes["ok"] != true {
		t.Fatalf("unexpected delete response: %+v", delRes)
	}
	if search2 := parseToolJSON(6); len(search2["memories"].([]any)) != 0 {
		t.Fatalf("expected 0 results after archive, got %+v", search2)
	}
}

func TestMCPMemoryToolsResolveSessionRepoFromRootCWD(t *testing.T) {
	f, srv := setupMCPServer(t)

	repoDir := filepath.Join(t.TempDir(), "wt-alias")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"-C", repoDir, "init"},
		{"-C", repoDir, "remote", "add", "origin", "git@github.com:example/iron-fillet.git"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v (%s)", args, err, string(out))
		}
	}

	if _, err := f.Agents.ApplyNodeEvent("lighthouse", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "antigravity",
			Backend: agents.BackendApp,
			RawID:   "conv-mem-1",
			CWD:     repoDir,
			Repo:    "wt-alias",
			State:   "working",
		},
	}); err != nil {
		t.Fatal(err)
	}

	for _, item := range []memory.UpsertParams{
		{Scope: "global", Key: "g-pref", Kind: "preference", Tier: "always", Body: "global pref", Source: "human"},
		{Scope: "repo:iron-fillet", Key: "r-note", Kind: "project", Tier: "searchable", Body: "iron-fillet note", Source: "fleet"},
		{Scope: "repo:other", Key: "o-note", Kind: "project", Tier: "searchable", Body: "other repo note", Source: "fleet"},
	} {
		if _, err := f.Memory.Upsert(item); err != nil {
			t.Fatal(err)
		}
	}

	reqs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"fleet_memory_search","arguments":{"session_id":"lighthouse:antigravity:conv-mem-1"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fleet_memory_set","arguments":{"key":"new-conv","body":"use moon","session_id":"lighthouse:antigravity:conv-mem-1"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"fleet_memory_delete","arguments":{"key":"new-conv","session_id":"lighthouse:antigravity:conv-mem-1"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"fleet_memory_search","arguments":{"session_id":"lighthouse:antigravity:conv-mem-1"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"fleet_memory_search","arguments":{}}}`,
	}

	lines := runMCPSequential(t, ServeOpts{
		Harness: "antigravity",
		APIURL:  srv.URL,
		CWD:     "/",
	}, reqs)
	if len(lines) != 6 {
		t.Fatalf("expected 6 responses, got %d (%v)", len(lines), lines)
	}

	parseToolJSON := func(idx int) map[string]any {
		var r map[string]any
		if err := json.Unmarshal([]byte(lines[idx]), &r); err != nil {
			t.Fatalf("line %d json: %v", idx, err)
		}
		res := r["result"].(map[string]any)
		if isErr, _ := res["isError"].(bool); isErr {
			t.Fatalf("line %d returned tool error: %v", idx, res)
		}
		txt := res["content"].([]any)[0].(map[string]any)["text"].(string)
		var payload map[string]any
		if err := json.Unmarshal([]byte(txt), &payload); err != nil {
			t.Fatalf("line %d inner json %q: %v", idx, txt, err)
		}
		return payload
	}
	memoryKeys := func(payload map[string]any) map[string]bool {
		got := map[string]bool{}
		for _, raw := range payload["memories"].([]any) {
			m := raw.(map[string]any)
			got[m["scope"].(string)+"/"+m["key"].(string)] = true
		}
		return got
	}

	s1 := memoryKeys(parseToolJSON(1))
	if !s1["global/g-pref"] || !s1["repo:iron-fillet/r-note"] || s1["repo:other/o-note"] {
		t.Fatalf("unexpected initial search results: %+v", s1)
	}

	setRes := parseToolJSON(2)
	setItem := setRes["memory"].(map[string]any)
	if setRes["action"] != "created" || setItem["scope"] != "repo:iron-fillet" || setItem["key"] != "new-conv" {
		t.Fatalf("expected repo:iron-fillet/new-conv created, got %+v", setRes)
	}

	delRes := parseToolJSON(3)
	if delRes["ok"] != true {
		t.Fatalf("expected delete ok=true, got %+v", delRes)
	}

	s2 := memoryKeys(parseToolJSON(4))
	if s2["repo:iron-fillet/new-conv"] || !s2["repo:iron-fillet/r-note"] {
		t.Fatalf("expected new-conv deleted after archive, got %+v", s2)
	}

	s3 := memoryKeys(parseToolJSON(5))
	if !s3["global/g-pref"] || s3["repo:iron-fillet/r-note"] || s3["repo:other/o-note"] {
		t.Fatalf("expected global-only fallback without session_id on CWD=/, got %+v", s3)
	}
}

func TestMCPSetNameAndSpawnValidation(t *testing.T) {
	f, srv := setupMCPServer(t)
	ppid := os.Getppid()
	cwd, _ := os.Getwd()
	if _, err := f.Agents.ApplyNodeEvent("lighthouse", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "claude",
			Backend: agents.BackendRex,
			RawID:   "cl-mcp-1",
			PID:     &ppid,
			CWD:     cwd,
			State:   "idle",
		},
	}); err != nil {
		t.Fatal(err)
	}
	reqs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"fleet_set_name","arguments":{"name":"mcp-renamed"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fleet_spawn_agent","arguments":{"harness":"codex","backend":"app","device":"lighthouse","repo_path":"/tmp"}}}`,
	}
	lines := runMCPSequential(t, ServeOpts{
		Harness: "claude",
		APIURL:  srv.URL,
		CWD:     cwd,
	}, reqs)
	if len(lines) != 3 {
		t.Fatalf("expected 3 responses, got %d", len(lines))
	}
	if !strings.Contains(lines[1], "mcp-renamed") {
		t.Fatalf("expected fleet_set_name response, got %s", lines[1])
	}
	det, err := f.Agents.GetSession("lighthouse:claude:cl-mcp-1")
	if err != nil || det.Name != "mcp-renamed" {
		t.Fatalf("expected renamed session, got %+v err=%v", det, err)
	}
	if !strings.Contains(lines[2], `"isError":true`) {
		t.Fatalf("expected invalid spawn codex/app to fail: %s", lines[2])
	}
}

func TestMCPSlackTools(t *testing.T) {
	f, srv := setupMCPServer(t)

	var postedText string
	slackMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/conversations.replies":
			_, _ = w.Write([]byte(`{"ok":true,"messages":[{"ts":"100.0","user":"U1","text":"Investigate latency spike"}]}`))
		case "/search.messages":
			_, _ = w.Write([]byte(`{"ok":true,"messages":{"matches":[{"ts":"200.0","user":"U2","text":"latency trace","channel":{"id":"CWORK","name":"eng"}}]}}`))
		case "/chat.postMessage":
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			postedText, _ = b["text"].(string)
			_, _ = w.Write([]byte(`{"ok":true,"channel":"CWORK","ts":"100.5"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(slackMock.Close)
	f.SlackClient = &slacker.SlackClient{BaseURL: slackMock.URL}

	if err := slacker.SaveConfig(f.SlackerConfigPath, slacker.Config{
		Accounts: map[string]slacker.AccountConfig{
			"work": {ID: "work", Enabled: true, AppToken: "xapp-w", UserToken: "xoxp-w", BotToken: "xoxb-w", AuthorizedUserID: "UW"},
		},
		Channels: map[string]slacker.ChannelMapping{
			slacker.ChannelKey("work", "CWORK"): {Account: "work", ChannelID: "CWORK", Device: "lighthouse", RepoPath: "/tmp/work"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	reqs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"fleet_slack_channels","arguments":{"account":"work"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fleet_slack_read","arguments":{"channel":"CWORK","thread_ts":"100.0"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"fleet_slack_read","arguments":{"account":"work","query":"latency"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"fleet_slack_send","arguments":{"channel":"CWORK","thread_ts":"100.0","text":"Fixed in commit abc"}}}`,
	}
	lines := runMCPSequential(t, ServeOpts{
		Harness: "claude",
		APIURL:  srv.URL,
	}, reqs)
	if len(lines) != 5 {
		t.Fatalf("expected 5 responses, got %d: %v", len(lines), lines)
	}
	parseTool := func(idx int) map[string]any {
		var r map[string]any
		_ = json.Unmarshal([]byte(lines[idx]), &r)
		txt := r["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
		var d map[string]any
		_ = json.Unmarshal([]byte(txt), &d)
		return d
	}
	chData := parseTool(1)
	if len(chData["mapped_channels"].([]any)) != 1 {
		t.Fatalf("unexpected fleet_slack_channels output: %+v", chData)
	}
	threadData := parseTool(2)
	if threadData["mode"] != "thread" || threadData["account"] != "work" {
		t.Fatalf("unexpected thread read output: %+v", threadData)
	}
	searchData := parseTool(3)
	if searchData["mode"] != "search" {
		t.Fatalf("unexpected search read output: %+v", searchData)
	}
	sendData := parseTool(4)
	if sendData["ts"] != "100.5" || postedText != "Fixed in commit abc" {
		t.Fatalf("unexpected send output: %+v posted=%q", sendData, postedText)
	}
}

func TestMCPConcurrentToolsCallEOFCancelAndMalformedParams(t *testing.T) {
	slowStarted := make(chan struct{})
	slowCanceled := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/sessions/x/ask":
			_, _ = io.Copy(io.Discard, r.Body)
			close(slowStarted)
			select {
			case <-r.Context().Done():
				close(slowCanceled)
			case <-time.After(5 * time.Second):
			}
		case "/v1/sessions":
			_, _ = w.Write([]byte(`{"sessions":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	doneCh := make(chan error, 1)
	go func() {
		_, err := ServeStdio(ServeOpts{
			Harness: "antigravity",
			Stdin:   inR,
			Stdout:  outW,
			APIURL:  srv.URL,
		})
		_ = outW.Close()
		doneCh <- err
	}()

	br := bufio.NewReader(outR)

	// 1. Malformed params returns JSON-RPC -32602.
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":"not-an-object"}`+"\n")
	ln, err := br.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	var badResp map[string]any
	_ = json.Unmarshal([]byte(ln), &badResp)
	if badResp["error"].(map[string]any)["code"] != float64(-32602) {
		t.Fatalf("expected -32602 on malformed params, got %s", ln)
	}

	// 2. Oversized line returns -32700 without killing server.
	_, _ = io.WriteString(inW, strings.Repeat("x", maxMCPRequestBytes+64)+"\n")
	ln, err = br.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	var bigResp map[string]any
	_ = json.Unmarshal([]byte(ln), &bigResp)
	if bigResp["error"].(map[string]any)["code"] != float64(-32700) {
		t.Fatalf("expected -32700 on oversized line, got %s", ln)
	}

	// 3. Slow tools/call does not block concurrent tools/call, and stdin EOF cancels slow call.
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"fleet_ask_agent","arguments":{"to":"x","question":"hi","timeout_seconds":5}}}`+"\n")
	<-slowStarted
	_, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fleet_list_agents","arguments":{}}}`+"\n")
	fastLn, err := br.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	var fastResp map[string]any
	_ = json.Unmarshal([]byte(fastLn), &fastResp)
	if fastResp["id"] != float64(3) {
		t.Fatalf("expected concurrent fast tools/call id=3 first, got %s", fastLn)
	}

	// Closing stdin cancels the in-flight slow call promptly.
	_ = inW.Close()
	select {
	case <-slowCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("expected slow tools/call HTTP request to be cancelled on stdin EOF")
	}
	// Drain remaining output (cancelled id=2 response) and wait for ServeStdio exit.
	for {
		if _, rErr := br.ReadString('\n'); rErr != nil {
			break
		}
	}
	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("ServeStdio returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ServeStdio did not exit after stdin EOF")
	}
}

func TestMCPProfilesWatchAndEventsTools(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions/watches":
			_, _ = w.Write([]byte(`{"watch":{"id":"w-test1","target_name":"worker-1","events":["idle"]}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/events":
			_, _ = w.Write([]byte(`{"ok":true,"event":{"id":42,"type":"external.event"}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/events":
			_, _ = w.Write([]byte(`{"events":[{"id":42,"type":"external.event","title":"Deployed"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/personal/mcp/tools":
			_, _ = w.Write([]byte(`{"tools":[{"full_name":"mcp__gcal__list_events","server_name":"gcal","remote_name":"list_events","description":"List events","input_schema":{"type":"object","properties":{}}}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/personal/vault/search":
			_, _ = w.Write([]byte(`{"query":"kyoto","hits":[{"vault":"agent","path":"Inbox/trip.md"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/personal/location":
			_, _ = w.Write([]byte(`{"available":true,"status":"cached","precision":"coarse","timezone":"America/New_York","local_time":"2026-11-29 14:00 EST","home_airports":["BOS"],"location":{"lat":42.36,"lng":-71.05,"label":"Boston, MA, US","precision":"coarse"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/personal/mcp/call":
			_, _ = w.Write([]byte(`{"result":{"items":["ok"]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	// Core profile includes fleet_watch_agent, fleet_events_emit, fleet_events_list and excludes personal_* tools.
	coreResps := runMCPSequential(t, ServeOpts{Harness: "antigravity", Profile: "core", APIURL: srv.URL}, []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"fleet_watch_agent","arguments":{"action":"create","target":"worker-1","session_id":"laptop:antigravity:s1"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fleet_events_emit","arguments":{"title":"Deployed"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"fleet_events_list","arguments":{"limit":10}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"personal_vault_search","arguments":{"query":"kyoto"}}}`,
	})
	if !strings.Contains(coreResps[0], "fleet_watch_agent") || !strings.Contains(coreResps[0], "fleet_events_emit") || strings.Contains(coreResps[0], "personal_vault_search") {
		t.Fatalf("unexpected core profile tools/list: %s", coreResps[0])
	}
	if !strings.Contains(coreResps[1], "w-test1") || !strings.Contains(coreResps[2], "external.event") || !strings.Contains(coreResps[3], "Deployed") {
		t.Fatalf("unexpected core tool call results: %+v", coreResps[1:4])
	}
	if !strings.Contains(coreResps[4], `"isError":true`) {
		t.Fatalf("expected personal_vault_search rejected in core profile: %s", coreResps[4])
	}

	// Personal profile exposes only personal_vault_* + personal_user_location + dynamic /v1/personal/mcp/tools and rejects core tools.
	persResps := runMCPSequential(t, ServeOpts{Harness: "antigravity", Profile: "personal", APIURL: srv.URL}, []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"personal_vault_search","arguments":{"query":"kyoto"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"mcp__gcal__list_events","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"fleet_list_agents","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"personal_user_location","arguments":{}}}`,
	})
	if !strings.Contains(persResps[0], "personal_vault_search") || !strings.Contains(persResps[0], "personal_user_location") || !strings.Contains(persResps[0], "mcp__gcal__list_events") || strings.Contains(persResps[0], "fleet_list_agents") {
		t.Fatalf("unexpected personal profile tools/list: %s", persResps[0])
	}
	if !strings.Contains(persResps[1], "Inbox/trip.md") || !strings.Contains(persResps[2], "items") {
		t.Fatalf("unexpected personal profile call results: %+v", persResps[1:3])
	}
	if !strings.Contains(persResps[3], `"isError":true`) {
		t.Fatalf("expected fleet_list_agents rejected in personal profile: %s", persResps[3])
	}
	if !strings.Contains(persResps[4], "Boston, MA, US") || !strings.Contains(persResps[4], "BOS") {
		t.Fatalf("unexpected personal_user_location result: %s", persResps[4])
	}
}

func TestMCPHandoffAndFollowUpAssistant(t *testing.T) {
	var sawHandoffPath, sawHandoffBody, sawFollowUpBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		bodyBytes, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sessions"):
			_, _ = w.Write([]byte(`{"sessions":[{"session_id":"office:claude:s-ho","device":"office","harness":"claude","cwd":"/repo/app","state":"working"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions/office:claude:s-ho/handoff":
			sawHandoffPath = r.URL.Path
			sawHandoffBody = string(bodyBytes)
			_, _ = w.Write([]byte(`{"ok":true,"session_id":"office:claude:s-ho","channel_id":"general","topic_id":"top-1","status":"ready"}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions/assistant/follow-up":
			sawFollowUpBody = string(bodyBytes)
			_, _ = w.Write([]byte(`{"session_id":"assistant:general","device":"assistant","accepted":true,"via":"event_bus","mode":"handoff"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	resps := runMCPSequential(t, ServeOpts{Harness: "claude", Profile: "core", APIURL: srv.URL, CWD: "/repo/app"}, []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"fleet_handoff","arguments":{"message":"Done with step 1","next_step":"Run step 2","status":"ready"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"fleet_follow_up","arguments":{"to":"assistant","message":"Check PR #7"}}}`,
	})
	if !strings.Contains(resps[0], "fleet_handoff") {
		t.Fatalf("expected fleet_handoff in tools/list: %s", resps[0])
	}
	if sawHandoffPath != "/v1/sessions/office:claude:s-ho/handoff" || !strings.Contains(sawHandoffBody, "Run step 2") || !strings.Contains(resps[1], `"isError":false`) || !strings.Contains(resps[1], `\"channel_id\": \"general\"`) || !strings.Contains(resps[1], `\"topic_id\": \"top-1\"`) {
		t.Fatalf("unexpected fleet_handoff call: path=%q body=%q resp=%s", sawHandoffPath, sawHandoffBody, resps[1])
	}
	if !strings.Contains(sawFollowUpBody, `"from":"office:claude:s-ho"`) || !strings.Contains(resps[2], `"isError":false`) || !strings.Contains(resps[2], `\"mode\": \"handoff\"`) || !strings.Contains(resps[2], `\"session_id\": \"assistant:general\"`) {
		t.Fatalf("expected inferred from in fleet_follow_up(to=assistant): body=%q resp=%s", sawFollowUpBody, resps[2])
	}
}
