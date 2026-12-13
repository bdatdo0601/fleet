package session

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
)

const (
	// DefaultProviderUpdateInterval throttles successful/up-to-date provider update checks.
	DefaultProviderUpdateInterval = 6 * time.Hour
	// DefaultProviderUpdateErrorCooldown avoids hammering a failing package manager on every sync tick.
	DefaultProviderUpdateErrorCooldown = 30 * time.Minute
	// DefaultProviderDeferredLogCooldown throttles repeated "skipped: active session" log lines.
	DefaultProviderDeferredLogCooldown = 1 * time.Hour

	providerUpdateInspectTimeout    = 30 * time.Second
	providerUpdateBrewUpdateTimeout = 2 * time.Minute
	providerUpdateUpgradeTimeout    = 3 * time.Minute
	providerUpdateVersionTimeout    = 10 * time.Second
)

// ProviderUpdateOpts configures SyncProviderUpdates.
type ProviderUpdateOpts struct {
	StatePath     string
	PathEnv       string
	Interval      time.Duration
	ErrorCooldown time.Duration
	Force         bool
	Now           func() time.Time
}

// ProviderUpdateResult reports the check/upgrade outcome for one session provider or backend.
type ProviderUpdateResult struct {
	Name          string
	Method        string
	OldVersion    string
	NewVersion    string
	Updated       bool
	SkippedReason string
	LogSkipped    bool
	Err           error
}

type providerTarget struct {
	name               string
	binary             string
	harness            string
	backend            string
	brewCasks          []string
	brewFormulae       []string
	supportsSelfUpdate bool
	lockPath           string
}

type providerUpdateState struct {
	LastBrewUpdateAt time.Time                           `json:"last_brew_update_at,omitzero"`
	Targets          map[string]providerTargetUpdateInfo `json:"targets,omitempty"`
}

type providerTargetUpdateInfo struct {
	LastCheckedAt     time.Time `json:"last_checked_at,omitzero"`
	LastUpdatedAt     time.Time `json:"last_updated_at,omitzero"`
	LastErrorAt       time.Time `json:"last_error_at,omitzero"`
	LastDeferredLogAt time.Time `json:"last_deferred_log_at,omitzero"`
	LastVersion       string    `json:"last_version,omitempty"`
	LastError         string    `json:"last_error,omitempty"`
	Method            string    `json:"method,omitempty"`
}

type classifiedTarget struct {
	index    int
	target   providerTarget
	method   string
	brewName string
	binPath  string
}

type brewInventory struct {
	available bool
	prefix    string
	casks     map[string]bool
	formulae  map[string]bool
}

type brewOutdatedEntry struct {
	Name              string   `json:"name"`
	InstalledVersions []string `json:"installed_versions"`
	CurrentVersion    string   `json:"current_version"`
	Pinned            bool     `json:"pinned"`
}

type brewOutdatedReport struct {
	Formulae []brewOutdatedEntry `json:"formulae"`
	Casks    []brewOutdatedEntry `json:"casks"`
}

// SyncProviderUpdates checks installed Fleet session providers and backends for updates and upgrades
// idle ones without interrupting any active Fleet-managed sessions.
func SyncProviderUpdates(ctx context.Context, opts ProviderUpdateOpts) ([]ProviderUpdateResult, error) {
	if !opts.Force && os.Getenv("FLEET_SKIP_PROVIDER_UPDATES") == "1" {
		return nil, nil
	}

	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	statePath := cmp.Or(strings.TrimSpace(opts.StatePath), paths.SessionProviderUpdateStatePath())
	pathEnv := cmp.Or(strings.TrimSpace(opts.PathEnv), providerPathEnv(os.Getenv("PATH"), ""))
	interval := resolveProviderUpdateInterval(opts.Interval)
	errorCooldown := resolveProviderErrorCooldown(opts.ErrorCooldown)

	stateDir := filepath.Dir(statePath)
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return nil, err
	}
	removeLock, err := acquireUpgradeLock(filepath.Join(stateDir, "provider-updates.lock"))
	if err != nil {
		return nil, nil
	}
	defer removeLock()

	state, err := loadProviderUpdateState(statePath)
	if err != nil {
		return nil, err
	}

	targets := defaultProviderTargets(stateDir)
	results := make([]ProviderUpdateResult, len(targets))
	dueIndices := filterDueProviderTargets(targets, &state, results, opts.Force, now, interval, errorCooldown)
	if len(dueIndices) == 0 {
		return results, nil
	}

	idleIndices := filterIdleProviderTargets(ctx, targets, dueIndices, &state, results, pathEnv, now, statePath)
	if len(idleIndices) == 0 {
		return results, nil
	}

	brewTargets, selfTargets := classifyProviderTargets(ctx, targets, idleIndices, &state, results, pathEnv, now, statePath)
	if len(brewTargets) > 0 && ctx.Err() == nil {
		runBrewProviderUpdates(ctx, brewTargets, &state, results, pathEnv, opts.Force, now, interval, statePath)
	}
	for _, item := range selfTargets {
		if ctx.Err() != nil {
			break
		}
		runSelfUpdateProviderTarget(ctx, item, &state, results, pathEnv, now, statePath)
	}
	return results, nil
}

func providerPathEnv(basePath, home string) string {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if home != "" {
		localBin := filepath.Join(home, ".local", "bin")
		if fi, err := os.Stat(localBin); err == nil && fi.IsDir() {
			basePath = paths.MergePathEnv(localBin, basePath)
		}
	}
	return AugmentedPath(basePath, home)
}

func resolveProviderUpdateInterval(explicit time.Duration) time.Duration {
	if explicit < 0 {
		return 0
	}
	if explicit > 0 {
		return explicit
	}
	if raw := strings.TrimSpace(os.Getenv("FLEET_PROVIDER_UPDATE_INTERVAL")); raw != "" {
		if raw == "0" {
			return 0
		}
		if d, err := time.ParseDuration(raw); err == nil {
			if d <= 0 {
				return 0
			}
			return d
		}
	}
	return DefaultProviderUpdateInterval
}

func resolveProviderErrorCooldown(explicit time.Duration) time.Duration {
	if explicit < 0 {
		return 0
	}
	if explicit > 0 {
		return explicit
	}
	return DefaultProviderUpdateErrorCooldown
}

func defaultProviderTargets(stateDir string) []providerTarget {
	return []providerTarget{
		{
			name:               "claude",
			binary:             "claude",
			harness:            HarnessClaude,
			brewCasks:          []string{"claude-code@latest", "claude-code"},
			supportsSelfUpdate: true,
			lockPath:           upgradeLockPath(HarnessClaude),
		},
		{
			name:               "agy",
			binary:             "agy",
			harness:            HarnessAgy,
			brewCasks:          []string{"antigravity-cli"},
			supportsSelfUpdate: true,
			lockPath:           upgradeLockPath(HarnessAgy),
		},
		{
			name:               "codex",
			binary:             "codex",
			harness:            HarnessCodex,
			brewCasks:          []string{"codex"},
			supportsSelfUpdate: true,
			lockPath:           upgradeLockPath(HarnessCodex),
		},
		{
			name:      "antigravity-app",
			harness:   HarnessAgy,
			backend:   "app",
			brewCasks: []string{"antigravity"},
			lockPath:  upgradeLockPath(HarnessAgy),
		},
		{
			name:         "rex",
			binary:       "rex",
			backend:      "rex",
			brewCasks:    []string{"rex"},
			brewFormulae: []string{"rex"},
			lockPath:     filepath.Join(stateDir, "rex-upgrade.lock"),
		},
		{
			name:         "tmux",
			binary:       "tmux",
			backend:      "tmux",
			brewFormulae: []string{"tmux"},
			lockPath:     filepath.Join(stateDir, "tmux-upgrade.lock"),
		},
	}
}

func loadProviderUpdateState(path string) (providerUpdateState, error) {
	st := providerUpdateState{Targets: map[string]providerTargetUpdateInfo{}}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return st, nil
		}
		return st, err
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return st, nil
	}
	if json.Unmarshal(raw, &st) != nil {
		st = providerUpdateState{}
	}
	if st.Targets == nil {
		st.Targets = map[string]providerTargetUpdateInfo{}
	}
	return st, nil
}

func saveProviderUpdateState(path string, st providerUpdateState) {
	if st.Targets == nil {
		st.Targets = map[string]providerTargetUpdateInfo{}
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	_, _ = paths.WriteFileAtomic(path, append(b, '\n'), 0o600, nil, nil)
}

func filterDueProviderTargets(
	targets []providerTarget,
	state *providerUpdateState,
	results []ProviderUpdateResult,
	force bool,
	now time.Time,
	interval, errorCooldown time.Duration,
) []int {
	var due []int
	for i, tgt := range targets {
		results[i] = ProviderUpdateResult{Name: tgt.name}
		if !force {
			info := state.Targets[tgt.name]
			if interval > 0 && !info.LastCheckedAt.IsZero() && now.Sub(info.LastCheckedAt) < interval {
				results[i].SkippedReason = "throttled"
				continue
			}
			if errorCooldown > 0 && !info.LastErrorAt.IsZero() && now.Sub(info.LastErrorAt) < errorCooldown {
				results[i].SkippedReason = "throttled"
				continue
			}
		}
		due = append(due, i)
	}
	return due
}

func filterIdleProviderTargets(
	ctx context.Context,
	targets []providerTarget,
	dueIndices []int,
	state *providerUpdateState,
	results []ProviderUpdateResult,
	pathEnv string,
	now time.Time,
	statePath string,
) []int {
	var idle []int
	dirty := false
	for _, idx := range dueIndices {
		tgt := targets[idx]
		if hasActiveFleetSession(ctx, tgt, pathEnv) {
			results[idx].SkippedReason = "active session"
			info := state.Targets[tgt.name]
			if info.LastDeferredLogAt.IsZero() || now.Sub(info.LastDeferredLogAt) >= DefaultProviderDeferredLogCooldown {
				results[idx].LogSkipped = true
				info.LastDeferredLogAt = now
				state.Targets[tgt.name] = info
				dirty = true
			}
			continue
		}
		idle = append(idle, idx)
	}
	if dirty {
		saveProviderUpdateState(statePath, *state)
	}
	return idle
}

func classifyProviderTargets(
	ctx context.Context,
	targets []providerTarget,
	idleIndices []int,
	state *providerUpdateState,
	results []ProviderUpdateResult,
	pathEnv string,
	now time.Time,
	statePath string,
) (brewTargets, selfTargets []classifiedTarget) {
	inv := inspectBrewInventory(ctx, pathEnv)
	dirty := false
	for _, idx := range idleIndices {
		tgt := targets[idx]
		if tgt.binary == "" {
			if inv.available && firstMatchingBrewName(tgt.brewCasks, inv.casks) != "" {
				brewTargets = append(brewTargets, classifiedTarget{
					index:    idx,
					target:   tgt,
					method:   "brew-cask",
					brewName: firstMatchingBrewName(tgt.brewCasks, inv.casks),
				})
				continue
			}
			markProviderChecked(state, tgt.name, "", now)
			results[idx].SkippedReason = "not brew-managed"
			dirty = true
			continue
		}

		binPath, err := lookPathWithEnv(tgt.binary, pathEnv)
		if err != nil {
			markProviderChecked(state, tgt.name, "", now)
			results[idx].SkippedReason = "not installed"
			dirty = true
			continue
		}
		if inv.available && isUnderPrefix(binPath, inv.prefix) {
			if cask := firstMatchingBrewName(tgt.brewCasks, inv.casks); cask != "" {
				brewTargets = append(brewTargets, classifiedTarget{
					index: idx, target: tgt, method: "brew-cask", brewName: cask, binPath: binPath,
				})
				continue
			}
			if formula := firstMatchingBrewName(tgt.brewFormulae, inv.formulae); formula != "" {
				brewTargets = append(brewTargets, classifiedTarget{
					index: idx, target: tgt, method: "brew-formula", brewName: formula, binPath: binPath,
				})
				continue
			}
		}
		if tgt.supportsSelfUpdate {
			selfTargets = append(selfTargets, classifiedTarget{
				index: idx, target: tgt, method: "self-update", binPath: binPath,
			})
			continue
		}
		markProviderChecked(state, tgt.name, "", now)
		results[idx].SkippedReason = "not brew-managed"
		dirty = true
	}
	if dirty {
		saveProviderUpdateState(statePath, *state)
	}
	return brewTargets, selfTargets
}

func inspectBrewInventory(ctx context.Context, pathEnv string) brewInventory {
	if _, err := lookPathWithEnv("brew", pathEnv); err != nil {
		return brewInventory{}
	}
	prefixOut, _, err := runBrewCmd(ctx, pathEnv, providerUpdateInspectTimeout, "--prefix")
	if err != nil {
		return brewInventory{}
	}
	prefix := strings.TrimSpace(prefixOut)
	if prefix == "" {
		return brewInventory{}
	}
	casksOut, _, err := runBrewCmd(ctx, pathEnv, providerUpdateInspectTimeout, "list", "--cask")
	if err != nil {
		return brewInventory{}
	}
	formulaeOut, _, err := runBrewCmd(ctx, pathEnv, providerUpdateInspectTimeout, "list", "--formula")
	if err != nil {
		return brewInventory{}
	}
	return brewInventory{
		available: true,
		prefix:    prefix,
		casks:     parseBrewNameSet(casksOut),
		formulae:  parseBrewNameSet(formulaeOut),
	}
}

func parseBrewNameSet(raw string) map[string]bool {
	out := map[string]bool{}
	for tok := range strings.FieldsSeq(raw) {
		out[tok] = true
	}
	return out
}

func firstMatchingBrewName(candidates []string, installed map[string]bool) string {
	for _, name := range candidates {
		if installed[name] {
			return name
		}
	}
	return ""
}

func isUnderPrefix(binPath, prefix string) bool {
	cleanPrefix := strings.TrimRight(filepath.Clean(prefix), "/") + "/"
	if strings.HasPrefix(filepath.Clean(binPath), cleanPrefix) {
		return true
	}
	evalBin, err1 := filepath.EvalSymlinks(binPath)
	if err1 != nil {
		return false
	}
	evalPrefix := prefix
	if resolved, err2 := filepath.EvalSymlinks(prefix); err2 == nil {
		evalPrefix = resolved
	}
	cleanEvalPrefix := strings.TrimRight(filepath.Clean(evalPrefix), "/") + "/"
	return strings.HasPrefix(filepath.Clean(evalBin), cleanEvalPrefix)
}

func runBrewProviderUpdates(
	ctx context.Context,
	brewTargets []classifiedTarget,
	state *providerUpdateState,
	results []ProviderUpdateResult,
	pathEnv string,
	force bool,
	now time.Time,
	interval time.Duration,
	statePath string,
) {
	if force || state.LastBrewUpdateAt.IsZero() || now.Sub(state.LastBrewUpdateAt) >= interval {
		if _, errOut, err := runBrewCmd(ctx, pathEnv, providerUpdateBrewUpdateTimeout, "update"); err != nil {
			uErr := formatCmdErr("brew update", errOut, err)
			for _, item := range brewTargets {
				results[item.index].Method = item.method
				results[item.index].Err = uErr
				markProviderError(state, item.target.name, item.method, uErr, now)
			}
			saveProviderUpdateState(statePath, *state)
			return
		}
		state.LastBrewUpdateAt = now
		saveProviderUpdateState(statePath, *state)
	}

	names := make([]string, 0, len(brewTargets))
	for _, item := range brewTargets {
		names = append(names, item.brewName)
	}
	outdated, err := queryBrewOutdated(ctx, pathEnv, names)
	if err != nil {
		for _, item := range brewTargets {
			results[item.index].Method = item.method
			results[item.index].Err = err
			markProviderError(state, item.target.name, item.method, err, now)
		}
		saveProviderUpdateState(statePath, *state)
		return
	}

	for _, item := range brewTargets {
		if ctx.Err() != nil {
			break
		}
		applyBrewTargetUpdate(ctx, item, outdated, state, results, pathEnv, now, statePath)
	}
}

func queryBrewOutdated(ctx context.Context, pathEnv string, names []string) (map[string]brewOutdatedEntry, error) {
	args := append([]string{"outdated", "--json=v2", "--greedy"}, names...)
	out, errOut, err := runBrewCmd(ctx, pathEnv, providerUpdateInspectTimeout, args...)
	if err != nil {
		return nil, formatCmdErr("brew outdated", errOut, err)
	}
	var report brewOutdatedReport
	if strings.TrimSpace(out) != "" {
		if uErr := json.Unmarshal([]byte(out), &report); uErr != nil {
			return nil, fmt.Errorf("parse brew outdated json: %w", uErr)
		}
	}
	byName := make(map[string]brewOutdatedEntry, len(report.Casks)+len(report.Formulae))
	for _, c := range report.Casks {
		byName["cask:"+c.Name] = c
	}
	for _, f := range report.Formulae {
		byName["formula:"+f.Name] = f
	}
	return byName, nil
}

func applyBrewTargetUpdate(
	ctx context.Context,
	item classifiedTarget,
	outdated map[string]brewOutdatedEntry,
	state *providerUpdateState,
	results []ProviderUpdateResult,
	pathEnv string,
	now time.Time,
	statePath string,
) {
	results[item.index].Method = item.method
	key := "formula:" + item.brewName
	if item.method == "brew-cask" {
		key = "cask:" + item.brewName
	}
	entry, isOutdated := outdated[key]
	if !isOutdated {
		markProviderChecked(state, item.target.name, item.method, now)
		saveProviderUpdateState(statePath, *state)
		return
	}
	if entry.Pinned {
		markProviderChecked(state, item.target.name, item.method, now)
		results[item.index].SkippedReason = "pinned"
		info := state.Targets[item.target.name]
		if info.LastDeferredLogAt.IsZero() || now.Sub(info.LastDeferredLogAt) >= DefaultProviderDeferredLogCooldown {
			results[item.index].LogSkipped = true
			info.LastDeferredLogAt = now
			state.Targets[item.target.name] = info
		}
		saveProviderUpdateState(statePath, *state)
		return
	}

	release, skipped := acquireTargetLockAndRecheck(ctx, item.target, pathEnv)
	if skipped != "" {
		recordDeferredSkip(state, &results[item.index], item.target.name, skipped, now, statePath)
		return
	}
	defer release()

	upgradeArgs := []string{"upgrade", item.brewName}
	if item.method == "brew-cask" {
		upgradeArgs = []string{"upgrade", "--cask", item.brewName}
	}
	_, errOut, err := runBrewCmd(ctx, pathEnv, providerUpdateUpgradeTimeout, upgradeArgs...)
	if err != nil {
		uErr := formatCmdErr("brew "+strings.Join(upgradeArgs, " "), errOut, err)
		results[item.index].Err = uErr
		markProviderError(state, item.target.name, item.method, uErr, now)
		saveProviderUpdateState(statePath, *state)
		return
	}

	oldVer := strings.Join(entry.InstalledVersions, ",")
	newVer := entry.CurrentVersion
	results[item.index].OldVersion = oldVer
	results[item.index].NewVersion = newVer
	results[item.index].Updated = true
	markProviderUpdated(state, item.target.name, item.method, newVer, now)
	saveProviderUpdateState(statePath, *state)
}

func runSelfUpdateProviderTarget(
	ctx context.Context,
	item classifiedTarget,
	state *providerUpdateState,
	results []ProviderUpdateResult,
	pathEnv string,
	now time.Time,
	statePath string,
) {
	results[item.index].Method = item.method
	release, skipped := acquireTargetLockAndRecheck(ctx, item.target, pathEnv)
	if skipped != "" {
		recordDeferredSkip(state, &results[item.index], item.target.name, skipped, now, statePath)
		return
	}
	defer release()

	oldVer := probeBinaryVersion(ctx, item.binPath, pathEnv)
	cmdCtx, cancel := context.WithTimeout(ctx, providerUpdateUpgradeTimeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, item.binPath, "update")
	cmd.Env = withEnvPath(os.Environ(), pathEnv)
	cmd.Stdin = nil
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		uErr := formatCmdErr(filepath.Base(item.binPath)+" update", string(out), err)
		results[item.index].Err = uErr
		markProviderError(state, item.target.name, item.method, uErr, now)
		saveProviderUpdateState(statePath, *state)
		return
	}

	newVer := probeBinaryVersion(ctx, item.binPath, pathEnv)
	updated := oldVer != "" && newVer != "" && oldVer != newVer
	results[item.index].OldVersion = oldVer
	results[item.index].NewVersion = newVer
	results[item.index].Updated = updated
	if updated {
		markProviderUpdated(state, item.target.name, item.method, newVer, now)
	} else {
		markProviderChecked(state, item.target.name, item.method, now)
	}
	saveProviderUpdateState(statePath, *state)
}

func acquireTargetLockAndRecheck(ctx context.Context, tgt providerTarget, pathEnv string) (func(), string) {
	if err := os.MkdirAll(filepath.Dir(tgt.lockPath), 0o755); err != nil {
		return nil, "upgrade lock error"
	}
	release, err := acquireUpgradeLock(tgt.lockPath)
	if err != nil {
		return nil, "upgrade in progress"
	}
	if hasActiveFleetSession(ctx, tgt, pathEnv) {
		release()
		return nil, "active session"
	}
	return release, ""
}

func probeBinaryVersion(ctx context.Context, binPath, pathEnv string) string {
	cmdCtx, cancel := context.WithTimeout(ctx, providerUpdateVersionTimeout)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, binPath, "--version")
	cmd.Env = withEnvPath(os.Environ(), pathEnv)
	cmd.Stdin = nil
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	for ln := range strings.SplitSeq(string(out), "\n") {
		if trimmed := strings.TrimSpace(ln); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func runBrewCmd(ctx context.Context, pathEnv string, timeout time.Duration, args ...string) (stdout, stderr string, err error) {
	brewBin, err := lookPathWithEnv("brew", pathEnv)
	if err != nil {
		return "", "", err
	}
	cmdCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var outBuf, errBuf bytes.Buffer
	cmd := exec.CommandContext(cmdCtx, brewBin, args...)
	cmd.Env = brewEnv(pathEnv)
	cmd.Stdin = nil
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	cmd.WaitDelay = 2 * time.Second
	err = cmd.Run()
	return outBuf.String(), errBuf.String(), err
}

func brewEnv(pathEnv string) []string {
	env := withEnvPath(os.Environ(), pathEnv)
	out := make([]string, 0, len(env)+1)
	replaced := false
	for _, kv := range env {
		if strings.HasPrefix(kv, "HOMEBREW_NO_AUTO_UPDATE=") {
			if !replaced {
				out = append(out, "HOMEBREW_NO_AUTO_UPDATE=1")
				replaced = true
			}
			continue
		}
		out = append(out, kv)
	}
	if !replaced {
		out = append(out, "HOMEBREW_NO_AUTO_UPDATE=1")
	}
	return out
}

func formatCmdErr(label, output string, err error) error {
	msg := strings.TrimSpace(output)
	if msg == "" {
		return fmt.Errorf("%s: %w", label, err)
	}
	if len(msg) > 240 {
		msg = msg[:240] + "..."
	}
	return fmt.Errorf("%s: %w (%s)", label, err, msg)
}

func markProviderChecked(state *providerUpdateState, name, method string, now time.Time) {
	info := state.Targets[name]
	info.LastCheckedAt = now
	info.LastErrorAt = time.Time{}
	info.LastError = ""
	if method != "" {
		info.Method = method
	}
	state.Targets[name] = info
}

func markProviderUpdated(state *providerUpdateState, name, method, newVer string, now time.Time) {
	info := state.Targets[name]
	info.LastCheckedAt = now
	info.LastUpdatedAt = now
	info.LastErrorAt = time.Time{}
	info.LastError = ""
	if method != "" {
		info.Method = method
	}
	if newVer != "" {
		info.LastVersion = newVer
	}
	state.Targets[name] = info
}

func recordDeferredSkip(state *providerUpdateState, res *ProviderUpdateResult, name, reason string, now time.Time, statePath string) {
	res.SkippedReason = reason
	if reason != "active session" {
		return
	}
	info := state.Targets[name]
	if info.LastDeferredLogAt.IsZero() || now.Sub(info.LastDeferredLogAt) >= DefaultProviderDeferredLogCooldown {
		res.LogSkipped = true
		info.LastDeferredLogAt = now
		state.Targets[name] = info
		saveProviderUpdateState(statePath, *state)
	}
}

func markProviderError(state *providerUpdateState, name, method string, err error, now time.Time) {
	info := state.Targets[name]
	info.LastErrorAt = now
	info.LastError = err.Error()
	if method != "" {
		info.Method = method
	}
	state.Targets[name] = info
}
