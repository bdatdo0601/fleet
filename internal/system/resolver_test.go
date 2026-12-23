package system

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSyncMacResolver(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	// Create a non-fleet user resolver file; it must never be touched.
	userFile := filepath.Join(dir, "corp.internal")
	if err := os.WriteFile(userFile, []byte("nameserver 192.168.10.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Initial create.
	changed, action, err := SyncMacResolver(dir, "Fleet.Example.com.", "10.213.0.1")
	if err != nil || !changed || action != "resolver(fleet.example.com)" {
		t.Fatalf("unexpected initial sync: changed=%v action=%q err=%v", changed, action, err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "fleet.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "# managed by fleet\nnameserver 10.213.0.1\n" {
		t.Fatalf("unexpected resolver content: %q", string(got))
	}

	// Idempotent second call.
	changed, action, err = SyncMacResolver(dir, "fleet.example.com", "10.213.0.1")
	if err != nil || changed || action != "" {
		t.Fatalf("expected no-op second sync, got changed=%v action=%q err=%v", changed, action, err)
	}

	// Domain change removes old fleet-managed file and preserves user file.
	changed, action, err = SyncMacResolver(dir, "ui.example.org", "10.213.0.1")
	if err != nil || !changed || !strings.Contains(action, "ui.example.org") {
		t.Fatalf("unexpected domain change sync: changed=%v action=%q err=%v", changed, action, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "fleet.example.com")); !os.IsNotExist(err) {
		t.Fatalf("expected old fleet resolver file to be removed, got err=%v", err)
	}
	if raw, err := os.ReadFile(userFile); err != nil || string(raw) != "nameserver 192.168.10.1\n" {
		t.Fatalf("user resolver file was modified: raw=%q err=%v", string(raw), err)
	}

	// Disabling removes fleet-managed files while keeping user files.
	changed, action, err = SyncMacResolver(dir, "", "")
	if err != nil || !changed || action != "cleaned stale resolver" && action != "removed fleet resolver" {
		t.Fatalf("unexpected disable sync: changed=%v action=%q err=%v", changed, action, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ui.example.org")); !os.IsNotExist(err) {
		t.Fatalf("expected ui.example.org resolver file removed, got err=%v", err)
	}
	if _, err := os.Stat(userFile); err != nil {
		t.Fatalf("expected user resolver file preserved, got err=%v", err)
	}

	// Invalid domain rejected.
	if _, _, err := SyncMacResolver(dir, "bad/domain", "10.213.0.1"); err == nil {
		t.Fatal("expected error for invalid domain")
	}

	// Existing non-fleet resolver with matching domain must not be overwritten.
	if _, _, err := SyncMacResolver(dir, "corp.internal", "10.213.0.1"); err == nil {
		t.Fatal("expected error refusing to overwrite non-fleet resolver")
	}
	if raw, err := os.ReadFile(userFile); err != nil || string(raw) != "nameserver 192.168.10.1\n" {
		t.Fatalf("non-fleet resolver was modified: raw=%q err=%v", string(raw), err)
	}
}

func TestSyncLinuxResolver(t *testing.T) {
	t.Parallel()
	// Unavailable systemd-resolved is a clean no-op.
	changed, action, err := syncLinuxResolver("fleet.example.com", "10.213.0.1",
		func() string { return "nebula1" },
		func() bool { return false },
		func(...string) (string, error) { return "", errors.New("should not run") },
	)
	if err != nil || changed || action != "" {
		t.Fatalf("expected no-op when systemd-resolved inactive, got changed=%v action=%q err=%v", changed, action, err)
	}

	// Missing nebula interface is a clean no-op.
	changed, action, err = syncLinuxResolver("fleet.example.com", "10.213.0.1",
		func() string { return "" },
		func() bool { return true },
		func(...string) (string, error) { return "", errors.New("should not run") },
	)
	if err != nil || changed || action != "" {
		t.Fatalf("expected no-op when nebula iface missing, got changed=%v action=%q err=%v", changed, action, err)
	}

	// Active systemd-resolved sets DNS + routing-only ~domain on nebula1.
	var calls [][]string
	run := func(args ...string) (string, error) {
		calls = append(calls, args)
		return "", nil
	}
	changed, action, err = syncLinuxResolver("Fleet.Example.com.", "10.213.0.1",
		func() string { return "nebula1" },
		func() bool { return true },
		run,
	)
	if err != nil || !changed || action != "systemd-resolved(fleet.example.com->nebula1)" {
		t.Fatalf("unexpected syncLinuxResolver result: changed=%v action=%q err=%v", changed, action, err)
	}
	if len(calls) != 2 ||
		strings.Join(calls[0], " ") != "resolvectl dns nebula1 10.213.0.1" ||
		strings.Join(calls[1], " ") != "resolvectl domain nebula1 ~fleet.example.com" {
		t.Fatalf("unexpected resolvectl calls: %+v", calls)
	}

	// Clearing domain reverts interface DNS settings.
	calls = nil
	changed, action, err = syncLinuxResolver("", "",
		func() string { return "nebula1" },
		func() bool { return true },
		run,
	)
	if err != nil || !changed || action != "reverted systemd-resolved(nebula1)" {
		t.Fatalf("unexpected revert result: changed=%v action=%q err=%v", changed, action, err)
	}
	if len(calls) != 1 || strings.Join(calls[0], " ") != "resolvectl revert nebula1" {
		t.Fatalf("unexpected revert call: %+v", calls)
	}
}
