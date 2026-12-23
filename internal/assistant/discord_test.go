package assistant

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type recordedDiscordFile struct {
	FieldName   string
	Filename    string
	ContentType string
	Data        []byte
}

type recordedDiscordPost struct {
	ChannelID string
	Payload   map[string]any
	Files     []recordedDiscordFile
}

type recordedDiscordPatch struct {
	ChannelID string
	MessageID string
	Payload   map[string]any
}

type recordedDiscordInteractionResp struct {
	ID      string
	Token   string
	Payload map[string]any
}

type mockDiscordServer struct {
	t                   *testing.T
	httpSrv             *httptest.Server
	mu                  sync.Mutex
	conn                net.Conn
	bw                  *bufio.Writer
	identified          chan string
	posts               []recordedDiscordPost
	postCh              chan recordedDiscordPost
	patches             []recordedDiscordPatch
	patchCh             chan recordedDiscordPatch
	interactions        []recordedDiscordInteractionResp
	interCh             chan recordedDiscordInteractionResp
	meStatus            int
	meBody              string
	botUserID           string
	msgSeq              atomic.Int64
	guilds              []discordGuild
	channels            []discordChannel
	nextChID            atomic.Int64
	failMultipartStatus int
	cdnFiles            map[string][]byte
}

func newMockDiscordServer(t *testing.T) *mockDiscordServer {
	t.Helper()
	m := &mockDiscordServer{
		t:          t,
		identified: make(chan string, 4),
		postCh:     make(chan recordedDiscordPost, 32),
		patchCh:    make(chan recordedDiscordPatch, 32),
		interCh:    make(chan recordedDiscordInteractionResp, 16),
		meStatus:   http.StatusOK,
		meBody:     `{"id":"999999999999999999","username":"FleetBot","bot":true}`,
		botUserID:  "999999999999999999",
		cdnFiles:   make(map[string][]byte),
	}
	m.httpSrv = httptest.NewServer(http.HandlerFunc(m.handleHTTP))
	return m
}

func (m *mockDiscordServer) Close() {
	m.mu.Lock()
	if m.conn != nil {
		_ = m.conn.Close()
		m.conn = nil
	}
	m.mu.Unlock()
	m.httpSrv.Close()
}

func (m *mockDiscordServer) WSURL() string {
	return "ws://" + m.httpSrv.Listener.Addr().String() + "/gateway?v=10&encoding=json"
}

func (m *mockDiscordServer) APIURL() string {
	return m.httpSrv.URL
}

func (m *mockDiscordServer) handleHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path == "/gateway" {
		m.handleGatewayWS(w, r)
		return
	}
	switch {
	case path == "/users/@me" && r.Method == http.MethodGet:
		m.mu.Lock()
		st, body := m.meStatus, m.meBody
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(st)
		_, _ = io.WriteString(w, body)
	case path == "/users/@me/guilds" && r.Method == http.MethodGet:
		m.mu.Lock()
		guilds := append([]discordGuild(nil), m.guilds...)
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(guilds)
	case strings.HasPrefix(path, "/guilds/") && strings.HasSuffix(path, "/channels") && r.Method == http.MethodGet:
		guildID := strings.TrimSuffix(strings.TrimPrefix(path, "/guilds/"), "/channels")
		m.mu.Lock()
		var out []discordChannel
		for _, ch := range m.channels {
			if ch.GuildID == "" || ch.GuildID == guildID {
				out = append(out, ch)
			}
		}
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	case strings.HasPrefix(path, "/guilds/") && strings.HasSuffix(path, "/channels") && r.Method == http.MethodPost:
		guildID := strings.TrimSuffix(strings.TrimPrefix(path, "/guilds/"), "/channels")
		var req struct {
			Name     string `json:"name"`
			Type     int    `json:"type"`
			ParentID string `json:"parent_id"`
			Topic    string `json:"topic"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		created := discordChannel{
			ID:       fmt.Sprintf("7700000000000000%02d", m.nextChID.Add(1)),
			GuildID:  guildID,
			Type:     req.Type,
			Name:     req.Name,
			ParentID: req.ParentID,
			Topic:    req.Topic,
		}
		m.mu.Lock()
		m.channels = append(m.channels, created)
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(created)
	case path == "/gateway/bot" && r.Method == http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"url":%q,"shards":1}`, m.WSURL())
	case strings.HasPrefix(path, "/channels/") && strings.HasSuffix(path, "/messages") && r.Method == http.MethodGet:
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[]`)
	case strings.HasPrefix(path, "/channels/") && strings.HasSuffix(path, "/messages") && r.Method == http.MethodPost:
		chID := strings.TrimSuffix(strings.TrimPrefix(path, "/channels/"), "/messages")
		rec := recordedDiscordPost{ChannelID: chID}
		if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			m.mu.Lock()
			failStatus := m.failMultipartStatus
			m.mu.Unlock()
			if failStatus >= 400 {
				w.WriteHeader(failStatus)
				_, _ = fmt.Fprintf(w, `{"message":"mock multipart failure %d"}`, failStatus)
				return
			}
			mr, mrErr := r.MultipartReader()
			if mrErr != nil {
				http.Error(w, mrErr.Error(), http.StatusBadRequest)
				return
			}
			for {
				part, pErr := mr.NextPart()
				if pErr == io.EOF {
					break
				}
				if pErr != nil {
					http.Error(w, pErr.Error(), http.StatusBadRequest)
					return
				}
				data, _ := io.ReadAll(part)
				if part.FormName() == "payload_json" {
					_ = json.Unmarshal(data, &rec.Payload)
				} else {
					rec.Files = append(rec.Files, recordedDiscordFile{
						FieldName:   part.FormName(),
						Filename:    part.FileName(),
						ContentType: part.Header.Get("Content-Type"),
						Data:        data,
					})
				}
				_ = part.Close()
			}
		} else {
			_ = json.NewDecoder(r.Body).Decode(&rec.Payload)
		}
		m.mu.Lock()
		m.posts = append(m.posts, rec)
		m.mu.Unlock()
		select {
		case m.postCh <- rec:
		default:
		}
		id := fmt.Sprintf("8800000000000000%02d", m.msgSeq.Add(1))
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":%q,"channel_id":%q}`, id, chID)
	case strings.HasPrefix(path, "/channels/") && strings.Contains(path, "/messages/") && r.Method == http.MethodPatch:
		trimmed := strings.TrimPrefix(path, "/channels/")
		chID, msgPart, _ := strings.Cut(trimmed, "/messages/")
		rec := recordedDiscordPatch{ChannelID: chID, MessageID: msgPart}
		_ = json.NewDecoder(r.Body).Decode(&rec.Payload)
		m.mu.Lock()
		m.patches = append(m.patches, rec)
		m.mu.Unlock()
		select {
		case m.patchCh <- rec:
		default:
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"id":%q,"channel_id":%q}`, msgPart, chID)
	case strings.HasPrefix(path, "/cdn/") && r.Method == http.MethodGet:
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "bot authorization must not be sent to CDN", http.StatusBadRequest)
			return
		}
		m.mu.Lock()
		data, ok := m.cdnFiles[path]
		m.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		_, _ = w.Write(data)
	case strings.HasPrefix(path, "/channels/") && strings.HasSuffix(path, "/typing") && r.Method == http.MethodPost:
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(path, "/interactions/") && strings.HasSuffix(path, "/callback") && r.Method == http.MethodPost:
		trimmed := strings.TrimSuffix(strings.TrimPrefix(path, "/interactions/"), "/callback")
		id, tok, _ := strings.Cut(trimmed, "/")
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		rec := recordedDiscordInteractionResp{ID: id, Token: tok, Payload: payload}
		m.mu.Lock()
		m.interactions = append(m.interactions, rec)
		m.mu.Unlock()
		select {
		case m.interCh <- rec:
		default:
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

func (m *mockDiscordServer) handleGatewayWS(w http.ResponseWriter, r *http.Request) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	h := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	accept := base64.StdEncoding.EncodeToString(h[:])

	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	_, _ = io.WriteString(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: "+accept+"\r\n\r\n")
	_ = rw.Flush()

	m.mu.Lock()
	if m.conn != nil {
		_ = m.conn.Close()
	}
	m.conn = conn
	m.bw = rw.Writer
	m.mu.Unlock()

	// Send Hello immediately.
	_ = m.SendGatewayJSON(map[string]any{
		"op": 10,
		"d":  map[string]any{"heartbeat_interval": 30000},
	})

	go func(br *bufio.Reader, c net.Conn) {
		defer func() { _ = c.Close() }()
		for {
			op, payload, rErr := readClientWSFrame(br)
			if rErr != nil {
				return
			}
			if op == 8 {
				return
			}
			if op != 1 {
				continue
			}
			var pkt struct {
				Op int             `json:"op"`
				D  json.RawMessage `json:"d"`
			}
			if json.Unmarshal(payload, &pkt) != nil {
				continue
			}
			switch pkt.Op {
			case 2: // Identify
				var ident struct {
					Token string `json:"token"`
				}
				_ = json.Unmarshal(pkt.D, &ident)
				select {
				case m.identified <- ident.Token:
				default:
				}
				_ = m.SendGatewayJSON(map[string]any{
					"op": 0,
					"t":  "READY",
					"s":  1,
					"d": map[string]any{
						"user": map[string]any{"id": m.botUserID, "username": "FleetBot", "bot": true},
					},
				})
			case 1: // Heartbeat
				_ = m.SendGatewayJSON(map[string]any{"op": 11})
			}
		}
	}(rw.Reader, conn)
}

func (m *mockDiscordServer) SendGatewayJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.bw == nil {
		return fmt.Errorf("no connected gateway socket")
	}
	var hdr [10]byte
	hdr[0] = 0x81 // FIN + Text
	n := len(b)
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
	if _, err := m.bw.Write(hdr[:hdrLen]); err != nil {
		return err
	}
	if _, err := m.bw.Write(b); err != nil {
		return err
	}
	return m.bw.Flush()
}

func readClientWSFrame(br *bufio.Reader) (byte, []byte, error) {
	b1, err := br.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	b2, err := br.ReadByte()
	if err != nil {
		return 0, nil, err
	}
	op := b1 & 0x0f
	masked := (b2 & 0x80) != 0
	n := uint64(b2 & 0x7f)
	switch n {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return 0, nil, err
		}
		n = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return 0, nil, err
		}
		n = binary.BigEndian.Uint64(ext[:])
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(br, mask[:]); err != nil {
			return 0, nil, err
		}
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(br, payload); err != nil {
		return 0, nil, err
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return op, payload, nil
}

func waitForPost(t *testing.T, ch <-chan recordedDiscordPost, timeout time.Duration, pred func(recordedDiscordPost) bool) recordedDiscordPost {
	t.Helper()
	dl := time.After(timeout)
	for {
		select {
		case p := <-ch:
			if pred == nil || pred(p) {
				return p
			}
		case <-dl:
			t.Fatalf("timed out waiting for Discord REST post")
		}
	}
}

func setupDiscordTestEngine(t *testing.T, llmHandler http.HandlerFunc, mockDisc *mockDiscordServer) (*Engine, Config) {
	t.Helper()
	llmSrv := httptest.NewServer(llmHandler)
	t.Cleanup(llmSrv.Close)

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	eng.discordAPIBase = mockDisc.APIURL()
	eng.discordGatewayURL = mockDisc.WSURL()
	eng.SetOPReader(func(_ context.Context, ref string) (string, error) {
		if ref == "op://Fleet-Agent/DiscordBot/token" {
			return "disc-secret-bot-tok-xyz", nil
		}
		return "", fmt.Errorf("missing ref %s", ref)
	})

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = llmSrv.URL
	cfg.APIKey = "sk-or-test"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "00:00"
	cfg.Events.QuietHoursEnd = "00:00"
	noAutoSync := false
	cfg.Discord = DiscordConfig{
		Enabled:          true,
		BotTokenOPRef:    "op://Fleet-Agent/DiscordBot/token",
		AuthorizedUserID: "222222222222222222",
		AutoSyncChannels: &noAutoSync,
		FleetBaseURL:     "http://127.0.0.1:4771",
		Channels: map[string]string{
			"general": "555555555555555555",
			"work":    "666666666666666666",
		},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	return eng, cfg
}

func TestDiscordGatewaySyncAndTwoWayTurn(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	var llmCalls atomic.Int32
	eng, _ := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":""}}]}`)
			return
		}
		llmCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hello back on Discord!\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}, disc)

	ctx := t.Context()
	eng.Start(ctx)

	select {
	case tok := <-disc.identified:
		if tok != "disc-secret-bot-tok-xyz" {
			t.Fatalf("unexpected identify token %q", tok)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Discord Gateway Identify")
	}

	// 1. Unauthorized user and bot messages must be ignored.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "MESSAGE_CREATE", "s": 2,
		"d": map[string]any{
			"id": "100000000000000001", "channel_id": "555555555555555555",
			"content": "bot echo", "author": map[string]any{"id": "999999999999999999", "bot": true},
		},
	})
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "MESSAGE_CREATE", "s": 3,
		"d": map[string]any{
			"id": "100000000000000002", "channel_id": "555555555555555555",
			"content": "intruder", "author": map[string]any{"id": "777777777777777777", "bot": false},
		},
	})

	// 2. Authorized user message in mapped channel -> runs turn and replies with message_reference.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "MESSAGE_CREATE", "s": 4,
		"d": map[string]any{
			"id": "100000000000000003", "channel_id": "555555555555555555",
			"content": "hello from discord", "author": map[string]any{"id": "222222222222222222", "bot": false},
		},
	})

	reply := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return strings.Contains(c, "Hello back on Discord!")
	})
	if reply.ChannelID != "555555555555555555" {
		t.Fatalf("unexpected reply channel %s", reply.ChannelID)
	}
	if strings.Contains(fmt.Sprint(reply.Payload["content"]), "You (Fleet Web)") {
		t.Fatalf("discord-origin turn should not prepend Web echo blockquote: %v", reply.Payload["content"])
	}
	ref, _ := reply.Payload["message_reference"].(map[string]any)
	if ref["message_id"] != "100000000000000003" {
		t.Fatalf("expected message_reference to original discord msg, got %+v", ref)
	}

	// 3. Duplicate external_id dispatch must be ignored.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "MESSAGE_CREATE", "s": 5,
		"d": map[string]any{
			"id": "100000000000000003", "channel_id": "555555555555555555",
			"content": "hello from discord", "author": map[string]any{"id": "222222222222222222", "bot": false},
		},
	})
	time.Sleep(150 * time.Millisecond)
	if llmCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 LLM call (ignored bot/intruder/duplicate), got %d", llmCalls.Load())
	}

	// Verify DB attribution.
	msgs, err := eng.store.ListMessages("general", 20)
	if err != nil {
		t.Fatal(err)
	}
	var sawDiscordUser bool
	for _, msg := range msgs {
		if msg.Role == "user" && msg.Source == "discord" && msg.ExternalID == "100000000000000003" {
			sawDiscordUser = true
		}
		if msg.Content == "intruder" || msg.Content == "bot echo" {
			t.Fatalf("unauthorized/bot message leaked into assistant_messages: %+v", msg)
		}
	}
	if !sawDiscordUser {
		t.Fatalf("expected user message with source=discord and external_id recorded in DB, got %+v", msgs)
	}

	// 4. `/new` resets context_epoch without deleting Fleet UI history and posts divider to Discord.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "MESSAGE_CREATE", "s": 6,
		"d": map[string]any{
			"id": "100000000000000004", "channel_id": "555555555555555555",
			"content": "/new", "author": map[string]any{"id": "222222222222222222", "bot": false},
		},
	})
	div := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		embeds, _ := p.Payload["embeds"].([]any)
		if len(embeds) == 0 {
			return false
		}
		emb, _ := embeds[0].(map[string]any)
		title, _ := emb["title"].(string)
		return strings.Contains(title, "Context Cleared")
	})
	if div.ChannelID != "555555555555555555" {
		t.Fatalf("unexpected divider channel %s", div.ChannelID)
	}
	if flags, _ := div.Payload["flags"].(float64); int(flags) != discordFlagSuppressNotifications {
		t.Fatalf("expected silent flags=%d on /new context-cleared post, got %v", discordFlagSuppressNotifications, div.Payload["flags"])
	}
	divEmb := div.Payload["embeds"].([]any)[0].(map[string]any)
	divDesc, _ := divEmb["description"].(string)
	if !strings.Contains(divDesc, "Discord") || !strings.Contains(divDesc, "long-term memory") {
		t.Fatalf("unexpected /new embed description: %q", divDesc)
	}
	ch, err := eng.store.GetChannel("general")
	if err != nil || ch.ContextEpoch < 1 {
		t.Fatalf("expected context_epoch incremented after /new, got %+v (%v)", ch, err)
	}
	afterResetMsgs, err := eng.store.ListMessages("general", 20)
	if err != nil || len(afterResetMsgs) < 2 {
		t.Fatalf("expected Fleet UI history preserved across /new, got %d (%v)", len(afterResetMsgs), err)
	}
}

func TestDiscordWebTurnMirrorAndWidgets(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	var step atomic.Int32
	eng, _ := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":""}}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch step.Add(1) {
		case 1:
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_card\",\"type\":\"function\",\"function\":{\"name\":\"render_card\",\"arguments\":\"{\\\"title\\\":\\\"Fleet Snapshot\\\",\\\"kind\\\":\\\"key_value\\\",\\\"data\\\":{\\\"Online\\\":3}}\"}}]}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"id\":\"tc_html\",\"type\":\"function\",\"function\":{\"name\":\"render_widget\",\"arguments\":\"{\\\"title\\\":\\\"Usage Chart\\\",\\\"summary\\\":\\\"3 nodes active today.\\\",\\\"html\\\":\\\"<div>chart</div>\\\"}\"}}]}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		default:
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Status rendered.\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}
	}, disc)

	ctx := t.Context()
	eng.Start(ctx)

	if _, _, err := eng.EnqueueUserMessage("general", "show status", ""); err != nil {
		t.Fatal(err)
	}

	userMirror := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return strings.Contains(c, "> **You:** show status")
	})
	if flags, _ := userMirror.Payload["flags"].(float64); int(flags) != discordFlagSuppressNotifications {
		t.Fatalf("expected silent flags=%d on Web user mirror, got %v", discordFlagSuppressNotifications, userMirror.Payload["flags"])
	}

	mirrored := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return strings.Contains(c, "Status rendered.")
	})
	content, _ := mirrored.Payload["content"].(string)
	if strings.Contains(content, "> **You") {
		t.Fatalf("expected assistant reply line 1 free of user quote prefix, got %q", content)
	}
	if flags, _ := mirrored.Payload["flags"].(float64); int(flags) != discordFlagSuppressNotifications {
		t.Fatalf("expected silent flags=%d on Web assistant mirror, got %v", discordFlagSuppressNotifications, mirrored.Payload["flags"])
	}
	embeds, _ := mirrored.Payload["embeds"].([]any)
	if len(embeds) != 2 {
		t.Fatalf("expected 2 Discord embeds (key_value card + html widget summary), got %+v", mirrored.Payload["embeds"])
	}
	htmlEmb, _ := embeds[1].(map[string]any)
	if !strings.Contains(fmt.Sprint(htmlEmb["description"]), "3 nodes active today.") {
		t.Fatalf("expected html widget summary in embed description, got %+v", htmlEmb)
	}
	comps, _ := mirrored.Payload["components"].([]any)
	if len(comps) != 1 {
		t.Fatalf("expected Open in Fleet link button row, got %+v", mirrored.Payload["components"])
	}
	btn := comps[0].(map[string]any)["components"].([]any)[0].(map[string]any)
	if int(btn["style"].(float64)) != 5 || !strings.Contains(fmt.Sprint(btn["url"]), "http://127.0.0.1:4771/#chat/general") {
		t.Fatalf("expected Open in Fleet deep-link button, got %+v", btn)
	}
}

func TestDiscordInteractiveApprovals(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	var step atomic.Int32
	eng, _ := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":""}}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if step.Add(1) == 1 {
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_w\",\"type\":\"function\",\"function\":{\"name\":\"vault_write\",\"arguments\":\"{\\\"path\\\":\\\"Projects/Secret.md\\\",\\\"content\\\":\\\"Approved via Discord!\\\"}\"}}]}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Secret.md saved after Discord approval.\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}, disc)

	ctx := t.Context()
	eng.Start(ctx)

	select {
	case <-disc.identified:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Discord Gateway Identify")
	}

	if _, err := eng.store.UpsertChannel("work", "#work", "Work", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng.EnqueueUserMessage("work", "write Projects/Secret.md", ""); err != nil {
		t.Fatal(err)
	}

	aprPost := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		comps, _ := p.Payload["components"].([]any)
		return len(comps) > 0
	})
	if aprPost.ChannelID != "666666666666666666" {
		t.Fatalf("expected approval on work Discord channel, got %s", aprPost.ChannelID)
	}
	// Extract aprID from button custom_id "fleet_apr:approve:<id>".
	row := aprPost.Payload["components"].([]any)[0].(map[string]any)
	btn := row["components"].([]any)[0].(map[string]any)
	customID, _ := btn["custom_id"].(string)
	aprID := strings.TrimPrefix(customID, "fleet_apr:approve:")
	if aprID == "" || aprID == customID {
		t.Fatalf("unexpected approve button custom_id: %q", customID)
	}

	// Unauthorized user clicking button gets ephemeral rejection.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "INTERACTION_CREATE", "s": 2,
		"d": map[string]any{
			"id": "901", "type": 3, "token": "tok-unauth",
			"user": map[string]any{"id": "888888888888888888"},
			"data": map[string]any{"custom_id": customID},
		},
	})
	var unauthResp recordedDiscordInteractionResp
	select {
	case unauthResp = <-disc.interCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for unauthorized interaction callback")
	}
	if int(unauthResp.Payload["type"].(float64)) != 4 {
		t.Fatalf("expected ephemeral type 4 response for unauthorized click, got %+v", unauthResp.Payload)
	}

	// Authorized user clicking Approve updates embed (type 7), executes vault_write, and mirrors resume reply.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "INTERACTION_CREATE", "s": 3,
		"d": map[string]any{
			"id": "902", "type": 3, "token": "tok-auth",
			"user": map[string]any{"id": "222222222222222222"},
			"data": map[string]any{"custom_id": customID},
		},
	})
	var authResp recordedDiscordInteractionResp
	select {
	case authResp = <-disc.interCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for authorized interaction callback")
	}
	if int(authResp.Payload["type"].(float64)) != 7 {
		t.Fatalf("expected type 7 component update response, got %+v", authResp.Payload)
	}
	dataMap, _ := authResp.Payload["data"].(map[string]any)
	if comps, _ := dataMap["components"].([]any); len(comps) > 0 {
		btns, _ := comps[0].(map[string]any)["components"].([]any)
		for _, rawBtn := range btns {
			b, _ := rawBtn.(map[string]any)
			if int(b["style"].(float64)) != 5 {
				t.Fatalf("expected decided approval to clear action buttons (only link button allowed), got %+v", comps)
			}
		}
	}

	resumed := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return strings.Contains(c, "Secret.md saved after Discord approval.")
	})
	if resumed.ChannelID != "666666666666666666" {
		t.Fatalf("unexpected resumed mirror channel %s", resumed.ChannelID)
	}
	v, vErr := eng.vault()
	if vErr != nil {
		t.Fatal(vErr)
	}
	body, err := v.ReadFile("Projects/Secret.md")
	if err != nil || body != "Approved via Discord!" {
		t.Fatalf("expected vault write executed after Discord approve, got %q (%v)", body, err)
	}
}

func TestDiscordDoctorAndTokenScrubbing(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	eng, _ := setupDiscordTestEngine(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}, disc)

	rep := eng.Doctor(context.Background())
	var discCheck *DoctorCheck
	for i := range rep.Checks {
		if rep.Checks[i].Name == "discord_bot" {
			discCheck = &rep.Checks[i]
			break
		}
	}
	if discCheck == nil || discCheck.Status != "ok" || !strings.Contains(discCheck.Detail, "FleetBot") {
		t.Fatalf("expected passing discord_bot doctor check mentioning FleetBot, got %+v", discCheck)
	}

	// Simulate auth failure echoing the bot secret token -> must fail and scrub token.
	disc.mu.Lock()
	disc.meStatus = http.StatusUnauthorized
	disc.meBody = `{"message":"401: Unauthorized for token disc-secret-bot-tok-xyz"}`
	disc.mu.Unlock()

	rep2 := eng.Doctor(context.Background())
	var discCheck2 *DoctorCheck
	for i := range rep2.Checks {
		if rep2.Checks[i].Name == "discord_bot" {
			discCheck2 = &rep2.Checks[i]
			break
		}
	}
	if discCheck2 == nil || discCheck2.Status != "fail" {
		t.Fatalf("expected failing discord_bot doctor check, got %+v", discCheck2)
	}
	if strings.Contains(discCheck2.Detail, "disc-secret-bot-tok-xyz") {
		t.Fatalf("expected bot token scrubbed from Doctor detail, got %q", discCheck2.Detail)
	}
}

func TestDiscordAutoSyncChannelsZeroConfig(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	// Single private guild with pre-existing category, #general, and a legacy #pings channel.
	disc.guilds = []discordGuild{{ID: "333333333333333333", Name: "My Private Fleet"}}
	disc.channels = []discordChannel{
		{ID: "440000000000000001", GuildID: "333333333333333333", Type: 4, Name: "Fleet Assistant"},
		{ID: "440000000000000002", GuildID: "333333333333333333", Type: 0, Name: "general", ParentID: "440000000000000001"},
		{ID: "440000000000000003", GuildID: "333333333333333333", Type: 0, Name: "pings", ParentID: "440000000000000001"},
	}

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":""}}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Synced reply from fleet-ops!\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer llmSrv.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	eng.discordAPIBase = disc.APIURL()
	eng.discordGatewayURL = disc.WSURL()
	eng.SetOPReader(func(_ context.Context, _ string) (string, error) {
		return "disc-secret-bot-tok-xyz", nil
	})

	// Configure ONLY bot_token_op_ref + authorized_user_id (no guild_id, no channels).
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = llmSrv.URL
	cfg.APIKey = "sk-or-test"
	cfg.Discord = DiscordConfig{
		Enabled:          true,
		BotTokenOPRef:    "op://Fleet-Agent/DiscordBot/token",
		AuthorizedUserID: "222222222222222222",
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	if _, err := eng.store.UpsertChannel("work", "#work", "Work", ""); err != nil {
		t.Fatal(err)
	}
	eng.Start(t.Context())
	select {
	case <-disc.identified:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Discord Identify")
	}

	// Poll until READY auto-sync persists guild_id and default + custom channels.
	deadline := time.Now().Add(5 * time.Second)
	var syncedCfg DiscordConfig
	for time.Now().Before(deadline) {
		syncedCfg = eng.Config().Discord
		if syncedCfg.GuildID == "333333333333333333" && len(syncedCfg.Channels) >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if syncedCfg.Channels["general"] != "440000000000000002" {
		t.Fatalf("expected existing #general adopted cleanly, got %+v", syncedCfg.Channels)
	}
	workDiscID := syncedCfg.Channels["work"]
	if workDiscID == "" {
		t.Fatalf("expected #work auto-created in Discord, got %+v", syncedCfg.Channels)
	}
	if syncedCfg.Channels["pings"] != "" {
		t.Fatalf("expected legacy #pings excluded from synced workspace map, got channels=%+v", syncedCfg.Channels)
	}
	if _, err := eng.store.GetChannel("pings"); err == nil {
		t.Fatalf("expected #pings not imported into assistant_channels")
	}

	// Verify persistence across reload from disk.
	reloaded, err := LoadConfig(filepath.Join(tmp, "assistant.json"))
	if err != nil || reloaded.Discord.Channels["work"] != workDiscID {
		t.Fatalf("expected synced channels saved to assistant.json, got %+v (%v)", reloaded.Discord, err)
	}

	// Immediately message the newly auto-created #work Discord channel without Gateway reconnect.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "MESSAGE_CREATE", "s": 2,
		"d": map[string]any{
			"id": "100000000000000099", "channel_id": workDiscID,
			"content": "ping auto synced channel", "author": map[string]any{"id": "222222222222222222", "bot": false},
		},
	})
	reply := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return strings.Contains(c, "Synced reply from fleet-ops!")
	})
	if reply.ChannelID != workDiscID {
		t.Fatalf("expected reply on %s, got %s", workDiscID, reply.ChannelID)
	}
}

func TestDiscordTwoWayChannelCreation(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	disc.guilds = []discordGuild{{ID: "333333333333333333", Name: "My Private Fleet"}}

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	eng.discordAPIBase = disc.APIURL()
	eng.discordGatewayURL = disc.WSURL()
	eng.SetOPReader(func(_ context.Context, _ string) (string, error) {
		return "disc-secret-bot-tok-xyz", nil
	})

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.APIKey = "sk-or-test"
	cfg.Discord = DiscordConfig{
		Enabled:          true,
		BotTokenOPRef:    "op://Fleet-Agent/DiscordBot/token",
		AuthorizedUserID: "222222222222222222",
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	eng.Start(ctx)
	select {
	case <-disc.identified:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Discord Identify")
	}

	// Wait for initial READY category & default channels creation.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		chMap := eng.Config().Discord.Channels
		if chMap["general"] != "" && chMap["work"] != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	disc.mu.Lock()
	var catID string
	for _, c := range disc.channels {
		if c.Type == 4 && c.Name == DefaultDiscordCategoryName {
			catID = c.ID
			break
		}
	}
	disc.mu.Unlock()
	if catID == "" {
		t.Fatalf("expected %q category created in Discord", DefaultDiscordCategoryName)
	}

	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)

	// 1. Fleet -> Discord: creating #research in Fleet auto-creates #research in Discord.
	if _, err := eng.UpsertChannel(ctx, "research", "#research", "Deep dives", ""); err != nil {
		t.Fatal(err)
	}
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && eng.Config().Discord.Channels["research"] == "" {
		time.Sleep(25 * time.Millisecond)
	}
	if eng.Config().Discord.Channels["research"] == "" {
		t.Fatalf("expected #research mapped after UpsertChannel, got %+v", eng.Config().Discord.Channels)
	}

	// 2. Discord -> Fleet: adding a channel inside category adopts it into Fleet + ignores outside channel.
	outsideCh := discordChannel{ID: "990000000000000001", GuildID: "333333333333333333", Type: 0, Name: "random-outside", ParentID: ""}
	financeCh := discordChannel{ID: "990000000000000002", GuildID: "333333333333333333", Type: 0, Name: "Finance & Tax", ParentID: catID, Topic: "Tax docs"}
	disc.mu.Lock()
	disc.channels = append(disc.channels, outsideCh, financeCh)
	disc.mu.Unlock()

	_ = disc.SendGatewayJSON(map[string]any{"op": 0, "t": "CHANNEL_CREATE", "s": 2, "d": outsideCh})
	_ = disc.SendGatewayJSON(map[string]any{"op": 0, "t": "CHANNEL_CREATE", "s": 3, "d": financeCh})

	var sawSSE bool
	dl := time.After(5 * time.Second)
	for !sawSSE || eng.Config().Discord.Channels["finance-tax"] != financeCh.ID {
		select {
		case ev := <-sub:
			if ev.Type == "channels_updated" {
				sawSSE = true
			}
		case <-time.After(25 * time.Millisecond):
		case <-dl:
			t.Fatalf("timed out waiting for finance-tax sync/SSE (sawSSE=%v, channels=%+v)", sawSSE, eng.Config().Discord.Channels)
		}
	}
	if _, err := eng.store.GetChannel("finance-tax"); err != nil {
		t.Fatalf("expected finance-tax created in assistant_channels: %v", err)
	}
	if eng.Config().Discord.Channels["random-outside"] != "" {
		t.Fatalf("outside channel should not be synced into Fleet")
	}
}

func TestDiscordAutoSyncMultipleGuildsRequiresID(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	disc.guilds = []discordGuild{
		{ID: "111111111111111111", Name: "Server A"},
		{ID: "222222222222222222", Name: "Server B"},
	}

	eng, _ := setupDiscordTestEngine(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}, disc)

	if _, err := eng.SyncDiscordChannels(context.Background()); err == nil || !strings.Contains(err.Error(), "multiple servers") {
		t.Fatalf("expected multiple servers error when guild_id is omitted, got %v", err)
	}
}

func TestDiscordContextClearedNoteFromWebReset(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	eng, cfg := setupDiscordTestEngine(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}, disc)

	noMirror := false
	cfg.Discord.MirrorWebTurns = &noMirror
	cfg.Notifications.Enabled = true
	var notifyCalls atomic.Int32
	eng.notifier = testNotifier(func(_ context.Context, _ Notification) error {
		notifyCalls.Add(1)
		return nil
	})
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	if _, err := eng.ResetChannel("general", true); err != nil {
		t.Fatal(err)
	}

	note := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		return p.ChannelID == "555555555555555555"
	})
	if flags, _ := note.Payload["flags"].(float64); int(flags) != discordFlagSuppressNotifications {
		t.Fatalf("expected silent flags=%d on context-cleared post, got %v", discordFlagSuppressNotifications, note.Payload["flags"])
	}
	embeds, _ := note.Payload["embeds"].([]any)
	if len(embeds) != 1 {
		t.Fatalf("expected 1 embed in context-cleared post, got %+v", note.Payload)
	}
	emb, _ := embeds[0].(map[string]any)
	title, _ := emb["title"].(string)
	desc, _ := emb["description"].(string)
	footer, _ := emb["footer"].(map[string]any)
	footerText, _ := footer["text"].(string)
	if !strings.Contains(title, "Context Cleared") {
		t.Fatalf("expected Context Cleared title, got %q", title)
	}
	if !strings.Contains(desc, "Fleet Console") || !strings.Contains(desc, "long-term memory") {
		t.Fatalf("unexpected embed description: %q", desc)
	}
	if !strings.Contains(footerText, "#general") || !strings.Contains(footerText, "Context #2") {
		t.Fatalf("unexpected embed footer: %q", footerText)
	}

	deadline := time.Now().Add(2 * time.Second)
	var cursor string
	for time.Now().Before(deadline) {
		var err error
		cursor, err = eng.store.GetDiscordCursor("general")
		if err == nil && cursor != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if cursor != "880000000000000001" {
		t.Fatalf("expected Discord cursor updated to 880000000000000001, got %q", cursor)
	}
	select {
	case unexpected := <-disc.postCh:
		t.Fatalf("expected no extra Discord post (e.g. #pings) on context clear, got %+v", unexpected)
	case <-time.After(100 * time.Millisecond):
	}
	if notifyCalls.Load() != 0 {
		t.Fatalf("expected 0 webhook notification calls on context clear, got %d", notifyCalls.Load())
	}
}

func TestDiscordOutboxNotifyDelivery(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	eng, cfg := setupDiscordTestEngine(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}, disc)

	// Confirm outbound webhook is disabled while two-way Discord bot is enabled.
	if cfg.Notifications.Enabled {
		t.Fatalf("expected outbound webhook notifications disabled in test fixture")
	}

	// Mapped channel ("general" -> "555555555555555555") delivers embed and marks outbox delivered.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID:   "call_outbox_1",
		Type: "function",
		Function: ToolCallFunction{
			Name:      "outbox_notify",
			Arguments: `{"priority":"urgent","title":"Disk check","body":"NVMe usage crossed 85%."}`,
		},
	}, &toolExecContext{ChannelID: "general", Source: "chat", Config: cfg}); err != nil {
		t.Fatalf("outbox_notify mapped channel failed: %v", err)
	}

	post := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		return p.ChannelID == "555555555555555555"
	})
	embeds, _ := post.Payload["embeds"].([]any)
	if len(embeds) != 1 {
		t.Fatalf("expected 1 embed in Discord outbox post, got %+v", post.Payload)
	}
	emb, _ := embeds[0].(map[string]any)
	if emb["title"] != "Disk check" || !strings.Contains(fmt.Sprint(emb["description"]), "NVMe usage crossed 85%.") {
		t.Fatalf("unexpected outbox embed: %+v", emb)
	}

	deadline := time.Now().Add(2 * time.Second)
	delivered := false
	for time.Now().Before(deadline) {
		items, err := eng.store.ListOutbox(10, false)
		if err == nil && len(items) > 0 && items[0].Delivered {
			delivered = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !delivered {
		t.Fatalf("expected mapped outbox item to be marked delivered")
	}

	// Unmapped channel ("briefing") falls back to #general ("555555555555555555") when #general is mapped.
	fallbackItem, err := eng.store.AddOutbox("briefing", "normal", "Briefing fallback", "Falls back to general")
	if err != nil {
		t.Fatal(err)
	}
	eng.dispatchOutboxNotification(t.Context(), fallbackItem)
	fbPost := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		return p.ChannelID == "555555555555555555" && strings.Contains(fmtJSON(p.Payload), "Briefing fallback")
	})
	if flags, _ := fbPost.Payload["flags"].(float64); int(flags) != 0 {
		t.Fatalf("expected loud fallback outbox post, got flags=%v", fbPost.Payload["flags"])
	}
	if !eng.store.IsOutboxDelivered(fallbackItem.ID) {
		t.Fatalf("expected fallback outbox item to be marked delivered")
	}

	// When neither channel nor #general is mapped and webhook is disabled, item stays undelivered.
	cfg.Discord.Channels = map[string]string{}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	unmapped, err := eng.store.AddOutbox("briefing", "normal", "Unmapped alert", "Should stay undelivered")
	if err != nil {
		t.Fatal(err)
	}
	eng.dispatchOutboxNotification(t.Context(), unmapped)

	items, err := eng.store.ListOutbox(10, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if it.ID == unmapped.ID && it.Delivered {
			t.Fatalf("expected unmapped outbox item to remain undelivered when webhook is disabled")
		}
	}
}

func TestDiscordOutboundFileAttachments(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	var step atomic.Int32
	eng, cfg := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":""}}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if step.Add(1) == 1 {
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_pub\",\"type\":\"function\",\"function\":{\"name\":\"sandbox_publish_file\",\"arguments\":\"{\\\"path\\\":\\\"out/chart.png\\\",\\\"title\\\":\\\"Usage Chart\\\"}\"}}]}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Here is your chart.\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}, disc)

	cfg.Sandbox.Enabled = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	pngBytes := []byte("\x89PNG\r\n\x1a\nmock-png-payload")
	workDir, err := eng.sandbox.WorkDir("general")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "out", "chart.png"), pngBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	eng.Start(t.Context())
	select {
	case <-disc.identified:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Discord Gateway Identify")
	}

	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "MESSAGE_CREATE", "s": 2,
		"d": map[string]any{
			"id": "100000000000000501", "channel_id": "555555555555555555",
			"content": "make a chart", "author": map[string]any{"id": "222222222222222222", "bot": false},
		},
	})

	post := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return strings.Contains(c, "Here is your chart.")
	})
	if len(post.Files) != 1 {
		t.Fatalf("expected 1 multipart attachment, got %+v", post.Files)
	}
	f := post.Files[0]
	if f.FieldName != "files[0]" || f.Filename != "chart.png" || !strings.HasPrefix(f.ContentType, "image/png") {
		t.Fatalf("unexpected multipart file metadata: %+v", f)
	}
	if !bytes.Equal(f.Data, pngBytes) {
		t.Fatalf("expected exact png bytes, got %q", f.Data)
	}
	ref, _ := post.Payload["message_reference"].(map[string]any)
	if ref["message_id"] != "100000000000000501" {
		t.Fatalf("expected message_reference to original discord msg, got %+v", ref)
	}
	atts, _ := post.Payload["attachments"].([]any)
	if len(atts) != 1 {
		t.Fatalf("expected payload_json attachments metadata, got %+v", post.Payload["attachments"])
	}
}

func TestDiscordOutboundFileAttachmentOversizedAndFallback(t *testing.T) {
	t.Parallel()
	t.Run("oversized_skips_upload_and_links_console", func(t *testing.T) {
		disc := newMockDiscordServer(t)
		defer disc.Close()

		var step atomic.Int32
		eng, cfg := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/chat/completions" {
				http.NotFound(w, r)
				return
			}
			var req struct {
				Stream bool `json:"stream"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if !req.Stream {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"choices":[{"message":{"content":""}}]}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			if step.Add(1) == 1 {
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_big\",\"type\":\"function\",\"function\":{\"name\":\"sandbox_publish_file\",\"arguments\":\"{\\\"path\\\":\\\"out/big.txt\\\"}\"}}]}}]}\n\n")
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n")
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
				return
			}
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Generated big.txt.\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}, disc)

		cfg.Sandbox.Enabled = true
		if _, err := eng.UpdateConfig(cfg, false); err != nil {
			t.Fatal(err)
		}
		eng.discordMaxUploadBytes = 64

		workDir, err := eng.sandbox.WorkDir("general")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(workDir, "out", "big.txt"), bytes.Repeat([]byte("a"), 200), 0o644); err != nil {
			t.Fatal(err)
		}

		eng.Start(t.Context())
		if _, _, err := eng.EnqueueUserMessage("general", "create big file", ""); err != nil {
			t.Fatal(err)
		}

		post := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
			c, _ := p.Payload["content"].(string)
			return strings.Contains(c, "Generated big.txt.")
		})
		if len(post.Files) != 0 {
			t.Fatalf("expected oversized file not uploaded as multipart, got %d files", len(post.Files))
		}
		c, _ := post.Payload["content"].(string)
		if !strings.Contains(c, "big.txt") {
			t.Fatalf("expected skipped filename note, got %q", c)
		}
		comps, _ := post.Payload["components"].([]any)
		if len(comps) != 1 || !strings.Contains(fmt.Sprint(comps[0]), "http://127.0.0.1:4771/#chat/general") {
			t.Fatalf("expected Open in Fleet link button for oversized file, got %+v", post.Payload["components"])
		}
	})

	t.Run("multipart_failure_falls_back_to_text", func(t *testing.T) {
		disc := newMockDiscordServer(t)
		defer disc.Close()
		disc.failMultipartStatus = http.StatusForbidden

		var step atomic.Int32
		eng, cfg := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/chat/completions" {
				http.NotFound(w, r)
				return
			}
			var req struct {
				Stream bool `json:"stream"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if !req.Stream {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"choices":[{"message":{"content":""}}]}`)
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			if step.Add(1) == 1 {
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_sm\",\"type\":\"function\",\"function\":{\"name\":\"sandbox_publish_file\",\"arguments\":\"{\\\"path\\\":\\\"out/note.txt\\\"}\"}}]}}]}\n\n")
				_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n")
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
				return
			}
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Generated note.txt.\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}, disc)

		cfg.Sandbox.Enabled = true
		if _, err := eng.UpdateConfig(cfg, false); err != nil {
			t.Fatal(err)
		}
		eng.discordMaxUploadBytes = 1024 * 1024

		workDir, err := eng.sandbox.WorkDir("general")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(workDir, "out", "note.txt"), []byte("hello"), 0o644); err != nil {
			t.Fatal(err)
		}

		eng.Start(t.Context())
		if _, _, err := eng.EnqueueUserMessage("general", "create note", ""); err != nil {
			t.Fatal(err)
		}

		post := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
			c, _ := p.Payload["content"].(string)
			return strings.Contains(c, "Generated note.txt.")
		})
		if len(post.Files) != 0 {
			t.Fatalf("expected fallback JSON post without files, got %d files", len(post.Files))
		}
		c, _ := post.Payload["content"].(string)
		if !strings.Contains(c, "Could not attach file(s) to Discord") || !strings.Contains(c, "note.txt") || !strings.Contains(c, "http://127.0.0.1:4771/#chat/general") {
			t.Fatalf("expected attachment error fallback note, got %q", c)
		}
	})
}

func TestDiscordInboundAttachments(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()
	csvData := []byte("name,score\nalice,10\n")
	disc.mu.Lock()
	disc.cdnFiles["/cdn/report.csv"] = csvData
	disc.mu.Unlock()

	var llmCalls atomic.Int32
	eng, _ := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":""}}]}`)
			return
		}
		llmCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Inspected report.csv.\"}}]}\n\n")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}, disc)

	eng.Start(t.Context())
	select {
	case <-disc.identified:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Discord Gateway Identify")
	}

	attPayload := map[string]any{
		"id": "100000000000000601", "channel_id": "555555555555555555",
		"content": "",
		"author":  map[string]any{"id": "222222222222222222", "bot": false},
		"attachments": []map[string]any{{
			"id":           "att_1",
			"filename":     "report.csv",
			"content_type": "text/csv",
			"size":         len(csvData),
			"url":          disc.APIURL() + "/cdn/report.csv",
		}},
	}
	_ = disc.SendGatewayJSON(map[string]any{"op": 0, "t": "MESSAGE_CREATE", "s": 2, "d": attPayload})

	reply := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return strings.Contains(c, "Inspected report.csv.")
	})
	if reply.ChannelID != "555555555555555555" {
		t.Fatalf("unexpected reply channel %s", reply.ChannelID)
	}

	// Resending same external ID must be deduplicated without creating extra files.
	_ = disc.SendGatewayJSON(map[string]any{"op": 0, "t": "MESSAGE_CREATE", "s": 3, "d": attPayload})
	time.Sleep(150 * time.Millisecond)
	if llmCalls.Load() != 1 {
		t.Fatalf("expected 1 LLM call across duplicate attachment message, got %d", llmCalls.Load())
	}

	files, err := eng.store.ListChannelFiles("general", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Name != "report.csv" || files[0].Direction != "upload" {
		t.Fatalf("expected exactly 1 saved upload report.csv, got %+v", files)
	}

	workDir, err := eng.sandbox.WorkDir("general")
	if err != nil {
		t.Fatal(err)
	}
	staged, err := os.ReadFile(filepath.Join(workDir, "in", "report.csv"))
	if err != nil || !bytes.Equal(staged, csvData) {
		t.Fatalf("expected report.csv staged in /work/in/, got %q (%v)", staged, err)
	}

	msgs, err := eng.store.ListMessages("general", 10)
	if err != nil {
		t.Fatal(err)
	}
	var sawUserFileMsg bool
	for _, m := range msgs {
		if m.Role == "user" && m.ExternalID == "100000000000000601" {
			if len(m.Widgets) != 1 || m.Widgets[0].Kind != "files" {
				t.Fatalf("expected files widget on inbound Discord user message, got %+v", m.Widgets)
			}
			if !strings.Contains(m.Content, "attached file") {
				t.Fatalf("expected default prompt for attachment-only message, got %q", m.Content)
			}
			sawUserFileMsg = true
		}
	}
	if !sawUserFileMsg {
		t.Fatalf("missing user message for Discord attachment")
	}
}

func TestDiscordAutoApproveFlagAndCommands(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	var step atomic.Int32
	eng, _ := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":""}}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch step.Add(1) {
		case 1, 3:
			// Protected vault_write outside auto_write_dirs.
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_d1\",\"type\":\"function\",\"function\":{\"name\":\"vault_write\",\"arguments\":\"{\\\"path\\\":\\\"Projects/DiscordNote.md\\\",\\\"content\\\":\\\"from discord\\\"}\"}}]}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n")
		default:
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Discord write completed.\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n")
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}, disc)

	eng.Start(t.Context())
	select {
	case <-disc.identified:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Discord Gateway Identify")
	}

	// 1. Unauthorized user cannot toggle /auto-approve.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "MESSAGE_CREATE", "s": 2,
		"d": map[string]any{
			"id": "100000000000000701", "channel_id": "555555555555555555",
			"content": "/auto-approve on", "author": map[string]any{"id": "111111111111111111", "bot": false},
		},
	})
	time.Sleep(80 * time.Millisecond)
	if eng.Config().AutoApprove {
		t.Fatalf("unauthorized user must not toggle auto_approve")
	}

	// 2. `/auto-approve discord on` enables Discord-only bypass without enabling global AutoApprove.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "MESSAGE_CREATE", "s": 3,
		"d": map[string]any{
			"id": "100000000000000702", "channel_id": "555555555555555555",
			"content": "/auto-approve discord on", "author": map[string]any{"id": "222222222222222222", "bot": false},
		},
	})
	embPost := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		embeds, _ := p.Payload["embeds"].([]any)
		return len(embeds) > 0
	})
	if embTitle, _ := embPost.Payload["embeds"].([]any)[0].(map[string]any)["title"].(string); !strings.Contains(embTitle, "Auto-Approve Enabled") {
		t.Fatalf("unexpected embed title: %q", embTitle)
	}
	if cfg := eng.Config(); cfg.AutoApprove || !cfg.Discord.AutoApprove {
		t.Fatalf("expected Discord.AutoApprove=true and global AutoApprove=false, got %+v", cfg)
	}

	// 3. Discord message now bypasses HITL for protected vault_write.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "MESSAGE_CREATE", "s": 4,
		"d": map[string]any{
			"id": "100000000000000703", "channel_id": "555555555555555555",
			"content": "write Projects/DiscordNote.md", "author": map[string]any{"id": "222222222222222222", "bot": false},
		},
	})
	reply := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return strings.Contains(c, "Discord write completed.")
	})
	if reply.ChannelID != "555555555555555555" {
		t.Fatalf("unexpected reply channel %s", reply.ChannelID)
	}
	v, _ := eng.Vault()
	if got, rErr := v.ReadFile("Projects/DiscordNote.md"); rErr != nil || got != "from discord" {
		t.Fatalf("expected Projects/DiscordNote.md written via Discord auto-approve, got %q (%v)", got, rErr)
	}

	// 4. Web turn still requires HITL when only Discord.AutoApprove=true.
	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)
	if _, _, err := eng.EnqueueUserMessage("general", "web write protected note", ""); err != nil {
		t.Fatal(err)
	}
	var gotWebApproval bool
	dl := time.After(5 * time.Second)
	for !gotWebApproval {
		select {
		case ev := <-sub:
			if ev.Type == "approval" {
				apr, _ := ev.Data.(Approval)
				if apr.ToolName == "vault_write" {
					gotWebApproval = true
				}
			}
		case <-dl:
			t.Fatalf("timed out waiting for HITL approval on Web turn while only Discord.AutoApprove=true")
		}
	}

	// 5. `/auto-approve on` enables global, `/auto-approve off` disables both global and Discord.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "MESSAGE_CREATE", "s": 5,
		"d": map[string]any{
			"id": "100000000000000704", "channel_id": "555555555555555555",
			"content": "/auto-approve on", "author": map[string]any{"id": "222222222222222222", "bot": false},
		},
	})
	_ = waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		embeds, _ := p.Payload["embeds"].([]any)
		if len(embeds) == 0 {
			return false
		}
		title, _ := embeds[0].(map[string]any)["title"].(string)
		return strings.Contains(title, "Auto-Approve Enabled")
	})
	if !eng.Config().AutoApprove {
		t.Fatalf("expected global AutoApprove=true after /auto-approve on")
	}

	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "MESSAGE_CREATE", "s": 6,
		"d": map[string]any{
			"id": "100000000000000705", "channel_id": "555555555555555555",
			"content": "/auto-approve off", "author": map[string]any{"id": "222222222222222222", "bot": false},
		},
	})
	_ = waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		embeds, _ := p.Payload["embeds"].([]any)
		if len(embeds) == 0 {
			return false
		}
		title, _ := embeds[0].(map[string]any)["title"].(string)
		return strings.Contains(title, "Auto-Approve Disabled")
	})
	if cfg := eng.Config(); cfg.AutoApprove || cfg.Discord.AutoApprove {
		t.Fatalf("expected both global and Discord AutoApprove=false after /auto-approve off, got %+v", cfg)
	}

	// 6. One-shot `/yolo <prompt>` in Discord runs without HITL while keeping AutoApprove=false.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "MESSAGE_CREATE", "s": 7,
		"d": map[string]any{
			"id": "100000000000000706", "channel_id": "555555555555555555",
			"content": "/yolo write Projects/YoloDiscord.md", "author": map[string]any{"id": "222222222222222222", "bot": false},
		},
	})
	_ = waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return strings.Contains(c, "Discord write completed.")
	})
	if cfg := eng.Config(); cfg.AutoApprove || cfg.Discord.AutoApprove {
		t.Fatalf("one-shot /yolo must not persist AutoApprove, got %+v", cfg)
	}
}

func TestDiscordModelSlashCommand(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	eng, _ := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Model == "bad/missing-model" {
			http.Error(w, `{"error":{"message":"not found"}}`, http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"content":"OK"}}]}`)
	}, disc)

	eng.Start(t.Context())
	select {
	case <-disc.identified:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Discord Gateway Identify")
	}

	// 1. Unauthorized user cannot run /model.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "MESSAGE_CREATE", "s": 2,
		"d": map[string]any{
			"id": "100000000000000801", "channel_id": "555555555555555555",
			"content": "/model sonnet", "author": map[string]any{"id": "111111111111111111", "bot": false},
		},
	})
	time.Sleep(100 * time.Millisecond)
	if eng.Config().Models.DefaultChat != DefaultChatModel {
		t.Fatalf("unauthorized /model must not change default_chat, got %q", eng.Config().Models.DefaultChat)
	}

	// 2. Authorized `/model sonnet` switches default_chat.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "MESSAGE_CREATE", "s": 3,
		"d": map[string]any{
			"id": "100000000000000802", "channel_id": "555555555555555555",
			"content": "/model sonnet", "author": map[string]any{"id": "222222222222222222", "bot": false},
		},
	})
	_ = waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		embeds, _ := p.Payload["embeds"].([]any)
		if len(embeds) == 0 {
			return false
		}
		title, _ := embeds[0].(map[string]any)["title"].(string)
		return strings.Contains(title, "Assistant Model Updated")
	})
	if eng.Config().Models.DefaultChat != "anthropic/claude-sonnet-5.5" {
		t.Fatalf("expected default_chat switched to sonnet, got %q", eng.Config().Models.DefaultChat)
	}

	// 3. `/model fast inkling` updates fast slot.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "MESSAGE_CREATE", "s": 4,
		"d": map[string]any{
			"id": "100000000000000803", "channel_id": "555555555555555555",
			"content": "/model fast inkling", "author": map[string]any{"id": "222222222222222222", "bot": false},
		},
	})
	_ = waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		embeds, _ := p.Payload["embeds"].([]any)
		if len(embeds) == 0 {
			return false
		}
		desc, _ := embeds[0].(map[string]any)["description"].(string)
		return strings.Contains(desc, "`fast`")
	})
	if eng.Config().Models.Fast != "thinkingmachines/inkling-2-small" {
		t.Fatalf("expected fast switched to inkling-2-small, got %q", eng.Config().Models.Fast)
	}

	// 4. Failed probe reports error without overwriting default_chat.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "MESSAGE_CREATE", "s": 5,
		"d": map[string]any{
			"id": "100000000000000804", "channel_id": "555555555555555555",
			"content": "/model bad/missing-model", "author": map[string]any{"id": "222222222222222222", "bot": false},
		},
	})
	_ = waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		embeds, _ := p.Payload["embeds"].([]any)
		if len(embeds) == 0 {
			return false
		}
		title, _ := embeds[0].(map[string]any)["title"].(string)
		return strings.Contains(title, "Model Switch Failed")
	})
	if eng.Config().Models.DefaultChat != "anthropic/claude-sonnet-5.5" {
		t.Fatalf("expected default_chat unchanged after failed /model probe, got %q", eng.Config().Models.DefaultChat)
	}
}

func TestDiscordPingChannelSilentWebMirrorsAndAsyncDone(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	var step atomic.Int32
	eng, cfg := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":""}}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if step.Add(1) == 1 {
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Fast answer from Web.\"}}]}\n\n")
		} else {
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Report generated and ready for review.\\n- Checked 3 PRs\"}}]}\n\n")
		}
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}, disc)

	_ = cfg
	eng.readReceiptGraceOverride = 100 * time.Millisecond
	eng.Start(t.Context())

	// 1. Web user actively viewing: fast turn mirrors silently (flags: 4096) to #general.
	sub := eng.Subscribe()
	defer eng.Unsubscribe(sub)
	eng.RecordWebPresence(true, "general")

	if _, _, err := eng.EnqueueUserMessage("general", "quick question", ""); err != nil {
		t.Fatal(err)
	}
	fastMirror := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return p.ChannelID == "555555555555555555" && strings.Contains(c, "Fast answer from Web.")
	})
	if flags, _ := fastMirror.Payload["flags"].(float64); int(flags) != discordFlagSuppressNotifications {
		t.Fatalf("expected silent flags=%d on fast mirror, got %v", discordFlagSuppressNotifications, fastMirror.Payload["flags"])
	}

	// 2. Web turn with /ping posts silent prompt quote (4096) + loud reply (no 4096) with Open in Fleet link directly in #general.
	if _, _, err := eng.EnqueueUserMessage("general", "/ping build report", ""); err != nil {
		t.Fatal(err)
	}
	quotePost := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return p.ChannelID == "555555555555555555" && strings.Contains(c, "> **You:**")
	})
	if flags, _ := quotePost.Payload["flags"].(float64); int(flags) != discordFlagSuppressNotifications {
		t.Fatalf("expected silent flags=%d on web prompt quote even for loud reply, got %v", discordFlagSuppressNotifications, quotePost.Payload["flags"])
	}
	pingPost := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return p.ChannelID == "555555555555555555" && strings.Contains(c, "Report generated and ready for review.")
	})
	if flags, _ := pingPost.Payload["flags"].(float64); int(flags) != 0 {
		t.Fatalf("expected loud notification NOT suppressed, got flags=%v", pingPost.Payload["flags"])
	}
	pingContent, _ := pingPost.Payload["content"].(string)
	if !strings.HasPrefix(pingContent, "Report generated and ready for review.") {
		t.Fatalf("expected clean watch-first headline, got %q", pingContent)
	}
	comps, _ := pingPost.Payload["components"].([]any)
	if len(comps) != 1 || !strings.Contains(fmt.Sprint(comps[0]), "http://127.0.0.1:4771/#chat/general?msg=") {
		t.Fatalf("expected Open in Fleet deep-link button on loud channel alert, got %+v", pingPost.Payload["components"])
	}
}

func TestDiscordChoiceButtonsAndWatchHeadline(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	var step atomic.Int32
	eng, cfg := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":""}}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch step.Add(1) {
		case 1:
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_ch\",\"type\":\"function\",\"function\":{\"name\":\"render_card\",\"arguments\":\"{\\\"title\\\":\\\"Next Step\\\",\\\"kind\\\":\\\"choices\\\",\\\"data\\\":{\\\"choices\\\":[{\\\"label\\\":\\\"Deploy Fix\\\",\\\"value\\\":\\\"deploy the fix now\\\"},{\\\"label\\\":\\\"Snooze 4h\\\",\\\"value\\\":\\\"snooze this alert for 4h\\\"}]}}\"}}]}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		case 2:
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"CI failed on PR #42 — timeout in router tests.\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		default:
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Snoozed for 4h.\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}
	}, disc)
	_ = cfg

	eng.Start(t.Context())
	select {
	case <-disc.identified:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Discord Gateway Identify")
	}

	top, err := eng.store.CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "CI Timeout", Slug: "ci-timeout"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := eng.EnqueueUserMessage("general", "$ci-timeout check failure", ""); err != nil {
		t.Fatal(err)
	}

	choicePost := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return strings.Contains(c, "CI failed on PR #42")
	})
	comps, _ := choicePost.Payload["components"].([]any)
	if len(comps) != 1 {
		t.Fatalf("expected action row with choice buttons + Open in Fleet, got %+v", choicePost.Payload["components"])
	}
	btns := comps[0].(map[string]any)["components"].([]any)
	if len(btns) != 3 {
		t.Fatalf("expected 2 choice buttons + 1 Open in Fleet button, got %+v", btns)
	}
	snoozeID, _ := btns[1].(map[string]any)["custom_id"].(string)
	if !strings.HasPrefix(snoozeID, "fleet_choice:") {
		t.Fatalf("expected fleet_choice custom_id, got %q", snoozeID)
	}

	// Clicking "Snooze 4h" routes choice value into the original topic.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "INTERACTION_CREATE", "s": 2,
		"d": map[string]any{
			"id": "inter-choice-1", "type": 3, "token": "tok-choice",
			"user": map[string]any{"id": "222222222222222222"},
			"data": map[string]any{"custom_id": snoozeID},
		},
	})
	var cb recordedDiscordInteractionResp
	select {
	case cb = <-disc.interCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for choice interaction callback")
	}
	if int(cb.Payload["type"].(float64)) != 7 {
		t.Fatalf("expected type 7 UPDATE_MESSAGE response, got %+v", cb.Payload)
	}
	cbData, _ := cb.Payload["data"].(map[string]any)
	cbRows, _ := cbData["components"].([]any)
	if len(cbRows) != 2 {
		t.Fatalf("expected 2 component rows (disabled choices + status/link), got %+v", cbRows)
	}
	row1Btns, _ := cbRows[0].(map[string]any)["components"].([]any)
	if len(row1Btns) != 2 || row1Btns[1].(map[string]any)["disabled"] != true || row1Btns[1].(map[string]any)["label"] != "✓ Snooze 4h" {
		t.Fatalf("expected disabled ✓ Snooze 4h button in row 1, got %+v", row1Btns)
	}
	_ = waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return strings.Contains(c, "Snoozed for 4h.")
	})
	topMsgs, _ := eng.store.ListMessagesByTopic("general", top.ID, 10)
	var sawChoice bool
	for _, m := range topMsgs {
		if m.Role == "user" && m.Content == "snooze this alert for 4h" {
			sawChoice = true
		}
	}
	if !sawChoice {
		t.Fatalf("expected choice prompt routed to topic %s, got %+v", top.ID, topMsgs)
	}
}

func TestBuildFleetMessageDeepLink(t *testing.T) {
	t.Parallel()
	if got := buildFleetMessageDeepLink("https://fleet.example.com/", "general", "t-1", 42); got != "https://fleet.example.com/#chat/general?msg=42" {
		t.Fatalf("expected msg deep link without topic filter, got %q", got)
	}
	if got := buildFleetMessageDeepLink("https://fleet.example.com", "general", "t-1", 0); got != "https://fleet.example.com/#chat/general?topic=t-1" {
		t.Fatalf("expected topic-only deep link when msgID==0, got %q", got)
	}
	if got := buildFleetMessageDeepLink("https://fleet.example.com", "general", "", 0); got != "https://fleet.example.com/#chat/general" {
		t.Fatalf("expected plain channel deep link, got %q", got)
	}
}

func TestDiscordA2UIButtonAndOpenInFleetFallback(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	var step atomic.Int32
	eng, _ := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			Stream bool `json:"stream"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":""}}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		switch step.Add(1) {
		case 1:
			// Simple A2UI surface with 2 action buttons and no form inputs -> Discord buttons + Open in Fleet.
			argsJSON, _ := json.Marshal(map[string]any{
				"title":   "Ops Triage",
				"summary": "2 CI runs failed; 1 session idle.",
				"root":    "r",
				"components": []any{
					map[string]any{"id": "r", "component": "Column", "children": []any{"b1", "b2"}},
					map[string]any{"id": "b1", "component": "Button", "label": "Inspect Logs", "action": map[string]any{"prompt": "inspect ci logs now"}},
					map[string]any{"id": "b2", "component": "Button", "label": "Snooze 4h", "action": map[string]any{"prompt": "snooze ci alerts 4h"}},
				},
			})
			delta, _ := json.Marshal(map[string]any{
				"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{
					map[string]any{"index": 0, "id": "tc_a2ui_btn", "type": "function", "function": map[string]any{"name": "render_a2ui", "arguments": string(argsJSON)}},
				}}}},
			})
			_, _ = io.WriteString(w, "data: "+string(delta)+"\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		case 2:
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Ops triage ready.\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		case 3:
			// Complex A2UI surface with TextField input -> embed summary + Open in Fleet prompt only.
			argsJSON, _ := json.Marshal(map[string]any{
				"title":   "Filter Incidents",
				"summary": "Filter active fleet alerts.",
				"root":    "r",
				"components": []any{
					map[string]any{"id": "r", "component": "Column", "children": []any{"tf", "b1"}},
					map[string]any{"id": "tf", "component": "TextField", "label": "Repo", "value": map[string]any{"path": "/repo"}},
					map[string]any{"id": "b1", "component": "Button", "label": "Apply", "action": map[string]any{"event": map[string]any{"name": "filter", "context": map[string]any{"repo": map[string]any{"path": "/repo"}}}}},
				},
			})
			delta, _ := json.Marshal(map[string]any{
				"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{
					map[string]any{"index": 0, "id": "tc_a2ui_form", "type": "function", "function": map[string]any{"name": "render_a2ui", "arguments": string(argsJSON)}},
				}}}},
			})
			_, _ = io.WriteString(w, "data: "+string(delta)+"\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		default:
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Interactive filter ready.\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		}
	}, disc)

	eng.Start(t.Context())
	select {
	case <-disc.identified:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Discord Gateway Identify")
	}

	if _, _, err := eng.EnqueueUserMessage("general", "check ops triage", ""); err != nil {
		t.Fatal(err)
	}
	post1 := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return strings.Contains(c, "Ops triage ready.")
	})
	comps1, _ := post1.Payload["components"].([]any)
	if len(comps1) != 1 {
		t.Fatalf("expected 1 action row for simple A2UI buttons, got %+v", post1.Payload["components"])
	}
	btns1 := comps1[0].(map[string]any)["components"].([]any)
	if len(btns1) != 3 {
		t.Fatalf("expected 2 A2UI buttons + Open in Fleet link button, got %+v", btns1)
	}
	cid1, _ := btns1[0].(map[string]any)["custom_id"].(string)
	if !strings.HasPrefix(cid1, "fleet_choice:") {
		t.Fatalf("expected fleet_choice custom_id on A2UI button, got %q", cid1)
	}

	if _, _, err := eng.EnqueueUserMessage("general", "show incident filter", ""); err != nil {
		t.Fatal(err)
	}
	post2 := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return strings.Contains(c, "Interactive filter ready.")
	})
	embeds2, _ := post2.Payload["embeds"].([]any)
	if len(embeds2) != 1 || !strings.Contains(fmt.Sprint(embeds2[0]), "open in Fleet Console") {
		t.Fatalf("expected Open in Fleet prompt inside embed for form A2UI surface, got %+v", embeds2)
	}
	comps2, _ := post2.Payload["components"].([]any)
	if len(comps2) != 1 {
		t.Fatalf("expected 1 link button row for form A2UI surface, got %+v", post2.Payload["components"])
	}
	btns2 := comps2[0].(map[string]any)["components"].([]any)
	if len(btns2) != 1 || btns2[0].(map[string]any)["label"] != "Open in Fleet" {
		t.Fatalf("expected only Open in Fleet link button when A2UI has inputs, got %+v", btns2)
	}
}

func TestDiscordSuggestPingsConditionalBriefingAndDismiss(t *testing.T) {
	t.Parallel()
	discCfg := DiscordConfig{}
	eventsCfg := EventsConfig{
		Timezone:        "UTC",
		QuietHoursStart: "23:00",
		QuietHoursEnd:   "07:00",
	}
	daytime := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	nighttime := time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)

	if !shouldSendDiscordPingForTurnCore(discCfg, eventsCfg, turnOptions{TriggerSource: "event_batch", ProactiveDecision: "suggest"}, "Item needs check", nil, false, daytime, false) {
		t.Fatal("expected suggest turn outside quiet hours to ping #pings")
	}
	if shouldSendDiscordPingForTurnCore(discCfg, eventsCfg, turnOptions{TriggerSource: "event_batch", ProactiveDecision: "suggest"}, "Item needs check", nil, false, nighttime, false) {
		t.Fatal("expected suggest turn during quiet hours not to ping #pings")
	}
	if shouldSendDiscordPingForTurnCore(discCfg, eventsCfg, turnOptions{TriggerSource: "event_batch", ProactiveDecision: "quiet_prep"}, "Checked logs", nil, false, daytime, false) {
		t.Fatal("expected quiet_prep never to ping #pings")
	}
	if shouldSendDiscordPingForTurnCore(discCfg, eventsCfg, turnOptions{TriggerSource: "event_digest"}, "Digest: main CI passed, no action needed.", nil, false, daytime, false) {
		t.Fatal("expected FYI-only event_digest not to ping #pings")
	}
	if !shouldSendDiscordPingForTurnCore(discCfg, eventsCfg, turnOptions{TriggerSource: "event_digest"}, "Action needed: review PR #42", nil, false, daytime, false) {
		t.Fatal("expected affirmative 'Action needed' event_digest to ping #pings")
	}
	if !shouldSendDiscordPingForTurnCore(discCfg, eventsCfg, turnOptions{TriggerSource: "event_digest"}, "Morning briefing\n\nNeeds your attention\n- Reply to Martin", nil, false, daytime, false) {
		t.Fatal("expected actionable event_digest to ping #pings")
	}
	if shouldSendDiscordPingForTurnCore(discCfg, eventsCfg, turnOptions{TriggerSource: "event_digest"}, "Morning briefing\n\nNeeds your attention", nil, false, nighttime, false) {
		t.Fatal("expected actionable event_digest suppressed during quiet hours")
	}

	disc := newMockDiscordServer(t)
	defer disc.Close()

	eng, _ := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}, disc)

	cfg := eng.Config()
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "00:00"
	cfg.Events.QuietHoursEnd = "00:00"
	cfg.Events.Alerting.DefaultPolicy.DiscordPing = "smart"
	cfg.Discord.Channels["work"] = "666666666666666666"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	eng.Start(t.Context())
	select {
	case <-disc.identified:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Discord Gateway Identify")
	}

	opsCh, err := eng.store.UpsertChannel("work", "#work", "Work", "")
	if err != nil {
		t.Fatal(err)
	}
	top, err := eng.store.CreateTopic(Topic{
		ChannelID:    opsCh.ID,
		ContextEpoch: opsCh.ContextEpoch,
		Title:        "Martin Kess DM",
		Status:       TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	widgets := []WidgetPayload{{
		Kind: "choices",
		Data: map[string]any{"choices": []any{
			map[string]any{"label": "Draft reply", "value": "Draft a reply"},
			map[string]any{"label": "Snooze 4h", "value": "Snooze for 4h"},
		}},
	}}
	msg, err := eng.store.AppendMessage(Message{
		ChannelID:    opsCh.ID,
		ContextEpoch: opsCh.ContextEpoch,
		TopicID:      top.ID,
		Role:         "assistant",
		Content:      "Martin Kess DM needs your reply.",
		Widgets:      widgets,
	})
	if err != nil {
		t.Fatal(err)
	}
	needsUser := true
	if _, err := eng.store.UpdateTopic(top.ID, TopicPatch{NeedsUser: &needsUser}); err != nil {
		t.Fatal(err)
	}

	// First suggest turn notifies loudly in #work with choices + Dismiss + Open in Fleet.
	eng.mirrorTurnToDiscord(t.Context(), eng.Config(), opsCh, turnOptions{
		TopicID:           top.ID,
		TriggerSource:     "event_batch",
		ProactiveDecision: "suggest",
	}, msg.ID, msg.Content, widgets)

	pingPost := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return p.ChannelID == "666666666666666666" && strings.Contains(c, "Martin Kess DM needs your reply.")
	})
	if flags, _ := pingPost.Payload["flags"].(float64); int(flags) != 0 {
		t.Fatalf("expected first suggest turn loud (no flags: 4096), got %v", pingPost.Payload["flags"])
	}
	comps, _ := pingPost.Payload["components"].([]any)
	if len(comps) != 2 {
		t.Fatalf("expected 2 component rows on #work card (choices + dismiss/link), got %+v", pingPost.Payload["components"])
	}
	row2Btns := comps[1].(map[string]any)["components"].([]any)
	if len(row2Btns) != 2 || row2Btns[0].(map[string]any)["label"] != "Dismiss" {
		t.Fatalf("expected [Dismiss, Open in Fleet] in row 2, got %+v", row2Btns)
	}
	dismissID, _ := row2Btns[0].(map[string]any)["custom_id"].(string)
	if dismissID != "fleet_dismiss:"+top.ID {
		t.Fatalf("expected fleet_dismiss:%s custom_id, got %q", top.ID, dismissID)
	}

	// Turn alert override silent posts silently with flags: 4096.
	eng.mirrorTurnToDiscord(t.Context(), eng.Config(), opsCh, turnOptions{
		TopicID:           top.ID,
		TriggerSource:     "event_batch",
		ProactiveDecision: "suggest",
		TurnAlert:         &TurnAlertOverride{Level: "silent", Reason: "quiet_update"},
	}, msg.ID, "Second suggest item.", widgets)
	silentPost := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return p.ChannelID == "666666666666666666" && strings.Contains(c, "Second suggest item.")
	})
	if flags, _ := silentPost.Payload["flags"].(float64); int(flags) != discordFlagSuppressNotifications {
		t.Fatalf("expected silent turn alert override (flags: 4096), got %v", silentPost.Payload["flags"])
	}

	// Clicking Dismiss marks topic done, clears needs_user, and updates Discord message (type 7).
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "INTERACTION_CREATE", "s": 2,
		"d": map[string]any{
			"id": "inter-dismiss-1", "type": 3, "token": "tok-dismiss",
			"channel_id": "666666666666666666",
			"message": map[string]any{
				"content": "Martin Kess DM needs your reply.",
				"embeds":  []any{map[string]any{"description": "Martin asks about MTO"}},
			},
			"user": map[string]any{"id": "222222222222222222"},
			"data": map[string]any{"custom_id": dismissID},
		},
	})
	var cb recordedDiscordInteractionResp
	select {
	case cb = <-disc.interCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for dismiss interaction callback")
	}
	if int(cb.Payload["type"].(float64)) != 7 {
		t.Fatalf("expected type 7 UPDATE_MESSAGE on dismiss, got %+v", cb.Payload)
	}
	dataMap, _ := cb.Payload["data"].(map[string]any)
	updComps, _ := dataMap["components"].([]any)
	if len(updComps) != 1 {
		t.Fatalf("expected single link-only row after dismiss, got %+v", updComps)
	}
	updBtns := updComps[0].(map[string]any)["components"].([]any)
	if len(updBtns) != 1 || updBtns[0].(map[string]any)["label"] != "Open in Fleet" {
		t.Fatalf("expected only Open in Fleet button after dismiss, got %+v", updBtns)
	}
	gotTop, err := eng.store.GetTopic(top.ID)
	if err != nil || gotTop.Status != TopicStatusDone || gotTop.NeedsUser {
		t.Fatalf("expected topic marked done with NeedsUser=false after dismiss, got %+v (err=%v)", gotTop, err)
	}
}

func TestDiscordPingEventRulesAndSnoozeMuteButtons(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	eng, _ := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}, disc)
	cfg := eng.Config()
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Alerting.DefaultPolicy.DiscordPing = "smart"
	cfg.Discord.Enabled = true
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "00:00"
	cfg.Events.QuietHoursEnd = "00:00"
	cfg.Discord.AuthorizedUserID = "222222222222222222"
	cfg.Discord.Channels = map[string]string{"work": "666666666666666666"}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	eng.Start(t.Context())
	defer eng.Stop()
	select {
	case <-disc.identified:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Discord Gateway Identify")
	}

	// 1. Ping routing rules: agent.transition pings, fyi does not.
	daytime := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	if !shouldSendDiscordPingForTurnCore(cfg.Discord, cfg.Events, turnOptions{TriggerSource: "event", EventType: "agent.transition"}, "Stuck", nil, false, daytime, false) {
		t.Fatal("expected agent.transition event turn to trigger Discord ping")
	}
	if shouldSendDiscordPingForTurnCore(cfg.Discord, cfg.Events, turnOptions{TriggerSource: "event_batch", ProactiveDecision: "fyi"}, "FYI", nil, false, daytime, false) {
		t.Fatal("expected fyi batch not to trigger Discord ping")
	}

	// 2. Topic with Slack binding gets Snooze 4h and Mute buttons in Discord ping.
	opsCh, _ := eng.store.UpsertChannel("work", "#work", "Work", "")
	top, err := eng.store.CreateTopic(Topic{
		ChannelID:    opsCh.ID,
		ContextEpoch: opsCh.ContextEpoch,
		Title:        "Slack triage",
		Status:       TopicStatusOngoing,
		NeedsUser:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = eng.store.UpsertTopicBinding(TopicBinding{
		TopicID:   top.ID,
		Provider:  "slack",
		Account:   "work",
		ChannelID: "C500",
		RootTS:    "10.1",
		LastTS:    "10.1",
	})
	msg, _ := eng.store.AppendMessage(Message{
		ChannelID: opsCh.ID, ContextEpoch: opsCh.ContextEpoch, TopicID: top.ID,
		Role: "assistant", Content: "Needs reply in #eng.",
	})
	eng.mirrorTurnToDiscord(t.Context(), eng.Config(), opsCh, turnOptions{
		TopicID:           top.ID,
		TriggerSource:     "event_batch",
		ProactiveDecision: "suggest",
	}, msg.ID, "Needs reply in #eng.", nil)

	pingPost := waitForPost(t, disc.postCh, 5*time.Second, func(p recordedDiscordPost) bool {
		c, _ := p.Payload["content"].(string)
		return p.ChannelID == cfg.Discord.Channels["work"] && strings.Contains(c, "Needs reply in #eng.")
	})
	if flags, _ := pingPost.Payload["flags"].(float64); int(flags) != 0 {
		t.Fatalf("expected loud notification without flags: 4096, got %v", pingPost.Payload["flags"])
	}
	comps, _ := pingPost.Payload["components"].([]any)
	if len(comps) == 0 {
		t.Fatalf("expected action row components on post, got %+v", pingPost.Payload)
	}
	btns := comps[0].(map[string]any)["components"].([]any)
	var snoozeID, muteID string
	for _, rawBtn := range btns {
		bm := rawBtn.(map[string]any)
		cid, _ := bm["custom_id"].(string)
		if strings.HasPrefix(cid, "fleet_snooze:") {
			snoozeID = cid
		}
		if strings.HasPrefix(cid, "fleet_mute:") {
			muteID = cid
		}
	}
	if snoozeID == "" || muteID == "" {
		t.Fatalf("expected fleet_snooze and fleet_mute buttons on channel notification, got %+v", btns)
	}

	// Clicking Snooze 4h clears needs_user and adds a timed mute rule.
	_ = disc.SendGatewayJSON(map[string]any{
		"op": 0, "t": "INTERACTION_CREATE", "s": 2,
		"d": map[string]any{
			"id": "inter-snooze-1", "type": 3, "token": "tok-snooze",
			"channel_id": cfg.Discord.Channels["work"],
			"message":    map[string]any{"content": "Needs reply in #eng."},
			"user":       map[string]any{"id": "222222222222222222"},
			"data":       map[string]any{"custom_id": snoozeID},
		},
	})
	select {
	case cb := <-disc.interCh:
		if int(cb.Payload["type"].(float64)) != 7 {
			t.Fatalf("expected type 7 UPDATE_MESSAGE on snooze, got %+v", cb.Payload)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for snooze callback")
	}
	gotTop, _ := eng.store.GetTopic(top.ID)
	allRules, _ := eng.store.ListTriageRules()
	var userRules []TriageRule
	for _, r := range allRules {
		if r.Origin == TriageRuleOriginUser {
			userRules = append(userRules, r)
		}
	}
	if gotTop.NeedsUser || gotTop.DeferredUntil == "" || len(userRules) != 0 {
		t.Fatalf("expected snooze to clear NeedsUser, set DeferredUntil, and add no mute rule, got topic=%+v rules=%+v", gotTop, userRules)
	}
}

func TestSyncDiscordSkipsDeletedChannel(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	if _, err := eng.store.UpsertChannel("custom-ops", "#custom-ops", "Custom", ""); err != nil {
		t.Fatal(err)
	}
	if err := eng.DeleteChannel(t.Context(), "custom-ops"); err != nil {
		t.Fatalf("DeleteChannel(custom-ops) failed: %v", err)
	}
	nextMap := map[string]string{}
	res := &DiscordSyncResult{}
	eng.syncDiscordToFleet("cat-1", []discordChannel{
		{ID: "disc-brief", Name: "custom-ops", Type: 0, ParentID: "cat-1", Topic: "Old custom-ops"},
		{ID: "disc-work", Name: "alerts", Type: 0, ParentID: "cat-1", Topic: "Alerts triage"},
		{ID: "disc-pings", Name: "pings", Type: 0, ParentID: "cat-1", Topic: "Legacy pings"},
	}, nextMap, res)

	if nextMap["custom-ops"] != "" {
		t.Fatalf("expected deleted custom-ops skipped from Discord import, got %+v", nextMap)
	}
	if _, err := eng.store.GetChannel("custom-ops"); err == nil {
		t.Fatalf("expected custom-ops not recreated in assistant store")
	}
	if nextMap["alerts"] != "disc-work" {
		t.Fatalf("expected non-deleted alerts channel imported from Discord, got %+v", nextMap)
	}
	if nextMap["pings"] != "" {
		t.Fatalf("expected legacy #pings skipped from Discord import, got %+v", nextMap)
	}
	if _, err := eng.store.GetChannel("pings"); err == nil {
		t.Fatalf("expected legacy #pings not created in assistant store")
	}
}

func TestDiscordMultiChunkLoudReplyOnlyNotifiesFirstChunk(t *testing.T) {
	t.Parallel()
	disc := newMockDiscordServer(t)
	defer disc.Close()

	eng, cfg := setupDiscordTestEngine(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}, disc)

	ch, err := eng.store.GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	longBody := strings.Repeat("Build step detail line that repeats to exceed Discord 1900-char chunking.\n", 35)
	msg, err := eng.store.AppendMessage(Message{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Role:         "assistant",
		Content:      longBody,
	})
	if err != nil {
		t.Fatal(err)
	}

	notified := eng.mirrorTurnToDiscord(t.Context(), cfg, *ch, turnOptions{
		TriggerSource:   "web",
		TriggerUserText: "run full diagnostic report",
		NotifyOnDone:    true,
	}, msg.ID, longBody, nil)
	if !notified {
		t.Fatal("expected NotifyOnDone multi-chunk turn to report notified=true")
	}

	var posts []recordedDiscordPost
	deadline := time.After(3 * time.Second)
	for len(posts) < 3 {
		select {
		case p := <-disc.postCh:
			if p.ChannelID == cfg.Discord.Channels["general"] {
				posts = append(posts, p)
			}
		case <-deadline:
			t.Fatalf("expected quote + >=2 chunks, got %d posts", len(posts))
		}
	}
	// First post is the mirrored web prompt quote (always silent 4096).
	if quoteFlags, _ := posts[0].Payload["flags"].(float64); int(quoteFlags) != discordFlagSuppressNotifications {
		t.Fatalf("expected prompt quote flags=%d, got %v", discordFlagSuppressNotifications, posts[0].Payload["flags"])
	}
	// Chunk 0 omits flags (loud), while Chunk 1+ carry flags: 4096 so multi-chunk replies buzz once.
	if _, hasFlags := posts[1].Payload["flags"]; hasFlags {
		t.Fatalf("expected chunk 0 to omit flags (loud), got %v", posts[1].Payload["flags"])
	}
	for i := 2; i < len(posts); i++ {
		if f, _ := posts[i].Payload["flags"].(float64); int(f) != discordFlagSuppressNotifications {
			t.Fatalf("expected chunk %d to carry flags=%d, got %v", i-1, discordFlagSuppressNotifications, posts[i].Payload["flags"])
		}
	}
}

func TestBuildApprovalDiscordPayloadIncludesUntrustedEventField(t *testing.T) {
	t.Parallel()
	payload := buildApprovalDiscordPayload(Approval{
		ID:              "apr-disc-1",
		ChannelID:       "general",
		ToolName:        "mcp__github__create_issue",
		Summary:         "Create issue",
		RiskLevel:       "external",
		UntrustedTurn:   true,
		UntrustedEvents: []UntrustedEventRef{{Source: "plugin:slacker", Type: "slack.message", Actor: "U123"}},
	}, "")
	embeds, _ := payload["embeds"].([]map[string]any)
	if len(embeds) != 1 {
		t.Fatalf("expected 1 embed, got %+v", payload["embeds"])
	}
	fields, _ := embeds[0]["fields"].([]map[string]any)
	foundField := false
	for _, f := range fields {
		if f["name"] == "Untrusted Event" {
			val, _ := f["value"].(string)
			if strings.Contains(val, "plugin:slacker · slack.message (actor: U123)") {
				foundField = true
			}
		}
	}
	if !foundField {
		t.Fatalf("expected Untrusted Event embed field, got %+v", fields)
	}
	rows, _ := payload["components"].([]map[string]any)
	if len(rows) != 1 {
		t.Fatalf("expected 1 button row, got %+v", payload["components"])
	}
	btns, _ := rows[0]["components"].([]map[string]any)
	if len(btns) != 2 || btns[0]["label"] != "Approve (once)" || btns[1]["label"] != "Deny" {
		t.Fatalf("expected once-only Approve (once) / Deny buttons on Discord untrusted approval, got %+v", btns)
	}
}
