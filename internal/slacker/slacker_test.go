package slacker

import (
	"bufio"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/events"
)

type mockSlackServer struct {
	srv         *httptest.Server
	mu          sync.Mutex
	wsConns     []net.Conn
	acks        []string
	ackCh       chan string
	historyErr  bool
	messages    map[string]SlackMessage // key channel:ts
	threadReply map[string][]SlackMessage
}

func newMockSlackServer(t *testing.T) *mockSlackServer {
	t.Helper()
	ms := &mockSlackServer{
		ackCh:       make(chan string, 32),
		messages:    map[string]SlackMessage{},
		threadReply: map[string][]SlackMessage{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/auth.test", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true,"user_id":"UADMIN","user":"alice","team_id":"T1","team":"Acme"}`)
	})
	mux.HandleFunc("/apps.connections.open", func(w http.ResponseWriter, _ *http.Request) {
		wsURL := "ws" + strings.TrimPrefix(ms.srv.URL, "http") + "/ws"
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": wsURL})
	})
	mux.HandleFunc("/conversations.history", func(w http.ResponseWriter, r *http.Request) {
		ms.mu.Lock()
		fail := ms.historyErr
		ch := r.URL.Query().Get("channel")
		ts := r.URL.Query().Get("latest")
		m, ok := ms.messages[ch+":"+ts]
		ms.mu.Unlock()
		if fail {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "ratelimited"})
			return
		}
		msgs := []SlackMessage{}
		if ok {
			msgs = append(msgs, m)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": msgs})
	})
	mux.HandleFunc("/conversations.replies", func(w http.ResponseWriter, r *http.Request) {
		ch := r.URL.Query().Get("channel")
		ts := r.URL.Query().Get("ts")
		ms.mu.Lock()
		list := ms.threadReply[ch+":"+ts]
		ms.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": list})
	})
	mux.HandleFunc("/chat.getPermalink", func(w http.ResponseWriter, r *http.Request) {
		ch := r.URL.Query().Get("channel")
		ts := r.URL.Query().Get("message_ts")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "permalink": "https://slack.test/archives/" + ch + "/p" + strings.ReplaceAll(ts, ".", "")})
	})
	mux.HandleFunc("/conversations.info", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "channel": map[string]string{"name": "dev-channel"}})
	})
	mux.HandleFunc("/users.info", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "user": map[string]any{"name": "alice", "profile": map[string]string{"display_name": "Alice"}}})
	})
	mux.HandleFunc("/ws", ms.handleWS)

	ms.srv = httptest.NewServer(mux)
	t.Cleanup(func() {
		ms.mu.Lock()
		for _, c := range ms.wsConns {
			_ = c.Close()
		}
		ms.mu.Unlock()
		ms.srv.Close()
	})
	return ms
}

func (ms *mockSlackServer) handleWS(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("Sec-WebSocket-Key")
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", 500)
		return
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		return
	}
	accept := wsAcceptHash(key)
	_, _ = fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", accept)
	_ = writeServerTextFrame(conn, `{"type":"hello"}`)

	ms.mu.Lock()
	ms.wsConns = append(ms.wsConns, conn)
	ms.mu.Unlock()

	go func() {
		br := brw.Reader
		for {
			msg, err := readClientFrame(br)
			if err != nil {
				return
			}
			var ack struct {
				EnvelopeID string `json:"envelope_id"`
			}
			if json.Unmarshal(msg, &ack) == nil && ack.EnvelopeID != "" {
				ms.mu.Lock()
				ms.acks = append(ms.acks, ack.EnvelopeID)
				ms.mu.Unlock()
				ms.ackCh <- ack.EnvelopeID
			}
		}
	}()
}

func (ms *mockSlackServer) sendEnvelope(t *testing.T, env any) {
	t.Helper()
	b, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ms.mu.Lock()
		var c net.Conn
		if len(ms.wsConns) > 0 {
			c = ms.wsConns[len(ms.wsConns)-1]
		}
		ms.mu.Unlock()
		if c != nil {
			if err := writeServerTextFrame(c, string(b)); err == nil {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("timed out waiting for websocket client connection")
}

func writeServerTextFrame(conn net.Conn, text string) error {
	payload := []byte(text)
	var hdr [10]byte
	hdr[0] = 0x81
	n := len(payload)
	hdrLen := 2
	switch {
	case n < 126:
		hdr[1] = byte(n)
	case n <= 65535:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hdrLen = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hdrLen = 10
	}
	if _, err := conn.Write(hdr[:hdrLen]); err != nil {
		return err
	}
	_, err := conn.Write(payload)
	return err
}

func readClientFrame(br *bufio.Reader) ([]byte, error) {
	var b2 [2]byte
	if _, err := io.ReadFull(br, b2[:]); err != nil {
		return nil, err
	}
	masked := (b2[1] & 0x80) != 0
	length := uint64(b2[1] & 0x7f)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(br, mask[:]); err != nil {
			return nil, err
		}
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(br, payload); err != nil {
		return nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return payload, nil
}

func reactionEnvelope(envID, eventID, userID, reaction, chID, ts string) map[string]any {
	return map[string]any{
		"envelope_id": envID,
		"type":        "events_api",
		"payload": map[string]any{
			"event_id": eventID,
			"event": map[string]any{
				"type":     "reaction_added",
				"user":     userID,
				"reaction": reaction,
				"item": map[string]any{
					"type":    "message",
					"channel": chID,
					"ts":      ts,
				},
			},
		},
	}
}

func TestListenerPersistBeforeAckThreadRepliesAuthAndDedupe(t *testing.T) {
	tmp := t.TempDir()
	store, err := Open(filepath.Join(tmp, "slacker.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ms := newMockSlackServer(t)
	ms.messages["C1:1700.1"] = SlackMessage{Type: "message", User: "U1", Text: "Top-level task\nwith two lines", TS: "1700.1"}
	ms.threadReply["C1:1700.2"] = []SlackMessage{
		{Type: "message", User: "U1", Text: "Parent context message", TS: "1700.0", ThreadTS: "1700.0"},
		{Type: "message", User: "U2", Text: "Specific reply task", TS: "1700.2", ThreadTS: "1700.0"},
	}

	cfg := Config{
		Enabled:          true,
		AppToken:         "xapp-test-1234567890",
		UserToken:        "xoxp-test-1234567890",
		AuthorizedUserID: "UADMIN",
		Channels: map[string]ChannelMapping{
			"C1": {ChannelID: "C1", ChannelName: "fleet", Device: "laptop", RepoPath: "/tmp/repo"},
		},
		Emojis: DefaultEmojis(),
	}
	cfgPath := filepath.Join(tmp, "slacker.json")
	if err := SaveConfig(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	var (
		mu       sync.Mutex
		spawnErr error
		spawnSt  = http.StatusOK
		seenReqs []SpawnRequest
		seenMsgs = map[string]bool{}
	)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- RunListener(ctx, ListenerOpts{
			StateDir:   tmp,
			ConfigPath: cfgPath,
			Store:      store,
			Slack:      &SlackClient{BaseURL: ms.srv.URL},
			SpawnFn: func(_ context.Context, req SpawnRequest) (int, error) {
				mu.Lock()
				defer mu.Unlock()
				if spawnErr != nil || spawnSt >= 500 {
					return spawnSt, spawnErr
				}
				seenReqs = append(seenReqs, req)
				if seenMsgs[req.MessageKey] {
					return http.StatusConflict, errors.New("duplicate message_key")
				}
				seenMsgs[req.MessageKey] = true
				return http.StatusAccepted, nil
			},
			Stderr:      io.Discard,
			BackoffBase: 50 * time.Millisecond,
		})
	}()

	// 1. Unauthorized user is ignored (ACKed as non-actionable, 0 spawns).
	ms.sendEnvelope(t, reactionEnvelope("env-unauth", "EvUnauth", "UOTHER", "claude", "C1", "1700.1"))
	select {
	case id := <-ms.ackCh:
		if id != "env-unauth" {
			t.Fatalf("unexpected ack %s", id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for ack on ignored user")
	}
	mu.Lock()
	nReqs := len(seenReqs)
	mu.Unlock()
	if nReqs != 0 {
		t.Fatalf("unauthorized user triggered spawn: %d", nReqs)
	}

	// 2. Transient Slack API error must NOT ACK.
	ms.mu.Lock()
	ms.historyErr = true
	ms.mu.Unlock()
	ms.sendEnvelope(t, reactionEnvelope("env-fail", "EvFail", "UADMIN", "claude", "C1", "1700.1"))
	select {
	case id := <-ms.ackCh:
		t.Fatalf("must NOT ACK when FetchMessage fails, got ack %s", id)
	case <-time.After(250 * time.Millisecond):
	}
	ms.mu.Lock()
	ms.historyErr = false
	ms.mu.Unlock()

	// 3. Transient SpawnFn 503/transport failure must NOT ACK.
	mu.Lock()
	spawnSt = http.StatusServiceUnavailable
	spawnErr = errors.New("agents queue unavailable")
	mu.Unlock()
	ms.sendEnvelope(t, reactionEnvelope("env-spawn-503", "Ev503", "UADMIN", "claude", "C1", "1700.1"))
	select {
	case id := <-ms.ackCh:
		t.Fatalf("must NOT ACK on 5xx SpawnFn failure, got ack %s", id)
	case <-time.After(250 * time.Millisecond):
	}
	mu.Lock()
	spawnSt = http.StatusAccepted
	spawnErr = nil
	mu.Unlock()

	// 4. Valid top-level reaction -> SpawnRequest submitted BEFORE ACK.
	ms.sendEnvelope(t, reactionEnvelope("env-1", "Ev1", "UADMIN", "claude", "C1", "1700.1"))
	select {
	case id := <-ms.ackCh:
		if id != "env-1" {
			t.Fatalf("expected ack env-1, got %s", id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for env-1 ack")
	}

	// 5. 409 Conflict (message-level duplicate / butter-finger) -> still ACKed cleanly.
	ms.sendEnvelope(t, reactionEnvelope("env-dup", "Ev1Dup", "UADMIN", "agy", "C1", "1700.1"))
	select {
	case id := <-ms.ackCh:
		if id != "env-dup" {
			t.Fatalf("expected ack env-dup on 409 conflict, got %s", id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for env-dup ack")
	}

	// 6. Thread reply reaction -> conversations.replies resolves exact reply + thread parent.
	ms.sendEnvelope(t, reactionEnvelope("env-2", "Ev2", "UADMIN", "agy", "C1", "1700.2"))
	select {
	case id := <-ms.ackCh:
		if id != "env-2" {
			t.Fatalf("expected env-2 ack, got %s", id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for env-2 ack")
	}

	mu.Lock()
	reqs := append([]SpawnRequest(nil), seenReqs...)
	mu.Unlock()
	if len(reqs) != 3 {
		t.Fatalf("expected 3 SpawnRequests, got %+v", reqs)
	}
	if reqs[0].Source != "slack" || reqs[0].DedupeKey != "Ev1" || reqs[0].MessageKey != "slack:default:C1:1700.1" ||
		reqs[0].Name != "slack-c1-1700-1" || reqs[0].Policy != DefaultSpawnPolicy || reqs[0].Meta["channel_id"] != "C1" || !strings.Contains(reqs[0].Prompt, "Top-level task\nwith two lines") {
		t.Fatalf("unexpected top-level SpawnRequest: %+v", reqs[0])
	}
	if reqs[2].Harness != "agy" || reqs[2].Policy != DefaultSpawnPolicy || reqs[2].Meta["thread_ts"] != "1700.0" ||
		!strings.Contains(reqs[2].Prompt, "Parent context message") || !strings.Contains(reqs[2].Prompt, "Specific reply task") {
		t.Fatalf("unexpected thread SpawnRequest: %+v", reqs[2])
	}

	cancel()
	<-doneCh
}

func TestMultiAccountListenerAndReadWriteAPI(t *testing.T) {
	tmp := t.TempDir()
	store, err := Open(filepath.Join(tmp, "slacker.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	var (
		mu       sync.Mutex
		wsConns  = map[string]net.Conn{}
		ackCh    = make(chan string, 16)
		postedCh = make(chan string, 8)
		reqs     []SpawnRequest
		srv      *httptest.Server
	)
	upgradeWS := func(acct string, w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			return
		}
		conn, _, hErr := hj.Hijack()
		if hErr != nil {
			return
		}
		key := r.Header.Get("Sec-WebSocket-Key")
		resp := "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " +
			wsAcceptHash(key) + "\r\n\r\n"
		_, _ = conn.Write([]byte(resp))
		mu.Lock()
		wsConns[acct] = conn
		mu.Unlock()
		_ = writeServerTextFrame(conn, `{"type":"hello"}`)

		go func() {
			defer func() { _ = conn.Close() }()
			br := bufio.NewReader(conn)
			for {
				payload, rErr := readClientFrame(br)
				if rErr != nil {
					return
				}
				var ack struct {
					EnvelopeID string `json:"envelope_id"`
				}
				if json.Unmarshal(payload, &ack) == nil && ack.EnvelopeID != "" {
					ackCh <- acct + ":" + ack.EnvelopeID
				}
			}
		}()
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/apps.connections.open", func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		acct := "personal"
		if strings.Contains(tok, "work") {
			acct = "work"
		}
		wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws/" + acct
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "url": wsURL})
	})
	mux.HandleFunc("/ws/personal", func(w http.ResponseWriter, r *http.Request) { upgradeWS("personal", w, r) })
	mux.HandleFunc("/ws/work", func(w http.ResponseWriter, r *http.Request) { upgradeWS("work", w, r) })
	mux.HandleFunc("/conversations.history", func(w http.ResponseWriter, r *http.Request) {
		ch := r.URL.Query().Get("channel")
		ts := r.URL.Query().Get("latest")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":       true,
			"messages": []SlackMessage{{TS: cmp.Or(ts, "10.1"), User: "U1", Text: "Message in " + ch}},
		})
	})
	mux.HandleFunc("/conversations.replies", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"messages": []SlackMessage{
				{TS: r.URL.Query().Get("ts"), User: "U1", Text: "Parent thread"},
				{TS: r.URL.Query().Get("ts") + ".1", ThreadTS: r.URL.Query().Get("ts"), User: "U2", Text: "Reply detail"},
			},
		})
	})
	mux.HandleFunc("/search.messages", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"messages": map[string]any{
				"matches": []map[string]any{
					{"ts": "99.1", "user": "U9", "username": "alice", "text": "Matched " + r.URL.Query().Get("query"), "permalink": "https://slack.test/99", "channel": map[string]string{"id": "CW", "name": "work-eng"}},
				},
			},
		})
	})
	mux.HandleFunc("/users.conversations", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"channels": []map[string]any{
				{"id": "CW", "name": "work-eng", "is_channel": true, "is_member": true},
			},
		})
	})
	mux.HandleFunc("/chat.postMessage", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		postedCh <- fmt.Sprintf("%s|%v|%v|%v", r.Header.Get("Authorization"), body["channel"], body["thread_ts"], body["text"])
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "channel": body["channel"], "ts": "1234.56"})
	})
	mux.HandleFunc("/chat.getPermalink", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "permalink": "https://slack.test/p"})
	})
	mux.HandleFunc("/conversations.info", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "channel": map[string]string{"name": r.URL.Query().Get("channel")}})
	})
	mux.HandleFunc("/users.info", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "user": map[string]any{"name": "user"}})
	})

	srv = httptest.NewServer(mux)
	t.Cleanup(func() {
		mu.Lock()
		for _, c := range wsConns {
			_ = c.Close()
		}
		mu.Unlock()
		srv.Close()
	})

	cfgPath := filepath.Join(tmp, "slacker.json")
	cfg := Config{
		Accounts: map[string]AccountConfig{
			"personal": {ID: "personal", Enabled: true, AppToken: "xapp-pers", UserToken: "xoxp-pers", AuthorizedUserID: "UPERS"},
			"work":     {ID: "work", Enabled: true, AppToken: "xapp-work", UserToken: "xoxp-work", BotToken: "xoxb-work", AuthorizedUserID: "UWORK"},
		},
		Channels: map[string]ChannelMapping{
			ChannelKey("personal", "CPERS"): {Account: "personal", ChannelID: "CPERS", Device: "laptop", RepoPath: "/tmp/pers"},
			ChannelKey("work", "CWORK"):     {Account: "work", ChannelID: "CWORK", Device: "office", RepoPath: "/tmp/work"},
		},
		Emojis: DefaultEmojis(),
	}
	if err := SaveConfig(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	sc := &SlackClient{BaseURL: srv.URL}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- RunListener(ctx, ListenerOpts{
			StateDir:   tmp,
			ConfigPath: cfgPath,
			Store:      store,
			Slack:      sc,
			SpawnFn: func(_ context.Context, req SpawnRequest) (int, error) {
				mu.Lock()
				reqs = append(reqs, req)
				mu.Unlock()
				return http.StatusAccepted, nil
			},
			BackoffBase: 50 * time.Millisecond,
		})
	}()
	var stopOnce sync.Once
	stopListener := func() {
		stopOnce.Do(func() {
			cancel()
			<-done
		})
	}
	t.Cleanup(stopListener)

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		ready := wsConns["personal"] != nil && wsConns["work"] != nil
		mu.Unlock()
		if ready {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	persConn, workConn := wsConns["personal"], wsConns["work"]
	mu.Unlock()
	if persConn == nil || workConn == nil {
		t.Fatalf("expected both personal and work WebSocket connections, got personal=%v work=%v", persConn != nil, workConn != nil)
	}

	envBad, _ := json.Marshal(reactionEnvelope("e-bad", "EvBadAcct", "UWORK", "claude", "CPERS", "10.0"))
	_ = writeServerTextFrame(persConn, string(envBad))
	envP, _ := json.Marshal(reactionEnvelope("e-p", "EvPers", "UPERS", "claude", "CPERS", "10.1"))
	_ = writeServerTextFrame(persConn, string(envP))
	envW, _ := json.Marshal(reactionEnvelope("e-w", "EvWork", "UWORK", "codex", "CWORK", "20.2"))
	_ = writeServerTextFrame(workConn, string(envW))

	for range 3 {
		select {
		case <-ackCh:
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for acks")
		}
	}

	mu.Lock()
	gotReqs := append([]SpawnRequest(nil), reqs...)
	mu.Unlock()
	if len(gotReqs) != 2 {
		t.Fatalf("expected 2 SpawnRequests across both accounts, got %+v", gotReqs)
	}
	byDedupe := map[string]SpawnRequest{}
	for _, r := range gotReqs {
		byDedupe[r.DedupeKey] = r
	}
	if byDedupe["personal:EvPers"].Meta["account"] != "personal" || byDedupe["personal:EvPers"].Name != "slack-personal-cpers-10-1" {
		t.Fatalf("unexpected personal request: %+v", byDedupe["personal:EvPers"])
	}
	if byDedupe["work:EvWork"].Meta["account"] != "work" || byDedupe["work:EvWork"].Name != "slack-work-cwork-20-2" || byDedupe["work:EvWork"].Harness != "codex" {
		t.Fatalf("unexpected work request: %+v", byDedupe["work:EvWork"])
	}

	histRes, err := sc.ReadMessages(context.Background(), "xoxp-work", ReadMessagesOpts{ChannelID: "CWORK", Limit: 5})
	if err != nil || histRes.Mode != "history" || len(histRes.Messages) != 1 {
		t.Fatalf("ReadMessages history failed: %+v err=%v", histRes, err)
	}
	threadRes, err := sc.ReadMessages(context.Background(), "xoxp-work", ReadMessagesOpts{ChannelID: "CWORK", ThreadTS: "55.0"})
	if err != nil || threadRes.Mode != "thread" || len(threadRes.Messages) != 2 {
		t.Fatalf("ReadMessages thread failed: %+v err=%v", threadRes, err)
	}
	searchRes, err := sc.ReadMessages(context.Background(), "xoxp-work", ReadMessagesOpts{Query: "incident"})
	if err != nil || searchRes.Mode != "search" || len(searchRes.Messages) != 1 || searchRes.Messages[0].ChannelID != "CW" {
		t.Fatalf("ReadMessages search failed: %+v err=%v", searchRes, err)
	}
	chs, err := sc.ListUserChannels(context.Background(), "xoxp-work", 10)
	if err != nil || len(chs) != 1 || chs[0].ID != "CW" {
		t.Fatalf("ListUserChannels failed: %+v err=%v", chs, err)
	}
	posted, err := sc.PostMessage(context.Background(), "xoxb-work", "CWORK", "investigation update", "55.0")
	if err != nil || posted.TS != "1234.56" {
		t.Fatalf("PostMessage failed: %+v err=%v", posted, err)
	}
	if got := <-postedCh; !strings.Contains(got, "Bearer xoxb-work|CWORK|55.0|investigation update") {
		t.Fatalf("unexpected post payload: %s", got)
	}
	stopListener()
}

func TestSlackerChannelConfigValidationAndImmutability(t *testing.T) {
	active := map[string]bool{"lighthouse": true, "laptop": true}
	routing := agents.RoutingConfig{
		Devices:        map[string]agents.DeviceWorkspace{"lighthouse": {WorkspaceDir: "~/workspace"}},
		DefaultDevices: []string{"lighthouse", "laptop"},
	}

	// Relative repo_path rejected when laptop lacks workspace_dir.
	if _, err := ApplyUpdate(Config{}, ConfigUpdate{
		Channels: map[string]ChannelMapping{
			"C1": {ChannelID: "C1", RepoPath: "fleet"},
		},
	}, active, routing); err == nil {
		t.Fatal("expected error when laptop lacks workspace_dir")
	}

	// Immutability on validation error: prev Accounts, Channels, and Emojis remain unchanged.
	prev := Config{
		Accounts: map[string]AccountConfig{
			"default": {ID: "default", Enabled: true, AppToken: "xapp-1", UserToken: "xoxp-1", AuthorizedUserID: "U1"},
		},
		Channels: map[string]ChannelMapping{
			"C1": {Account: "default", ChannelID: "C1", Devices: []string{"lighthouse"}, Device: "lighthouse", RepoPath: "fleet"},
		},
		Emojis: map[string]string{"claude": "claude"},
	}
	_, err := ApplyUpdate(prev, ConfigUpdate{
		DeleteAccount: "default",
		Channels:      map[string]ChannelMapping{"C2": {ChannelID: "C2", Device: "lighthouse", RepoPath: "/tmp"}},
		Emojis:        map[string]string{"bad": "not-a-harness"},
	}, active, routing)
	if err == nil {
		t.Fatal("expected invalid emoji mapping error")
	}
	if _, ok := prev.Accounts["default"]; !ok || len(prev.Channels) != 1 || prev.Emojis["claude"] != "claude" {
		t.Fatalf("prev mutated on ApplyUpdate error: %+v", prev)
	}

	// Valid channel update preserves per-channel policy and strategy overrides.
	cfg, err := ApplyUpdate(prev, ConfigUpdate{
		Channels: map[string]ChannelMapping{
			"C1": {ChannelID: "C1", Device: "lighthouse", RepoPath: "fleet"},
			"C2": {ChannelID: "C2", Devices: []string{"lighthouse", "laptop"}, RepoPath: "/tmp/r2", Policy: "safe", Strategy: "round_robin", UseTmux: true},
		},
	}, active, routing)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Channels["C2"].Policy != "safe" || cfg.Channels["C2"].Strategy != agents.StrategyRoundRobin || !cfg.Channels["C2"].UseTmux {
		t.Fatalf("unexpected channel overrides: %+v", cfg.Channels["C2"])
	}
}

func TestEffectiveChannelPolicyAndReactionOverride(t *testing.T) {
	cases := []struct {
		name   string
		policy string
		want   string
	}{
		{name: "empty defaults to auto", policy: "", want: DefaultSpawnPolicy},
		{name: "whitespace defaults to auto", policy: "  ", want: DefaultSpawnPolicy},
		{name: "explicit auto preserved", policy: "auto", want: "auto"},
		{name: "explicit bypass preserved", policy: "bypass", want: "bypass"},
		{name: "explicit safe preserved", policy: "safe", want: "safe"},
	}
	for _, tc := range cases {
		if got := EffectiveChannelPolicy(ChannelMapping{Policy: tc.policy}); got != tc.want {
			t.Fatalf("%s: EffectiveChannelPolicy(%q) = %q, want %q", tc.name, tc.policy, got, tc.want)
		}
	}

	ms := newMockSlackServer(t)
	ms.messages["CDEF:100.1"] = SlackMessage{Type: "message", User: "U1", Text: "Default bypass task", TS: "100.1"}
	ms.messages["CSAFE:100.2"] = SlackMessage{Type: "message", User: "U1", Text: "Safe override task", TS: "100.2"}
	ms.messages["CAUTO:100.3"] = SlackMessage{Type: "message", User: "U1", Text: "Auto override task", TS: "100.3"}

	acct := AccountConfig{ID: DefaultAccountID, UserToken: "xoxp-test", AuthorizedUserID: "UADMIN"}
	cfg := Config{
		Channels: map[string]ChannelMapping{
			"CDEF":  {ChannelID: "CDEF", Device: "laptop", RepoPath: "/tmp/def"},
			"CSAFE": {ChannelID: "CSAFE", Device: "laptop", RepoPath: "/tmp/safe", Policy: "safe"},
			"CAUTO": {ChannelID: "CAUTO", Device: "laptop", RepoPath: "/tmp/auto", Policy: "auto"},
		},
		Emojis: DefaultEmojis(),
	}
	sc := &SlackClient{BaseURL: ms.srv.URL}

	var got []SpawnRequest
	spawnFn := func(_ context.Context, req SpawnRequest) (int, error) {
		got = append(got, req)
		return http.StatusAccepted, nil
	}
	for _, tc := range []struct {
		evID string
		ch   string
		ts   string
		want string
	}{
		{evID: "EvDef", ch: "CDEF", ts: "100.1", want: "auto"},
		{evID: "EvSafe", ch: "CSAFE", ts: "100.2", want: "safe"},
		{evID: "EvAuto", ch: "CAUTO", ts: "100.3", want: "auto"},
	} {
		raw, _ := json.Marshal(reactionEnvelope("env-"+tc.evID, tc.evID, "UADMIN", "agy", tc.ch, tc.ts)["payload"])
		ack, err := handleAccountEnvelope(t.Context(), acct, cfg, socketEnvelope{
			EnvelopeID: "env-" + tc.evID,
			Type:       "events_api",
			Payload:    raw,
		}, sc, spawnFn, nil)
		if !ack || err != nil {
			t.Fatalf("%s: handleAccountEnvelope failed: ack=%v err=%v", tc.ch, ack, err)
		}
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 spawn requests, got %d", len(got))
	}
	if got[0].Policy != "auto" || got[1].Policy != "safe" || got[2].Policy != "auto" {
		t.Fatalf("unexpected policies from handleReactionSpawn: got=%q, %q, %q", got[0].Policy, got[1].Policy, got[2].Policy)
	}
}

func TestFormatTaskPrompt(t *testing.T) {
	top := FormatTaskPrompt(
		DefaultAccountID,
		ReactionEvent{Reaction: "claude", ChannelID: "C1", MessageTS: "1700.1"},
		FetchedMessage{
			ChannelName: "eng",
			AuthorName:  "Alice",
			Permalink:   "https://slack.test/archives/C1/p17001",
			Message:     SlackMessage{Text: "  Please check why the build is failing  ", TS: "1700.1"},
		},
		ChannelMapping{ChannelID: "C1", RepoPath: "~/workspace/fleet"},
	)
	if !strings.HasPrefix(top, "Please check why the build is failing\n\n---\n") {
		t.Fatalf("expected top-level prompt to lead directly with trimmed ask, got:\n%s", top)
	}
	for _, unwanted := range []string{":claude:", "Repository:", "account `default`", "thread `"} {
		if strings.Contains(top, unwanted) {
			t.Fatalf("unexpected boilerplate %q in prompt:\n%s", unwanted, top)
		}
	}
	for _, want := range []string{
		"Slack request from Alice in #eng (`C1`, ts `1700.1`).",
		"Link: https://slack.test/archives/C1/p17001",
		"Use `fleet_slack_read`",
		"`fleet_slack_send`",
	} {
		if !strings.Contains(top, want) {
			t.Fatalf("missing %q in prompt:\n%s", want, top)
		}
	}

	reply := FormatTaskPrompt(
		"work",
		ReactionEvent{Reaction: "agy", ChannelID: "C2", MessageTS: "1700.2"},
		FetchedMessage{
			AuthorName: "Bob",
			Message:    SlackMessage{Text: "Look at this regression", TS: "1700.2", ThreadTS: "1700.0"},
			Parent:     &SlackMessage{Text: "Deploy failed on staging", TS: "1700.0"},
		},
		ChannelMapping{ChannelID: "C2"},
	)
	if !strings.HasPrefix(reply, "Look at this regression\n\nThread parent:\nDeploy failed on staging\n\n---\n") {
		t.Fatalf("unexpected thread prompt layout:\n%s", reply)
	}
	if !strings.Contains(reply, "Slack request from Bob in channel `C2` (ts `1700.2`, thread `1700.0`, account `work`).") {
		t.Fatalf("unexpected thread footer:\n%s", reply)
	}

	empty := FormatTaskPrompt(
		DefaultAccountID,
		ReactionEvent{Reaction: "codex", ChannelID: "C3", MessageTS: "1700.3"},
		FetchedMessage{},
		ChannelMapping{ChannelID: "C3"},
	)
	if !strings.HasPrefix(empty, "Inspect this Slack message and handle the request.\n") {
		t.Fatalf("unexpected empty message fallback:\n%s", empty)
	}
}

func TestReadMessagesThreadOldestLatestAndStoreRuntime(t *testing.T) {
	var gotOldest, gotLatest string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/conversations.replies":
			gotOldest = r.URL.Query().Get("oldest")
			gotLatest = r.URL.Query().Get("latest")
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": []SlackMessage{{TS: "100.1", User: "U1", Text: "hi"}}})
		case "/conversations.info":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "channel": map[string]string{"name": "eng"}})
		case "/users.info":
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "user": map[string]any{"name": "u"}})
		}
	}))
	t.Cleanup(srv.Close)

	sc := &SlackClient{BaseURL: srv.URL}
	if _, err := sc.ReadMessages(context.Background(), "xoxp-1", ReadMessagesOpts{
		ChannelID: "C1", ThreadTS: "100.0", Oldest: "100.0", Latest: "100.5",
	}); err != nil {
		t.Fatal(err)
	}
	if gotOldest != "100.0" || gotLatest != "100.5" {
		t.Fatalf("expected oldest/latest passed to conversations.replies, got oldest=%q latest=%q", gotOldest, gotLatest)
	}

	store, err := Open(filepath.Join(t.TempDir(), "slacker.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertRuntime("listener:default", 42, true, "1700.1", ""); err != nil {
		t.Fatal(err)
	}
	rts, err := store.ListRuntimes()
	if err != nil || len(rts) != 1 || !rts[0].Connected || rts[0].Role != "listener:default" {
		t.Fatalf("unexpected runtimes: %+v err=%v", rts, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ListRuntimes(); err == nil {
		t.Fatal("expected error rather than panic on post-Close ListRuntimes")
	}
}

func TestSlackSocketModeEventForwardingAndManifest(t *testing.T) {
	acct := AccountConfig{
		ID:               "work",
		AuthorizedUserID: "UADMIN",
		TeamID:           "T1",
		TeamName:         "Acme",
	}
	cfg := Config{
		Channels: map[string]ChannelMapping{
			"work:CMAPPED": {Account: "work", ChannelID: "CMAPPED", ChannelName: "eng-ops"},
		},
	}

	var published []events.Event
	pubFn := func(_ context.Context, ev events.Event) (int, error) {
		published = append(published, ev)
		return 200, nil
	}

	makeEnv := func(evID string, ev map[string]any) socketEnvelope {
		raw, _ := json.Marshal(map[string]any{"event_id": evID, "event": ev})
		return socketEnvelope{EnvelopeID: "env-" + evID, Type: "events_api", Payload: raw}
	}

	// 1. DM -> slack.dm (warn)
	ack, err := handleAccountEnvelope(t.Context(), acct, cfg, makeEnv("e1", map[string]any{
		"type": "message", "channel": "D1", "channel_type": "im", "user": "UALICE", "text": "Can you check PR #9?", "ts": "100.1",
	}), nil, nil, pubFn)
	if err != nil || !ack {
		t.Fatalf("DM envelope failed: ack=%v err=%v", ack, err)
	}

	// 2. Mention of authorized user in unmapped channel -> slack.mention (warn)
	_, _ = handleAccountEnvelope(t.Context(), acct, cfg, makeEnv("e2", map[string]any{
		"type": "message", "channel": "COTHER", "channel_type": "channel", "user": "UBOB", "text": "Hey <@UADMIN> review needed", "ts": "100.2", "thread_ts": "100.0",
	}), nil, nil, pubFn)

	// 3. Message in mapped channel -> slack.message (info)
	_, _ = handleAccountEnvelope(t.Context(), acct, cfg, makeEnv("e3", map[string]any{
		"type": "message", "channel": "CMAPPED", "channel_type": "channel", "user": "UCAROL", "text": "Deploy starting", "ts": "100.3",
	}), nil, nil, pubFn)

	// 4. Ignored: unmentioned in unmapped channel, self-message, bot message, subtype=message_changed
	_, _ = handleAccountEnvelope(t.Context(), acct, cfg, makeEnv("e4", map[string]any{
		"type": "message", "channel": "COTHER", "channel_type": "channel", "user": "UBOB", "text": "random chatter", "ts": "100.4",
	}), nil, nil, pubFn)
	_, _ = handleAccountEnvelope(t.Context(), acct, cfg, makeEnv("e5", map[string]any{
		"type": "message", "channel": "D1", "channel_type": "im", "user": "UADMIN", "text": "my own note", "ts": "100.5",
	}), nil, nil, pubFn)
	_, _ = handleAccountEnvelope(t.Context(), acct, cfg, makeEnv("e6", map[string]any{
		"type": "message", "channel": "D1", "channel_type": "im", "user": "UBOT", "bot_id": "B1", "text": "bot msg", "ts": "100.6",
	}), nil, nil, pubFn)
	_, _ = handleAccountEnvelope(t.Context(), acct, cfg, makeEnv("e7", map[string]any{
		"type": "message", "subtype": "message_changed", "channel": "CMAPPED", "user": "UCAROL", "text": "edited", "ts": "100.7",
	}), nil, nil, pubFn)

	if len(published) != 3 {
		t.Fatalf("expected 3 published events, got %d: %+v", len(published), published)
	}
	if published[0].Type != "slack.dm" || published[0].Severity != "warn" || published[0].Source != "slack:socket:work" || published[0].DedupeKey != "slack-sm:work:e1" {
		t.Fatalf("unexpected DM event: %+v", published[0])
	}
	if published[1].Type != "slack.mention" || published[1].Severity != "warn" || published[1].Subject != "slack:work:COTHER:100.0" {
		t.Fatalf("unexpected mention event: %+v", published[1])
	}
	if published[2].Type != "slack.message" || published[2].Severity != "info" || published[2].Title != "Slack message in eng-ops (work)" {
		t.Fatalf("unexpected mapped channel event: %+v", published[2])
	}

	// 5. Transport 5xx error returns shouldACK=false so Slack retries.
	failPub := func(_ context.Context, _ events.Event) (int, error) {
		return 503, errors.New("hub unavailable")
	}
	ackFail, fErr := handleAccountEnvelope(t.Context(), acct, cfg, makeEnv("e8", map[string]any{
		"type": "app_mention", "channel": "COTHER", "user": "UBOB", "text": "ping", "ts": "100.8",
	}), nil, nil, failPub)
	if ackFail || fErr == nil {
		t.Fatalf("expected shouldACK=false on 503, got ack=%v err=%v", ackFail, fErr)
	}

	// 6. When AllowSelfEvents=true, self-DMs and self-messages in mapped channels emit slack.self,
	// while unmentioned self-chatter in unmapped channels stays ignored.
	selfAcct := acct
	selfAcct.AllowSelfEvents = true
	var selfPub []events.Event
	selfPubFn := func(_ context.Context, ev events.Event) (int, error) {
		selfPub = append(selfPub, ev)
		return 200, nil
	}
	_, _ = handleAccountEnvelope(t.Context(), selfAcct, cfg, makeEnv("s1", map[string]any{
		"type": "message", "channel": "DSELF", "channel_type": "im", "user": "UADMIN", "text": "note to self: check staging", "ts": "200.1",
	}), nil, nil, selfPubFn)
	_, _ = handleAccountEnvelope(t.Context(), selfAcct, cfg, makeEnv("s2", map[string]any{
		"type": "message", "channel": "CMAPPED", "channel_type": "channel", "user": "UADMIN", "text": "shipping PR now", "ts": "200.2",
	}), nil, nil, selfPubFn)
	_, _ = handleAccountEnvelope(t.Context(), selfAcct, cfg, makeEnv("s3", map[string]any{
		"type": "message", "channel": "COTHER", "channel_type": "channel", "user": "UADMIN", "text": "random unmapped chatter", "ts": "200.3",
	}), nil, nil, selfPubFn)
	if len(selfPub) != 2 {
		t.Fatalf("expected 2 self events (DM + mapped channel), got %d: %+v", len(selfPub), selfPub)
	}
	if selfPub[0].Type != "slack.self" || selfPub[0].Severity != "info" || selfPub[0].Payload["self"] != true {
		t.Fatalf("unexpected self DM event: %+v", selfPub[0])
	}
	if selfPub[1].Type != "slack.self" || selfPub[1].Title != "Slack self-message in eng-ops (work)" {
		t.Fatalf("unexpected self mapped-channel event: %+v", selfPub[1])
	}

	// 7. Manifest includes bot_user, bot_events, bot scopes, and message.* user events.
	yamlOut := ManifestYAML()
	jsonOut := ManifestJSON()
	for _, item := range []string{"bot_user", "bot_events", "app_mention", "app_mentions:read", "chat:write", "reaction_added", "message.im", "message.mpim", "message.channels", "message.groups"} {
		if !strings.Contains(yamlOut, item) || !strings.Contains(jsonOut, item) {
			t.Fatalf("expected manifests to include %q", item)
		}
	}
}

func TestListenerNonBlockingAndSingleflightRetryCoalescing(t *testing.T) {
	tmp := t.TempDir()
	store, err := Open(filepath.Join(tmp, "slacker.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ms := newMockSlackServer(t)
	ms.messages["C1:1700.1"] = SlackMessage{Type: "message", User: "U1", Text: "Slow task", TS: "1700.1"}
	ms.messages["C1:1700.2"] = SlackMessage{Type: "message", User: "U1", Text: "Fast second task", TS: "1700.2"}

	cfg := Config{
		Enabled:          true,
		AppToken:         "xapp-test-1234567890",
		UserToken:        "xoxp-test-1234567890",
		AuthorizedUserID: "UADMIN",
		Channels: map[string]ChannelMapping{
			"C1": {ChannelID: "C1", ChannelName: "fleet", Device: "laptop", RepoPath: "/tmp/repo"},
		},
		Emojis: DefaultEmojis(),
	}
	cfgPath := filepath.Join(tmp, "slacker.json")
	if err := SaveConfig(cfgPath, cfg); err != nil {
		t.Fatal(err)
	}

	var (
		mu          sync.Mutex
		spawnCalls  = map[string]int{}
		slowStarted = make(chan struct{})
		releaseSlow = make(chan struct{})
	)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- RunListener(ctx, ListenerOpts{
			StateDir:   tmp,
			ConfigPath: cfgPath,
			Store:      store,
			Slack:      &SlackClient{BaseURL: ms.srv.URL},
			SpawnFn: func(_ context.Context, req SpawnRequest) (int, error) {
				mu.Lock()
				spawnCalls[req.DedupeKey]++
				mu.Unlock()
				if req.DedupeKey == "EvSlow" {
					close(slowStarted)
					<-releaseSlow
				}
				return http.StatusAccepted, nil
			},
			Stderr:      io.Discard,
			BackoffBase: 50 * time.Millisecond,
		})
	}()

	// 1. Send slow event and wait until SpawnFn is in flight.
	ms.sendEnvelope(t, reactionEnvelope("env-slow-1", "EvSlow", "UADMIN", "codex", "C1", "1700.1"))
	select {
	case <-slowStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for slow SpawnFn to start")
	}

	// 2. While EvSlow is still blocked, a DIFFERENT event (EvFast) must still run and ACK immediately.
	ms.sendEnvelope(t, reactionEnvelope("env-fast", "EvFast", "UADMIN", "claude", "C1", "1700.2"))
	select {
	case id := <-ms.ackCh:
		if id != "env-fast" {
			t.Fatalf("expected env-fast ack while EvSlow blocked, got %s", id)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for env-fast ack (socket loop blocked!)")
	}

	// 3. While EvSlow is still in flight, Slack retries the SAME event_id with a new envelope_id.
	ms.sendEnvelope(t, reactionEnvelope("env-slow-retry", "EvSlow", "UADMIN", "codex", "C1", "1700.1"))
	time.Sleep(50 * time.Millisecond)

	// Unblock EvSlow and expect both env-slow-1 and env-slow-retry to ACK.
	close(releaseSlow)
	acks := map[string]bool{}
	for range 2 {
		select {
		case id := <-ms.ackCh:
			acks[id] = true
		case <-time.After(3 * time.Second):
			t.Fatal("timeout waiting for EvSlow acks")
		}
	}
	if !acks["env-slow-1"] || !acks["env-slow-retry"] {
		t.Fatalf("expected both env-slow-1 and env-slow-retry acked, got %+v", acks)
	}

	// 4. Post-completion retry of EvSlow with a third envelope_id ACKs immediately without calling SpawnFn again.
	ms.sendEnvelope(t, reactionEnvelope("env-slow-after", "EvSlow", "UADMIN", "codex", "C1", "1700.1"))
	select {
	case id := <-ms.ackCh:
		if id != "env-slow-after" {
			t.Fatalf("expected env-slow-after ack, got %s", id)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for post-completion retry ack")
	}

	mu.Lock()
	slowCount := spawnCalls["EvSlow"]
	fastCount := spawnCalls["EvFast"]
	mu.Unlock()
	if slowCount != 1 || fastCount != 1 {
		t.Fatalf("expected SpawnFn called once per event_id, got %+v", spawnCalls)
	}

	rts, err := store.ListRuntimes()
	if err != nil {
		t.Fatal(err)
	}
	for _, rt := range rts {
		if rt.LastError != "" {
			t.Fatalf("expected empty last_error, got %+v", rt)
		}
	}

	cancel()
	<-doneCh
}

func TestSlackSocketDropsExternalConnectTeam(t *testing.T) {
	acct := AccountConfig{ID: "work", TeamID: "TMAIN", AuthorizedUserID: "UADMIN"}
	cfg := Config{
		Channels: map[string]ChannelMapping{
			"work:C1": {ChannelID: "C1", Device: "laptop", RepoPath: "/tmp/repo"},
		},
	}

	var extPayload eventsAPIPayload
	extPayload.EventID = "EvExt1"
	extPayload.TeamID = "TEXTERNAL"
	extPayload.Event.Type = "message"
	extPayload.Event.User = "UEXT"
	extPayload.Event.Team = "TEXTERNAL"
	extPayload.Event.Channel = "C1"
	extPayload.Event.Text = "hello from external workspace"
	extPayload.Event.TS = "100.1"
	if _, ok := buildSlackSocketEvent(acct, cfg, extPayload); ok {
		t.Fatalf("expected buildSlackSocketEvent to drop event from external Slack Connect team")
	}

	rawExt, _ := json.Marshal(map[string]any{
		"event_id": "EvExtReact",
		"team_id":  "TMAIN",
		"event": map[string]any{
			"type":      "reaction_added",
			"user":      "UADMIN",
			"user_team": "TEXTERNAL",
			"reaction":  "claude",
			"item":      map[string]any{"type": "message", "channel": "C1", "ts": "100.1"},
		},
	})
	spawned := false
	ack, err := handleAccountEnvelope(t.Context(), acct, cfg, socketEnvelope{
		EnvelopeID: "env-ext-1",
		Type:       "events_api",
		Payload:    rawExt,
	}, &SlackClient{}, func(context.Context, SpawnRequest) (int, error) {
		spawned = true
		return http.StatusAccepted, nil
	}, nil)
	if !ack || err != nil || spawned {
		t.Fatalf("expected external Connect team reaction to be ignored cleanly: ack=%v err=%v spawned=%v", ack, err, spawned)
	}
}

func TestReadMessagesDecodesReactionsAndReplyCounts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/conversations.info":
			_, _ = w.Write([]byte(`{"ok":true,"channel":{"id":"C1","name":"eng-ops"}}`))
		case "/users.info":
			_, _ = w.Write([]byte(`{"ok":true,"user":{"name":"alice","profile":{"display_name":"Alice"}}}`))
		case "/conversations.replies":
			_, _ = w.Write([]byte(`{
				"ok":true,
				"messages":[
					{
						"type":"message",
						"user":"U1",
						"text":"Can you check staging?",
						"ts":"1700.1",
						"thread_ts":"1700.1",
						"reply_count":2,
						"latest_reply":"1700.3",
						"reactions":[{"name":"white_check_mark","count":1,"users":["UADMIN"]}]
					},
					{
						"type":"message",
						"user":"UADMIN",
						"text":"All good now",
						"ts":"1700.3",
						"thread_ts":"1700.1"
					}
				]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	sc := &SlackClient{BaseURL: srv.URL}
	res, err := sc.ReadMessages(t.Context(), "xoxp-test", ReadMessagesOpts{
		ChannelID: "C1",
		ThreadTS:  "1700.1",
		Limit:     10,
	})
	if err != nil {
		t.Fatalf("ReadMessages failed: %v", err)
	}
	if len(res.Messages) != 2 {
		t.Fatalf("expected 2 messages, got %d", len(res.Messages))
	}
	root := res.Messages[0]
	if root.ReplyCount != 2 || root.LatestReply != "1700.3" {
		t.Fatalf("expected reply_count=2 and latest_reply=1700.3, got %+v", root)
	}
	if len(root.Reactions) != 1 || root.Reactions[0].Name != "white_check_mark" || root.Reactions[0].Count != 1 {
		t.Fatalf("expected white_check_mark reaction, got %+v", root.Reactions)
	}
}

func TestHandleAccountEnvelopeWithTrackedFollowUpsReactionsAndDeletes(t *testing.T) {
	acct := AccountConfig{ID: "work", TeamID: "T1", AuthorizedUserID: "UADMIN", AllowSelfEvents: false}
	cfg := Config{
		Channels: map[string]ChannelMapping{
			"work:CMAPPED": {Account: "work", ChannelID: "CMAPPED", ChannelName: "eng-ops"},
		},
	}
	tracked := newTrackedContextSet()
	tracked.SetRemote([]TrackedContext{
		{Account: "work", ChannelID: "CUNMAPPED", ChannelType: "channel", ThreadTS: "200.0", RootTS: "200.0"},
	})

	var published []events.Event
	pubFn := func(_ context.Context, ev events.Event) (int, error) {
		published = append(published, ev)
		return 200, nil
	}
	makeEnv := func(evID string, ev map[string]any) socketEnvelope {
		raw, _ := json.Marshal(map[string]any{"event_id": evID, "team_id": "T1", "event": ev})
		return socketEnvelope{EnvelopeID: "env-" + evID, Type: "events_api", Payload: raw}
	}

	// 1. DM arrives -> slack.dm published and optimistically tracked locally.
	_, _ = handleAccountEnvelopeWithTracked(t.Context(), acct, cfg, makeEnv("e1", map[string]any{
		"type": "message", "channel": "D1", "channel_type": "im", "user": "UALICE", "text": "Need deploy check", "ts": "100.1",
	}), nil, nil, pubFn, tracked)

	// 2. Self reply in that DM emits slack.self even though AllowSelfEvents=false.
	_, _ = handleAccountEnvelopeWithTracked(t.Context(), acct, cfg, makeEnv("e2", map[string]any{
		"type": "message", "channel": "D1", "channel_type": "im", "user": "UADMIN", "text": "Done, deployed!", "ts": "100.2",
	}), nil, nil, pubFn, tracked)

	// 3. Untracked self message in another channel still drops when AllowSelfEvents=false.
	_, _ = handleAccountEnvelopeWithTracked(t.Context(), acct, cfg, makeEnv("e3", map[string]any{
		"type": "message", "channel": "COTHER", "channel_type": "channel", "user": "UADMIN", "text": "untracked self", "ts": "100.3",
	}), nil, nil, pubFn, tracked)

	// 4. Teammate reply in tracked unmapped thread emits slack.reply.
	_, _ = handleAccountEnvelopeWithTracked(t.Context(), acct, cfg, makeEnv("e4", map[string]any{
		"type": "message", "channel": "CUNMAPPED", "channel_type": "channel", "user": "UBOB", "text": "Actually nvm, fixed it", "ts": "200.2", "thread_ts": "200.0",
	}), nil, nil, pubFn, tracked)

	// 5. Resolution reaction on tracked DM emits slack.reaction with is_resolution=true.
	_, _ = handleAccountEnvelopeWithTracked(t.Context(), acct, cfg, makeEnv("e5", map[string]any{
		"type": "reaction_added", "user": "UADMIN", "reaction": "white_check_mark",
		"item": map[string]any{"type": "message", "channel": "D1", "ts": "100.1"},
	}), nil, nil, pubFn, tracked)

	// 6. message_deleted on tracked thread emits slack.message_deleted with deleted_ts.
	_, _ = handleAccountEnvelopeWithTracked(t.Context(), acct, cfg, makeEnv("e6", map[string]any{
		"type": "message", "subtype": "message_deleted", "channel": "CUNMAPPED", "channel_type": "channel",
		"deleted_ts":       "200.0",
		"previous_message": map[string]any{"ts": "200.0", "thread_ts": "200.0", "user": "UBOB", "text": "old question"},
	}), nil, nil, pubFn, tracked)

	if len(published) != 5 {
		t.Fatalf("expected 5 published events, got %d: %+v", len(published), published)
	}
	if published[0].Type != "slack.dm" || published[1].Type != "slack.self" || published[1].Payload["self"] != true || published[1].Payload["tracked"] != true {
		t.Fatalf("unexpected DM/self sequence: %+v %+v", published[0], published[1])
	}
	if published[2].Type != "slack.reply" || published[2].Subject != "slack:work:CUNMAPPED:200.0" {
		t.Fatalf("unexpected slack.reply event: %+v", published[2])
	}
	if published[3].Type != "slack.reaction" || published[3].Payload["is_resolution"] != true || published[3].Payload["self"] != true {
		t.Fatalf("unexpected slack.reaction event: %+v", published[3])
	}
	if published[4].Type != "slack.message_deleted" || published[4].Payload["deleted_ts"] != "200.0" {
		t.Fatalf("unexpected slack.message_deleted event: %+v", published[4])
	}
}

func TestReadMessagesLastReadAndBroadcastAckEmojis(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/conversations.info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":      true,
				"channel": map[string]any{"id": "C10", "name": "eng", "last_read": "200.5"},
			})
		case "/conversations.history":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":       true,
				"messages": []map[string]any{{"user": "U1", "ts": "200.1", "text": "hello"}},
			})
		case "/users.info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok":   true,
				"user": map[string]any{"name": "alice"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	sc := &SlackClient{BaseURL: srv.URL}
	res, err := sc.ReadMessages(t.Context(), "xoxp-test", ReadMessagesOpts{ChannelID: "C10", Limit: 5})
	if err != nil {
		t.Fatal(err)
	}
	if res.ChannelName != "eng" || res.LastRead != "200.5" {
		t.Fatalf("expected ChannelName=eng LastRead=200.5, got %+v", res)
	}

	for _, em := range []string{"+1", "thumbsup", "ok_hand", "white_check_mark"} {
		if !isResolutionEmoji(em) {
			t.Fatalf("expected %q to count as resolution emoji", em)
		}
	}

	acct := AccountConfig{ID: "work", TeamID: "T1", AuthorizedUserID: "UADMIN", Enabled: true}
	cfg := Config{Enabled: true, Channels: map[string]ChannelMapping{"work:C10": {Account: "work", ChannelID: "C10", ChannelName: "eng"}}}
	raw, _ := json.Marshal(map[string]any{
		"event_id": "eb1",
		"team_id":  "T1",
		"event":    map[string]any{"type": "message", "channel": "C10", "channel_type": "channel", "user": "UBOB", "text": "<!here> FYI deploy finished", "ts": "300.1"},
	})
	ev, ok := buildSlackSocketEvent(acct, cfg, func() eventsAPIPayload {
		var p eventsAPIPayload
		_ = json.Unmarshal(raw, &p)
		return p
	}())
	if !ok {
		t.Fatal("expected broadcast event built")
	}
	if ev.Payload["is_broadcast"] != true || ev.Payload["direct_mention"] != false {
		t.Fatalf("expected is_broadcast=true direct_mention=false, got %+v", ev.Payload)
	}
}

func handleAccountEnvelope(
	ctx context.Context,
	acct AccountConfig,
	cfg Config,
	env socketEnvelope,
	slack *SlackClient,
	spawnFn SpawnFunc,
	publishEventFn EventPublishFunc,
) (shouldACK bool, err error) {
	return handleAccountEnvelopeWithTracked(ctx, acct, cfg, env, slack, spawnFn, publishEventFn, nil)
}

func buildSlackSocketEvent(acct AccountConfig, cfg Config, p eventsAPIPayload) (events.Event, bool) {
	return buildSlackSocketEventWithTracked(acct, cfg, p, nil)
}

func TestBotMentionDelegationDeduplicationAndEchoGuard(t *testing.T) {
	acct := AccountConfig{
		ID:               "work",
		TeamID:           "T1",
		AuthorizedUserID: "UADMIN",
		BotUserID:        "UBOT",
		BotToken:         "xoxb-work-token",
		AllowSelfEvents:  false,
	}
	cfg := Config{
		Channels: map[string]ChannelMapping{
			"work:CMAPPED": {Account: "work", ChannelID: "CMAPPED", ChannelName: "eng-ops"},
		},
	}

	makeEnv := func(evID string, ev map[string]any) socketEnvelope {
		raw, _ := json.Marshal(map[string]any{"event_id": evID, "team_id": "T1", "event": ev})
		return socketEnvelope{EnvelopeID: "env-" + evID, Type: "events_api", Payload: raw}
	}

	var published []events.Event
	pubFn := func(_ context.Context, ev events.Event) (int, error) {
		published = append(published, ev)
		return 200, nil
	}

	// 1. Owner @bot via app_mention in unmapped channel (even with AllowSelfEvents=false) emits slack.delegation.
	_, _ = handleAccountEnvelope(t.Context(), acct, cfg, makeEnv("em1", map[string]any{
		"type": "app_mention", "channel": "CUNMAPPED", "channel_type": "channel",
		"user": "UADMIN", "text": "<@UBOT> check why CI failed on #42", "ts": "500.1",
	}), nil, nil, pubFn)

	// 2. Duplicate message event for same ts gets identical DedupeKey so events.db drops the duplicate.
	_, _ = handleAccountEnvelope(t.Context(), acct, cfg, makeEnv("em2", map[string]any{
		"type": "message", "channel": "CUNMAPPED", "channel_type": "channel",
		"user": "UADMIN", "text": "<@UBOT> check why CI failed on #42", "ts": "500.1",
	}), nil, nil, pubFn)

	if len(published) != 2 {
		t.Fatalf("expected 2 events published from handler, got %d", len(published))
	}
	for i, ev := range published {
		if ev.Type != "slack.delegation" || ev.Severity != "warn" {
			t.Fatalf("event %d expected slack.delegation warn, got %+v", i, ev)
		}
		if ev.DedupeKey != "slack-sm:work:deleg:CUNMAPPED:500.1" {
			t.Fatalf("event %d unexpected dedupe key %q", i, ev.DedupeKey)
		}
		if ev.Payload["self"] != true || ev.Payload["bot_mention"] != true {
			t.Fatalf("event %d expected self=true and bot_mention=true, got %+v", i, ev.Payload)
		}
		if ev.Payload["request"] != "check why CI failed on #42" {
			t.Fatalf("event %d expected stripped request, got %#v", i, ev.Payload["request"])
		}
		if ev.Payload["reply_thread_ts"] != "500.1" || ev.Payload["bot_user_id"] != "UBOT" {
			t.Fatalf("event %d unexpected thread/bot payload: %+v", i, ev.Payload)
		}
	}

	// 3. Owner @bot inside a tracked thread emits slack.delegation (not slack.self), while normal reply emits slack.self.
	published = nil
	tracked := newTrackedContextSet()
	tracked.SetRemote([]TrackedContext{
		{Account: "work", ChannelID: "CMAPPED", ChannelType: "channel", ThreadTS: "600.0", RootTS: "600.0"},
	})
	_, _ = handleAccountEnvelopeWithTracked(t.Context(), acct, cfg, makeEnv("em3", map[string]any{
		"type": "app_mention", "channel": "CMAPPED", "channel_type": "channel",
		"user": "UADMIN", "text": "hey <@UBOT|fleet> summarize this thread", "ts": "600.2", "thread_ts": "600.0",
	}), nil, nil, pubFn, tracked)
	_, _ = handleAccountEnvelopeWithTracked(t.Context(), acct, cfg, makeEnv("em4", map[string]any{
		"type": "message", "channel": "CMAPPED", "channel_type": "channel",
		"user": "UADMIN", "text": "thanks all, closing out", "ts": "600.3", "thread_ts": "600.0",
	}), nil, nil, pubFn, tracked)
	if len(published) != 2 || published[0].Type != "slack.delegation" || published[0].Payload["request"] != "hey summarize this thread" || published[1].Type != "slack.self" {
		t.Fatalf("expected [slack.delegation, slack.self], got %+v", published)
	}

	// 4. Non-owner @bot emits slack.mention (never slack.delegation) with deduplicated bot key.
	published = nil
	_, _ = handleAccountEnvelope(t.Context(), acct, cfg, makeEnv("em5", map[string]any{
		"type": "app_mention", "channel": "CUNMAPPED", "channel_type": "channel",
		"user": "UBOB", "text": "<@UBOT> do something", "ts": "700.1",
	}), nil, nil, pubFn)
	_, _ = handleAccountEnvelope(t.Context(), acct, cfg, makeEnv("em6", map[string]any{
		"type": "message", "channel": "CUNMAPPED", "channel_type": "channel",
		"user": "UBOB", "text": "<@UBOT> do something", "ts": "700.1",
	}), nil, nil, pubFn)
	if len(published) != 2 || published[0].Type != "slack.mention" || published[1].Type != "slack.mention" {
		t.Fatalf("expected non-owner @bot to emit slack.mention, got %+v", published)
	}
	if published[0].DedupeKey != "slack-sm:work:bot:CUNMAPPED:700.1" || published[1].DedupeKey != published[0].DedupeKey {
		t.Fatalf("expected matching bot dedupe keys, got %q vs %q", published[0].DedupeKey, published[1].DedupeKey)
	}

	// 5. Message authored by BotUserID (even with empty bot_id) is dropped as self-echo.
	published = nil
	_, _ = handleAccountEnvelope(t.Context(), acct, cfg, makeEnv("em7", map[string]any{
		"type": "message", "channel": "CMAPPED", "channel_type": "channel",
		"user": "UBOT", "text": "Bot reply", "ts": "800.1",
	}), nil, nil, pubFn)
	if len(published) != 0 {
		t.Fatalf("expected bot's own message to be dropped, got %+v", published)
	}

	// 6. External Slack Connect app_mention is dropped.
	rawExt, _ := json.Marshal(map[string]any{
		"event_id": "em8",
		"team_id":  "TEXTERNAL",
		"event": map[string]any{
			"type": "app_mention", "channel": "C1", "user": "UADMIN", "text": "<@UBOT> hi", "ts": "900.1",
		},
	})
	_, _ = handleAccountEnvelope(t.Context(), acct, cfg, socketEnvelope{EnvelopeID: "env-ext", Type: "events_api", Payload: rawExt}, nil, nil, pubFn)
	if len(published) != 0 {
		t.Fatalf("expected external team app_mention to be dropped, got %+v", published)
	}
}

func TestListenerHubResolveAccountBotUserID(t *testing.T) {
	var authCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth.test" {
			authCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "user_id": "UBOT99", "user": "fleetbot"})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	hub := &listenerHub{
		slack:          &SlackClient{BaseURL: srv.URL},
		botUserByToken: map[string]string{},
	}
	acct1 := AccountConfig{ID: "work", BotToken: "xoxb-cache-me"}
	hub.resolveAccountBotUserID(t.Context(), &acct1)
	if acct1.BotUserID != "UBOT99" || acct1.BotUser != "fleetbot" || authCalls != 1 {
		t.Fatalf("unexpected first resolve: acct=%+v calls=%d", acct1, authCalls)
	}

	acct2 := AccountConfig{ID: "work", BotToken: "xoxb-cache-me"}
	hub.resolveAccountBotUserID(t.Context(), &acct2)
	if acct2.BotUserID != "UBOT99" || authCalls != 1 {
		t.Fatalf("expected cached BotUserID without extra auth.test, got acct=%+v calls=%d", acct2, authCalls)
	}
}
