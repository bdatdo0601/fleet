package system

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUserManagerEnsureInspectAndRemove(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	ownerState := tmp + "/owner/.fleet"
	runDir := tmp + "/var-run-fleet-assistant"
	homeDir := tmp + "/Users/fleet-assistant"

	var userExists, groupExists, ownerInGroup bool
	var cmds [][]string
	mgr := &UserManager{
		GOOS: "darwin",
		Lookups: UserLookupFuncs{
			LookupGroup: func(_ string) (int, []string, error) {
				if !groupExists {
					return 0, nil, fmt.Errorf("no group")
				}
				var members []string
				if ownerInGroup {
					members = []string{"alice"}
				}
				return 455, members, nil
			},
			LookupUser: func(_ string) (int, int, string, error) {
				if !userExists {
					return 0, 0, "", fmt.Errorf("no user")
				}
				return 456, 455, homeDir, nil
			},
		},
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			cmds = append(cmds, append([]string{name}, args...))
			full := name + " " + strings.Join(args, " ")
			if strings.HasPrefix(full, "dseditgroup -o create") {
				groupExists = true
			}
			if strings.HasPrefix(full, "dseditgroup -o edit -a alice") {
				ownerInGroup = true
			}
			if full == "dscl . -create /Users/fleet-assistant" {
				userExists = true
			}
			if strings.HasPrefix(full, "dscl . -delete /Users/fleet-assistant") {
				userExists = false
			}
			if strings.HasPrefix(full, "dseditgroup -o delete") {
				groupExists = false
			}
			return nil, nil
		},
	}

	opts := UserOptions{
		Username:      "fleet-assistant",
		Groupname:     "fleet-assistant",
		Owner:         "alice",
		OwnerStateDir: ownerState,
		HomeDir:       homeDir,
		RunDir:        runDir,
		SkipPackages:  true,
	}
	st, err := mgr.EnsureUser(t.Context(), opts)
	if err != nil {
		t.Fatalf("EnsureUser failed: %v", err)
	}
	if !st.Exists || !st.GroupExists || !st.OwnerInGroup {
		t.Fatalf("expected user+group+membership created, got %+v", st)
	}
	var sawHidden, sawChmodRunDir bool
	for _, c := range cmds {
		joined := strings.Join(c, " ")
		if strings.Contains(joined, "IsHidden 1") {
			sawHidden = true
		}
		if strings.Contains(joined, "chmod 1770 "+runDir) {
			sawChmodRunDir = true
		}
	}
	if !sawHidden || !sawChmodRunDir {
		t.Fatalf("expected IsHidden 1 and chmod 1770 %s, cmds=%+v", runDir, cmds)
	}

	if err := mgr.RemoveUser(t.Context(), opts, false); err != nil {
		t.Fatalf("RemoveUser failed: %v", err)
	}
	stAfter, err := mgr.Inspect(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if stAfter.Exists || stAfter.GroupExists {
		t.Fatalf("expected user & group removed, got %+v", stAfter)
	}
}

func TestUserManagerRejectsSymlinksAndUnsafeRemoveTargets(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	outside := filepath.Join(tmp, "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	mgr := &UserManager{
		Lookups: UserLookupFuncs{
			LookupGroup: func(string) (int, []string, error) { return 455, []string{"alice"}, nil },
			LookupUser:  func(string) (int, int, string, error) { return 456, 455, filepath.Join(tmp, "home"), nil },
		},
		Run: func(context.Context, string, ...string) ([]byte, error) { return nil, nil },
	}

	// EnsureUser rejects symlink inside HomeDir, RunDir, or state files.
	symHome := filepath.Join(tmp, "sym-home")
	if err := os.Symlink(outside, symHome); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.EnsureUser(t.Context(), UserOptions{
		Username:      "fleet-assistant",
		Groupname:     "fleet-assistant",
		Owner:         "alice",
		OwnerStateDir: filepath.Join(tmp, "owner"),
		HomeDir:       symHome,
		RunDir:        filepath.Join(tmp, "run"),
		SkipPackages:  true,
	}); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected EnsureUser to reject symlink HomeDir, got %v", err)
	}

	realHome := filepath.Join(tmp, "real-home")
	realState := filepath.Join(realHome, ".fleet-assistant")
	if err := os.MkdirAll(realState, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "db"), filepath.Join(realState, "assistant.db")); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.EnsureUser(t.Context(), UserOptions{
		Username:      "fleet-assistant",
		Groupname:     "fleet-assistant",
		Owner:         "alice",
		OwnerStateDir: filepath.Join(tmp, "owner"),
		HomeDir:       realHome,
		RunDir:        filepath.Join(tmp, "run"),
		SkipPackages:  true,
	}); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("expected EnsureUser to reject symlink assistant.db, got %v", err)
	}

	// RemoveUser rejects unsafe usernames and protected/symlink directories.
	for _, badUser := range []string{"../root", "bad user", "-flag", "root/evil"} {
		if err := mgr.RemoveUser(t.Context(), UserOptions{
			Username:  badUser,
			Groupname: "fleet-assistant",
			HomeDir:   filepath.Join(tmp, "Users", "fleet-assistant"),
			RunDir:    filepath.Join(tmp, "run-fleet-assistant"),
		}, false); err == nil {
			t.Fatalf("expected RemoveUser to reject unsafe username %q", badUser)
		}
	}
	for _, badHome := range []string{"/", "/Users", "/tmp", "relative/path", symHome, "/Users/otheruser/nested", "/Users/alice"} {
		if err := mgr.RemoveUser(t.Context(), UserOptions{
			Username:  "fleet-assistant",
			Groupname: "fleet-assistant",
			Owner:     "alice",
			HomeDir:   badHome,
			RunDir:    filepath.Join(tmp, "run-fleet-assistant"),
		}, true); err == nil {
			t.Fatalf("expected RemoveUser(deleteHome=true) to reject protected/invalid HomeDir %q", badHome)
		}
	}
	for _, badRun := range []string{"/", "/tmp", "relative/path", filepath.Join(tmp, "other-run"), symHome} {
		if err := mgr.RemoveUser(t.Context(), UserOptions{
			Username:  "fleet-assistant",
			Groupname: "fleet-assistant",
			RunDir:    badRun,
		}, false); err == nil {
			t.Fatalf("expected RemoveUser to reject unsafe RunDir %q", badRun)
		}
	}
}

func TestUserManagerLinuxEnsureInspectAndRemove(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	ownerState := tmp + "/owner/.fleet"
	runDir := tmp + "/var-run-fleet-assistant"
	homeDir := tmp + "/home/fleet-assistant"

	var userExists, groupExists, ownerInGroup bool
	var cmds [][]string
	mgr := &UserManager{
		GOOS: "linux",
		Lookups: UserLookupFuncs{
			LookupGroup: func(_ string) (int, []string, error) {
				if !groupExists {
					return 0, nil, fmt.Errorf("no group")
				}
				var members []string
				if ownerInGroup {
					members = []string{"alice"}
				}
				return 995, members, nil
			},
			LookupUser: func(_ string) (int, int, string, error) {
				if !userExists {
					return 0, 0, "", fmt.Errorf("no user")
				}
				return 996, 995, homeDir, nil
			},
		},
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			cmds = append(cmds, append([]string{name}, args...))
			full := name + " " + strings.Join(args, " ")
			switch {
			case strings.HasPrefix(full, "groupadd --system"):
				groupExists = true
			case strings.HasPrefix(full, "usermod -aG fleet-assistant alice"):
				ownerInGroup = true
			case strings.HasPrefix(full, "useradd --system"):
				userExists = true
			case strings.HasPrefix(full, "userdel fleet-assistant"):
				userExists = false
			case strings.HasPrefix(full, "groupdel fleet-assistant"):
				groupExists = false
			}
			return nil, nil
		},
	}

	opts := UserOptions{
		Username:      "fleet-assistant",
		Groupname:     "fleet-assistant",
		Owner:         "alice",
		OwnerStateDir: ownerState,
		HomeDir:       homeDir,
		RunDir:        runDir,
		SkipPackages:  true,
	}
	st, err := mgr.EnsureUser(t.Context(), opts)
	if err != nil {
		t.Fatalf("Linux EnsureUser failed: %v", err)
	}
	if !st.Exists || !st.GroupExists || !st.OwnerInGroup {
		t.Fatalf("expected Linux user+group+membership created, got %+v", st)
	}
	var sawGroupAdd, sawUserMod, sawUserAdd, sawTmpfiles bool
	for _, c := range cmds {
		joined := strings.Join(c, " ")
		switch {
		case strings.Contains(joined, "groupadd --system fleet-assistant"):
			sawGroupAdd = true
		case strings.Contains(joined, "usermod -aG fleet-assistant alice"):
			sawUserMod = true
		case strings.Contains(joined, "useradd --system"):
			sawUserAdd = true
		case strings.Contains(joined, "systemd-tmpfiles --create"):
			sawTmpfiles = true
		}
	}
	if !sawGroupAdd || !sawUserMod || !sawUserAdd || !sawTmpfiles {
		t.Fatalf("missing expected Linux commands in %+v", cmds)
	}

	if err := mgr.RemoveUser(t.Context(), opts, false); err != nil {
		t.Fatalf("Linux RemoveUser failed: %v", err)
	}
	stAfter, err := mgr.Inspect(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if stAfter.Exists || stAfter.GroupExists {
		t.Fatalf("expected Linux user & group removed, got %+v", stAfter)
	}
}
