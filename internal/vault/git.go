package vault

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var vaultGitLocks sync.Map // map[string]*sync.Mutex

func vaultGitMutex(root string) *sync.Mutex {
	clean := filepath.Clean(root)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		clean = resolved
	}
	actual, _ := vaultGitLocks.LoadOrStore(clean, &sync.Mutex{})
	return actual.(*sync.Mutex)
}

// VaultCommit describes one git commit inside a git-backed assistant vault.
type VaultCommit struct {
	SHA      string `json:"sha"`
	ShortSHA string `json:"short_sha"`
	Date     string `json:"date"`
	Message  string `json:"message"`
}

var gitSHARE = regexp.MustCompile(`^[0-9a-fA-F]{4,40}$`)

func validateGitSHA(sha string) (string, error) {
	clean := strings.TrimSpace(sha)
	if !gitSHARE.MatchString(clean) {
		return "", newErr("invalid git commit SHA", http.StatusBadRequest)
	}
	return clean, nil
}

// CleanGitEnv returns the process environment stripped of inherited git directory overrides.
func CleanGitEnv() []string {
	env := os.Environ()
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR",
			"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_PREFIX":
			continue
		}
		out = append(out, entry)
	}
	return out
}

func vaultGitCmd(ctx context.Context, root string, args ...string) *exec.Cmd {
	cmdArgs := make([]string, 0, len(args)+22)
	cmdArgs = append(cmdArgs,
		"-C", root,
		"-c", "core.hooksPath=/dev/null",
		"-c", "core.fsmonitor=false",
		"-c", "core.sshCommand=/bin/false",
		"-c", "core.autocrlf=false",
		"-c", "commit.gpgsign=false",
		"-c", "tag.gpgsign=false",
		"-c", "gpg.program=/bin/false",
		"-c", "diff.external=",
		"-c", "filter.lfs.smudge=",
		"-c", "filter.lfs.clean=",
	)
	cmdArgs = append(cmdArgs, args...)
	cmd := exec.CommandContext(ctx, "git", cmdArgs...)
	cmd.Env = append(CleanGitEnv(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	return cmd
}

// GitHistory returns recent commits in the vault git repo (or empty slice if not git-backed).
func (v *Vault) GitHistory(limit int) ([]VaultCommit, error) {
	if _, err := os.Stat(filepath.Join(v.Root, ".git")); errors.Is(err, os.ErrNotExist) {
		return []VaultCommit{}, nil
	} else if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	out, err := vaultGitCmd(context.Background(), v.Root, "log", fmt.Sprintf("-n%d", limit), "--format=%H\t%h\t%cI\t%s").Output()
	if err != nil {
		return []VaultCommit{}, err
	}
	var commits []VaultCommit
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 4)
		if len(parts) < 4 {
			continue
		}
		commits = append(commits, VaultCommit{SHA: parts[0], ShortSHA: parts[1], Date: parts[2], Message: parts[3]})
	}
	return commits, nil
}

// GitDiff returns the stat + patch diff for a specific vault commit SHA.
func (v *Vault) GitDiff(sha string) (string, error) {
	clean, err := validateGitSHA(sha)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(filepath.Join(v.Root, ".git")); err != nil {
		return "", newErr("vault is not a git repository", http.StatusBadRequest)
	}
	out, err := vaultGitCmd(context.Background(), v.Root, "show", "--stat", "--patch", clean).CombinedOutput()
	if err != nil {
		return "", newErr(fmt.Sprintf("git show %s failed: %s", clean, strings.TrimSpace(string(out))), http.StatusNotFound)
	}
	const maxDiff = 64 * 1024
	if len(out) > maxDiff {
		return string(out[:maxDiff]) + "\n... (diff truncated)\n", nil
	}
	return string(out), nil
}

// GitRollback restores the vault working tree to commit sha and records a forward rollback commit.
func (v *Vault) GitRollback(sha string) (VaultCommit, error) {
	clean, err := validateGitSHA(sha)
	if err != nil {
		return VaultCommit{}, err
	}
	if _, err := os.Stat(filepath.Join(v.Root, ".git")); err != nil {
		return VaultCommit{}, newErr("vault is not a git repository", http.StatusBadRequest)
	}
	mu := vaultGitMutex(v.Root)
	mu.Lock()
	defer mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if out, err := vaultGitCmd(ctx, v.Root, "checkout", clean, "--", ".").CombinedOutput(); err != nil {
		return VaultCommit{}, newErr(fmt.Sprintf("git checkout %s failed: %s", clean, strings.TrimSpace(string(out))), http.StatusBadRequest)
	}
	short := clean
	if len(short) > 7 {
		short = short[:7]
	}
	msg := "ui: rollback vault to " + short
	_ = vaultGitCmd(ctx, v.Root, "add", "-A").Run()
	_ = vaultGitCmd(ctx, v.Root, "commit", "--allow-empty", "-m", msg, "--quiet").Run()
	hist, _ := v.GitHistory(1)
	if len(hist) > 0 {
		return hist[0], nil
	}
	return VaultCommit{SHA: clean, ShortSHA: short, Message: msg}, nil
}

// MaybeGitCommit stages and commits changes if the vault is already a git repository.
func (v *Vault) MaybeGitCommit(enabled bool, msg string) {
	v.MaybeGitCommitContext(context.Background(), enabled, msg)
}

// MaybeGitCommitContext stages and commits changes with ctx if the vault is already a git repository.
func (v *Vault) MaybeGitCommitContext(ctx context.Context, enabled bool, msg string) {
	if !enabled {
		return
	}
	if _, err := os.Stat(filepath.Join(v.Root, ".git")); err != nil {
		return
	}
	mu := vaultGitMutex(v.Root)
	mu.Lock()
	defer mu.Unlock()
	runCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	addCmd := vaultGitCmd(runCtx, v.Root, "add", "-A")
	if err := addCmd.Run(); err != nil {
		return
	}
	commitMsg := cmp.Or(strings.TrimSpace(msg), "assistant: update vault")
	_ = vaultGitCmd(runCtx, v.Root, "commit", "-m", commitMsg, "--quiet").Run()
}
