package cli

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/system"
)

const maxCoalesceSyncPasses = 3

type syncState struct {
	LastFullSyncAt string            `json:"last_full_sync_at,omitempty"`
	ReleaseETag    string            `json:"release_etag,omitempty"`
	HandledReqIDs  map[string]string `json:"handled_req_ids,omitempty"`
}

func loadSyncState(path string) syncState {
	st := syncState{HandledReqIDs: make(map[string]string)}
	if strings.TrimSpace(path) == "" {
		return st
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return st
	}
	if json.Unmarshal(raw, &st) != nil {
		return syncState{HandledReqIDs: make(map[string]string)}
	}
	if st.HandledReqIDs == nil {
		st.HandledReqIDs = make(map[string]string)
	}
	return st
}

func saveSyncState(path string, st syncState) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	if st.HandledReqIDs == nil {
		st.HandledReqIDs = make(map[string]string)
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if system.IsRoot() {
		_, err = system.WriteRootFile(path, string(data), 0o644)
		return err
	}
	_, err = paths.WriteFileAtomic(path, data, 0o644, nil, nil)
	return err
}

func syncNowReqDirs(owner, stateDir string, isLighthouse bool) []string {
	var dirs []string
	seen := make(map[string]bool)
	add := func(d string) {
		clean := strings.TrimSpace(d)
		if clean == "" || seen[clean] {
			return
		}
		seen[clean] = true
		dirs = append(dirs, clean)
	}
	if isLighthouse {
		add(stateDir)
	}
	if strings.TrimSpace(owner) != "" {
		if home := paths.HomeForUser(owner); home != "" {
			add(filepath.Join(home, ".local", "state", "fleet-node"))
		}
	}
	return dirs
}

func collectPendingSyncReqs(dirs []string, st *syncState) (scope string, reasons []string, found bool) {
	if st.HandledReqIDs == nil {
		st.HandledReqIDs = make(map[string]string)
	}
	for _, dir := range dirs {
		req, err := core.ReadSyncNow(dir)
		if err != nil || req == nil || req.ID == "" {
			continue
		}
		if st.HandledReqIDs[dir] == req.ID {
			continue
		}
		if !found {
			scope = req.Scope
			found = true
		} else {
			scope = core.MergeSyncScopes(scope, req.Scope)
		}
		if req.Reason != "" {
			reasons = append(reasons, req.Reason)
		}
		st.HandledReqIDs[dir] = req.ID
	}
	return scope, reasons, found
}

func isHousekeepingDue(st syncState, now time.Time) bool {
	raw := strings.TrimSpace(st.LastFullSyncAt)
	if raw == "" {
		return true
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t, err = time.Parse(time.RFC3339, raw)
		if err != nil {
			return true
		}
	}
	return now.Sub(t) >= paths.FullHousekeepingInterval
}

func notifyLighthouseReleasePublished(cio *IO, stamp, apiURL string) {
	if strings.TrimSpace(apiURL) == "" {
		return
	}
	err := client.Call(apiURL, http.MethodPost, "/v1/sync/push", map[string]any{
		"scope":           core.SyncScopeRelease,
		"reason":          "release_published",
		"skip_lighthouse": true,
	}, 5*time.Second, lighthouseSyncHeaders(apiURL), nil)
	if err != nil {
		cio.printf("%s release push warning: %v\n", stamp, err)
	}
}

type scheduledSyncDeps struct {
	statePath      string
	reqDirs        []string
	isLighthouse   bool
	noUpdate       bool
	updatesEnabled bool
	nowFn          func() time.Time
	runPass        func(scope, ifNoneMatch string, st *syncState) (earlyExit bool, err error)
	probeRelease   func(ifNoneMatch string, st *syncState) error
	afterFullSync  func()
}

func executeScheduledSync(deps scheduledSyncDeps) error {
	nowFn := deps.nowFn
	if nowFn == nil {
		nowFn = time.Now
	}
	st := loadSyncState(deps.statePath)
	reqScope, _, hasPending := collectPendingSyncReqs(deps.reqDirs, &st)
	if hasPending {
		for range maxCoalesceSyncPasses {
			_ = saveSyncState(deps.statePath, st)
			earlyExit, err := deps.runPass(reqScope, "", &st)
			if err != nil {
				return err
			}
			if !earlyExit && reqScope == core.SyncScopeFull {
				st.LastFullSyncAt = nowFn().UTC().Format(time.RFC3339)
				_ = saveSyncState(deps.statePath, st)
				if deps.afterFullSync != nil {
					deps.afterFullSync()
				}
			}
			nextScope, _, hasNext := collectPendingSyncReqs(deps.reqDirs, &st)
			if !hasNext {
				return nil
			}
			reqScope = nextScope
		}
		_ = saveSyncState(deps.statePath, st)
		return nil
	}

	if !isHousekeepingDue(st, nowFn()) {
		if deps.isLighthouse && !deps.noUpdate && deps.updatesEnabled && deps.probeRelease != nil {
			return deps.probeRelease(st.ReleaseETag, &st)
		}
		return nil
	}

	earlyExit, err := deps.runPass(core.SyncScopeFull, st.ReleaseETag, &st)
	if err != nil {
		return err
	}
	if !earlyExit {
		st.LastFullSyncAt = nowFn().UTC().Format(time.RFC3339)
		_ = saveSyncState(deps.statePath, st)
		if deps.afterFullSync != nil {
			deps.afterFullSync()
		}
	}
	return nil
}

func ensureSyncDaemonSchedule(cio *IO, stamp string, node client.NodeConfig, isLighthouse bool) {
	watch := syncWatchPaths(node.Owner, "")
	if isLighthouse {
		watch = syncWatchPaths(node.Owner, node.StateDir)
	}
	changed, err := system.EnsureSyncDaemonCurrent(paths.InstalledBinaryPath(), "", isLighthouse, watch...)
	if err != nil {
		cio.printf("%s sync daemon schedule warning: %v\n", stamp, err)
	} else if changed {
		cio.printf("%s updated sync daemon schedule\n", stamp)
	}
}

func runScopedSyncPass(
	cio *IO,
	stamp string,
	node *client.NodeConfig,
	isLighthouse bool,
	scope string,
	noUpdate, force bool,
	waitSec int,
	ifNoneMatch string,
	st *syncState,
) (earlyExit bool, err error) {
	normScope := core.NormalizeSyncScope(scope)
	switch normScope {
	case core.SyncScopeRelease:
		if isLighthouse {
			lhWatch := syncWatchPaths(node.Owner, node.StateDir)
			if !noUpdate {
				updateLighthouseRelease(cio, stamp, *node, force, lhWatch, ifNoneMatch, st)
			} else {
				ensureLighthousePublishedRelease(cio, stamp, *node)
			}
			restartStaleLighthouseDaemons(cio, stamp)
			return false, nil
		}
		payload, ok, pErr := waitSyncPayload(cio, node.API, stamp, waitSec)
		if pErr != nil || !ok {
			return false, pErr
		}
		if !noUpdate {
			updateClientRelease(cio, stamp, *node, payload)
		}
		return false, nil

	case core.SyncScopeConfig:
		payload, ok, pErr := waitSyncPayload(cio, node.API, stamp, waitSec)
		if pErr != nil || !ok {
			return false, pErr
		}
		if nErr := syncNebulaRuntime(cio, stamp); nErr != nil {
			cio.printf("%s nebula warning: %v\n", stamp, nErr)
		}
		if aErr := applySyncedFilesWithRollback(cio, stamp, node.API, isLighthouse, payload); aErr != nil {
			return false, aErr
		}
		syncMacResolverForPayload(cio, stamp, payload)
		syncSSHPQCHardening(cio, stamp)
		syncSSHUserCA(cio, stamp, payload.SSHUserCAPub)
		upgradedAPI := upgradeMeshAPItoHTTPS(cio, stamp, node, payload, isLighthouse)
		if upgradedAPI {
			runOwnerPhase(cio, stamp, *node, payload, true, noUpdate, true)
		}
		return false, nil

	default:
		rotateSystemLogs(cio, stamp)
		uninstallLegacySystemDaemons(cio, stamp)
		if isLighthouse && syncLighthousePhase(cio, stamp, *node, noUpdate, force, ifNoneMatch, st) {
			return true, nil
		}
		payload, ok, pErr := waitSyncPayload(cio, node.API, stamp, waitSec)
		if pErr != nil || !ok {
			return false, pErr
		}
		if !noUpdate && !isLighthouse {
			updateClientRelease(cio, stamp, *node, payload)
		}
		if nErr := syncNebulaRuntime(cio, stamp); nErr != nil {
			cio.printf("%s nebula warning: %v\n", stamp, nErr)
		}
		if aErr := applySyncedFilesWithRollback(cio, stamp, node.API, isLighthouse, payload); aErr != nil {
			return false, aErr
		}
		syncMacResolverForPayload(cio, stamp, payload)
		syncSSHPQCHardening(cio, stamp)
		syncSSHUserCA(cio, stamp, payload.SSHUserCAPub)
		upgradedAPI := upgradeMeshAPItoHTTPS(cio, stamp, node, payload, isLighthouse)
		ensureVNCAgentDaemon(cio, stamp, *node)
		runOwnerPhase(cio, stamp, *node, payload, upgradedAPI, noUpdate, false)
		return false, nil
	}
}

func ensureVNCAgentDaemon(cio *IO, stamp string, node client.NodeConfig) {
	changed, err := system.EnsureVNCDaemonCurrent(paths.InstalledBinaryPath(), node.Owner, "")
	if err != nil {
		cio.printf("%s vnc-agent daemon warning: %v\n", stamp, err)
		return
	}
	if changed {
		cio.printf("%s installed/updated %s\n", stamp, paths.VNCLabel)
	}
	restarted, rErr := system.RestartStaleDaemons(paths.InstalledBinaryPath(), paths.VNCLabel)
	if len(restarted) > 0 {
		cio.printf("%s restarted %s (binary updated)\n", stamp, strings.Join(restarted, ", "))
	}
	if rErr != nil {
		cio.printf("%s vnc-agent restart warning: %v\n", stamp, rErr)
	}
}
