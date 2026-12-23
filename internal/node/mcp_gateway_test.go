package node

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/session"
)

func unixHTTPClient(sockPath string) *http.Client {
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

func callMCPRPC(t *testing.T, cli *http.Client, harness, cwd string, id int, method string, params any) map[string]any {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	})
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://unix/mcp/rpc", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if harness != "" {
		req.Header.Set("X-Fleet-Harness", harness)
	}
	if cwd != "" {
		req.Header.Set("X-Fleet-CWD", cwd)
	}
	resp, err := cli.Do(req)
	if err != nil {
		t.Fatalf("POST /mcp/rpc %s failed: %v", method, err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode /mcp/rpc %s response: %v", method, err)
	}
	if errObj := out["error"]; errObj != nil {
		t.Fatalf("unexpected JSON-RPC error for %s: %+v", method, errObj)
	}
	res, _ := out["result"].(map[string]any)
	return res
}

func TestMCPGatewayToolsResourcesAndHooks(t *testing.T) {
	var mu sync.Mutex
	var apiCalls []string

	lhSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		apiCalls = append(apiCalls, r.Method+" "+r.URL.Path)
		mu.Unlock()

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sessions": []map[string]any{{
					"session_id": "studio:codex:p1",
					"device":     "studio",
					"harness":    "codex",
					"name":       "worker",
					"state":      "idle",
				}},
			})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/sessions/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "path": r.URL.Path, "received": body})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/fleet/mcp/call":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "tool": body["tool"], "echo": body["arguments"]})
		default:
			http.NotFound(w, r)
		}
	}))
	defer lhSrv.Close()

	sockPath := filepath.Join(os.TempDir(), "fng-gw-test.sock")
	_ = os.Remove(sockPath)
	t.Cleanup(func() { _ = os.Remove(sockPath) })

	tmp := t.TempDir()
	skillsDir := filepath.Join(tmp, "synced-skills")
	homeDir := filepath.Join(tmp, "home")

	d, err := New(Opts{
		Device:           "laptop",
		APIURL:           lhSrv.URL,
		SocketPath:       sockPath,
		StateDir:         filepath.Join(tmp, "state"),
		HomeDir:          homeDir,
		SkillsDir:        skillsDir,
		EnableSkillSync:  true,
		DefaultBackend:   agents.BackendRex,
		ProbeProvidersFn: func() []agents.ProviderProfile { return nil },
		ProbeSocketFn:    func(string) bool { return false },
		ListAgyAppFn:     func() []session.AgyAppSessionInfo { return nil },
		PIDAliveFn:       func(int) bool { return true },
		CheckBgProcsFn:   func(string, int) []string { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}

	d.applyWelcome(&agents.NodeWelcome{
		Device:            "laptop",
		Profile:           "personal",
		EffectiveTags:     []string{"laptop"},
		SkillManifestHash: "s1",
		SkillsChanged:     true,
		Skills: []agents.SkillBundle{
			{
				Name:            "deploy-worker",
				Description:     "Deploy fleet workers",
				Delivery:        "mcp",
				Repos:           []string{"fleet"},
				MCPServers:      []string{"datadog"},
				LocalMCPServers: []string{"chrome"},
				MissingMCPs:     []string{"chrome"},
				Content:         "---\nname: deploy-worker\n---\nUse scripts/deploy.sh\n",
				Files: []agents.SkillBundleFile{
					{Path: "scripts/deploy.sh", Content: "#!/bin/sh\necho deploy\n", Executable: true},
				},
			},
		},
		CatalogHash:    "c1",
		CatalogChanged: true,
		Tools: []agents.ToolCatalogEntry{
			{
				FullName:    "mcp__datadog__query_metrics",
				ServerName:  "datadog",
				Category:    "mcp",
				Description: "Query Datadog metrics",
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}},
				Repos:       []string{"fleet"},
			},
			{
				FullName:    "mcp__slack_ext__post",
				ServerName:  "slack_ext",
				Category:    "mcp",
				Description: "Post message to external Slack",
				InputSchema: map[string]any{"type": "object"},
				Repos:       []string{"other"},
			},
		},
		Peers: []agents.PeerSummary{
			{SessionID: "studio:codex:p1", Device: "studio", Harness: "codex", Name: "worker", State: "idle", CanFollowUp: true},
		},
	})

	udsSrv, _, err := d.startLocalUDSServer(sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = udsSrv.Close() }()

	cli := unixHTTPClient(sockPath)

	// 1. initialize + tools/list -> exact 7 gateway tools.
	initRes := callMCPRPC(t, cli, "claude", "/tmp/fleet", 1, "initialize", nil)
	if initRes["protocolVersion"] == nil {
		t.Fatalf("expected protocolVersion in initialize result: %+v", initRes)
	}
	toolsRes := callMCPRPC(t, cli, "claude", "/tmp/fleet", 2, "tools/list", nil)
	rawTools, _ := toolsRes["tools"].([]any)
	if len(rawTools) != 10 {
		t.Fatalf("expected exactly 10 gateway tools, got %d: %+v", len(rawTools), rawTools)
	}
	names := map[string]bool{}
	for _, rt := range rawTools {
		m, _ := rt.(map[string]any)
		names[m["name"].(string)] = true
	}
	for _, want := range []string{"fleet_peers", "fleet_message", "fleet_watch", "fleet_spawn", "fleet_skill", "fleet_tools_search", "fleet_tools_describe", "fleet_tool_call", "fleet_code_exec", "fleet_tool_resume"} {
		if !names[want] {
			t.Fatalf("missing gateway tool %q in tools/list: %+v", want, names)
		}
	}

	// 2. resources/list and resources/read for fleet://skills/deploy-worker.
	resList := callMCPRPC(t, cli, "claude", "/tmp/fleet", 3, "resources/list", nil)
	resources, _ := resList["resources"].([]any)
	foundDeployRes := false
	for _, r := range resources {
		if m, ok := r.(map[string]any); ok && m["uri"] == "fleet://skills/deploy-worker" {
			foundDeployRes = true
		}
	}
	if !foundDeployRes {
		t.Fatalf("expected fleet://skills/deploy-worker in resources/list: %+v", resList)
	}
	resRead := callMCPRPC(t, cli, "claude", "/tmp/fleet", 4, "resources/read", map[string]any{"uri": "fleet://skills/deploy-worker"})
	contents, _ := resRead["contents"].([]any)
	if len(contents) != 1 || !strings.Contains(contents[0].(map[string]any)["text"].(string), "Use scripts/deploy.sh") {
		t.Fatalf("unexpected resources/read: %+v", resRead)
	}

	// 3. fleet_skill returns skill markdown, script path, attached mcp_tools, and missing_mcps.
	callTool := func(id int, toolName string, args map[string]any) string {
		res := callMCPRPC(t, cli, "claude", "/tmp/fleet", id, "tools/call", map[string]any{
			"name":      toolName,
			"arguments": args,
		})
		if isErr, _ := res["isError"].(bool); isErr {
			t.Fatalf("tool %s returned error: %+v", toolName, res)
		}
		items, _ := res["content"].([]any)
		return items[0].(map[string]any)["text"].(string)
	}

	skillOut := callTool(5, "fleet_skill", map[string]any{"name": "deploy-worker"})
	if !strings.Contains(skillOut, "scripts/deploy.sh") ||
		!strings.Contains(skillOut, "mcp__datadog__query_metrics") ||
		!strings.Contains(skillOut, `"chrome"`) {
		t.Fatalf("unexpected fleet_skill output: %s", skillOut)
	}

	// 4. fleet_tools_search ranks repo=fleet first and filters by query.
	searchOut := callTool(6, "fleet_tools_search", map[string]any{"repo": "fleet"})
	var searchParsed struct {
		Tools []agents.ToolCatalogEntry `json:"tools"`
	}
	if err := json.Unmarshal([]byte(searchOut), &searchParsed); err != nil {
		t.Fatal(err)
	}
	if len(searchParsed.Tools) < 2 || searchParsed.Tools[0].FullName != "mcp__datadog__query_metrics" {
		t.Fatalf("expected repo=fleet tool ranked first, got %+v", searchParsed.Tools)
	}
	filteredOut := callTool(16, "fleet_tools_search", map[string]any{"query": "datadog"})
	if !strings.Contains(filteredOut, "mcp__datadog__query_metrics") || strings.Contains(filteredOut, "mcp__slack_ext__post") {
		t.Fatalf("unexpected query filter output: %s", filteredOut)
	}

	// 5. fleet_tool_call, fleet_peers, fleet_message, fleet_watch, fleet_spawn.
	tcOut := callTool(7, "fleet_tool_call", map[string]any{"tool": "mcp__datadog__query_metrics", "arguments": map[string]any{"q": "cpu"}})
	if !strings.Contains(tcOut, "mcp__datadog__query_metrics") {
		t.Fatalf("unexpected fleet_tool_call output: %s", tcOut)
	}
	peersOut := callTool(8, "fleet_peers", map[string]any{})
	if !strings.Contains(peersOut, "studio:codex:p1") {
		t.Fatalf("unexpected fleet_peers output: %s", peersOut)
	}
	for id, action := range map[int]string{9: "follow_up", 10: "note", 11: "handoff", 12: "rename"} {
		callTool(id, "fleet_message", map[string]any{
			"action": action, "to": "studio/worker", "target": "studio/worker", "message": "hello", "name": "new-name", "session_id": "laptop:claude:cl-gw-1",
		})
	}
	callTool(13, "fleet_watch", map[string]any{"target": "studio/worker", "caller_session": "laptop:claude:cl-gw-1"})
	callTool(14, "fleet_spawn", map[string]any{"action": "spawn", "device": "studio", "harness": "codex", "repo_path": "/tmp/r", "prompt": "go"})
	callTool(15, "fleet_spawn", map[string]any{"action": "close", "agent_id": "studio/worker"})

	mu.Lock()
	recorded := strings.Join(apiCalls, "\n")
	mu.Unlock()
	for _, wantPath := range []string{
		"GET /v1/sessions",
		"/follow-up",
		"/notes",
		"/handoff",
		"/rename",
		"POST /v1/sessions/watches",
		"POST /v1/sessions/spawn",
		"/close",
		"POST /v1/fleet/mcp/call",
	} {
		if !strings.Contains(recorded, wantPath) {
			t.Fatalf("expected API call %q, got:\n%s", wantPath, recorded)
		}
	}

	// 6. POST /hook returns peer_roster on SessionStart and drains inbox on UserPromptSubmit.
	postHook := func(env HookEnvelope) HookResponse {
		b, _ := json.Marshal(env)
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://unix/hook", bytes.NewReader(b))
		resp, err := cli.Do(req)
		if err != nil {
			t.Fatalf("POST /hook failed: %v", err)
		}
		defer func() { _ = resp.Body.Close() }()
		var hr HookResponse
		if err := json.NewDecoder(resp.Body).Decode(&hr); err != nil {
			t.Fatal(err)
		}
		return hr
	}

	ssResp := postHook(HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "SessionStart", RawID: "cl-gw-1", CWD: tmp, State: "working",
	})
	if len(ssResp.PeerRoster) == 0 {
		t.Fatalf("expected peer_roster on SessionStart, got %+v", ssResp)
	}

	d.enqueuePeerInbox(&agents.PeerInboxItem{
		ID:            "inbox-1",
		From:          "studio/worker",
		TargetSession: "laptop:claude:cl-gw-1",
		Kind:          "watch",
		Body:          "studio/worker transitioned to idle",
		CreatedAt:     "2026-12-08T12:00:00Z",
	})
	up1 := postHook(HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "UserPromptSubmit", RawID: "cl-gw-1", CWD: tmp, State: "working",
	})
	if len(up1.Inbox) != 1 || up1.Inbox[0].ID != "inbox-1" {
		t.Fatalf("expected 1 drained inbox item on first UserPromptSubmit, got %+v", up1.Inbox)
	}
	up2 := postHook(HookEnvelope{
		Harness: "claude", Backend: agents.BackendRex, Event: "UserPromptSubmit", RawID: "cl-gw-1", CWD: tmp, State: "working",
	})
	if len(up2.Inbox) != 0 {
		t.Fatalf("expected inbox drained after first UserPromptSubmit, got %+v", up2.Inbox)
	}
}

func TestMCPGatewayBrowserTools(t *testing.T) {
	tmp := t.TempDir()
	profileDir := filepath.Join(tmp, "chrome-profile")
	t.Setenv("FLEET_BROWSER_PROFILE_DIR", profileDir)

	fb := newFakeCDPBrowser(t, profileDir, "/devtools/browser/gw-browser")
	t.Setenv("FLEET_BROWSER_PORT", strconv.Itoa(fb.port))

	sockPath := filepath.Join(os.TempDir(), "fng-browser-gw-test.sock")
	_ = os.Remove(sockPath)
	t.Cleanup(func() { _ = os.Remove(sockPath) })

	lhSrv := httptest.NewServer(http.NotFoundHandler())
	defer lhSrv.Close()

	d, err := New(Opts{
		Device:     "laptop",
		APIURL:     lhSrv.URL,
		SocketPath: sockPath,
		StateDir:   filepath.Join(tmp, "state"),
		HomeDir:    tmp,
	})
	if err != nil {
		t.Fatal(err)
	}
	const fakePID = 61616
	d.browser = NewBrowserManager(BrowserManagerOpts{
		StateDir:     filepath.Join(tmp, "state"),
		HomeDir:      tmp,
		FindChromeFn: func() string { return "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" },
		StartProcFn: func(_ string, _ []string) (int, error) {
			_ = os.MkdirAll(profileDir, 0o700)
			_ = os.WriteFile(filepath.Join(profileDir, "DevToolsActivePort"), fmt.Appendf(nil, "%d\n/devtools/browser/gw-browser\n", fb.port), 0o600)
			if sErr := fb.start(); sErr != nil {
				return 0, sErr
			}
			return fakePID, nil
		},
		PIDAliveFn:           func(pid int) bool { return pid == fakePID && fb.alive.Load() },
		ProcMatchesProfileFn: func(pid int, pDir string) bool { return pid == fakePID && pDir == profileDir },
		FindProfilePIDFn: func(pDir string) int {
			if pDir == profileDir && fb.alive.Load() {
				return fakePID
			}
			return 0
		},
		KillPIDFn: func(pid int, _ syscall.Signal) error {
			if pid == fakePID {
				fb.stop()
			}
			return nil
		},
		PollInterval: 10 * time.Millisecond,
		PollTimeout:  time.Second,
	})

	udsSrv, _, err := d.startLocalUDSServer(sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = udsSrv.Close() }()

	cli := unixHTTPClient(sockPath)
	callTool := func(id int, name string, args map[string]any) string {
		res := callMCPRPC(t, cli, "claude", tmp, id, "tools/call", map[string]any{"name": name, "arguments": args})
		content, _ := res["content"].([]any)
		if len(content) == 0 {
			t.Fatalf("empty content for %s: %+v", name, res)
		}
		return content[0].(map[string]any)["text"].(string)
	}

	searchOut := callTool(1, "fleet_tools_search", map[string]any{"query": "browser"})
	for _, want := range []string{"fleet_browser_status", "fleet_browser_ensure", "fleet_browser_open", "fleet_browser_restart", "fleet_browser_stop"} {
		if !strings.Contains(searchOut, want) {
			t.Fatalf("expected %s in fleet_tools_search(browser): %s", want, searchOut)
		}
	}

	st0 := callTool(2, "fleet_tool_call", map[string]any{"tool": "fleet_browser_status", "arguments": map[string]any{}})
	if !strings.Contains(st0, `"state":"stopped"`) {
		t.Fatalf("expected stopped status, got: %s", st0)
	}

	enOut := callTool(3, "fleet_tool_call", map[string]any{"tool": "fleet_browser_ensure", "arguments": map[string]any{"open_url": "https://example.org"}})
	if !strings.Contains(enOut, `"state":"running"`) || !strings.Contains(enOut, `"managed":true`) {
		t.Fatalf("expected running managed status, got: %s", enOut)
	}

	stopOut := callTool(4, "fleet_tool_call", map[string]any{"tool": "fleet_browser_stop", "arguments": map[string]any{}})
	if !strings.Contains(stopOut, `"state":"stopped"`) {
		t.Fatalf("expected stopped status after fleet_browser_stop, got: %s", stopOut)
	}
}

func TestMCPGatewayCompactResponses(t *testing.T) {
	lhSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sessions": []map[string]any{{
					"session_id":   "studio:codex:p1",
					"device":       "studio",
					"harness":      "codex",
					"name":         "worker",
					"repo":         "fleet",
					"branch":       "main",
					"state":        "idle",
					"summary":      "Done",
					"extra_unused": "drop-in-concise",
				}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/events":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"events": []map[string]any{{
					"id":         42,
					"type":       "github.pr.opened",
					"severity":   "info",
					"source":     "github",
					"title":      "PR #10",
					"summary":    "Opened PR",
					"dedupe_key": "gh:10",
					"payload":    map[string]any{"repo": "fleet"},
				}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/v1/fleet/mcp/call":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{
					"content":           []map[string]any{{"type": "text", "text": "compact line"}},
					"structuredContent": map[string]any{"rows": 1, "empty": ""},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer lhSrv.Close()

	sockPath := filepath.Join(os.TempDir(), "fng-compact-test.sock")
	_ = os.Remove(sockPath)
	t.Cleanup(func() { _ = os.Remove(sockPath) })

	tmp := t.TempDir()
	d, err := New(Opts{
		Device:     "laptop",
		APIURL:     lhSrv.URL,
		SocketPath: sockPath,
		StateDir:   filepath.Join(tmp, "state"),
		HomeDir:    tmp,
	})
	if err != nil {
		t.Fatal(err)
	}
	udsSrv, _, err := d.startLocalUDSServer(sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = udsSrv.Close() }()

	cli := unixHTTPClient(sockPath)

	// Concise fleet_peers returns compact line text + structuredContent.
	peersConcise := callMCPRPC(t, cli, "claude", tmp, 1, "tools/call", map[string]any{"name": "fleet_peers", "arguments": map[string]any{}})
	peersText := peersConcise["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.HasPrefix(peersText, "sessions=1\nstudio:codex:p1 | studio/worker (codex) | state=idle") {
		t.Fatalf("unexpected concise fleet_peers text: %q", peersText)
	}
	if strings.Contains(peersText, "extra_unused") {
		t.Fatalf("concise fleet_peers should omit extra_unused: %q", peersText)
	}
	if peersConcise["structuredContent"] == nil {
		t.Fatalf("expected structuredContent on concise fleet_peers: %+v", peersConcise)
	}

	// Full fleet_peers returns minified JSON without indentation.
	peersFull := callMCPRPC(t, cli, "claude", tmp, 2, "tools/call", map[string]any{"name": "fleet_peers", "arguments": map[string]any{"detail": "full"}})
	peersFullText := peersFull["content"].([]any)[0].(map[string]any)["text"].(string)
	if strings.Contains(peersFullText, "\n  ") || !strings.Contains(peersFullText, `"extra_unused":"drop-in-concise"`) {
		t.Fatalf("expected minified full JSON, got: %q", peersFullText)
	}

	// Concise fleet_events_list omits payload/dedupe_key and sets has_payload=true.
	evConcise := callMCPRPC(t, cli, "claude", tmp, 3, "tools/call", map[string]any{"name": "fleet_tool_call", "arguments": map[string]any{"tool": "fleet_events_list"}})
	evText := evConcise["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(evText, "#42 [info] github.pr.opened PR #10") {
		t.Fatalf("unexpected concise fleet_events_list text: %q", evText)
	}
	scEvents := evConcise["structuredContent"].(map[string]any)["events"].([]any)[0].(map[string]any)
	if scEvents["has_payload"] != true || scEvents["payload"] != nil || scEvents["dedupe_key"] != nil {
		t.Fatalf("expected projected event in structuredContent, got: %+v", scEvents)
	}

	// fleet_tool_call unwraps inner MCP envelope without double-escaping.
	extRes := callMCPRPC(t, cli, "claude", tmp, 4, "tools/call", map[string]any{"name": "fleet_tool_call", "arguments": map[string]any{"tool": "mcp__obs__query_logs"}})
	extText := extRes["content"].([]any)[0].(map[string]any)["text"].(string)
	if extText != "compact line" {
		t.Fatalf("expected unwrapped inner MCP text, got: %q", extText)
	}
	extSC := extRes["structuredContent"].(map[string]any)
	if extSC["rows"] != float64(1) {
		t.Fatalf("expected forwarded structuredContent, got: %+v", extSC)
	}
}
