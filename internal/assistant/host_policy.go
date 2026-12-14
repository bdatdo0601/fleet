package assistant

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/paths"
)

var hostReadCmdRE = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,31}$`)

// DefaultHostReadCommands returns the built-in read-only command allowlist for Tier 0 host_exec.
func DefaultHostReadCommands() []string {
	return []string{
		"ls", "stat", "file", "wc", "head", "tail",
		"rg", "grep", "find", "git", "which",
		"uname", "sw_vers", "df", "du",
		"brew",
	}
}

func hostDeniedPaths(stateRoot string) []string {
	home, _ := os.UserHomeDir()
	return HostDeniedPaths(home, stateRoot)
}

// HostDeniedPaths returns sensitive host paths excluded from assistant read/write/exec access.
func HostDeniedPaths(ownerHome, stateRoot string) []string {
	var denied []string
	addFleetSecrets := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		for _, name := range []string{
			"op-service-account.token",
			"assistant.db",
			"assistant.db-wal",
			"assistant.db-shm",
			"assistant.db-journal",
			"assistant.json",
			"proxy.json",
			"edge.token",
			"admin.token",
			"assistant-approval.key",
			"assistant-rpc.token",
			"rpc.token",
			"assistant-policy.json",
			"agents.json",
			"slacker.json",
			"ca.key",
			"identity.key",
			"edge-session.key",
			"ssh-user-ca",
			"ssh-user-ca.pub",
			"auth.json",
			"fleet.db",
			"fleet.db-wal",
			"fleet.db-shm",
			"fleet.db-journal",
			"slacker.db",
			"slacker.db-wal",
			"slacker.db-shm",
			"slacker.db-journal",
			"agents.db",
			"agents.db-wal",
			"agents.db-shm",
			"agents.db-journal",
			"memory.db",
			"memory.db-wal",
			"memory.db-shm",
			"memory.db-journal",
			"events.db",
			"events.db-wal",
			"events.db-shm",
			"events.db-journal",
			"assistant.sock",
			"fleet-rpc.sock",
			"sandbox.sock",
			"plugins",
			"tls",
			"pki",
		} {
			denied = append(denied, filepath.Join(dir, name))
		}
	}
	addFleetSecrets(stateRoot)

	if home := strings.TrimSpace(ownerHome); home != "" {
		homeFleet := filepath.Join(home, ".fleet")
		denied = append(denied, homeFleet)
		addFleetSecrets(homeFleet)
		for _, rel := range []string{
			".ssh",
			".gnupg",
			".aws",
			".kube",
			".netrc",
			".git-credentials",
			".npmrc",
			".pypirc",
			".docker",
			filepath.Join(".config", "gh"),
			".zsh_history",
			".bash_history",
			filepath.Join(".fleet-cache", "node.sock"),
			filepath.Join("Library", "Keychains"),
			filepath.Join("Library", "Cookies"),
			filepath.Join("Library", "Application Support", "1Password"),
			filepath.Join("Library", "Group Containers", "2BUA8C4S2C.com.1password"),
		} {
			denied = append(denied, filepath.Join(home, rel))
		}
	}

	if nebEtc := strings.TrimSpace(paths.NebulaEtc()); nebEtc != "" {
		denied = append(denied, nebEtc)
	}
	denied = append(denied, "/opt/homebrew/etc/nebula", "/Library/Keychains", "/private/etc/master.passwd", "/etc/shadow", "/root")
	return normalizeStringListOrdered(denied)
}

// canonicalizeHostPath returns both the cleaned path and its symlink-resolved path
// (walking up to the deepest existing ancestor when the target does not exist yet).
func canonicalizeHostPath(p string) (clean, resolved string) {
	clean = filepath.Clean(strings.TrimSpace(p))
	if clean == "" {
		return "", ""
	}
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
	}
	if r, err := filepath.EvalSymlinks(clean); err == nil {
		return clean, r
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
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, r)
			for _, t := range slices.Backward(tail) {
				parts = append(parts, t)
			}
			return clean, filepath.Join(parts...)
		}
	}
	return clean, clean
}

// CanonicalizeHostPath returns both the cleaned path and its symlink-resolved path
// (walking up to the deepest existing ancestor when the target does not exist yet).
func CanonicalizeHostPath(p string) (clean, resolved string) {
	return canonicalizeHostPath(p)
}

func isPathEqualOrUnder(candidate, root string) bool {
	return IsPathEqualOrUnder(candidate, root)
}

// IsPathEqualOrUnder reports whether candidate is equal to or inside root.
func IsPathEqualOrUnder(candidate, root string) bool {
	if candidate == "" || root == "" {
		return false
	}
	if runtime.GOOS == "darwin" {
		candidate = strings.ToLower(candidate)
		root = strings.ToLower(root)
	}
	if candidate == root {
		return true
	}
	rel, err := filepath.Rel(root, candidate)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func isDeniedHostPath(absPath string, denied []string) bool {
	return IsDeniedHostPath(absPath, denied)
}

// IsDeniedHostPath reports whether absPath matches or descends from any denied path.
func IsDeniedHostPath(absPath string, denied []string) bool {
	candClean, candResolved := canonicalizeHostPath(absPath)
	for _, d := range denied {
		dClean, dResolved := canonicalizeHostPath(d)
		if isPathEqualOrUnder(candClean, dClean) ||
			isPathEqualOrUnder(candClean, dResolved) ||
			isPathEqualOrUnder(candResolved, dClean) ||
			isPathEqualOrUnder(candResolved, dResolved) {
			return true
		}
	}
	return false
}

func matchesHostInclude(relPath string, includes []string) bool {
	if len(includes) == 0 {
		return true
	}
	slash := filepath.ToSlash(strings.TrimPrefix(filepath.Clean(relPath), "/"))
	base := filepath.Base(slash)
	for _, raw := range includes {
		pat := filepath.ToSlash(strings.TrimSpace(raw))
		if pat == "" {
			continue
		}
		if ok, _ := filepath.Match(pat, base); ok {
			return true
		}
		if ok, _ := filepath.Match(pat, slash); ok {
			return true
		}
		if trimmed, hasRec := strings.CutPrefix(pat, "**/"); hasRec {
			if ok, _ := filepath.Match(trimmed, base); ok {
				return true
			}
			if ok, _ := filepath.Match(trimmed, slash); ok {
				return true
			}
		}
	}
	return false
}

func hasAllowedReadBinaryPrefix(bin string) bool {
	if !strings.ContainsRune(bin, '/') {
		return true
	}
	if filepath.Clean(bin) != bin || strings.Contains(bin, "..") {
		return false
	}
	switch filepath.Dir(bin) {
	case "/usr/bin", "/bin", "/opt/homebrew/bin", "/usr/local/bin":
		return true
	default:
		return false
	}
}

func isSafeReadOnlyArgv(argv, configuredAllowed []string) bool {
	if len(argv) == 0 {
		return false
	}
	for _, a := range argv {
		if strings.ContainsRune(a, 0) {
			return false
		}
	}
	bin := strings.TrimSpace(argv[0])
	if bin == "" || !hasAllowedReadBinaryPrefix(bin) {
		return false
	}
	cmdName := filepath.Base(bin)
	allowed := configuredAllowed
	if len(allowed) == 0 {
		allowed = DefaultHostReadCommands()
	}
	if !slices.Contains(allowed, cmdName) {
		return false
	}
	rest := argv[1:]
	switch cmdName {
	case "git":
		return isSafeReadOnlyGitArgs(rest)
	case "brew":
		return isSafeReadOnlyBrewArgs(rest)
	case "find":
		return isSafeReadOnlyFindArgs(rest)
	case "rg":
		return isSafeReadOnlyRgArgs(rest)
	default:
		return true
	}
}

func isForbiddenGitFlag(a string) bool {
	if strings.HasPrefix(a, "-c") {
		return true
	}
	for _, bad := range []string{
		"--config-env", "--exec-path", "--git-dir",
		"--work-tree", "--upload-pack", "--ext-diff", "--output",
		"--no-index",
	} {
		if a == bad || strings.HasPrefix(a, bad+"=") {
			return true
		}
	}
	return false
}

var (
	gitBranchValueFlags = map[string]bool{
		"--contains": true, "--no-contains": true, "--merged": true,
		"--no-merged": true, "--points-at": true, "--sort": true, "--format": true,
	}
	gitBranchBoolFlags = map[string]bool{
		"-a": true, "--all": true, "-r": true, "--remotes": true,
		"-v": true, "-vv": true, "--verbose": true, "-l": true, "--list": true, "--show-current": true,
	}
)

func isSafeGitBranchSubArgs(subArgs []string) bool {
	skipNext := false
	for _, a := range subArgs {
		if skipNext {
			skipNext = false
			continue
		}
		if gitBranchValueFlags[a] {
			skipNext = true
			continue
		}
		if gitBranchBoolFlags[a] {
			continue
		}
		flag, _, hasEq := strings.Cut(a, "=")
		if hasEq && gitBranchValueFlags[flag] {
			continue
		}
		return false
	}
	return true
}

func isSafeReadOnlyGitArgs(args []string) bool {
	subIdx := -1
	for i := 0; i < len(args); i++ {
		a := args[i]
		if isForbiddenGitFlag(a) {
			return false
		}
		if a == "-C" {
			i++
			continue
		}
		if a == "--no-pager" {
			continue
		}
		if strings.HasPrefix(a, "-") {
			return false
		}
		subIdx = i
		break
	}
	if subIdx < 0 {
		return false
	}
	sub := args[subIdx]
	subArgs := args[subIdx+1:]
	if slices.ContainsFunc(subArgs, isForbiddenGitFlag) {
		return false
	}
	switch sub {
	case "status", "diff", "log", "rev-parse", "show":
		return true
	case "branch":
		return isSafeGitBranchSubArgs(subArgs)
	case "remote":
		return len(subArgs) == 0 || (len(subArgs) == 1 && (subArgs[0] == "-v" || subArgs[0] == "--verbose" || subArgs[0] == "show"))
	case "tag":
		return len(subArgs) == 0 || (len(subArgs) == 1 && (subArgs[0] == "-l" || subArgs[0] == "--list"))
	default:
		return false
	}
}

func isSafeReadOnlyBrewArgs(args []string) bool {
	if len(args) == 0 {
		return false
	}
	for _, a := range args[1:] {
		if strings.ContainsAny(a, `/\`) || strings.Contains(a, "..") || strings.HasSuffix(strings.ToLower(a), ".rb") {
			return false
		}
	}
	switch args[0] {
	case "list", "ls", "info", "outdated", "--version", "--prefix", "config", "doctor":
		return true
	case "services":
		return len(args) >= 2 && args[1] == "list"
	default:
		return false
	}
}

func isSafeReadOnlyFindArgs(args []string) bool {
	for _, a := range args {
		switch a {
		case "-exec", "-execdir", "-ok", "-okdir", "-delete", "-fls", "-fprint", "-fprint0", "-fprintf":
			return false
		}
	}
	return true
}

func isSafeReadOnlyRgArgs(args []string) bool {
	for _, a := range args {
		if a == "--pre" || a == "--pre-glob" ||
			strings.HasPrefix(a, "--pre=") || strings.HasPrefix(a, "--pre-glob=") {
			return false
		}
	}
	return true
}
