package session

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTestGitRepo(t *testing.T, dir string) {
	t.Helper()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	run("init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-q", "-m", "init")
}

func TestEnsureSessionWorktreeCreatesReusesAndSkipsLinked(t *testing.T) {
	tmp := t.TempDir()
	primary := filepath.Join(tmp, "acme-app")
	wtRoot := filepath.Join(tmp, "worktrees")
	initTestGitRepo(t, primary)

	t.Setenv("FLEET_WORKTREES_ROOT", wtRoot)
	t.Setenv("FLEET_WORKTREE_NO_FETCH", "1")

	var stderr bytes.Buffer
	got, err := ensureSessionWorktree(primary, "fix-locks", &stderr)
	if err != nil {
		t.Fatalf("ensureSessionWorktree(primary): %v", err)
	}
	want := canonicalPath(filepath.Join(wtRoot, "acme-app", "fix-locks"))
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if !strings.Contains(stderr.String(), "created worktree") {
		t.Fatalf("expected created worktree log, got %q", stderr.String())
	}

	// Reusing an existing worktree returns the same directory without error.
	stderr.Reset()
	reused, err := ensureSessionWorktree(primary, "fix-locks", &stderr)
	if err != nil {
		t.Fatalf("ensureSessionWorktree(reuse): %v", err)
	}
	if reused != want {
		t.Fatalf("reuse got %q, want %q", reused, want)
	}
	if !strings.Contains(stderr.String(), "reusing worktree") {
		t.Fatalf("expected reusing worktree log, got %q", stderr.String())
	}

	// Calling from inside a linked worktree returns that worktree unchanged.
	stderr.Reset()
	passthrough, err := ensureSessionWorktree(got, "other-session", &stderr)
	if err != nil {
		t.Fatalf("ensureSessionWorktree(linked): %v", err)
	}
	if passthrough != got {
		t.Fatalf("linked worktree passthrough got %q, want %q", passthrough, got)
	}
	if stderr.Len() != 0 {
		t.Fatalf("expected no stderr output for linked worktree passthrough, got %q", stderr.String())
	}
}

func TestEnsureSessionWorktreeSkipsNonGitDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	var stderr bytes.Buffer
	got, err := ensureSessionWorktree(dir, "scratch", &stderr)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != dir {
		t.Fatalf("got %q, want %q", got, dir)
	}
}

func TestShouldUseWorktreePrecedence(t *testing.T) {
	t.Setenv("FLEET_SESSION_WORKTREE", "1")
	if !shouldUseWorktree(StartOpts{}) {
		t.Fatal("expected env FLEET_SESSION_WORKTREE=1 to enable worktree")
	}
	if shouldUseWorktree(StartOpts{NoWorktree: true}) {
		t.Fatal("expected --no-worktree to override FLEET_SESSION_WORKTREE=1")
	}
	if shouldUseWorktree(StartOpts{Worktree: true, ResumeID: "123e4567-e89b-12d3-a456-426614174000"}) {
		t.Fatal("expected resume to disable worktree creation")
	}
	t.Setenv("FLEET_SESSION_WORKTREE", "")
	if shouldUseWorktree(StartOpts{}) {
		t.Fatal("expected default to be false without flag or env")
	}
	if !shouldUseWorktree(StartOpts{Worktree: true}) {
		t.Fatal("expected --worktree flag to enable worktree")
	}
}

func TestValidateStartOptsRejectsConflictingWorktreeFlags(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, _, err := validateStartOpts(StartOpts{
		Harness:    HarnessAgy,
		Name:       "conflict-test",
		Directory:  dir,
		Worktree:   true,
		NoWorktree: true,
	})
	if err == nil || !strings.Contains(err.Error(), "--worktree and --no-worktree") {
		t.Fatalf("expected conflict error, got %v", err)
	}
}
