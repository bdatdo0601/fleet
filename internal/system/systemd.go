package system

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/bdatdo0601/fleet/internal/paths"
)

// SystemdSystemDir holds fleet-managed systemd system unit files on Linux.
const SystemdSystemDir = "/etc/systemd/system"

func systemdServiceName(label string) string { return label + ".service" }
func systemdTimerName(label string) string   { return label + ".timer" }
func systemdPathName(label string) string    { return label + ".path" }

func isValidSystemdLabelChar(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
		c == '.' || c == '_' || c == '@' || c == '-'
}

func validateSystemdLabel(label string) error {
	if label == "" {
		return fmt.Errorf("systemd label is required")
	}
	for i := range len(label) {
		if !isValidSystemdLabelChar(label[i]) {
			return fmt.Errorf("invalid systemd label %q", label)
		}
	}
	return nil
}

func rejectSystemdNewlines(field, val string) error {
	if strings.ContainsAny(val, "\r\n") {
		return fmt.Errorf("invalid newline in systemd %s", field)
	}
	return nil
}

func stripSystemdNewlines(s string) string {
	return strings.NewReplacer("\r", "", "\n", "").Replace(s)
}

func systemdQuoteArg(s string) string {
	if s == "" {
		return `""`
	}
	escaped := strings.ReplaceAll(s, "%", "%%")
	needsQuote := false
	for i := range len(escaped) {
		c := escaped[i]
		if c <= ' ' || c == '"' || c == '\'' || c == '\\' || c == '$' {
			needsQuote = true
			break
		}
	}
	if !needsQuote {
		return escaped
	}
	repl := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `$`, `$$`)
	return `"` + repl.Replace(escaped) + `"`
}

func systemdJoinArgs(args []string) string {
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = systemdQuoteArg(a)
	}
	return strings.Join(quoted, " ")
}

func systemdEnvLine(k, v string) string {
	repl := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`)
	return fmt.Sprintf("Environment=\"%s=%s\"", k, repl.Replace(v))
}

func writeSystemdEnv(b *strings.Builder, env map[string]string) {
	if len(env) == 0 {
		return
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteString(systemdEnvLine(k, env[k]) + "\n")
	}
}

// BuildSystemdServiceUnit renders a systemd .service unit file for a system daemon.
func BuildSystemdServiceUnit(opts DaemonOpts) (string, error) {
	if strings.TrimSpace(opts.Label) == "" {
		return "", fmt.Errorf("systemd service label is required")
	}
	if err := validateSystemdLabel(opts.Label); err != nil {
		return "", err
	}
	if len(opts.Args) == 0 {
		return "", fmt.Errorf("systemd service args are required")
	}
	for _, a := range opts.Args {
		if err := rejectSystemdNewlines("ExecStart arg", a); err != nil {
			return "", err
		}
	}
	for field, val := range map[string]string{"User": opts.User, "WorkingDirectory": opts.WorkDir, "LogPath": opts.LogPath} {
		if err := rejectSystemdNewlines(field, val); err != nil {
			return "", err
		}
	}
	env := map[string]string{
		"PATH": paths.RootPathEnv,
	}
	if opts.User != "" {
		h := paths.HomeForUser(opts.User)
		if h == "" {
			return "", fmt.Errorf("lookup home for user %q failed", opts.User)
		}
		env["HOME"] = h
		env["PATH"] = paths.MergePathEnv(filepath.Join(h, ".local", "bin"), StandardPathEnv)
	}

	svcType := "simple"
	if !opts.KeepAlive && (opts.Interval > 0 || len(opts.WatchPaths) > 0) {
		svcType = "oneshot"
	}

	var b strings.Builder
	b.WriteString("[Unit]\n")
	fmt.Fprintf(&b, "Description=Fleet (%s)\n", opts.Label)
	b.WriteString("After=network-online.target\n")
	b.WriteString("Wants=network-online.target\n\n")
	b.WriteString("[Service]\n")
	fmt.Fprintf(&b, "Type=%s\n", svcType)
	fmt.Fprintf(&b, "ExecStart=%s\n", systemdJoinArgs(opts.Args))
	if opts.User != "" {
		fmt.Fprintf(&b, "User=%s\n", opts.User)
	}
	if opts.WorkDir != "" {
		fmt.Fprintf(&b, "WorkingDirectory=%s\n", opts.WorkDir)
	}
	writeSystemdEnv(&b, env)
	if opts.LogPath != "" {
		fmt.Fprintf(&b, "StandardOutput=append:%s\n", opts.LogPath)
		fmt.Fprintf(&b, "StandardError=append:%s\n", opts.LogPath)
	}
	if opts.KeepAlive {
		b.WriteString("Restart=always\n")
		b.WriteString("RestartSec=3\n")
	}
	if opts.KeepAlive || (opts.Interval <= 0 && len(opts.WatchPaths) == 0) {
		b.WriteString("\n[Install]\n")
		b.WriteString("WantedBy=multi-user.target\n")
	}
	return b.String(), nil
}

// BuildSystemdTimerUnit renders a systemd .timer unit file for periodic daemon runs.
func BuildSystemdTimerUnit(opts DaemonOpts) string {
	label := stripSystemdNewlines(opts.Label)
	var b strings.Builder
	b.WriteString("[Unit]\n")
	fmt.Fprintf(&b, "Description=Fleet timer (%s)\n\n", label)
	b.WriteString("[Timer]\n")
	b.WriteString("OnBootSec=15s\n")
	fmt.Fprintf(&b, "OnUnitActiveSec=%ds\n", max(opts.Interval, 1))
	fmt.Fprintf(&b, "Unit=%s\n\n", systemdServiceName(label))
	b.WriteString("[Install]\n")
	b.WriteString("WantedBy=timers.target\n")
	return b.String()
}

// BuildSystemdPathUnit renders a systemd .path unit file watching opts.WatchPaths.
func BuildSystemdPathUnit(opts DaemonOpts) string {
	label := stripSystemdNewlines(opts.Label)
	var b strings.Builder
	b.WriteString("[Unit]\n")
	fmt.Fprintf(&b, "Description=Fleet path watcher (%s)\n\n", label)
	b.WriteString("[Path]\n")
	for _, wp := range opts.WatchPaths {
		if clean := stripSystemdNewlines(wp); strings.TrimSpace(clean) != "" {
			fmt.Fprintf(&b, "PathModified=%s\n", clean)
		}
	}
	fmt.Fprintf(&b, "Unit=%s\n\n", systemdServiceName(label))
	b.WriteString("[Install]\n")
	b.WriteString("WantedBy=multi-user.target\n")
	return b.String()
}

// BuildSystemdUserUnit renders a systemd --user .service unit file for a per-user agent.
func BuildSystemdUserUnit(opts AgentOpts) (string, error) {
	if strings.TrimSpace(opts.Label) == "" {
		return "", fmt.Errorf("systemd user unit label is required")
	}
	if err := validateSystemdLabel(opts.Label); err != nil {
		return "", err
	}
	if len(opts.Args) == 0 {
		return "", fmt.Errorf("systemd user unit args are required")
	}
	for _, a := range opts.Args {
		if err := rejectSystemdNewlines("ExecStart arg", a); err != nil {
			return "", err
		}
	}
	for field, val := range map[string]string{
		"WorkingDirectory": opts.WorkDir,
		"LogPath":          opts.LogPath,
		"PathEnv":          opts.PathEnv,
		"ExtraPath":        opts.ExtraPath,
		"Shell":            opts.Shell,
	} {
		if err := rejectSystemdNewlines(field, val); err != nil {
			return "", err
		}
	}
	home := resolveCurrentHome()
	if home == "" {
		return "", fmt.Errorf("cannot determine user home directory")
	}
	pathEnv := paths.MergePathEnv(opts.ExtraPath, opts.PathEnv, filepath.Join(home, ".local", "bin"), StandardPathEnv)
	env := map[string]string{
		"HOME": home,
		"PATH": pathEnv,
	}
	if opts.Shell != "" {
		env["SHELL"] = opts.Shell
	}

	var b strings.Builder
	b.WriteString("[Unit]\n")
	fmt.Fprintf(&b, "Description=Fleet user service (%s)\n", opts.Label)
	b.WriteString("After=network-online.target\n\n")
	b.WriteString("[Service]\n")
	b.WriteString("Type=simple\n")
	fmt.Fprintf(&b, "ExecStart=%s\n", systemdJoinArgs(opts.Args))
	if opts.WorkDir != "" {
		fmt.Fprintf(&b, "WorkingDirectory=%s\n", opts.WorkDir)
	}
	writeSystemdEnv(&b, env)
	if opts.LogPath != "" {
		fmt.Fprintf(&b, "StandardOutput=append:%s\n", opts.LogPath)
		fmt.Fprintf(&b, "StandardError=append:%s\n", opts.LogPath)
	}
	if opts.KeepAlive {
		b.WriteString("Restart=always\n")
		b.WriteString("RestartSec=3\n")
	}
	b.WriteString("\n[Install]\n")
	b.WriteString("WantedBy=default.target\n")
	return b.String(), nil
}

// DaemonInstalled reports whether a system daemon definition file is installed on the host.
func DaemonInstalled(label string) bool {
	if runtime.GOOS == "linux" {
		_, err := os.Stat(filepath.Join(SystemdSystemDir, systemdServiceName(label)))
		return err == nil
	}
	_, err := os.Stat(filepath.Join(LaunchDaemonsDir, label+".plist"))
	return err == nil
}

// UserAgentInstalled reports whether the current user's service definition file is installed.
func UserAgentInstalled(label string) bool {
	_, err := os.Stat(LaunchAgentPath(label))
	return err == nil
}

func systemdDaemonLoaded(label string) bool {
	for _, unit := range []string{systemdServiceName(label), systemdTimerName(label), systemdPathName(label)} {
		if _, err := runCmdTimeout(nil, "systemctl", "is-active", "--quiet", unit); err == nil {
			return true
		}
	}
	return false
}

func systemdRestartService(label string) error {
	unit := systemdServiceName(label)
	_, stderrStr, rc, err := Sudo(false, "systemctl", "restart", unit)
	if err != nil || rc != 0 {
		return fmt.Errorf("systemctl restart %s failed: %w (%s)", unit, err, strings.TrimSpace(stderrStr))
	}
	return nil
}

func systemdReloadService(label string) error {
	unit := systemdServiceName(label)
	_, stderrStr, rc, err := Sudo(false, "systemctl", "kill", "-s", "HUP", unit)
	if err != nil || rc != 0 {
		return fmt.Errorf("systemctl kill -s HUP %s failed: %w (%s)", unit, err, strings.TrimSpace(stderrStr))
	}
	return nil
}

func removeRootUnitIfExists(path string) (bool, error) {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return false, nil
	}
	if IsRoot() {
		return true, os.Remove(path)
	}
	_, stderrStr, rc, err := Sudo(false, "rm", "-f", path)
	if err != nil || rc != 0 {
		return false, fmt.Errorf("remove %s failed: %w (%s)", path, err, strings.TrimSpace(stderrStr))
	}
	return true, nil
}

func ensureSystemdLogDir(logPath string) {
	if logPath == "" {
		return
	}
	dir := filepath.Dir(logPath)
	if _, err := os.Stat(dir); err == nil {
		return
	}
	if IsRoot() {
		_ = os.MkdirAll(dir, 0o755)
		return
	}
	_, _, _, _ = Sudo(false, "mkdir", "-p", dir)
}

func writeSystemdUnits(opts DaemonOpts) (bool, error) {
	svcUnit, err := BuildSystemdServiceUnit(opts)
	if err != nil {
		return false, err
	}
	ensureSystemdLogDir(opts.LogPath)

	changed := false
	svcPath := filepath.Join(SystemdSystemDir, systemdServiceName(opts.Label))
	c, err := WriteRootFile(svcPath, svcUnit, 0o644)
	if err != nil {
		return false, err
	}
	changed = changed || c

	timerPath := filepath.Join(SystemdSystemDir, systemdTimerName(opts.Label))
	if opts.Interval > 0 {
		c, err = WriteRootFile(timerPath, BuildSystemdTimerUnit(opts), 0o644)
		if err != nil {
			return false, err
		}
		changed = changed || c
	} else {
		c, err = removeRootUnitIfExists(timerPath)
		if err != nil {
			return false, err
		}
		changed = changed || c
	}

	pathUnitPath := filepath.Join(SystemdSystemDir, systemdPathName(opts.Label))
	if len(opts.WatchPaths) > 0 {
		for _, wp := range opts.WatchPaths {
			if err := rejectSystemdNewlines("WatchPaths", wp); err != nil {
				return false, err
			}
		}
		c, err = WriteRootFile(pathUnitPath, BuildSystemdPathUnit(opts), 0o644)
		if err != nil {
			return false, err
		}
		changed = changed || c
	} else {
		c, err = removeRootUnitIfExists(pathUnitPath)
		if err != nil {
			return false, err
		}
		changed = changed || c
	}
	return changed, nil
}

func installSystemdDaemon(opts DaemonOpts) error {
	if _, err := writeSystemdUnits(opts); err != nil {
		return err
	}
	if opts.ReloadDetached {
		return reloadSystemdDaemonDetached(opts.Label, opts.KeepAlive, opts.Interval > 0, len(opts.WatchPaths) > 0)
	}
	if _, stderrStr, rc, err := Sudo(false, "systemctl", "daemon-reload"); err != nil || rc != 0 {
		return fmt.Errorf("systemctl daemon-reload failed: %w (%s)", err, strings.TrimSpace(stderrStr))
	}
	return activateSystemdUnits(opts.Label, opts.KeepAlive, opts.Interval > 0, len(opts.WatchPaths) > 0)
}

func activateSystemdUnits(label string, keepAlive, hasTimer, hasPath bool) error {
	if hasTimer {
		timer := systemdTimerName(label)
		if _, stderrStr, rc, err := Sudo(false, "systemctl", "enable", "--now", timer); err != nil || rc != 0 {
			return fmt.Errorf("systemctl enable --now %s failed: %w (%s)", timer, err, strings.TrimSpace(stderrStr))
		}
		_, _, _, _ = Sudo(false, "systemctl", "restart", timer)
	}
	if hasPath {
		pathUnit := systemdPathName(label)
		if _, stderrStr, rc, err := Sudo(false, "systemctl", "enable", "--now", pathUnit); err != nil || rc != 0 {
			return fmt.Errorf("systemctl enable --now %s failed: %w (%s)", pathUnit, err, strings.TrimSpace(stderrStr))
		}
		_, _, _, _ = Sudo(false, "systemctl", "restart", pathUnit)
	}
	if keepAlive || (!hasTimer && !hasPath) {
		svc := systemdServiceName(label)
		_, _, _, _ = Sudo(false, "systemctl", "enable", svc)
		if _, stderrStr, rc, err := Sudo(false, "systemctl", "restart", svc); err != nil || rc != 0 {
			return fmt.Errorf("systemctl restart %s failed: %w (%s)", svc, err, strings.TrimSpace(stderrStr))
		}
	}
	return nil
}

func reloadSystemdDaemonDetached(label string, keepAlive, hasTimer, hasPath bool) error {
	if err := validateSystemdLabel(label); err != nil {
		return err
	}
	var script strings.Builder
	script.WriteString("sleep 1\nsystemctl daemon-reload\n")
	posArgs := []string{"_"}
	addUnit := func(enableNow bool, unit string) {
		posArgs = append(posArgs, unit)
		idx := len(posArgs) - 1
		if enableNow {
			fmt.Fprintf(&script, "systemctl enable --now \"$%d\" >/dev/null 2>&1 || true\n", idx)
		} else {
			fmt.Fprintf(&script, "systemctl enable \"$%d\" >/dev/null 2>&1 || true\n", idx)
		}
		fmt.Fprintf(&script, "systemctl restart \"$%d\" >/dev/null 2>&1 || true\n", idx)
	}
	if hasTimer {
		addUnit(true, systemdTimerName(label))
	}
	if hasPath {
		addUnit(true, systemdPathName(label))
	}
	if keepAlive || (!hasTimer && !hasPath) {
		addUnit(false, systemdServiceName(label))
	}
	shArgs := append([]string{"-c", script.String()}, posArgs...)
	var name string
	var args []string
	if IsRoot() {
		name = "sh"
		args = shArgs
	} else {
		name = "sudo"
		args = append([]string{"sh"}, shArgs...)
	}
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd.Start()
}

func systemdStartDaemon(label string) error {
	svcPath := filepath.Join(SystemdSystemDir, systemdServiceName(label))
	if _, err := os.Stat(svcPath); err != nil {
		return fmt.Errorf("systemd unit %s is not installed (%s)", label, svcPath)
	}
	_, _, _, _ = Sudo(false, "systemctl", "daemon-reload")
	hasTimer := fileExists(filepath.Join(SystemdSystemDir, systemdTimerName(label)))
	hasPath := fileExists(filepath.Join(SystemdSystemDir, systemdPathName(label)))
	return activateSystemdUnits(label, !hasTimer && !hasPath, hasTimer, hasPath)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func systemdStopDaemon(label string) error {
	for _, unit := range []string{systemdPathName(label), systemdTimerName(label), systemdServiceName(label)} {
		if _, err := runCmdTimeout(nil, "systemctl", "is-active", "--quiet", unit); err != nil {
			continue
		}
		_, stderrStr, rc, err := Sudo(false, "systemctl", "stop", unit)
		if err != nil || rc != 0 {
			if _, checkErr := runCmdTimeout(nil, "systemctl", "is-active", "--quiet", unit); checkErr == nil {
				return fmt.Errorf("systemctl stop %s failed: %w (%s)", unit, err, strings.TrimSpace(stderrStr))
			}
		}
	}
	return nil
}

func systemdUninstallDaemon(label string) error {
	if err := systemdStopDaemon(label); err != nil {
		return err
	}
	for _, unit := range []string{systemdPathName(label), systemdTimerName(label), systemdServiceName(label)} {
		_, _, _, _ = Sudo(false, "systemctl", "disable", unit)
		if _, err := removeRootUnitIfExists(filepath.Join(SystemdSystemDir, unit)); err != nil {
			return err
		}
	}
	_, _, _, _ = Sudo(false, "systemctl", "daemon-reload")
	return nil
}

func systemdUserEnvForUID(uid int) map[string]string {
	runtimeDir := cmp.Or(os.Getenv("XDG_RUNTIME_DIR"), fmt.Sprintf("/run/user/%d", uid))
	dbusAddr := cmp.Or(os.Getenv("DBUS_SESSION_BUS_ADDRESS"), fmt.Sprintf("unix:path=%s/bus", runtimeDir))
	return map[string]string{
		"XDG_RUNTIME_DIR":          runtimeDir,
		"DBUS_SESSION_BUS_ADDRESS": dbusAddr,
	}
}

func systemdUserEnvSlice() []string {
	env := os.Environ()
	for k, v := range systemdUserEnvForUID(os.Getuid()) {
		if os.Getenv(k) == "" {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func runSystemctlUser(owner string, args ...string) ([]byte, error) {
	fullArgs := append([]string{"--user"}, args...)
	if owner != "" && owner != "root" && IsRoot() {
		uid, _, err := paths.LookupUIDGID(owner)
		if err != nil {
			return nil, err
		}
		out, errOut, rErr := RunAsOwner(owner, "", systemdUserEnvForUID(uid), defaultCmdTimeout, "systemctl", fullArgs...)
		return []byte(out + errOut), rErr
	}
	return runCmdTimeout(systemdUserEnvSlice(), "systemctl", fullArgs...)
}

func systemdUserAgentLoaded(label string) bool {
	_, err := runSystemctlUser("", "is-active", "--quiet", systemdServiceName(label))
	return err == nil
}

func systemdInstallUserAgent(opts AgentOpts) error {
	home := resolveCurrentHome()
	if opts.Shell == "" {
		opts.Shell = paths.ResolveUserShell(context.Background(), "")
	}
	if opts.PathEnv == "" {
		if probed, pErr := paths.LoginShellPath(context.Background(), opts.Shell, home, ""); pErr == nil && probed != "" {
			opts.PathEnv = probed
		} else {
			opts.PathEnv = os.Getenv("PATH")
		}
	}
	unit, err := BuildSystemdUserUnit(opts)
	if err != nil {
		return err
	}
	unitPath := LaunchAgentPath(opts.Label)
	if _, err := paths.WriteFileAtomic(unitPath, []byte(unit), 0o644, nil, nil); err != nil {
		return err
	}
	if opts.LogPath != "" {
		if err := os.MkdirAll(filepath.Dir(opts.LogPath), 0o755); err != nil {
			return err
		}
	}
	if out, err := runSystemctlUser("", "daemon-reload"); err != nil {
		return fmt.Errorf("systemctl --user daemon-reload failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	svc := systemdServiceName(opts.Label)
	_, _ = runSystemctlUser("", "enable", svc)
	if out, err := runSystemctlUser("", "restart", svc); err != nil {
		return fmt.Errorf("systemctl --user restart %s failed: %w (%s)", svc, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func systemdStartUserAgent(label string) error {
	unitPath := LaunchAgentPath(label)
	if _, err := os.Stat(unitPath); err != nil && !systemdUserAgentLoaded(label) {
		return fmt.Errorf("systemd user service %s is not installed (%s)", label, unitPath)
	}
	svc := systemdServiceName(label)
	if out, err := runSystemctlUser("", "restart", svc); err != nil {
		return fmt.Errorf("systemctl --user restart %s failed: %w (%s)", svc, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func systemdStopUserAgent(label string) error {
	if !systemdUserAgentLoaded(label) {
		return nil
	}
	svc := systemdServiceName(label)
	if out, err := runSystemctlUser("", "stop", svc); err != nil && systemdUserAgentLoaded(label) {
		return fmt.Errorf("systemctl --user stop %s failed: %w (%s)", svc, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func systemdUninstallUserAgent(label string) error {
	if err := systemdStopUserAgent(label); err != nil {
		return err
	}
	_, _ = runSystemctlUser("", "disable", systemdServiceName(label))
	unitPath := LaunchAgentPath(label)
	if err := os.Remove(unitPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	_, _ = runSystemctlUser("", "daemon-reload")
	return nil
}

func systemdUninstallUserAgentForOwner(owner, label string) (bool, error) {
	if owner == "" || owner == "root" || label == "" {
		return false, nil
	}
	home := paths.HomeForUser(owner)
	if home == "" {
		return false, nil
	}
	unitPath := filepath.Join(home, ".config", "systemd", "user", systemdServiceName(label))
	_, statErr := os.Stat(unitPath)
	svc := systemdServiceName(label)
	loaded := false
	if _, err := runSystemctlUser(owner, "is-active", "--quiet", svc); err == nil {
		loaded = true
		_, _ = runSystemctlUser(owner, "stop", svc)
	}
	_, _ = runSystemctlUser(owner, "disable", svc)
	if statErr != nil && !loaded {
		return false, nil
	}
	if err := os.Remove(unitPath); err != nil && !os.IsNotExist(err) {
		return loaded, err
	}
	_, _ = runSystemctlUser(owner, "daemon-reload")
	return true, nil
}

func parseSystemctlMainPID(out string) int {
	pid, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

func systemdJobOlderThan(userMode bool, owner, label, binPath string) bool {
	fi, err := os.Stat(binPath)
	if err != nil {
		return false
	}
	svc := systemdServiceName(label)
	var out []byte
	if userMode {
		out, err = runSystemctlUser(owner, "show", "-p", "MainPID", "--value", svc)
	} else {
		out, err = runCmdTimeout(nil, "systemctl", "show", "-p", "MainPID", "--value", svc)
	}
	if err != nil {
		return false
	}
	pid := parseSystemctlMainPID(string(out))
	if pid <= 0 {
		return false
	}
	psOut, err := runCmdTimeout(append(os.Environ(), "LC_ALL=C"), "ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	if err != nil {
		return false
	}
	procStart, err := parseProcessStartTime(string(psOut))
	return err == nil && startedBeforeBinary(procStart, fi.ModTime())
}

func systemdRestartStaleUserAgent(owner, label, binPath string) (bool, error) {
	if owner == "" || owner == "root" || label == "" || binPath == "" {
		return false, nil
	}
	if !systemdJobOlderThan(true, owner, label, binPath) {
		return false, nil
	}
	svc := systemdServiceName(label)
	if out, err := runSystemctlUser(owner, "restart", svc); err != nil {
		return false, fmt.Errorf("systemctl --user restart %s failed: %w (%s)", svc, err, strings.TrimSpace(string(out)))
	}
	return true, nil
}
