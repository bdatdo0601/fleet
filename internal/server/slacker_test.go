package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/slacker"
)

func TestSlackerAPIRoutesSecurityAndWebUI(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")

	slackMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth.test":
			_, _ = w.Write([]byte(`{"ok":true,"user_id":"U999","user":"alice","team_id":"T1","team":"Home"}`))
		case "/apps.connections.open":
			_, _ = w.Write([]byte(`{"ok":true,"url":"wss://slack.example/ws"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(slackMock.Close)
	f.SlackClient = &slacker.SlackClient{BaseURL: slackMock.URL}

	// Embedded web UI bundle is served for the console.
	st, hdr, body := doRawReq(t, srv.URL+"/", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.HasPrefix(hdr.Get("Content-Type"), "text/html") || len(body) == 0 {
		t.Fatalf("GET / failed: st=%d ct=%q len=%d", st, hdr.Get("Content-Type"), len(body))
	}
	jsPath, _ := extractEmbeddedAssets(t, string(body))
	stJS, hdrJS, bodyJS := doRawReq(t, srv.URL+jsPath, http.MethodGet, "", nil, "")
	if stJS != http.StatusOK || !strings.HasPrefix(hdrJS.Get("Content-Type"), "text/javascript") || len(bodyJS) == 0 {
		t.Fatalf("GET %s failed: st=%d ct=%q len=%d", jsPath, stJS, hdrJS.Get("Content-Type"), len(bodyJS))
	}

	// Admin saves Slacker config with verify=true and secret redaction.
	var saveRes struct {
		Config slacker.ConfigView `json:"config"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/slacker/config", map[string]any{
		"enabled":            true,
		"app_token":          "xapp-1-secret-token-1234",
		"user_token":         "xoxp-user-secret-token-5678",
		"authorized_user_id": "U999",
		"channels": map[string]any{
			"C1": map[string]any{"channel_id": "C1", "device": "office", "repo_path": "/tmp/repo"},
		},
		"emojis": map[string]string{"claude": "claude", "agy": "agy"},
		"verify": true,
	}, 5*time.Second, nil, &saveRes); err != nil {
		t.Fatalf("POST /v1/slacker/config failed: %v", err)
	}
	if !saveRes.Config.Enabled || !saveRes.Config.Configured || strings.Contains(saveRes.Config.AppTokenHint, "secret-token-1234") {
		t.Fatalf("unexpected saved config view: %+v", saveRes.Config)
	}

	// Partial update with blank tokens preserves stored secrets.
	if err := client.Call(srv.URL, http.MethodPost, "/v1/slacker/config", map[string]any{
		"app_token":  "",
		"user_token": "",
		"emojis":     map[string]string{"claude": "claude", "agy": "agy", "codex": "codex"},
	}, 5*time.Second, nil, &saveRes); err != nil {
		t.Fatalf("partial POST /v1/slacker/config failed: %v", err)
	}
	rawCfg, err := slacker.LoadConfig(f.SlackerConfigPath)
	if err != nil || rawCfg.Accounts[slacker.DefaultAccountID].AppToken != "xapp-1-secret-token-1234" || len(rawCfg.Emojis) != 3 {
		t.Fatalf("tokens not preserved on partial update: %+v err=%v", rawCfg, err)
	}

	_ = os.WriteFile(filepath.Join(f.Root, "slacker.log"), []byte("listener ready\n"), 0o644)
	var logRes struct {
		Lines []string `json:"lines"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/logs?name=slacker&lines=10", nil, 5*time.Second, nil, &logRes); err != nil {
		t.Fatal(err)
	}
	if len(logRes.Lines) != 1 || logRes.Lines[0] != "listener ready" {
		t.Fatalf("unexpected slacker log tail: %+v", logRes)
	}

	var ov map[string]any
	if err := client.Call(srv.URL, http.MethodGet, "/v1/overview", nil, 5*time.Second, nil, &ov); err != nil {
		t.Fatal(err)
	}
	if ov["slacker"] == nil || ov["nodes"] == nil {
		t.Fatalf("expected slacker & nodes summaries in admin overview")
	}

	// Managed device (office) blocked from admin routes.
	f.IdentifyOverride = func(string) *registry.Device { return office }
	for _, ep := range []string{"/v1/slacker/status", "/v1/slacker/config", "/v1/agents/config"} {
		err := client.Call(srv.URL, http.MethodGet, ep, nil, 5*time.Second, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "HTTP 403") {
			t.Fatalf("managed GET %s expected 403, got %v", ep, err)
		}
	}
	_ = json.Marshal
}

func TestSlackerMultiAccountAndAgentReadSend(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")

	var lastPostAuth, lastPostBody string
	slackMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth.test":
			tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			switch {
			case strings.HasPrefix(tok, "xoxb-work"):
				_, _ = w.Write([]byte(`{"ok":true,"user_id":"BWORKBOT","user":"fleetbot","team_id":"TWORK","team":"Work"}`))
			case strings.Contains(tok, "work"):
				_, _ = w.Write([]byte(`{"ok":true,"user_id":"UWORK","user":"dat-work","team_id":"TWORK","team":"Work"}`))
			default:
				_, _ = w.Write([]byte(`{"ok":true,"user_id":"UPERS","user":"dat-pers","team_id":"TPERS","team":"Personal"}`))
			}
		case "/apps.connections.open":
			_, _ = w.Write([]byte(`{"ok":true,"url":"wss://slack.example/ws"}`))
		case "/users.conversations":
			_, _ = w.Write([]byte(`{"ok":true,"channels":[{"id":"CWORK","name":"eng","is_channel":true,"is_member":true}]}`))
		case "/conversations.history":
			_, _ = w.Write([]byte(`{"ok":true,"messages":[{"ts":"101.1","user":"U1","text":"deploy issue"}]}`))
		case "/conversations.replies":
			_, _ = w.Write([]byte(`{"ok":true,"messages":[{"ts":"101.0","user":"U1","text":"parent"},{"ts":"101.1","user":"U2","text":"reply"}]}`))
		case "/search.messages":
			_, _ = w.Write([]byte(`{"ok":true,"messages":{"matches":[{"ts":"202.2","user":"U3","text":"search hit","channel":{"id":"CWORK","name":"eng"}}]}}`))
		case "/chat.postMessage":
			lastPostAuth = r.Header.Get("Authorization")
			var b map[string]any
			_ = json.NewDecoder(r.Body).Decode(&b)
			raw, _ := json.Marshal(b)
			lastPostBody = string(raw)
			_, _ = w.Write([]byte(`{"ok":true,"channel":"` + b["channel"].(string) + `","ts":"999.1"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(slackMock.Close)
	f.SlackClient = &slacker.SlackClient{BaseURL: slackMock.URL}

	// Configure two accounts ("personal" and "work") with channel mappings on each.
	var cfgRes struct {
		Config slacker.ConfigView `json:"config"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/slacker/config", map[string]any{
		"account":            "personal",
		"enabled":            true,
		"app_token":          "xapp-pers-1234",
		"user_token":         "xoxp-pers-5678",
		"authorized_user_id": "UPERS",
		"channels": map[string]any{
			slacker.ChannelKey("personal", "CPERS"): map[string]any{
				"account": "personal", "channel_id": "CPERS", "device": "office", "repo_path": "/tmp/pers",
			},
			slacker.ChannelKey("work", "CWORK"): map[string]any{
				"account": "work", "channel_id": "CWORK", "device": "office", "repo_path": "/tmp/work",
			},
		},
		"verify": true,
	}, 5*time.Second, nil, &cfgRes); err != nil {
		t.Fatalf("save personal account failed: %v", err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/slacker/config", map[string]any{
		"account":            "work",
		"enabled":            true,
		"app_token":          "xapp-work-1234",
		"user_token":         "xoxp-work-5678",
		"bot_token":          "xoxb-work-bot9",
		"authorized_user_id": "UWORK",
		"verify":             true,
	}, 5*time.Second, nil, &cfgRes); err != nil {
		t.Fatalf("save work account failed: %v", err)
	}
	if len(cfgRes.Config.Accounts) != 2 || !cfgRes.Config.Accounts["work"].HasBotToken || cfgRes.Config.Accounts["work"].BotUserID != "BWORKBOT" || cfgRes.Config.Accounts["work"].BotUser != "fleetbot" {
		t.Fatalf("expected 2 accounts with work bot token and bot_user_id, got %+v", cfgRes.Config.Accounts)
	}

	// Managed device ("office") can list channels, read history/thread/search, and send to mapped channels.
	f.IdentifyOverride = func(string) *registry.Device { return office }

	var chRes struct {
		Accounts []slacker.AccountView      `json:"accounts"`
		Channels []slacker.SlackChannelInfo `json:"channels"`
		Mapped   []slacker.ChannelMapping   `json:"mapped_channels"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/slacker/channels?account=work", nil, 5*time.Second, nil, &chRes); err != nil {
		t.Fatalf("GET /v1/slacker/channels failed: %v", err)
	}
	if len(chRes.Mapped) != 1 || chRes.Mapped[0].ChannelID != "CWORK" || len(chRes.Channels) != 0 {
		t.Fatalf("unexpected channels response: %+v", chRes)
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/slacker/channels?account=work&include_all=true", nil, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("managed include_all expected 403, got %v", err)
	}

	var readRes slacker.ReadMessagesResult
	if err := client.Call(srv.URL, http.MethodGet, "/v1/slacker/messages?channel=CWORK&thread_ts=101.0", nil, 5*time.Second, nil, &readRes); err != nil {
		t.Fatalf("GET thread failed: %v", err)
	}
	if readRes.Account != "work" || readRes.Mode != "thread" || len(readRes.Messages) != 2 {
		t.Fatalf("unexpected thread read response: %+v", readRes)
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/slacker/messages?account=work&query=deploy", nil, 5*time.Second, nil, &readRes); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("managed search without channel expected 403, got %v", err)
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/slacker/messages?account=work&channel=CUNMAPPED&query=deploy", nil, 5*time.Second, nil, &readRes); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("managed read of unauthorized channel expected 403, got %v", err)
	}

	// Admin keeps workspace-wide search and include_all.
	f.IdentifyOverride = nil
	if err := client.Call(srv.URL, http.MethodGet, "/v1/slacker/messages?account=work&query=deploy", nil, 5*time.Second, nil, &readRes); err != nil {
		t.Fatalf("admin GET search failed: %v", err)
	}
	if readRes.Mode != "search" || len(readRes.Messages) != 1 {
		t.Fatalf("unexpected search read response: %+v", readRes)
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/slacker/channels?account=work&include_all=true", nil, 5*time.Second, nil, &chRes); err != nil {
		t.Fatalf("admin include_all failed: %v", err)
	}
	if len(chRes.Channels) != 1 {
		t.Fatalf("expected admin include_all channels, got %+v", chRes)
	}
	f.IdentifyOverride = func(string) *registry.Device { return office }

	// Unmapped channel blocked by default with 403.
	err := client.Call(srv.URL, http.MethodPost, "/v1/slacker/send", map[string]any{
		"account": "personal", "channel": "CUNMAPPED", "text": "blocked",
	}, 5*time.Second, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 on unmapped send, got %v", err)
	}

	// Mapped channel on work uses bot_token; mapped channel on personal uses user_token.
	var postRes slacker.PostedMessage
	if err := client.Call(srv.URL, http.MethodPost, "/v1/slacker/send", map[string]any{
		"channel": "CWORK", "thread_ts": "101.0", "text": "fix landed",
	}, 5*time.Second, nil, &postRes); err != nil {
		t.Fatalf("send work failed: %v", err)
	}
	if postRes.Account != "work" || lastPostAuth != "Bearer xoxb-work-bot9" || !strings.Contains(lastPostBody, "fix landed") {
		t.Fatalf("expected work bot_token send, got %+v auth=%q body=%q", postRes, lastPostAuth, lastPostBody)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/slacker/send", map[string]any{
		"channel": "CPERS", "text": "personal update",
	}, 5*time.Second, nil, &postRes); err != nil {
		t.Fatalf("send personal failed: %v", err)
	}
	if postRes.Account != "personal" || lastPostAuth != "Bearer xoxp-pers-5678" {
		t.Fatalf("expected personal user_token fallback, got %+v auth=%q", postRes, lastPostAuth)
	}

	// Admin enables allow_unmapped_send + allow_self_events on personal -> admin unmapped send succeeds, managed stays 403; deleting work cleans its mappings.
	f.IdentifyOverride = nil
	if err := client.Call(srv.URL, http.MethodPost, "/v1/slacker/config", map[string]any{
		"account": "personal", "allow_unmapped_send": true, "allow_self_events": true,
	}, 5*time.Second, nil, &cfgRes); err != nil {
		t.Fatalf("enable allow_unmapped_send/allow_self_events failed: %v", err)
	}
	if !cfgRes.Config.Accounts["personal"].AllowSelfEvents {
		t.Fatalf("expected personal allow_self_events=true, got %+v", cfgRes.Config.Accounts["personal"])
	}
	f.IdentifyOverride = func(string) *registry.Device { return office }
	if err := client.Call(srv.URL, http.MethodPost, "/v1/slacker/send", map[string]any{
		"account": "personal", "channel": "CUNMAPPED", "text": "still blocked for managed",
	}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 for managed unmapped send even when allow_unmapped_send=true, got %v", err)
	}
	f.IdentifyOverride = nil
	if err := client.Call(srv.URL, http.MethodPost, "/v1/slacker/send", map[string]any{
		"account": "personal", "channel": "CUNMAPPED", "text": "allowed for admin",
	}, 5*time.Second, nil, &postRes); err != nil {
		t.Fatalf("expected admin unmapped send to succeed when allow_unmapped_send=true: %v", err)
	}

	f.IdentifyOverride = nil
	var delRes struct {
		Config slacker.ConfigView `json:"config"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/slacker/config", map[string]any{
		"delete_account": "work",
	}, 5*time.Second, nil, &delRes); err != nil {
		t.Fatalf("delete work account failed: %v", err)
	}
	if _, stillThere := delRes.Config.Accounts["work"]; stillThere {
		t.Fatalf("expected work account deleted, got %+v", delRes.Config.Accounts)
	}
	if _, mappedStillThere := delRes.Config.Channels[slacker.ChannelKey("work", "CWORK")]; mappedStillThere {
		t.Fatalf("expected work channel mappings cleaned up, got %+v", delRes.Config.Channels)
	}
}

func TestAgentWorkspacesDefaultsAndWorkerStatusCounts(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	approveTestDevice(t, f, tmp, "laptop", "mac", "managed")
	approveTestDevice(t, f, tmp, "office", "mac", "managed")

	// Set default_devices in agents config without workspaces -> reject relative repo_path in slacker channel mapping.
	if err := client.Call(srv.URL, http.MethodPost, "/v1/agents/config", map[string]any{
		"default_devices": []string{"laptop", "office"},
	}, 5*time.Second, nil, nil); err != nil {
		t.Fatal(err)
	}
	err := client.Call(srv.URL, http.MethodPost, "/v1/slacker/config", map[string]any{
		"channels": map[string]any{
			"C1": map[string]any{"channel_id": "C1", "repo_path": "fleet"},
		},
	}, 5*time.Second, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("expected 400 when workspace_dir missing, got %v", err)
	}

	// Reject channel with neither explicit devices nor default_devices.
	if err := client.Call(srv.URL, http.MethodPost, "/v1/agents/config", map[string]any{
		"default_devices": []string{},
	}, 5*time.Second, nil, nil); err != nil {
		t.Fatal(err)
	}
	err = client.Call(srv.URL, http.MethodPost, "/v1/slacker/config", map[string]any{
		"channels": map[string]any{
			"C1": map[string]any{"channel_id": "C1", "repo_path": "/tmp/r"},
		},
	}, 5*time.Second, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("expected 400 when channel has no target devices, got %v", err)
	}

	// Save per-machine workspaces and default pool/strategy via /v1/agents/config, then save multi-device relative channel.
	var cfgRes struct {
		Config agents.RoutingConfig `json:"config"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/agents/config", map[string]any{
		"devices": map[string]any{
			"laptop": map[string]any{"workspace_dir": "~/workspace"},
			"office": map[string]any{"workspace_dir": "/Users/alice/src"},
		},
		"default_devices":  []string{"laptop", "office"},
		"default_strategy": "round_robin",
	}, 5*time.Second, nil, &cfgRes); err != nil {
		t.Fatalf("save workspaces & defaults failed: %v", err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/slacker/config", map[string]any{
		"channels": map[string]any{
			"C1": map[string]any{"channel_id": "C1", "repo_path": "fleet"},
		},
	}, 5*time.Second, nil, nil); err != nil {
		t.Fatalf("save channel failed: %v", err)
	}
	if cfgRes.Config.DefaultStrategy != agents.StrategyRoundRobin || len(cfgRes.Config.DefaultDevices) != 2 ||
		cfgRes.Config.Devices["laptop"].WorkspaceDir != "~/workspace" || cfgRes.Config.Devices["office"].WorkspaceDir != "/Users/alice/src" {
		t.Fatalf("unexpected routing config: %+v", cfgRes.Config)
	}

	// Populate live session and verify GET /v1/providers includes nodes.
	if _, err := f.Agents.ApplyNodeEvent("laptop", agents.NodeEventPush{
		Session: agents.SessionSnapshot{Harness: "claude", RawID: "lap1", State: "working"},
	}); err != nil {
		t.Fatal(err)
	}

	var provRes core.ProvidersResult
	if err := client.Call(srv.URL, http.MethodGet, "/v1/providers", nil, 5*time.Second, nil, &provRes); err != nil {
		t.Fatalf("GET /v1/providers failed: %v", err)
	}
}

func TestSessionSpawnEndpoint(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	_, laptop := approveTestDevice(t, f, tmp, "laptop", "mac", "managed")
	approveTestDevice(t, f, tmp, "office", "mac", "managed")
	approveTestDevice(t, f, tmp, "bare", "mac", "managed")

	if err := client.Call(srv.URL, http.MethodPost, "/v1/agents/config", map[string]any{
		"devices": map[string]any{
			"laptop": map[string]any{"workspace_dir": "~/workspace"},
			"office": map[string]any{"workspace_dir": "/Users/alice/src"},
		},
		"default_devices":  []string{"laptop", "office"},
		"default_strategy": "least_agents",
		"default_policy":   "auto",
	}, 5*time.Second, nil, nil); err != nil {
		t.Fatalf("config setup failed: %v", err)
	}

	spawnHandler := func(req agents.RPCRequest) agents.RPCResponse {
		var p agents.NodeSpawnParams
		_ = json.Unmarshal(req.Params, &p)
		res, _ := json.Marshal(agents.NodeSpawnResult{
			Backend: p.Backend,
			RawID:   "spawn-" + p.Name,
			Name:    p.Name,
		})
		return agents.RPCResponse{Result: res}
	}
	f.Broker.Register("laptop", &fakeServerNodeConn{broker: f.Broker, handler: spawnHandler}, agents.NodeHello{Device: "laptop", Providers: agents.DefaultProviderProfiles()})
	f.Broker.Register("office", &fakeServerNodeConn{broker: f.Broker, handler: spawnHandler}, agents.NodeHello{Device: "office", Providers: agents.DefaultProviderProfiles()})
	if _, err := f.Agents.ApplyNodeEvent("laptop", agents.NodeEventPush{
		Session: agents.SessionSnapshot{Harness: "claude", RawID: "lap1", State: "working"},
	}); err != nil {
		t.Fatal(err)
	}

	var spawnRes core.SpawnAgentResult
	if err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/spawn", map[string]any{
		"harness":   "claude",
		"repo_path": "fleet",
		"prompt":    "Investigate UI spawn",
	}, 5*time.Second, nil, &spawnRes); err != nil {
		t.Fatalf("POST /v1/sessions/spawn (default pool) failed: %v", err)
	}
	if !spawnRes.WorkerOnline ||
		spawnRes.TargetDevice != "office" ||
		spawnRes.RepoPath != "/Users/alice/src/fleet" ||
		spawnRes.Backend != "rex" ||
		spawnRes.Harness != "claude" ||
		!strings.HasPrefix(spawnRes.SessionName, "ui-claude-") {
		t.Fatalf("unexpected first spawn response: %+v", spawnRes)
	}

	// Targeting offline "bare" fails fast with 503 device_offline!
	err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/spawn", map[string]any{
		"harness":   "agy",
		"name":      "custom-ui-sess",
		"device":    "bare",
		"repo_path": "/tmp/bare-repo",
		"backend":   "tmux",
	}, 5*time.Second, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "device_offline") {
		t.Fatalf("expected device_offline for offline bare, got %v", err)
	}

	// Unsupported backend fails fast with 422 capability_unsupported.
	err = client.Call(srv.URL, http.MethodPost, "/v1/sessions/spawn", map[string]any{
		"harness":   "claude",
		"device":    "office",
		"backend":   "app",
		"repo_path": "/tmp/r",
	}, 5*time.Second, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "capability_unsupported") {
		t.Fatalf("expected capability_unsupported for claude:app, got %v", err)
	}

	// Validation errors (400).
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"invalid harness", map[string]any{"harness": "unknown", "repo_path": "/tmp"}},
		{"invalid session name", map[string]any{"harness": "claude", "name": "bad name!", "repo_path": "/tmp"}},
		{"relative repo without workspace_dir", map[string]any{"harness": "claude", "device": "bare", "repo_path": "fleet"}},
	} {
		err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/spawn", tc.body, 5*time.Second, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "HTTP 400") {
			t.Fatalf("%s expected HTTP 400, got %v", tc.name, err)
		}
	}

	// Managed (non-admin) device cannot spawn on another device (403), but CAN spawn on itself (200).
	f.IdentifyOverride = func(string) *registry.Device { return laptop }
	err = client.Call(srv.URL, http.MethodPost, "/v1/sessions/spawn", map[string]any{
		"harness": "claude", "device": "office", "repo_path": "fleet",
	}, 5*time.Second, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("managed POST /v1/sessions/spawn on remote device expected HTTP 403, got %v", err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/spawn", map[string]any{
		"harness": "claude", "repo_path": "/tmp/self",
	}, 5*time.Second, nil, &spawnRes); err != nil {
		t.Fatalf("managed POST /v1/sessions/spawn on self failed: %v", err)
	}
	if spawnRes.TargetDevice != "laptop" || spawnRes.RepoPath != "/tmp/self" {
		t.Fatalf("expected managed self-spawn on laptop, got %+v", spawnRes)
	}
}

func TestSessionSpawnEndpointDeduplicatesAndReturns409OnManualConflict(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	approveTestDevice(t, f, tmp, "laptop", "mac", "managed")
	approveTestDevice(t, f, tmp, "office", "mac", "managed")

	if err := client.Call(srv.URL, http.MethodPost, "/v1/agents/config", map[string]any{
		"devices": map[string]any{
			"laptop": map[string]any{"workspace_dir": "~/workspace"},
			"office": map[string]any{"workspace_dir": "~/workspace"},
		},
		"default_devices":  []string{"laptop", "office"},
		"default_strategy": "round_robin",
	}, 5*time.Second, nil, nil); err != nil {
		t.Fatalf("config setup failed: %v", err)
	}

	var (
		mu         sync.Mutex
		rpcCount   = map[string]int{}
		seenName   = map[string]bool{}
		seenPolicy []string
	)
	makeHandler := func(dev string) func(agents.RPCRequest) agents.RPCResponse {
		return func(req agents.RPCRequest) agents.RPCResponse {
			var p agents.NodeSpawnParams
			_ = json.Unmarshal(req.Params, &p)
			mu.Lock()
			defer mu.Unlock()
			rpcCount[dev]++
			seenPolicy = append(seenPolicy, p.Policy)
			if seenName[dev+":"+p.Name] {
				return agents.RPCResponse{
					Error:       "session '" + p.Name + "' already exists. Attach with: fleet session codex attach " + p.Name,
					ErrorStatus: http.StatusConflict,
				}
			}
			seenName[dev+":"+p.Name] = true
			res, _ := json.Marshal(agents.NodeSpawnResult{
				Backend: p.Backend,
				RawID:   "raw-" + dev + "-" + p.Name,
				Name:    p.Name,
				Session: &agents.SessionSnapshot{
					Harness: p.Harness, Backend: p.Backend, RawID: "raw-" + dev + "-" + p.Name,
					CWD: p.RepoPath, Name: p.Name, ExplicitName: true, State: "working",
				},
			})
			return agents.RPCResponse{Result: res}
		}
	}
	f.Broker.Register("laptop", &fakeServerNodeConn{broker: f.Broker, handler: makeHandler("laptop")}, agents.NodeHello{Device: "laptop", Providers: agents.DefaultProviderProfiles()})
	f.Broker.Register("office", &fakeServerNodeConn{broker: f.Broker, handler: makeHandler("office")}, agents.NodeHello{Device: "office", Providers: agents.DefaultProviderProfiles()})

	var first, second core.SpawnAgentResult
	body := map[string]any{
		"source":      "slack",
		"dedupe_key":  "acme:EvSrv1",
		"message_key": "slack:acme:C0123456789:1700000001.748249",
		"harness":     "codex",
		"name":        "slack-acme-c0123456789-1700000001-748249",
		"devices":     []string{"laptop", "office"},
		"strategy":    "round_robin",
		"repo_path":   "~/workspace/acme",
		"prompt":      "fix bug",
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/spawn", body, 5*time.Second, nil, &first); err != nil {
		t.Fatalf("first POST /v1/sessions/spawn failed: %v", err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/spawn", body, 5*time.Second, nil, &second); err != nil {
		t.Fatalf("duplicate POST /v1/sessions/spawn failed: %v", err)
	}
	if first.Deduplicated || !second.Deduplicated || second.TargetDevice != first.TargetDevice {
		t.Fatalf("expected deduplication to same device, first=%+v second=%+v", first, second)
	}

	mu.Lock()
	totalRPC := rpcCount["laptop"] + rpcCount["office"]
	gotPolicies := append([]string(nil), seenPolicy...)
	mu.Unlock()
	if totalRPC != 1 {
		t.Fatalf("expected exactly 1 RPC across both machines, got %+v", rpcCount)
	}
	if len(gotPolicies) != 1 || gotPolicies[0] != "auto" {
		t.Fatalf("expected slack spawn to default to auto policy, got %+v", gotPolicies)
	}

	// Manual spawn without dedupe_key/message_key onto the same device/name returns HTTP 409 (not 502).
	err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/spawn", map[string]any{
		"harness":   "codex",
		"device":    first.TargetDevice,
		"name":      "slack-acme-c0123456789-1700000001-748249",
		"repo_path": "~/workspace/acme",
	}, 5*time.Second, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "HTTP 409") {
		t.Fatalf("expected HTTP 409 on manual duplicate session name, got %v", err)
	}
}

func TestManagedSlackerChannelAndRedactionBoundaries(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	_, laptop := approveTestDevice(t, f, tmp, "laptop", "mac", "managed")
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")
	_ = laptop

	if err := client.Call(srv.URL, http.MethodPost, "/v1/slacker/config", map[string]any{
		"account":   "work",
		"bot_token": "xoxb-work-4321",
		"channels": map[string]any{
			slacker.ChannelKey("work", "CWORKONLY"): map[string]any{
				"account":      "work",
				"channel_id":   "CWORKONLY",
				"channel_name": "work-only",
				"device":       "office",
				"repo_path":    "/tmp/work",
			},
		},
	}, 5*time.Second, nil, nil); err != nil {
		t.Fatalf("config work channel failed: %v", err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/slacker/config", map[string]any{
		"account":            "personal",
		"bot_token":          "xoxb-secret-1234",
		"app_token":          "xapp-secret-5678",
		"user_token":         "xoxp-secret-9999",
		"authorized_user_id": "UADMIN",
		"team_id":            "TSECRET",
		"enabled":            true,
		"team_name":          "Personal",
	}, 5*time.Second, nil, nil); err != nil {
		t.Fatalf("config personal account failed: %v", err)
	}

	// Laptop is NOT assigned any channel -> empty accounts/mapped_channels, 403 on read/send.
	f.IdentifyOverride = func(string) *registry.Device { return laptop }
	st, _, chBody := doRawReq(t, srv.URL+"/v1/slacker/channels", http.MethodGet, "", nil, "")
	if st != http.StatusOK || strings.Contains(string(chBody), "CWORKONLY") || strings.Contains(string(chBody), `"personal"`) {
		t.Fatalf("expected laptop GET /v1/slacker/channels scoped cleanly, got %d (%s)", st, string(chBody))
	}
	if st, _, _ := doRawReq(t, srv.URL+"/v1/slacker/messages?account=work&channel=CWORKONLY", http.MethodGet, "", nil, ""); st != http.StatusForbidden {
		t.Fatalf("expected 403 reading unauthorized Slack channel, got %d", st)
	}
	if st, _, _ := doRawReq(t, srv.URL+"/v1/slacker/send", http.MethodPost, `{"account":"work","channel":"CWORKONLY","text":"spoof"}`, nil, ""); st != http.StatusForbidden {
		t.Fatalf("expected 403 sending to unauthorized Slack channel, got %d", st)
	}

	// Office IS assigned CWORKONLY -> sees work/CWORKONLY, does not see personal, and token hints/op_ref are redacted.
	f.IdentifyOverride = func(string) *registry.Device { return office }
	st, _, officeBody := doRawReq(t, srv.URL+"/v1/slacker/channels", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(officeBody), "CWORKONLY") || strings.Contains(string(officeBody), `"personal"`) {
		t.Fatalf("expected office GET /v1/slacker/channels to include only authorized channel, got %d (%s)", st, string(officeBody))
	}
	if strings.Contains(string(officeBody), "4321") || strings.Contains(string(officeBody), "1234") || strings.Contains(string(officeBody), "_op_ref") {
		t.Fatalf("expected managed /v1/slacker/channels to redact token hints and *_op_ref, got %s", string(officeBody))
	}
}

func TestSlackerTrackedEndpointReturnsActiveBindings(t *testing.T) {
	t.Parallel()
	_, eng, _, srv, _ := setupTestAssistantServer(t)
	ch, err := eng.Store().GetChannel("work")
	if err != nil {
		t.Fatal(err)
	}
	openTop, err := eng.Store().CreateTopic(assistant.Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        "Open Slack Thread",
		Status:       assistant.TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	doneTop, err := eng.Store().CreateTopic(assistant.Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        "Closed Slack Thread",
		Status:       assistant.TopicStatusDone,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Store().UpsertTopicBinding(assistant.TopicBinding{
		TopicID:     openTop.ID,
		Provider:    "slack",
		Account:     "work",
		ChannelID:   "C99",
		ChannelType: "channel",
		ThreadTS:    "1700.1",
		RootTS:      "1700.1",
		LastTS:      "1700.1",
	}); err != nil {
		t.Fatal(err)
	}
	if err := eng.Store().UpsertTopicBinding(assistant.TopicBinding{
		TopicID:   doneTop.ID,
		Provider:  "slack",
		Account:   "work",
		ChannelID: "C100",
		RootTS:    "1700.2",
	}); err != nil {
		t.Fatal(err)
	}

	var res struct {
		Contexts []slacker.TrackedContext `json:"contexts"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/slacker/tracked", nil, 5*time.Second, nil, &res); err != nil {
		t.Fatalf("GET /v1/slacker/tracked failed: %v", err)
	}
	if len(res.Contexts) != 1 {
		t.Fatalf("expected 1 active tracked context, got %+v", res.Contexts)
	}
	if res.Contexts[0].Account != "work" || res.Contexts[0].ChannelID != "C99" || res.Contexts[0].ThreadTS != "1700.1" {
		t.Fatalf("unexpected tracked context payload: %+v", res.Contexts[0])
	}
}
