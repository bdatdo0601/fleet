package core

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/session"
)

// SpawnAgentRequest configures Fleet.SpawnAgent.
type SpawnAgentRequest struct {
	Source     string            `json:"source"`
	DedupeKey  string            `json:"dedupe_key"`
	MessageKey string            `json:"message_key"`
	Harness    string            `json:"harness"`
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

// SpawnAgentResult reports the queued agent job and target worker availability.
type SpawnAgentResult struct {
	Job          agents.Job `json:"job"`
	WorkerOnline bool       `json:"worker_online"`
	Deduplicated bool       `json:"deduplicated,omitempty"`
}

// KillAgentResult reports a queued agent kill job.
type KillAgentResult struct {
	OK           bool       `json:"ok"`
	SessionID    string     `json:"session_id"`
	Device       string     `json:"device"`
	Job          agents.Job `json:"job"`
	WorkerOnline bool       `json:"worker_online"`
}

// KillAllResult reports queued kill-all jobs across target devices.
type KillAllResult struct {
	OK             bool         `json:"ok"`
	Harness        string       `json:"harness"`
	Deregistered   int          `json:"deregistered"`
	Devices        []string     `json:"devices"`
	OfflineDevices []string     `json:"offline_devices"`
	Jobs           []agents.Job `json:"jobs"`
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
				return nil, newFleetErr(fmt.Sprintf("unknown or revoked device %q (active devices: %s)", d, formatActiveDeviceList(activeDevs)), http.StatusBadRequest)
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

func (f *Fleet) resolveSpawnRepoAndScope(devs []string, req SpawnAgentRequest, cfg agents.RoutingConfig) (repoPath, scope string) {
	repoPath = strings.TrimSpace(req.RepoPath)
	if len(devs) == 1 {
		if lh, lErr := f.Registry.Lighthouse(); lErr == nil && lh != nil && devs[0] == lh.Name && repoPath == "" && strings.TrimSpace(cfg.Devices[lh.Name].WorkspaceDir) == "" {
			repoPath = "~"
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
	return repoPath, scope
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

// SpawnAgent queues an agent spawn job on the selected Mac device and records tracked paths.
func (f *Fleet) SpawnAgent(ctx context.Context, caller *registry.Device, req SpawnAgentRequest) (SpawnAgentResult, error) {
	if caller == nil {
		return SpawnAgentResult{}, newFleetErr("caller authentication required", http.StatusUnauthorized)
	}
	req.Harness = f.defaultSpawnHarness(req)
	harness, ok := session.NormalizeHarness(req.Harness)
	if !ok {
		return SpawnAgentResult{}, newFleetErr(fmt.Sprintf("unknown harness %q (expected claude, agy, or codex)", req.Harness), http.StatusBadRequest)
	}
	sessName, err := resolveSpawnSessionName(harness, req.Name)
	if err != nil {
		return SpawnAgentResult{}, err
	}
	strat, err := agents.NormalizeStrategy(req.Strategy)
	if err != nil {
		return SpawnAgentResult{}, err
	}
	pol, err := agents.NormalizePolicy(req.Policy)
	if err != nil {
		return SpawnAgentResult{}, err
	}
	cfg, err := agents.LoadRoutingConfig(f.AgentConfigPath)
	if err != nil {
		return SpawnAgentResult{}, err
	}
	devs, err := f.resolveSpawnDevices(caller, req, cfg)
	if err != nil {
		return SpawnAgentResult{}, err
	}
	repoPath, scope := f.resolveSpawnRepoAndScope(devs, req, cfg)

	f.spawnMu.Lock()
	defer f.spawnMu.Unlock()

	now := time.Now()
	targetDevice, resolvedRepo, usedScope, err := agents.SelectTargetDevice(cfg, scope, devs, strat, repoPath, f.Agents, now)
	if err != nil {
		return SpawnAgentResult{}, err
	}
	onlineWorkers, _ := f.Agents.OnlineWorkers(now, agents.WorkerOnlineWindow)
	workerOnline := onlineWorkers[targetDevice]

	source := cmp.Or(strings.TrimSpace(req.Source), "api")
	if !IsAdmin(caller) && source == "slack" {
		source = "api"
	}
	callerName := cmp.Or(caller.Name, "admin")
	inserted, job, err := f.Agents.EnqueueJobContext(ctx, agents.Job{
		Source:       source,
		Action:       "spawn",
		DedupeKey:    strings.TrimSpace(req.DedupeKey),
		MessageKey:   strings.TrimSpace(req.MessageKey),
		RequestedBy:  callerName,
		TargetDevice: targetDevice,
		RepoPath:     resolvedRepo,
		UseTmux:      req.UseTmux,
		Policy:       cfg.EffectivePolicy(pol),
		Model:        strings.TrimSpace(req.Model),
		Harness:      harness,
		SessionName:  sessName,
		Prompt:       strings.TrimSpace(req.Prompt),
		Meta:         req.Meta,
	})
	if err != nil {
		return SpawnAgentResult{}, err
	}
	if inserted {
		_ = f.Agents.SetLastDevice(usedScope, targetDevice)
		if resolvedRepo != "" && resolvedRepo != "~" {
			_ = f.Agents.RecordPath(targetDevice, resolvedRepo, agents.RepoNameFromPath(resolvedRepo), "spawn", true)
		}
	}
	return SpawnAgentResult{Job: job, WorkerOnline: workerOnline, Deduplicated: !inserted}, nil
}

// KillAgent queues an agent kill job for target sessionID and deregisters it immediately.
func (f *Fleet) KillAgent(caller *registry.Device, sessionID string) (KillAgentResult, error) {
	return f.KillAgentContext(context.Background(), caller, sessionID)
}

// KillAgentContext queues an agent kill job for target sessionID using ctx and deregisters it immediately.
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
	sessHarness, ok := session.NormalizeHarness(detail.Harness)
	if !ok {
		sessHarness = detail.Harness
	}
	targetPayload, _ := json.Marshal(session.KillTarget{
		SessionID: detail.SessionID,
		Harness:   sessHarness,
		Name:      detail.Name,
		FullRawID: detail.FullRawID,
		PID:       detail.PID,
	})
	onlineWorkers, _ := f.Agents.OnlineWorkers(time.Now(), agents.WorkerOnlineWindow)
	callerName := cmp.Or(caller.Name, "admin")
	_, job, err := f.Agents.EnqueueJobContext(ctx, agents.Job{
		Source:       "api",
		Action:       "kill",
		RequestedBy:  callerName,
		TargetDevice: detail.Device,
		Harness:      sessHarness,
		SessionName:  cmp.Or(detail.Name, detail.FullRawID, detail.SessionID),
		Prompt:       string(targetPayload),
	})
	if err != nil {
		return KillAgentResult{}, err
	}
	_ = f.Agents.DeregisterAny(detail.SessionID)
	return KillAgentResult{
		OK:           true,
		SessionID:    detail.SessionID,
		Device:       detail.Device,
		Job:          job,
		WorkerOnline: onlineWorkers[detail.Device],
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

// KillAllAgents queues kill-all jobs across target device(s) and deregisters matching live sessions.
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
	targetsByDevice := map[string][]session.KillTarget{}
	for _, s := range liveSessions {
		h, ok := session.NormalizeHarness(s.Harness)
		if !ok {
			h = s.Harness
		}
		targetsByDevice[s.Device] = append(targetsByDevice[s.Device], session.KillTarget{
			SessionID: s.SessionID,
			Harness:   h,
			Name:      s.Name,
			FullRawID: s.FullRawID,
			PID:       s.PID,
		})
	}

	onlineWorkers, _ := f.Agents.OnlineWorkers(time.Now(), agents.WorkerOnlineWindow)
	var targetDevices []string
	if targetDevice != "" {
		targetDevices = []string{targetDevice}
	} else {
		devSet := map[string]bool{}
		for d := range targetsByDevice {
			devSet[d] = true
		}
		for d, online := range onlineWorkers {
			if online {
				devSet[d] = true
			}
		}
		for d := range devSet {
			targetDevices = append(targetDevices, d)
		}
		slices.Sort(targetDevices)
	}

	callerName := cmp.Or(caller.Name, "admin")
	var jobs []agents.Job
	var offlineDevices []string
	for _, dev := range targetDevices {
		targetsJSON, _ := json.Marshal(targetsByDevice[dev])
		_, job, jErr := f.Agents.EnqueueJobContext(ctx, agents.Job{
			Source:       "api",
			Action:       "kill-all",
			RequestedBy:  callerName,
			TargetDevice: dev,
			Harness:      sessHarness,
			SessionName:  "kill-all-" + sessHarness,
			Prompt:       string(targetsJSON),
		})
		if jErr != nil {
			return KillAllResult{}, jErr
		}
		jobs = append(jobs, job)
		if !onlineWorkers[dev] {
			offlineDevices = append(offlineDevices, dev)
		}
	}
	for _, s := range liveSessions {
		_ = f.Agents.DeregisterAny(s.SessionID)
	}
	return KillAllResult{
		OK:             true,
		Harness:        cmp.Or(agentHarness, "all"),
		Deregistered:   len(liveSessions),
		Devices:        targetDevices,
		OfflineDevices: offlineDevices,
		Jobs:           jobs,
	}, nil
}
