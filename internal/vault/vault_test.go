package vault

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestResolveRelBlocksGitPathsAndTraversal(t *testing.T) {
	v := &Vault{Root: t.TempDir()}
	for _, bad := range []string{
		".git",
		".git/config",
		".GIT/config",
		".git/hooks/pre-commit",
		"notes/.git/config",
		"../outside.md",
		"/etc/passwd",
		"foo\x00bar",
	} {
		if _, _, err := v.ResolveRel(bad); err == nil {
			t.Fatalf("expected ResolveRel(%q) to fail", bad)
		}
	}
	for _, badPrefix := range []string{".git", ".git/hooks", "sub/.git", "../escape"} {
		if _, err := NormalizeVaultPrefix(badPrefix); err == nil {
			t.Fatalf("expected NormalizeVaultPrefix(%q) to fail", badPrefix)
		}
	}
	if _, err := v.WriteFile(".git/config", "[core]\n\tfsmonitor = id\n"); err == nil {
		t.Fatal("expected WriteFile(.git/config) to fail")
	}
}

func TestVaultWriteReadAndHardenedGitCmd(t *testing.T) {
	root := t.TempDir()
	v := &Vault{Root: root}

	rel, err := v.WriteFile("Inbox/test.md", "# Hello\n")
	if err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if rel != "Inbox/test.md" {
		t.Fatalf("unexpected rel: %q", rel)
	}
	got, err := v.ReadFile("Inbox/test.md")
	if err != nil || got != "# Hello\n" {
		t.Fatalf("ReadFile got %q err=%v", got, err)
	}

	// Symlink escape must be rejected.
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "escape.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.ReadFile("escape.md"); err == nil {
		t.Fatal("expected symlink escape to be rejected")
	}

	cmd := vaultGitCmd(context.Background(), root, "status")
	args := strings.Join(cmd.Args, " ")
	for _, want := range []string{
		"core.hooksPath=/dev/null",
		"core.fsmonitor=false",
		"commit.gpgsign=false",
		"gpg.program=/bin/false",
		"diff.external=",
		"core.sshCommand=/bin/false",
	} {
		if !strings.Contains(args, want) {
			t.Fatalf("expected %q in vaultGitCmd args: %s", want, args)
		}
	}
	if !slices.Contains(cmd.Env, "GIT_CONFIG_NOSYSTEM=1") || !slices.Contains(cmd.Env, "GIT_CONFIG_GLOBAL=/dev/null") {
		t.Fatalf("expected GIT_CONFIG_NOSYSTEM=1 and GIT_CONFIG_GLOBAL=/dev/null in env: %v", cmd.Env)
	}
}
