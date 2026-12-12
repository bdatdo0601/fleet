package system

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
)

const fleetResolverHeader = "# managed by fleet\n"

func isFleetManagedResolver(path string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return strings.HasPrefix(string(raw), fleetResolverHeader)
}

func removeRootFile(path string) error {
	err := os.Remove(path)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if !IsRoot() && errors.Is(err, os.ErrPermission) {
		_, stderrStr, rc, sErr := Sudo(false, "rm", "-f", path)
		if sErr != nil || rc != 0 {
			return fmt.Errorf("remove %s failed: %w (%s)", path, sErr, strings.TrimSpace(stderrStr))
		}
		return nil
	}
	return err
}

func ensureRootDir(dir string) error {
	err := os.MkdirAll(dir, 0o755)
	if err == nil {
		return nil
	}
	if !IsRoot() && errors.Is(err, os.ErrPermission) {
		_, stderrStr, rc, sErr := Sudo(false, "mkdir", "-p", dir)
		if sErr != nil || rc != 0 {
			return fmt.Errorf("mkdir %s failed: %w (%s)", dir, sErr, strings.TrimSpace(stderrStr))
		}
		return nil
	}
	return err
}

func cleanupStaleResolvers(resolverDir, keepName string) (bool, error) {
	entries, err := os.ReadDir(resolverDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	removed := false
	for _, ent := range entries {
		if ent.IsDir() || ent.Name() == keepName {
			continue
		}
		full := filepath.Join(resolverDir, ent.Name())
		if !isFleetManagedResolver(full) {
			continue
		}
		if err := removeRootFile(full); err != nil {
			return removed, err
		}
		removed = true
	}
	return removed, nil
}

// SyncMacResolver creates or removes the fleet-managed macOS /etc/resolver/<domain> split-DNS file.
// Files in resolverDir that do not begin with "# managed by fleet\n" are never modified or removed.
func SyncMacResolver(resolverDir, domain, nameserver string) (bool, string, error) {
	if resolverDir == "" {
		return false, "", errors.New("resolver directory is required")
	}
	if strings.TrimSpace(domain) == "" {
		removed, err := cleanupStaleResolvers(resolverDir, "")
		if err != nil {
			return false, "", err
		}
		if removed {
			return true, "removed fleet resolver", nil
		}
		return false, "", nil
	}
	norm, err := tlsdns.NormalizeDomain(domain)
	if err != nil {
		return false, "", err
	}
	if strings.TrimSpace(nameserver) == "" {
		return false, "", errors.New("nameserver is required")
	}
	if err := ensureRootDir(resolverDir); err != nil {
		return false, "", err
	}
	target := filepath.Join(resolverDir, norm)
	if _, statErr := os.Stat(target); statErr == nil {
		if !isFleetManagedResolver(target) {
			return false, "", fmt.Errorf("refusing to overwrite non-fleet resolver %s", target)
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return false, "", statErr
	}
	content := fmt.Sprintf("%snameserver %s\n", fleetResolverHeader, strings.TrimSpace(nameserver))
	var wrote bool
	if IsRoot() || resolverDir == paths.ResolverDir {
		wrote, err = WriteRootFile(target, content, 0o644)
	} else {
		wrote, err = paths.WriteFileAtomic(target, []byte(content), 0o644, nil, nil)
	}
	if err != nil {
		return false, "", err
	}
	removed, err := cleanupStaleResolvers(resolverDir, norm)
	if err != nil {
		return wrote, "", err
	}
	if wrote {
		return true, fmt.Sprintf("resolver(%s)", norm), nil
	}
	if removed {
		return true, "cleaned stale resolver", nil
	}
	return false, "", nil
}

type resolverCmdFn func(args ...string) (string, error)

func detectNebulaInterface() string {
	meshPrefix, err := netip.ParsePrefix(paths.MeshCIDR)
	if err != nil {
		return ""
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifc := range ifaces {
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			addr, ok := netip.AddrFromSlice(ipNet.IP)
			if ok && meshPrefix.Contains(addr.Unmap()) {
				return ifc.Name
			}
		}
	}
	return ""
}

func sudoResolverCmd(args ...string) (string, error) {
	stdoutStr, stderrStr, rc, err := Sudo(false, args...)
	if err != nil || rc != 0 {
		msg := strings.TrimSpace(stderrStr)
		if msg == "" {
			msg = strings.TrimSpace(stdoutStr)
		}
		if err != nil {
			return stdoutStr, fmt.Errorf("%s failed: %w (%s)", strings.Join(args, " "), err, msg)
		}
		return stdoutStr, fmt.Errorf("%s failed (exit %d: %s)", strings.Join(args, " "), rc, msg)
	}
	return stdoutStr, nil
}

func syncLinuxResolver(domain, nameserver string, ifaceFn func() string, hasResolvedFn func() bool, runFn resolverCmdFn) (bool, string, error) {
	if !hasResolvedFn() {
		return false, "", nil
	}
	iface := ifaceFn()
	if iface == "" {
		return false, "", nil
	}
	if strings.TrimSpace(domain) == "" {
		if _, err := runFn("resolvectl", "revert", iface); err != nil {
			return false, "", err
		}
		return true, fmt.Sprintf("reverted systemd-resolved(%s)", iface), nil
	}
	norm, err := tlsdns.NormalizeDomain(domain)
	if err != nil {
		return false, "", err
	}
	ns := strings.TrimSpace(nameserver)
	if ns == "" {
		return false, "", errors.New("nameserver is required")
	}
	if _, err := runFn("resolvectl", "dns", iface, ns); err != nil {
		return false, "", err
	}
	if _, err := runFn("resolvectl", "domain", iface, "~"+norm); err != nil {
		return false, "", err
	}
	return true, fmt.Sprintf("systemd-resolved(%s->%s)", norm, iface), nil
}

func linuxResolvedAvailable() bool {
	if _, err := exec.LookPath("resolvectl"); err != nil {
		return false
	}
	_, err := runCmdTimeout(nil, "systemctl", "is-active", "--quiet", "systemd-resolved")
	return err == nil
}

// SyncLocalResolver configures host split-DNS for domain -> nameserver (macOS /etc/resolver or Linux systemd-resolved).
func SyncLocalResolver(domain, nameserver string) (bool, string, error) {
	if runtime.GOOS == "linux" {
		return syncLinuxResolver(domain, nameserver, detectNebulaInterface, linuxResolvedAvailable, sudoResolverCmd)
	}
	return SyncMacResolver(paths.ResolverDir, domain, nameserver)
}

// LocalResolverStatus summarizes local split-DNS state for `fleet tls status`.
func LocalResolverStatus(domain string) (label, detail string, present bool) {
	if runtime.GOOS == "linux" {
		if !linuxResolvedAvailable() {
			return "linux resolver", "systemd-resolved inactive (mesh clients can still query 10.213.0.1:53)", false
		}
		iface := detectNebulaInterface()
		if iface == "" {
			return "linux resolver", "nebula interface not up", false
		}
		out, err := runCmdTimeout(nil, "resolvectl", "domain", iface)
		if err == nil && strings.Contains(string(out), "~"+domain) {
			return "linux resolver", fmt.Sprintf("systemd-resolved %s (~%s -> %s)", iface, domain, paths.LighthouseIP), true
		}
		return "linux resolver", fmt.Sprintf("systemd-resolved %s missing ~%s (run `sudo fleet sync`)", iface, domain), false
	}
	path := filepath.Join(paths.ResolverDir, domain)
	if _, err := os.Stat(path); err == nil {
		return "mac resolver", path + " present", true
	}
	return "mac resolver", path + " missing (run `sudo fleet sync`)", false
}
