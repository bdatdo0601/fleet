package slackerplugin

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

type fakeOPRunner struct {
	mu    sync.Mutex
	calls [][]string
	store map[string]string
}

func (f *fakeOPRunner) Run(_ context.Context, _ []string, name string, args ...string) ([]byte, []byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]string{name}, args...))
	if f.store == nil {
		f.store = map[string]string{}
	}
	if len(args) >= 2 && args[0] == "read" {
		if v, ok := f.store[args[1]]; ok {
			return []byte(v), nil, nil
		}
		return nil, []byte("not found"), fmt.Errorf("not found: %s", args[1])
	}
	if len(args) >= 3 && args[0] == "item" && args[1] == "get" {
		return nil, []byte("item not found"), fmt.Errorf("item not found")
	}
	return []byte(`{"id":"mock-item"}`), nil, nil
}

func newTestSlackAPIServer(t *testing.T, mu *sync.Mutex, sentTexts *[]string, reactions *[]string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/auth.test"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "user_id": "UOWNER", "user": "owner", "team_id": "T123", "team": "Acme",
			})
		case strings.HasPrefix(r.URL.Path, "/users.conversations"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"channels": []map[string]any{
					{"id": "C001", "name": "agent-alert", "is_private": false},
					{"id": "C002", "name": "general-chat", "is_private": false},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/conversations.info"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"channel": map[string]any{
					"id": "C001", "name": "agent-alert", "last_read": "100.0",
				},
			})
		case strings.HasPrefix(r.URL.Path, "/conversations.history"):
			ch := r.URL.Query().Get("channel")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"messages": []map[string]any{
					{"type": "message", "user": "UOTHER", "text": "Deploy broke in prod", "ts": "200.1", "channel": ch},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/users.info"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":   true,
				"user": map[string]any{"name": "alice", "profile": map[string]any{"display_name": "Alice"}},
			})
		case strings.HasPrefix(r.URL.Path, "/chat.getPermalink"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":        true,
				"permalink": "https://acme.slack.com/archives/C001/p2001",
			})
		case strings.HasPrefix(r.URL.Path, "/chat.postMessage"):
			var body struct {
				Channel string `json:"channel"`
				Text    string `json:"text"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if sentTexts != nil && mu != nil {
				mu.Lock()
				*sentTexts = append(*sentTexts, body.Channel+":"+body.Text)
				mu.Unlock()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true, "channel": body.Channel, "ts": "201.1",
			})
		case strings.HasPrefix(r.URL.Path, "/reactions.add"):
			var body struct {
				Channel string `json:"channel"`
				Name    string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if reactions != nil && mu != nil {
				mu.Lock()
				*reactions = append(*reactions, body.Channel+":"+body.Name)
				mu.Unlock()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
}

func callMCPJSON(t *testing.T, handler http.Handler, callerName, callerGroup, method string, params any) map[string]any {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if callerName != "" {
		req.Header.Set("X-Fleet-Caller-Name", callerName)
	}
	if callerGroup != "" {
		req.Header.Set("X-Fleet-Caller-Group", callerGroup)
	}
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("MCP HTTP %d: %s", rr.Code, rr.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode MCP response: %v (%s)", err, rr.Body.String())
	}
	return out
}

func TestTokensEnvMultiProfileAndStorePersistence(t *testing.T) {
	t.Parallel()
	envMap := map[string]string{
		"FLEET_SECRET_PROFILES":   "purplefish, work-dev",
		"PURPLEFISH_APP_TOKEN":    "xapp-pf",
		"PURPLEFISH_USER_TOKEN":   "xoxp-pf",
		"WORK_DEV_APP_TOKEN":      "xapp-wd",
		"WORK_DEV_USER_TOKEN":     "xoxp-wd",
		"WORK_DEV_SIGNING_SECRET": "sig-wd",
	}
	toks := LoadTokensFromEnv(func(k string) string { return envMap[k] })
	if len(toks) != 2 || toks["purplefish"].AppToken != "xapp-pf" || toks["work-dev"].SigningSecret != "sig-wd" {
		t.Fatalf("unexpected multi-profile tokens: %+v", toks)
	}

	dbPath := filepath.Join(t.TempDir(), "slacker.db")
	st, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := SyncEnvAccounts(st, toks); err != nil {
		t.Fatal(err)
	}
	emojis, err := st.ListEmojis()
	if err != nil || len(emojis) < 4 {
		t.Fatalf("expected seeded default emojis, got %+v (%v)", emojis, err)
	}
	// Delete default emoji and verify reopening does NOT re-seed.
	if _, err := st.DeleteEmoji("codex"); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	st2, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st2.Close() }()
	if _, ok, _ := st2.FindEmoji("codex"); ok {
		t.Fatal("expected deleted emoji not to re-seed on reopen")
	}

	// Outbox ring pruning test.
	st2.maxOutboxRows = 3
	for i := range 5 {
		if _, err := st2.AppendEvent(events.Event{Type: fmt.Sprintf("slack.ev%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	after, err := st2.ListEventsAfter(0, 20)
	if err != nil || len(after) != 3 || after[0].Event.Type != "slack.ev2" {
		t.Fatalf("expected ring-pruned 3 events starting at ev2, got %+v (%v)", after, err)
	}
}

func TestListenerHubReactionSpawnUnmappedAndConversationEvents(t *testing.T) {
	t.Parallel()
	slackSrv := newTestSlackAPIServer(t, nil, nil, nil)
	defer slackSrv.Close()

	st, err := Open(filepath.Join(t.TempDir(), "slacker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	if _, err := st.UpsertChannel(ChannelMapping{
		Account:        "purplefish",
		ChannelID:      "C001",
		ChannelName:    "agent-alert",
		Enabled:        true,
		Devices:        []string{"mac-mini"},
		Harness:        "claude",
		Policy:         "auto",
		RepoPath:       "~/workspace/fleet",
		AllowAgentRead: true,
		AllowAgentSend: true,
	}); err != nil {
		t.Fatal(err)
	}

	rt := AccountRuntime{
		ID:               "purplefish",
		Enabled:          true,
		AuthorizedUserID: "UOWNER",
		BotUserID:        "UBOT",
		TeamID:           "T123",
		TeamName:         "Acme",
		Tokens: AccountTokens{
			AccountID: "purplefish",
			AppToken:  "xapp-pf",
			UserToken: "xoxp-pf",
		},
	}
	hub := NewListenerHub(st, &SlackClient{BaseURL: slackSrv.URL}, map[string]AccountTokens{"purplefish": rt.Tokens}, nil, nil, 0)

	// 1. Mapped channel + channel default harness on custom emoji triggers plugin.action.spawn.
	rawReact1, _ := json.Marshal(map[string]any{
		"event_id": "Ev1",
		"team_id":  "T123",
		"event": map[string]any{
			"type":     "reaction_added",
			"user":     "UOWNER",
			"reaction": "eyes",
			"item":     map[string]any{"type": "message", "channel": "C001", "ts": "200.1"},
		},
	})
	if ack, err := hub.ProcessEnvelope(t.Context(), rt, socketEnvelope{Type: "events_api", Payload: rawReact1}); !ack || err != nil {
		t.Fatalf("unexpected react1 result ack=%v err=%v", ack, err)
	}

	// 2. Unmapped visible channel + non-resolution reaction triggers slack.reaction_unmapped!
	rawReact2, _ := json.Marshal(map[string]any{
		"event_id": "Ev2",
		"team_id":  "T123",
		"event": map[string]any{
			"type":     "reaction_added",
			"user":     "UOWNER",
			"reaction": "robot_face",
			"item":     map[string]any{"type": "message", "channel": "C999", "ts": "300.1"},
		},
	})
	if ack, err := hub.ProcessEnvelope(t.Context(), rt, socketEnvelope{Type: "events_api", Payload: rawReact2}); !ack || err != nil {
		t.Fatalf("unexpected react2 result ack=%v err=%v", ack, err)
	}

	// 3. Owner @bot mention triggers slack.delegation with payload.conversation.
	rawDeleg, _ := json.Marshal(map[string]any{
		"event_id": "Ev3",
		"team_id":  "T123",
		"event": map[string]any{
			"type":    "app_mention",
			"user":    "UOWNER",
			"channel": "C001",
			"ts":      "400.1",
			"text":    "<@UBOT> check status",
		},
	})
	if ack, err := hub.ProcessEnvelope(t.Context(), rt, socketEnvelope{Type: "events_api", Payload: rawDeleg}); !ack || err != nil {
		t.Fatalf("unexpected deleg result ack=%v err=%v", ack, err)
	}

	evs, err := st.ListEventsAfter(0, 20)
	if err != nil || len(evs) != 3 {
		t.Fatalf("expected 3 outbox events, got %+v (%v)", evs, err)
	}
	if evs[0].Event.Type != "plugin.action.spawn" || evs[0].Event.Payload["scope"] != "plugin:slacker" {
		t.Fatalf("expected plugin.action.spawn with scope=plugin:slacker, got %+v", evs[0].Event)
	}
	if !strings.Contains(fmt.Sprint(evs[0].Event.Payload["prompt"]), ReadToolName) {
		t.Fatalf("expected MCP tool name in prompt, got %v", evs[0].Event.Payload["prompt"])
	}
	if evs[1].Event.Type != "slack.reaction_unmapped" || evs[1].Event.Payload["unmapped_reason"] != "channel_not_mapped" {
		t.Fatalf("expected slack.reaction_unmapped, got %+v", evs[1].Event)
	}
	conv2, _ := evs[1].Event.Payload["conversation"].(map[string]any)
	if conv2["unmapped"] != true || conv2["read_tool"] != ReadToolName {
		t.Fatalf("expected unmapped conversation payload, got %+v", conv2)
	}
	conv3, _ := evs[2].Event.Payload["conversation"].(map[string]any)
	if evs[2].Event.Type != "slack.delegation" || conv3["authorized_delegation"] != true || conv3["send_tool"] != SendToolName {
		t.Fatalf("expected slack.delegation with authorized_delegation=true, got %+v (%+v)", evs[2].Event, conv3)
	}
}

func TestMCPCallerACLsChannelResolutionAndAdminTools(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var sentTexts, reactions []string
	slackSrv := newTestSlackAPIServer(t, &mu, &sentTexts, &reactions)
	defer slackSrv.Close()

	st, err := Open(filepath.Join(t.TempDir(), "slacker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	if err := st.UpsertAccount(AccountMeta{
		ID:               "purplefish",
		Enabled:          true,
		AuthorizedUserID: "UOWNER",
		TeamID:           "T123",
	}); err != nil {
		t.Fatal(err)
	}
	hub := NewListenerHub(st, &SlackClient{BaseURL: slackSrv.URL}, map[string]AccountTokens{
		"purplefish": {AccountID: "purplefish", AppToken: "xapp-pf", UserToken: "xoxp-pf"},
	}, nil, nil, 0)
	srv := NewPluginServer(st, &SlackClient{BaseURL: slackSrv.URL}, hub, "1.0.0")

	// 1. tools/list returns all 13 tools.
	listResp := callMCPJSON(t, srv.Handler(), "mac-mini", "managed", "tools/list", map[string]any{})
	tools := listResp["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 13 {
		t.Fatalf("expected 13 MCP tools, got %d", len(tools))
	}

	// 1b. resolve_identities resolves cached channel IDs into readable names.
	_ = st.UpsertSlackChannel(CachedSlackChannel{Account: "purplefish", ChannelID: "C999READ", Name: "engineering", ChannelType: "channel"})
	resResp := callMCPJSON(t, srv.Handler(), "assistant", "admin", "tools/call", map[string]any{
		"name":      "resolve_identities",
		"arguments": map[string]any{"account": "purplefish", "channel_ids": []string{"C999READ"}},
	})
	if resResp["result"].(map[string]any)["isError"] == true {
		t.Fatalf("resolve_identities failed: %+v", resResp)
	}
	resText := resResp["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(resText, "#engineering") {
		t.Fatalf("expected resolved channel #engineering, got %s", resText)
	}

	// 2. Non-admin caller cannot run set_channel_mapping.
	deniedAdmin := callMCPJSON(t, srv.Handler(), "mac-mini", "managed", "tools/call", map[string]any{
		"name":      "set_channel_mapping",
		"arguments": map[string]any{"channel": "#agent-alert"},
	})
	if deniedAdmin["result"].(map[string]any)["isError"] != true {
		t.Fatalf("expected non-admin denied on set_channel_mapping, got %+v", deniedAdmin)
	}

	// 3. Admin creates mapping for #agent-alert allowing only laptop (not mac-mini).
	setResp := callMCPJSON(t, srv.Handler(), "assistant", "admin", "tools/call", map[string]any{
		"name": "set_channel_mapping",
		"arguments": map[string]any{
			"channel":         "#agent-alert",
			"devices":         []string{"laptop"},
			"harness":         "claude",
			"repo_path":       "~/workspace/fleet",
			"allowed_devices": []string{"laptop"},
		},
	})
	if setResp["result"].(map[string]any)["isError"] == true {
		t.Fatalf("expected admin set_channel_mapping success, got %+v", setResp)
	}

	// Verify plugin.action.tracked_paths emitted after mapping change.
	outbox, _ := st.ListEventsAfter(0, 10)
	if len(outbox) == 0 || outbox[len(outbox)-1].Event.Type != "plugin.action.tracked_paths" {
		t.Fatalf("expected plugin.action.tracked_paths event, got %+v", outbox)
	}

	// 4. mac-mini is denied reading #agent-alert because allowed_devices=[laptop].
	deniedRead := callMCPJSON(t, srv.Handler(), "mac-mini", "managed", "tools/call", map[string]any{
		"name":      "read_messages",
		"arguments": map[string]any{"channel": "#agent-alert"},
	})
	if deniedRead["result"].(map[string]any)["isError"] != true {
		t.Fatalf("expected mac-mini denied read_messages, got %+v", deniedRead)
	}

	// 5. laptop IS allowed to read, send, and react in #agent-alert.
	okRead := callMCPJSON(t, srv.Handler(), "laptop", "managed", "tools/call", map[string]any{
		"name":      "read_messages",
		"arguments": map[string]any{"channel": "C001"},
	})
	if okRead["result"].(map[string]any)["isError"] == true {
		t.Fatalf("expected laptop read_messages success, got %+v", okRead)
	}
	readRes := okRead["result"].(map[string]any)
	readTxt := readRes["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(readTxt, "account=purplefish") || !strings.Contains(readTxt, " | ") {
		t.Fatalf("expected concise line format in read_messages content, got %q", readTxt)
	}
	if _, hasSC := readRes["structuredContent"].(map[string]any); !hasSC {
		t.Fatalf("expected structuredContent on read_messages, got %+v", readRes)
	}
	fullRead := callMCPJSON(t, srv.Handler(), "laptop", "managed", "tools/call", map[string]any{
		"name":      "read_messages",
		"arguments": map[string]any{"channel": "C001", "detail": "full"},
	})
	fullTxt := fullRead["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.HasPrefix(fullTxt, "{") || strings.Contains(fullTxt, "\n  ") {
		t.Fatalf("expected minified JSON in full read_messages, got %q", fullTxt)
	}
	listCh := callMCPJSON(t, srv.Handler(), "laptop", "managed", "tools/call", map[string]any{
		"name":      "list_channels",
		"arguments": map[string]any{},
	})
	listChRes := listCh["result"].(map[string]any)
	listChTxt := listChRes["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(listChTxt, "mapped=1") || !strings.Contains(listChTxt, "#agent-alert (C001)") {
		t.Fatalf("expected concise list_channels text, got %q", listChTxt)
	}
	if _, hasSC := listChRes["structuredContent"].(map[string]any); !hasSC {
		t.Fatalf("expected structuredContent on list_channels, got %+v", listChRes)
	}
	okSend := callMCPJSON(t, srv.Handler(), "laptop", "managed", "tools/call", map[string]any{
		"name":      "send_message",
		"arguments": map[string]any{"channel": "#agent-alert", "text": "hello from laptop"},
	})
	if okSend["result"].(map[string]any)["isError"] == true {
		t.Fatalf("expected laptop send_message success, got %+v", okSend)
	}
	okReact := callMCPJSON(t, srv.Handler(), "laptop", "managed", "tools/call", map[string]any{
		"name":      "add_reaction",
		"arguments": map[string]any{"channel": "C001", "timestamp": "200.1", "emoji": ":white_check_mark:"},
	})
	if okReact["result"].(map[string]any)["isError"] == true {
		t.Fatalf("expected laptop add_reaction success, got %+v", okReact)
	}

	mu.Lock()
	if len(sentTexts) != 1 || sentTexts[0] != "C001:hello from laptop" {
		t.Fatalf("unexpected posted texts: %+v", sentTexts)
	}
	if len(reactions) != 1 || reactions[0] != "C001:white_check_mark" {
		t.Fatalf("unexpected reactions: %+v", reactions)
	}
	mu.Unlock()
}

func TestSSEStreamFleetWebhookAndSlackWebhookAuth(t *testing.T) {
	t.Parallel()
	st, err := Open(filepath.Join(t.TempDir(), "slacker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	_ = st.UpsertAccount(AccountMeta{ID: "purplefish", Enabled: true, AuthorizedUserID: "UOWNER", TeamID: "T123"})

	now := time.Unix(1700000100, 0).UTC()
	hub := NewListenerHub(st, nil, map[string]AccountTokens{
		"purplefish": {AccountID: "purplefish", AppToken: "xapp-pf", UserToken: "xoxp-pf", SigningSecret: "sec123"},
	}, nil, nil, 0)
	srv := NewPluginServer(st, nil, hub, "1.0.0")
	srv.nowFn = func() time.Time { return now }

	// Seed 2 events and verify SSE replays cursor=1 -> only event 2!
	ev1, _ := st.AppendEvent(events.Event{Type: "slack.message", Title: "first"})
	_, _ = st.AppendEvent(events.Event{Type: "slack.mention", Title: "second"})

	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/events/stream?cursor=%d", httpSrv.URL, ev1.Seq), nil)
	resp, err := httpSrv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()

	sc := bufio.NewScanner(resp.Body)
	var lines []string
	for sc.Scan() {
		line := sc.Text()
		if line == "" && len(lines) >= 2 {
			break
		}
		if line != "" {
			lines = append(lines, line)
		}
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "id: 2") || !strings.Contains(joined, "slack.mention") {
		t.Fatalf("expected replayed SSE frame id=2, got %q", joined)
	}
	cancel()

	// Fleet webhook upsert/close tracked contexts.
	upEv, _ := json.Marshal(events.Event{
		Type: "topic.binding.upserted",
		Payload: map[string]any{
			"topic_id": "top-1", "provider": "slack", "account": "purplefish",
			"channel_id": "C777", "channel_type": "channel", "thread_id": "10.1", "root_id": "10.1",
		},
	})
	rr := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/webhooks/fleet", bytes.NewReader(upEv)))
	if rr.Code != http.StatusOK {
		t.Fatalf("fleet webhook upserted %d", rr.Code)
	}
	tracked, _ := st.ListTrackedContexts()
	if len(tracked) != 1 || tracked[0].ChannelID != "C777" {
		t.Fatalf("expected tracked context C777, got %+v", tracked)
	}
	clsEv, _ := json.Marshal(events.Event{
		Type:    "topic.binding.closed",
		Payload: map[string]any{"topic_id": "top-1"},
	})
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/webhooks/fleet", bytes.NewReader(clsEv)))
	tracked, _ = st.ListTrackedContexts()
	if len(tracked) != 0 {
		t.Fatalf("expected tracked contexts cleared on close, got %+v", tracked)
	}

	// Slack webhook signature verification + 5-min replay check.
	challengeBody := []byte(`{"type":"url_verification","challenge":"abc123","team_id":"T123"}`)
	tsStr := fmt.Sprintf("%d", now.Unix())
	mac := hmac.New(sha256.New, []byte("sec123"))
	_, _ = mac.Write([]byte("v0:" + tsStr + ":" + string(challengeBody)))
	sig := "v0=" + hex.EncodeToString(mac.Sum(nil))

	wReq := httptest.NewRequest(http.MethodPost, "/webhooks/slack", bytes.NewReader(challengeBody))
	wReq.Header.Set("X-Slack-Request-Timestamp", tsStr)
	wReq.Header.Set("X-Slack-Signature", sig)
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, wReq)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "abc123") {
		t.Fatalf("expected signed url_verification challenge, got %d %s", rr.Code, rr.Body.String())
	}

	// Replay (>5m old) rejected.
	oldReq := httptest.NewRequest(http.MethodPost, "/webhooks/slack", bytes.NewReader(challengeBody))
	oldReq.Header.Set("X-Slack-Request-Timestamp", fmt.Sprintf("%d", now.Add(-6*time.Minute).Unix()))
	oldReq.Header.Set("X-Slack-Signature", sig)
	rr = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rr, oldReq)
	if rr.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on stale timestamp, got %d", rr.Code)
	}
}

func TestMigrateLegacyImportsDBProfilesAndBacksUpFile(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	dataDir := filepath.Join(t.TempDir(), "plugins-data", "slacker")

	legacyJSON := `{
  "accounts": {
    "purplefish": {
      "id": "purplefish",
      "enabled": true,
      "app_token": "xapp-legacy-pf",
      "user_token": "xoxp-legacy-pf",
      "authorized_user_id": "UOWN",
      "team_id": "T999",
      "team_name": "Purplefish"
    }
  },
  "channels": {
    "purplefish:C888": {
      "account": "purplefish",
      "channel_id": "C888",
      "channel_name": "ops",
      "devices": ["laptop"],
      "strategy": "least_agents",
      "policy": "auto",
      "repo_path": "~/src/app"
    }
  },
  "emojis": {
    "rocket": "claude"
  }
}`
	legacyPath := filepath.Join(stateDir, "slacker.json")
	if err := os.WriteFile(legacyPath, []byte(legacyJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	op := &fakeOPRunner{}
	inst := plugins.InstalledPlugin{
		Manifest: plugins.Manifest{
			Name: "slacker",
			Secrets: &plugins.SecretsConfig{
				Vault: "Fleet",
				Item:  "plugin-slacker",
				Fields: []plugins.SecretFieldSpec{
					{Env: "APP_TOKEN", Field: "app_token", Required: true},
					{Env: "USER_TOKEN", Field: "user_token", Required: true},
					{Env: "BOT_TOKEN", Field: "bot_token"},
				},
			},
		},
	}

	res, err := MigrateLegacy(t.Context(), stateDir, dataDir, inst, op.Run)
	if err != nil {
		t.Fatalf("MigrateLegacy error: %v", err)
	}
	if !res.Migrated || len(res.Profiles) != 1 || res.Profiles[0] != "purplefish" || res.Channels != 1 || res.Emojis != 1 {
		t.Fatalf("unexpected migration result: %+v", res)
	}
	if _, err := os.Stat(legacyPath); !os.IsNotExist(err) {
		t.Fatalf("expected original slacker.json renamed away, err=%v", err)
	}
	if _, err := os.Stat(legacyPath + ".migrated"); err != nil {
		t.Fatalf("expected slacker.json.migrated created: %v", err)
	}

	st, err := Open(filepath.Join(dataDir, "slacker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	acct, ok, _ := st.GetAccount("purplefish")
	if !ok || !acct.Enabled || acct.TeamName != "Purplefish" {
		t.Fatalf("expected migrated account in slacker.db, got ok=%v %+v", ok, acct)
	}
	ch, ok, _ := st.FindChannel("purplefish", "C888")
	if !ok || ch.RepoPath != "~/src/app" || len(ch.AllowedDevices) != 1 || ch.AllowedDevices[0] != "laptop" {
		t.Fatalf("expected migrated channel in slacker.db, got ok=%v %+v", ok, ch)
	}
	em, ok, _ := st.FindEmoji("rocket")
	if !ok || em.Harness != "claude" {
		t.Fatalf("expected migrated emoji rocket->claude, got ok=%v %+v", ok, em)
	}
}

func TestRunLifecycleCleanShutdown(t *testing.T) {
	for range 3 {
		dataDir := t.TempDir()
		t.Setenv("DATA_DIR", dataDir)
		t.Setenv("HOST", "127.0.0.1")
		t.Setenv("PORT", "0")
		t.Setenv("FLEET_SECRET_PROFILES", "")

		ctx, cancel := context.WithCancel(t.Context())
		errCh := make(chan error, 1)
		go func() {
			errCh <- Run(ctx)
		}()

		dbPath := filepath.Join(dataDir, "slacker.db")
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(dbPath); err == nil {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(25 * time.Millisecond)
		cancel()

		select {
		case err := <-errCh:
			if err != nil {
				t.Fatalf("Run returned unexpected error on shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for Run to exit after context cancellation")
		}

		st, err := Open(dbPath)
		if err != nil {
			t.Fatalf("reopen slacker.db after Run shutdown: %v", err)
		}
		runtimes, err := st.ListRuntimes()
		_ = st.Close()
		if err != nil {
			t.Fatalf("list runtimes: %v", err)
		}
		var sawStoppedListener bool
		for _, rt := range runtimes {
			if rt.Role == "listener" && !rt.Connected && rt.LastError == "" {
				sawStoppedListener = true
			}
		}
		if !sawStoppedListener {
			t.Fatalf("expected hub.Run deferred UpsertRuntime to finish before store.Close, got runtimes=%+v", runtimes)
		}
	}
}

func TestAppendEventNormalizesFleetEventV1AndWebhookEntityFallback(t *testing.T) {
	t.Parallel()
	st, err := Open(filepath.Join(t.TempDir(), "slacker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	rec, err := st.AppendEvent(events.Event{
		Type:    "slack.message",
		Source:  "slack:socket:work",
		Title:   "Hello",
		Payload: map[string]any{"account": "work", "channel_id": "C99", "thread_ts": "123.45"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Event.SchemaVersion != events.SchemaVersionV1 || rec.Event.Kind != events.EventKindConversation || rec.Event.Visibility != "private" || rec.Event.OccurredAt == "" {
		t.Fatalf("expected normalized fleet.event.v1 fields, got %+v", rec.Event)
	}
	if rec.Event.Entity == nil || rec.Event.Entity.Provider != "slack" || rec.Event.Entity.ChannelID != "C99" || rec.Event.Entity.ThreadID != "123.45" {
		t.Fatalf("expected Entity fallback from payload, got %+v", rec.Event.Entity)
	}

	ps := &PluginServer{
		store: st,
		hub:   NewListenerHub(st, nil, nil, nil, nil, 0),
	}
	body := `{"type":"topic.binding.upserted","entity":{"provider":"slack","account":"work","channel_id":"C123","thread_id":"99.1"},"payload":{"topic_id":"top-ent"}}`
	req := httptest.NewRequest(http.MethodPost, "/webhooks/fleet", strings.NewReader(body))
	w := httptest.NewRecorder()
	ps.handleFleetWebhook(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 on handleFleetWebhook, got %d (%s)", w.Code, w.Body.String())
	}
	tcs, err := st.ListTrackedContexts()
	if err != nil || len(tcs) != 1 || tcs[0].ChannelID != "C123" || tcs[0].ThreadTS != "99.1" || tcs[0].TopicID != "top-ent" {
		t.Fatalf("expected tracked context populated from ev.Entity, got %+v err=%v", tcs, err)
	}
}
