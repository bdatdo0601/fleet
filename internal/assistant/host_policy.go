package assistant

import (
	"os"
	"path/filepath"
	"regexp"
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
		"uname", "sw_vers", "df", "du", "ps",
		"brew", "launchctl",
	}
}

func hostDeniedPaths(stateRoot string) []string {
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
			"edge.token",
			"agents.json",
			"slacker.json",
			"tls",
			"pki",
		} {
			denied = append(denied, filepath.Join(dir, name))
		}
	}
	addFleetSecrets(stateRoot)

	if home, err := os.UserHomeDir(); err == nil && home != "" {
		addFleetSecrets(filepath.Join(home, ".fleet"))
		for _, rel := range []string{
			".ssh",
			".gnupg",
			".aws",
			".kube",
			".netrc",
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
	denied = append(denied, "/opt/homebrew/etc/nebula", "/Library/Keychains", "/private/etc/master.passwd")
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

func isPathEqualOrUnder(candidate, root string) bool {
	if candidate == "" || root == "" {
		return false
	}
	if candidate == root {
		return true
	}
	rel, err := filepath.Rel(root, candidate)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func isDeniedHostPath(absPath string, denied []string) bool {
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
	for _, pfx := range []string{"/usr/bin/", "/bin/", "/opt/homebrew/bin/", "/usr/local/bin/"} {
		if strings.HasPrefix(bin, pfx) {
			return true
		}
	}
	return false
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
	case "launchctl":
		return isSafeReadOnlyLaunchctlArgs(rest)
	case "find":
		return isSafeReadOnlyFindArgs(rest)
	case "rg":
		return isSafeReadOnlyRgArgs(rest)
	default:
		return true
	}
}

func isForbiddenGitFlag(a string) bool {
	for _, bad := range []string{
		"-c", "--config-env", "--exec-path", "--git-dir",
		"--work-tree", "--upload-pack", "--ext-diff", "--output",
	} {
		if a == bad || strings.HasPrefix(a, bad+"=") {
			return true
		}
	}
	return false
}

func isSafeGitBranchSubArgs(subArgs []string) bool {
	for _, a := range subArgs {
		switch {
		case a == "-d" || a == "-D" || a == "-m" || a == "-M" || a == "-c" || a == "-C":
			return false
		case strings.HasPrefix(a, "--delete") || strings.HasPrefix(a, "--move") ||
			strings.HasPrefix(a, "--copy") || strings.HasPrefix(a, "--edit-description") ||
			strings.HasPrefix(a, "--set-upstream-to") || strings.HasPrefix(a, "--unset-upstream"):
			return false
		}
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
	switch args[0] {
	case "list", "ls", "info", "outdated", "--version", "--prefix", "config", "doctor":
		return true
	case "services":
		return len(args) >= 2 && args[1] == "list"
	default:
		return false
	}
}

func isSafeReadOnlyLaunchctlArgs(args []string) bool {
	if len(args) == 0 {
		return false
	}
	return args[0] == "list" || args[0] == "print"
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
