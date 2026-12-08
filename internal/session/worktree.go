package session

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	gitProbeTimeout    = 5 * time.Second
	gitWorktreeTimeout = 30 * time.Second
)

func shouldUseWorktree(opts StartOpts) bool {
	if opts.ResumeID != "" || opts.NoWorktree {
		return false
	}
	return opts.Worktree || os.Getenv("FLEET_SESSION_WORKTREE") == "1"
}

func runGitNoLocks(timeout time.Duration, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmdArgs := append([]string{"--no-optional-locks", "-C", dir}, args...)
	out, err := exec.CommandContext(ctx, "git", cmdArgs...).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func sanitizeWorktreeHandle(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-':
			b.WriteRune(r)
		case r == ' ' || r == '/' || r == ':' || r == '@':
			b.WriteByte('-')
		}
	}
	out := strings.TrimLeft(b.String(), "-")
	if out == "" {
		return "session-" + time.Now().Format("20060102-150405")
	}
	return out
}

func worktreesRootDir() (string, error) {
	if override := strings.TrimSpace(os.Getenv("FLEET_WORKTREES_ROOT")); override != "" {
		return filepath.Abs(override)
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", fmt.Errorf("cannot determine home directory for worktrees root: %w", err)
	}
	return filepath.Join(home, "worktrees"), nil
}

func isPrimaryGitCheckout(dir string) (primaryRoot string, ok bool) {
	gitDir, err := runGitNoLocks(gitProbeTimeout, dir, "rev-parse", "--absolute-git-dir")
	if err != nil || gitDir == "" {
		return "", false
	}
	commonDir, err := runGitNoLocks(gitProbeTimeout, dir, "rev-parse", "--git-common-dir")
	if err != nil || commonDir == "" {
		return "", false
	}
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(dir, commonDir)
	}
	if canonicalPath(gitDir) != canonicalPath(commonDir) {
		// Already inside a linked worktree.
		return "", false
	}
	top, err := runGitNoLocks(gitProbeTimeout, dir, "rev-parse", "--show-toplevel")
	if err != nil || top == "" {
		return "", false
	}
	return canonicalPath(top), true
}

func detectWorktreeBaseRef(primaryRoot string) string {
	if sym, err := runGitNoLocks(gitProbeTimeout, primaryRoot, "symbolic-ref", "-q", "refs/remotes/origin/HEAD"); err == nil {
		if after, ok := strings.CutPrefix(sym, "refs/remotes/"); ok && after != "" {
			return after
		}
	}
	for _, ref := range []string{"refs/remotes/origin/main", "refs/remotes/origin/master"} {
		if _, err := runGitNoLocks(gitProbeTimeout, primaryRoot, "show-ref", "--verify", "--quiet", ref); err == nil {
			return strings.TrimPrefix(ref, "refs/remotes/")
		}
	}
	return "HEAD"
}

func branchCheckedOutInWorktree(primaryRoot, branchName string) bool {
	out, err := runGitNoLocks(gitProbeTimeout, primaryRoot, "worktree", "list", "--porcelain")
	if err != nil {
		return false
	}
	target := "branch refs/heads/" + branchName
	for ln := range strings.SplitSeq(out, "\n") {
		if strings.TrimSpace(ln) == target {
			return true
		}
	}
	return false
}

// ensureSessionWorktree returns a linked worktree under ~/worktrees/<repo>/<name> when directory
// points to a primary git checkout. Non-git directories and existing linked worktrees are returned unchanged.
func ensureSessionWorktree(directory, sessionName string, stderr io.Writer) (string, error) {
	stderr = cmp.Or(stderr, io.Discard)
	primaryRoot, isPrimary := isPrimaryGitCheckout(directory)
	if !isPrimary {
		return directory, nil
	}

	wtRoot, err := worktreesRootDir()
	if err != nil {
		return "", err
	}
	repoName := filepath.Base(primaryRoot)
	handle := sanitizeWorktreeHandle(sessionName)
	wtDir := filepath.Join(wtRoot, repoName, handle)

	if fi, err := os.Stat(wtDir); err == nil {
		if !fi.IsDir() {
			return "", fmt.Errorf("worktree target exists and is not a directory: %s", wtDir)
		}
		if _, gErr := runGitNoLocks(gitProbeTimeout, wtDir, "rev-parse", "--is-inside-work-tree"); gErr != nil {
			return "", fmt.Errorf("worktree target exists and is not a git worktree: %s", wtDir)
		}
		_, _ = fmt.Fprintf(stderr, "fleet session: reusing worktree %s\n", wtDir)
		return canonicalPath(wtDir), nil
	}

	baseRef := detectWorktreeBaseRef(primaryRoot)
	if remoteBranch, ok := strings.CutPrefix(baseRef, "origin/"); ok && os.Getenv("FLEET_WORKTREE_NO_FETCH") != "1" {
		if _, fErr := runGitNoLocks(gitWorktreeTimeout, primaryRoot, "fetch", "--quiet", "origin", remoteBranch); fErr != nil {
			_, _ = fmt.Fprintf(stderr, "fleet session: warning: git fetch origin %s failed (%v); using local %s\n", remoteBranch, fErr, baseRef)
		}
	}

	if err := os.MkdirAll(filepath.Dir(wtDir), 0o755); err != nil {
		return "", err
	}

	branchName := "wt/" + handle
	var addArgs []string
	if _, err := runGitNoLocks(gitProbeTimeout, primaryRoot, "show-ref", "--verify", "--quiet", "refs/heads/"+branchName); err == nil {
		if !branchCheckedOutInWorktree(primaryRoot, branchName) {
			addArgs = []string{"-C", primaryRoot, "worktree", "add", wtDir, branchName}
		} else {
			altBranch := fmt.Sprintf("%s-%s", branchName, time.Now().Format("150405"))
			addArgs = []string{"-C", primaryRoot, "worktree", "add", wtDir, "-b", altBranch, baseRef}
		}
	} else {
		addArgs = []string{"-C", primaryRoot, "worktree", "add", wtDir, "-b", branchName, baseRef}
	}

	ctx, cancel := context.WithTimeout(context.Background(), gitWorktreeTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", addArgs...).CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail != "" {
			return "", fmt.Errorf("create worktree %s: %w: %s", wtDir, err, detail)
		}
		return "", fmt.Errorf("create worktree %s: %w", wtDir, err)
	}
	_, _ = fmt.Fprintf(stderr, "fleet session: created worktree %s\n", wtDir)
	return canonicalPath(wtDir), nil
}
