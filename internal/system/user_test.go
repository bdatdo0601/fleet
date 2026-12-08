package system

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestUserManagerEnsureInspectAndRemove(t *testing.T) {
	tmp := t.TempDir()
	ownerState := tmp + "/owner/.fleet"
	runDir := tmp + "/var-run-fleet-assistant"
	homeDir := tmp + "/Users/fleet-assistant"

	var userExists, groupExists, ownerInGroup bool
	var cmds [][]string
	mgr := &UserManager{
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
