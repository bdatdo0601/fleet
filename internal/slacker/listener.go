package slacker

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
)

// SpawnRequest is the JSON payload submitted to POST /v1/sessions/spawn when a Slack reaction triggers a session.
type SpawnRequest struct {
	Source     string            `json:"source"`
	DedupeKey  string            `json:"dedupe_key,omitempty"`
	MessageKey string            `json:"message_key,omitempty"`
	Harness    string            `json:"harness"`
	Backend    string            `json:"backend,omitempty"`
	Name       string            `json:"name"`
	Devices    []string          `json:"devices,omitempty"`
	Strategy   string            `json:"strategy,omitempty"`
	Policy     string            `json:"policy,omitempty"`
	RepoPath   string            `json:"repo_path,omitempty"`
	UseTmux    bool              `json:"use_tmux,omitempty"`
	Prompt     string            `json:"prompt,omitempty"`
	Meta       map[string]string `json:"meta,omitempty"`
}

// SpawnFunc submits a Slack-triggered agent spawn request and returns the HTTP status code (or 0 on transport error).
type SpawnFunc func(ctx context.Context, req SpawnRequest) (statusCode int, err error)

// EventPublishFunc forwards a normalized Slack Socket Mode event to Fleet's authoritative Event Bus.
type EventPublishFunc func(ctx context.Context, ev events.Event) (statusCode int, err error)

// ListenerOpts configures the lighthouse-hosted Slack Socket Mode listener.
type ListenerOpts struct {
	StateDir       string
	ConfigPath     string
	Store          *Store
	Slack          *SlackClient
	TLSConfig      *tls.Config
	APIBaseURL     string
	SpawnFn        SpawnFunc
	PublishEventFn EventPublishFunc
	FetchTrackedFn func(ctx context.Context) ([]TrackedContext, error)
	Stderr         io.Writer
	BackoffBase    time.Duration
}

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

var pidLockMu sync.Mutex

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

func acquirePIDLock(path, role string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	pidLockMu.Lock()
	defer pidLockMu.Unlock()

	guardPath := path + ".guard"
	guardFile, err := os.OpenFile(guardPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = guardFile.Close() }()
	if err := syscall.Flock(int(guardFile.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(guardFile.Fd()), syscall.LOCK_UN) }()

	for range 2 {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = fmt.Fprintf(f, "%d\n", os.Getpid())
			_ = f.Close()
			return nil
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		raw, rErr := os.ReadFile(path)
		if rErr != nil {
			if errors.Is(rErr, os.ErrNotExist) {
				continue
			}
			return err
		}
		pid, pErr := strconv.Atoi(strings.TrimSpace(string(raw)))
		if pErr == nil && pid != os.Getpid() && pidAlive(pid) {
			return fmt.Errorf("another %s is already running (pid %d)", role, pid)
		}
		_ = os.Remove(path)
	}
	return fmt.Errorf("could not acquire %s lock %s", role, path)
}

func releaseListenerLock(path string) {
	if path != "" {
		_ = os.Remove(path)
	}
}

func defaultSpawnFunc(apiBase string) SpawnFunc {
	hc := &http.Client{Timeout: 45 * time.Second}
	base := strings.TrimRight(apiBase, "/")
	return func(ctx context.Context, reqBody SpawnRequest) (int, error) {
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return 0, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/sessions/spawn", bytes.NewReader(raw))
		if err != nil {
			return 0, err
		}
		req.Header.Set("Content-Type", "application/json")
		client.AttachLocalAdminToken(req)
		resp, err := hc.Do(req)
		if err != nil {
			return 0, err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp.StatusCode, nil
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var errObj struct {
			Error  string `json:"error"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(body, &errObj) == nil && errObj.Error != "" {
			if errObj.Reason != "" {
				return resp.StatusCode, fmt.Errorf("spawn failed (%d): %s: %s", resp.StatusCode, errObj.Error, errObj.Reason)
			}
			return resp.StatusCode, fmt.Errorf("spawn failed (%d): %s", resp.StatusCode, errObj.Error)
		}
		return resp.StatusCode, fmt.Errorf("spawn failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
}

const (
	completedEventTTL  = 15 * time.Minute
	localTrackedTTL    = 4 * time.Hour
	maxEnvelopeWorkers = 16
)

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

type listenerHub struct {
	opts           ListenerOpts
	cfgPath        string
	store          *Store
	slack          *SlackClient
	spawnFn        SpawnFunc
	publishEventFn EventPublishFunc
	fetchTrackedFn func(ctx context.Context) ([]TrackedContext, error)
	tracked        *trackedContextSet
	stderr         io.Writer
	backoff        time.Duration
	reconcileTick  int

	mu      sync.Mutex
	runners map[string]*accountRunner

	evMu      sync.Mutex
	inFlight  map[string]*eventFlight
	completed map[string]time.Time
	sem       chan struct{}
	wg        sync.WaitGroup

	botUserMu      sync.Mutex
	botUserByToken map[string]string
}

func defaultFetchTrackedFunc(apiBase string) func(ctx context.Context) ([]TrackedContext, error) {
	hc := &http.Client{Timeout: 5 * time.Second}
	base := strings.TrimRight(apiBase, "/")
	return func(ctx context.Context) ([]TrackedContext, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/slacker/tracked", nil)
		if err != nil {
			return nil, err
		}
		client.AttachLocalAdminToken(req)
		resp, err := hc.Do(req)
		if err != nil {
			return nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			return nil, fmt.Errorf("fetch tracked contexts (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		var out struct {
			Contexts []TrackedContext `json:"contexts"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1024*1024)).Decode(&out); err != nil {
			return nil, err
		}
		return out.Contexts, nil
	}
}

func defaultEventPublishFunc(apiBase string) EventPublishFunc {
	hc := &http.Client{Timeout: 10 * time.Second}
	base := strings.TrimRight(apiBase, "/")
	return func(ctx context.Context, ev events.Event) (int, error) {
		raw, err := json.Marshal(ev)
		if err != nil {
			return 0, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/events", bytes.NewReader(raw))
		if err != nil {
			return 0, err
		}
		req.Header.Set("Content-Type", "application/json")
		client.AttachLocalAdminToken(req)
		resp, err := hc.Do(req)
		if err != nil {
			return 0, err
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp.StatusCode, nil
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return resp.StatusCode, fmt.Errorf("publish event failed (%d): %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
}

func (h *listenerHub) setConnected(acctID string, connected bool, lastErr string) {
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

func (h *listenerHub) refreshTracked(ctx context.Context) {
	if h.fetchTrackedFn == nil || h.tracked == nil {
		return
	}
	fCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if list, err := h.fetchTrackedFn(fCtx); err == nil {
		h.tracked.SetRemote(list)
	}
}

func (h *listenerHub) reconcile(parent context.Context) {
	if h.reconcileTick%5 == 0 {
		h.refreshTracked(parent)
	}
	h.reconcileTick++

	cfg, err := LoadConfig(h.cfgPath)
	if err != nil {
		_ = h.store.UpsertRuntime("listener", os.Getpid(), false, "", err.Error())
		_, _ = fmt.Fprintf(h.stderr, "slacker listener config error: %v\n", err)
		return
	}
	enabled := cfg.EnabledAccounts()
	want := make(map[string]AccountConfig, len(enabled))
	for _, a := range enabled {
		want[a.ID] = a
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
		if !ok || target.AppToken != r.appToken {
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
		_ = h.store.UpsertRuntime("listener", os.Getpid(), false, "", "slacker disabled or no configured accounts")
		return
	}

	h.mu.Lock()
	for id, acct := range want {
		if _, exists := h.runners[id]; exists {
			continue
		}
		rCtx, cancel := context.WithCancel(parent)
		r := &accountRunner{
			id:       id,
			appToken: acct.AppToken,
			cancel:   cancel,
			done:     make(chan struct{}),
		}
		h.runners[id] = r
		go h.runAccount(rCtx, r, acct)
	}
	h.mu.Unlock()
}

func (h *listenerHub) stopAll() {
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

func (h *listenerHub) runAccount(ctx context.Context, r *accountRunner, acct AccountConfig) {
	defer close(r.done)
	defer h.setConnected(acct.ID, false, "")

	curBackoff := h.backoff
	for {
		if ctx.Err() != nil {
			return
		}
		wsURL, err := h.slack.OpenSocketURL(ctx, acct.AppToken)
		if err != nil {
			h.setConnected(acct.ID, false, err.Error())
			_, _ = fmt.Fprintf(h.stderr, "slacker[%s] apps.connections.open error: %v\n", acct.ID, err)
			if !sleepContext(ctx, curBackoff) {
				return
			}
			curBackoff = min(curBackoff*2, 30*time.Second)
			continue
		}
		conn, err := DialWS(ctx, wsURL, h.opts.TLSConfig)
		if err != nil {
			h.setConnected(acct.ID, false, err.Error())
			_, _ = fmt.Fprintf(h.stderr, "slacker[%s] websocket dial error: %v\n", acct.ID, err)
			if !sleepContext(ctx, curBackoff) {
				return
			}
			curBackoff = min(curBackoff*2, 30*time.Second)
			continue
		}

		connectedAt := time.Now()
		h.setConnected(acct.ID, true, "")
		_, _ = fmt.Fprintf(h.stderr, "slacker[%s] listener connected\n", acct.ID)

		reason := h.serveAccountSocket(ctx, conn, acct.ID)
		_ = conn.Close()
		h.setConnected(acct.ID, false, reason)
		if ctx.Err() != nil || reason == "account disabled" {
			return
		}
		_, _ = fmt.Fprintf(h.stderr, "slacker[%s] listener disconnected: %s\n", acct.ID, reason)
		if time.Since(connectedAt) >= 30*time.Second {
			curBackoff = h.backoff
		}
		if !sleepContext(ctx, curBackoff) {
			return
		}
		curBackoff = min(curBackoff*2, 30*time.Second)
	}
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

func (h *listenerHub) processAccountEnvelope(ctx context.Context, acct AccountConfig, cfg Config, env socketEnvelope) (bool, error) {
	eventKey := envelopeEventKey(acct.ID, env)
	if eventKey == "" {
		return handleAccountEnvelopeWithTracked(ctx, acct, cfg, env, h.slack, h.spawnFn, h.publishEventFn, h.tracked)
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

	shouldACK, err := handleAccountEnvelopeWithTracked(ctx, acct, cfg, env, h.slack, h.spawnFn, h.publishEventFn, h.tracked)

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

func (h *listenerHub) recordEnvelopeOutcome(acctID string, procErr error) {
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

func (h *listenerHub) serveAccountSocket(ctx context.Context, conn *WSConn, acctID string) string {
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

		cfg, err := LoadConfig(h.cfgPath)
		if err != nil {
			h.setConnected(acctID, true, err.Error())
			continue
		}
		acct, ok := cfg.Accounts[acctID]
		if !ok || !acct.Enabled {
			return "account disabled"
		}
		h.resolveAccountBotUserID(sockCtx, &acct)

		select {
		case h.sem <- struct{}{}:
		case <-sockCtx.Done():
			if ctx.Err() != nil {
				return "stopped"
			}
			return "disconnected"
		}
		h.wg.Add(1)
		go func(acct AccountConfig, cfg Config, env socketEnvelope) {
			defer func() {
				<-h.sem
				h.wg.Done()
			}()
			shouldACK, procErr := h.processAccountEnvelope(ctx, acct, cfg, env)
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
		}(acct, cfg, env)
	}
}

// RunListener runs the single lighthouse Socket Mode daemon managing one WebSocket per enabled Slack account.
func RunListener(ctx context.Context, opts ListenerOpts) error {
	stateDir := cmp.Or(opts.StateDir, paths.StateDir())
	cfgPath := cmp.Or(opts.ConfigPath, filepath.Join(stateDir, "slacker.json"))
	stderr := cmp.Or(opts.Stderr, io.Writer(os.Stderr))
	slack := opts.Slack
	if slack == nil {
		slack = &SlackClient{}
	}
	apiBase := cmp.Or(opts.APIBaseURL, fmt.Sprintf("http://127.0.0.1:%d", paths.APIPort()))
	spawnFn := opts.SpawnFn
	if spawnFn == nil {
		spawnFn = defaultSpawnFunc(apiBase)
	}
	publishEventFn := opts.PublishEventFn
	if publishEventFn == nil {
		publishEventFn = defaultEventPublishFunc(apiBase)
	}
	fetchTrackedFn := opts.FetchTrackedFn
	if fetchTrackedFn == nil {
		fetchTrackedFn = defaultFetchTrackedFunc(apiBase)
	}

	store := opts.Store
	if store == nil {
		var err error
		store, err = Open(filepath.Join(stateDir, "slacker.db"))
		if err != nil {
			return err
		}
		defer func() { _ = store.Close() }()
	}

	lockPath := filepath.Join(stateDir, "slacker-listener.lock")
	if err := acquirePIDLock(lockPath, "slacker listener"); err != nil {
		return err
	}
	defer releaseListenerLock(lockPath)

	hub := &listenerHub{
		opts:           opts,
		cfgPath:        cfgPath,
		store:          store,
		slack:          slack,
		spawnFn:        spawnFn,
		publishEventFn: publishEventFn,
		fetchTrackedFn: fetchTrackedFn,
		tracked:        newTrackedContextSet(),
		stderr:         stderr,
		backoff:        cmp.Or(opts.BackoffBase, 2*time.Second),
		runners:        map[string]*accountRunner{},
		inFlight:       map[string]*eventFlight{},
		completed:      map[string]time.Time{},
		sem:            make(chan struct{}, maxEnvelopeWorkers),
		botUserByToken: map[string]string{},
	}
	defer func() {
		hub.stopAll()
		_ = store.UpsertRuntime("listener", os.Getpid(), false, "", "")
	}()

	hub.reconcile(ctx)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			hub.reconcile(ctx)
		}
	}
}

func isResolutionEmoji(raw string) bool {
	switch NormalizeEmoji(raw) {
	case "white_check_mark", "heavy_check_mark", "ballot_box_with_check", "done", "check", "+1", "thumbsup", "ok_hand":
		return true
	default:
		return false
	}
}

func hasSlackBroadcastMention(text string) bool {
	low := strings.ToLower(text)
	return strings.Contains(low, "<!here") || strings.Contains(low, "<!channel") || strings.Contains(low, "<!everyone")
}

func handleAccountEnvelopeWithTracked(
	ctx context.Context,
	acct AccountConfig,
	cfg Config,
	env socketEnvelope,
	slack *SlackClient,
	spawnFn SpawnFunc,
	publishEventFn EventPublishFunc,
	tracked *trackedContextSet,
) (shouldACK bool, err error) {
	if env.Type != "events_api" || len(env.Payload) == 0 {
		return true, nil
	}
	var p eventsAPIPayload
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		return true, fmt.Errorf("decode events_api payload: %w", err)
	}
	if isExternalSlackTeam(acct, p) {
		return true, nil
	}
	switch p.Event.Type {
	case "reaction_added":
		ack, spawnErr := handleReactionSpawn(ctx, acct, cfg, p, slack, spawnFn)
		if spawnErr != nil || !ack {
			return ack, spawnErr
		}
		return handleResolutionReactionEvent(ctx, acct, cfg, p, publishEventFn, tracked)
	case "app_mention", "message":
		return handleSlackMessageEventWithTracked(ctx, acct, cfg, p, publishEventFn, tracked)
	default:
		return true, nil
	}
}

func handleResolutionReactionEvent(
	ctx context.Context,
	acct AccountConfig,
	cfg Config,
	p eventsAPIPayload,
	publishEventFn EventPublishFunc,
	tracked *trackedContextSet,
) (shouldACK bool, err error) {
	if publishEventFn == nil || p.Event.Item.Type != "message" || !isResolutionEmoji(p.Event.Reaction) {
		return true, nil
	}
	itemCh := strings.TrimSpace(p.Event.Item.Channel)
	itemTS := strings.TrimSpace(p.Event.Item.TS)
	if itemCh == "" || itemTS == "" {
		return true, nil
	}
	acctID := cmp.Or(acct.ID, DefaultAccountID)
	isTracked := tracked.Matches(acctID, itemCh, "", itemTS)
	chMap, isMapped := cfg.FindChannel(acctID, itemCh)
	if !isTracked && !isMapped {
		return true, nil
	}
	emoji := NormalizeEmoji(p.Event.Reaction)
	isSelf := acct.AuthorizedUserID != "" && p.Event.User == acct.AuthorizedUserID
	dedupeID := cmp.Or(p.EventID, fmt.Sprintf("%s:%s:%s:%s", p.Event.User, itemCh, itemTS, emoji))
	chLabel := cmp.Or(chMap.ChannelName, itemCh)

	ev := events.Event{
		Type:      "slack.reaction",
		Severity:  "info",
		Source:    "slack:socket:" + acctID,
		Actor:     p.Event.User,
		Subject:   fmt.Sprintf("slack:%s:%s:%s", acctID, itemCh, itemTS),
		DedupeKey: fmt.Sprintf("slack-sm:%s:react:%s", acctID, dedupeID),
		Title:     fmt.Sprintf("Slack reaction :%s: in %s (%s)", emoji, chLabel, acctID),
		Summary:   fmt.Sprintf("Added :%s: reaction on %s:%s", emoji, chLabel, itemTS),
		Payload: map[string]any{
			"account":       acctID,
			"team_id":       acct.TeamID,
			"team_name":     acct.TeamName,
			"channel_id":    itemCh,
			"channel_name":  chMap.ChannelName,
			"ts":            itemTS,
			"reaction":      emoji,
			"user_id":       p.Event.User,
			"self":          isSelf,
			"is_resolution": true,
			"tracked":       isTracked,
		},
	}
	statusCode, pubErr := publishEventFn(ctx, ev)
	if pubErr != nil {
		if statusCode >= 400 && statusCode < 500 {
			return true, pubErr
		}
		return false, pubErr
	}
	return true, nil
}

func handleSlackMessageEventWithTracked(
	ctx context.Context,
	acct AccountConfig,
	cfg Config,
	p eventsAPIPayload,
	publishEventFn EventPublishFunc,
	tracked *trackedContextSet,
) (shouldACK bool, err error) {
	if publishEventFn == nil {
		return true, nil
	}
	ev, ok := buildSlackSocketEventWithTracked(acct, cfg, p, tracked)
	if !ok {
		return true, nil
	}
	statusCode, pubErr := publishEventFn(ctx, ev)
	if pubErr != nil {
		if statusCode >= 400 && statusCode < 500 {
			return true, pubErr
		}
		return false, pubErr
	}
	if tracked != nil && (ev.Type == "slack.dm" || ev.Type == "slack.mention" || ev.Type == "slack.message" || ev.Type == "slack.delegation") {
		tracked.AddLocal(TrackedContext{
			Account:     cmp.Or(acct.ID, DefaultAccountID),
			ChannelID:   p.Event.Channel,
			ChannelType: p.Event.ChannelType,
			ThreadTS:    p.Event.ThreadTS,
			RootTS:      p.Event.TS,
		})
	}
	return true, nil
}

func isExternalSlackTeam(acct AccountConfig, p eventsAPIPayload) bool {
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

func buildSlackDeletedEventWithTracked(
	acct AccountConfig,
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
		},
	}, true
}

func (h *listenerHub) resolveAccountBotUserID(ctx context.Context, acct *AccountConfig) {
	if h == nil || acct == nil || acct.BotUserID != "" || acct.BotToken == "" || h.slack == nil {
		return
	}
	h.botUserMu.Lock()
	cached := h.botUserByToken[acct.BotToken]
	h.botUserMu.Unlock()
	if cached != "" {
		acct.BotUserID = cached
		return
	}
	aCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	res, err := h.slack.AuthTest(aCtx, acct.BotToken)
	if err != nil || strings.TrimSpace(res.UserID) == "" {
		return
	}
	uid := strings.TrimSpace(res.UserID)
	h.botUserMu.Lock()
	if h.botUserByToken == nil {
		h.botUserByToken = map[string]string{}
	}
	h.botUserByToken[acct.BotToken] = uid
	h.botUserMu.Unlock()
	acct.BotUserID = uid
	acct.BotUser = cmp.Or(acct.BotUser, res.User)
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

func classifySlackSocketMessage(isSelf, isBotMention, isMention, isDM, isMapped, isTracked bool) (evType, sev, kindLabel string, ok bool) {
	switch {
	case isSelf && isBotMention:
		return "slack.delegation", "warn", "bot delegation", true
	case isSelf && (isMention || isDM || isMapped || isTracked):
		return "slack.self", "info", "self-message", true
	case isMention:
		return "slack.mention", "warn", "mention", true
	case isDM:
		return "slack.dm", "warn", "DM", true
	case isMapped:
		return "slack.message", "info", "message", true
	case isTracked:
		return "slack.reply", "info", "reply", true
	default:
		return "", "", "", false
	}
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

func isIgnoredSlackSocketMessage(acct AccountConfig, p eventsAPIPayload) bool {
	if (p.Event.Subtype != "" && p.Event.Subtype != "file_share") || p.Event.BotID != "" {
		return true
	}
	if acct.BotUserID != "" && p.Event.User == acct.BotUserID {
		return true
	}
	return strings.TrimSpace(p.Event.Text) == "" || p.Event.Channel == ""
}

func buildSlackSocketEventPayload(
	acct AccountConfig,
	acctID, evType string,
	chMap ChannelMapping,
	p eventsAPIPayload,
	text, threadOrTS string,
	isSelf, isTracked, isMention, isBotMention bool,
) map[string]any {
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
		"is_broadcast":    hasSlackBroadcastMention(text),
	}
	if evType == "slack.delegation" {
		payload["text"] = truncateSlackSummary(text, 4000)
		payload["request"] = truncateSlackSummary(cmp.Or(stripSlackBotMention(text, acct.BotUserID), text), 4000)
		if acct.BotUserID != "" {
			payload["bot_user_id"] = acct.BotUserID
		}
	}
	return payload
}

func buildSlackSocketEventWithTracked(acct AccountConfig, cfg Config, p eventsAPIPayload, tracked *trackedContextSet) (events.Event, bool) {
	if isExternalSlackTeam(acct, p) {
		return events.Event{}, false
	}
	acctID := cmp.Or(acct.ID, DefaultAccountID)
	chMap, isMapped := cfg.FindChannel(acctID, p.Event.Channel)
	isDM := p.Event.ChannelType == "im" || p.Event.ChannelType == "mpim"

	if p.Event.Subtype == "message_deleted" {
		return buildSlackDeletedEventWithTracked(acct, chMap, isMapped, isDM, p, tracked)
	}
	if isIgnoredSlackSocketMessage(acct, p) {
		return events.Event{}, false
	}

	text := strings.TrimSpace(p.Event.Text)
	isBotMention := p.Event.Type == "app_mention" ||
		(acct.BotUserID != "" && strings.Contains(text, "<@"+acct.BotUserID+">"))
	isUserMention := acct.AuthorizedUserID != "" && strings.Contains(text, "<@"+acct.AuthorizedUserID+">")
	isMention := isBotMention || isUserMention

	isTracked := tracked.Matches(acctID, p.Event.Channel, p.Event.ThreadTS, p.Event.TS)
	isSelf := acct.AuthorizedUserID != "" && p.Event.User == acct.AuthorizedUserID
	if isSelf && !isBotMention && !acct.AllowSelfEvents && !isTracked {
		return events.Event{}, false
	}

	evType, sev, kindLabel, ok := classifySlackSocketMessage(isSelf, isBotMention, isMention, isDM, isMapped, isTracked)
	if !ok {
		return events.Event{}, false
	}

	threadOrTS := cmp.Or(p.Event.ThreadTS, p.Event.TS)
	chLabel := cmp.Or(chMap.ChannelName, p.Event.Channel)
	return events.Event{
		Type:      evType,
		Severity:  sev,
		Source:    "slack:socket:" + acctID,
		Actor:     p.Event.User,
		Subject:   fmt.Sprintf("slack:%s:%s:%s", acctID, p.Event.Channel, threadOrTS),
		DedupeKey: slackSocketEventDedupeKey(acctID, evType, isBotMention, p),
		Title:     fmt.Sprintf("Slack %s in %s (%s)", kindLabel, chLabel, acctID),
		Summary:   truncateSlackSummary(text, 280),
		Payload:   buildSlackSocketEventPayload(acct, acctID, evType, chMap, p, text, threadOrTS, isSelf, isTracked, isMention, isBotMention),
	}, true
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

func handleReactionSpawn(
	ctx context.Context,
	acct AccountConfig,
	cfg Config,
	p eventsAPIPayload,
	slack *SlackClient,
	spawnFn SpawnFunc,
) (shouldACK bool, err error) {
	if p.Event.Item.Type != "message" || acct.AuthorizedUserID == "" || p.Event.User != acct.AuthorizedUserID {
		return true, nil
	}
	chMap, ok := cfg.FindChannel(acct.ID, p.Event.Item.Channel)
	if !ok {
		return true, nil
	}
	emoji := NormalizeEmoji(p.Event.Reaction)
	harness, ok := cfg.Emojis[emoji]
	if !ok {
		return true, nil
	}
	acctID := cmp.Or(acct.ID, DefaultAccountID)
	rawEventID := cmp.Or(p.EventID, fmt.Sprintf("%s:%s:%s:%s", p.Event.User, p.Event.Item.Channel, p.Event.Item.TS, emoji))
	eventID := rawEventID
	if acctID != DefaultAccountID {
		eventID = acctID + ":" + rawEventID
	}

	msg, err := slack.FetchMessage(ctx, acct.UserToken, p.Event.Item.Channel, p.Event.Item.TS)
	if err != nil {
		// Transient fetch error: do NOT ACK so Slack retries delivery.
		return false, err
	}
	ev := ReactionEvent{
		EventID:   eventID,
		User:      p.Event.User,
		Reaction:  emoji,
		ChannelID: p.Event.Item.Channel,
		MessageTS: p.Event.Item.TS,
	}

	req := SpawnRequest{
		Source:     "slack",
		DedupeKey:  eventID,
		MessageKey: fmt.Sprintf("slack:%s:%s:%s", acctID, ev.ChannelID, ev.MessageTS),
		Harness:    harness,
		Name:       DeterministicSessionNameForAccount(acctID, ev.ChannelID, ev.MessageTS),
		Devices:    EffectiveChannelDevices(chMap),
		Strategy:   chMap.Strategy,
		Policy:     EffectiveChannelPolicy(chMap),
		RepoPath:   chMap.RepoPath,
		UseTmux:    chMap.UseTmux,
		Prompt:     FormatTaskPrompt(acctID, ev, msg, chMap),
		Meta: map[string]string{
			"account":      acctID,
			"channel_id":   ev.ChannelID,
			"channel_name": cmp.Or(msg.ChannelName, chMap.ChannelName),
			"message_ts":   ev.MessageTS,
			"thread_ts":    msg.Message.ThreadTS,
			"reaction":     emoji,
			"user_id":      ev.User,
			"permalink":    msg.Permalink,
		},
	}

	statusCode, sErr := spawnFn(ctx, req)
	if sErr != nil {
		// 4xx indicates a configuration/validation problem: ACK to avoid Slack retry storm.
		if statusCode >= 400 && statusCode < 500 {
			return true, sErr
		}
		return false, sErr
	}
	return true, nil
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
