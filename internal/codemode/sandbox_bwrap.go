package codemode

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"strings"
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

func (r *SeatbeltRunner) execLocalLinux(ctx context.Context, opts LocalExecOpts) (RawResult, error) {
	bwrapBin := findBwrapBinary()
	if bwrapBin == "" {
		return RawResult{}, &Error{Msg: "bubblewrap (`bwrap`) binary not found", Status: http.StatusServiceUnavailable}
	}
	if len(opts.Command) == 0 {
		return RawResult{}, &Error{Msg: "command is required", Status: http.StatusBadRequest}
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
	if opts.WorkDir != "" {
		args = append(args, "--bind", opts.WorkDir, opts.WorkDir, "--chdir", opts.WorkDir)
	}
	if opts.BridgeSocket != "" {
		args = append(args, "--bind", opts.BridgeSocket, opts.BridgeSocket)
	}
	for _, sub := range secretSubdirs() {
		if strings.TrimSpace(opts.StateRoot) != "" {
			args = append(args, "--tmpfs", opts.StateRoot+"/"+sub)
		}
	}
	args = append(args, "--")
	args = append(args, opts.Command...)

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
