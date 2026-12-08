package system

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
)

const (
	// ACLModeReadOnly grants read/list/execute access without modifying or deleting files.
	ACLModeReadOnly = "read_only"
	// ACLModeReadWrite grants full read/write/create/delete access within the granted path.
	ACLModeReadWrite = "read_write"
)

// ACLCmdRunner executes OS ACL commands (injectable for unit tests).
type ACLCmdRunner func(ctx context.Context, name string, args ...string) ([]byte, error)

// ACLManager manages macOS POSIX/NFSv4 ACL grants for the unprivileged assistant user.
type ACLManager struct {
	Run ACLCmdRunner
}

// NewACLManager returns an ACLManager using os/exec by default.
func NewACLManager() *ACLManager {
	return &ACLManager{}
}

func (m *ACLManager) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if m != nil && m.Run != nil {
		return m.Run(ctx, name, args...)
	}
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

// ExpandACLPath expands ~/... relative to ownerHome (if non-empty) and cleans the path.
func ExpandACLPath(ownerHome, rawPath string) string {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "~/") && strings.TrimSpace(ownerHome) != "" {
		trimmed = filepath.Join(ownerHome, trimmed[2:])
	} else if trimmed == "~" && strings.TrimSpace(ownerHome) != "" {
		trimmed = ownerHome
	}
	return filepath.Clean(trimmed)
}

// ValidateACLPath ensures rawPath is an explicit, non-sensitive directory/file safe for assistant ACL grants.
func ValidateACLPath(stateRoot, ownerHome, rawPath string) (string, error) {
	expanded := ExpandACLPath(ownerHome, rawPath)
	if expanded == "" || !filepath.IsAbs(expanded) {
		return "", fmt.Errorf("ACL path must be an absolute path (got %q)", rawPath)
	}
	clean := filepath.Clean(expanded)
	resolved := clean
	if r, err := filepath.EvalSymlinks(clean); err == nil && r != "" {
		resolved = r
	} else if dr, dErr := filepath.EvalSymlinks(filepath.Dir(clean)); dErr == nil && dr != "" {
		resolved = filepath.Join(dr, filepath.Base(clean))
	}

	homeClean := filepath.Clean(strings.TrimSpace(ownerHome))
	homeResolved := homeClean
	if homeClean != "" {
		if r, err := filepath.EvalSymlinks(homeClean); err == nil && r != "" {
			homeResolved = r
		}
	}

	// Reject broad system roots, /Users itself, and owner's entire home directory.
	if isProtectedACLRoot(clean, resolved) {
		return "", fmt.Errorf("refusing ACL grant on protected system path %q", rawPath)
	}
	if homeClean != "" && (clean == homeClean || (homeResolved != "" && resolved == homeResolved)) {
		return "", fmt.Errorf("refusing broad ACL grant on entire home directory %q; target a specific folder", rawPath)
	}

	for _, d := range sensitiveACLPaths(stateRoot, homeClean) {
		if matchesACLTargetOrChild(clean, resolved, d) {
			return "", fmt.Errorf("refusing ACL grant on sensitive/secret path %q", rawPath)
		}
	}
	return resolved, nil
}

func matchesACLTargetOrChild(clean, resolved, deniedPath string) bool {
	dRes := deniedPath
	if r, err := filepath.EvalSymlinks(deniedPath); err == nil && r != "" {
		dRes = r
	}
	isExactOrChild := func(candidate, root string) bool {
		return root != "" && (candidate == root || strings.HasPrefix(candidate, root+string(filepath.Separator)))
	}
	return isExactOrChild(clean, deniedPath) || isExactOrChild(resolved, deniedPath) ||
		isExactOrChild(clean, dRes) || isExactOrChild(resolved, dRes)
}

func isProtectedACLRoot(clean, resolved string) bool {
	for _, blockedRoot := range []string{"/", "/System", "/Library", "/Applications", "/Users", "/etc", "/private/etc", "/var/root", "/usr", "/bin", "/sbin"} {
		if clean == blockedRoot || resolved == blockedRoot {
			return true
		}
	}
	for _, treeRoot := range []string{"/System", "/private/etc", "/etc", "/var/root"} {
		if clean == treeRoot || strings.HasPrefix(clean, treeRoot+string(filepath.Separator)) ||
			resolved == treeRoot || strings.HasPrefix(resolved, treeRoot+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func sensitiveACLPaths(stateRoot, homeClean string) []string {
	var denied []string
	if strings.TrimSpace(stateRoot) != "" {
		denied = append(denied, filepath.Clean(stateRoot))
	}
	if homeClean != "" {
		for _, rel := range []string{
			".fleet", ".fleet-cache", ".ssh", ".gnupg", ".aws", ".kube",
			".netrc", ".git-credentials", ".npmrc", ".pypirc", ".docker",
			filepath.Join(".config", "gh"),
			filepath.Join("Library", "Keychains"),
			filepath.Join("Library", "Cookies"),
			filepath.Join("Library", "Application Support", "1Password"),
			filepath.Join("Library", "Group Containers"),
		} {
			denied = append(denied, filepath.Join(homeClean, rel))
		}
	}
	denied = append(denied, "/Library/Keychains")
	if neb := strings.TrimSpace(paths.NebulaEtc()); neb != "" {
		denied = append(denied, filepath.Clean(neb))
	}
	return denied
}

// ACLSpecString returns the macOS chmod +a entry string for username and mode.
func ACLSpecString(username, mode string) (string, error) {
	u := strings.TrimSpace(username)
	if u == "" {
		return "", fmt.Errorf("username is required")
	}
	switch mode {
	case ACLModeReadOnly:
		return fmt.Sprintf("user:%s allow read,execute,readattr,readextattr,readsecurity,file_inherit,directory_inherit", u), nil
	case ACLModeReadWrite:
		return fmt.Sprintf("user:%s allow read,write,append,execute,delete,delete_child,readattr,writeattr,readextattr,writeextattr,readsecurity,file_inherit,directory_inherit", u), nil
	default:
		return "", fmt.Errorf("invalid ACL mode %q (expected read_only or read_write)", mode)
	}
}

// ACLEntry describes a parsed ACE line from `ls -led`.
type ACLEntry struct {
	Index int
	Raw   string
}

// InspectPathACL lists parsed ACL entries for username on path via `ls -led`.
func (m *ACLManager) InspectPathACL(ctx context.Context, username, targetPath string) ([]ACLEntry, error) {
	out, err := m.run(ctx, "ls", "-led", targetPath)
	if err != nil {
		return nil, fmt.Errorf("ls -led %s failed: %w (%s)", targetPath, err, strings.TrimSpace(string(out)))
	}
	needle := "user:" + strings.TrimSpace(username) + " "
	var entries []ACLEntry
	for line := range strings.SplitSeq(string(out), "\n") {
		trimmed := strings.TrimSpace(line)
		idxStr, rest, ok := strings.Cut(trimmed, ":")
		if !ok {
			continue
		}
		idx, aErr := strconv.Atoi(strings.TrimSpace(idxStr))
		if aErr != nil {
			continue
		}
		body := strings.TrimSpace(rest)
		if username == "" || strings.HasPrefix(body, needle) {
			entries = append(entries, ACLEntry{Index: idx, Raw: body})
		}
	}
	return entries, nil
}

// GrantPathACL validates targetPath and applies the POSIX ACL for username (plus non-listing parent search traverse if needed).
func (m *ACLManager) GrantPathACL(ctx context.Context, username, ownerHome, stateRoot, rawPath, mode string) (string, error) {
	u := cmp.Or(strings.TrimSpace(username), paths.DefaultAssistantUser)
	target, err := ValidateACLPath(stateRoot, ownerHome, rawPath)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(target)
	if err != nil {
		return "", fmt.Errorf("target path %q unavailable: %w", target, err)
	}
	ace, err := ACLSpecString(u, mode)
	if err != nil {
		return "", err
	}
	if err := m.RevokePathACL(ctx, u, target); err != nil {
		return "", err
	}
	if err := m.ensureParentTraverse(ctx, u, ownerHome, target); err != nil {
		return "", err
	}
	var args []string
	if fi.IsDir() {
		args = []string{"-R", "+a", ace, target}
	} else {
		args = []string{"+a", ace, target}
	}
	if out, cErr := m.run(ctx, "chmod", args...); cErr != nil {
		return "", fmt.Errorf("chmod %s on %s failed: %w (%s)", strings.Join(args[:len(args)-1], " "), target, cErr, strings.TrimSpace(string(out)))
	}
	return target, nil
}

func (m *ACLManager) ensureParentTraverse(ctx context.Context, username, ownerHome, target string) error {
	cleanHome := strings.TrimSpace(ownerHome)
	if cleanHome == "" {
		return nil
	}
	if r, err := filepath.EvalSymlinks(cleanHome); err == nil && r != "" {
		cleanHome = r
	}
	if !strings.HasPrefix(target, cleanHome+string(filepath.Separator)) {
		return nil
	}
	var ancestors []string
	cur := filepath.Dir(target)
	for cur != "/" && cur != "." {
		ancestors = append(ancestors, cur)
		if cur == cleanHome {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	traverseACE := fmt.Sprintf("user:%s allow search", username)
	for _, dir := range ancestors {
		fi, err := os.Stat(dir)
		if err != nil || !fi.IsDir() {
			continue
		}
		// Add non-inheriting search traverse only when world-execute bit is off.
		if fi.Mode().Perm()&0o001 != 0 {
			continue
		}
		existing, _ := m.InspectPathACL(ctx, username, dir)
		if len(existing) > 0 {
			continue
		}
		if out, cErr := m.run(ctx, "chmod", "+a", traverseACE, dir); cErr != nil {
			return fmt.Errorf("grant search traverse on %s failed: %w (%s)", dir, cErr, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// RevokePathACL removes all ACEs matching username on targetPath (and recursively inside directories).
func (m *ACLManager) RevokePathACL(ctx context.Context, username, targetPath string) error {
	u := cmp.Or(strings.TrimSpace(username), paths.DefaultAssistantUser)
	clean := filepath.Clean(strings.TrimSpace(targetPath))
	if clean == "" {
		return fmt.Errorf("target path is required")
	}
	fi, err := os.Stat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	removeOn := func(p string) error {
		entries, iErr := m.InspectPathACL(ctx, u, p)
		if iErr != nil {
			return iErr
		}
		// Remove highest index first so lower ACE indices remain stable.
		for _, entrie := range slices.Backward(entries) {
			if out, cErr := m.run(ctx, "chmod", "-a#", strconv.Itoa(entrie.Index), p); cErr != nil {
				return fmt.Errorf("chmod -a# %d %s failed: %w (%s)", entrie.Index, p, cErr, strings.TrimSpace(string(out)))
			}
		}
		return nil
	}
	if !fi.IsDir() {
		return removeOn(clean)
	}
	return filepath.WalkDir(clean, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			if errors.Is(wErr, os.ErrNotExist) || errors.Is(wErr, os.ErrPermission) {
				return nil
			}
			return wErr
		}
		if d != nil && d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		return removeOn(p)
	})
}
