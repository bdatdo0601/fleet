package system

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
)

const assistantTmpfilesPath = "/etc/tmpfiles.d/fleet-assistant.conf"

func parseGetentGroup(out string) (int, []string, bool) {
	line := strings.TrimSpace(out)
	if line == "" {
		return 0, nil, false
	}
	fields := strings.Split(line, ":")
	if len(fields) < 4 {
		return 0, nil, false
	}
	gid, err := strconv.Atoi(strings.TrimSpace(fields[2]))
	if err != nil || gid <= 0 {
		return 0, nil, false
	}
	var members []string
	for member := range strings.SplitSeq(fields[3], ",") {
		if m := strings.TrimSpace(member); m != "" {
			members = append(members, m)
		}
	}
	return gid, members, true
}

func parseGetentPasswd(out string) (int, int, string, bool) {
	line := strings.TrimSpace(out)
	if line == "" {
		return 0, 0, "", false
	}
	fields := strings.Split(line, ":")
	if len(fields) < 7 {
		return 0, 0, "", false
	}
	uid, uErr := strconv.Atoi(strings.TrimSpace(fields[2]))
	gid, gErr := strconv.Atoi(strings.TrimSpace(fields[3]))
	if uErr != nil || gErr != nil || uid <= 0 {
		return 0, 0, "", false
	}
	return uid, gid, strings.TrimSpace(fields[5]), true
}

func (m *UserManager) ensureLinuxUserAccount(ctx context.Context, opts UserOptions, gid int) (int, error) {
	uid, _, _, usrOK := m.lookupUser(ctx, opts.Username)
	if usrOK {
		return uid, nil
	}
	shell := "/bin/sh"
	if fi, err := os.Stat("/bin/bash"); err == nil && !fi.IsDir() {
		shell = "/bin/bash"
	}
	if out, err := m.runSudo(ctx,
		"useradd", "--system",
		"--gid", strconv.Itoa(gid),
		"--home-dir", opts.HomeDir,
		"--create-home",
		"--shell", shell,
		"--comment", "Fleet Assistant",
		opts.Username,
	); err != nil {
		return 0, fmt.Errorf("useradd %s: %w (%s)", opts.Username, err, strings.TrimSpace(string(out)))
	}
	uid, _, _, usrOK = m.lookupUser(ctx, opts.Username)
	if !usrOK {
		return 0, fmt.Errorf("user %s created but lookup failed", opts.Username)
	}
	return uid, nil
}

func buildAssistantTmpfilesConf(opts UserOptions) string {
	owner := cmp.Or(strings.TrimSpace(opts.Owner), "root")
	return fmt.Sprintf("d %s 1770 %s %s -\n", opts.RunDir, owner, opts.Groupname)
}

func (m *UserManager) ensureLinuxTmpfiles(ctx context.Context, opts UserOptions) {
	conf := buildAssistantTmpfilesConf(opts)
	if m != nil && m.Run != nil {
		_, _ = m.runSudo(ctx, "sh", "-c", fmt.Sprintf("printf %%s %q > %s", conf, assistantTmpfilesPath))
		_, _ = m.runSudo(ctx, "systemd-tmpfiles", "--create", assistantTmpfilesPath)
		return
	}
	if _, err := WriteRootFile(assistantTmpfilesPath, conf, 0o644); err == nil { //nolint:contextcheck // WriteRootFile manages its own bounded command timeout
		_, _ = m.runSudo(ctx, "systemd-tmpfiles", "--create", assistantTmpfilesPath)
	}
}

func (m *UserManager) removeLinuxUser(ctx context.Context, owner, cleanUser, cleanGroup, cleanRunDir, cleanHomeDir string, deleteHome bool) error {
	if _, _, _, ok := m.lookupUser(ctx, cleanUser); ok {
		if out, err := m.runSudo(ctx, "userdel", cleanUser); err != nil {
			return fmt.Errorf("delete user %s: %w (%s)", cleanUser, err, strings.TrimSpace(string(out)))
		}
	}
	if _, _, ok := m.lookupGroup(ctx, cleanGroup); ok {
		if owner != "" && owner != "root" {
			_, _ = m.runSudo(ctx, "gpasswd", "-d", owner, cleanGroup)
		}
		_, _ = m.runSudo(ctx, "groupdel", cleanGroup)
	}
	_, _ = m.runSudo(ctx, "rm", "-f", assistantTmpfilesPath)
	if cleanRunDir != "" {
		_, _ = m.runSudo(ctx, "rm", "-rf", cleanRunDir)
	}
	if deleteHome && cleanHomeDir != "" {
		if out, err := m.runSudo(ctx, "rm", "-rf", cleanHomeDir); err != nil {
			return fmt.Errorf("remove %s: %w (%s)", cleanHomeDir, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}
