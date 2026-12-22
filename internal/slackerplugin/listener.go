package slackerplugin

import (
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	completedEventTTL  = 15 * time.Minute
	localTrackedTTL    = 4 * time.Hour
	maxEnvelopeWorkers = 16
)

type socketEnvelope struct {
	EnvelopeID string          `json:"envelope_id"`
	Type       string          `json:"type"`
	Payload    json.RawMessage `json:"payload"`
}

type eventsAPIPayload struct {
	EventID string `json:"event_id"`
	TeamID  string `json:"team_id"`
	Event   struct {
		Type            string            `json:"type"`
		Subtype         string            `json:"subtype"`
		User            string            `json:"user"`
		Username        string            `json:"username"`
		BotID           string            `json:"bot_id"`
		BotProfile      *SlackBotProfile  `json:"bot_profile"`
		Team            string            `json:"team"`
		SourceTeam      string            `json:"source_team"`
		UserTeam        string            `json:"user_team"`
		Channel         string            `json:"channel"`
		ChannelType     string            `json:"channel_type"`
		Files           []slackFile       `json:"files"`
		Attachments     []SlackAttachment `json:"attachments"`
		Blocks          []SlackBlock      `json:"blocks"`
		Text            string            `json:"text"`
		TS              string            `json:"ts"`
		ThreadTS        string            `json:"thread_ts"`
		DeletedTS       string            `json:"deleted_ts"`
		Reaction        string            `json:"reaction"`
		PreviousMessage struct {
			TS          string            `json:"ts"`
			ThreadTS    string            `json:"thread_ts"`
			User        string            `json:"user"`
			Username    string            `json:"username"`
			BotProfile  *SlackBotProfile  `json:"bot_profile"`
			Text        string            `json:"text"`
			Attachments []SlackAttachment `json:"attachments"`
			Blocks      []SlackBlock      `json:"blocks"`
		} `json:"previous_message"`
		Item struct {
			Type    string `json:"type"`
			Channel string `json:"channel"`
			TS      string `json:"ts"`
		} `json:"item"`
	} `json:"event"`
}

type localTrackedEntry struct {
	ctx       TrackedContext
	expiresAt time.Time
}

type trackedContextSet struct {
	mu     sync.RWMutex
	remote []TrackedContext
	local  map[string]localTrackedEntry
}

func newTrackedContextSet() *trackedContextSet {
	return &trackedContextSet{local: make(map[string]localTrackedEntry)}
}

func (s *trackedContextSet) SetRemote(list []TrackedContext) {
	if s == nil {
		return
	}
	cp := make([]TrackedContext, len(list))
	copy(cp, list)
	s.mu.Lock()
	s.remote = cp
	s.mu.Unlock()
}

func (s *trackedContextSet) AddLocal(tc TrackedContext) {
	if s == nil || strings.TrimSpace(tc.ChannelID) == "" {
		return
	}
	tc.Account = cmp.Or(strings.TrimSpace(tc.Account), DefaultAccountID)
	key := fmt.Sprintf("%s:%s:%s:%s", tc.Account, tc.ChannelID, tc.ThreadTS, tc.RootTS)
	now := time.Now()
	s.mu.Lock()
	if s.local == nil {
		s.local = make(map[string]localTrackedEntry)
	}
	for k, e := range s.local {
		if now.After(e.expiresAt) {
			delete(s.local, k)
		}
	}
	s.local[key] = localTrackedEntry{ctx: tc, expiresAt: now.Add(localTrackedTTL)}
	s.mu.Unlock()
}

func matchTrackedEntry(e TrackedContext, acctID, channelID, threadTS, msgTS string) bool {
	if cmp.Or(strings.TrimSpace(e.Account), DefaultAccountID) != acctID || e.ChannelID != channelID {
		return false
	}
	if threadTS != "" && (e.ThreadTS == threadTS || e.RootTS == threadTS) {
		return true
	}
	if msgTS != "" && (e.RootTS == msgTS || e.ThreadTS == msgTS) {
		return true
	}
	if e.ChannelType == "im" || e.ChannelType == "mpim" {
		return true
	}
	return e.ThreadTS == ""
}

func (s *trackedContextSet) Matches(acctID, channelID, threadTS, msgTS string) bool {
	if s == nil || strings.TrimSpace(channelID) == "" {
		return false
	}
	normAcct := cmp.Or(strings.TrimSpace(acctID), DefaultAccountID)
	now := time.Now()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, e := range s.remote {
		if matchTrackedEntry(e, normAcct, channelID, threadTS, msgTS) {
			return true
		}
	}
	for _, le := range s.local {
		if !now.After(le.expiresAt) && matchTrackedEntry(le.ctx, normAcct, channelID, threadTS, msgTS) {
			return true
		}
	}
	return false
}

type eventFlight struct {
	done      chan struct{}
	shouldACK bool
	err       error
}

type accountRunner struct {
	id        string
	appToken  string
	cancel    context.CancelFunc
	done      chan struct{}
	connected bool
}

// ListenerHub manages per-account Socket Mode WebSockets and writes normalized
// Slack & plugin.action events into Store's event_outbox.
type ListenerHub struct {
	store     *Store
	slack     *SlackClient
	resolver  *IdentityResolver
	tlsConfig *tls.Config
	stderr    io.Writer
	backoff   time.Duration
	tracked   *trackedContextSet

	tokMu  sync.RWMutex
	tokens map[string]AccountTokens

	mu      sync.Mutex
	runners map[string]*accountRunner

	evMu      sync.Mutex
	inFlight  map[string]*eventFlight
	completed map[string]time.Time
	sem       chan struct{}
	wg        sync.WaitGroup

	reconcileCh chan struct{}
}

// NewListenerHub constructs a ListenerHub backed by store and runtime tokens.
func NewListenerHub(store *Store, slack *SlackClient, tokens map[string]AccountTokens, tlsConfig *tls.Config, stderr io.Writer, backoff time.Duration) *ListenerHub {
	if slack == nil {
		slack = &SlackClient{}
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if backoff <= 0 {
		backoff = 2 * time.Second
	}
	return &ListenerHub{
		store:       store,
		slack:       slack,
		resolver:    NewIdentityResolver(store, slack),
		tlsConfig:   tlsConfig,
		stderr:      stderr,
		backoff:     backoff,
		tracked:     newTrackedContextSet(),
		tokens:      cloneTokensMap(tokens),
		runners:     make(map[string]*accountRunner),
		inFlight:    make(map[string]*eventFlight),
		completed:   make(map[string]time.Time),
		sem:         make(chan struct{}, maxEnvelopeWorkers),
		reconcileCh: make(chan struct{}, 1),
	}
}

// Run starts the reconcile loop and blocks until ctx is canceled.
func (h *ListenerHub) Run(ctx context.Context) {
	defer func() {
		h.stopAll()
		_ = h.store.UpsertRuntime("listener", os.Getpid(), false, "", "")
	}()
	h.emitTrackedPaths()
	h.reconcile(ctx)

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.reconcile(ctx)
		case <-h.reconcileCh:
			h.reconcile(ctx)
		}
	}
}

// TriggerReconcile wakes the hub reconcile loop after config/tracked edits.
func (h *ListenerHub) TriggerReconcile() {
	if h == nil || h.reconcileCh == nil {
		return
	}
	select {
	case h.reconcileCh <- struct{}{}:
	default:
	}
}

// RefreshTrackedFromStore reloads persisted tracked_contexts into memory.
func (h *ListenerHub) RefreshTrackedFromStore() {
	if h == nil || h.store == nil || h.tracked == nil {
		return
	}
	if list, err := h.store.ListTrackedContexts(); err == nil {
		h.tracked.SetRemote(list)
	}
}

func (h *ListenerHub) TokensSnapshot() map[string]AccountTokens {
	h.tokMu.RLock()
	defer h.tokMu.RUnlock()
	return maps.Clone(h.tokens)
}

func (h *ListenerHub) emitTrackedPaths() {
	if h == nil || h.store == nil {
		return
	}
	channels, err := h.store.ListChannels("")
	if err != nil {
		return
	}
	var entries []map[string]any
	for _, ch := range channels {
		if !ch.Enabled || strings.TrimSpace(ch.RepoPath) == "" {
			continue
		}
		entries = append(entries, map[string]any{
			"devices":   EffectiveChannelDevices(ch),
			"path":      ch.RepoPath,
			"repo_name": agents.RepoNameFromPath(ch.RepoPath),
		})
	}
	if len(entries) == 0 {
		return
	}
	_, _ = h.store.AppendEvent(events.Event{
		Type:      "plugin.action.tracked_paths",
		Severity:  "info",
		Source:    "plugin:" + PluginName,
		Subject:   "plugin:" + PluginName + ":tracked_paths",
		DedupeKey: fmt.Sprintf("slacker-paths:%d", time.Now().UnixNano()),
		Title:     "Slacker tracked repository paths",
		Payload:   map[string]any{"entries": entries},
	})
}

func (h *ListenerHub) hydrateAccountIdentity(ctx context.Context, rt AccountRuntime) {
	updated := rt.AccountMeta
	changed := false
	if rt.Tokens.UserToken != "" && (updated.AuthorizedUserID == "" || updated.TeamID == "" || updated.TeamURL == "") {
		aCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		res, err := h.slack.AuthTest(aCtx, rt.Tokens.UserToken)
		cancel()
		if err == nil {
			if updated.AuthorizedUserID == "" && res.UserID != "" {
				updated.AuthorizedUserID = res.UserID
				changed = true
			}
			if updated.AuthorizedUser == "" && res.User != "" {
				updated.AuthorizedUser = res.User
				changed = true
			}
			if updated.TeamID == "" && res.TeamID != "" {
				updated.TeamID = res.TeamID
				changed = true
			}
			if updated.TeamName == "" && res.Team != "" {
				updated.TeamName = res.Team
				changed = true
			}
			if updated.TeamURL == "" && res.URL != "" {
				updated.TeamURL = NormalizeTeamURL(res.URL)
				changed = true
			}
		}
	}
	if rt.Tokens.BotToken != "" && updated.BotUserID == "" {
		bCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		res, err := h.slack.AuthTest(bCtx, rt.Tokens.BotToken)
		cancel()
		if err == nil && res.UserID != "" {
			updated.BotUserID = res.UserID
			updated.BotUser = cmp.Or(updated.BotUser, res.User)
			changed = true
		}
	}
	if changed {
		_ = h.store.UpsertAccount(updated)
	}
	h.resolver.CacheAccountIdentities(updated)
}

func (h *ListenerHub) hydrateAccountIdentities(ctx context.Context) {
	metas, err := h.store.ListAccounts()
	if err != nil {
		return
	}
	tokens := h.TokensSnapshot()
	for _, rt := range MergeAccountRuntimes(metas, tokens) {
		if rt.Enabled {
			h.hydrateAccountIdentity(ctx, rt)
		}
	}
}

func (h *ListenerHub) setConnected(acctID string, connected bool, lastErr string) {
	h.mu.Lock()
	if r, ok := h.runners[acctID]; ok {
		r.connected = connected
	}
	anyConn := false
	for _, r := range h.runners {
		if r.connected {
			anyConn = true
			break
		}
	}
	h.mu.Unlock()
	_ = h.store.UpsertRuntime("listener:"+acctID, os.Getpid(), connected, "", lastErr)
	_ = h.store.UpsertRuntime("listener", os.Getpid(), anyConn, "", lastErr)
}

func (h *ListenerHub) reconcile(parent context.Context) {
	h.RefreshTrackedFromStore()
	h.hydrateAccountIdentities(parent)

	metas, err := h.store.ListAccounts()
	if err != nil {
		_ = h.store.UpsertRuntime("listener", os.Getpid(), false, "", err.Error())
		return
	}
	tokens := h.TokensSnapshot()
	want := make(map[string]AccountRuntime)
	for _, rt := range MergeAccountRuntimes(metas, tokens) {
		if rt.Enabled && rt.Configured() {
			want[rt.ID] = rt
		}
	}

	h.mu.Lock()
	var toStop []*accountRunner
	for id, r := range h.runners {
		select {
		case <-r.done:
			delete(h.runners, id)
			continue
		default:
		}
		target, ok := want[id]
		if !ok || target.Tokens.AppToken != r.appToken {
			r.cancel()
			toStop = append(toStop, r)
			delete(h.runners, id)
		}
	}
	h.mu.Unlock()

	for _, r := range toStop {
		<-r.done
	}

	if len(want) == 0 {
		_ = h.store.UpsertRuntime("listener", os.Getpid(), false, "", "no enabled configured accounts")
		return
	}

	h.mu.Lock()
	for id, rt := range want {
		if _, exists := h.runners[id]; exists {
			continue
		}
		rCtx, cancel := context.WithCancel(parent)
		r := &accountRunner{
			id:       id,
			appToken: rt.Tokens.AppToken,
			cancel:   cancel,
			done:     make(chan struct{}),
		}
		h.runners[id] = r
		go h.runAccount(rCtx, r, rt)
	}
	h.mu.Unlock()
}

func (h *ListenerHub) stopAll() {
	h.mu.Lock()
	list := make([]*accountRunner, 0, len(h.runners))
	for id, r := range h.runners {
		r.cancel()
		list = append(list, r)
		delete(h.runners, id)
	}
	h.mu.Unlock()
	for _, r := range list {
		<-r.done
	}
	h.wg.Wait()
}

func (h *ListenerHub) runAccount(ctx context.Context, r *accountRunner, rt AccountRuntime) {
	defer close(r.done)
	defer h.setConnected(rt.ID, false, "")

	curBackoff := h.backoff
	for {
		if ctx.Err() != nil {
			return
		}
		wsURL, err := h.slack.OpenSocketURL(ctx, rt.Tokens.AppToken)
		if err != nil {
			h.setConnected(rt.ID, false, err.Error())
			_, _ = fmt.Fprintf(h.stderr, "slacker[%s] apps.connections.open error: %v\n", rt.ID, err)
			if !sleepContext(ctx, curBackoff) {
				return
			}
			curBackoff = min(curBackoff*2, 30*time.Second)
			continue
		}
		conn, err := DialWS(ctx, wsURL, h.tlsConfig)
		if err != nil {
			h.setConnected(rt.ID, false, err.Error())
			_, _ = fmt.Fprintf(h.stderr, "slacker[%s] websocket dial error: %v\n", rt.ID, err)
			if !sleepContext(ctx, curBackoff) {
				return
			}
			curBackoff = min(curBackoff*2, 30*time.Second)
			continue
		}

		connectedAt := time.Now()
		h.setConnected(rt.ID, true, "")
		_, _ = fmt.Fprintf(h.stderr, "slacker[%s] listener connected\n", rt.ID)

		reason := h.serveAccountSocket(ctx, conn, rt.ID)
		_ = conn.Close()
		h.setConnected(rt.ID, false, reason)
		if ctx.Err() != nil || reason == "account disabled" {
			return
		}
		_, _ = fmt.Fprintf(h.stderr, "slacker[%s] listener disconnected: %s\n", rt.ID, reason)
		if time.Since(connectedAt) >= 30*time.Second {
			curBackoff = h.backoff
		}
		if !sleepContext(ctx, curBackoff) {
			return
		}
		curBackoff = min(curBackoff*2, 30*time.Second)
	}
}

func (h *ListenerHub) loadRuntimeAccount(acctID string) (AccountRuntime, bool, error) {
	meta, ok, err := h.store.GetAccount(acctID)
	if err != nil || !ok {
		return AccountRuntime{}, ok, err
	}
	toks := h.TokensSnapshot()[meta.ID]
	toks.AccountID = meta.ID
	return AccountRuntime{AccountMeta: meta, Tokens: toks}, true, nil
}

func envelopeEventKey(acctID string, env socketEnvelope) string {
	if env.Type != "events_api" || len(env.Payload) == 0 {
		return ""
	}
	var p struct {
		EventID string `json:"event_id"`
	}
	if json.Unmarshal(env.Payload, &p) != nil || strings.TrimSpace(p.EventID) == "" {
		return ""
	}
	return cmp.Or(acctID, DefaultAccountID) + ":" + strings.TrimSpace(p.EventID)
}

func (h *ListenerHub) recordEnvelopeOutcome(acctID string, procErr error) {
	h.mu.Lock()
	r := h.runners[acctID]
	connected := r != nil && r.connected
	anyConn := false
	for _, runner := range h.runners {
		if runner.connected {
			anyConn = true
			break
		}
	}
	h.mu.Unlock()
	if !connected {
		return
	}
	lastErr := ""
	lastEventAt := ""
	if procErr != nil {
		lastErr = procErr.Error()
	} else {
		lastEventAt = registry.NowISO()
	}
	_ = h.store.UpsertRuntime("listener:"+acctID, os.Getpid(), connected, lastEventAt, lastErr)
	_ = h.store.UpsertRuntime("listener", os.Getpid(), anyConn, lastEventAt, lastErr)
}

func (h *ListenerHub) serveAccountSocket(ctx context.Context, conn *WSConn, acctID string) string {
	sockCtx, sockCancel := context.WithCancel(ctx)
	defer sockCancel()

	doneCh := make(chan struct{})
	defer close(doneCh)
	go func() {
		select {
		case <-sockCtx.Done():
			_ = conn.Close()
		case <-doneCh:
		}
	}()

	for {
		raw, err := conn.ReadText(sockCtx)
		if err != nil {
			if ctx.Err() != nil {
				return "stopped"
			}
			return err.Error()
		}
		var env socketEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			_, _ = fmt.Fprintf(h.stderr, "slacker[%s] invalid envelope JSON: %v\n", acctID, err)
			continue
		}
		if env.Type == "disconnect" {
			return "slack requested disconnect"
		}
		if env.Type == "hello" {
			continue
		}

		rt, ok, err := h.loadRuntimeAccount(acctID)
		if err != nil || !ok || !rt.Enabled {
			return "account disabled"
		}

		select {
		case h.sem <- struct{}{}:
		case <-sockCtx.Done():
			if ctx.Err() != nil {
				return "stopped"
			}
			return "disconnected"
		}
		h.wg.Add(1)
		go func(rt AccountRuntime, env socketEnvelope) {
			defer func() {
				<-h.sem
				h.wg.Done()
			}()
			shouldACK, procErr := h.ProcessEnvelope(ctx, rt, env)
			h.recordEnvelopeOutcome(acctID, procErr)
			if procErr != nil {
				_, _ = fmt.Fprintf(h.stderr, "slacker[%s] envelope error: %v\n", acctID, procErr)
			}
			if shouldACK && env.EnvelopeID != "" && sockCtx.Err() == nil {
				ackBytes, _ := json.Marshal(map[string]string{"envelope_id": env.EnvelopeID})
				if wErr := conn.WriteText(ackBytes); wErr != nil {
					sockCancel()
					_ = conn.Close()
				}
			}
		}(rt, env)
	}
}

// ProcessEnvelope deduplicates and handles one Socket Mode envelope or webhook Events API payload.
func (h *ListenerHub) ProcessEnvelope(ctx context.Context, rt AccountRuntime, env socketEnvelope) (bool, error) {
	eventKey := envelopeEventKey(rt.ID, env)
	if eventKey == "" {
		return h.handleAccountEnvelope(ctx, rt, env)
	}

	h.evMu.Lock()
	if ts, ok := h.completed[eventKey]; ok && time.Since(ts) < completedEventTTL {
		h.evMu.Unlock()
		return true, nil
	}
	if fl, ok := h.inFlight[eventKey]; ok {
		h.evMu.Unlock()
		select {
		case <-fl.done:
			return fl.shouldACK, fl.err
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	fl := &eventFlight{done: make(chan struct{})}
	h.inFlight[eventKey] = fl
	h.evMu.Unlock()

	shouldACK, err := h.handleAccountEnvelope(ctx, rt, env)

	h.evMu.Lock()
	fl.shouldACK = shouldACK
	fl.err = err
	delete(h.inFlight, eventKey)
	if shouldACK {
		now := time.Now()
		h.completed[eventKey] = now
		if len(h.completed) > 1000 {
			for k, ts := range h.completed {
				if now.Sub(ts) >= completedEventTTL {
					delete(h.completed, k)
				}
			}
		}
	}
	close(fl.done)
	h.evMu.Unlock()

	return shouldACK, err
}

func (h *ListenerHub) handleAccountEnvelope(ctx context.Context, rt AccountRuntime, env socketEnvelope) (shouldACK bool, err error) {
	if env.Type != "events_api" || len(env.Payload) == 0 {
		return true, nil
	}
	var p eventsAPIPayload
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		return true, fmt.Errorf("decode events_api payload: %w", err)
	}
	if isExternalSlackTeam(rt.AccountMeta, p) {
		return true, nil
	}
	switch p.Event.Type {
	case "reaction_added":
		return h.handleReactionAdded(ctx, rt, p)
	case "app_mention", "message":
		return h.handleMessageEvent(ctx, rt, p)
	default:
		return true, nil
	}
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
