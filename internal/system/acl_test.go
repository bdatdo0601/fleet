package system

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestValidateACLPathBlocksSecretsAndBroadRoots(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	home := filepath.Join(tmp, "alice")
	stateRoot := filepath.Join(home, ".fleet")
	vault := filepath.Join(home, "Documents", "Notes")
	if err := os.MkdirAll(filepath.Join(home, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(stateRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(vault, 0o755); err != nil {
		t.Fatal(err)
	}

	for _, bad := range []string{
		"",
		"relative/path",
		"/",
		"/System",
		"/Users",
		"/home",
		"/root",
		"/etc/shadow",
		home,
		"~",
		stateRoot,
		"~/.fleet",
		filepath.Join(home, ".ssh"),
		"~/.ssh",
		filepath.Join(home, "Library", "Keychains"),
		filepath.Join(home, "Library"),
		"~/Library",
		"~/.config",
		"/Library/Keychains",
		"/Library/Preferences",
		"/usr/local",
		"/bin/sh",
		"/sbin/mount",
		"/private/etc/passwd",
		"/private/var/db",
		"/var/log",
		"/var/tmp",
	} {
		if _, err := ValidateACLPath(stateRoot, home, bad); err == nil {
			t.Fatalf("expected ValidateACLPath(%q) to fail", bad)
		}
	}
	if runtime.GOOS == "darwin" {
		for _, badCase := range []string{
			filepath.Join(home, "library", "keychains"),
			"~/LIBRARY",
			"~/.CONFIG",
			"/LIBRARY/Preferences",
			"/UsR/bin",
			"/VaR/log",
		} {
			if _, err := ValidateACLPath(stateRoot, home, badCase); err == nil {
				t.Fatalf("expected case-insensitive ValidateACLPath(%q) to fail on darwin", badCase)
			}
		}
	}
	for _, badUser := range []string{"", "bad user", "user:allow", "../etc", "user\nroot"} {
		if _, err := ACLSpecString(badUser, ACLModeReadOnly); err == nil {
			t.Fatalf("expected ACLSpecString(%q) to fail", badUser)
		}
	}

	got, err := ValidateACLPath(stateRoot, home, "~/Documents/Notes")
	if err != nil {
		t.Fatalf("expected ~/Documents/Notes allowed, got %v", err)
	}
	resolvedVault, _ := filepath.EvalSymlinks(vault)
	if got != resolvedVault {
		t.Fatalf("got %q, want %q", got, resolvedVault)
	}
}

func TestACLManagerGrantInspectRevoke(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	home := filepath.Join(tmp, "owner")
	stateRoot := filepath.Join(home, ".fleet")
	vault := filepath.Join(home, "Obsidian", "Personal")
	if err := os.MkdirAll(vault, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(home, 0o700)
	_ = os.Chmod(filepath.Dir(vault), 0o755)
	_ = os.WriteFile(filepath.Join(vault, "note.md"), []byte("# Hi\n"), 0o644)

	var calls [][]string
	mgr := &ACLManager{
		GOOS: "darwin",
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, append([]string{name}, args...))
			if name == "ls" && len(args) > 0 && strings.Contains(args[len(args)-1], "Obsidian") {
				return []byte("drwxr-xr-x+ 3 owner staff 96 Dec 8 15:00 " + args[len(args)-1] + "\n 0: user:fleet-assistant allow list,search\n"), nil
			}
			return nil, nil
		},
	}

	resolvedVault, err := mgr.GrantPathACL(t.Context(), "fleet-assistant", home, stateRoot, vault, ACLModeReadWrite)
	if err != nil {
		t.Fatalf("GrantPathACL failed: %v", err)
	}
	if resolvedVault == "" {
		t.Fatal("expected resolved vault path")
	}
	var sawChmodRW, sawSearchHome, sawLsDashDash bool
	for _, c := range calls {
		joined := strings.Join(c, " ")
		if strings.Contains(joined, "chmod -R -P -- +a user:fleet-assistant allow read,write,append") {
			sawChmodRW = true
		}
		if strings.Contains(joined, "chmod -h -- +a user:fleet-assistant allow search") && strings.Contains(joined, "owner") {
			sawSearchHome = true
		}
		if strings.HasPrefix(joined, "ls -led -- ") {
			sawLsDashDash = true
		}
	}
	if !sawChmodRW || !sawSearchHome || !sawLsDashDash {
		t.Fatalf("expected recursive rw ACL + non-listing owner home search ACL + ls --, got calls: %+v", calls)
	}
}

func TestACLManagerRealRoundTripOnTmp(t *testing.T) {
	t.Parallel()
	if runtime.GOOS != "darwin" {
		t.Skip("macOS BSD POSIX ACLs require darwin")
	}
	tmp := t.TempDir()
	home := filepath.Join(tmp, "owner")
	stateRoot := filepath.Join(home, ".fleet")
	target := filepath.Join(tmp, "shared-notes")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "a.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	userName := os.Getenv("USER")
	if userName == "" {
		t.Skip("USER env unset")
	}

	mgr := NewACLManager()
	resolved, err := mgr.GrantPathACL(t.Context(), userName, home, stateRoot, target, ACLModeReadOnly)
	if err != nil {
		t.Fatalf("real GrantPathACL failed: %v", err)
	}
	entries, err := mgr.InspectPathACL(t.Context(), userName, resolved)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected 1 ACL entry on %s, got %+v err=%v", resolved, entries, err)
	}
	if err := mgr.RevokePathACL(t.Context(), userName, resolved); err != nil {
		t.Fatalf("RevokePathACL failed: %v", err)
	}
	entriesAfter, err := mgr.InspectPathACL(t.Context(), userName, resolved)
	if err != nil || len(entriesAfter) != 0 {
		t.Fatalf("expected 0 ACL entries after revoke, got %+v err=%v", entriesAfter, err)
	}
}

func TestACLManagerLinuxGrantInspectRevoke(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	home := filepath.Join(tmp, "owner")
	stateRoot := filepath.Join(home, ".fleet")
	vault := filepath.Join(home, "Obsidian", "Personal")
	if err := os.MkdirAll(vault, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(home, 0o700)
	_ = os.Chmod(filepath.Dir(vault), 0o755)
	_ = os.WriteFile(filepath.Join(vault, "note.md"), []byte("# Hi\n"), 0o644)

	var calls [][]string
	mgr := &ACLManager{
		GOOS: "linux",
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, append([]string{name}, args...))
			if name == "getfacl" && len(args) > 0 && strings.Contains(args[len(args)-1], "Personal") {
				return []byte("user::rwx\nuser:fleet-assistant:rwx\ngroup::---\nmask::rwx\nother::---\ndefault:user::rwx\ndefault:user:fleet-assistant:rwx\n"), nil
			}
			return nil, nil
		},
	}

	resolvedVault, err := mgr.GrantPathACL(t.Context(), "fleet-assistant", home, stateRoot, vault, ACLModeReadWrite)
	if err != nil {
		t.Fatalf("Linux GrantPathACL failed: %v", err)
	}
	if resolvedVault == "" {
		t.Fatal("expected resolved vault path")
	}
	var sawRecursiveSet, sawDefaultSet, sawSearchHome bool
	for _, c := range calls {
		joined := strings.Join(c, " ")
		switch {
		case strings.Contains(joined, "setfacl -P -R -m u:fleet-assistant:rwX --"):
			sawRecursiveSet = true
		case strings.Contains(joined, "setfacl -P -m d:u:fleet-assistant:rwX --"):
			sawDefaultSet = true
		case strings.Contains(joined, "setfacl -P -m u:fleet-assistant:--x --") && strings.Contains(joined, "owner"):
			sawSearchHome = true
		}
	}
	if !sawRecursiveSet || !sawDefaultSet || !sawSearchHome {
		t.Fatalf("expected Linux setfacl -R, default ACL, and parent traverse ACL, got calls: %+v", calls)
	}

	entries, err := mgr.InspectPathACL(t.Context(), "fleet-assistant", resolvedVault)
	if err != nil || len(entries) != 2 {
		t.Fatalf("expected 2 Linux ACL entries, got %+v err=%v", entries, err)
	}

	calls = nil
	if err := mgr.RevokePathACL(t.Context(), "fleet-assistant", resolvedVault); err != nil {
		t.Fatalf("Linux RevokePathACL failed: %v", err)
	}
	var sawRevoke, sawRevokeDefault bool
	for _, c := range calls {
		joined := strings.Join(c, " ")
		if strings.Contains(joined, "setfacl -P -R -x u:fleet-assistant --") {
			sawRevoke = true
		}
		if strings.Contains(joined, "setfacl -P -x d:u:fleet-assistant --") {
			sawRevokeDefault = true
		}
	}
	if !sawRevoke || !sawRevokeDefault {
		t.Fatalf("expected Linux setfacl -R -x and -x d: calls, got %+v", calls)
	}
}
