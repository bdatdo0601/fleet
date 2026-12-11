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
	"slices"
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
		Type            string `json:"type"`
		Subtype         string `json:"subtype"`
		User            string `json:"user"`
		BotID           string `json:"bot_id"`
		Team            string `json:"team"`
		SourceTeam      string `json:"source_team"`
		UserTeam        string `json:"user_team"`
		Channel         string `json:"channel"`
		ChannelType     string `json:"channel_type"`
		Text            string `json:"text"`
		TS              string `json:"ts"`
		ThreadTS        string `json:"thread_ts"`
		DeletedTS       string `json:"deleted_ts"`
		Reaction        string `json:"reaction"`
		PreviousMessage struct {
			TS       string `json:"ts"`
			ThreadTS string `json:"thread_ts"`
			User     string `json:"user"`
			Text     string `json:"text"`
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

func (h *ListenerHub) hydrateAccountIdentities(ctx context.Context) {
	metas, err := h.store.ListAccounts()
	if err != nil {
		return
	}
	tokens := h.TokensSnapshot()
	for _, rt := range MergeAccountRuntimes(metas, tokens) {
		if !rt.Enabled {
			continue
		}
		updated := rt.AccountMeta
		changed := false
		if rt.Tokens.UserToken != "" && (updated.AuthorizedUserID == "" || updated.TeamID == "") {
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

func resolveReactionSpawnRule(chMap ChannelMapping, hasChannel bool, emMap EmojiMapping, hasEmoji bool, emoji string) (harness, backend, policy string) {
	if !hasChannel || !chMap.Enabled {
		return "", "", ""
	}
	if hasEmoji {
		return emMap.Harness, cmp.Or(emMap.Backend, chMap.Backend), cmp.Or(emMap.Policy, EffectiveChannelPolicy(chMap))
	}
	if chMap.Harness != "" && (len(chMap.ReactionEmojis) == 0 || slices.Contains(chMap.ReactionEmojis, emoji)) {
		return chMap.Harness, chMap.Backend, EffectiveChannelPolicy(chMap)
	}
	return "", "", ""
}

func (h *ListenerHub) emitReactionSpawn(
	ctx context.Context,
	rt AccountRuntime,
	p eventsAPIPayload,
	chMap ChannelMapping,
	emMap EmojiMapping,
	acctID, chID, msgTS, emoji, harness, backend, policy string,
) (bool, error) {
	if rt.Tokens.UserToken == "" {
		return true, fmt.Errorf("account %q missing user_token for FetchMessage", acctID)
	}
	msg, err := h.slack.FetchMessage(ctx, rt.Tokens.UserToken, chID, msgTS)
	if err != nil {
		return false, err
	}
	rawEventID := cmp.Or(p.EventID, fmt.Sprintf("%s:%s:%s:%s", p.Event.User, chID, msgTS, emoji))
	dedupeID := rawEventID
	if acctID != DefaultAccountID {
		dedupeID = acctID + ":" + rawEventID
	}
	rev := ReactionEvent{
		EventID:   dedupeID,
		User:      p.Event.User,
		Reaction:  emoji,
		ChannelID: chID,
		MessageTS: msgTS,
	}
	spawnEv := events.Event{
		Type:      "plugin.action.spawn",
		Severity:  "info",
		Source:    "plugin:" + PluginName,
		Actor:     p.Event.User,
		Subject:   fmt.Sprintf("slack:%s:%s:%s", acctID, chID, msgTS),
		DedupeKey: dedupeID,
		Title:     fmt.Sprintf("Slack reaction :%s: spawn in %s", emoji, cmp.Or(msg.ChannelName, chMap.ChannelName, chID)),
		Payload: map[string]any{
			"scope":       "plugin:" + PluginName,
			"dedupe_key":  dedupeID,
			"message_key": fmt.Sprintf("slack:%s:%s:%s", acctID, chID, msgTS),
			"harness":     harness,
			"backend":     backend,
			"name":        DeterministicSessionName(acctID, chID, msgTS),
			"devices":     EffectiveChannelDevices(chMap),
			"strategy":    chMap.Strategy,
			"policy":      policy,
			"repo_path":   chMap.RepoPath,
			"use_tmux":    chMap.UseTmux,
			"prompt":      FormatTaskPrompt(acctID, rev, msg, chMap, emMap),
			"meta": map[string]string{
				"account":      acctID,
				"channel_id":   chID,
				"channel_name": cmp.Or(msg.ChannelName, chMap.ChannelName),
				"message_ts":   msgTS,
				"thread_ts":    msg.Message.ThreadTS,
				"reaction":     emoji,
				"user_id":      p.Event.User,
				"permalink":    msg.Permalink,
			},
		},
	}
	if _, err := h.store.AppendEvent(spawnEv); err != nil {
		return false, err
	}
	return true, nil
}

func (h *ListenerHub) emitUnmappedReaction(
	ctx context.Context,
	rt AccountRuntime,
	p eventsAPIPayload,
	chMap ChannelMapping,
	hasChannel, hasEmoji bool,
	acctID, chID, msgTS, emoji string,
) error {
	reason := "channel_not_mapped"
	if hasChannel {
		reason = "emoji_not_mapped"
	}
	chName := chMap.ChannelName
	if chName == "" && rt.Tokens.UserToken != "" {
		chName, _ = h.slack.fetchChannelInfo(ctx, rt.Tokens.UserToken, chID)
	}
	dedupeID := cmp.Or(p.EventID, fmt.Sprintf("%s:%s:%s:%s", p.Event.User, chID, msgTS, emoji))
	chLabel := cmp.Or(chName, chID)
	_, err := h.store.AppendEvent(events.Event{
		Type:      "slack.reaction_unmapped",
		Severity:  "info",
		Source:    "slack:socket:" + acctID,
		Actor:     p.Event.User,
		Subject:   fmt.Sprintf("slack:%s:%s:%s", acctID, chID, msgTS),
		DedupeKey: fmt.Sprintf("slack-sm:%s:unmapped:%s", acctID, dedupeID),
		Title:     fmt.Sprintf("Unmapped Slack reaction :%s: in %s (%s)", emoji, chLabel, acctID),
		Summary:   fmt.Sprintf("Owner reacted with :%s: in %s (%s), which has no channel/emoji spawn rule.", emoji, chLabel, reason),
		Payload: map[string]any{
			"account":         acctID,
			"channel_id":      chID,
			"channel_name":    chName,
			"ts":              msgTS,
			"reaction":        emoji,
			"channel_mapped":  hasChannel,
			"emoji_mapped":    hasEmoji,
			"unmapped_reason": reason,
			"conversation": map[string]any{
				"provider":     "slack",
				"account":      acctID,
				"channel_id":   chID,
				"channel_name": chName,
				"thread_id":    msgTS,
				"root_id":      msgTS,
				"message_id":   msgTS,
				"signal":       "reaction_unmapped",
				"is_self":      true,
				"reaction":     emoji,
				"unmapped":     true,
				"mute_scope":   fmt.Sprintf("slack:%s:%s:*", acctID, chID),
				"read_tool":    ReadToolName,
				"send_tool":    SendToolName,
			},
		},
	})
	return err
}

func (h *ListenerHub) emitResolutionReaction(
	rt AccountRuntime,
	p eventsAPIPayload,
	chMap ChannelMapping,
	hasChannel, isAuthorizedOwner bool,
	acctID, chID, msgTS, emoji string,
) error {
	isTracked := h.tracked.Matches(acctID, chID, "", msgTS)
	if !isTracked && !hasChannel {
		return nil
	}
	dedupeID := cmp.Or(p.EventID, fmt.Sprintf("%s:%s:%s:%s", p.Event.User, chID, msgTS, emoji))
	chLabel := cmp.Or(chMap.ChannelName, chID)
	_, err := h.store.AppendEvent(events.Event{
		Type:      "slack.reaction",
		Severity:  "info",
		Source:    "slack:socket:" + acctID,
		Actor:     p.Event.User,
		Subject:   fmt.Sprintf("slack:%s:%s:%s", acctID, chID, msgTS),
		DedupeKey: fmt.Sprintf("slack-sm:%s:react:%s", acctID, dedupeID),
		Title:     fmt.Sprintf("Slack reaction :%s: in %s (%s)", emoji, chLabel, acctID),
		Summary:   fmt.Sprintf("Added :%s: reaction on %s:%s", emoji, chLabel, msgTS),
		Payload: map[string]any{
			"account":       acctID,
			"team_id":       rt.TeamID,
			"team_name":     rt.TeamName,
			"channel_id":    chID,
			"channel_name":  chMap.ChannelName,
			"ts":            msgTS,
			"reaction":      emoji,
			"user_id":       p.Event.User,
			"self":          isAuthorizedOwner,
			"is_resolution": true,
			"tracked":       isTracked,
			"conversation": map[string]any{
				"provider":      "slack",
				"account":       acctID,
				"channel_id":    chID,
				"channel_name":  chMap.ChannelName,
				"thread_id":     msgTS,
				"root_id":       msgTS,
				"message_id":    msgTS,
				"signal":        "reaction",
				"is_self":       isAuthorizedOwner,
				"is_resolution": true,
				"reaction":      emoji,
				"mute_scope":    fmt.Sprintf("slack:%s:%s:*", acctID, chID),
				"read_tool":     ReadToolName,
				"send_tool":     SendToolName,
			},
		},
	})
	return err
}

func (h *ListenerHub) handleReactionAdded(ctx context.Context, rt AccountRuntime, p eventsAPIPayload) (bool, error) {
	if p.Event.Item.Type != "message" {
		return true, nil
	}
	acctID := cmp.Or(rt.ID, DefaultAccountID)
	chID := strings.TrimSpace(p.Event.Item.Channel)
	msgTS := strings.TrimSpace(p.Event.Item.TS)
	emoji := NormalizeEmoji(p.Event.Reaction)
	if chID == "" || msgTS == "" || emoji == "" {
		return true, nil
	}

	chMap, hasChannel, err := h.store.FindChannel(acctID, chID)
	if err != nil {
		return false, err
	}
	emMap, hasEmoji, err := h.store.FindEmoji(emoji)
	if err != nil {
		return false, err
	}

	isAuthorizedOwner := rt.AuthorizedUserID != "" && p.Event.User == rt.AuthorizedUserID
	if isAuthorizedOwner {
		harness, backend, policy := resolveReactionSpawnRule(chMap, hasChannel, emMap, hasEmoji, emoji)
		if harness != "" {
			if ack, sErr := h.emitReactionSpawn(ctx, rt, p, chMap, emMap, acctID, chID, msgTS, emoji, harness, backend, policy); sErr != nil || !ack {
				return ack, sErr
			}
		} else if !isResolutionEmoji(emoji) {
			if uErr := h.emitUnmappedReaction(ctx, rt, p, chMap, hasChannel, hasEmoji, acctID, chID, msgTS, emoji); uErr != nil {
				return false, uErr
			}
		}
	}

	if isResolutionEmoji(emoji) {
		if rErr := h.emitResolutionReaction(rt, p, chMap, hasChannel, isAuthorizedOwner, acctID, chID, msgTS, emoji); rErr != nil {
			return false, rErr
		}
	}
	return true, nil
}

func (h *ListenerHub) handleMessageEvent(_ context.Context, rt AccountRuntime, p eventsAPIPayload) (bool, error) {
	acctID := cmp.Or(rt.ID, DefaultAccountID)
	chMap, isMapped, err := h.store.FindChannel(acctID, p.Event.Channel)
	if err != nil {
		return false, err
	}
	ev, ok := buildSlackSocketEvent(rt.AccountMeta, chMap, isMapped, p, h.tracked)
	if !ok {
		return true, nil
	}
	if _, err := h.store.AppendEvent(ev); err != nil {
		return false, err
	}
	if h.tracked != nil && (ev.Type == "slack.dm" || ev.Type == "slack.mention" || ev.Type == "slack.message" || ev.Type == "slack.delegation") {
		h.tracked.AddLocal(TrackedContext{
			Account:     acctID,
			ChannelID:   p.Event.Channel,
			ChannelType: p.Event.ChannelType,
			ThreadTS:    p.Event.ThreadTS,
			RootTS:      p.Event.TS,
		})
	}
	return true, nil
}

func isExternalSlackTeam(acct AccountMeta, p eventsAPIPayload) bool {
	if acct.TeamID == "" {
		return false
	}
	for _, tid := range []string{p.TeamID, p.Event.Team, p.Event.SourceTeam, p.Event.UserTeam} {
		if tid != "" && tid != acct.TeamID {
			return true
		}
	}
	return false
}

func hasSlackBroadcastMention(text string) bool {
	low := strings.ToLower(text)
	return strings.Contains(low, "<!here") || strings.Contains(low, "<!channel") || strings.Contains(low, "<!everyone")
}

func stripSlackBotMention(text, botUserID string) string {
	trimmed := strings.TrimSpace(text)
	if botUserID == "" || trimmed == "" {
		return trimmed
	}
	prefix := "<@" + botUserID
	var out strings.Builder
	rest := trimmed
	for {
		idx := strings.Index(rest, prefix)
		if idx < 0 {
			out.WriteString(rest)
			break
		}
		afterPrefix := rest[idx+len(prefix):]
		if len(afterPrefix) == 0 || (afterPrefix[0] != '>' && afterPrefix[0] != '|') {
			out.WriteString(rest[:idx+len(prefix)])
			rest = afterPrefix
			continue
		}
		_, after, ok := strings.Cut(afterPrefix, ">")
		if !ok {
			out.WriteString(rest)
			break
		}
		out.WriteString(rest[:idx])
		rest = after
	}
	return strings.TrimSpace(strings.Join(strings.Fields(out.String()), " "))
}

func classifySlackSocketMessage(isSelf, isBotMention, isMention, isDM, isMapped, isTracked bool) (evType, signal, sev, kindLabel string, ok bool) {
	switch {
	case isSelf && isBotMention:
		return "slack.delegation", "delegation", "warn", "bot delegation", true
	case isSelf && (isMention || isDM || isMapped || isTracked):
		return "slack.self", "self", "info", "self-message", true
	case isMention:
		return "slack.mention", "mention", "warn", "mention", true
	case isDM:
		return "slack.dm", "dm", "warn", "DM", true
	case isMapped:
		return "slack.message", "message", "info", "message", true
	case isTracked:
		return "slack.reply", "reply", "info", "reply", true
	default:
		return "", "", "", "", false
	}
}

func isIgnoredSlackSocketMessage(acct AccountMeta, p eventsAPIPayload) bool {
	if (p.Event.Subtype != "" && p.Event.Subtype != "file_share") || p.Event.BotID != "" {
		return true
	}
	if acct.BotUserID != "" && p.Event.User == acct.BotUserID {
		return true
	}
	return strings.TrimSpace(p.Event.Text) == "" || p.Event.Channel == ""
}

func buildSlackDeletedEvent(
	acct AccountMeta,
	chMap ChannelMapping,
	isMapped, isDM bool,
	p eventsAPIPayload,
	tracked *trackedContextSet,
) (events.Event, bool) {
	acctID := cmp.Or(acct.ID, DefaultAccountID)
	deletedTS := cmp.Or(strings.TrimSpace(p.Event.DeletedTS), strings.TrimSpace(p.Event.PreviousMessage.TS))
	threadTS := strings.TrimSpace(p.Event.PreviousMessage.ThreadTS)
	if deletedTS == "" || p.Event.Channel == "" {
		return events.Event{}, false
	}
	isTracked := tracked.Matches(acctID, p.Event.Channel, threadTS, deletedTS)
	if !isTracked && !isDM && !isMapped {
		return events.Event{}, false
	}
	threadOrTS := cmp.Or(threadTS, deletedTS)
	dedupeID := cmp.Or(p.EventID, p.Event.Channel+":"+deletedTS)
	chLabel := cmp.Or(chMap.ChannelName, p.Event.Channel)
	return events.Event{
		Type:      "slack.message_deleted",
		Severity:  "info",
		Source:    "slack:socket:" + acctID,
		Actor:     cmp.Or(p.Event.User, p.Event.PreviousMessage.User),
		Subject:   fmt.Sprintf("slack:%s:%s:%s", acctID, p.Event.Channel, threadOrTS),
		DedupeKey: fmt.Sprintf("slack-sm:%s:del:%s", acctID, dedupeID),
		Title:     fmt.Sprintf("Slack message deleted in %s (%s)", chLabel, acctID),
		Summary:   truncateSlackSummary(p.Event.PreviousMessage.Text, 280),
		Payload: map[string]any{
			"account":      acctID,
			"team_id":      acct.TeamID,
			"team_name":    acct.TeamName,
			"channel_id":   p.Event.Channel,
			"channel_name": chMap.ChannelName,
			"channel_type": p.Event.ChannelType,
			"deleted_ts":   deletedTS,
			"ts":           deletedTS,
			"thread_ts":    threadTS,
			"tracked":      isTracked,
			"conversation": map[string]any{
				"provider":     "slack",
				"account":      acctID,
				"channel_id":   p.Event.Channel,
				"channel_name": chMap.ChannelName,
				"channel_type": p.Event.ChannelType,
				"thread_id":    threadTS,
				"root_id":      threadOrTS,
				"message_id":   deletedTS,
				"signal":       "message_deleted",
				"is_dm":        isDM,
				"mute_scope":   fmt.Sprintf("slack:%s:%s:*", acctID, p.Event.Channel),
				"read_tool":    ReadToolName,
				"send_tool":    SendToolName,
			},
		},
	}, true
}

func buildSlackSocketEvent(
	acct AccountMeta,
	chMap ChannelMapping,
	isMapped bool,
	p eventsAPIPayload,
	tracked *trackedContextSet,
) (events.Event, bool) {
	if isExternalSlackTeam(acct, p) {
		return events.Event{}, false
	}
	acctID := cmp.Or(acct.ID, DefaultAccountID)
	isDM := p.Event.ChannelType == "im" || p.Event.ChannelType == "mpim"

	if p.Event.Subtype == "message_deleted" {
		return buildSlackDeletedEvent(acct, chMap, isMapped, isDM, p, tracked)
	}
	if isIgnoredSlackSocketMessage(acct, p) {
		return events.Event{}, false
	}

	text := strings.TrimSpace(p.Event.Text)
	isBotMention := p.Event.Type == "app_mention" || (acct.BotUserID != "" && strings.Contains(text, "<@"+acct.BotUserID+">"))
	isUserMention := acct.AuthorizedUserID != "" && strings.Contains(text, "<@"+acct.AuthorizedUserID+">")
	isMention := isBotMention || isUserMention

	isTracked := tracked.Matches(acctID, p.Event.Channel, p.Event.ThreadTS, p.Event.TS)
	isSelf := acct.AuthorizedUserID != "" && p.Event.User == acct.AuthorizedUserID
	if isSelf && !isBotMention && !acct.AllowSelfEvents && !isTracked {
		return events.Event{}, false
	}

	evType, signal, sev, kindLabel, ok := classifySlackSocketMessage(isSelf, isBotMention, isMention, isDM, isMapped, isTracked)
	if !ok {
		return events.Event{}, false
	}

	threadOrTS := cmp.Or(p.Event.ThreadTS, p.Event.TS)
	chLabel := cmp.Or(chMap.ChannelName, p.Event.Channel)
	isBroadcast := hasSlackBroadcastMention(text)
	payload := map[string]any{
		"account":         acctID,
		"team_id":         acct.TeamID,
		"team_name":       acct.TeamName,
		"channel_id":      p.Event.Channel,
		"channel_name":    chMap.ChannelName,
		"channel_type":    p.Event.ChannelType,
		"user_id":         p.Event.User,
		"self":            isSelf,
		"ts":              p.Event.TS,
		"thread_ts":       p.Event.ThreadTS,
		"reply_thread_ts": threadOrTS,
		"event_type":      p.Event.Type,
		"tracked":         isTracked,
		"direct_mention":  isMention,
		"bot_mention":     isBotMention,
		"is_broadcast":    isBroadcast,
		"conversation": map[string]any{
			"provider":              "slack",
			"account":               acctID,
			"channel_id":            p.Event.Channel,
			"channel_name":          chMap.ChannelName,
			"channel_type":          p.Event.ChannelType,
			"thread_id":             p.Event.ThreadTS,
			"root_id":               threadOrTS,
			"message_id":            p.Event.TS,
			"signal":                signal,
			"is_self":               isSelf,
			"is_mention":            isMention,
			"is_dm":                 isDM,
			"is_delegation":         evType == "slack.delegation",
			"authorized_delegation": isSelf && isBotMention,
			"is_broadcast":          isBroadcast,
			"is_bot":                p.Event.BotID != "",
			"mute_scope":            fmt.Sprintf("slack:%s:%s:*", acctID, p.Event.Channel),
			"read_tool":             ReadToolName,
			"send_tool":             SendToolName,
		},
	}
	if evType == "slack.delegation" {
		payload["text"] = truncateSlackSummary(text, 4000)
		payload["request"] = truncateSlackSummary(cmp.Or(stripSlackBotMention(text, acct.BotUserID), text), 4000)
		if acct.BotUserID != "" {
			payload["bot_user_id"] = acct.BotUserID
		}
	}
	return events.Event{
		Type:      evType,
		Severity:  sev,
		Source:    "slack:socket:" + acctID,
		Actor:     p.Event.User,
		Subject:   fmt.Sprintf("slack:%s:%s:%s", acctID, p.Event.Channel, threadOrTS),
		DedupeKey: slackSocketEventDedupeKey(acctID, evType, isBotMention, p),
		Title:     fmt.Sprintf("Slack %s in %s (%s)", kindLabel, chLabel, acctID),
		Summary:   truncateSlackSummary(text, 280),
		Payload:   payload,
	}, true
}

func slackSocketEventDedupeKey(acctID, evType string, isBotMention bool, p eventsAPIPayload) string {
	if p.Event.TS != "" {
		switch {
		case evType == "slack.delegation":
			return fmt.Sprintf("slack-sm:%s:deleg:%s:%s", acctID, p.Event.Channel, p.Event.TS)
		case isBotMention:
			return fmt.Sprintf("slack-sm:%s:bot:%s:%s", acctID, p.Event.Channel, p.Event.TS)
		}
	}
	dedupeID := cmp.Or(p.EventID, p.Event.Channel+":"+p.Event.TS)
	return fmt.Sprintf("slack-sm:%s:%s", acctID, dedupeID)
}

func truncateSlackSummary(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	if maxRunes <= 1 {
		return string(r[:maxRunes])
	}
	return string(r[:maxRunes-1]) + "…"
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
