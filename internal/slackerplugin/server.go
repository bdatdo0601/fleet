package slackerplugin

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/version"
)

//go:embed ui/*
var uiFiles embed.FS

// PluginServer hosts HTTP, SSE, MCP, webhook, and standalone Web UI routes for builtin:slacker.
type PluginServer struct {
	store    *Store
	slack    *SlackClient
	hub      *ListenerHub
	resolver *IdentityResolver
	version  string
	nowFn    func() time.Time
	mux      *http.ServeMux
}

// NewPluginServer builds a PluginServer wired to store, slack client, and listener hub.
func NewPluginServer(store *Store, slack *SlackClient, hub *ListenerHub, ver string) *PluginServer {
	if slack == nil {
		slack = &SlackClient{}
	}
	if hub == nil {
		hub = NewListenerHub(store, slack, nil, nil, nil, 0)
	}
	res := hub.resolver
	if res == nil {
		res = NewIdentityResolver(store, slack)
	}
	ps := &PluginServer{
		store:    store,
		slack:    slack,
		hub:      hub,
		resolver: res,
		version:  cmp.Or(strings.TrimSpace(ver), version.Version, "dev"),
		nowFn:    time.Now,
		mux:      http.NewServeMux(),
	}
	ps.registerRoutes()
	return ps
}

func (s *PluginServer) identityResolver() *IdentityResolver {
	if s.resolver != nil {
		return s.resolver
	}
	if s.hub != nil && s.hub.resolver != nil {
		return s.hub.resolver
	}
	return NewIdentityResolver(s.store, s.slack)
}

// Handler returns the HTTP handler for PluginServer, enforcing X-Fleet-Identity on UI/API routes when configured.
func (s *PluginServer) Handler() http.Handler {
	wrapped, err := auth.WrapPluginAuthFromEnv(s.mux, "/healthz", "/mcp", "/webhooks/fleet", "/webhooks/slack", "/events/stream")
	if err != nil {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
		})
	}
	return wrapped
}

func rejectProxiedControlRequest(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if auth.IsProxiedRequest(r) {
			http.Error(w, "forbidden: loopback control endpoint", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}

func parseMCPCaller(r *http.Request) mcpCaller {
	if _, pub, err := auth.LoadPluginAuthFromEnv(); err == nil && len(pub) == ed25519.PublicKeySize {
		if claims, present, vErr := auth.VerifyIdentityHeader(r, pub, time.Now().UTC()); present {
			if vErr != nil {
				return mcpCaller{}
			}
			group := strings.ToLower(strings.TrimSpace(claims.Device.Group))
			return mcpCaller{
				Name:    strings.TrimSpace(claims.Device.Name),
				Group:   group,
				Profile: strings.TrimSpace(claims.Device.Profile),
				IsAdmin: group == "admin",
			}
		}
	}
	if auth.IsProxiedRequest(r) {
		return mcpCaller{}
	}
	name := cmp.Or(strings.TrimSpace(r.Header.Get("X-Fleet-Device")), strings.TrimSpace(r.Header.Get("X-Fleet-Caller-Name")))
	group := strings.ToLower(cmp.Or(strings.TrimSpace(r.Header.Get("X-Fleet-Group")), strings.TrimSpace(r.Header.Get("X-Fleet-Caller-Group"))))
	profile := cmp.Or(strings.TrimSpace(r.Header.Get("X-Fleet-Profile")), strings.TrimSpace(r.Header.Get("X-Fleet-Caller-Profile")))
	principal := strings.ToLower(strings.TrimSpace(r.Header.Get("X-Fleet-Principal")))
	isAdmin := group == "admin" || strings.HasPrefix(principal, "admin:") || strings.HasPrefix(principal, "assistant:")
	return mcpCaller{
		Name:    name,
		Group:   group,
		Kind:    cmp.Or(principal, strings.TrimSpace(r.Header.Get("X-Fleet-Caller-Kind"))),
		Profile: profile,
		IsAdmin: isAdmin,
	}
}

func requireSlackerMCPAuth(w http.ResponseWriter, r *http.Request) bool {
	required, pub, authErr := auth.LoadPluginAuthFromEnv()
	if authErr != nil {
		http.Error(w, authErr.Error(), http.StatusServiceUnavailable)
		return false
	}
	if required && (auth.IsProxiedRequest(r) || strings.TrimSpace(r.Header.Get(auth.HeaderIdentity)) != "") {
		claims, present, vErr := auth.VerifyIdentityHeader(r, pub, time.Now().UTC())
		if !present || vErr != nil || claims.Device.Name == "" {
			http.Error(w, "unauthorized: valid X-Fleet-Identity required", http.StatusUnauthorized)
			return false
		}
	}
	return true
}

func (s *PluginServer) registerRoutes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /events/stream", rejectProxiedControlRequest(s.handleEventsStream))
	s.mux.HandleFunc("POST /webhooks/fleet", rejectProxiedControlRequest(s.handleFleetWebhook))
	s.mux.HandleFunc("POST /webhooks/slack", s.handleSlackWebhook)
	s.mux.HandleFunc("POST /mcp", s.handleMCP)

	s.mux.HandleFunc("GET /api/status", s.handleAPIStatus)
	s.mux.HandleFunc("GET /api/accounts", s.handleAPIAccounts)
	s.mux.HandleFunc("PATCH /api/accounts/{id}", s.handleAPIPatchAccount)
	s.mux.HandleFunc("DELETE /api/accounts/{id}", s.handleAPIDeleteAccount)
	s.mux.HandleFunc("POST /api/accounts/{id}/verify", s.handleAPIVerifyAccount)
	s.mux.HandleFunc("GET /api/channels", s.handleAPIChannels)
	s.mux.HandleFunc("GET /api/mappings", s.handleAPIMappings)
	s.mux.HandleFunc("POST /api/mappings/channels", s.handleAPIUpsertChannel)
	s.mux.HandleFunc("DELETE /api/mappings/channels", s.handleAPIDeleteChannel)
	s.mux.HandleFunc("POST /api/mappings/emojis", s.handleAPIUpsertEmoji)
	s.mux.HandleFunc("DELETE /api/mappings/emojis", s.handleAPIDeleteEmoji)
	s.mux.HandleFunc("GET /api/manifest", s.handleAPIManifest)

	sub, _ := fs.Sub(uiFiles, "ui")
	s.mux.Handle("GET /", http.FileServerFS(sub))
}

// Run starts the builtin:slacker plugin runtime (Socket Mode hub + loopback HTTP/MCP/SSE/UI server)
// and shuts down cleanly when ctx is canceled.
func Run(ctx context.Context) error {
	dataDir := cmp.Or(strings.TrimSpace(os.Getenv("DATA_DIR")), plugins.PluginDataDir(PluginName))
	dbPath := filepath.Join(dataDir, "slacker.db")
	store, err := Open(dbPath)
	if err != nil {
		return fmt.Errorf("open slacker.db: %w", err)
	}
	defer func() { _ = store.Close() }()

	tokens := LoadTokensFromEnv(os.Getenv)
	if err := SyncEnvAccounts(store, tokens); err != nil {
		return fmt.Errorf("sync env accounts: %w", err)
	}

	slack := &SlackClient{BaseURL: strings.TrimSpace(os.Getenv("FLEET_SLACK_API_URL"))}
	hub := NewListenerHub(store, slack, tokens, nil, os.Stderr, 0)
	srv := NewPluginServer(store, slack, hub, version.Version)

	host := cmp.Or(strings.TrimSpace(os.Getenv("HOST")), "127.0.0.1")
	port := cmp.Or(strings.TrimSpace(os.Getenv("PORT")), strconv.Itoa(DefaultPort))
	addr := host + ":" + port

	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	hubCtx, cancelHub := context.WithCancel(ctx)
	var hubWg sync.WaitGroup
	defer func() {
		cancelHub()
		hubWg.Wait()
	}()
	hubWg.Go(func() {
		hub.Run(hubCtx)
	})

	errCh := make(chan error, 1)
	go func() {
		if lErr := httpSrv.ListenAndServe(); lErr != nil && !errors.Is(lErr, http.ErrServerClosed) {
			errCh <- lErr
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		cancelHub()
		hubWg.Wait()
		shCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shCtx)
		return <-errCh
	case err := <-errCh:
		cancelHub()
		hubWg.Wait()
		return err
	}
}

func (s *PluginServer) handleHealthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "plugin": PluginName, "version": s.version})
}

func (s *PluginServer) handleEventsStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	cursor := int64(0)
	if rawCursor := cmp.Or(strings.TrimSpace(r.URL.Query().Get("cursor")), strings.TrimSpace(r.Header.Get("Last-Event-ID"))); rawCursor != "" {
		if parsed, err := strconv.ParseInt(rawCursor, 10, 64); err == nil && parsed >= 0 {
			cursor = parsed
		}
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	wakeCh, unsub := s.store.SubscribeEvents()
	defer unsub()

	sendBatch := func() bool {
		batch, err := s.store.ListEventsAfter(cursor, 200)
		if err != nil {
			return false
		}
		for _, rec := range batch {
			b, mErr := json.Marshal(rec.Event)
			if mErr != nil {
				continue
			}
			if _, wErr := fmt.Fprintf(w, "id: %d\ndata: %s\n\n", rec.Seq, b); wErr != nil {
				return false
			}
			cursor = rec.Seq
		}
		flusher.Flush()
		return true
	}

	if !sendBatch() {
		return
	}
	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-wakeCh:
			if !sendBatch() {
				return
			}
		case <-heartbeat.C:
			if _, wErr := fmt.Fprint(w, ": ping\n\n"); wErr != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *PluginServer) handleFleetWebhook(w http.ResponseWriter, r *http.Request) {
	var ev events.Event
	if err := json.NewDecoder(io.LimitReader(r.Body, 1024*1024)).Decode(&ev); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid event payload: "+err.Error())
		return
	}
	switch ev.Type {
	case "topic.binding.upserted":
		entityProv, entityAcct, entityCh, entityThread := "", "", "", ""
		if ev.Entity != nil {
			entityProv = ev.Entity.Provider
			entityAcct = ev.Entity.Account
			entityCh = ev.Entity.ChannelID
			entityThread = ev.Entity.ThreadID
		}
		prov := strings.ToLower(cmp.Or(strings.TrimSpace(strArg(ev.Payload, "provider")), strings.TrimSpace(entityProv)))
		if prov != "" && prov != "slack" {
			writeJSON(w, http.StatusOK, map[string]any{"ignored": true})
			return
		}
		threadTS := cmp.Or(strings.TrimSpace(strArg(ev.Payload, "thread_id")), strings.TrimSpace(strArg(ev.Payload, "thread_ts")), strings.TrimSpace(entityThread))
		tc := TrackedContext{
			Account:     cmp.Or(strings.TrimSpace(strArg(ev.Payload, "account")), strings.TrimSpace(entityAcct), DefaultAccountID),
			ChannelID:   cmp.Or(strings.TrimSpace(strArg(ev.Payload, "channel_id")), strings.TrimSpace(entityCh)),
			ChannelType: strings.TrimSpace(strArg(ev.Payload, "channel_type")),
			ThreadTS:    threadTS,
			RootTS:      cmp.Or(strings.TrimSpace(strArg(ev.Payload, "root_id")), strings.TrimSpace(strArg(ev.Payload, "root_ts")), threadTS),
			TopicID:     strings.TrimSpace(strArg(ev.Payload, "topic_id")),
		}
		if tc.ChannelID != "" {
			if err := s.store.UpsertTrackedContext(tc); err != nil {
				writeJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			s.hub.RefreshTrackedFromStore()
		}
	case "topic.binding.closed":
		topicID := strings.TrimSpace(strArg(ev.Payload, "topic_id"))
		if topicID != "" {
			if err := s.store.DeleteTrackedContextsByTopic(topicID); err != nil {
				writeJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}
			s.hub.RefreshTrackedFromStore()
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *PluginServer) verifySlackSignature(tsHeader, sigHeader string, rawBody []byte, teamID string) (AccountRuntime, bool) {
	ts, err := strconv.ParseInt(strings.TrimSpace(tsHeader), 10, 64)
	if err != nil {
		return AccountRuntime{}, false
	}
	diff := s.nowFn().Unix() - ts
	if diff < 0 {
		diff = -diff
	}
	if diff > 300 {
		return AccountRuntime{}, false
	}
	sigHex, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(sigHeader)), "v0=")
	if !ok || sigHex == "" {
		return AccountRuntime{}, false
	}
	gotSig, err := hex.DecodeString(sigHex)
	if err != nil {
		return AccountRuntime{}, false
	}

	metas, err := s.store.ListAccounts()
	if err != nil {
		return AccountRuntime{}, false
	}
	runtimes := MergeAccountRuntimes(metas, s.hub.TokensSnapshot())
	baseString := "v0:" + strings.TrimSpace(tsHeader) + ":" + string(rawBody)

	// Try matching teamID account first, then any configured signing secret.
	for pass := range 2 {
		for _, rt := range runtimes {
			if rt.Tokens.SigningSecret == "" {
				continue
			}
			if pass == 0 && (teamID == "" || rt.TeamID != teamID) {
				continue
			}
			mac := hmac.New(sha256.New, []byte(rt.Tokens.SigningSecret))
			_, _ = mac.Write([]byte(baseString))
			want := mac.Sum(nil)
			if hmac.Equal(gotSig, want) {
				return rt, true
			}
		}
	}
	return AccountRuntime{}, false
}

func (s *PluginServer) handleSlackWebhook(w http.ResponseWriter, r *http.Request) {
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 2*1024*1024))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "failed to read webhook body")
		return
	}
	var peek struct {
		Type      string `json:"type"`
		Challenge string `json:"challenge"`
		TeamID    string `json:"team_id"`
	}
	if err := json.Unmarshal(rawBody, &peek); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid Slack webhook JSON")
		return
	}
	rt, ok := s.verifySlackSignature(
		r.Header.Get("X-Slack-Request-Timestamp"),
		r.Header.Get("X-Slack-Signature"),
		rawBody,
		peek.TeamID,
	)
	if !ok {
		writeJSONError(w, http.StatusUnauthorized, "invalid Slack webhook signature or expired timestamp")
		return
	}
	if peek.Type == "url_verification" {
		writeJSON(w, http.StatusOK, map[string]any{"challenge": peek.Challenge})
		return
	}
	if peek.Type == "event_callback" {
		if _, pErr := s.hub.ProcessEnvelope(r.Context(), rt, socketEnvelope{
			Type:    "events_api",
			Payload: rawBody,
		}); pErr != nil {
			writeJSONError(w, http.StatusInternalServerError, pErr.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *PluginServer) buildStatusPayload() (map[string]any, error) {
	metas, err := s.store.ListAccounts()
	if err != nil {
		return nil, err
	}
	runtimes := MergeAccountRuntimes(metas, s.hub.TokensSnapshot())
	views := make([]AccountView, 0, len(runtimes))
	for _, rt := range runtimes {
		views = append(views, rt.View())
	}
	rtStatus, err := s.store.ListRuntimes()
	if err != nil {
		return nil, err
	}
	channels, _ := s.store.ListChannels("")
	emojis, _ := s.store.ListEmojis()
	tracked, _ := s.store.ListTrackedContexts()
	return map[string]any{
		"plugin":           PluginName,
		"version":          s.version,
		"accounts":         views,
		"runtimes":         rtStatus,
		"channels_count":   len(channels),
		"emojis_count":     len(emojis),
		"tracked_count":    len(tracked),
		"tracked_contexts": tracked,
	}, nil
}

func (s *PluginServer) handleAPIStatus(w http.ResponseWriter, _ *http.Request) {
	payload, err := s.buildStatusPayload()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, payload)
}

func (s *PluginServer) handleAPIAccounts(w http.ResponseWriter, _ *http.Request) {
	metas, err := s.store.ListAccounts()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	runtimes := MergeAccountRuntimes(metas, s.hub.TokensSnapshot())
	views := make([]AccountView, 0, len(runtimes))
	for _, rt := range runtimes {
		views = append(views, rt.View())
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": views})
}

func (s *PluginServer) handleAPIPatchAccount(w http.ResponseWriter, r *http.Request) {
	id, err := NormalizeAccountID(r.PathValue("id"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	var body struct {
		Enabled           *bool   `json:"enabled"`
		AuthorizedUserID  *string `json:"authorized_user_id"`
		AuthorizedUser    *string `json:"authorized_user"`
		AllowUnmappedSend *bool   `json:"allow_unmapped_send"`
		AllowSelfEvents   *bool   `json:"allow_self_events"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 128*1024)).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	cur, ok, err := s.store.GetAccount(id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		cur = AccountMeta{ID: id, Enabled: true}
	}
	if body.Enabled != nil {
		cur.Enabled = *body.Enabled
	}
	if body.AuthorizedUserID != nil {
		cur.AuthorizedUserID = strings.TrimSpace(*body.AuthorizedUserID)
	}
	if body.AuthorizedUser != nil {
		cur.AuthorizedUser = strings.TrimSpace(*body.AuthorizedUser)
	}
	if body.AllowUnmappedSend != nil {
		cur.AllowUnmappedSend = *body.AllowUnmappedSend
	}
	if body.AllowSelfEvents != nil {
		cur.AllowSelfEvents = *body.AllowSelfEvents
	}
	if err := s.store.UpsertAccount(cur); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.hub.TriggerReconcile()
	tok := s.hub.TokensSnapshot()[id]
	tok.AccountID = id
	writeJSON(w, http.StatusOK, map[string]any{"account": AccountRuntime{AccountMeta: cur, Tokens: tok}.View()})
}

func (s *PluginServer) handleAPIDeleteAccount(w http.ResponseWriter, r *http.Request) {
	id, err := NormalizeAccountID(r.PathValue("id"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	deleted, err := s.store.DeleteAccount(id)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.hub.TriggerReconcile()
	writeJSON(w, http.StatusOK, map[string]any{"deleted": deleted})
}

func (s *PluginServer) handleAPIVerifyAccount(w http.ResponseWriter, r *http.Request) {
	id, err := NormalizeAccountID(r.PathValue("id"))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	rt, err := s.resolveAccount(id, "")
	if err != nil {
		writeSlackerError(w, err)
		return
	}
	meta := rt.AccountMeta
	if rt.Tokens.UserToken != "" {
		res, aErr := s.slack.AuthTest(r.Context(), rt.Tokens.UserToken)
		if aErr != nil {
			writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("user auth.test failed: %v", aErr))
			return
		}
		if meta.AuthorizedUserID == "" {
			meta.AuthorizedUserID = res.UserID
		}
		meta.AuthorizedUser = cmp.Or(meta.AuthorizedUser, res.User)
		meta.TeamID = cmp.Or(meta.TeamID, res.TeamID)
		meta.TeamName = cmp.Or(meta.TeamName, res.Team)
		if res.URL != "" {
			meta.TeamURL = cmp.Or(NormalizeTeamURL(res.URL), meta.TeamURL)
		}
	}
	if rt.Tokens.BotToken != "" {
		res, bErr := s.slack.AuthTest(r.Context(), rt.Tokens.BotToken)
		if bErr != nil {
			writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("bot auth.test failed: %v", bErr))
			return
		}
		meta.BotUserID = cmp.Or(res.UserID, meta.BotUserID)
		meta.BotUser = cmp.Or(res.User, meta.BotUser)
	}
	if rt.Tokens.AppToken != "" {
		if _, sErr := s.slack.OpenSocketURL(r.Context(), rt.Tokens.AppToken); sErr != nil {
			writeJSONError(w, http.StatusBadGateway, fmt.Sprintf("apps.connections.open failed: %v", sErr))
			return
		}
	}
	if err := s.store.UpsertAccount(meta); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.identityResolver().CacheAccountIdentities(meta)
	s.hub.TriggerReconcile()
	rt.AccountMeta = meta
	writeJSON(w, http.StatusOK, map[string]any{"account": rt.View()})
}

func (s *PluginServer) handleAPIChannels(w http.ResponseWriter, r *http.Request) {
	res, err := s.mcpListChannels(r.Context(), mcpCaller{IsAdmin: true, Name: "ui"}, map[string]any{
		"account":     r.URL.Query().Get("account"),
		"include_all": r.URL.Query().Get("include_all") == "true" || r.URL.Query().Get("include_all") == "1",
	})
	if err != nil {
		writeSlackerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *PluginServer) handleAPIMappings(w http.ResponseWriter, r *http.Request) {
	res, err := s.mcpListMappings(map[string]any{"account": r.URL.Query().Get("account")})
	if err != nil {
		writeSlackerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *PluginServer) handleAPIUpsertChannel(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(io.LimitReader(r.Body, 256*1024)).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, ok := body["channel"]; !ok {
		if cid, okID := body["channel_id"]; okID {
			body["channel"] = cid
		}
	}
	res, err := s.mcpSetChannelMapping(r.Context(), body)
	if err != nil {
		writeSlackerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *PluginServer) handleAPIDeleteChannel(w http.ResponseWriter, r *http.Request) {
	ch := cmp.Or(r.URL.Query().Get("channel_id"), r.URL.Query().Get("channel"))
	res, err := s.mcpDeleteChannelMapping(r.Context(), map[string]any{
		"account": r.URL.Query().Get("account"),
		"channel": ch,
	})
	if err != nil {
		writeSlackerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *PluginServer) handleAPIUpsertEmoji(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(io.LimitReader(r.Body, 64*1024)).Decode(&body); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	res, err := s.mcpSetEmojiMapping(body)
	if err != nil {
		writeSlackerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *PluginServer) handleAPIDeleteEmoji(w http.ResponseWriter, r *http.Request) {
	res, err := s.mcpDeleteEmojiMapping(map[string]any{"emoji": r.URL.Query().Get("emoji")})
	if err != nil {
		writeSlackerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *PluginServer) handleAPIManifest(w http.ResponseWriter, r *http.Request) {
	res, err := s.mcpGetManifest(map[string]any{"format": r.URL.Query().Get("format")})
	if err != nil {
		writeSlackerError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func writeSlackerError(w http.ResponseWriter, err error) {
	if se, ok := errors.AsType[*SlackerError](err); ok {
		writeJSONError(w, se.Status, se.Msg)
		return
	}
	writeJSONError(w, http.StatusBadRequest, err.Error())
}
