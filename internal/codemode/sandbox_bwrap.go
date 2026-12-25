package codemode

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
)

func findBwrapBinary() string {
	if p, err := exec.LookPath("bwrap"); err == nil {
		return p
	}
	for _, cand := range []string{"/usr/bin/bwrap", "/usr/local/bin/bwrap"} {
		if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
			return cand
		}
	}
	return ""
}

func isSystemDir(p string) bool {
	switch filepath.Clean(p) {
	case "", ".", "/", "/tmp", "/private/tmp", "/var", "/var/tmp", "/run", "/etc", "/usr", "/bin", "/lib", "/lib64", "/opt", "/home", "/Users":
		return true
	}
	return false
}

func buildBwrapArgs(opts LocalExecOpts, statFn func(string) (os.FileInfo, error)) []string {
	if statFn == nil {
		statFn = os.Stat
	}
	args := []string{
		"--die-with-parent",
		"--unshare-pid",
		"--unshare-ipc",
		"--unshare-uts",
		"--ro-bind", "/", "/",
		"--proc", "/proc",
		"--dev", "/dev",
		"--tmpfs", "/tmp",
	}
	if opts.Offline {
		args = append(args, "--unshare-net")
	}

	var maskedTmpfs []string
	addTmpfs := func(dir string) {
		clean := filepath.Clean(strings.TrimSpace(dir))
		if isSystemDir(clean) || slices.Contains(maskedTmpfs, clean) {
			return
		}
		maskedTmpfs = append(maskedTmpfs, clean)
		args = append(args, "--tmpfs", clean)
	}

	// Mask the entire StateRoot (top-level tokens, keys, SQLite DBs, and subdirs) before binding WorkDir.
	if sr := strings.TrimSpace(opts.StateRoot); sr != "" {
		for _, v := range appendResolvedPathVariants(nil, sr) {
			addTmpfs(v)
		}
	}

	// Mask runtime socket directories if they exist outside /tmp.
	var sockDirs []string
	if sock := strings.TrimSpace(opts.FleetRPCSock); sock != "" {
		sockDirs = appendResolvedPathVariants(sockDirs, filepath.Dir(sock))
	}
	if runDir := strings.TrimSpace(paths.AssistantRunDir()); runDir != "" {
		sockDirs = appendResolvedPathVariants(sockDirs, runDir)
	}
	for _, dir := range sockDirs {
		if fi, err := statFn(dir); err == nil && fi.IsDir() {
			addTmpfs(dir)
		}
	}

	// Mask sensitive user credential directories and files when present on the host.
	for _, home := range candidateHomeDirs(opts.StateRoot) {
		for _, sub := range sensitiveHomeSubdirs() {
			p := filepath.Join(home, sub)
			if fi, err := statFn(p); err == nil && fi.IsDir() {
				addTmpfs(p)
			}
		}
		for _, name := range sensitiveHomeFiles() {
			p := filepath.Join(home, name)
			if fi, err := statFn(p); err == nil && !fi.IsDir() {
				args = append(args, "--ro-bind", "/dev/null", p)
			}
		}
	}

	// Bind ephemeral WorkDir and BridgeSocket after secret shields so legitimate execution paths remain accessible.
	if opts.WorkDir != "" {
		args = append(args, "--bind", opts.WorkDir, opts.WorkDir, "--chdir", opts.WorkDir)
	}
	if opts.BridgeSocket != "" {
		args = append(args, "--bind", opts.BridgeSocket, opts.BridgeSocket)
	}
	args = append(args, "--")
	args = append(args, opts.Command...)
	return args
}

func (r *SeatbeltRunner) execLocalLinux(ctx context.Context, opts LocalExecOpts) (RawResult, error) {
	bwrapBin := findBwrapBinary()
	if bwrapBin == "" {
		return RawResult{}, &Error{Msg: "bubblewrap (`bwrap`) binary not found", Status: http.StatusServiceUnavailable}
	}
	if len(opts.Command) == 0 {
		return RawResult{}, &Error{Msg: "command is required", Status: http.StatusBadRequest}
	}
	args := buildBwrapArgs(opts, os.Stat)

	cmd := exec.CommandContext(ctx, bwrapBin, args...)
	cmd.Env = buildExecEnv(opts)
	stdout := &cappedBuffer{limit: DefaultOutputCapBytes}
	stderr := &cappedBuffer{limit: DefaultOutputCapBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			exitCode = ee.ExitCode()
		} else {
			return RawResult{}, err
		}
	}
	return RawResult{
		ExitCode:  exitCode,
		Stdout:    stdout.buf.String(),
		Stderr:    stderr.buf.String(),
		Truncated: stdout.truncated || stderr.truncated,
	}, nil
}
