//go:build darwin

package cli

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

func getUnixPeerPID(conn net.Conn) (int, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return 0, fmt.Errorf("expected UnixConn, got %T", conn)
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var pid int
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		pid, sockErr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	}); err != nil {
		return 0, err
	}
	if sockErr != nil {
		return 0, sockErr
	}
	return pid, nil
}

func extractPeerExePathDarwin(pid int) (string, error) {
	if pid <= 0 {
		return "", fmt.Errorf("invalid pid %d", pid)
	}
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return "", err
	}
	// kern.procargs2 starts with a 4-byte argc, followed immediately by the NUL-terminated executable path.
	if len(raw) <= 4 {
		return "", fmt.Errorf("truncated procargs2 for pid %d", pid)
	}
	data := raw[4:]
	for i, b := range data {
		if b == 0 {
			return string(data[:i]), nil
		}
	}
	return string(data), nil
}
