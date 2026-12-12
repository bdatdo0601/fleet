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
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
)

var validACLUsernameRe = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// ValidateACLUsername ensures a POSIX ACL target username contains only safe identifier characters.
func ValidateACLUsername(username string) (string, error) {
	u := strings.TrimSpace(username)
	if !validACLUsernameRe.MatchString(u) || strings.HasPrefix(u, "-") || u == "." || u == ".." {
		return "", fmt.Errorf("invalid ACL username %q", username)
	}
	return u, nil
}

const (
	// ACLModeReadOnly grants read/list/execute access without modifying or deleting files.
	ACLModeReadOnly = "read_only"
	// ACLModeReadWrite grants full read/write/create/delete access within the granted path.
	ACLModeReadWrite = "read_write"
)

// ACLCmdRunner executes OS ACL commands (injectable for unit tests).
type ACLCmdRunner func(ctx context.Context, name string, args ...string) ([]byte, error)

// ACLManager manages POSIX/NFSv4 ACL grants for the unprivileged assistant user.
type ACLManager struct {
	Run  ACLCmdRunner
	GOOS string // overrides runtime.GOOS in tests
}

func (m *ACLManager) targetOS() string {
	if m != nil && strings.TrimSpace(m.GOOS) != "" {
		return m.GOOS
	}
	return runtime.GOOS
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
	if isProtectedACLRoot(stateRoot, clean, resolved) {
		return "", fmt.Errorf("refusing ACL grant on protected system path %q", rawPath)
	}
	if homeClean != "" && (aclPathEqual(clean, homeClean) || (homeResolved != "" && aclPathEqual(resolved, homeResolved))) {
		return "", fmt.Errorf("refusing broad ACL grant on entire home directory %q; target a specific folder", rawPath)
	}

	for _, d := range sensitiveACLPaths(stateRoot, homeClean) {
		if matchesACLConflict(clean, resolved, d) {
			return "", fmt.Errorf("refusing ACL grant on sensitive/secret path %q", rawPath)
		}
	}
	return resolved, nil
}

func normalizeACLComparePath(p string) string {
	clean := filepath.Clean(strings.TrimSpace(p))
	if runtime.GOOS == "darwin" {
		return strings.ToLower(clean)
	}
	return clean
}

func aclPathEqual(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	return normalizeACLComparePath(a) == normalizeACLComparePath(b)
}

func aclPathEqualOrUnder(candidate, root string) bool {
	if strings.TrimSpace(candidate) == "" || strings.TrimSpace(root) == "" {
		return false
	}
	candNorm := normalizeACLComparePath(candidate)
	rootNorm := normalizeACLComparePath(root)
	if candNorm == rootNorm {
		return true
	}
	rel, err := filepath.Rel(rootNorm, candNorm)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func matchesACLConflict(clean, resolved, deniedPath string) bool {
	dClean := filepath.Clean(strings.TrimSpace(deniedPath))
	dRes := dClean
	if r, err := filepath.EvalSymlinks(dClean); err == nil && r != "" {
		dRes = r
	} else if dr, dErr := filepath.EvalSymlinks(filepath.Dir(dClean)); dErr == nil && dr != "" {
		dRes = filepath.Join(dr, filepath.Base(dClean))
	}
	// Block paths equal to, inside, OR an ancestor of a sensitive path (since chmod -R +a recurses).
	return aclPathEqualOrUnder(clean, dClean) || aclPathEqualOrUnder(resolved, dClean) ||
		aclPathEqualOrUnder(clean, dRes) || aclPathEqualOrUnder(resolved, dRes) ||
		aclPathEqualOrUnder(dClean, clean) || aclPathEqualOrUnder(dClean, resolved) ||
		aclPathEqualOrUnder(dRes, clean) || aclPathEqualOrUnder(dRes, resolved)
}

func isProtectedACLRoot(stateRoot, clean, resolved string) bool {
	for _, blockedRoot := range []string{"/", "/Applications", "/Users", "/home"} {
		if aclPathEqual(clean, blockedRoot) || aclPathEqual(resolved, blockedRoot) {
			return true
		}
	}
	if withinEphemeralTestTempRoot(stateRoot, clean, resolved) {
		return false
	}
	for _, treeRoot := range []string{"/System", "/Library", "/usr", "/bin", "/sbin", "/private", "/var", "/etc", "/root", "/proc", "/sys", "/dev", "/boot"} {
		if aclPathEqualOrUnder(clean, treeRoot) || aclPathEqualOrUnder(resolved, treeRoot) {
			return true
		}
	}
	return false
}

func resolveACLPath(p string) string {
	clean := filepath.Clean(strings.TrimSpace(p))
	if clean == "" {
		return ""
	}
	if r, err := filepath.EvalSymlinks(clean); err == nil && r != "" {
		return r
	}
	cur := clean
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if r, err := filepath.EvalSymlinks(cur); err == nil && r != "" {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, r)
			for _, t := range slices.Backward(tail) {
				parts = append(parts, t)
			}
			return filepath.Join(parts...)
		}
	}
	return clean
}

// withinEphemeralTestTempRoot permits Go test suites on darwin (where t.TempDir resolves under
// /private/var/folders/<id>/T) ONLY when stateRoot itself was created in that same test temp subdir.
// Real owner stateRoots (~/.fleet) never live under os.TempDir, so production /var and /private remain blocked.
func withinEphemeralTestTempRoot(stateRoot, clean, resolved string) bool {
	if runtime.GOOS != "darwin" || strings.TrimSpace(stateRoot) == "" {
		return false
	}
	sysTmp := filepath.Clean(os.TempDir())
	if sysTmp == "" || sysTmp == "/" {
		return false
	}
	resTmp := resolveACLPath(sysTmp)
	stRes := resolveACLPath(stateRoot)
	relSt, err := filepath.Rel(normalizeACLComparePath(resTmp), normalizeACLComparePath(stRes))
	if err != nil || relSt == "." || relSt == ".." || strings.HasPrefix(relSt, ".."+string(filepath.Separator)) {
		return false
	}
	firstComp, _, _ := strings.Cut(relSt, string(filepath.Separator))
	if firstComp == "" || firstComp == "." || firstComp == ".." {
		return false
	}
	runRoot := filepath.Join(resTmp, firstComp)
	return (aclPathEqualOrUnder(clean, runRoot) || aclPathEqualOrUnder(resolved, runRoot)) &&
		!aclPathEqual(clean, resTmp) && !aclPathEqual(resolved, resTmp)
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
	denied = append(denied, "/Library/Keychains", "/etc/shadow")
	if neb := strings.TrimSpace(paths.NebulaEtc()); neb != "" {
		denied = append(denied, filepath.Clean(neb))
	}
	return denied
}

// ACLSpecString returns the macOS chmod +a entry string for username and mode.
func ACLSpecString(username, mode string) (string, error) {
	u, err := ValidateACLUsername(username)
	if err != nil {
		return "", err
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

// InspectPathACL lists parsed ACL entries for username on path.
func (m *ACLManager) InspectPathACL(ctx context.Context, username, targetPath string) ([]ACLEntry, error) {
	cleanUser := strings.TrimSpace(username)
	if cleanUser != "" {
		var err error
		cleanUser, err = ValidateACLUsername(cleanUser)
		if err != nil {
			return nil, err
		}
	}
	if m.targetOS() == "linux" {
		return m.inspectLinuxPathACL(ctx, cleanUser, targetPath)
	}
	out, err := m.run(ctx, "ls", "-led", "--", targetPath)
	if err != nil {
		return nil, fmt.Errorf("ls -led %s failed: %w (%s)", targetPath, err, strings.TrimSpace(string(out)))
	}
	needle := "user:" + cleanUser + " "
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
		if cleanUser == "" || strings.HasPrefix(body, needle) {
			entries = append(entries, ACLEntry{Index: idx, Raw: body})
		}
	}
	return entries, nil
}

func (m *ACLManager) inspectLinuxPathACL(ctx context.Context, username, targetPath string) ([]ACLEntry, error) {
	out, err := m.run(ctx, "getfacl", "--absolute-names", "--omit-header", "--", targetPath)
	if err != nil {
		return nil, fmt.Errorf("getfacl %s failed: %w (%s)", targetPath, err, strings.TrimSpace(string(out)))
	}
	u := strings.TrimSpace(username)
	var entries []ACLEntry
	idx := 0
	for line := range strings.SplitSeq(string(out), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if u == "" {
			if (strings.HasPrefix(trimmed, "user:") && !strings.HasPrefix(trimmed, "user::")) ||
				(strings.HasPrefix(trimmed, "default:user:") && !strings.HasPrefix(trimmed, "default:user::")) {
				entries = append(entries, ACLEntry{Index: idx, Raw: trimmed})
				idx++
			}
			continue
		}
		if strings.HasPrefix(trimmed, "user:"+u+":") || strings.HasPrefix(trimmed, "default:user:"+u+":") {
			entries = append(entries, ACLEntry{Index: idx, Raw: trimmed})
			idx++
		}
	}
	return entries, nil
}

func linuxACLPerms(mode string, isDir bool) (string, error) {
	switch mode {
	case ACLModeReadOnly:
		if isDir {
			return "rX", nil
		}
		return "r", nil
	case ACLModeReadWrite:
		if isDir {
			return "rwX", nil
		}
		return "rw", nil
	default:
		return "", fmt.Errorf("invalid ACL mode %q (expected read_only or read_write)", mode)
	}
}

// GrantPathACL validates targetPath and applies the POSIX ACL for username (plus non-listing parent search traverse if needed).
func (m *ACLManager) GrantPathACL(ctx context.Context, username, ownerHome, stateRoot, rawPath, mode string) (string, error) {
	u, err := ValidateACLUsername(cmp.Or(strings.TrimSpace(username), paths.DefaultAssistantUser))
	if err != nil {
		return "", err
	}
	target, err := ValidateACLPath(stateRoot, ownerHome, rawPath)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(target)
	if err != nil {
		return "", fmt.Errorf("target path %q unavailable: %w", target, err)
	}
	if m.targetOS() == "linux" {
		return m.grantLinuxPathACL(ctx, u, ownerHome, target, fi.IsDir(), mode)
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
		args = []string{"-R", "-P", "--", "+a", ace, target}
	} else {
		args = []string{"-h", "--", "+a", ace, target}
	}
	if out, cErr := m.run(ctx, "chmod", args...); cErr != nil {
		return "", fmt.Errorf("chmod %s on %s failed: %w (%s)", strings.Join(args[:len(args)-1], " "), target, cErr, strings.TrimSpace(string(out)))
	}
	return target, nil
}

func (m *ACLManager) grantLinuxPathACL(ctx context.Context, username, ownerHome, target string, isDir bool, mode string) (string, error) {
	perms, err := linuxACLPerms(mode, isDir)
	if err != nil {
		return "", err
	}
	if err := m.RevokePathACL(ctx, username, target); err != nil {
		return "", err
	}
	if err := m.ensureParentTraverse(ctx, username, ownerHome, target); err != nil {
		return "", err
	}
	spec := fmt.Sprintf("u:%s:%s", username, perms)
	if !isDir {
		if out, cErr := m.run(ctx, "setfacl", "-m", spec, "--", target); cErr != nil {
			return "", fmt.Errorf("setfacl -m %s %s failed: %w (%s)", spec, target, cErr, strings.TrimSpace(string(out)))
		}
		return target, nil
	}
	if out, cErr := m.run(ctx, "setfacl", "-R", "-m", spec, "--", target); cErr != nil {
		return "", fmt.Errorf("setfacl -R -m %s %s failed: %w (%s)", spec, target, cErr, strings.TrimSpace(string(out)))
	}
	defSpec := "d:" + spec
	err = filepath.WalkDir(target, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			if errors.Is(wErr, os.ErrNotExist) || errors.Is(wErr, os.ErrPermission) {
				return nil
			}
			return wErr
		}
		if d == nil || !d.IsDir() || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if out, cErr := m.run(ctx, "setfacl", "-m", defSpec, "--", p); cErr != nil {
			return fmt.Errorf("setfacl -m %s %s failed: %w (%s)", defSpec, p, cErr, strings.TrimSpace(string(out)))
		}
		return nil
	})
	if err != nil {
		return "", err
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
	if !aclPathEqualOrUnder(target, cleanHome) || aclPathEqual(target, cleanHome) {
		return nil
	}
	var ancestors []string
	cur := filepath.Dir(target)
	for cur != "/" && cur != "." {
		ancestors = append(ancestors, cur)
		if aclPathEqual(cur, cleanHome) {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	isLinux := m.targetOS() == "linux"
	traverseACE := fmt.Sprintf("user:%s allow search", username)
	linuxSpec := fmt.Sprintf("u:%s:--x", username)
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
		if isLinux {
			if out, cErr := m.run(ctx, "setfacl", "-m", linuxSpec, "--", dir); cErr != nil {
				return fmt.Errorf("grant search traverse on %s failed: %w (%s)", dir, cErr, strings.TrimSpace(string(out)))
			}
			continue
		}
		if out, cErr := m.run(ctx, "chmod", "-h", "--", "+a", traverseACE, dir); cErr != nil {
			return fmt.Errorf("grant search traverse on %s failed: %w (%s)", dir, cErr, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// RevokePathACL removes all ACEs matching username on targetPath (and recursively inside directories).
func (m *ACLManager) RevokePathACL(ctx context.Context, username, targetPath string) error {
	u, err := ValidateACLUsername(cmp.Or(strings.TrimSpace(username), paths.DefaultAssistantUser))
	if err != nil {
		return err
	}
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
	if m.targetOS() == "linux" {
		return m.revokeLinuxPathACL(ctx, u, clean, fi.IsDir())
	}
	removeOn := func(p string) error {
		entries, iErr := m.InspectPathACL(ctx, u, p)
		if iErr != nil {
			return iErr
		}
		// Remove highest index first so lower ACE indices remain stable.
		for _, entrie := range slices.Backward(entries) {
			if out, cErr := m.run(ctx, "chmod", "-h", "--", "-a#", strconv.Itoa(entrie.Index), p); cErr != nil {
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

func (m *ACLManager) revokeLinuxPathACL(ctx context.Context, username, clean string, isDir bool) error {
	spec := "u:" + username
	if !isDir {
		if out, cErr := m.run(ctx, "setfacl", "-x", spec, "--", clean); cErr != nil {
			return fmt.Errorf("setfacl -x %s %s failed: %w (%s)", spec, clean, cErr, strings.TrimSpace(string(out)))
		}
		return nil
	}
	if out, cErr := m.run(ctx, "setfacl", "-R", "-x", spec, "--", clean); cErr != nil {
		return fmt.Errorf("setfacl -R -x %s %s failed: %w (%s)", spec, clean, cErr, strings.TrimSpace(string(out)))
	}
	defSpec := "d:" + spec
	return filepath.WalkDir(clean, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			if errors.Is(wErr, os.ErrNotExist) || errors.Is(wErr, os.ErrPermission) {
				return nil
			}
			return wErr
		}
		if d == nil || !d.IsDir() || d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		_, _ = m.run(ctx, "setfacl", "-x", defSpec, "--", p)
		return nil
	})
}
