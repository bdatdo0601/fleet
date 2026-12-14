package node

import (
	"cmp"
	"fmt"
	"strings"
	"sync"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/release"
)

var (
	syncNebulaHookMu            sync.RWMutex
	syncNebulaHook              func(device string, msg agents.NodeSyncNebula)
	nodeCurrentReleaseSeqFn     = release.CurrentSeq
	nodeReleaseUpdatesEnabledFn = release.UpdatesEnabled
)

func (d *Daemon) handleSyncNebula(msg *agents.NodeSyncNebula) {
	if msg == nil {
		return
	}
	syncNebulaHookMu.RLock()
	hook := syncNebulaHook
	syncNebulaHookMu.RUnlock()
	if hook != nil {
		hook(d.device, *msg)
	}
	if msg.SyncEpoch > 0 {
		d.gatewayMu.Lock()
		if msg.SyncEpoch > d.lastSyncEpoch {
			d.lastSyncEpoch = msg.SyncEpoch
			d.saveGatewayCacheLocked()
		}
		d.gatewayMu.Unlock()
	}
	scope := core.SyncScopeFull
	if strings.TrimSpace(msg.Scope) != "" {
		scope = core.NormalizeSyncScope(msg.Scope)
	} else if strings.HasPrefix(strings.TrimSpace(msg.Reason), "revoke:") {
		scope = core.SyncScopeConfig
	}
	stateDir := cmp.Or(strings.TrimSpace(d.opts.StateDir), paths.NodeLocalStateDir())
	if err := core.RequestSyncNowScoped(stateDir, msg.Reason, scope); err != nil {
		_, _ = fmt.Fprintf(d.opts.Stderr, "sync-now trigger warning: %v\n", err)
	}
}

func (d *Daemon) maybeTriggerWelcomeSync(prevSyncEpoch uint64, w *agents.NodeWelcome) {
	if w == nil {
		return
	}
	needConfig := prevSyncEpoch > 0 && w.SyncEpoch > prevSyncEpoch
	needRelease := w.ReleaseSeq > 0 && nodeReleaseUpdatesEnabledFn() && w.ReleaseSeq > nodeCurrentReleaseSeqFn()
	var reason, scope string
	switch {
	case needConfig && needRelease:
		reason, scope = "welcome_catchup", core.SyncScopeFull
	case needRelease:
		reason, scope = "welcome_release", core.SyncScopeRelease
	case needConfig:
		reason, scope = "welcome_config", core.SyncScopeConfig
	default:
		return
	}
	stateDir := cmp.Or(strings.TrimSpace(d.opts.StateDir), paths.NodeLocalStateDir())
	if err := core.RequestSyncNowScoped(stateDir, reason, scope); err != nil {
		_, _ = fmt.Fprintf(d.opts.Stderr, "sync-now welcome trigger warning: %v\n", err)
	}
}
