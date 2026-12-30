package core

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const (
	// PluginDaemonReqFile is watched by launchd WatchPaths on the lighthouse so non-root
	// `fleet serve` can ask root `fleet sync` to reconcile/restart/uninstall core plugin LaunchDaemons.
	PluginDaemonReqFile = "plugin-daemon.req"
	// PluginDaemonStatusFile records the outcome of the last handled core plugin daemon request.
	PluginDaemonStatusFile = "plugin-daemon.status"

	PluginDaemonActionReconcile = "reconcile"
	PluginDaemonActionRestart   = "restart"
	PluginDaemonActionUninstall = "uninstall"
)

// PluginDaemonRequest describes a pending root daemon lifecycle request for a core boot plugin.
type PluginDaemonRequest struct {
	ID          string `json:"id"`
	RequestedAt string `json:"requested_at"`
	Plugin      string `json:"plugin"`
	Action      string `json:"action"`
	Reason      string `json:"reason,omitempty"`
}

// PluginDaemonStatus records the outcome of the last handled core plugin daemon request.
type PluginDaemonStatus struct {
	HandledID string `json:"handled_id"`
	HandledAt string `json:"handled_at"`
	Plugin    string `json:"plugin"`
	Action    string `json:"action"`
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
}

func normalizePluginDaemonAction(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", PluginDaemonActionReconcile:
		return PluginDaemonActionReconcile, nil
	case PluginDaemonActionRestart:
		return PluginDaemonActionRestart, nil
	case PluginDaemonActionUninstall:
		return PluginDaemonActionUninstall, nil
	default:
		return "", fmt.Errorf("unsupported plugin daemon action %q", raw)
	}
}

// RequestPluginDaemonSync writes PluginDaemonReqFile in place and touches SyncNowReqFile so
// root `fleet sync` wakes immediately to reconcile, restart, or uninstall a core boot plugin daemon.
func RequestPluginDaemonSync(stateDir, pluginName, action, reason string) (PluginDaemonRequest, error) {
	if strings.TrimSpace(stateDir) == "" {
		return PluginDaemonRequest{}, newFleetErr("state directory is required", 400)
	}
	normName := strings.ToLower(strings.TrimSpace(pluginName))
	if !plugins.IsCoreBootPlugin(normName) {
		return PluginDaemonRequest{}, newFleetErr(fmt.Sprintf("plugin %q is not a core boot daemon plugin", pluginName), 400)
	}
	normAction, err := normalizePluginDaemonAction(action)
	if err != nil {
		return PluginDaemonRequest{}, newFleetErr(err.Error(), 400)
	}
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return PluginDaemonRequest{}, err
	}
	req := PluginDaemonRequest{
		ID:          strconv.FormatInt(time.Now().UTC().UnixNano(), 10),
		RequestedAt: registry.NowISO(),
		Plugin:      normName,
		Action:      normAction,
		Reason:      cmp.Or(strings.TrimSpace(reason), "plugin_"+normAction),
	}
	data, err := json.MarshalIndent(req, "", "  ")
	if err != nil {
		return PluginDaemonRequest{}, err
	}
	data = append(data, '\n')
	if err := os.WriteFile(filepath.Join(stateDir, PluginDaemonReqFile), data, 0o644); err != nil {
		return PluginDaemonRequest{}, err
	}
	// Also touch sync-now.req so existing launchd WatchPaths wake immediately even before plist reload.
	_ = RequestSyncNowScoped(stateDir, "plugin:"+normAction+":"+normName, SyncScopeConfig)
	return req, nil
}

// PendingPluginDaemonRequest returns the unhandled core plugin daemon request, or nil if none is pending.
func PendingPluginDaemonRequest(stateDir string) (*PluginDaemonRequest, error) {
	if strings.TrimSpace(stateDir) == "" {
		return nil, nil
	}
	req, err := readJSONFile[PluginDaemonRequest](filepath.Join(stateDir, PluginDaemonReqFile))
	if err != nil || req == nil || req.ID == "" {
		return nil, err
	}
	if !plugins.IsCoreBootPlugin(req.Plugin) {
		return nil, fmt.Errorf("ignoring non-core plugin daemon request for %q", req.Plugin)
	}
	action, aErr := normalizePluginDaemonAction(req.Action)
	if aErr != nil {
		return nil, aErr
	}
	req.Plugin = strings.ToLower(strings.TrimSpace(req.Plugin))
	req.Action = action
	if st, _ := readJSONFile[PluginDaemonStatus](filepath.Join(stateDir, PluginDaemonStatusFile)); st != nil && st.HandledID == req.ID {
		return nil, nil
	}
	return req, nil
}

// RecordPluginDaemonStatus persists the result of handling a core plugin daemon request.
func RecordPluginDaemonStatus(stateDir string, st PluginDaemonStatus, uid, gid *int) error {
	if strings.TrimSpace(stateDir) == "" {
		return nil
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	_, err = paths.WriteFileAtomic(filepath.Join(stateDir, PluginDaemonStatusFile), data, 0o644, uid, gid)
	return err
}

// WaitForPluginDaemonStatus polls PluginDaemonStatusFile until HandledID matches reqID or timeout expires.
func WaitForPluginDaemonStatus(ctx context.Context, stateDir, reqID string, timeout time.Duration) (*PluginDaemonStatus, error) {
	if strings.TrimSpace(stateDir) == "" || strings.TrimSpace(reqID) == "" {
		return nil, nil
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(150 * time.Millisecond)
	defer ticker.Stop()

	check := func() (*PluginDaemonStatus, error) {
		st, err := readJSONFile[PluginDaemonStatus](filepath.Join(stateDir, PluginDaemonStatusFile))
		if err != nil {
			return nil, err
		}
		if st != nil && st.HandledID == reqID {
			return st, nil
		}
		return nil, nil
	}
	if st, err := check(); err != nil || st != nil {
		return st, err
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline.C:
			return nil, fmt.Errorf("timed out waiting for root fleet sync to handle plugin daemon request %s", reqID)
		case <-ticker.C:
			if st, err := check(); err != nil || st != nil {
				return st, err
			}
		}
	}
}
