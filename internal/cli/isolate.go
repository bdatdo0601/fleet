package cli

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/system"
)

var isolatedHubStateFiles = []string{
	"ca.key",
	"ca.crt",
	"fleet.db",
	"fleet.db-wal",
	"fleet.db-shm",
	"auth.json",
	"identity.key",
	"identity.pub",
	"session.key",
	"ssh_user_ca",
	"ssh_user_ca.pub",
	"edge.token",
	"admin.token",
	"assistant-approval.key",
	"assistant-rpc.token",
	"assistant-policy.json",
	"op-service-account.token",
	"proxy.json",
}

func copyFilePreserveMode(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func copyDirRecursive(srcDir, dstDir string) (int, error) {
	copied := 0
	err := filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		if err := copyFilePreserveMode(path, target); err != nil {
			return err
		}
		copied++
		return nil
	})
	return copied, err
}

func cmdIsolateLighthouse(args []string, cio *IO) error {
	flagSet := flag.NewFlagSet("isolate-lighthouse", flag.ContinueOnError)
	dryRun := flagSet.Bool("dry-run", false, "print planned actions without modifying users or files")
	ownerFlag := flagSet.String("owner", "", "owner username whose ~/.fleet state to copy (default: current user)")
	srcFlag := flagSet.String("source", "", "source state directory (default: <owner>/.fleet)")
	hubDirFlag := flagSet.String("hub-dir", paths.DefaultHubStateDir, "destination state directory for _fleet-hub")
	hubRunFlag := flagSet.String("hub-run-dir", paths.DefaultHubRunDir, "destination run directory for _fleet-hub")
	skipPlugins := flagSet.Bool("skip-plugins", false, "skip provisioning _fleet-plugins user")
	pos, err := parseFlagsInterspersed(flagSet, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}

	owner := cmp.Or(strings.TrimSpace(*ownerFlag), currentUsername())
	srcDir := cmp.Or(strings.TrimSpace(*srcFlag), paths.StateDirForOwner(owner))
	hubDir := strings.TrimSpace(*hubDirFlag)
	hubRunDir := strings.TrimSpace(*hubRunFlag)

	if *dryRun {
		cio.printf("[dry-run] ensure service user %s (group %s), state=%s, run=%s\n",
			paths.DefaultHubUser, paths.DefaultHubGroup, hubDir, hubRunDir)
		if !*skipPlugins {
			cio.printf("[dry-run] ensure service user %s (group %s), state=%s\n",
				paths.DefaultPluginsUser, paths.DefaultPluginsGroup, paths.DefaultPluginsStateDir)
		}
		for _, name := range isolatedHubStateFiles {
			src := filepath.Join(srcDir, name)
			if _, sErr := os.Stat(src); sErr == nil {
				cio.printf("[dry-run] copy %s -> %s\n", src, filepath.Join(hubDir, name))
			}
		}
		tlsSrc := paths.TLSDir(srcDir)
		if _, sErr := os.Stat(tlsSrc); sErr == nil {
			cio.printf("[dry-run] copy dir %s -> %s\n", tlsSrc, paths.TLSDir(hubDir))
		}
		cio.printf("[dry-run] chown -R %s:%s %s %s\n", paths.DefaultHubUser, paths.DefaultHubGroup, hubDir, hubRunDir)
		cio.printf("[dry-run] source state at %s is preserved untouched\n", srcDir)
		return nil
	}

	if !system.IsRoot() {
		return errors.New("fleet isolate-lighthouse must run as root (or pass --dry-run)")
	}

	mgr := system.NewUserManager()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	hubStatus, err := mgr.EnsureServiceUser(ctx, system.ServiceUserSpec{
		Username:   paths.DefaultHubUser,
		Groupname:  paths.DefaultHubGroup,
		RealName:   "Fleet Hub Service",
		HomeDir:    hubDir,
		StateDir:   hubDir,
		RunDir:     hubRunDir,
		Dirs:       []string{hubDir, paths.TLSDir(hubDir)},
		DirMode:    "0750",
		RunDirMode: "0750",
	})
	if err != nil {
		return fmt.Errorf("provision %s: %w", paths.DefaultHubUser, err)
	}
	cio.info(fmt.Sprintf("ensured %s (uid=%d gid=%d)", hubStatus.Username, hubStatus.UID, hubStatus.GID))

	if !*skipPlugins {
		plugStatus, pErr := mgr.EnsurePluginsUser(ctx, "")
		if pErr != nil {
			return fmt.Errorf("provision %s: %w", paths.DefaultPluginsUser, pErr)
		}
		cio.info(fmt.Sprintf("ensured %s (uid=%d gid=%d)", plugStatus.Username, plugStatus.UID, plugStatus.GID))
	}

	copied := 0
	for _, name := range isolatedHubStateFiles {
		src := filepath.Join(srcDir, name)
		if _, sErr := os.Lstat(src); errors.Is(sErr, os.ErrNotExist) {
			continue
		} else if sErr != nil {
			return sErr
		}
		dst := filepath.Join(hubDir, name)
		if err := copyFilePreserveMode(src, dst); err != nil {
			return fmt.Errorf("copy %s -> %s: %w", src, dst, err)
		}
		copied++
	}
	if tlsSrc := paths.TLSDir(srcDir); func() bool {
		fi, sErr := os.Stat(tlsSrc)
		return sErr == nil && fi.IsDir()
	}() {
		n, cErr := copyDirRecursive(tlsSrc, paths.TLSDir(hubDir))
		if cErr != nil {
			return fmt.Errorf("copy tls dir: %w", cErr)
		}
		copied += n
	}

	// Chown copied files and run dir to _fleet-hub:_fleet-hub without wiping source CA or DBs.
	for _, dir := range []string{hubDir, hubRunDir} {
		if err := filepath.WalkDir(dir, func(p string, _ fs.DirEntry, wErr error) error {
			if wErr != nil {
				return wErr
			}
			return os.Chown(p, hubStatus.UID, hubStatus.GID)
		}); err != nil {
			return fmt.Errorf("chown %s: %w", dir, err)
		}
	}
	cio.info(fmt.Sprintf("copied %d file(s) from %s to %s (source preserved)", copied, srcDir, hubDir))
	return nil
}

func parseOnOffFlag(flagName, raw string) (*bool, error) {
	val := strings.ToLower(strings.TrimSpace(raw))
	if val == "" {
		return nil, nil
	}
	switch val {
	case "on", "true", "1":
		b := true
		return &b, nil
	case "off", "false", "0":
		b := false
		return &b, nil
	default:
		return nil, fmt.Errorf("--%s must be 'on' or 'off' (got %q)", flagName, raw)
	}
}

func cmdLockdown(args []string, cio *IO) error {
	fs := flag.NewFlagSet("lockdown", flag.ContinueOnError)
	sshVNC := fs.String("ssh-vnc", "", "enable or disable standing SSH/VNC/relays (on|off)")
	tlsEnforce := fs.String("tls-enforce", "", "enable or disable strict HTTPS-only enforcement (on|off)")
	loopbackEdgeOnly := fs.String("loopback-edge-only", "", "require X-Fleet-Edge-Token on direct loopback calls (on|off)")
	pos, err := parseFlagsInterspersed(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(pos, " "))
	}
	sshVNCVal, err := parseOnOffFlag("ssh-vnc", *sshVNC)
	if err != nil {
		return err
	}
	tlsEnforceVal, err := parseOnOffFlag("tls-enforce", *tlsEnforce)
	if err != nil {
		return err
	}
	loopbackVal, err := parseOnOffFlag("loopback-edge-only", *loopbackEdgeOnly)
	if err != nil {
		return err
	}
	if sshVNCVal == nil && tlsEnforceVal == nil && loopbackVal == nil {
		return errors.New("usage: fleet lockdown [--ssh-vnc=on|off] [--tls-enforce=on|off] [--loopback-edge-only=on|off]")
	}
	body := map[string]any{}
	if sshVNCVal != nil {
		body["ssh_vnc_disabled"] = !*sshVNCVal
	}
	if tlsEnforceVal != nil {
		body["tls_enforced"] = *tlsEnforceVal
	}
	if loopbackVal != nil {
		body["loopback_edge_token_only"] = *loopbackVal
	}
	api, err := client.ResolveAPI("")
	if err != nil {
		return err
	}
	var resp struct {
		TLSEnforced           bool `json:"tls_enforced"`
		SSHVNCDisabled        bool `json:"ssh_vnc_disabled"`
		LoopbackEdgeTokenOnly bool `json:"loopback_edge_token_only"`
	}
	if err := client.Call(api, http.MethodPost, "/v1/settings/hardening", body, 15*time.Second, nil, &resp); err != nil {
		return err
	}
	cio.printf("tls_enforced:             %t\n", resp.TLSEnforced)
	cio.printf("ssh_vnc_disabled:         %t\n", resp.SSHVNCDisabled)
	cio.printf("loopback_edge_token_only: %t\n", resp.LoopbackEdgeTokenOnly)
	return nil
}
