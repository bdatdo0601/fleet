package slackerplugin

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestSQLiteMigrationAndIdentityCachePersistence(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "slacker.db")

	// Simulate an older slacker.db created before accounts.team_url existed.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.Exec(`
		CREATE TABLE accounts (
			id TEXT PRIMARY KEY,
			enabled INTEGER NOT NULL DEFAULT 1,
			authorized_user_id TEXT NOT NULL DEFAULT '',
			authorized_user TEXT NOT NULL DEFAULT '',
			bot_user_id TEXT NOT NULL DEFAULT '',
			bot_user TEXT NOT NULL DEFAULT '',
			team_id TEXT NOT NULL DEFAULT '',
			team_name TEXT NOT NULL DEFAULT '',
			allow_unmapped_send INTEGER NOT NULL DEFAULT 0,
			allow_self_events INTEGER NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL
		);
		INSERT INTO accounts(id, enabled, authorized_user_id, team_id, team_name, updated_at)
		VALUES('work', 1, 'UOWN', 'T123', 'Acme', '2026-01-01T00:00:00Z');
	`); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	_ = rawDB.Close()

	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open migrated slacker.db: %v", err)
	}
	acct, ok, err := st.GetAccount("work")
	if err != nil || !ok || acct.TeamID != "T123" {
		t.Fatalf("expected migrated account, got ok=%v acct=%+v err=%v", ok, acct, err)
	}
	acct.TeamURL = "https://acme.slack.com/"
	if err := st.UpsertAccount(acct); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertSlackUser(CachedSlackUser{
		Account:     "work",
		UserID:      "U111",
		Username:    "alice",
		DisplayName: "Alice",
		RealName:    "Alice Smith",
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertSlackChannel(CachedSlackChannel{
		Account:     "work",
		ChannelID:   "D222",
		Name:        "Alice",
		ChannelType: "im",
		IsPrivate:   true,
		DMUserID:    "U111",
	}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()

	st2, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st2.Close() }()

	acct2, ok, err := st2.GetAccount("work")
	if err != nil || !ok || acct2.TeamURL != "https://acme.slack.com" {
		t.Fatalf("expected persisted normalized TeamURL, got ok=%v %+v (%v)", ok, acct2, err)
	}
	uByID, ok, err := st2.GetSlackUser("work", "U111")
	if err != nil || !ok || uByID.PreferredName() != "Alice" {
		t.Fatalf("expected cached user by ID, got ok=%v %+v (%v)", ok, uByID, err)
	}
	uByName, ok, err := st2.FindSlackUserByName("work", "@alice")
	if err != nil || !ok || uByName.UserID != "U111" {
		t.Fatalf("expected cached user by @alice, got ok=%v %+v (%v)", ok, uByName, err)
	}
	chByID, ok, err := st2.GetSlackChannel("work", "D222")
	if err != nil || !ok || chByID.Name != "Alice" {
		t.Fatalf("expected cached DM channel, got ok=%v %+v (%v)", ok, chByID, err)
	}
	chByName, ok, err := st2.FindSlackChannelByName("work", "alice")
	if err != nil || !ok || chByName.ChannelID != "D222" {
		t.Fatalf("expected cached DM channel by name, got ok=%v %+v (%v)", ok, chByName, err)
	}
	dmByUser, ok, err := st2.FindDMChannelByUserID("work", "U111")
	if err != nil || !ok || dmByUser.ChannelID != "D222" {
		t.Fatalf("expected DM channel by user ID, got ok=%v %+v (%v)", ok, dmByUser, err)
	}
}

func TestSlackLinkParsingAndGeneration(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  string
		want SlackRef
	}{
		{
			name: "archives channel url",
			raw:  "https://acme.slack.com/archives/C001",
			want: SlackRef{WorkspaceHost: "acme.slack.com", ChannelID: "C001"},
		},
		{
			name: "archives message permalink",
			raw:  "https://acme.slack.com/archives/C001/p1700000123456789",
			want: SlackRef{WorkspaceHost: "acme.slack.com", ChannelID: "C001", MessageTS: "1700000123.456789"},
		},
		{
			name: "archives thread reply permalink",
			raw:  "https://acme.slack.com/archives/C001/p1700000123456789?thread_ts=1700000000.000100&cid=C001",
			want: SlackRef{WorkspaceHost: "acme.slack.com", ChannelID: "C001", MessageTS: "1700000123.456789", ThreadTS: "1700000000.000100"},
		},
		{
			name: "wrapped angle link",
			raw:  "<https://acme.slack.com/archives/C001|agent-alert>",
			want: SlackRef{WorkspaceHost: "acme.slack.com", ChannelID: "C001"},
		},
		{
			name: "app client thread url",
			raw:  "https://app.slack.com/client/T123/C001/thread/C001-1700000000.000100",
			want: SlackRef{WorkspaceHost: "app.slack.com", TeamID: "T123", ChannelID: "C001", ThreadTS: "1700000000.000100"},
		},
		{
			name: "mrkdwn channel mention",
			raw:  "<#C001|agent-alert>",
			want: SlackRef{ChannelID: "C001", ChannelName: "agent-alert"},
		},
		{
			name: "dm user mention",
			raw:  "@alice",
			want: SlackRef{UserMention: "alice"},
		},
		{
			name: "hash channel name",
			raw:  "#agent-alert",
			want: SlackRef{ChannelName: "agent-alert"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseSlackRef(tc.raw)
			if got.WorkspaceHost != tc.want.WorkspaceHost ||
				got.TeamID != tc.want.TeamID ||
				got.ChannelID != tc.want.ChannelID ||
				got.ChannelName != tc.want.ChannelName ||
				got.UserMention != tc.want.UserMention ||
				got.MessageTS != tc.want.MessageTS ||
				got.ThreadTS != tc.want.ThreadTS {
				t.Fatalf("ParseSlackRef(%q) = %+v, want %+v", tc.raw, got, tc.want)
			}
		})
	}

	meta := AccountMeta{TeamID: "T123", TeamURL: "https://acme.slack.com/"}
	if u := ChannelURL(meta, "C001"); u != "https://acme.slack.com/archives/C001" {
		t.Fatalf("ChannelURL with TeamURL = %q", u)
	}
	if u := MessagePermalink(meta, "C001", "1700000123.456789", "1700000000.000100"); u != "https://acme.slack.com/archives/C001/p1700000123456789?thread_ts=1700000000.000100&cid=C001" {
		t.Fatalf("MessagePermalink thread = %q", u)
	}
	fallbackMeta := AccountMeta{TeamID: "T123"}
	if u := ChannelURL(fallbackMeta, "C001"); u != "https://app.slack.com/client/T123/C001" {
		t.Fatalf("ChannelURL fallback = %q", u)
	}
	if u := ChannelURL(AccountMeta{}, "C001"); u != "" {
		t.Fatalf("expected empty ChannelURL without team info, got %q", u)
	}
}

func TestIdentityCacheAvoidsRepeatSlackAPICalls(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	counts := map[string]int{}
	slackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		counts[r.URL.Path]++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/users.conversations"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"channels": []map[string]any{
					{"id": "C100", "name": "agent-alert", "is_private": false},
					{"id": "C200", "name": "general-chat", "is_private": false},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/conversations.info"):
			ch := r.URL.Query().Get("channel")
			name := "agent-alert"
			if ch == "C200" {
				name = "general-chat"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"channel": map[string]any{"id": ch, "name": name},
			})
		case strings.HasPrefix(r.URL.Path, "/conversations.history"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"messages": []map[string]any{
					{"type": "message", "user": "UOTHER", "text": "Ping <@UOWNER> in <#C200>", "ts": "200.1"},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/users.info"):
			uid := r.URL.Query().Get("user")
			disp := "Alice"
			uname := "alice"
			if uid == "UOWNER" {
				disp = "Owner"
				uname = "owner"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":   true,
				"user": map[string]any{"id": uid, "name": uname, "profile": map[string]any{"display_name": disp}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer slackSrv.Close()

	st, err := Open(filepath.Join(t.TempDir(), "slacker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	if err := st.UpsertAccount(AccountMeta{
		ID:               "work",
		Enabled:          true,
		AuthorizedUserID: "UOWNER",
		AuthorizedUser:   "Owner",
		TeamID:           "T123",
		TeamURL:          "https://acme.slack.com",
	}); err != nil {
		t.Fatal(err)
	}
	tokens := map[string]AccountTokens{
		"work": {AccountID: "work", AppToken: "xapp-1", UserToken: "xoxp-1"},
	}
	client := &SlackClient{BaseURL: slackSrv.URL}
	hub := NewListenerHub(st, client, tokens, nil, nil, 0)
	srv := NewPluginServer(st, client, hub, "1.0.0")

	// First read resolves #agent-alert via users.conversations and populates slack_channels/slack_users.
	r1 := callMCPJSON(t, srv.Handler(), "assistant", "admin", "tools/call", map[string]any{
		"name":      "read_messages",
		"arguments": map[string]any{"account": "work", "channel": "#agent-alert"},
	})
	if r1["result"].(map[string]any)["isError"] == true {
		t.Fatalf("first read_messages failed: %+v", r1)
	}
	// Second read by channel name should hit SQLite cache for channel, user, and mentioned channel.
	r2 := callMCPJSON(t, srv.Handler(), "assistant", "admin", "tools/call", map[string]any{
		"name":      "read_messages",
		"arguments": map[string]any{"account": "work", "channel": "#agent-alert"},
	})
	if r2["result"].(map[string]any)["isError"] == true {
		t.Fatalf("second read_messages failed: %+v", r2)
	}

	// Process two Socket Mode events for the same user & channel.
	rt := AccountRuntime{
		ID:               "work",
		Enabled:          true,
		AuthorizedUserID: "UOWNER",
		AuthorizedUser:   "Owner",
		TeamID:           "T123",
		TeamURL:          "https://acme.slack.com",
		Tokens:           tokens["work"],
	}
	for i, evID := range []string{"EvCache1", "EvCache2"} {
		raw, _ := json.Marshal(map[string]any{
			"event_id": evID,
			"team_id":  "T123",
			"event": map[string]any{
				"type":    "message",
				"user":    "UOTHER",
				"channel": "C100",
				"ts":      "300." + string(rune('1'+i)),
				"text":    "Hi <@UOWNER> check <#C200> and <#C300>",
			},
		})
		if ack, pErr := hub.ProcessEnvelope(t.Context(), rt, socketEnvelope{Type: "events_api", Payload: raw}); !ack || pErr != nil {
			t.Fatalf("ProcessEnvelope %s failed: ack=%v err=%v", evID, ack, pErr)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	if counts["/users.conversations"] != 1 {
		t.Fatalf("expected /users.conversations called once, got %d (%+v)", counts["/users.conversations"], counts)
	}
	if counts["/users.info"] != 2 {
		t.Fatalf("expected /users.info called once per unique user (2 total) across reads+events, got %d (%+v)", counts["/users.info"], counts)
	}
	if counts["/conversations.info"] != 1 {
		t.Fatalf("expected /conversations.info called once (for uncached C300; C100/C200 bulk-cached), got %d (%+v)", counts["/conversations.info"], counts)
	}
}

func TestEnrichedSocketEventsAndMCPLinkInputs(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var postedThreads []string
	var addedReactions []string
	slackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/users.conversations"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"channels": []map[string]any{
					{"id": "C100", "name": "agent-alert", "is_private": false},
					{"id": "C200", "name": "general-chat", "is_private": false},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/conversations.info"):
			ch := r.URL.Query().Get("channel")
			name := "agent-alert"
			if ch == "C200" {
				name = "general-chat"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"channel": map[string]any{"id": ch, "name": name},
			})
		case strings.HasPrefix(r.URL.Path, "/conversations.replies"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"messages": []map[string]any{
					{
						"type":      "message",
						"user":      "UOTHER",
						"text":      "Check <#C200> with <@UOWNER>",
						"ts":        "1700000000.000100",
						"thread_ts": "1700000000.000100",
						"reactions": []map[string]any{{"name": "eyes", "count": 1, "users": []string{"UOTHER"}}},
					},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/conversations.history"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"messages": []map[string]any{
					{"type": "message", "user": "UOTHER", "text": "Hello in channel", "ts": "1700000000.000100"},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/search.messages"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"messages": map[string]any{
					"matches": []map[string]any{
						{
							"channel": map[string]any{"id": "C200", "name": "general-chat"},
							"user":    "UOTHER",
							"ts":      "1700000005.000200",
							"text":    "Found <@UOWNER> in <#C100>",
						},
					},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/users.info"):
			uid := r.URL.Query().Get("user")
			disp := "Alice"
			uname := "alice"
			if uid == "UOWNER" {
				disp = "Owner"
				uname = "owner"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":   true,
				"user": map[string]any{"id": uid, "name": uname, "profile": map[string]any{"display_name": disp}},
			})
		case strings.HasPrefix(r.URL.Path, "/chat.postMessage"):
			var body struct {
				Channel  string `json:"channel"`
				Text     string `json:"text"`
				ThreadTS string `json:"thread_ts"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			postedThreads = append(postedThreads, body.Channel+"|"+body.ThreadTS+"|"+body.Text)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"channel": body.Channel,
				"ts":      "1700000123.999999",
				"message": map[string]any{"thread_ts": body.ThreadTS},
			})
		case strings.HasPrefix(r.URL.Path, "/chat.getPermalink"):
			ch := r.URL.Query().Get("channel")
			ts := r.URL.Query().Get("message_ts")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":        true,
				"permalink": "https://acme.slack.com/archives/" + ch + "/p" + strings.ReplaceAll(ts, ".", ""),
			})
		case strings.HasPrefix(r.URL.Path, "/reactions.add"):
			var body struct {
				Channel   string `json:"channel"`
				Timestamp string `json:"timestamp"`
				Name      string `json:"name"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			addedReactions = append(addedReactions, body.Channel+"|"+body.Timestamp+"|"+body.Name)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer slackSrv.Close()

	st, err := Open(filepath.Join(t.TempDir(), "slacker.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	if err := st.UpsertAccount(AccountMeta{
		ID:               "work",
		Enabled:          true,
		AuthorizedUserID: "UOWNER",
		AuthorizedUser:   "Owner",
		BotUserID:        "UBOT",
		BotUser:          "Fleet Assistant",
		TeamID:           "T123",
		TeamName:         "Acme",
		TeamURL:          "https://acme.slack.com",
	}); err != nil {
		t.Fatal(err)
	}
	tokens := map[string]AccountTokens{
		"work": {AccountID: "work", AppToken: "xapp-1", UserToken: "xoxp-1"},
	}
	client := &SlackClient{BaseURL: slackSrv.URL}
	hub := NewListenerHub(st, client, tokens, nil, nil, 0)
	srv := NewPluginServer(st, client, hub, "1.0.0")

	rt := AccountRuntime{
		ID:               "work",
		Enabled:          true,
		AuthorizedUserID: "UOWNER",
		AuthorizedUser:   "Owner",
		BotUserID:        "UBOT",
		BotUser:          "Fleet Assistant",
		TeamID:           "T123",
		TeamName:         "Acme",
		TeamURL:          "https://acme.slack.com",
		Tokens:           tokens["work"],
	}

	// 1. Incoming DM passively teaches D900 <-> Alice (@alice) without im:read.
	rawDM, _ := json.Marshal(map[string]any{
		"event_id": "EvDM1",
		"team_id":  "T123",
		"event": map[string]any{
			"type":         "message",
			"user":         "UOTHER",
			"channel":      "D900",
			"channel_type": "im",
			"ts":           "1700000010.000100",
			"text":         "Hey <@UOWNER>, look at <#C100>",
		},
	})
	if ack, pErr := hub.ProcessEnvelope(t.Context(), rt, socketEnvelope{Type: "events_api", Payload: rawDM}); !ack || pErr != nil {
		t.Fatalf("ProcessEnvelope DM failed: ack=%v err=%v", ack, pErr)
	}
	evs, err := st.ListEventsAfter(0, 20)
	if err != nil || len(evs) != 1 {
		t.Fatalf("expected 1 DM event, got %+v (%v)", evs, err)
	}
	dmEv := evs[0].Event
	if dmEv.Actor != "Alice" {
		t.Fatalf("expected Actor=Alice, got %q", dmEv.Actor)
	}
	if !strings.Contains(dmEv.Title, "Alice") || !strings.Contains(dmEv.Summary, "@Owner") || !strings.Contains(dmEv.Summary, "#agent-alert") {
		t.Fatalf("expected enriched DM title/summary, got title=%q summary=%q", dmEv.Title, dmEv.Summary)
	}
	if dmEv.URL != "https://acme.slack.com/archives/D900/p1700000010000100" {
		t.Fatalf("expected DM permalink URL, got %q", dmEv.URL)
	}
	if dmEv.Payload["user_name"] != "Alice" || dmEv.Payload["channel_name"] != "Alice" {
		t.Fatalf("expected user_name and channel_name in payload, got %+v", dmEv.Payload)
	}

	// 2. Map #agent-alert using its Slack channel URL!
	mapRes := callMCPJSON(t, srv.Handler(), "assistant", "admin", "tools/call", map[string]any{
		"name": "set_channel_mapping",
		"arguments": map[string]any{
			"channel": "https://acme.slack.com/archives/C100",
			"devices": []string{"laptop"},
			"harness": "claude",
		},
	})
	if mapRes["result"].(map[string]any)["isError"] == true {
		t.Fatalf("set_channel_mapping by URL failed: %+v", mapRes)
	}
	mapTxt := mapRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	var mapSC map[string]any
	if err := json.Unmarshal([]byte(mapTxt), &mapSC); err != nil {
		t.Fatalf("decode set_channel_mapping text: %v (%s)", err, mapTxt)
	}
	chObj := mapSC["channel"].(map[string]any)
	if chObj["channel_id"] != "C100" || chObj["channel_name"] != "agent-alert" || chObj["channel_url"] != "https://acme.slack.com/archives/C100" {
		t.Fatalf("unexpected mapped channel from URL: %+v", chObj)
	}

	// 3. read_messages using a Slack thread URL (auto-resolves account, channel, thread_ts, mentions, links).
	readRes := callMCPJSON(t, srv.Handler(), "laptop", "managed", "tools/call", map[string]any{
		"name": "read_messages",
		"arguments": map[string]any{
			"channel": "https://acme.slack.com/archives/C100/p1700000123456789?thread_ts=1700000000.000100&cid=C100",
		},
	})
	if readRes["result"].(map[string]any)["isError"] == true {
		t.Fatalf("read_messages by thread URL failed: %+v", readRes)
	}
	readSC := readRes["result"].(map[string]any)["structuredContent"].(map[string]any)
	if readSC["account"] != "work" || readSC["thread_ts"] != "1700000000.000100" || readSC["channel_url"] != "https://acme.slack.com/archives/C100" {
		t.Fatalf("unexpected read_messages structuredContent: %+v", readSC)
	}
	msg0 := readSC["messages"].([]any)[0].(map[string]any)
	if msg0["author_name"] != "Alice" || msg0["text"] != "Check #general-chat with @Owner" {
		t.Fatalf("expected resolved author & mentions, got %+v", msg0)
	}
	readTxt := readRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(readTxt, "https://acme.slack.com/archives/C100") {
		t.Fatalf("expected link in concise read_messages output, got %q", readTxt)
	}

	// 4. send_message using a Slack thread URL replies into that thread and returns link + channel_name.
	sendRes := callMCPJSON(t, srv.Handler(), "laptop", "managed", "tools/call", map[string]any{
		"name": "send_message",
		"arguments": map[string]any{
			"channel": "https://acme.slack.com/archives/C100/p1700000123456789?thread_ts=1700000000.000100",
			"text":    "On it",
		},
	})
	if sendRes["result"].(map[string]any)["isError"] == true {
		t.Fatalf("send_message by thread URL failed: %+v", sendRes)
	}
	sendTxt := sendRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	var sendSC map[string]any
	if err := json.Unmarshal([]byte(sendTxt), &sendSC); err != nil {
		t.Fatalf("decode send_message text: %v (%s)", err, sendTxt)
	}
	if sendSC["channel_name"] != "agent-alert" || sendSC["channel_url"] != "https://acme.slack.com/archives/C100" || sendSC["permalink"] == "" {
		t.Fatalf("expected channel_name/channel_url/permalink in send_message result, got %+v", sendSC)
	}

	// 5. add_reaction using a Slack message permalink URL without explicit timestamp.
	reactRes := callMCPJSON(t, srv.Handler(), "laptop", "managed", "tools/call", map[string]any{
		"name": "add_reaction",
		"arguments": map[string]any{
			"channel": "https://acme.slack.com/archives/C100/p1700000123456789",
			"emoji":   "white_check_mark",
		},
	})
	if reactRes["result"].(map[string]any)["isError"] == true {
		t.Fatalf("add_reaction by URL failed: %+v", reactRes)
	}

	// 6. read_messages by @alice DM name works using the passively cached DM channel!
	dmRead := callMCPJSON(t, srv.Handler(), "assistant", "admin", "tools/call", map[string]any{
		"name":      "read_messages",
		"arguments": map[string]any{"account": "work", "channel": "@alice"},
	})
	if dmRead["result"].(map[string]any)["isError"] == true {
		t.Fatalf("read_messages by @alice DM failed: %+v", dmRead)
	}
	dmTxt := dmRead["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(dmTxt, "channel=@Alice (D900)") {
		t.Fatalf("expected @Alice DM header in concise output, got %q", dmTxt)
	}

	// 7. read_messages in search mode includes channel name, resolved mentions, and permalink.
	searchRes := callMCPJSON(t, srv.Handler(), "assistant", "admin", "tools/call", map[string]any{
		"name":      "read_messages",
		"arguments": map[string]any{"account": "work", "query": "Found"},
	})
	if searchRes["result"].(map[string]any)["isError"] == true {
		t.Fatalf("search read_messages failed: %+v", searchRes)
	}
	searchTxt := searchRes["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(searchTxt, "#general-chat") || !strings.Contains(searchTxt, "Found @Owner in #agent-alert") || !strings.Contains(searchTxt, "https://acme.slack.com/archives/C200/p1700000005000200") {
		t.Fatalf("expected enriched search concise output, got %q", searchTxt)
	}

	// 8. list_channels includes channel_url in both structuredContent and concise text.
	listCh := callMCPJSON(t, srv.Handler(), "laptop", "managed", "tools/call", map[string]any{
		"name":      "list_channels",
		"arguments": map[string]any{},
	})
	listTxt := listCh["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(listTxt, "https://acme.slack.com/archives/C100") {
		t.Fatalf("expected channel_url in list_channels concise output, got %q", listTxt)
	}

	// 9. Socket Mode channel message, reaction_added (unmapped & resolution), and message_deleted emit enriched fields.
	rawMsg, _ := json.Marshal(map[string]any{
		"event_id": "EvChan1",
		"team_id":  "T123",
		"event": map[string]any{
			"type":    "message",
			"user":    "UOTHER",
			"channel": "C100",
			"ts":      "1700000020.000100",
			"text":    "Deploying <@UOWNER> fix in <#C200>",
		},
	})
	if ack, pErr := hub.ProcessEnvelope(t.Context(), rt, socketEnvelope{Type: "events_api", Payload: rawMsg}); !ack || pErr != nil {
		t.Fatalf("ProcessEnvelope message failed: ack=%v err=%v", ack, pErr)
	}
	rawUnmapped, _ := json.Marshal(map[string]any{
		"event_id": "EvUnmap1",
		"team_id":  "T123",
		"event": map[string]any{
			"type":     "reaction_added",
			"user":     "UOWNER",
			"reaction": "rocket",
			"item":     map[string]any{"type": "message", "channel": "C200", "ts": "1700000030.000100"},
		},
	})
	if ack, pErr := hub.ProcessEnvelope(t.Context(), rt, socketEnvelope{Type: "events_api", Payload: rawUnmapped}); !ack || pErr != nil {
		t.Fatalf("ProcessEnvelope unmapped reaction failed: ack=%v err=%v", ack, pErr)
	}
	rawDeleted, _ := json.Marshal(map[string]any{
		"event_id": "EvDel1",
		"team_id":  "T123",
		"event": map[string]any{
			"type":       "message",
			"subtype":    "message_deleted",
			"channel":    "C100",
			"deleted_ts": "1700000020.000100",
			"previous_message": map[string]any{
				"user": "UOTHER",
				"ts":   "1700000020.000100",
				"text": "Old <@UOWNER> msg",
			},
		},
	})
	if ack, pErr := hub.ProcessEnvelope(t.Context(), rt, socketEnvelope{Type: "events_api", Payload: rawDeleted}); !ack || pErr != nil {
		t.Fatalf("ProcessEnvelope deleted failed: ack=%v err=%v", ack, pErr)
	}
	moreEvs, err := st.ListEventsAfter(evs[len(evs)-1].Seq, 20)
	if err != nil || len(moreEvs) < 3 {
		t.Fatalf("expected >=3 new events, got %d (%v)", len(moreEvs), err)
	}
	var sawMsg, sawUnmap, sawDel bool
	for _, rec := range moreEvs {
		e := rec.Event
		switch e.Type {
		case "slack.mention":
			sawMsg = true
			if e.Actor != "Alice" || !strings.Contains(e.Title, "Alice") || !strings.Contains(e.Title, "#agent-alert") ||
				!strings.Contains(e.Summary, "@Owner") || !strings.Contains(e.Summary, "#general-chat") ||
				e.URL != "https://acme.slack.com/archives/C100/p1700000020000100" {
				t.Fatalf("unexpected enriched slack.mention: %+v", e)
			}
			if len(e.Links) != 1 || e.Links[0].Provider != "slack" || e.Links[0].AppURLs["default"] != "slack://channel?team=T123&id=C100&message=1700000020.000100" {
				t.Fatalf("expected slack.mention links with app_urls, got %+v", e.Links)
			}
		case "slack.reaction_unmapped":
			sawUnmap = true
			if e.Actor != "Owner" || !strings.Contains(e.Title, "#general-chat") || e.URL != "https://acme.slack.com/archives/C200/p1700000030000100" {
				t.Fatalf("unexpected enriched slack.reaction_unmapped: %+v", e)
			}
			if len(e.Links) != 1 || e.Links[0].AppURLs["default"] != "slack://channel?team=T123&id=C200&message=1700000030.000100" {
				t.Fatalf("expected slack.reaction_unmapped links with app_urls, got %+v", e.Links)
			}
		case "slack.message_deleted":
			sawDel = true
			if e.Actor != "Alice" || !strings.Contains(e.Title, "#agent-alert") || !strings.Contains(e.Summary, "@Owner") || e.URL != "https://acme.slack.com/archives/C100/p1700000020000100" {
				t.Fatalf("unexpected enriched slack.message_deleted: %+v", e)
			}
			if len(e.Links) != 1 || e.Links[0].URL != "https://acme.slack.com/archives/C100/p1700000020000100" {
				t.Fatalf("expected slack.message_deleted links, got %+v", e.Links)
			}
		}
	}
	if !sawMsg || !sawUnmap || !sawDel {
		t.Fatalf("missing expected enriched events: msg=%v unmap=%v del=%v", sawMsg, sawUnmap, sawDel)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(postedThreads) != 1 || postedThreads[0] != "C100|1700000000.000100|On it" {
		t.Fatalf("unexpected postedThreads: %+v", postedThreads)
	}
	if len(addedReactions) != 1 || addedReactions[0] != "C100|1700000123.456789|white_check_mark" {
		t.Fatalf("unexpected addedReactions: %+v", addedReactions)
	}
}

func TestSlackAppURLAndSpawnLinks(t *testing.T) {
	t.Parallel()
	meta := AccountMeta{TeamID: "T123", TeamURL: "https://acme.slack.com"}
	if got := SlackAppURL(meta, "C456", "1700000001.123456"); got != "slack://channel?team=T123&id=C456&message=1700000001.123456" {
		t.Fatalf("unexpected SlackAppURL: %q", got)
	}
	if got := SlackAppURL(AccountMeta{}, "C456", ""); got != "" {
		t.Fatalf("expected empty SlackAppURL without TeamID, got %q", got)
	}
	links := BuildSlackEventLinks(meta, "C456", "#eng", "1700000001.123456", "", "")
	if len(links) != 1 || links[0].Label != "Slack #eng" || links[0].URL != "https://acme.slack.com/archives/C456/p1700000001123456" || links[0].AppURLs["default"] == "" {
		t.Fatalf("unexpected BuildSlackEventLinks: %+v", links)
	}
}
