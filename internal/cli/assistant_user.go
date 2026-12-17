package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/system"
)

var (
	assistantUserMgrFactory = system.NewUserManager
	assistantACLMgrFactory  = system.NewACLManager
	installAssistantDaemon  = system.InstallAssistantDaemon
	installObsidianDaemon   = system.InstallAssistantObsidianSyncDaemon
	removeAssistantDaemon   = system.UninstallDaemon
	lookPathOB              = func() string { p, _ := exec.LookPath("ob"); return p }
)

func assistantUserUsageText() string {
	return `usage: fleet assistant user <subcommand> [options]

Subcommands:
  create       provision non-admin macOS assistant user, venv, secrets, and LaunchDaemon
  update       idempotently repair permissions, venv packages, and LaunchDaemons
  status       show OS user, group, sockets, secrets, and granted POSIX ACL paths
  grant-path   grant assistant read_only or read_write macOS POSIX ACL access to a folder
  revoke-path  revoke assistant macOS POSIX ACL access from a folder
  remove       unload daemons, revoke POSIX ACLs, and delete the assistant OS user
`
}

func cmdAssistantUser(args []string, cio *IO) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		cio.printf("%s", assistantUserUsageText())
		return nil
	}
	handlers := map[string]func([]string, *IO) error{
		"create":      cmdAssistantUserCreate,
		"update":      cmdAssistantUserUpdate,
		"status":      cmdAssistantUserStatus,
		"grant-path":  cmdAssistantUserGrantPath,
		"revoke-path": cmdAssistantUserRevokePath,
		"remove":      cmdAssistantUserRemove,
	}
	sub, rest := args[0], args[1:]
	fn, ok := handlers[sub]
	if !ok {
		return fmt.Errorf("unknown assistant user subcommand %q\n\n%s", sub, assistantUserUsageText())
	}
	return fn(rest, cio)
}

func resolveOwnerIdentity() (owner, ownerHome, stateDir string) {
	stateDir = paths.StateDir()
	owner = cmp.Or(strings.TrimSpace(os.Getenv("SUDO_USER")), strings.TrimSpace(os.Getenv("USER")))
	ownerHome = paths.HomeForUser(owner)
	if ownerHome == "" {
		ownerHome, _ = os.UserHomeDir()
	}
	return owner, ownerHome, stateDir
}

func cmdAssistantUserCreate(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant user create", flag.ContinueOnError)
	userName := fs.String("user", paths.DefaultAssistantUser, "non-admin macOS username")
	groupName := fs.String("group", paths.DefaultAssistantGroup, "shared socket group name")
	runDir := fs.String("run-dir", paths.AssistantRunDir(), "shared Unix socket directory")
	vaultPath := fs.String("vault", "", "optional assistant vault folder to grant POSIX ACL access")
	vaultMode := fs.String("vault-mode", system.ACLModeReadWrite, "assistant vault ACL mode (read_only|read_write)")
	obsidianVault := fs.String("obsidian-vault", "", "[deprecated alias for --vault] optional assistant vault folder to grant POSIX ACL access")
	obsidianMode := fs.String("obsidian-mode", "", "[deprecated alias for --vault-mode] assistant vault ACL mode (read_only|read_write)")
	skipVenv := fs.Bool("skip-venv", false, "skip Python uv venv package provisioning")
	skipDaemons := fs.Bool("skip-daemons", false, "skip installing LaunchDaemons")
	untrustedNet := fs.Bool("untrusted-network", false, "allow outbound network during untrusted event runs")
	untrustedNetSet := false
	vaultModeSet := false
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "untrusted-network":
			untrustedNetSet = true
		case "vault-mode":
			vaultModeSet = true
		}
	})
	resolvedVault, resolvedMode, err := resolveCreateVaultFlags(*vaultPath, *vaultMode, *obsidianVault, *obsidianMode, vaultModeSet)
	if err != nil {
		return err
	}

	owner, ownerHome, ownerStateDir := resolveOwnerIdentity()
	pol, err := assistant.LoadOwnerPolicy(ownerStateDir)
	if err != nil {
		return fmt.Errorf("load assistant owner policy: %w", err)
	}
	mgr := assistantUserMgrFactory()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	st, err := mgr.EnsureUser(ctx, system.UserOptions{
		Username:      *userName,
		Groupname:     *groupName,
		Owner:         owner,
		OwnerStateDir: ownerStateDir,
		RunDir:        *runDir,
		BinPath:       paths.InstalledBinaryPath(),
		SkipPackages:  *skipVenv,
		InstallDaemon: !*skipDaemons,
	})
	if err != nil {
		return err
	}

	if untrustedNetSet {
		pol.UntrustedAllowNetwork = *untrustedNet
	}

	if resolvedVault != "" {
		if err := grantOnboardingVaultACL(ctx, cio, &pol, st, ownerHome, ownerStateDir, resolvedVault, resolvedMode, *skipDaemons); err != nil {
			return err
		}
	}
	if err := assistant.SaveOwnerPolicy(ownerStateDir, pol); err != nil {
		return err
	}

	cio.info(fmt.Sprintf("provisioned user=%s (uid=%d group=%s) state=%s venv=%v daemon=%v", st.Username, st.UID, st.Groupname, st.StateDir, st.VenvPythonPath != "", st.DaemonLoaded))
	return nil
}

func resolveCreateVaultFlags(vaultPath, vaultMode, obsidianVault, obsidianMode string, vaultModeSet bool) (string, string, error) {
	vp := strings.TrimSpace(vaultPath)
	ovp := strings.TrimSpace(obsidianVault)
	if vp != "" && ovp != "" && vp != ovp {
		return "", "", errors.New("cannot pass both --vault and --obsidian-vault")
	}
	om := strings.TrimSpace(obsidianMode)
	if vaultModeSet && om != "" && vaultMode != om {
		return "", "", errors.New("cannot pass both --vault-mode and --obsidian-mode")
	}
	resolvedMode := vaultMode
	if !vaultModeSet && om != "" {
		resolvedMode = om
	}
	return cmp.Or(vp, ovp), resolvedMode, nil
}

func grantOnboardingVaultACL(ctx context.Context, cio *IO, pol *assistant.OwnerPolicy, st system.UserStatus, ownerHome, ownerStateDir, vaultPath, mode string, skipDaemons bool) error {
	acl := assistantACLMgrFactory()
	target, err := acl.GrantPathACL(ctx, st.Username, ownerHome, ownerStateDir, vaultPath, mode)
	if err != nil {
		return fmt.Errorf("grant vault ACL: %w", err)
	}
	pol.PathGrants = upsertUserPOSIXGrant(pol.PathGrants, assistant.POSIXPathGrant{
		Path:      target,
		Mode:      mode,
		Reason:    "assistant vault onboarding",
		GrantedAt: time.Now().UTC().Format(time.RFC3339),
		GrantedBy: "cli",
	})
	if skipDaemons {
		return nil
	}
	if _, obsErr := os.Stat(filepath.Join(target, ".obsidian")); obsErr == nil {
		if obBin := lookPathOB(); obBin != "" {
			if dErr := installObsidianDaemon(obBin, "primary", target, st.Username, st.StateDir); dErr != nil {
				cio.printf("warning: obsidian-sync LaunchDaemon install skipped: %v\n", dErr)
			}
		}
	}
	return nil
}

func cmdAssistantUserUpdate(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant user update", flag.ContinueOnError)
	userName := fs.String("user", paths.DefaultAssistantUser, "non-admin macOS username")
	groupName := fs.String("group", paths.DefaultAssistantGroup, "shared socket group name")
	runDir := fs.String("run-dir", paths.AssistantRunDir(), "shared Unix socket directory")
	skipVenv := fs.Bool("skip-venv", false, "skip Python uv venv package update")
	skipDaemons := fs.Bool("skip-daemons", false, "skip updating LaunchDaemons")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}

	owner, _, ownerStateDir := resolveOwnerIdentity()
	mgr := assistantUserMgrFactory()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	st, err := mgr.EnsureUser(ctx, system.UserOptions{
		Username:      *userName,
		Groupname:     *groupName,
		Owner:         owner,
		OwnerStateDir: ownerStateDir,
		RunDir:        *runDir,
		BinPath:       paths.InstalledBinaryPath(),
		SkipPackages:  *skipVenv,
		InstallDaemon: !*skipDaemons,
	})
	if err != nil {
		return err
	}
	if !*skipDaemons && mgr.Run != nil {
		if dErr := installAssistantDaemon(paths.InstalledBinaryPath(), st.Username, st.StateDir, st.StateDir); dErr != nil {
			return dErr
		}
	}
	cio.info(fmt.Sprintf("updated assistant user=%s (uid=%d state=%s models=%d migrated=%d daemon=%v)", st.Username, st.UID, st.StateDir, st.ModelsPresent, st.ModelsMigrated, st.DaemonLoaded))
	return nil
}

func cmdAssistantUserStatus(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant user status", flag.ContinueOnError)
	userName := fs.String("user", paths.DefaultAssistantUser, "non-admin macOS username")
	groupName := fs.String("group", paths.DefaultAssistantGroup, "shared socket group name")
	runDir := fs.String("run-dir", paths.AssistantRunDir(), "shared Unix socket directory")
	jsonOut := fs.Bool("json", false, "emit machine-readable JSON")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}

	owner, _, ownerStateDir := resolveOwnerIdentity()
	mgr := assistantUserMgrFactory()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	st, err := mgr.Inspect(ctx, system.UserOptions{
		Username:      *userName,
		Groupname:     *groupName,
		Owner:         owner,
		OwnerStateDir: ownerStateDir,
		RunDir:        *runDir,
	})
	if err != nil {
		return err
	}
	pol, pErr := assistant.LoadOwnerPolicy(ownerStateDir)
	if pErr != nil {
		return fmt.Errorf("load assistant owner policy: %w", pErr)
	}

	if *jsonOut {
		enc := json.NewEncoder(cio.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{
			"user":   st,
			"policy": pol,
		})
	}

	cio.printf("user:              %s (exists=%v uid=%d group=%s owner_in_group=%v)\n", st.Username, st.Exists, st.UID, st.Groupname, st.OwnerInGroup)
	cio.printf("state/run:         %s | %s (ready=%v)\n", st.StateDir, st.RunDir, st.RunDirReady)
	cio.printf("tokens/sockets:    rpc_token=%v admin_token=%v assistant.sock=%v fleet-rpc.sock=%v\n", st.RPCTokenReady, st.AdminTokenReady, st.AssistantSock, st.FleetRPCSock)
	cio.printf("runtimes/daemon:   venv=%q bun=%q models=%d daemon=%v\n", st.VenvPythonPath, st.BunPath, st.ModelsPresent, st.DaemonLoaded)
	cio.printf("untrusted_net:     %v | event_trust_rules=%d | path_acl_grants=%d\n", pol.UntrustedAllowNetwork, len(pol.EventTrust), len(pol.PathGrants))
	cio.printf("owner_host_exec:   %v\n", pol.Capabilities.OwnerHostExec)
	for _, g := range pol.PathGrants {
		cio.printf("  - %-10s %s (%s)\n", g.Mode, g.Path, cmp.Or(g.Reason, "manual"))
	}
	return nil
}

func cmdAssistantUserGrantPath(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant user grant-path", flag.ContinueOnError)
	userName := fs.String("user", paths.DefaultAssistantUser, "non-admin macOS username")
	mode := fs.String("mode", system.ACLModeReadOnly, "ACL mode (read_only|read_write)")
	reason := fs.String("reason", "", "audit reason for grant")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: fleet assistant user grant-path <path> [--mode read_only|read_write] [--reason ...]")
	}

	_, ownerHome, ownerStateDir := resolveOwnerIdentity()
	pol, err := assistant.LoadOwnerPolicy(ownerStateDir)
	if err != nil {
		return fmt.Errorf("load assistant owner policy: %w", err)
	}
	acl := assistantACLMgrFactory()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	target, err := acl.GrantPathACL(ctx, *userName, ownerHome, ownerStateDir, pos[0], *mode)
	if err != nil {
		return err
	}
	pol.PathGrants = upsertUserPOSIXGrant(pol.PathGrants, assistant.POSIXPathGrant{
		Path:      target,
		Mode:      *mode,
		Reason:    strings.TrimSpace(*reason),
		GrantedAt: time.Now().UTC().Format(time.RFC3339),
		GrantedBy: "cli",
	})
	if err := assistant.SaveOwnerPolicy(ownerStateDir, pol); err != nil {
		return err
	}
	cio.info(fmt.Sprintf("granted %s %s POSIX ACL on %s", *userName, *mode, target))
	return nil
}

func cmdAssistantUserRevokePath(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant user revoke-path", flag.ContinueOnError)
	userName := fs.String("user", paths.DefaultAssistantUser, "non-admin macOS username")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("usage: fleet assistant user revoke-path <path>")
	}

	_, ownerHome, ownerStateDir := resolveOwnerIdentity()
	pol, err := assistant.LoadOwnerPolicy(ownerStateDir)
	if err != nil {
		return fmt.Errorf("load assistant owner policy: %w", err)
	}
	raw := strings.TrimSpace(pos[0])
	expanded := raw
	if strings.HasPrefix(expanded, "~/") && ownerHome != "" {
		expanded = filepath.Join(ownerHome, strings.TrimPrefix(expanded, "~/"))
	}
	expanded = filepath.Clean(expanded)
	resolved := expanded
	if rPath, sErr := filepath.EvalSymlinks(expanded); sErr == nil && rPath != "" {
		resolved = rPath
	}

	acl := assistantACLMgrFactory()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := acl.RevokePathACL(ctx, *userName, resolved); err != nil {
		return err
	}

	kept := pol.PathGrants[:0]
	for _, g := range pol.PathGrants {
		cp := filepath.Clean(g.Path)
		if cp == resolved || cp == expanded || cp == filepath.Clean(raw) {
			continue
		}
		kept = append(kept, g)
	}
	pol.PathGrants = kept
	if err := assistant.SaveOwnerPolicy(ownerStateDir, pol); err != nil {
		return err
	}
	cio.info(fmt.Sprintf("revoked %s POSIX ACL from %s", *userName, resolved))
	return nil
}

func cmdAssistantUserRemove(args []string, cio *IO) error {
	fs := flag.NewFlagSet("assistant user remove", flag.ContinueOnError)
	userName := fs.String("user", paths.DefaultAssistantUser, "non-admin macOS username")
	groupName := fs.String("group", paths.DefaultAssistantGroup, "shared socket group name")
	runDir := fs.String("run-dir", paths.AssistantRunDir(), "shared Unix socket directory")
	purge := fs.Bool("purge", false, "also delete the assistant user's home directory and state")
	yes := fs.Bool("yes", false, "confirm removal without interactive prompt")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	if !*yes {
		return errors.New("pass --yes to confirm unloading assistant daemons and removing the assistant OS user")
	}

	owner, _, ownerStateDir := resolveOwnerIdentity()
	pol, err := assistant.LoadOwnerPolicy(ownerStateDir)
	if err != nil {
		return fmt.Errorf("load assistant owner policy: %w", err)
	}
	acl := assistantACLMgrFactory()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	_ = removeAssistantDaemon(paths.AssistantLabel)
	_ = removeAssistantDaemon(paths.ObsidianSyncLabelFor("primary"))

	if len(pol.PathGrants) > 0 {
		for _, g := range pol.PathGrants {
			_ = acl.RevokePathACL(ctx, *userName, g.Path)
		}
		pol.PathGrants = nil
		if sErr := assistant.SaveOwnerPolicy(ownerStateDir, pol); sErr != nil {
			return sErr
		}
	}

	mgr := assistantUserMgrFactory()
	if err := mgr.RemoveUser(ctx, system.UserOptions{
		Username:      *userName,
		Groupname:     *groupName,
		Owner:         owner,
		OwnerStateDir: ownerStateDir,
		RunDir:        *runDir,
	}, *purge); err != nil {
		return err
	}
	cio.info(fmt.Sprintf("removed assistant user=%s (purge=%v)", *userName, *purge))
	return nil
}

func upsertUserPOSIXGrant(grants []assistant.POSIXPathGrant, grant assistant.POSIXPathGrant) []assistant.POSIXPathGrant {
	cleanTarget := filepath.Clean(grant.Path)
	out := make([]assistant.POSIXPathGrant, 0, len(grants)+1)
	replaced := false
	for _, g := range grants {
		if filepath.Clean(g.Path) == cleanTarget {
			out = append(out, grant)
			replaced = true
			continue
		}
		out = append(out, g)
	}
	if !replaced {
		out = append(out, grant)
	}
	return out
}
