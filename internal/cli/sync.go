package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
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
	"github.com/bdatdo0601/fleet/internal/render"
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

func reexecSyncUpdated(cio *IO, stamp, syncWorkDir string, watchPaths ...string) {
	targetBin := paths.InstalledBinaryPath()
	_ = system.InstallSyncDaemon(targetBin, syncWorkDir, true, watchPaths...)
	if err := syscall.Exec(targetBin, []string{targetBin, "sync", "--no-update"}, os.Environ()); err != nil {
		cio.printf("%s re-exec warning: %v\n", stamp, err)
	}
}

func waitSyncPayload(cio *IO, api, stamp string, waitSec int) (core.SyncResult, bool, error) {
	syncPath := fmt.Sprintf("/v1/sync?os=%s&arch=%s", runtime.GOOS, runtime.GOARCH)
	deadline := time.Now().Add(time.Duration(waitSec) * time.Second)
	var payload core.SyncResult
	for {
		err := client.Call(api, "GET", syncPath, nil, 15*time.Second, nil, &payload)
		if err == nil {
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

func applySyncedFiles(cio *IO, stamp string, payload core.SyncResult) error {
	etc := paths.NebulaEtc()
	var oldCfg string
	if raw, err := os.ReadFile(filepath.Join(etc, "config.yml")); err == nil {
		oldCfg = string(raw)
	}
	var changed []string
	cfgChanged := false
	cfgContent := ""
	if payload.Config != nil {
		cfgContent = *payload.Config
	}
	for _, f := range []struct {
		name    string
		content string
	}{
		{"ca.crt", payload.CA},
		{"host.crt", payload.Cert},
		{"config.yml", cfgContent},
	} {
		if strings.TrimSpace(f.content) == "" {
			if f.name != "config.yml" {
				cio.printf("%s warning: keeping the current %s; sync payload was empty\n", stamp, f.name)
			}
			continue
		}
		if f.name == "config.yml" && f.content != oldCfg {
			if vErr := validateNebulaConfigContent(etc, f.content); vErr != nil {
				cio.printf("%s warning: keeping the current nebula config; the new one failed validation: %v\n", stamp, vErr)
				continue
			}
		}
		wrote, err := system.WriteRootFile(filepath.Join(etc, f.name), f.content, 0o644)
		if err != nil {
			return err
		}
		if wrote {
			changed = append(changed, f.name)
			if f.name == "config.yml" {
				cfgChanged = true
			}
		}
	}
	actionNote := ""
	if len(changed) > 0 {
		actionNote = reloadNebulaForChange(cio, stamp, cfgChanged && render.ConfigChangeRequiresRestart(oldCfg, cfgContent))
	}
	if len(changed) > 0 {
		cio.printf("%s synced %s: updated %s%s\n", stamp, payload.Name, strings.Join(changed, ", "), actionNote)
	} else {
		cio.printf("%s synced %s: no changes\n", stamp, payload.Name)
	}
	return nil
}

// reloadNebulaForChange reloads (SIGHUP) the active nebula service after a file change, or restarts it when
// the change touches a section nebula cannot reload. It returns a note for the sync log.
func reloadNebulaForChange(cio *IO, stamp string, needRestart bool) string {
	label := paths.NebulaLabel
	if !system.LaunchdLoaded(label) {
		return ""
	}
	if !needRestart {
		if err := system.Reload(label); err == nil {
			return " (reloaded nebula)"
		}
	}
	if err := system.RestartService(label); err != nil {
		cio.printf("%s warning: restart %s: %v\n", stamp, label, err)
		return ""
	}
	return " (restarted nebula)"
}

// validateNebulaConfigContent tests content with the pinned nebula before sync applies it, so a bad config
// push can never take a running (possibly unattended) nebula down. Validation is skipped only when the pinned
// binary is not installed yet.
func validateNebulaConfigContent(etc, content string) error {
	if _, err := os.Stat(paths.InstalledNebulaPath()); err != nil {
		return nil
	}
	tmp, err := os.CreateTemp(etc, ".config-test-*.yml")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return system.ValidateNebulaConfigFile(tmp.Name())
}

func handlePendingNebulaRestart(cio *IO, stamp string, node client.NodeConfig) bool {
	if node.StateDir == "" {
		return false
	}
	req, err := core.PendingNebulaRestart(node.StateDir)
	if err != nil {
		cio.printf("%s nebula restart check warning: %v\n", stamp, err)
		return false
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
	if recErr := core.RecordNebulaRestartStatus(node.StateDir, st, uid, gid); recErr != nil {
		cio.printf("%s nebula restart status warning: %v\n", stamp, recErr)
	}
	return true
}

// ownerPhaseInput is passed on stdin from the root sync to `fleet sync-owner`.
type ownerPhaseInput struct {
	RestartNode bool `json:"restart_node,omitempty"`
	NoUpdate    bool `json:"no_update,omitempty"`
}

// runOwnerPhase hands every task that touches the owner's home directory to `fleet sync-owner`,
// which runs as the owner. Root never reads, writes, or executes anything the owner controls.
func runOwnerPhase(cio *IO, stamp string, node client.NodeConfig, _ core.SyncResult, restartNode, noUpdate bool) {
	if node.Owner == "" || node.Owner == "root" {
		return
	}
	in, err := json.Marshal(ownerPhaseInput{
		RestartNode: restartNode,
		NoUpdate:    noUpdate,
	})
	if err != nil {
		return
	}
	out, errOut, err := system.RunAsOwnerInput(node.Owner, "", nil, 5*time.Minute, in, paths.InstalledBinaryPath(), "sync-owner")
	if txt := strings.TrimRight(out, "\n"); txt != "" {
		cio.printf("%s\n", txt)
	}
	if err != nil {
		cio.printf("%s owner sync warning: %v (%s)\n", stamp, err, strings.TrimSpace(errOut))
	}
}

func uninstallLegacyOwnerAgents(cio *IO, stamp, owner string) {
	for _, legacyLabel := range []string{paths.AgentWorkerLabel, paths.AgentRelayLabel, paths.LegacySandboxAgentLabel} {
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
	if strings.HasPrefix(node.API, "http://127.0.0.1") && !in.NoUpdate {
		syncInstalledPlugins(cio, stamp, cmp.Or(node.StateDir, paths.StateDir()))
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
	installed, lErr := plugins.LoadAll(stateDir)
	if lErr != nil {
		return
	}
	for _, inst := range installed {
		for _, pr := range plugins.CheckPrerequisites(ctx, inst, plugins.PrereqCheckOpts{Passive: true}) {
			if pr.Status != plugins.PrereqStatusMissing {
				continue
			}
			cio.printf("%s plugin %s prerequisite warning [%s]: %s — run 'fleet plugin setup %s' to configure\n",
				stamp, inst.Manifest.Name, pr.ID, pr.Detail, inst.Manifest.Name)
		}
	}
}

func restartStaleOwnerAgents(cio *IO, stamp, owner string) bool {
	nodeJustRestarted := false
	for _, item := range []struct {
		label string
		name  string
	}{
		{paths.NodeLabel, "fleet-node"},
		{paths.SlackerWorkerLabel, "slacker-worker"},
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

func syncMacResolverForPayload(cio *IO, stamp string, payload core.SyncResult) {
	if resChanged, resAction, rErr := system.SyncMacResolver(paths.ResolverDir, payload.DNSDomain, paths.LighthouseIP); rErr != nil {
		cio.printf("%s resolver sync warning: %v\n", stamp, rErr)
	} else if resChanged && resAction != "" {
		cio.printf("%s updated %s\n", stamp, resAction)
	}
}

func syncLighthousePhase(cio *IO, stamp string, node client.NodeConfig, noUpdate, force bool) bool {
	if handlePendingNebulaRestart(cio, stamp, node) {
		return true
	}
	var lhWatch []string
	if node.StateDir != "" {
		lhWatch = append(lhWatch, filepath.Join(node.StateDir, core.NebulaRestartReqFile))
	}
	if !noUpdate {
		updateLighthouseRelease(cio, stamp, node, force, lhWatch)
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
		reexecSyncUpdated(cio, stamp, "")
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
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	if !system.IsRoot() {
		return fmt.Errorf("fleet sync runs as root (launchd does this every 5 minutes; or: sudo fleet sync)")
	}
	node, err := client.LoadNode()
	if err != nil {
		return err
	}
	stamp := time.Now().Format("2006-01-02T15:04:05")
	isLighthouse := strings.HasPrefix(node.API, "http://127.0.0.1")
	node = backfillSyncNode(node, isLighthouse)
	rotateSystemLogs(cio, stamp)

	if isLighthouse && syncLighthousePhase(cio, stamp, node, *noUpdate, *force) {
		return nil
	}

	payload, ok, err := waitSyncPayload(cio, node.API, stamp, *waitSec)
	if err != nil || !ok {
		return err
	}

	if !*noUpdate && !isLighthouse {
		updateClientRelease(cio, stamp, node, payload)
	}
	if err := syncNebulaRuntime(cio, stamp); err != nil {
		cio.printf("%s nebula warning: %v\n", stamp, err)
	}
	if err := applySyncedFiles(cio, stamp, payload); err != nil {
		return err
	}
	syncMacResolverForPayload(cio, stamp, payload)
	syncSSHPQCHardening(cio, stamp)
	upgradedAPI := upgradeMeshAPItoHTTPS(cio, stamp, &node, payload, isLighthouse)
	runOwnerPhase(cio, stamp, node, payload, upgradedAPI, *noUpdate)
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

// updateLighthouseRelease installs and mirrors the latest signed release, then re-execs the new binary.
func updateLighthouseRelease(cio *IO, stamp string, node client.NodeConfig, force bool, lhWatch []string) {
	updated, err := system.UpdateLighthouseFromRelease(system.LighthouseUpdateOpts{
		StateDir:    node.StateDir,
		Owner:       node.Owner,
		TargetBin:   paths.InstalledBinaryPath(),
		SymlinkPath: paths.SymlinkPath(),
		LocalAPI:    node.API,
		Force:       force,
	})
	if err != nil {
		cio.printf("%s lighthouse release update warning: %v\n", stamp, err)
	} else if updated {
		cio.printf("%s installed and published signed release\n", stamp)
		reexecSyncUpdated(cio, stamp, "", lhWatch...)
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
		paths.ServeLabel, paths.AssistantLabel, paths.EdgeLabel, paths.DDNSLabel, paths.ProxyLabel)
	if len(restarted) > 0 {
		cio.printf("%s restarted %s (binary updated)\n", stamp, strings.Join(restarted, ", "))
	}
	if err != nil {
		cio.printf("%s daemon restart warning: %v\n", stamp, err)
	}
}

// syncNebulaRuntime keeps the root-owned nebula binaries on the compiled-in pin and the fleet nebula
// LaunchDaemon installed.
func syncNebulaRuntime(cio *IO, stamp string) error {
	changed, err := system.EnsureNebula()
	if err != nil {
		return err
	}
	if changed {
		cio.printf("%s installed nebula %s\n", stamp, release.Nebula.Version)
		if system.NebulaLoaded() {
			return system.RestartService(paths.NebulaLabel)
		}
	}
	if !system.NebulaLoaded() {
		return system.InstallDaemon(system.NebulaDaemonOpts())
	}
	return nil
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
		for _, label := range []string{paths.SlackerLabel, paths.EdgeLabel, paths.ProxyLabel} {
			if _, err := os.Stat(filepath.Join(system.LaunchDaemonsDir, label+".plist")); err == nil {
				st := "NOT loaded"
				if system.LaunchdLoaded(label) {
					st = "loaded"
				}
				cio.printf("%-44s %s\n", label+":", st)
			}
		}
	}
	for _, label := range []string{paths.NodeLabel, paths.SlackerWorkerLabel, paths.LegacySandboxAgentLabel} {
		if _, err := os.Stat(system.LaunchAgentPath(label)); err == nil {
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
