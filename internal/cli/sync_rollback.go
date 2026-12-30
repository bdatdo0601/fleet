package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/render"
	"github.com/bdatdo0601/fleet/internal/system"
)

var (
	rollbackProbeTimeout  = 60 * time.Second
	rollbackProbeInterval = 2 * time.Second
	rollbackSleepFn       = time.Sleep
	rollbackNowFn         = time.Now
)

type syncRollbackOpts struct {
	apiURL       string
	isLighthouse bool
	reloadFn     func(cio *IO, stamp string, needRestart bool) string
	probeFn      func(apiURL string) error
	writeFileFn  func(path, content string, mode os.FileMode) (bool, error)
}

func syncWatchPaths(owner, stateDir string) []string {
	var watch []string
	seen := make(map[string]bool)
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		watch = append(watch, p)
	}
	if strings.TrimSpace(stateDir) != "" {
		add(filepath.Join(stateDir, core.NebulaRestartReqFile))
		add(filepath.Join(stateDir, core.PluginDaemonReqFile))
		add(filepath.Join(stateDir, core.SyncNowReqFile))
	}
	if strings.TrimSpace(owner) != "" {
		if home := paths.HomeForUser(owner); home != "" {
			add(filepath.Join(home, ".local", "state", "fleet-node", core.SyncNowReqFile))
		}
	}
	return watch
}

func defaultLighthouseProbe(apiURL string) error {
	var probe core.SyncResult
	return client.Call(apiURL, "GET", "/v1/sync", nil, 5*time.Second, nil, &probe)
}

func probeWithRollbackWindow(apiURL string, probeFn func(string) error) error {
	if probeFn == nil {
		probeFn = defaultLighthouseProbe
	}
	deadline := rollbackNowFn().Add(rollbackProbeTimeout)
	for {
		err := probeFn(apiURL)
		if err == nil {
			return nil
		}
		if !rollbackNowFn().Before(deadline) {
			return err
		}
		rollbackSleepFn(rollbackProbeInterval)
	}
}

func applySyncedFilesWithRollback(cio *IO, stamp, apiURL string, isLighthouse bool, payload core.SyncResult) error {
	return applySyncedFilesWithOpts(cio, stamp, payload, syncRollbackOpts{
		apiURL:       apiURL,
		isLighthouse: isLighthouse,
	})
}

func writeSyncedNebulaFiles(
	cio *IO,
	stamp, etc, oldCfg, oldCA, oldCert, cfgContent string,
	payload core.SyncResult,
	writeFn func(path, content string, mode os.FileMode) (bool, error),
) (changed []string, cfgChanged bool, err error) {
	oldContents := map[string]string{
		"ca.crt":     oldCA,
		"host.crt":   oldCert,
		"config.yml": oldCfg,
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
		prev := oldContents[f.name]
		if f.name == "config.yml" && f.content != prev {
			if vErr := validateNebulaConfigContent(etc, f.content); vErr != nil {
				cio.printf("%s warning: keeping the current nebula config; the new one failed validation: %v\n", stamp, vErr)
				continue
			}
		}
		if prev != "" && f.content != prev {
			bakName := f.name + ".bak"
			if _, bErr := writeFn(filepath.Join(etc, bakName), prev, 0o644); bErr != nil {
				cio.printf("%s warning: backup %s failed: %v\n", stamp, bakName, bErr)
			}
		}
		wrote, wErr := writeFn(filepath.Join(etc, f.name), f.content, 0o644)
		if wErr != nil {
			return nil, false, wErr
		}
		if wrote {
			changed = append(changed, f.name)
			if f.name == "config.yml" {
				cfgChanged = true
			}
		}
	}
	return changed, cfgChanged, nil
}

func readOptionalFile(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(raw)
}

func applySyncedFilesWithOpts(cio *IO, stamp string, payload core.SyncResult, opts syncRollbackOpts) error {
	etc := paths.NebulaEtc()
	oldCfg := readOptionalFile(filepath.Join(etc, "config.yml"))
	oldCA := readOptionalFile(filepath.Join(etc, "ca.crt"))
	oldCert := readOptionalFile(filepath.Join(etc, "host.crt"))
	backups := map[string]string{
		"ca.crt":     oldCA,
		"host.crt":   oldCert,
		"config.yml": oldCfg,
	}
	writeFn := opts.writeFileFn
	if writeFn == nil {
		writeFn = system.WriteRootFile
	}
	cfgContent := ""
	if payload.Config != nil {
		cfgContent = *payload.Config
	}
	changed, cfgChanged, err := writeSyncedNebulaFiles(cio, stamp, etc, oldCfg, oldCA, oldCert, cfgContent, payload, writeFn)
	if err != nil {
		return err
	}
	reloadFn := opts.reloadFn
	if reloadFn == nil {
		reloadFn = reloadNebulaForChange
	}
	actionNote := ""
	if len(changed) > 0 {
		actionNote = reloadFn(cio, stamp, cfgChanged && render.ConfigChangeRequiresRestart(oldCfg, cfgContent))
	}
	var rollbackFiles []string
	for _, name := range changed {
		if backups[name] != "" {
			rollbackFiles = append(rollbackFiles, name)
		}
	}
	if len(rollbackFiles) > 0 && !opts.isLighthouse && strings.TrimSpace(opts.apiURL) != "" {
		if err := probeWithRollbackWindow(opts.apiURL, opts.probeFn); err != nil {
			cio.printf("%s warning: lighthouse unreachable after updating %s (%v); rolling back\n", stamp, strings.Join(rollbackFiles, ", "), err)
			for _, name := range rollbackFiles {
				if _, wErr := writeFn(filepath.Join(etc, name), backups[name], 0o644); wErr != nil {
					return fmt.Errorf("rollback %s: %w", name, wErr)
				}
			}
			needRestart := cfgChanged && oldCfg != "" && render.ConfigChangeRequiresRestart(cfgContent, oldCfg)
			actionNote = reloadFn(cio, stamp, needRestart)
			cio.printf("%s rolled back %s %s%s\n", stamp, payload.Name, strings.Join(rollbackFiles, ", "), actionNote)
			return nil
		}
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
