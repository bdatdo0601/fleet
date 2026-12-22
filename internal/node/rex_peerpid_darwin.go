//go:build darwin

package node

import (
	"fmt"
	"net"
	"strings"

	"golang.org/x/sys/unix"
)

const rexAppBundlePrefix = "/Applications/Rex.app/"

func checkRexAppPeer(conn net.Conn) error {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return fmt.Errorf("expected UnixConn, got %T", conn)
	}
	raw, err := uc.SyscallConn()
	if err != nil {
		return err
	}
	var pid int
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		pid, sockErr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	}); err != nil {
		return err
	}
	if sockErr != nil {
		return sockErr
	}
	if pid <= 0 {
		return fmt.Errorf("invalid peer pid %d", pid)
	}
	buf, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return err
	}
	// kern.procargs2 starts with a 4-byte argc, followed immediately by the NUL-terminated executable path.
	if len(buf) <= 4 {
		return fmt.Errorf("truncated procargs2 for pid %d", pid)
	}
	data := buf[4:]
	exe := string(data)
	for i, b := range data {
		if b == 0 {
			exe = string(data[:i])
			break
		}
	}
	if !strings.HasPrefix(exe, rexAppBundlePrefix) {
		return fmt.Errorf("peer pid %d (%s) is not under %s", pid, exe, rexAppBundlePrefix)
	}
	return nil
}
