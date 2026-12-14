package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/system"
)

func TestCLIAssistantUserOnboardingLifecycleAndOpen(t *testing.T) {
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "owner-state")
	runDir := filepath.Join(tmp, "run-fleet-assistant")
	vaultDir := filepath.Join(tmp, "AssistantVault")
	for _, d := range []string{stateDir, runDir, vaultDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FLEET_STATE_DIR", stateDir)
	t.Setenv("FLEET_ASSISTANT_RUN_DIR", runDir)

	var recordedCmds []string
	var recordedBinPaths []string
	var daemonInstalls int
	var daemonRemovals []string

	origUserMgr := assistantUserMgrFactory
	origACLMgr := assistantACLMgrFactory
	origInstallDaemon := installAssistantDaemon
	origInstallObsidian := installObsidianDaemon
	origRemoveDaemon := removeAssistantDaemon
	origLookPathOB := lookPathOB
	t.Cleanup(func() {
		assistantUserMgrFactory = origUserMgr
		assistantACLMgrFactory = origACLMgr
		installAssistantDaemon = origInstallDaemon
		installObsidianDaemon = origInstallObsidian
		removeAssistantDaemon = origRemoveDaemon
		lookPathOB = origLookPathOB
	})

	assistantHome := filepath.Join(tmp, "assistant-home")
	_ = os.MkdirAll(filepath.Join(assistantHome, ".fleet-assistant"), 0o750)

	assistantUserMgrFactory = func() *system.UserManager {
		return &system.UserManager{
			Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
				recordedCmds = append(recordedCmds, name+" "+strings.Join(args, " "))
				return nil, nil
			},
			Lookups: system.UserLookupFuncs{
				LookupUser: func(username string) (int, int, string, error) {
					if username == "fleet-assistant" {
						return 451, 451, assistantHome, nil
					}
					return 0, 0, "", os.ErrNotExist
				},
				LookupGroup: func(group string) (int, []string, error) {
					if group == "fleet-assistant" {
						return 451, []string{"owner", "fleet-assistant"}, nil
					}
					return 0, nil, os.ErrNotExist
				},
			},
		}
	}
	assistantACLMgrFactory = func() *system.ACLManager {
		return &system.ACLManager{
			Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
				recordedCmds = append(recordedCmds, name+" "+strings.Join(args, " "))
				if name == "ls" {
					return []byte("drwxr-xr-x+ 2 owner staff 64 Jan 1 00:00 " + vaultDir + "\n 0: user:fleet-assistant allow read,write,append,execute\n"), nil
				}
				return nil, nil
			},
		}
	}
	installAssistantDaemon = func(binPath, _, _, _ string) error {
		recordedBinPaths = append(recordedBinPaths, binPath)
		daemonInstalls++
		return nil
	}
	installObsidianDaemon = func(string, string, string, string, string) error {
		t.Fatalf("did not expect obsidian-sync LaunchDaemon install for plain vault")
		return nil
	}
	lookPathOB = func() string { return "/opt/homebrew/bin/ob" }
	removeAssistantDaemon = func(label string) error {
		daemonRemovals = append(daemonRemovals, label)
		return nil
	}

	// 1. `fleet assistant user create --vault <dir> --untrusted-network`
	var out, errBuf bytes.Buffer
	rc := Run([]string{
		"assistant", "user", "create",
		"--run-dir", runDir,
		"--vault", vaultDir,
		"--untrusted-network",
		"--skip-venv",
	}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || !strings.Contains(out.String(), "provisioned user=fleet-assistant") {
		t.Fatalf("assistant user create failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}

	pol, err := assistant.LoadOwnerPolicy(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if !pol.UntrustedAllowNetwork || len(pol.PathGrants) != 1 || pol.PathGrants[0].Mode != system.ACLModeReadWrite {
		t.Fatalf("unexpected OwnerPolicy after user create: %+v", pol)
	}

	// 2. `fleet assistant user update`
	out.Reset()
	rc = Run([]string{"assistant", "user", "update", "--run-dir", runDir, "--skip-venv"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || daemonInstalls != 1 {
		t.Fatalf("assistant user update failed: rc=%d daemonInstalls=%d out=%q err=%q", rc, daemonInstalls, out.String(), errBuf.String())
	}
	if len(recordedBinPaths) != 1 || recordedBinPaths[0] != paths.InstalledBinaryPath() {
		t.Fatalf("expected LaunchDaemon BinPath=%q, got %v", paths.InstalledBinaryPath(), recordedBinPaths)
	}

	// 3. `fleet assistant user grant-path <dir>` + `status --json` + `revoke-path <dir>`
	extraDir := filepath.Join(tmp, "Projects")
	if err := os.MkdirAll(extraDir, 0o755); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	rc = Run([]string{"assistant", "user", "grant-path", extraDir, "--mode", "read_only", "--reason", "code read"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 {
		t.Fatalf("grant-path failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
	out.Reset()
	rc = Run([]string{"assistant", "user", "status", "--run-dir", runDir, "--json"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 {
		t.Fatalf("user status --json failed: rc=%d err=%q", rc, errBuf.String())
	}
	var stPayload struct {
		User   system.UserStatus     `json:"user"`
		Policy assistant.OwnerPolicy `json:"policy"`
	}
	if err := json.Unmarshal(out.Bytes(), &stPayload); err != nil {
		t.Fatal(err)
	}
	if !stPayload.User.Exists || len(stPayload.Policy.PathGrants) != 2 {
		t.Fatalf("unexpected status JSON: %+v", stPayload)
	}

	out.Reset()
	rc = Run([]string{"assistant", "user", "revoke-path", extraDir}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 {
		t.Fatalf("revoke-path failed: rc=%d err=%q", rc, errBuf.String())
	}
	pol, _ = assistant.LoadOwnerPolicy(stateDir)
	if len(pol.PathGrants) != 1 {
		t.Fatalf("expected 1 path grant remaining after revoke-path, got %+v", pol.PathGrants)
	}

	// 4. `fleet assistant user remove` requires `--yes`; succeeds with `--yes`.
	errBuf.Reset()
	if rc := Run([]string{"assistant", "user", "remove"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf}); rc == 0 || !strings.Contains(errBuf.String(), "--yes") {
		t.Fatalf("expected --yes requirement error, got rc=%d err=%q", rc, errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"assistant", "user", "remove", "--run-dir", runDir, "--yes"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || len(daemonRemovals) < 2 {
		t.Fatalf("user remove --yes failed: rc=%d removals=%v err=%q", rc, daemonRemovals, errBuf.String())
	}
	pol, _ = assistant.LoadOwnerPolicy(stateDir)
	if len(pol.PathGrants) != 0 {
		t.Fatalf("expected all tracked path grants cleared after remove, got %+v", pol.PathGrants)
	}

	// 5. `fleet assistant open --print-only` prints local auth URL with admin.token.
	if err := os.WriteFile(paths.AdminTokenPath(stateDir), []byte("tok-open-123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	rc = Run([]string{"assistant", "open", "--port", "7443", "--print-only"}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
	if rc != 0 || strings.TrimSpace(out.String()) != "http://127.0.0.1:7443/v1/auth/local?token=tok-open-123" {
		t.Fatalf("assistant open unexpected: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
	if len(recordedCmds) == 0 {
		t.Fatal("expected recorded mock OS commands")
	}
}

func TestCLIAssistantUserFailsClosedOnCorruptPolicy(t *testing.T) {
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "owner-state")
	runDir := filepath.Join(tmp, "run-fleet-assistant")
	grantDir := filepath.Join(tmp, "Docs")
	for _, d := range []string{stateDir, runDir, grantDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FLEET_STATE_DIR", stateDir)
	t.Setenv("FLEET_ASSISTANT_RUN_DIR", runDir)
	corruptRaw := []byte("{corrupt-json")
	polPath := paths.AssistantPolicyPath(stateDir)
	if err := os.WriteFile(polPath, corruptRaw, 0o640); err != nil {
		t.Fatal(err)
	}

	origUserMgr := assistantUserMgrFactory
	origACLMgr := assistantACLMgrFactory
	origRemoveDaemon := removeAssistantDaemon
	t.Cleanup(func() {
		assistantUserMgrFactory = origUserMgr
		assistantACLMgrFactory = origACLMgr
		removeAssistantDaemon = origRemoveDaemon
	})
	assistantUserMgrFactory = func() *system.UserManager {
		return &system.UserManager{
			Run: func(context.Context, string, ...string) ([]byte, error) { return nil, nil },
			Lookups: system.UserLookupFuncs{
				LookupUser: func(string) (int, int, string, error) { return 451, 451, tmp, nil },
				LookupGroup: func(string) (int, []string, error) {
					return 451, []string{"owner", "fleet-assistant"}, nil
				},
			},
		}
	}
	assistantACLMgrFactory = func() *system.ACLManager {
		return &system.ACLManager{
			Run: func(context.Context, string, ...string) ([]byte, error) { return nil, nil },
		}
	}
	removeAssistantDaemon = func(string) error { return nil }

	for _, args := range [][]string{
		{"assistant", "user", "create", "--skip-venv", "--skip-daemons"},
		{"assistant", "user", "status", "--run-dir", runDir},
		{"assistant", "user", "grant-path", grantDir},
		{"assistant", "user", "revoke-path", grantDir},
		{"assistant", "user", "remove", "--run-dir", runDir, "--yes"},
	} {
		var out, errBuf bytes.Buffer
		rc := Run(args, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf})
		if rc == 0 {
			t.Fatalf("expected %v to fail closed on corrupt policy, got rc=0 out=%q", args, out.String())
		}
		got, rErr := os.ReadFile(polPath)
		if rErr != nil || !bytes.Equal(got, corruptRaw) {
			t.Fatalf("%v overwrote corrupt policy file: err=%v got=%q", args, rErr, string(got))
		}
	}
}

func TestCLIAssistantUserVaultFlagsAndObsidianSyncGuard(t *testing.T) {
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "owner-state")
	runDir := filepath.Join(tmp, "run-fleet-assistant")
	plainVault := filepath.Join(tmp, "PlainVault")
	linkedVault := filepath.Join(tmp, "LinkedVault")
	for _, d := range []string{stateDir, runDir, plainVault, filepath.Join(linkedVault, ".obsidian")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("FLEET_STATE_DIR", stateDir)
	t.Setenv("FLEET_ASSISTANT_RUN_DIR", runDir)

	origUserMgr := assistantUserMgrFactory
	origACLMgr := assistantACLMgrFactory
	origInstallDaemon := installAssistantDaemon
	origInstallObsidian := installObsidianDaemon
	origLookPathOB := lookPathOB
	t.Cleanup(func() {
		assistantUserMgrFactory = origUserMgr
		assistantACLMgrFactory = origACLMgr
		installAssistantDaemon = origInstallDaemon
		installObsidianDaemon = origInstallObsidian
		lookPathOB = origLookPathOB
	})

	assistantUserMgrFactory = func() *system.UserManager {
		return &system.UserManager{
			Run: func(context.Context, string, ...string) ([]byte, error) { return nil, nil },
			Lookups: system.UserLookupFuncs{
				LookupUser: func(string) (int, int, string, error) { return 451, 451, tmp, nil },
				LookupGroup: func(string) (int, []string, error) {
					return 451, []string{"owner", "fleet-assistant"}, nil
				},
			},
		}
	}
	assistantACLMgrFactory = func() *system.ACLManager {
		return &system.ACLManager{
			Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
				if name == "ls" {
					target := args[len(args)-1]
					return []byte("drwxr-xr-x+ 2 owner staff 64 Jan 1 00:00 " + target + "\n 0: user:fleet-assistant allow read,execute\n"), nil
				}
				return nil, nil
			},
		}
	}
	installAssistantDaemon = func(string, string, string, string) error { return nil }
	lookPathOB = func() string { return "/opt/homebrew/bin/ob" }

	wantLinkedDir, evalErr := filepath.EvalSymlinks(linkedVault)
	if evalErr != nil {
		wantLinkedDir = linkedVault
	}
	obsidianInstalls := 0
	installObsidianDaemon = func(obBin, vaultName, vaultDir, username, _ string) error {
		obsidianInstalls++
		if obBin != "/opt/homebrew/bin/ob" || vaultName != "primary" || vaultDir != wantLinkedDir || username != "fleet-assistant" {
			t.Fatalf("unexpected obsidian daemon args: ob=%q name=%q dir=%q (want %q) user=%q", obBin, vaultName, vaultDir, wantLinkedDir, username)
		}
		return nil
	}

	// Conflicting --vault and --obsidian-vault flags must fail.
	var out, errBuf bytes.Buffer
	if rc := Run([]string{
		"assistant", "user", "create",
		"--run-dir", runDir,
		"--vault", plainVault,
		"--obsidian-vault", linkedVault,
		"--skip-venv",
	}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf}); rc == 0 || !strings.Contains(errBuf.String(), "cannot pass both --vault and --obsidian-vault") {
		t.Fatalf("expected conflicting vault flag error, got rc=%d err=%q", rc, errBuf.String())
	}

	// Conflicting --vault-mode and --obsidian-mode flags must fail.
	out.Reset()
	errBuf.Reset()
	if rc := Run([]string{
		"assistant", "user", "create",
		"--run-dir", runDir,
		"--vault", plainVault,
		"--vault-mode", system.ACLModeReadOnly,
		"--obsidian-mode", system.ACLModeReadWrite,
		"--skip-venv",
	}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf}); rc == 0 || !strings.Contains(errBuf.String(), "cannot pass both --vault-mode and --obsidian-mode") {
		t.Fatalf("expected conflicting mode flag error, got rc=%d err=%q", rc, errBuf.String())
	}

	// Deprecated --obsidian-vault and --obsidian-mode on a plain vault must succeed without installing obsidian-sync daemon.
	out.Reset()
	errBuf.Reset()
	if rc := Run([]string{
		"assistant", "user", "create",
		"--run-dir", runDir,
		"--obsidian-vault", plainVault,
		"--obsidian-mode", system.ACLModeReadOnly,
		"--skip-venv",
	}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf}); rc != 0 {
		t.Fatalf("deprecated alias create failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
	if obsidianInstalls != 0 {
		t.Fatalf("expected 0 obsidian daemon installs for plain vault, got %d", obsidianInstalls)
	}
	pol, err := assistant.LoadOwnerPolicy(stateDir)
	if err != nil || len(pol.PathGrants) != 1 || pol.PathGrants[0].Mode != system.ACLModeReadOnly {
		t.Fatalf("unexpected policy after deprecated alias create: err=%v pol=%+v", err, pol)
	}

	// Linked vault (.obsidian exists) + ob in PATH installs obsidian-sync daemon once.
	out.Reset()
	errBuf.Reset()
	if rc := Run([]string{
		"assistant", "user", "create",
		"--run-dir", runDir,
		"--vault", linkedVault,
		"--vault-mode", system.ACLModeReadOnly,
		"--skip-venv",
	}, &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errBuf}); rc != 0 {
		t.Fatalf("linked vault create failed: rc=%d out=%q err=%q", rc, out.String(), errBuf.String())
	}
	if obsidianInstalls != 1 {
		t.Fatalf("expected 1 obsidian daemon install for linked vault, got %d", obsidianInstalls)
	}
}
