package assistant

import (
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
)

func normalizeHostAccessConfig(h HostAccessConfig) HostAccessConfig {
	if h.ExecTimeoutSec <= 0 {
		h.ExecTimeoutSec = DefaultHostExecTimeoutSec
	} else {
		h.ExecTimeoutSec = min(max(h.ExecTimeoutSec, 1), MaxHostExecTimeoutSec)
	}
	h.AllowedReadCommands = normalizeStringList(h.AllowedReadCommands)
	if len(h.Paths) > 0 {
		out := make([]HostPathMount, 0, len(h.Paths))
		for _, m := range h.Paths {
			m.Name = strings.ToLower(strings.TrimSpace(m.Name))
			m.Path = strings.TrimSpace(m.Path)
			mode := strings.ToLower(strings.TrimSpace(m.Mode))
			switch mode {
			case "", "ro", HostPathModeReadOnly:
				m.Mode = HostPathModeReadOnly
			case "rw", HostPathModeReadWrite:
				m.Mode = HostPathModeReadWrite
			default:
				m.Mode = mode
			}
			m.Include = normalizeStringList(m.Include)
			out = append(out, m)
		}
		h.Paths = out
	}
	return h
}

func copyHostAccessConfig(h HostAccessConfig) HostAccessConfig {
	cp := normalizeHostAccessConfig(h)
	if len(cp.AllowedReadCommands) > 0 {
		cp.AllowedReadCommands = append([]string(nil), cp.AllowedReadCommands...)
	}
	if len(cp.Paths) > 0 {
		pathsCopy := make([]HostPathMount, len(cp.Paths))
		for i, m := range cp.Paths {
			pathsCopy[i] = m
			if len(m.Include) > 0 {
				pathsCopy[i].Include = append([]string(nil), m.Include...)
			}
		}
		cp.Paths = pathsCopy
	}
	return cp
}

// ValidateHostAccessConfig validates host_access mounts, modes, globs, and command allowlists.
func ValidateHostAccessConfig(h HostAccessConfig, stateRoot string) error {
	h = normalizeHostAccessConfig(h)
	for _, cmd := range h.AllowedReadCommands {
		if !hostReadCmdRE.MatchString(cmd) {
			return newErr(fmt.Sprintf("invalid host_access.allowed_read_commands entry %q", cmd), http.StatusBadRequest)
		}
	}
	seen := make(map[string]struct{}, len(h.Paths))
	denied := hostDeniedPaths(stateRoot)
	for _, m := range h.Paths {
		if !vaultNameRE.MatchString(m.Name) {
			return newErr(fmt.Sprintf("invalid host_access path name %q (must match [a-z0-9][a-z0-9_-]*)", m.Name), http.StatusBadRequest)
		}
		if _, dup := seen[m.Name]; dup {
			return newErr(fmt.Sprintf("duplicate host_access path name %q", m.Name), http.StatusBadRequest)
		}
		seen[m.Name] = struct{}{}
		if m.Path == "" {
			return newErr(fmt.Sprintf("host_access path %q requires a directory path", m.Name), http.StatusBadRequest)
		}
		if m.Mode != HostPathModeReadOnly && m.Mode != HostPathModeReadWrite {
			return newErr(fmt.Sprintf("host_access path %q invalid mode %q (expected %s or %s)", m.Name, m.Mode, HostPathModeReadOnly, HostPathModeReadWrite), http.StatusBadRequest)
		}
		resolved := ResolveVaultRoot(m.Path, "")
		if resolved == "/" {
			return newErr(fmt.Sprintf("host_access path %q cannot mount filesystem root /", m.Name), http.StatusBadRequest)
		}
		if isDeniedHostPath(resolved, denied) {
			return newErr(fmt.Sprintf("host_access path %q (%s) points to a protected secret location", m.Name, m.Path), http.StatusForbidden)
		}
		for _, pat := range m.Include {
			if _, err := filepath.Match(pat, "sample.txt"); err != nil {
				return newErr(fmt.Sprintf("host_access path %q invalid include glob %q: %v", m.Name, pat, err), http.StatusBadRequest)
			}
		}
	}
	return nil
}
