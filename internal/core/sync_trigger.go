package core

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/registry"
)

// SyncNowReqFile is watched by launchd WatchPaths / systemd .path to wake root `fleet sync` immediately.
const SyncNowReqFile = "sync-now.req"

// Sync scopes carried by SyncNowRequest and NodeSyncNebula.
const (
	SyncScopeFull    = "full"
	SyncScopeConfig  = "config"
	SyncScopeRelease = "release"
)

const (
	defaultReleaseCheckCooldown = 15 * time.Second
	maxSyncNowReadBytes         = 4096
	maxSyncNowIDLen             = 64
)

// SyncNowRequest describes an urgent sync wake-up trigger written by `fleet serve` or `fleet node`.
type SyncNowRequest struct {
	ID          string `json:"id"`
	RequestedAt string `json:"requested_at"`
	Reason      string `json:"reason"`
	Scope       string `json:"scope,omitempty"`
}

// NormalizeSyncScope normalizes a sync scope string, mapping "pki" to "config" and unknown/empty values to "full".
func NormalizeSyncScope(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case SyncScopeConfig, "pki":
		return SyncScopeConfig
	case SyncScopeRelease:
		return SyncScopeRelease
	case SyncScopeFull, "":
		return SyncScopeFull
	default:
		return SyncScopeFull
	}
}

// MergeSyncScopes combines two sync scopes so neither config nor release work is lost.
func MergeSyncScopes(a, b string) string {
	na := NormalizeSyncScope(a)
	nb := NormalizeSyncScope(b)
	if na == nb {
		return na
	}
	return SyncScopeFull
}

// RequestSyncNowScoped writes SyncNowReqFile in place with the specified scope so launchd WatchPaths / systemd .path fires immediately.
func RequestSyncNowScoped(stateDir, reason, scope string) error {
	if strings.TrimSpace(stateDir) == "" {
		return nil
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return err
	}
	req := SyncNowRequest{
		ID:          strconv.FormatInt(time.Now().UTC().UnixNano(), 10),
		RequestedAt: registry.NowISO(),
		Reason:      cmp.Or(strings.TrimSpace(reason), "sync_now"),
		Scope:       NormalizeSyncScope(scope),
	}
	data, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return os.WriteFile(filepath.Join(stateDir, SyncNowReqFile), data, 0o644)
}

// ReadSyncNow reads and normalizes SyncNowReqFile from stateDir, returning (nil, nil) when absent.
func ReadSyncNow(stateDir string) (*SyncNowRequest, error) {
	if strings.TrimSpace(stateDir) == "" {
		return nil, nil
	}
	fh, err := os.Open(filepath.Join(stateDir, SyncNowReqFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = fh.Close() }()

	raw, err := io.ReadAll(io.LimitReader(fh, maxSyncNowReadBytes))
	if err != nil {
		return nil, err
	}
	var req SyncNowRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	req.ID = strings.TrimSpace(req.ID)
	if len(req.ID) > maxSyncNowIDLen {
		req.ID = req.ID[:maxSyncNowIDLen]
	}
	req.Reason = strings.TrimSpace(req.Reason)
	req.Scope = NormalizeSyncScope(req.Scope)
	return &req, nil
}

// TriggerReleaseCheck writes a release-scoped sync-now.req on the lighthouse, rate-limited by a 15s cooldown.
func (f *Fleet) TriggerReleaseCheck(reason string) (triggered bool, cooldownRemaining time.Duration, err error) {
	if f == nil {
		return false, 0, nil
	}
	nowFn := f.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()

	f.releaseCheckMu.Lock()
	defer f.releaseCheckMu.Unlock()

	if !f.lastReleaseCheckAt.IsZero() {
		elapsed := now.Sub(f.lastReleaseCheckAt)
		if elapsed < defaultReleaseCheckCooldown {
			return false, defaultReleaseCheckCooldown - elapsed, nil
		}
	}
	cleanReason := cmp.Or(strings.TrimSpace(reason), "release_check")
	if err := RequestSyncNowScoped(f.Root, cleanReason, SyncScopeRelease); err != nil {
		return false, 0, err
	}
	f.lastReleaseCheckAt = now
	return true, 0, nil
}

// TriggerPluginUpdateCheck schedules an auto-update check for one plugin (or all when name is empty).
func (f *Fleet) TriggerPluginUpdateCheck(name, reason string) (bool, time.Duration, error) {
	if f == nil || f.OnPluginUpdateCheck == nil {
		return false, 0, nil
	}
	return f.OnPluginUpdateCheck(strings.TrimSpace(name), cmp.Or(strings.TrimSpace(reason), "plugin_check"))
}

// SyncPushEvent describes a lighthouse-originated push sync notification for online nodes.
type SyncPushEvent struct {
	TargetDevice    string
	Reason          string
	Scope           string
	SyncEpoch       uint64
	RevocationEpoch uint64
	ReleaseSeq      int64
}

func (f *Fleet) notifySyncNeeded(ev SyncPushEvent) {
	if f != nil && f.OnSyncNeeded != nil {
		f.OnSyncNeeded(ev)
	}
}

func (f *Fleet) triggerConfigSync(reason string) {
	if f == nil {
		return
	}
	syncEpoch := f.BumpSyncEpoch()
	_ = RequestSyncNowScoped(f.Root, reason, SyncScopeConfig)
	f.notifySyncNeeded(SyncPushEvent{
		Reason:    reason,
		Scope:     SyncScopeConfig,
		SyncEpoch: syncEpoch,
	})
}

// NotifySSHCAInitialized bumps the sync epoch and pushes a config sync when the SSH user CA is created.
func (f *Fleet) NotifySSHCAInitialized() {
	f.triggerConfigSync("ssh_ca_init")
}

func (f *Fleet) finishTLSChange(err error) error {
	if err == nil {
		f.NotifyEdgeStateChanged()
		f.triggerConfigSync("tls_changed")
	}
	return err
}

func (f *Fleet) finishSetGroup(name string, res ApproveResult, err error) (ApproveResult, error) {
	if err == nil {
		f.triggerConfigSync("set_group:" + name)
	}
	return res, err
}
