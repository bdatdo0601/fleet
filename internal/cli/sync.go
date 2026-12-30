package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/hooks"
	"github.com/bdatdo0601/fleet/internal/mcp"
	"github.com/bdatdo0601/fleet/internal/mcpinstall"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/release"
	"github.com/bdatdo0601/fleet/internal/system"
	"github.com/bdatdo0601/fleet/internal/usage"
	"github.com/bdatdo0601/fleet/internal/version"
)

func ensureInstalledSelf() (string, error) {
	target := paths.InstalledBinaryPath()
	exe, err := os.Executable()
	if err != nil {
		return target, err
	}
	if curReal, err1 := filepath.EvalSymlinks(exe); err1 == nil {
		if tgtReal, err2 := filepath.EvalSymlinks(target); err2 == nil && curReal == tgtReal {
			_ = system.EnsureSymlink(target, paths.SymlinkPath())
			system.FirewallAllow(target)
			return target, nil
		}
	}
	_, err = system.InstallBinaryAtomic(exe, target, paths.SymlinkPath())
	return target, err
}

func persistUpdatedNodeIfNeeded(node client.NodeConfig) {
	b, err := json.MarshalIndent(node, "", "  ")
	if err != nil {
		return
	}
	_, _ = system.WriteRootFile(paths.NodeFile(), string(b)+"\n", 0o644)
}

func backfillSyncNode(node client.NodeConfig, isLighthouse bool) client.NodeConfig {
	dirty := false
	if node.StateDir == "" && isLighthouse && node.Owner != "" {
		node.StateDir = paths.StateDirForOwner(node.Owner)
		dirty = true
	}
	if dirty {
		persistUpdatedNodeIfNeeded(node)
	}
	return node
}

func reexecSyncUpdated(cio *IO, stamp, syncWorkDir string, isLighthouse bool, watchPaths ...string) {
	targetBin := paths.InstalledBinaryPath()
	_ = system.InstallSyncDaemon(targetBin, syncWorkDir, isLighthouse, true, watchPaths...)
	if err := syscall.Exec(targetBin, []string{targetBin, "sync", "--no-update"}, os.Environ()); err != nil {
		cio.printf("%s re-exec warning: %v\n", stamp, err)
	}
}

func localNebulaVersion() string {
	bin := paths.InstalledNebulaPath()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "-version").Output()
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(out))
	if before, _, ok := strings.Cut(line, "\n"); ok {
		line = strings.TrimSpace(before)
	}
	line = strings.TrimPrefix(line, "Version: ")
	return strings.TrimSpace(line)
}

func lighthouseSyncHeaders(api string) map[string]string {
	if !strings.HasPrefix(api, "http://127.0.0.1") {
		return nil
	}
	candidates := []string{filepath.Join(paths.DefaultEdgeDir, "edge.token")}
	if node, err := client.LoadNode(); err == nil && strings.TrimSpace(node.StateDir) != "" {
		candidates = append(candidates, paths.EdgeTokenPath(node.StateDir))
	}
	for _, p := range candidates {
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		tok := strings.TrimSpace(string(raw))
		if tok != "" {
			return map[string]string{
				"X-Fleet-Edge-Token": tok,
				"X-Fleet-Client-IP":  "127.0.0.1",
			}
		}
	}
	return nil
}

func writeHubIdentityPub(cio *IO, stamp, hubPub string) {
	trimmed := strings.TrimSpace(hubPub)
	if trimmed == "" || !system.IsRoot() {
		return
	}
	wrote, err := system.WriteRootFile(paths.DefaultHubIdentityPubPath, trimmed+"\n", 0o644)
	if err != nil {
		cio.printf("%s hub identity pub warning: %v\n", stamp, err)
	} else if wrote {
		cio.printf("%s updated %s\n", stamp, paths.DefaultHubIdentityPubPath)
	}
}

func waitSyncPayload(cio *IO, api, stamp string, waitSec int) (core.SyncResult, bool, error) {
	q := url.Values{
		"os":   {runtime.GOOS},
		"arch": {runtime.GOARCH},
	}
	if nebVer := localNebulaVersion(); nebVer != "" {
		q.Set("nebula_version", nebVer)
	}
	syncPath := "/v1/sync?" + q.Encode()
	headers := lighthouseSyncHeaders(api)
	deadline := time.Now().Add(time.Duration(waitSec) * time.Second)
	var payload core.SyncResult
	for {
		err := client.Call(api, "GET", syncPath, nil, 15*time.Second, headers, &payload)
		if err == nil {
			writeHubIdentityPub(cio, stamp, payload.HubIdentityPub)
			return payload, true, nil
		}
		if apiErr, ok := errors.AsType[*client.APIError](err); ok && apiErr.StatusCode == 403 {
			return core.SyncResult{}, false, fmt.Errorf("the lighthouse refused this device: %w", err)
		}
		if waitSec <= 0 || !time.Now().Before(deadline) {
			cio.printf("%s lighthouse unreachable, keeping current config: %v\n", stamp, err)
			return core.SyncResult{}, false, nil
		}
		time.Sleep(1 * time.Second)
	}
}

func hubSyncNowReqDirs(owner, stateDir string, isLighthouse bool) []string {
	dirs := syncNowReqDirs(owner, stateDir, isLighthouse)
	if isLighthouse {
		seen := slices.Contains(dirs, paths.DefaultHubRunDir)
		if !seen {
			dirs = append([]string{paths.DefaultHubRunDir}, dirs...)
		}
	}
	return dirs
}

func handlePendingNebulaRestart(cio *IO, stamp string, node client.NodeConfig) bool {
	var candidates []string
	if strings.TrimSpace(paths.DefaultHubRunDir) != "" {
		candidates = append(candidates, paths.DefaultHubRunDir)
	}
	if strings.TrimSpace(node.StateDir) != "" && node.StateDir != paths.DefaultHubRunDir {
		candidates = append(candidates, node.StateDir)
	}
	var reqDir string
	var req *core.NebulaRestartRequest
	for _, dir := range candidates {
		r, err := core.PendingNebulaRestart(dir)
		if err != nil {
			cio.printf("%s nebula restart check warning (%s): %v\n", stamp, dir, err)
			continue
		}
		if r != nil {
			reqDir = dir
			req = r
			break
		}
	}
	if req == nil {
		return false
	}
	label := paths.NebulaLabel
	var rErr error
	if !system.LaunchdLoaded(label) {
		rErr = fmt.Errorf("nebula launchd service is not loaded")
	} else {
		rErr = system.RestartService(label)
	}
	st := core.NebulaRestartStatus{
		HandledID:   req.ID,
		RestartedAt: registry.NowISO(),
		Reason:      req.Reason,
		By:          req.By,
		OK:          rErr == nil,
	}
	if rErr != nil {
		st.Error = rErr.Error()
		cio.printf("%s nebula restart failed: %v\n", stamp, rErr)
	} else {
		cio.printf("%s restarted %s (reason: %s, by: %s)\n", stamp, label, req.Reason, req.By)
	}
	uid, gid := system.OwnerIDs(node.Owner)
	if reqDir == paths.DefaultHubRunDir {
		if hUID, hGID, lErr := paths.LookupUIDGID(paths.DefaultHubUser); lErr == nil {
			uid, gid = &hUID, &hGID
		}
	}
	if recErr := core.RecordNebulaRestartStatus(reqDir, st, uid, gid); recErr != nil {
		cio.printf("%s nebula restart status warning: %v\n", stamp, recErr)
	}
	return true
}

// ownerPhaseInput is passed on stdin from the root sync to `fleet sync-owner`.
type ownerPhaseInput struct {
	RestartNode     bool `json:"restart_node,omitempty"`
	NoUpdate        bool `json:"no_update,omitempty"`
	FastRestartOnly bool `json:"fast_restart_only,omitempty"`
}

const ownerPhaseTimeout = 15 * time.Minute

// runOwnerPhase hands every task that touches the owner's home directory to `fleet sync-owner`,
// which runs as the owner. Root never reads, writes, or executes anything the owner controls.
func runOwnerPhase(cio *IO, stamp string, node client.NodeConfig, _ core.SyncResult, restartNode, noUpdate, fastRestartOnly bool) {
	if node.Owner == "" || node.Owner == "root" {
		return
	}
	in, err := json.Marshal(ownerPhaseInput{
		RestartNode:     restartNode,
		NoUpdate:        noUpdate,
		FastRestartOnly: fastRestartOnly,
	})
	if err != nil {
		return
	}
	out, errOut, err := system.RunAsOwnerInput(node.Owner, "", nil, ownerPhaseTimeout, in, paths.InstalledBinaryPath(), "sync-owner")
	if txt := strings.TrimRight(out, "\n"); txt != "" {
		cio.printf("%s\n", txt)
	}
	if err != nil {
		cio.printf("%s owner sync warning: %v (%s)\n", stamp, err, strings.TrimSpace(errOut))
	}
}

func uninstallLegacySystemDaemons(cio *IO, stamp string) {
	if system.DaemonInstalled(paths.SlackerLabel) || system.LaunchdLoaded(paths.SlackerLabel) {
		if err := system.UninstallDaemon(paths.SlackerLabel); err != nil {
			cio.printf("%s legacy %s uninstall warning: %v\n", stamp, paths.SlackerLabel, err)
		} else {
			cio.printf("%s uninstalled legacy %s\n", stamp, paths.SlackerLabel)
		}
	}
}

func uninstallLegacyOwnerAgents(cio *IO, stamp, owner string) {
	for _, legacyLabel := range []string{paths.AgentWorkerLabel, paths.AgentRelayLabel, paths.LegacySandboxAgentLabel, paths.SlackerWorkerLabel} {
		if removed, uErr := system.UninstallUserAgentForOwner(owner, legacyLabel); uErr != nil {
			cio.printf("%s legacy %s uninstall warning: %v\n", stamp, legacyLabel, uErr)
		} else if removed {
			cio.printf("%s uninstalled legacy %s\n", stamp, legacyLabel)
		}
	}
}

func maybeRestartUpgradedNodeAgent(cio *IO, stamp string, restartNode, alreadyRestarted bool) bool {
	if !restartNode || alreadyRestarted || !system.UserAgentLoaded(paths.NodeLabel) {
		return alreadyRestarted
	}
	if sErr := system.StartUserAgent(paths.NodeLabel); sErr != nil {
		cio.printf("%s fleet-node restart warning: %v\n", stamp, sErr)
		return false
	}
	cio.printf("%s restarted %s (API endpoint upgraded)\n", stamp, paths.NodeLabel)
	return true
}

func rotateLogBasenames(pathsList []string) string {
	names := make([]string, len(pathsList))
	for i, p := range pathsList {
		names[i] = filepath.Base(p)
	}
	return strings.Join(names, ", ")
}

func rotateSystemLogs(cio *IO, stamp string) {
	rotated, err := system.RotateLogFiles(
		[]string{paths.NebulaLogPath, paths.SyncLogPath, paths.EdgeLogPath},
		system.DefaultLogMaxBytes,
		system.DefaultLogBackups,
	)
	if len(rotated) > 0 {
		cio.printf("%s rotated system logs: %s\n", stamp, rotateLogBasenames(rotated))
	}
	if err != nil {
		cio.printf("%s system log rotation warning: %v\n", stamp, err)
	}
}

func rotateOwnerLogs(cio *IO, stamp string, node client.NodeConfig) {
	logPaths := []string{
		filepath.Join(paths.NodeLocalStateDir(), "node.log"),
	}
	if strings.HasPrefix(node.API, "http://127.0.0.1") {
		stateDir := cmp.Or(node.StateDir, paths.StateDir())
		for _, name := range []string{"serve.log", "ddns.log", "slacker.log", "proxy.log", "obsidian-sync.log"} {
			logPaths = append(logPaths, filepath.Join(stateDir, name))
		}
		if extras, gErr := filepath.Glob(filepath.Join(stateDir, "obsidian-sync-*.log")); gErr == nil {
			logPaths = append(logPaths, extras...)
		}
		if pluginLogs, gErr := filepath.Glob(filepath.Join(paths.PluginsDir(stateDir), "*.log")); gErr == nil {
			logPaths = append(logPaths, pluginLogs...)
		}
	}
	rotated, err := system.RotateLogFiles(logPaths, system.DefaultLogMaxBytes, system.DefaultLogBackups)
	if len(rotated) > 0 {
		cio.printf("%s rotated owner logs: %s\n", stamp, rotateLogBasenames(rotated))
	}
	if err != nil {
		cio.printf("%s owner log rotation warning: %v\n", stamp, err)
	}
}

// cmdSyncOwner runs the owner half of `fleet sync`: agent configs, synced skills, memory harvest,
// LaunchAgent restarts, and usage reporting. It must not run as root.
func cmdSyncOwner(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("sync-owner", args); err != nil {
		return err
	}
	if system.IsRoot() {
		return fmt.Errorf("fleet sync-owner runs as the machine owner, not root")
	}
	var in ownerPhaseInput
	if raw, err := io.ReadAll(io.LimitReader(cio.Stdin, 16<<20)); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return fmt.Errorf("decode owner sync input: %w", err)
		}
	}
	node, err := client.LoadNode()
	if err != nil {
		return err
	}
	owner := currentUsername()
	stamp := time.Now().Format("2006-01-02T15:04:05")
	if in.FastRestartOnly {
		nodeJustRestarted := restartStaleOwnerAgents(cio, stamp, owner)
		_ = maybeRestartUpgradedNodeAgent(cio, stamp, in.RestartNode, nodeJustRestarted)
		return nil
	}
	rotateOwnerLogs(cio, stamp, node)

	mcpUpdated, mcpSyncErr := mcpinstall.SyncOwnerConfigs(owner)
	if mcpSyncErr != nil {
		cio.printf("%s MCP/hook config sync warning: %v\n", stamp, mcpSyncErr)
	} else if len(mcpUpdated) > 0 {
		names := make([]string, len(mcpUpdated))
		for i, p := range mcpUpdated {
			names[i] = filepath.Base(p)
		}
		cio.printf("%s updated MCP/hook configs: %s\n", stamp, strings.Join(names, ", "))
	}
	if hRep, hErr := memory.HarvestForOwner(owner, node.API); hErr != nil {
		cio.printf("%s memory harvest warning: %v\n", stamp, hErr)
	} else if hRep.Created+hRep.Updated > 0 {
		cio.printf("%s harvested memories: +%d created, ~%d updated\n", stamp, hRep.Created, hRep.Updated)
	}
	uninstallLegacyOwnerAgents(cio, stamp, owner)
	nodeJustRestarted := restartStaleOwnerAgents(cio, stamp, owner)
	nodeJustRestarted = maybeRestartUpgradedNodeAgent(cio, stamp, in.RestartNode, nodeJustRestarted)
	if strings.HasPrefix(node.API, "http://127.0.0.1") {
		restartStaleFleetPlugins(cio, stamp, owner, cmp.Or(node.StateDir, paths.StateDir()))
	}
	if strings.HasPrefix(node.API, "http://127.0.0.1") && !in.NoUpdate {
		syncInstalledPluginsViaAPI(cio, stamp, node.API, cmp.Or(node.StateDir, paths.StateDir()))
	}
	if !in.NoUpdate {
		syncSessionProviders(cio, stamp)
	}
	if home := paths.HomeForUser(owner); home != "" {
		items := usage.CollectAll(context.Background(), usage.CollectOpts{
			Home:      home,
			Device:    node.Name,
			SkipCodex: true,
		})
		_ = usage.ReportToLighthouse(node.API, items)
	}
	runOwnerHealthCheck(cio, stamp, node, nodeJustRestarted, mcpSyncErr)
	return nil
}

func syncInstalledPlugins(cio *IO, stamp, stateDir string) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	results, err := plugins.UpdateAll(ctx, stateDir, nil)
	if err != nil {
		cio.printf("%s plugin auto-update warning: %v\n", stamp, err)
		return
	}
	for _, r := range results {
		if r.Err != nil {
			cio.printf("%s plugin %s update warning: %v\n", stamp, r.Name, r.Err)
			continue
		}
		if r.SkippedReason != "" {
			cio.printf("%s skipped plugin %s (%s -> %s): %s\n", stamp, r.Name, cmp.Or(r.OldTag, "local"), cmp.Or(r.NewTag, "latest"), r.SkippedReason)
			continue
		}
		if !r.Updated {
			continue
		}
		cio.printf("%s updated plugin %s (%s -> %s)\n", stamp, r.Name, cmp.Or(r.OldTag, "local"), r.NewTag)
		if r.Plugin.Manifest.Service != nil && len(r.Plugin.Manifest.Service.Command) > 0 {
			if sErr := installOrRestartPluginAgent(stateDir, r.Plugin); sErr != nil {
				cio.printf("%s plugin %s restart warning: %v\n", stamp, r.Name, sErr)
			}
		}
	}
	warnMissingPluginPrerequisites(cio, stamp, stateDir)
}

func restartStaleOwnerAgents(cio *IO, stamp, owner string) bool {
	nodeJustRestarted := false
	for _, item := range []struct {
		label string
		name  string
	}{
		{paths.NodeLabel, "fleet-node"},
	} {
		if restarted, rErr := system.RestartStaleUserAgent(owner, item.label, paths.InstalledBinaryPath()); rErr != nil {
			cio.printf("%s %s restart warning: %v\n", stamp, item.name, rErr)
		} else if restarted {
			cio.printf("%s restarted %s (binary updated)\n", stamp, item.label)
			if item.label == paths.NodeLabel {
				nodeJustRestarted = true
			}
		}
	}
	return nodeJustRestarted
}

func runOwnerHealthCheck(cio *IO, stamp string, node client.NodeConfig, nodeJustRestarted bool, mcpSyncErr error) {
	healthReport := checkLocalDeviceHealth(deviceHealthOpts{
		Device:            node.Name,
		SocketPath:        paths.NodeSocketPath(),
		BinPath:           paths.InstalledBinaryPath(),
		AutoRepair:        true,
		NodeJustRestarted: nodeJustRestarted,
		MCPConfigErr:      mcpSyncErr,
	}, defaultDeviceHealthDeps())
	for _, issue := range healthReport.Issues {
		if issue.AutoRepaired {
			cio.printf("%s repaired (%s): %s\n", stamp, issue.Code, issue.Summary)
		} else {
			cio.printf("%s degraded (%s/%s): %s\n", stamp, issue.Severity, issue.Code, issue.Summary)
		}
	}
	if err := reportDeviceHealth(node.API, healthReport); err != nil {
		cio.printf("%s device health report warning: %v\n", stamp, err)
	}
}

func syncLighthousePhase(cio *IO, stamp string, node client.NodeConfig, noUpdate, force bool, ifNoneMatch string, st *syncState) bool {
	if handlePendingNebulaRestart(cio, stamp, node) {
		return true
	}
	lhWatch := syncWatchPaths(node.Owner, node.StateDir)
	if !noUpdate {
		updateLighthouseRelease(cio, stamp, node, force, lhWatch, ifNoneMatch, st)
	} else {
		ensureLighthousePublishedRelease(cio, stamp, node)
	}
	restartStaleLighthouseDaemons(cio, stamp)
	return false
}

func updateClientRelease(cio *IO, stamp string, node client.NodeConfig, payload core.SyncResult) {
	if payload.ReleaseManifest == "" {
		return
	}
	updated, err := system.UpdateClientFromRelease(system.ClientUpdateOpts{
		APIURL:         node.API,
		ManifestBytes:  []byte(payload.ReleaseManifest),
		Signature:      payload.ReleaseSignature,
		MLDSASignature: payload.ReleaseMLDSASignature,
		TargetBin:      paths.InstalledBinaryPath(),
		SymlinkPath:    paths.SymlinkPath(),
	})
	if err != nil {
		cio.printf("%s binary update warning: %v\n", stamp, err)
		return
	}
	if updated {
		cio.printf("%s updated binary to %s\n", stamp, payload.BinaryVersion)
		reexecSyncUpdated(cio, stamp, "", false, syncWatchPaths(node.Owner, "")...)
	}
}

func syncSSHPQCHardening(cio *IO, stamp string) {
	if sshChanged, sshKex, sshErr := system.SyncSSHPQC("/etc/ssh/sshd_config.d", "/etc/ssh/ssh_config.d"); sshErr != nil {
		cio.printf("%s ssh pqc sync warning: %v\n", stamp, sshErr)
	} else if sshChanged {
		cio.printf("%s updated SSH PQ KexAlgorithms (%s)\n", stamp, sshKex)
	}
}

func cmdSync(args []string, cio *IO) error {
	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	noUpdate := fs.Bool("no-update", false, "skip binary self-update")
	waitSec := fs.Int("wait", 0, "retry until the lighthouse answers")
	force := fs.Bool("force-update", false, "(lighthouse) re-download, reinstall, and republish the latest signed release")
	scheduled := fs.Bool("scheduled", false, "run in scheduled/WatchPaths mode (fast push-sync vs periodic housekeeping)")
	scopeFlag := fs.String("scope", "", "explicit sync scope for manual runs (full, config, release)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	if rawScope := strings.TrimSpace(*scopeFlag); rawScope != "" {
		switch strings.ToLower(rawScope) {
		case core.SyncScopeFull, core.SyncScopeConfig, "pki", core.SyncScopeRelease:
		default:
			return fmt.Errorf("invalid --scope %q (expected full, config, or release)", rawScope)
		}
	}
	if !system.IsRoot() {
		return fmt.Errorf("fleet sync runs as root (launchd runs this automatically; or: sudo fleet sync)")
	}
	node, err := client.LoadNode()
	if err != nil {
		return err
	}
	stamp := time.Now().Format("2006-01-02T15:04:05")
	isLighthouse := strings.HasPrefix(node.API, "http://127.0.0.1")
	node = backfillSyncNode(node, isLighthouse)
	if isLighthouse {
		ensureLighthouseRuntimeDirs(cio, stamp, node)
		reconcileCorePluginDaemons(cio, stamp, node)
	}
	statePath := paths.SyncStatePath()
	reqDirs := hubSyncNowReqDirs(node.Owner, node.StateDir, isLighthouse)

	if *scheduled {
		if isLighthouse && handlePendingNebulaRestart(cio, stamp, node) {
			return nil
		}
		return executeScheduledSync(scheduledSyncDeps{
			statePath:      statePath,
			reqDirs:        reqDirs,
			isLighthouse:   isLighthouse,
			noUpdate:       *noUpdate,
			updatesEnabled: release.UpdatesEnabled(),
			runPass: func(scope, ifNoneMatch string, st *syncState) (bool, error) {
				return runScopedSyncPass(cio, stamp, &node, isLighthouse, scope, *noUpdate, *force, *waitSec, ifNoneMatch, st)
			},
			probeRelease: func(ifNoneMatch string, st *syncState) error {
				lhWatch := syncWatchPaths(node.Owner, node.StateDir)
				updateLighthouseRelease(cio, stamp, node, *force, lhWatch, ifNoneMatch, st)
				return nil
			},
			afterFullSync: func() {
				ensureSyncDaemonSchedule(cio, stamp, node, isLighthouse)
			},
		})
	}

	st := loadSyncState(statePath)
	scope := core.SyncScopeFull
	if strings.TrimSpace(*scopeFlag) != "" {
		scope = core.NormalizeSyncScope(*scopeFlag)
	}
	if scope == core.SyncScopeFull {
		_, _, _ = collectPendingSyncReqs(reqDirs, &st)
		_ = saveSyncState(statePath, st)
	}
	earlyExit, err := runScopedSyncPass(cio, stamp, &node, isLighthouse, scope, *noUpdate, *force, *waitSec, "", &st)
	if err != nil {
		return err
	}
	if !earlyExit && scope == core.SyncScopeFull {
		st.LastFullSyncAt = time.Now().UTC().Format(time.RFC3339)
		_ = saveSyncState(statePath, st)
		ensureSyncDaemonSchedule(cio, stamp, node, isLighthouse)
	}
	return nil
}

func upgradeMeshAPItoHTTPS(cio *IO, stamp string, node *client.NodeConfig, payload core.SyncResult, isLighthouse bool) bool {
	if isLighthouse || node == nil {
		return false
	}
	domain := strings.TrimSpace(payload.DNSDomain)
	if domain == "" {
		return false
	}
	targetAPI := "https://" + domain
	if port := paths.HTTPSPort(); port != 443 {
		targetAPI = fmt.Sprintf("https://%s:%d", domain, port)
	}
	if node.API == targetAPI {
		return false
	}
	var probe core.SyncResult
	var err error
	for attempt := range 2 {
		err = client.Call(targetAPI, "GET", "/v1/sync", nil, 5*time.Second, nil, &probe)
		if err == nil {
			break
		}
		if attempt == 0 {
			time.Sleep(1 * time.Second)
		}
	}
	if err != nil {
		cio.printf("%s HTTPS API probe (%s) skipped: %v\n", stamp, targetAPI, err)
		return false
	}
	node.API = targetAPI
	persistUpdatedNodeIfNeeded(*node)
	cio.printf("%s upgraded mesh API to %s\n", stamp, targetAPI)
	return true
}

// updateLighthouseRelease installs and mirrors the latest signed release, pushes peers, then re-execs the new binary.
func updateLighthouseRelease(cio *IO, stamp string, node client.NodeConfig, force bool, lhWatch []string, ifNoneMatch string, st *syncState) {
	updated, err := system.UpdateLighthouseFromRelease(system.LighthouseUpdateOpts{
		StateDir:    node.StateDir,
		Owner:       node.Owner,
		TargetBin:   paths.InstalledBinaryPath(),
		SymlinkPath: paths.SymlinkPath(),
		LocalAPI:    node.API,
		Force:       force,
		IfNoneMatch: ifNoneMatch,
		OnETag: func(etag string) {
			if st != nil && etag != "" && st.ReleaseETag != etag {
				st.ReleaseETag = etag
				_ = saveSyncState(paths.SyncStatePath(), *st)
			}
		},
	})
	if err != nil {
		cio.printf("%s lighthouse release update warning: %v\n", stamp, err)
	} else if updated {
		cio.printf("%s installed and published signed release\n", stamp)
		notifyLighthouseReleasePublished(cio, stamp, node.API)
		reexecSyncUpdated(cio, stamp, "", true, lhWatch...)
	}
}

// ensureLighthousePublishedRelease republishes paths.ReleaseDir() once without re-execing when
// an older lighthouse binary updated this binary and left releaseDir without the ML-DSA signature.
func ensureLighthousePublishedRelease(cio *IO, stamp string, node client.NodeConfig) {
	if _, err := release.ReadPublished(paths.ReleaseDir(), nil); err == nil {
		return
	}
	updated, err := system.UpdateLighthouseFromRelease(system.LighthouseUpdateOpts{
		StateDir:    node.StateDir,
		Owner:       node.Owner,
		TargetBin:   paths.InstalledBinaryPath(),
		SymlinkPath: paths.SymlinkPath(),
		LocalAPI:    node.API,
		Force:       true,
	})
	if err != nil {
		cio.printf("%s lighthouse release republish warning: %v\n", stamp, err)
	} else if updated {
		cio.printf("%s republished dual-signed release\n", stamp)
	}
}

// restartStaleLighthouseDaemons restarts lighthouse daemons that still run a replaced fleet binary.
func restartStaleLighthouseDaemons(cio *IO, stamp string) {
	restarted, err := system.RestartStaleDaemons(paths.InstalledBinaryPath(),
		paths.ServeLabel, paths.AssistantLabel, paths.EdgeLabel, paths.DDNSLabel, paths.ProxyLabel,
		paths.PluginLabelFor(plugins.ObservabilityPluginName))
	if len(restarted) > 0 {
		cio.printf("%s restarted %s (binary updated)\n", stamp, strings.Join(restarted, ", "))
	}
	if err != nil {
		cio.printf("%s daemon restart warning: %v\n", stamp, err)
	}
}

func printInstalledDaemons(cio *IO, labels []string) {
	for _, label := range labels {
		if system.DaemonInstalled(label) {
			st := "NOT loaded"
			if system.LaunchdLoaded(label) {
				st = "loaded"
			}
			cio.printf("%-44s %s\n", label+":", st)
		}
	}
}

func cmdStatus(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("status", args); err != nil {
		return err
	}
	node, err := client.LoadNode()
	if err != nil {
		return err
	}
	cio.printf("device:      %s\n", node.Name)
	cio.printf("api:         %s\n", node.API)
	cio.printf("version:     %s\n", version.String())
	nebLabel := paths.NebulaLabel
	isLighthouse := strings.HasPrefix(node.API, "http://127.0.0.1")
	for _, label := range []string{nebLabel, paths.SyncLabel, paths.ServeLabel, paths.DDNSLabel} {
		if (label == paths.ServeLabel || label == paths.DDNSLabel) && !isLighthouse {
			continue
		}
		st := "NOT loaded"
		if system.LaunchdLoaded(label) {
			st = "loaded"
		}
		cio.printf("%-44s %s\n", label+":", st)
	}
	if isLighthouse {
		lhDaemons := []string{paths.SlackerLabel, paths.EdgeLabel, paths.ProxyLabel, paths.AssistantLabel}
		for _, corePlug := range plugins.CoreBootPlugins {
			lhDaemons = append(lhDaemons, paths.PluginLabelFor(corePlug))
		}
		printInstalledDaemons(cio, lhDaemons)
	}
	printInstalledDaemons(cio, []string{paths.VNCLabel})
	for _, label := range []string{paths.NodeLabel, paths.SlackerWorkerLabel, paths.LegacySandboxAgentLabel} {
		if system.UserAgentInstalled(label) {
			st := "NOT loaded"
			if system.UserAgentLoaded(label) {
				st = "loaded"
			}
			cio.printf("%-44s %s\n", label+":", st)
		}
	}
	if system.UserAgentLoaded(paths.NodeLabel) {
		sockStatus := "ok (connected)"
		if connected, sErr := probeNodeSocketStatus(paths.NodeSocketPath()); sErr != nil {
			sockStatus = fmt.Sprintf("DEGRADED (%v)", sErr)
		} else if !connected {
			sockStatus = "degraded (disconnected)"
		}
		cio.printf("%-44s %s\n", "node.sock:", sockStatus)
	}
	var syncRes core.SyncResult
	if err := client.Call(node.API, "GET", "/v1/sync", nil, 10*time.Second, nil, &syncRes); err != nil {
		cio.printf("lighthouse:  %v\n", err)
	} else {
		cio.printf("lighthouse:  reachable, this device is %s\n", syncRes.IP)
		if syncRes.DNSDomain != "" {
			cio.printf("https:       https://%s/\n", syncRes.DNSDomain)
		}
	}
	return nil
}

func cmdMCPInstall(args []string, cio *IO) error {
	fs := flag.NewFlagSet("mcp install", flag.ContinueOnError)
	all := fs.Bool("all", false, "write configs for all harnesses")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	if err := requireNotRoot("mcp install"); err != nil {
		return err
	}
	updated, err := mcpinstall.Install(mcpinstall.InstallOpts{ForceAll: *all})
	if err != nil {
		return err
	}
	_ = system.UninstallUserAgent(paths.AgentRelayLabel)
	for _, p := range updated {
		cio.printf("updated %s\n", p)
	}
	if len(updated) == 0 {
		cio.printf("already up to date\n")
	}
	if !system.UserAgentLoaded(paths.NodeLabel) {
		cio.printf("tip: run 'fleet node install' so this Mac connects to the lighthouse\n")
	}
	return nil
}

func cmdMCPUninstall(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("mcp uninstall", args); err != nil {
		return err
	}
	if err := requireNotRoot("mcp uninstall"); err != nil {
		return err
	}
	removed, err := mcpinstall.Uninstall("")
	if err != nil {
		return err
	}
	_ = system.UninstallUserAgent(paths.AgentRelayLabel)
	if len(removed) == 0 {
		cio.printf("no fleet skills/hook entries found\n")
		return nil
	}
	for _, p := range removed {
		cio.printf("updated %s\n", p)
	}
	return nil
}

func cmdMCPStatus(args []string, cio *IO) error {
	if err := parseFlagsNoPositional("mcp status", args); err != nil {
		return err
	}
	st := mcpinstall.Status("")
	for _, h := range paths.Harnesses {
		val := "not configured"
		if st[h] {
			val = "configured"
		}
		cio.printf("%-14s %s\n", h+":", val)
	}
	nState := "NOT loaded"
	if system.UserAgentLoaded(paths.NodeLabel) {
		nState = "loaded"
	}
	cio.printf("%-14s %s (%s)\n", "fleet-node:", nState, paths.NodeLabel)
	return nil
}

func cmdMCPBridge(args []string, cio *IO) error {
	fs := flag.NewFlagSet("mcp bridge", flag.ContinueOnError)
	harness := fs.String("harness", "", "harness name")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	if !paths.ValidHarness(*harness) {
		return fmt.Errorf("usage: fleet mcp bridge --harness claude|codex|antigravity")
	}
	_, err = mcp.RunBridge(mcp.BridgeOpts{
		Harness: *harness,
		Stdin:   cio.Stdin,
		Stdout:  cio.Stdout,
	})
	return err
}

func cmdMCP(args []string, cio *IO) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: fleet mcp install|uninstall|status|bridge")
	}
	switch args[0] {
	case "install":
		return cmdMCPInstall(args[1:], cio)
	case "uninstall":
		return cmdMCPUninstall(args[1:], cio)
	case "status":
		return cmdMCPStatus(args[1:], cio)
	case "bridge":
		return cmdMCPBridge(args[1:], cio)
	default:
		return fmt.Errorf("unknown mcp subcommand %q", args[0])
	}
}

func cmdAgentHook(args []string, cio *IO) error {
	fs := flag.NewFlagSet("agent-hook", flag.ContinueOnError)
	harness := fs.String("harness", "", "harness name")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	if !paths.ValidHarness(*harness) {
		return fmt.Errorf("usage: fleet agent-hook --harness claude|codex|antigravity")
	}
	_, err = hooks.RunHook(*harness, cio.Stdin, cio.Stdout, "")
	return err
}
