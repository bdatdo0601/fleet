package node

import (
	"cmp"
	"fmt"
	"strings"
	"sync"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
)

var (
	syncNebulaHookMu sync.RWMutex
	syncNebulaHook   func(device string, msg agents.NodeSyncNebula)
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
	stateDir := cmp.Or(strings.TrimSpace(d.opts.StateDir), paths.NodeLocalStateDir())
	if err := core.RequestSyncNow(stateDir, msg.Reason); err != nil {
		_, _ = fmt.Fprintf(d.opts.Stderr, "sync-now trigger warning: %v\n", err)
	}
}
