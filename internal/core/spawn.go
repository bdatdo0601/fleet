package core

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/session"
)

const (
	nodeRPCTimeout      = 20 * time.Second
	nodeSpawnRPCTimeout = 35 * time.Second
)

func (f *Fleet) effectiveSpawnRPCTimeout() time.Duration {
	return cmp.Or(f.spawnRPCTimeout, nodeSpawnRPCTimeout)
}

// SpawnAgentRequest configures Fleet.SpawnAgent.
type SpawnAgentRequest struct {
	Source     string            `json:"source"`
	DedupeKey  string            `json:"dedupe_key,omitempty"`
	MessageKey string            `json:"message_key,omitempty"`
	Harness    string            `json:"harness"`
	Backend    string            `json:"backend,omitempty"`
	Name       string            `json:"name"`
	Device     string            `json:"device"`
	Devices    []string          `json:"devices"`
	Strategy   string            `json:"strategy"`
	Policy     string            `json:"policy"`
	Model      string            `json:"model"`
	RepoPath   string            `json:"repo_path"`
	Prompt     string            `json:"prompt"`
	UseTmux    bool              `json:"use_tmux"`
	Meta       map[string]string `json:"meta"`
}

// SpawnAgentResult reports an immediate WS-dispatched session launch.
type SpawnAgentResult struct {
	SessionID    string          `json:"session_id,omitempty"`
	TargetDevice string          `json:"target_device"`
	Harness      string          `json:"harness"`
	Backend      string          `json:"backend"`
	SessionName  string          `json:"session_name"`
	RepoPath     string          `json:"repo_path"`
	RawID        string          `json:"raw_id,omitempty"`
	Status       string          `json:"status"`
	WorkerOnline bool            `json:"worker_online"`
	Deduplicated bool            `json:"deduplicated,omitempty"`
	Session      *agents.Session `json:"session,omitempty"`
}

// FollowUpResult reports a capability-checked follow-up dispatch over WS.
type FollowUpResult struct {
	SessionID string `json:"session_id"`
	Device    string `json:"device"`
	Accepted  bool   `json:"accepted"`
	Via       string `json:"via"`
	Mode      string `json:"mode"`
}

// RespondPendingRequest configures Fleet.RespondPendingSession.
type RespondPendingRequest struct {
	ActionID    string `json:"action_id,omitempty"`
	Decision    string `json:"decision"`
	Answer      string `json:"answer,omitempty"`
	OptionIndex int    `json:"option_index,omitempty"`
	From        string `json:"from,omitempty"`
}

// RespondPendingResult reports a capability-checked remote approval/question response over WS.
type RespondPendingResult struct {
	SessionID string `json:"session_id"`
	Device    string `json:"device"`
	Accepted  bool   `json:"accepted"`
	Via       string `json:"via"`
	ActionID  string `json:"action_id,omitempty"`
	Decision  string `json:"decision"`
}

// AskAgentResult reports a synchronous ask that resolves from the target's next TurnDigest.
type AskAgentResult struct {
	SessionID     string   `json:"session_id"`
	Device        string   `json:"device"`
	Accepted      bool     `json:"accepted"`
	Via           string   `json:"via"`
	Answered      bool     `json:"answered"`
	TimedOut      bool     `json:"timed_out,omitempty"`
	State         string   `json:"state"`
	StopReason    string   `json:"stop_reason,omitempty"`
	Answer        string   `json:"answer,omitempty"`
	FilesModified []string `json:"files_modified,omitempty"`
	GitDiffStat   string   `json:"git_diff_stat,omitempty"`
	TurnNumber    int      `json:"turn_number,omitempty"`
}

// KillAgentResult reports an immediate WS-dispatched session close.
type KillAgentResult struct {
	OK           bool   `json:"ok"`
	SessionID    string `json:"session_id"`
	Device       string `json:"device"`
	WorkerOnline bool   `json:"worker_online"`
}

// KillAllResult reports immediate close-all results across target devices.
type KillAllResult struct {
	OK             bool     `json:"ok"`
	Harness        string   `json:"harness"`
	Closed         int      `json:"closed"`
	Devices        []string `json:"devices"`
	OfflineDevices []string `json:"offline_devices"`
}

// ProvidersResult describes connected nodes, provider capability profiles, and routing defaults.
type ProvidersResult struct {
	Nodes    []agents.NodeInfo        `json:"nodes"`
	Profiles []agents.ProviderProfile `json:"profiles"`
	Config   agents.RoutingConfig     `json:"config"`
}

// InternalAdminCaller returns the trusted in-process admin device identity for internal callers such as the assistant.
func InternalAdminCaller() *registry.Device {
	return &registry.Device{Name: "admin", Grp: "admin"}
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func dedupDevices(req SpawnAgentRequest) []string {
	var rawDevs []string
	if len(req.Devices) > 0 {
		rawDevs = req.Devices
	} else if strings.TrimSpace(req.Device) != "" {
		rawDevs = []string{req.Device}
	}
	return agents.NormalizeDeviceList(rawDevs)
}

func formatActiveDeviceList(activeDevs map[string]bool) string {
	names := make([]string, 0, len(activeDevs))
	for name := range activeDevs {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func editDistance(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	if len(ra) == 0 {
		return len(rb)
	}
	if len(rb) == 0 {
		return len(ra)
	}
	prev := make([]int, len(rb)+1)
	cur := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i, ca := range ra {
		cur[0] = i + 1
		for j, cb := range rb {
			cost := 1
			if ca == cb {
				cost = 0
			}
			cur[j+1] = min(cur[j]+1, prev[j+1]+1, prev[j]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(rb)]
}

func closestDeviceName(input string, activeDevs map[string]bool) string {
	clean := strings.ToLower(strings.TrimSpace(input))
	if clean == "" || len(activeDevs) == 0 {
		return ""
	}
	names := make([]string, 0, len(activeDevs))
	for name := range activeDevs {
		names = append(names, name)
	}
	sort.Strings(names)
	best := ""
	bestDist := 3
	for _, name := range names {
		d := editDistance(clean, strings.ToLower(name))
		if d < bestDist {
			bestDist = d
			best = name
		}
	}
	return best
}

func (f *Fleet) resolveSpawnDevices(caller *registry.Device, req SpawnAgentRequest, cfg agents.RoutingConfig) ([]string, error) {
	if caller == nil {
		return nil, newFleetErr("caller authentication required", http.StatusUnauthorized)
	}
	devs := dedupDevices(req)
	if len(devs) > 0 {
		activeDevs, err := f.ActiveDeviceNames()
		if err != nil {
			return nil, err
		}
		for _, d := range devs {
			if !activeDevs[d] {
				hint := ""
				if cand := closestDeviceName(d, activeDevs); cand != "" {
					hint = fmt.Sprintf(" — did you mean %q?", cand)
				}
				return nil, newFleetErr(fmt.Sprintf("unknown or revoked device %q%s (active devices: %s)", d, hint, formatActiveDeviceList(activeDevs)), http.StatusBadRequest)
			}
			if !IsAdmin(caller) && d != caller.Name {
				return nil, newFleetErr(fmt.Sprintf("%s cannot spawn agents on %s", caller.Name, d), http.StatusForbidden)
			}
		}
		return devs, nil
	}
	if (!IsAdmin(caller) || len(cfg.DefaultDevices) == 0) && caller.Name != "" {
		return []string{caller.Name}, nil
	}
	return nil, nil
}

func (f *Fleet) resolveSpawnRepoAndScope(devs []string, sessName string, req SpawnAgentRequest, cfg agents.RoutingConfig) (repoPath, scope string, createRepoDir bool) {
	repoPath = strings.TrimSpace(req.RepoPath)
	if repoPath == "" {
		if len(devs) == 1 && f.Registry != nil {
			if lh, lErr := f.Registry.Lighthouse(); lErr == nil && lh != nil && devs[0] == lh.Name && strings.TrimSpace(cfg.Devices[lh.Name].WorkspaceDir) == "" {
				repoPath = "~"
			}
		}
		if repoPath == "" {
			repoPath = agents.DefaultSpawnRepoPath(sessName)
			createRepoDir = true
		}
	}
	switch {
	case req.Source == "slack" && req.Meta != nil && req.Meta["channel_id"] != "":
		acct := cmp.Or(req.Meta["account"], "default")
		scope = "slack:" + acct + ":" + req.Meta["channel_id"]
	case len(devs) > 0:
		scope = "devs:" + strings.Join(devs, ",")
	default:
		scope = "default"
	}
	return repoPath, scope, createRepoDir
}

func resolveSpawnSessionName(harness, rawName string) (string, error) {
	sessName := strings.TrimSpace(rawName)
	if sessName == "" {
		return "ui-" + harness + "-" + randomHex(4), nil
	}
	if err := session.ValidateName(sessName); err != nil {
		return "", newFleetErr(err.Error(), http.StatusBadRequest)
	}
	return sessName, nil
}

func (f *Fleet) defaultSpawnHarness(req SpawnAgentRequest) string {
	if strings.TrimSpace(req.Harness) != "" || f.Registry == nil {
		return req.Harness
	}
	lh, lErr := f.Registry.Lighthouse()
	if lErr != nil || lh == nil || lh.Name == "" {
		return req.Harness
	}
	dev := strings.TrimSpace(req.Device)
	if strings.EqualFold(dev, lh.Name) || (len(req.Devices) == 1 && strings.EqualFold(strings.TrimSpace(req.Devices[0]), lh.Name)) {
		return session.HarnessAgy
	}
	return req.Harness
}

// ListProviders returns connected nodes, capability profiles, and routing defaults.
func (f *Fleet) ListProviders() (ProvidersResult, error) {
	var online map[string]bool
	if f.Broker != nil {
		online = f.Broker.OnlineDevices()
	}
	nodes, err := f.Agents.ListNodes(online)
	if err != nil {
		return ProvidersResult{}, err
	}
	cfg, err := agents.LoadRoutingConfig(f.AgentConfigPath)
	if err != nil {
		return ProvidersResult{}, err
	}
	return ProvidersResult{
		Nodes:    nodes,
		Profiles: agents.DefaultProviderProfiles(),
		Config:   cfg,
	}, nil
}

type validatedSpawnParams struct {
	harness  string
	backend  string
	sessName string
	strat    string
	pol      string
}

func (f *Fleet) validateSpawnParams(req SpawnAgentRequest) (validatedSpawnParams, error) {
	harnessInput := f.defaultSpawnHarness(req)
	harness, ok := session.NormalizeHarness(harnessInput)
	if !ok {
		return validatedSpawnParams{}, newFleetErr(fmt.Sprintf("unknown harness %q (expected claude, agy, or codex)", harnessInput), http.StatusBadRequest)
	}
	rawBackend := req.Backend
	if rawBackend == "" && req.UseTmux {
		rawBackend = agents.BackendTmux
	}
	backend, err := agents.NormalizeBackend(rawBackend)
	if err != nil {
		return validatedSpawnParams{}, err
	}
	sessName, err := resolveSpawnSessionName(harness, req.Name)
	if err != nil {
		return validatedSpawnParams{}, err
	}
	strat, err := agents.NormalizeStrategy(req.Strategy)
	if err != nil {
		return validatedSpawnParams{}, err
	}
	pol, err := agents.NormalizePolicy(req.Policy)
	if err != nil {
		return validatedSpawnParams{}, err
	}
	return validatedSpawnParams{
		harness:  harness,
		backend:  backend,
		sessName: sessName,
		strat:    strat,
		pol:      pol,
	}, nil
}

func isSessionExistsErr(err error) bool {
	if errors.Is(err, session.ErrSessionExists) {
		return true
	}
	if ae, ok := errors.AsType[*agents.AgentError](err); ok {
		return ae.Status == http.StatusConflict || strings.Contains(strings.ToLower(ae.Msg), "already exists")
	}
	return false
}

func isUncertainSpawnErr(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	if ce, ok := errors.AsType[*agents.CapabilityError](err); ok && ce.Status == http.StatusGatewayTimeout {
		return true
	}
	return false
}

type spawnKeyLock struct {
	mu   sync.Mutex
	refs int
}

func canonicalSpawnLockKeys(dedupeKey, messageKey, normHarness, sessName string) []string {
	seen := map[string]bool{}
	var keys []string
	add := func(k string) {
		if k != "" && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	if dk := strings.TrimSpace(dedupeKey); dk != "" {
		add("dedupe:" + dk)
	}
	if mk := strings.TrimSpace(messageKey); mk != "" {
		add("message:" + mk)
	}
	if sn := strings.ToLower(strings.TrimSpace(sessName)); sn != "" {
		add("session:" + normHarness + ":" + sn)
	}
	slices.Sort(keys)
	return keys
}

func (f *Fleet) lockSpawnKeys(dedupeKey, messageKey, normHarness, sessName string) func() {
	keys := canonicalSpawnLockKeys(dedupeKey, messageKey, normHarness, sessName)
	if len(keys) == 0 {
		return func() {}
	}
	type heldLock struct {
		key   string
		entry *spawnKeyLock
	}
	held := make([]heldLock, 0, len(keys))
	f.spawnLocksMu.Lock()
	if f.spawnLocks == nil {
		f.spawnLocks = map[string]*spawnKeyLock{}
	}
	for _, k := range keys {
		entry := f.spawnLocks[k]
		if entry == nil {
			entry = &spawnKeyLock{}
			f.spawnLocks[k] = entry
		}
		entry.refs++
		held = append(held, heldLock{key: k, entry: entry})
	}
	f.spawnLocksMu.Unlock()

	for _, h := range held {
		h.entry.mu.Lock()
	}

	return func() {
		for _, h := range slices.Backward(held) {
			h.entry.mu.Unlock()
		}
		f.spawnLocksMu.Lock()
		for _, h := range held {
			h.entry.refs--
			if h.entry.refs == 0 && f.spawnLocks[h.key] == h.entry {
				delete(f.spawnLocks, h.key)
			}
		}
		f.spawnLocksMu.Unlock()
	}
}

func resolveDedupScope(caller *registry.Device, devs, defaultDevices []string) []string {
	if caller != nil && !IsAdmin(caller) {
		return []string{caller.Name}
	}
	if len(devs) > 0 {
		return slices.Clone(devs)
	}
	if len(defaultDevices) > 0 {
		return slices.Clone(defaultDevices)
	}
	return nil
}

func filterSessionsToDevices(live []agents.Session, allowedDevices []string) []agents.Session {
	if len(allowedDevices) == 0 {
		return live
	}
	out := make([]agents.Session, 0, len(live))
	for _, s := range live {
		if slices.Contains(allowedDevices, s.Device) {
			out = append(out, s)
		}
	}
	return out
}

func choosePrimarySession(live []agents.Session, preferredSID, preferredDevice string) (agents.Session, bool) {
	if len(live) == 0 {
		return agents.Session{}, false
	}
	if preferredSID != "" {
		for _, s := range live {
			if s.SessionID == preferredSID {
				return s, true
			}
		}
	}
	if preferredDevice != "" {
		for _, s := range live {
			if !strings.HasPrefix(s.FullRawID, "pid-") && s.Device == preferredDevice {
				return s, true
			}
		}
		for _, s := range live {
			if s.Device == preferredDevice {
				return s, true
			}
		}
		return agents.Session{}, false
	}
	for _, s := range live {
		if !strings.HasPrefix(s.FullRawID, "pid-") {
			return s, true
		}
	}
	return live[0], true
}

func (f *Fleet) killDuplicateSession(ctx context.Context, winner, dup agents.Session) {
	if dup.Device == winner.Device && dup.PID != nil && winner.PID != nil && *dup.PID > 0 && *dup.PID == *winner.PID {
		if f.Agents != nil {
			_ = f.Agents.MarkSessionClosed(dup.SessionID, "coalesced_pid_session")
		}
		return
	}
	f.dupKillMu.Lock()
	if f.dupKilling == nil {
		f.dupKilling = map[string]bool{}
	}
	if f.dupKilling[dup.SessionID] {
		f.dupKillMu.Unlock()
		return
	}
	f.dupKilling[dup.SessionID] = true
	f.dupKillMu.Unlock()
	defer func() {
		f.dupKillMu.Lock()
		delete(f.dupKilling, dup.SessionID)
		f.dupKillMu.Unlock()
	}()

	if f.Broker != nil && f.Broker.IsOnline(dup.Device) {
		rpcCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), nodeRPCTimeout)
		defer cancel()
		_ = f.Broker.Call(rpcCtx, dup.Device, agents.RPCNodeClose, agents.NodeCloseParams{
			SessionID: dup.SessionID,
			Harness:   dup.Harness,
			Name:      dup.Name,
			FullRawID: dup.FullRawID,
			PID:       dup.PID,
		}, nil)
	}
	if f.Agents != nil {
		_ = f.Agents.MarkSessionClosed(dup.SessionID, "duplicate_spawn")
	}
}

func (f *Fleet) killDuplicateSessionsAsync(ctx context.Context, winner agents.Session, live []agents.Session) {
	for _, dup := range live {
		if dup.SessionID == winner.SessionID {
			continue
		}
		go f.killDuplicateSession(ctx, winner, dup)
	}
}

// ReconcileDuplicateSpawn promotes pending spawn_dedup receipts once a session lands and terminates any duplicate live spawns.
func (f *Fleet) ReconcileDuplicateSpawn(ctx context.Context, sess agents.Session) {
	if f.Agents == nil || sess.State == "closed" || strings.TrimSpace(sess.Name) == "" {
		return
	}
	rec, err := f.Agents.LookupSpawnDedupBySessionName(sess.Harness, sess.Name)
	if err != nil || rec == nil {
		return
	}
	if len(rec.AllowedDevices) > 0 && !slices.Contains(rec.AllowedDevices, sess.Device) {
		return
	}
	live, err := f.Agents.FindLiveSessionsByName(sess.Harness, sess.Name)
	if err != nil || len(live) == 0 {
		return
	}
	if len(rec.AllowedDevices) > 0 {
		live = filterSessionsToDevices(live, rec.AllowedDevices)
	} else if rec.TargetDevice != "" {
		live = filterSessionsToDevices(live, []string{rec.TargetDevice, sess.Device})
	}
	winner, ok := choosePrimarySession(live, rec.SessionID, rec.TargetDevice)
	if !ok {
		return
	}
	if (rec.Pending || rec.SessionID == "") && !strings.HasPrefix(winner.FullRawID, "pid-") {
		_ = f.Agents.ConfirmSpawnDedupBySessionName(sess.Harness, rec.SessionName, winner)
	}
	if len(live) > 1 {
		f.killDuplicateSessionsAsync(ctx, winner, live)
	}
}

func (f *Fleet) dedupResultFromLiveSession(
	caller *registry.Device,
	allowedDevices []string,
	dedupeKey, messageKey, harness, backend, sessName, fallbackRepo string,
	winner agents.Session,
	status string,
	deduplicated bool,
) (SpawnAgentResult, error) {
	if !IsAdmin(caller) && winner.Device != caller.Name {
		return SpawnAgentResult{}, newFleetErr(fmt.Sprintf("%s cannot spawn agents on %s", caller.Name, winner.Device), http.StatusForbidden)
	}
	resolvedRepo := cmp.Or(winner.CWD, fallbackRepo)
	finalBackend := cmp.Or(winner.Backend, backend)
	finalName := cmp.Or(winner.Name, sessName)
	if f.Agents != nil && (dedupeKey != "" || messageKey != "") {
		_ = f.Agents.RecordSpawnDedup(dedupeKey, messageKey, agents.SpawnReceipt{
			SessionID:      winner.SessionID,
			TargetDevice:   winner.Device,
			Harness:        harness,
			Backend:        finalBackend,
			SessionName:    finalName,
			RepoPath:       resolvedRepo,
			RawID:          winner.FullRawID,
			AllowedDevices: allowedDevices,
		})
	}
	sCopy := winner
	return SpawnAgentResult{
		SessionID:    winner.SessionID,
		TargetDevice: winner.Device,
		Harness:      harness,
		Backend:      finalBackend,
		SessionName:  finalName,
		RepoPath:     resolvedRepo,
		RawID:        winner.FullRawID,
		Status:       status,
		WorkerOnline: f.Broker != nil && f.Broker.IsOnline(winner.Device),
		Deduplicated: deduplicated,
		Session:      &sCopy,
	}, nil
}

func (f *Fleet) buildConfirmedDedupResult(
	ctx context.Context,
	caller *registry.Device,
	rec *agents.SpawnReceipt,
	normHarness, sessName string,
) (*SpawnAgentResult, error) {
	if !IsAdmin(caller) && rec.TargetDevice != caller.Name {
		return nil, newFleetErr(fmt.Sprintf("%s cannot spawn agents on %s", caller.Name, rec.TargetDevice), http.StatusForbidden)
	}
	var storedSess *agents.Session
	if rec.SessionID != "" {
		if s, gErr := f.Agents.GetSession(rec.SessionID); gErr == nil {
			storedSess = &s
		}
	}
	scope := rec.AllowedDevices
	if !IsAdmin(caller) {
		scope = []string{caller.Name}
	} else if len(scope) == 0 && rec.TargetDevice != "" {
		scope = []string{rec.TargetDevice}
	}
	if live, lErr := f.Agents.FindLiveSessionsByName(normHarness, cmp.Or(rec.SessionName, sessName)); lErr == nil && len(live) > 0 {
		scoped := filterSessionsToDevices(live, scope)
		if winner, ok := choosePrimarySession(scoped, rec.SessionID, rec.TargetDevice); ok {
			if len(scoped) > 1 {
				f.killDuplicateSessionsAsync(ctx, winner, scoped)
			}
			if rec.SessionID == "" && !strings.HasPrefix(winner.FullRawID, "pid-") {
				_ = f.Agents.ConfirmSpawnDedupBySessionName(normHarness, cmp.Or(rec.SessionName, sessName), winner)
				storedSess = &winner
			}
		}
	}
	sid, rawID := rec.SessionID, rec.RawID
	if storedSess != nil {
		sid = cmp.Or(sid, storedSess.SessionID)
		rawID = cmp.Or(rawID, storedSess.FullRawID)
	}
	return &SpawnAgentResult{
		SessionID:    sid,
		TargetDevice: rec.TargetDevice,
		Harness:      rec.Harness,
		Backend:      rec.Backend,
		SessionName:  rec.SessionName,
		RepoPath:     rec.RepoPath,
		RawID:        rawID,
		Status:       "deduplicated",
		WorkerOnline: f.Broker != nil && f.Broker.IsOnline(rec.TargetDevice),
		Deduplicated: true,
		Session:      storedSess,
	}, nil
}

func (f *Fleet) checkExistingSpawnDedup(
	ctx context.Context,
	caller *registry.Device,
	allowedDevices []string,
	dedupeKey, messageKey, normHarness, harness, backend, sessName, repoPath string,
) (res *SpawnAgentResult, pendingDevice string, err error) {
	if (dedupeKey == "" && messageKey == "") || f.Agents == nil {
		return nil, "", nil
	}
	rec, err := f.Agents.LookupSpawnDedup(dedupeKey, messageKey)
	if err != nil {
		return nil, "", err
	}
	if rec != nil && !rec.Pending {
		res, cErr := f.buildConfirmedDedupResult(ctx, caller, rec, normHarness, sessName)
		return res, "", cErr
	}
	if rec != nil && rec.Pending {
		if !IsAdmin(caller) && rec.TargetDevice != "" && rec.TargetDevice != caller.Name {
			return nil, "", newFleetErr(fmt.Sprintf("%s cannot spawn agents on %s", caller.Name, rec.TargetDevice), http.StatusForbidden)
		}
		pendingDevice = rec.TargetDevice
	}
	if live, lErr := f.Agents.FindLiveSessionsByName(normHarness, sessName); lErr == nil && len(live) > 0 {
		scoped := filterSessionsToDevices(live, allowedDevices)
		if winner, ok := choosePrimarySession(scoped, "", pendingDevice); ok {
			dedupRes, dErr := f.dedupResultFromLiveSession(caller, allowedDevices, dedupeKey, messageKey, harness, backend, sessName, repoPath, winner, "deduplicated", true)
			if dErr != nil {
				return nil, "", dErr
			}
			if len(scoped) > 1 {
				f.killDuplicateSessionsAsync(ctx, winner, scoped)
			}
			return &dedupRes, "", nil
		}
	}
	return nil, pendingDevice, nil
}

func (f *Fleet) handleSpawnConflict(ctx context.Context, err error, allowedDevices []string, dedupeKey, messageKey, targetDevice, normHarness, harness, backend, sessName, resolvedRepo string) (SpawnAgentResult, error) {
	if !isSessionExistsErr(err) {
		return SpawnAgentResult{}, err
	}
	if (dedupeKey != "" || messageKey != "") && f.Agents != nil {
		var sid, rawID string
		var storedSess *agents.Session
		if live, lErr := f.Agents.FindLiveSessionsByName(normHarness, sessName); lErr == nil && len(live) > 0 {
			scoped := filterSessionsToDevices(live, []string{targetDevice})
			if winner, ok := choosePrimarySession(scoped, "", targetDevice); ok {
				if len(scoped) > 1 {
					f.killDuplicateSessionsAsync(ctx, winner, scoped)
				}
				sid = winner.SessionID
				rawID = winner.FullRawID
				storedSess = &winner
			}
		}
		_ = f.Agents.RecordSpawnDedup(dedupeKey, messageKey, agents.SpawnReceipt{
			SessionID:      sid,
			TargetDevice:   targetDevice,
			Harness:        harness,
			Backend:        backend,
			SessionName:    sessName,
			RepoPath:       resolvedRepo,
			RawID:          rawID,
			AllowedDevices: allowedDevices,
		})
		return SpawnAgentResult{
			SessionID:    sid,
			TargetDevice: targetDevice,
			Harness:      harness,
			Backend:      backend,
			SessionName:  sessName,
			RepoPath:     resolvedRepo,
			RawID:        rawID,
			Status:       "deduplicated",
			WorkerOnline: true,
			Deduplicated: true,
			Session:      storedSess,
		}, nil
	}
	return SpawnAgentResult{}, newFleetErr(err.Error(), http.StatusConflict)
}

func (f *Fleet) finalizeSpawnResult(
	allowedDevices []string,
	dedupeKey, messageKey, usedScope, targetDevice, harness, backend, sessName, resolvedRepo string,
	createRepoDir bool,
	rpcRes agents.NodeSpawnResult,
) SpawnAgentResult {
	_ = f.Agents.SetLastDevice(usedScope, targetDevice)
	if resolvedRepo != "" && resolvedRepo != "~" && !createRepoDir {
		_ = f.Agents.RecordPath(targetDevice, resolvedRepo, agents.RepoNameFromPath(resolvedRepo), "spawn", true)
	}

	var storedSess *agents.Session
	if rpcRes.Session != nil {
		if s, aErr := f.Agents.ApplySpawnSnapshot(targetDevice, agents.NodeEventPush{
			Session:   *rpcRes.Session,
			EventKind: agents.EventStateUpdate,
			Summary:   "spawned via fleet",
		}); aErr == nil {
			storedSess = &s
		}
	}
	sid := ""
	if storedSess != nil {
		sid = storedSess.SessionID
	}
	finalBackend := cmp.Or(rpcRes.Backend, backend)
	finalName := cmp.Or(rpcRes.Name, sessName)
	if (dedupeKey != "" || messageKey != "") && f.Agents != nil {
		_ = f.Agents.RecordSpawnDedup(dedupeKey, messageKey, agents.SpawnReceipt{
			SessionID:      sid,
			TargetDevice:   targetDevice,
			Harness:        harness,
			Backend:        finalBackend,
			SessionName:    finalName,
			RepoPath:       resolvedRepo,
			RawID:          rpcRes.RawID,
			AllowedDevices: allowedDevices,
		})
	}
	return SpawnAgentResult{
		SessionID:    sid,
		TargetDevice: targetDevice,
		Harness:      harness,
		Backend:      finalBackend,
		SessionName:  finalName,
		RepoPath:     resolvedRepo,
		RawID:        rpcRes.RawID,
		Status:       "launched",
		WorkerOnline: true,
		Session:      storedSess,
	}
}

// effectiveSpawnPolicy returns explicit if set, defaults Slack-triggered spawns to auto, and otherwise falls back to cfg.
func effectiveSpawnPolicy(cfg agents.RoutingConfig, source, explicit string) string {
	if explicit == "" && strings.EqualFold(strings.TrimSpace(source), "slack") {
		return string(session.PolicyAuto)
	}
	return cfg.EffectivePolicy(explicit)
}

func (f *Fleet) resolveSpawnTarget(
	cfg agents.RoutingConfig,
	scope string,
	selectDevs []string,
	strat, repoPath, normHarness, harness, backend string,
) (targetDevice, resolvedRepo, usedScope, resolvedBackend string, err error) {
	var onlineMap map[string]bool
	if f.Broker != nil {
		onlineMap = f.Broker.OnlineDevices()
	}
	targetDevice, resolvedRepo, usedScope, err = agents.SelectTargetDevice(cfg, scope, selectDevs, strat, repoPath, f.Agents, onlineMap)
	if err != nil {
		return "", "", "", "", err
	}
	if f.Broker == nil || !f.Broker.IsOnline(targetDevice) {
		return "", "", "", "", &agents.CapabilityError{
			Code:                  agents.ErrCodeDeviceOffline,
			Status:                http.StatusServiceUnavailable,
			Device:                targetDevice,
			Provider:              normHarness,
			Backend:               backend,
			Capability:            "spawn",
			Reason:                fmt.Sprintf("node %q is offline or asleep (no active fleet node connection)", targetDevice),
			SupportedAlternatives: []string{"fleet_providers"},
		}
	}
	resolvedBackend = backend
	if profs, ok := f.Broker.NodeProviders(targetDevice); ok {
		resolvedBack, capErr := agents.ResolveSpawnBackend(targetDevice, harness, backend, profs)
		if capErr != nil {
			return "", "", "", "", capErr
		}
		resolvedBackend = resolvedBack
	}
	return targetDevice, resolvedRepo, usedScope, resolvedBackend, nil
}

func (f *Fleet) handleSpawnRPCError(
	ctx context.Context,
	caller *registry.Device,
	allowedDevices []string,
	err error,
	dedupeKey, messageKey, usedScope, targetDevice, normHarness, harness, backend, sessName, resolvedRepo string,
	createRepoDir bool,
) (SpawnAgentResult, error) {
	if isSessionExistsErr(err) {
		return f.handleSpawnConflict(ctx, err, allowedDevices, dedupeKey, messageKey, targetDevice, normHarness, harness, backend, sessName, resolvedRepo)
	}
	hasDedupKeys := dedupeKey != "" || messageKey != ""
	if !hasDedupKeys || f.Agents == nil {
		return SpawnAgentResult{}, err
	}
	if isUncertainSpawnErr(err) {
		if live, lErr := f.Agents.FindLiveSessionsByName(normHarness, sessName); lErr == nil && len(live) > 0 {
			scoped := filterSessionsToDevices(live, allowedDevices)
			if winner, ok := choosePrimarySession(scoped, "", targetDevice); ok {
				if len(scoped) > 1 {
					f.killDuplicateSessionsAsync(ctx, winner, scoped)
				}
				_ = f.Agents.SetLastDevice(usedScope, winner.Device)
				if resolvedRepo != "" && resolvedRepo != "~" && !createRepoDir {
					_ = f.Agents.RecordPath(winner.Device, resolvedRepo, agents.RepoNameFromPath(resolvedRepo), "spawn", true)
				}
				if res, rErr := f.dedupResultFromLiveSession(caller, allowedDevices, dedupeKey, messageKey, harness, backend, sessName, resolvedRepo, winner, "launched", false); rErr == nil {
					return res, nil
				}
			}
		}
		return SpawnAgentResult{}, err
	}
	_ = f.Agents.ClearPendingSpawnDedup(dedupeKey, messageKey)
	return SpawnAgentResult{}, err
}

// SpawnAgent resolves target device/backend capabilities and launches the session immediately via WS RPC.
// Offline target nodes fail fast with *agents.CapabilityError (device_offline).
func (f *Fleet) SpawnAgent(ctx context.Context, caller *registry.Device, req SpawnAgentRequest) (SpawnAgentResult, error) {
	if caller == nil {
		return SpawnAgentResult{}, newFleetErr("caller authentication required", http.StatusUnauthorized)
	}
	params, err := f.validateSpawnParams(req)
	if err != nil {
		return SpawnAgentResult{}, err
	}
	harness, backend, sessName, strat, pol := params.harness, params.backend, params.sessName, params.strat, params.pol
	cfg, err := agents.LoadRoutingConfig(f.AgentConfigPath)
	if err != nil {
		return SpawnAgentResult{}, err
	}
	devs, err := f.resolveSpawnDevices(caller, req, cfg)
	if err != nil {
		return SpawnAgentResult{}, err
	}
	repoPath, scope, createRepoDir := f.resolveSpawnRepoAndScope(devs, sessName, req, cfg)

	dedupeKey := strings.TrimSpace(req.DedupeKey)
	messageKey := strings.TrimSpace(req.MessageKey)
	hasDedupKeys := dedupeKey != "" || messageKey != ""
	normHarness := cmp.Or(func() string { p, _ := agents.NormalizeProvider(harness); return p }(), harness)
	allowedDevices := resolveDedupScope(caller, devs, cfg.DefaultDevices)

	unlock := f.lockSpawnKeys(dedupeKey, messageKey, normHarness, sessName)
	defer unlock()

	dupRes, pendingDevice, dErr := f.checkExistingSpawnDedup(ctx, caller, allowedDevices, dedupeKey, messageKey, normHarness, harness, backend, sessName, repoPath)
	if dErr != nil {
		return SpawnAgentResult{}, dErr
	}
	if dupRes != nil {
		return *dupRes, nil
	}

	selectDevs := devs
	if pendingDevice != "" && slices.Contains(devs, pendingDevice) {
		selectDevs = []string{pendingDevice}
	}
	targetDevice, resolvedRepo, usedScope, backend, err := f.resolveSpawnTarget(cfg, scope, selectDevs, strat, repoPath, normHarness, harness, backend)
	if err != nil {
		return SpawnAgentResult{}, err
	}
	if hasDedupKeys && f.Agents != nil {
		_ = f.Agents.RecordPendingSpawnDedup(dedupeKey, messageKey, agents.SpawnReceipt{
			TargetDevice:   targetDevice,
			Harness:        harness,
			Backend:        backend,
			SessionName:    sessName,
			RepoPath:       resolvedRepo,
			AllowedDevices: allowedDevices,
		})
	}

	rpcCtx, cancel := context.WithTimeout(ctx, f.effectiveSpawnRPCTimeout())
	defer cancel()
	var rpcRes agents.NodeSpawnResult
	if err := f.Broker.Call(rpcCtx, targetDevice, agents.RPCNodeSpawn, agents.NodeSpawnParams{
		Harness:       harness,
		Backend:       backend,
		Name:          sessName,
		RepoPath:      resolvedRepo,
		CreateRepoDir: createRepoDir,
		Prompt:        strings.TrimSpace(req.Prompt),
		Model:         strings.TrimSpace(req.Model),
		Policy:        effectiveSpawnPolicy(cfg, req.Source, pol),
	}, &rpcRes); err != nil {
		return f.handleSpawnRPCError(ctx, caller, allowedDevices, err, dedupeKey, messageKey, usedScope, targetDevice, normHarness, harness, backend, sessName, resolvedRepo, createRepoDir)
	}

	res := f.finalizeSpawnResult(allowedDevices, dedupeKey, messageKey, usedScope, targetDevice, harness, backend, sessName, resolvedRepo, createRepoDir, rpcRes)
	if hasDedupKeys && f.Agents != nil {
		if live, lErr := f.Agents.FindLiveSessionsByName(normHarness, res.SessionName); lErr == nil && len(live) > 1 {
			scoped := filterSessionsToDevices(live, allowedDevices)
			if winner, ok := choosePrimarySession(scoped, res.SessionID, res.TargetDevice); ok && len(scoped) > 1 {
				f.killDuplicateSessionsAsync(ctx, winner, scoped)
			}
		}
	}
	return res, nil
}

// FollowUpSession validates effective capabilities and dispatches a follow-up prompt over WS RPC.
func (f *Fleet) FollowUpSession(ctx context.Context, caller *registry.Device, from, target, message, mode string) (FollowUpResult, error) {
	if caller == nil {
		return FollowUpResult{}, newFleetErr("caller authentication required", http.StatusUnauthorized)
	}
	text := strings.TrimSpace(message)
	if text == "" {
		return FollowUpResult{}, newFleetErr("follow-up message is required", http.StatusBadRequest)
	}
	if ch, ok := agents.ParseAssistantTarget(target); ok {
		return f.followUpAssistant(ctx, caller, from, target, ch, text)
	}
	normMode, err := agents.NormalizeFollowUpMode(mode)
	if err != nil {
		return FollowUpResult{}, err
	}
	sess, err := f.Agents.GetSession(target)
	if err != nil {
		return FollowUpResult{}, err
	}
	if !IsAdmin(caller) && sess.Device != caller.Name {
		return FollowUpResult{}, newFleetErr(fmt.Sprintf("%s cannot control session on %s", caller.Name, sess.Device), http.StatusForbidden)
	}
	if capErr := agents.EvaluateFollowUpCapability(sess, normMode); capErr != nil {
		return FollowUpResult{}, capErr
	}
	if f.Broker == nil {
		return FollowUpResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeDeviceOffline,
			Status:     http.StatusServiceUnavailable,
			Device:     sess.Device,
			SessionID:  sess.SessionID,
			Capability: "follow_up",
			Reason:     fmt.Sprintf("node %q is offline", sess.Device),
		}
	}
	fromLabel := cmp.Or(strings.TrimSpace(from), caller.Name)
	rpcCtx, cancel := context.WithTimeout(ctx, nodeRPCTimeout)
	defer cancel()
	var rpcRes agents.NodeFollowUpResult
	if err := f.Broker.Call(rpcCtx, sess.Device, agents.RPCNodeFollowUp, agents.NodeFollowUpParams{
		SessionID: sess.SessionID,
		Harness:   sess.Harness,
		Backend:   sess.Backend,
		FullRawID: sess.FullRawID,
		PID:       sess.PID,
		Message:   text,
		Mode:      normMode,
		From:      fromLabel,
	}, &rpcRes); err != nil {
		return FollowUpResult{}, err
	}
	effMode := cmp.Or(rpcRes.Mode, normMode)
	if rpcRes.Accepted {
		_, _ = f.Agents.RecordSessionFollowUp(sess.SessionID, fromLabel, text, effMode, rpcRes.Via)
	}
	return FollowUpResult{
		SessionID: sess.SessionID,
		Device:    sess.Device,
		Accepted:  rpcRes.Accepted,
		Via:       rpcRes.Via,
		Mode:      effMode,
	}, nil
}

// RespondPendingSession validates effective capabilities and dispatches a pending permission/question response over WS RPC.
func (f *Fleet) RespondPendingSession(ctx context.Context, caller *registry.Device, from, target string, req RespondPendingRequest) (RespondPendingResult, error) {
	if caller == nil {
		return RespondPendingResult{}, newFleetErr("caller authentication required", http.StatusUnauthorized)
	}
	normDec, err := agents.NormalizeRespondDecision(req.Decision)
	if err != nil {
		return RespondPendingResult{}, err
	}
	sess, err := f.Agents.GetSession(target)
	if err != nil {
		return RespondPendingResult{}, err
	}
	if !IsAdmin(caller) && sess.Device != caller.Name {
		return RespondPendingResult{}, newFleetErr(fmt.Sprintf("%s cannot respond to session on %s", caller.Name, sess.Device), http.StatusForbidden)
	}
	if capErr := agents.EvaluateRespondPendingCapability(sess, req.ActionID); capErr != nil {
		return RespondPendingResult{}, capErr
	}
	if f.Broker == nil {
		return RespondPendingResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeDeviceOffline,
			Status:     http.StatusServiceUnavailable,
			Device:     sess.Device,
			SessionID:  sess.SessionID,
			Capability: "remote_approve",
			Reason:     fmt.Sprintf("node %q is offline", sess.Device),
		}
	}
	actionID := cmp.Or(strings.TrimSpace(req.ActionID), sess.PendingAction["action_id"])
	rpcCtx, cancel := context.WithTimeout(ctx, nodeRPCTimeout)
	defer cancel()
	var rpcRes agents.NodeRespondPendingResult
	if err := f.Broker.Call(rpcCtx, sess.Device, agents.RPCNodeRespondPending, agents.NodeRespondPendingParams{
		SessionID:   sess.SessionID,
		Harness:     sess.Harness,
		Backend:     sess.Backend,
		FullRawID:   sess.FullRawID,
		PID:         sess.PID,
		ActionID:    actionID,
		Decision:    normDec,
		Answer:      strings.TrimSpace(req.Answer),
		OptionIndex: req.OptionIndex,
		From:        cmp.Or(strings.TrimSpace(from), strings.TrimSpace(req.From), caller.Name),
	}, &rpcRes); err != nil {
		return RespondPendingResult{}, err
	}
	return RespondPendingResult{
		SessionID: sess.SessionID,
		Device:    sess.Device,
		Accepted:  rpcRes.Accepted,
		Via:       rpcRes.Via,
		ActionID:  cmp.Or(rpcRes.ActionID, actionID),
		Decision:  cmp.Or(rpcRes.Decision, normDec),
	}, nil
}

// AskSession dispatches a capability-checked follow-up and waits for the target's next TurnDigest final response.
func (f *Fleet) AskSession(ctx context.Context, caller *registry.Device, from, target, question string, timeoutSec float64) (AskAgentResult, error) {
	sess, err := f.Agents.GetSession(target)
	if err != nil {
		return AskAgentResult{}, err
	}
	prevTurns := sess.TurnCount
	fu, err := f.FollowUpSession(ctx, caller, from, sess.SessionID, question, agents.FollowUpWakeIdle)
	if err != nil {
		return AskAgentResult{}, err
	}
	if timeoutSec <= 0 {
		timeoutSec = 30
	}
	timeoutSec = min(timeoutSec, 180)
	updated, timedOut, err := f.Agents.WaitForNextTurnDigest(ctx, sess.SessionID, prevTurns, time.Duration(timeoutSec*float64(time.Second)))
	if err != nil {
		return AskAgentResult{}, err
	}
	res := AskAgentResult{
		SessionID:  sess.SessionID,
		Device:     sess.Device,
		Accepted:   fu.Accepted,
		Via:        fu.Via,
		TimedOut:   timedOut,
		State:      updated.State,
		StopReason: updated.StopReason,
		TurnNumber: updated.TurnCount,
	}
	if !timedOut && updated.LastDigest != nil && updated.TurnCount > prevTurns {
		res.Answered = true
		res.Answer = updated.LastDigest.FinalAssistant
		res.FilesModified = updated.LastDigest.FilesModified
		res.GitDiffStat = updated.LastDigest.GitDiffStat
	}
	return res, nil
}

// ReadSessionArtifact fetches an artifact, git diff, or transcript directly from the target node over WS RPC.
func (f *Fleet) ReadSessionArtifact(ctx context.Context, caller *registry.Device, target, kind, path string, finalOnly bool, lastN, maxChars int) (agents.NodeReadArtifactResult, error) {
	if caller == nil {
		return agents.NodeReadArtifactResult{}, newFleetErr("caller authentication required", http.StatusUnauthorized)
	}
	sess, err := f.Agents.GetSession(target)
	if err != nil {
		return agents.NodeReadArtifactResult{}, err
	}
	if !IsAdmin(caller) && sess.Device != caller.Name {
		return agents.NodeReadArtifactResult{}, newFleetErr(fmt.Sprintf("%s cannot read artifacts on %s", caller.Name, sess.Device), http.StatusForbidden)
	}
	if f.Broker == nil {
		return agents.NodeReadArtifactResult{}, &agents.CapabilityError{
			Code:       agents.ErrCodeDeviceOffline,
			Status:     http.StatusServiceUnavailable,
			Device:     sess.Device,
			SessionID:  sess.SessionID,
			Capability: "read_artifacts",
			Reason:     fmt.Sprintf("node %q is offline", sess.Device),
		}
	}
	rpcCtx, cancel := context.WithTimeout(ctx, nodeRPCTimeout)
	defer cancel()
	var res agents.NodeReadArtifactResult
	err = f.Broker.Call(rpcCtx, sess.Device, agents.RPCNodeReadArtifact, agents.NodeReadArtifactParams{
		SessionID:      sess.SessionID,
		Harness:        sess.Harness,
		FullRawID:      sess.FullRawID,
		CWD:            sess.CWD,
		TranscriptPath: sess.TranscriptPath,
		Kind:           kind,
		Path:           path,
		FinalOnly:      finalOnly,
		LastN:          lastN,
		MaxChars:       maxChars,
	}, &res)
	return res, err
}

// KillAgent closes target session immediately via WS RPC and marks it closed in Hub.
func (f *Fleet) KillAgent(caller *registry.Device, sessionID string) (KillAgentResult, error) {
	return f.KillAgentContext(context.Background(), caller, sessionID)
}

// KillAgentContext closes target session via WS RPC and marks it closed in Hub.
func (f *Fleet) KillAgentContext(ctx context.Context, caller *registry.Device, sessionID string) (KillAgentResult, error) {
	if caller == nil {
		return KillAgentResult{}, newFleetErr("caller authentication required", http.StatusUnauthorized)
	}
	if strings.TrimSpace(sessionID) == "" {
		return KillAgentResult{}, newFleetErr("session_id is required", http.StatusBadRequest)
	}
	detail, err := f.Agents.GetSession(sessionID)
	if err != nil {
		return KillAgentResult{}, err
	}
	if !IsAdmin(caller) && detail.Device != caller.Name {
		return KillAgentResult{}, newFleetErr(fmt.Sprintf("%s cannot kill session on %s", caller.Name, detail.Device), http.StatusForbidden)
	}
	online := f.Broker != nil && f.Broker.IsOnline(detail.Device)
	if online {
		rpcCtx, cancel := context.WithTimeout(ctx, nodeRPCTimeout)
		defer cancel()
		_ = f.Broker.Call(rpcCtx, detail.Device, agents.RPCNodeClose, agents.NodeCloseParams{
			SessionID: detail.SessionID,
			Harness:   detail.Harness,
			Name:      detail.Name,
			FullRawID: detail.FullRawID,
			PID:       detail.PID,
		}, nil)
	}
	_ = f.Agents.MarkSessionClosed(detail.SessionID, "closed_by_fleet")
	return KillAgentResult{
		OK:           true,
		SessionID:    detail.SessionID,
		Device:       detail.Device,
		WorkerOnline: online,
	}, nil
}

func (f *Fleet) resolveKillAllParams(caller *registry.Device, rawHarness, rawDevice string) (agentHarness, sessHarness, targetDevice string, err error) {
	cleanHarness := strings.ToLower(strings.TrimSpace(rawHarness))
	sessHarness = "all"
	if cleanHarness != "" && cleanHarness != "all" {
		norm, ok := session.NormalizeHarness(cleanHarness)
		if !ok {
			return "", "", "", newFleetErr(fmt.Sprintf("unknown harness %q (expected claude, agy, codex, or all)", rawHarness), http.StatusBadRequest)
		}
		sessHarness = norm
		if norm == session.HarnessAgy {
			agentHarness = "antigravity"
		} else {
			agentHarness = norm
		}
	}
	targetDevice = strings.TrimSpace(rawDevice)
	if !IsAdmin(caller) {
		if targetDevice != "" && targetDevice != caller.Name {
			return "", "", "", newFleetErr(fmt.Sprintf("%s cannot kill agents on %s", caller.Name, targetDevice), http.StatusForbidden)
		}
		targetDevice = caller.Name
	} else if targetDevice != "" {
		activeDevs, aErr := f.ActiveDeviceNames()
		if aErr != nil {
			return "", "", "", aErr
		}
		if !activeDevs[targetDevice] {
			return "", "", "", newFleetErr(fmt.Sprintf("unknown or revoked device %q (active devices: %s)", targetDevice, formatActiveDeviceList(activeDevs)), http.StatusBadRequest)
		}
	}
	return agentHarness, sessHarness, targetDevice, nil
}

// KillAllAgents closes matching live sessions immediately via WS RPC across online target devices.
func (f *Fleet) KillAllAgents(ctx context.Context, caller *registry.Device, rawHarness, rawDevice string) (KillAllResult, error) {
	if caller == nil {
		return KillAllResult{}, newFleetErr("caller authentication required", http.StatusUnauthorized)
	}
	agentHarness, sessHarness, targetDevice, err := f.resolveKillAllParams(caller, rawHarness, rawDevice)
	if err != nil {
		return KillAllResult{}, err
	}
	liveSessions, err := f.Agents.ListSessions(targetDevice, "", agentHarness, "", false)
	if err != nil {
		return KillAllResult{}, err
	}
	targetsByDevice := map[string][]agents.NodeCloseParams{}
	for _, s := range liveSessions {
		targetsByDevice[s.Device] = append(targetsByDevice[s.Device], agents.NodeCloseParams{
			SessionID: s.SessionID,
			Harness:   s.Harness,
			Name:      s.Name,
			FullRawID: s.FullRawID,
			PID:       s.PID,
		})
	}

	var onlineDevices map[string]bool
	if f.Broker != nil {
		onlineDevices = f.Broker.OnlineDevices()
	}
	devSet := map[string]bool{}
	if targetDevice != "" {
		devSet[targetDevice] = true
	} else {
		for d := range targetsByDevice {
			devSet[d] = true
		}
		for d, online := range onlineDevices {
			if online {
				devSet[d] = true
			}
		}
	}
	targetDevices := make([]string, 0, len(devSet))
	for d := range devSet {
		targetDevices = append(targetDevices, d)
	}
	slices.Sort(targetDevices)

	var offlineDevices []string
	for _, dev := range targetDevices {
		if !onlineDevices[dev] {
			offlineDevices = append(offlineDevices, dev)
			continue
		}
		rpcCtx, cancel := context.WithTimeout(ctx, nodeRPCTimeout)
		_ = f.Broker.Call(rpcCtx, dev, agents.RPCNodeCloseAll, agents.NodeCloseAllParams{
			Harness: sessHarness,
			Targets: targetsByDevice[dev],
		}, nil)
		cancel()
	}
	for _, s := range liveSessions {
		_ = f.Agents.MarkSessionClosed(s.SessionID, "closed_by_fleet")
	}
	return KillAllResult{
		OK:             true,
		Harness:        cmp.Or(agentHarness, "all"),
		Closed:         len(liveSessions),
		Devices:        targetDevices,
		OfflineDevices: offlineDevices,
	}, nil
}
