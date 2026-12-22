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
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/events"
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
	Source     string             `json:"source"`
	Scope      string             `json:"scope,omitempty"`
	DedupeKey  string             `json:"dedupe_key,omitempty"`
	MessageKey string             `json:"message_key,omitempty"`
	Harness    string             `json:"harness"`
	Backend    string             `json:"backend,omitempty"`
	Name       string             `json:"name"`
	Device     string             `json:"device"`
	Devices    []string           `json:"devices"`
	Strategy   string             `json:"strategy"`
	Policy     string             `json:"policy"`
	Model      string             `json:"model"`
	RepoPath   string             `json:"repo_path"`
	Prompt     string             `json:"prompt"`
	UseTmux    bool               `json:"use_tmux"`
	Role       string             `json:"role,omitempty"`
	Meta       map[string]string  `json:"meta"`
	Links      []events.EventLink `json:"links,omitempty"`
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
	case strings.TrimSpace(req.Scope) != "":
		scope = strings.TrimSpace(req.Scope)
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

func (f *Fleet) finalizeSpawnResult(
	allowedDevices []string,
	dedupeKey, messageKey, usedScope, targetDevice, harness, backend, sessName, resolvedRepo string,
	createRepoDir bool,
	links []events.EventLink,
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
		if len(links) > 0 && f.Agents != nil {
			if updated, lErr := f.Agents.AddSessionLinks(sid, links); lErr == nil {
				storedSess = &updated
			}
		}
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

// effectiveSpawnPolicy returns explicit if set, defaults plugin-triggered spawns to auto, and otherwise falls back to cfg.
func effectiveSpawnPolicy(cfg agents.RoutingConfig, source, explicit string) string {
	if explicit == "" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(source)), "plugin:") {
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

	candidates := cfg.EffectiveDevices(devs)
	if pendingDevice != "" && slices.Contains(candidates, pendingDevice) {
		candidates = []string{pendingDevice}
	}
	rpcCtx, cancel := context.WithTimeout(ctx, f.effectiveSpawnRPCTimeout())
	defer cancel()
	var res SpawnAgentResult
	for {
		targetDevice, resolvedRepo, usedScope, resolvedBackend, err := f.resolveSpawnTarget(cfg, scope, candidates, strat, repoPath, normHarness, harness, backend)
		if err != nil {
			return SpawnAgentResult{}, err
		}
		launch := agents.NodeSpawnParams{
			Harness: harness, Backend: resolvedBackend, Name: sessName,
			RepoPath: resolvedRepo, CreateRepoDir: createRepoDir,
			Prompt: strings.TrimSpace(req.Prompt), Model: strings.TrimSpace(req.Model),
			Policy: effectiveSpawnPolicy(cfg, req.Source, pol),
		}
		rpcRes, err := f.dispatchSpawn(rpcCtx, targetDevice, launch, allowedDevices, dedupeKey, messageKey)
		if err == nil {
			res = f.finalizeSpawnResult(allowedDevices, dedupeKey, messageKey, usedScope, targetDevice, harness, resolvedBackend, sessName, resolvedRepo, createRepoDir, req.Links, rpcRes)
			break
		}
		candidates = f.remainingSpawnDevices(candidates, targetDevice, launch, err)
		if len(candidates) > 0 {
			if hasDedupKeys && f.Agents != nil {
				_ = f.Agents.ClearPendingSpawnDedup(dedupeKey, messageKey)
			}
			continue
		}
		return f.handleSpawnRPCError(ctx, caller, allowedDevices, err, dedupeKey, messageKey, usedScope, targetDevice, normHarness, harness, resolvedBackend, sessName, resolvedRepo, createRepoDir)
	}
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
