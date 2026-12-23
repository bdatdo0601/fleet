package system

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/bdatdo0601/fleet/internal/paths"
)

// DefaultAssistantPythonPackages returns the pre-installed Python packages in the assistant venv.
func DefaultAssistantPythonPackages() []string {
	return []string{
		"openpyxl",
		"pandas",
		"pypdf",
		"pdfplumber",
		"pymupdf",
		"python-docx",
		"python-pptx",
		"reportlab",
		"weasyprint",
		"matplotlib",
		"pillow",
		"duckdb",
		"tabulate",
	}
}

// UserCmdRunner executes OS commands (injectable for unit tests without root/dscl).
type UserCmdRunner func(ctx context.Context, name string, args ...string) ([]byte, error)

// UserLookupFuncs abstract UID/GID lookups so EnsureUser/Inspect can be unit-tested without real OS users.
type UserLookupFuncs struct {
	LookupUser  func(username string) (uid int, gid int, home string, err error)
	LookupGroup func(groupname string) (gid int, members []string, err error)
}

// UserManager provisions and inspects the non-admin assistant OS user space.
type UserManager struct {
	Run     UserCmdRunner
	Lookups UserLookupFuncs
	GOOS    string // overrides runtime.GOOS in tests
}

func (m *UserManager) targetOS() string {
	if m != nil && strings.TrimSpace(m.GOOS) != "" {
		return m.GOOS
	}
	return runtime.GOOS
}

// NewUserManager constructs a UserManager backed by real macOS OS commands.
func NewUserManager() *UserManager {
	return &UserManager{}
}

func (m *UserManager) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if m != nil && m.Run != nil {
		return m.Run(ctx, name, args...)
	}
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func (m *UserManager) runSudo(ctx context.Context, args ...string) ([]byte, error) {
	if len(args) == 0 {
		return nil, nil
	}
	if m != nil && m.Run != nil {
		return m.Run(ctx, args[0], args[1:]...)
	}
	if IsRoot() {
		return exec.CommandContext(ctx, args[0], args[1:]...).CombinedOutput()
	}
	return exec.CommandContext(ctx, "sudo", args...).CombinedOutput()
}

// UserOptions configures provisioning or updating the assistant user space.
type UserOptions struct {
	Username              string
	Groupname             string
	Owner                 string
	OwnerStateDir         string
	HomeDir               string
	RunDir                string
	BinPath               string
	SkipPackages          bool
	InstallDaemon         bool
	UntrustedAllowNetwork bool
}

// UserStatus summarizes the current state of the assistant OS user space.
type UserStatus struct {
	Username        string `json:"username"`
	Groupname       string `json:"groupname"`
	Exists          bool   `json:"exists"`
	UID             int    `json:"uid,omitempty"`
	GID             int    `json:"gid,omitempty"`
	GroupExists     bool   `json:"group_exists"`
	OwnerInGroup    bool   `json:"owner_in_group"`
	HomeDir         string `json:"home_dir"`
	StateDir        string `json:"state_dir"`
	RunDir          string `json:"run_dir"`
	RunDirReady     bool   `json:"run_dir_ready"`
	RPCTokenReady   bool   `json:"rpc_token_ready"`
	AdminTokenReady bool   `json:"admin_token_ready"`
	VenvPythonPath  string `json:"venv_python_path,omitempty"`
	BunPath         string `json:"bun_path,omitempty"`
	ModelsMigrated  int    `json:"models_migrated,omitempty"`
	ModelsPresent   int    `json:"models_present,omitempty"`
	DaemonLoaded    bool   `json:"daemon_loaded"`
	AssistantSock   bool   `json:"assistant_sock"`
	FleetRPCSock    bool   `json:"fleet_rpc_sock"`
}

func resolveUserOptsForOS(opts UserOptions, goos string) UserOptions {
	opts.Username = cmp.Or(strings.TrimSpace(opts.Username), paths.DefaultAssistantUser)
	opts.Groupname = cmp.Or(strings.TrimSpace(opts.Groupname), paths.DefaultAssistantGroup)
	opts.Owner = cmp.Or(strings.TrimSpace(opts.Owner), os.Getenv("SUDO_USER"), os.Getenv("USER"))
	if strings.TrimSpace(opts.HomeDir) == "" {
		if goos == "linux" {
			opts.HomeDir = filepath.Join("/home", opts.Username)
		} else {
			opts.HomeDir = filepath.Join("/Users", opts.Username)
		}
	}
	if strings.TrimSpace(opts.OwnerStateDir) == "" && opts.Owner != "" {
		opts.OwnerStateDir = paths.StateDirForOwner(opts.Owner)
	}
	opts.RunDir = cmp.Or(strings.TrimSpace(opts.RunDir), paths.DefaultAssistantRunDir)
	opts.BinPath = cmp.Or(strings.TrimSpace(opts.BinPath), paths.InstalledBinaryPath())
	return opts
}

func (m *UserManager) lookupGroup(ctx context.Context, group string) (int, []string, bool) {
	if m != nil && m.Lookups.LookupGroup != nil {
		gid, members, err := m.Lookups.LookupGroup(group)
		return gid, members, err == nil
	}
	if m.targetOS() == "linux" {
		out, err := m.run(ctx, "getent", "group", group)
		if err != nil {
			return 0, nil, false
		}
		return parseGetentGroup(string(out))
	}
	out, err := m.run(ctx, "dscl", ".", "-read", "/Groups/"+group, "PrimaryGroupID", "GroupMembership")
	if err != nil {
		return 0, nil, false
	}
	var gid int
	var members []string
	for line := range strings.SplitSeq(string(out), "\n") {
		line = strings.TrimSpace(line)
		if after, ok := strings.CutPrefix(line, "PrimaryGroupID:"); ok {
			gid, _ = strconv.Atoi(strings.TrimSpace(after))
		} else if after, ok := strings.CutPrefix(line, "GroupMembership:"); ok {
			members = strings.Fields(after)
		}
	}
	return gid, members, gid > 0
}

func (m *UserManager) lookupUser(ctx context.Context, username string) (int, int, string, bool) {
	if m != nil && m.Lookups.LookupUser != nil {
		uid, gid, home, err := m.Lookups.LookupUser(username)
		return uid, gid, home, err == nil
	}
	uid, gid, err := paths.LookupUIDGID(username)
	if err != nil {
		if m.targetOS() == "linux" {
			out, gErr := m.run(ctx, "getent", "passwd", username)
			if gErr != nil {
				return 0, 0, "", false
			}
			return parseGetentPasswd(string(out))
		}
		out, dErr := m.run(ctx, "dscl", ".", "-read", "/Users/"+username, "UniqueID", "PrimaryGroupID", "NFSHomeDirectory")
		if dErr != nil {
			return 0, 0, "", false
		}
		var pHome string
		for line := range strings.SplitSeq(string(out), "\n") {
			line = strings.TrimSpace(line)
			if after, ok := strings.CutPrefix(line, "UniqueID:"); ok {
				uid, _ = strconv.Atoi(strings.TrimSpace(after))
			} else if after, ok := strings.CutPrefix(line, "PrimaryGroupID:"); ok {
				gid, _ = strconv.Atoi(strings.TrimSpace(after))
			} else if after, ok := strings.CutPrefix(line, "NFSHomeDirectory:"); ok {
				pHome = strings.TrimSpace(after)
			}
		}
		return uid, gid, pHome, uid > 0
	}
	defaultHome := filepath.Join("/Users", username)
	if m.targetOS() == "linux" {
		defaultHome = filepath.Join("/home", username)
	}
	home := cmp.Or(paths.HomeForUser(username), defaultHome)
	return uid, gid, home, true
}

func nextAvailableID(used map[int]bool, floor int) int {
	id := floor
	for used[id] {
		id++
	}
	return id
}

func (m *UserManager) findFreeID(ctx context.Context, dsclPath, key string, floor int) int {
	out, err := m.run(ctx, "dscl", ".", "-list", dsclPath, key)
	if err != nil {
		return floor
	}
	used := make(map[int]bool)
	for line := range strings.SplitSeq(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			if n, aErr := strconv.Atoi(fields[len(fields)-1]); aErr == nil {
				used[n] = true
			}
		}
	}
	return nextAvailableID(used, floor)
}

// Inspect returns the current assistant user space status without modifying system state.
func (m *UserManager) Inspect(ctx context.Context, opts UserOptions) (UserStatus, error) {
	opts = resolveUserOptsForOS(opts, m.targetOS())
	st := UserStatus{
		Username:  opts.Username,
		Groupname: opts.Groupname,
		HomeDir:   opts.HomeDir,
		StateDir:  paths.AssistantStateDirForUser(opts.Username),
		RunDir:    opts.RunDir,
	}
	if gid, members, ok := m.lookupGroup(ctx, opts.Groupname); ok {
		st.GroupExists = true
		st.GID = gid
		if slices.Contains(members, opts.Owner) {
			st.OwnerInGroup = true
		}
	}
	if uid, gid, home, ok := m.lookupUser(ctx, opts.Username); ok {
		st.Exists = true
		st.UID = uid
		if gid > 0 && st.GID == 0 {
			st.GID = gid
		}
		if home != "" {
			st.HomeDir = home
			st.StateDir = filepath.Join(home, ".fleet-assistant")
		}
	}
	if fi, err := os.Stat(opts.RunDir); err == nil && fi.IsDir() {
		st.RunDirReady = true
	}
	if _, err := os.Stat(filepath.Join(st.StateDir, "rpc.token")); err == nil {
		st.RPCTokenReady = true
	}
	if opts.OwnerStateDir != "" {
		if _, err := os.Stat(filepath.Join(opts.OwnerStateDir, "admin.token")); err == nil {
			st.AdminTokenReady = true
		}
	}
	venvPy := filepath.Join(st.HomeDir, ".local", "venv", "bin", "python3")
	if fi, err := os.Stat(venvPy); err == nil && !fi.IsDir() {
		st.VenvPythonPath = venvPy
	}
	if p, err := exec.LookPath("bun"); err == nil {
		st.BunPath = p
	}
	if matches, err := filepath.Glob(filepath.Join(st.StateDir, "models", "*.bin")); err == nil {
		st.ModelsPresent = len(matches)
	}
	st.DaemonLoaded = LaunchdLoaded(paths.AssistantLabel) //nolint:contextcheck // LaunchdLoaded applies its own bounded timeout
	if _, err := os.Stat(filepath.Join(opts.RunDir, "assistant.sock")); err == nil {
		st.AssistantSock = true
	}
	if _, err := os.Stat(filepath.Join(opts.RunDir, "fleet-rpc.sock")); err == nil {
		st.FleetRPCSock = true
	}
	return st, nil
}

func validateCleanUserPath(label, raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	if !filepath.IsAbs(trimmed) || strings.ContainsAny(trimmed, "\r\n\t ") {
		return fmt.Errorf("invalid %s path %q", label, raw)
	}
	return nil
}

// EnsureUser creates or updates the assistant group/user, shared socket dir, tokens, venv, and models.
func (m *UserManager) EnsureUser(ctx context.Context, opts UserOptions) (UserStatus, error) {
	opts = resolveUserOptsForOS(opts, m.targetOS())
	if _, err := ValidateACLUsername(opts.Username); err != nil {
		return UserStatus{}, err
	}
	if opts.Groupname != "" {
		if _, err := ValidateACLUsername(opts.Groupname); err != nil {
			return UserStatus{}, err
		}
	}
	if opts.Owner != "" {
		if _, err := ValidateACLUsername(opts.Owner); err != nil {
			return UserStatus{}, err
		}
	}
	if err := validateCleanUserPath("home_dir", opts.HomeDir); err != nil {
		return UserStatus{}, err
	}
	if err := validateCleanUserPath("run_dir", opts.RunDir); err != nil {
		return UserStatus{}, err
	}
	gid, err := m.ensureGroupMembership(ctx, opts)
	if err != nil {
		return UserStatus{}, err
	}
	uid, err := m.ensureUserAccount(ctx, opts, gid)
	if err != nil {
		return UserStatus{}, err
	}

	stateDir := filepath.Join(opts.HomeDir, ".fleet-assistant")
	if err := m.prepareAssistantDirs(ctx, opts, stateDir, uid, gid); err != nil {
		return UserStatus{}, err
	}

	if opts.OwnerStateDir != "" {
		if err := m.provisionSecrets(ctx, opts.Owner, opts.OwnerStateDir, stateDir, uid, gid); err != nil {
			return UserStatus{}, err
		}
	}
	migrated := 0
	if opts.OwnerStateDir != "" {
		migrated = m.migrateModels(ctx, opts.OwnerStateDir, stateDir, uid, gid)
	}
	if !opts.SkipPackages {
		_ = m.SetupPythonVenv(ctx, opts.Username, opts.HomeDir, DefaultAssistantPythonPackages())
	}

	st, err := m.Inspect(ctx, opts)
	if err != nil {
		return UserStatus{}, err
	}
	st.ModelsMigrated = migrated
	if opts.InstallDaemon && m.Run == nil {
		if dErr := InstallAssistantDaemon(opts.BinPath, opts.Username, stateDir, stateDir); dErr != nil { //nolint:contextcheck // launchctl helper manages its own bounded timeout
			return st, dErr
		}
		st.DaemonLoaded = LaunchdLoaded(paths.AssistantLabel) //nolint:contextcheck // LaunchdLoaded applies its own bounded timeout
	}
	return st, nil
}

func (m *UserManager) ensureGroupMembership(ctx context.Context, opts UserOptions) (int, error) {
	return m.ensureGroupMembershipWithName(ctx, opts, "Fleet Assistant Group")
}

func (m *UserManager) ensureGroupMembershipWithName(ctx context.Context, opts UserOptions, realName string) (int, error) {
	if m.targetOS() == "linux" {
		return m.ensureLinuxGroupMembership(ctx, opts)
	}
	gid, members, grpOK := m.lookupGroup(ctx, opts.Groupname)
	if !grpOK {
		gid = m.findFreeID(ctx, "/Groups", "PrimaryGroupID", 450)
		if out, err := m.runSudo(ctx, "dseditgroup", "-o", "create", "-i", strconv.Itoa(gid), "-r", realName, opts.Groupname); err != nil {
			return 0, fmt.Errorf("create group %s: %w (%s)", opts.Groupname, err, strings.TrimSpace(string(out)))
		}
	}
	if opts.Owner != "" && opts.Owner != "root" && !slices.Contains(members, opts.Owner) {
		if out, err := m.runSudo(ctx, "dseditgroup", "-o", "edit", "-a", opts.Owner, "-t", "user", opts.Groupname); err != nil {
			return 0, fmt.Errorf("add %s to group %s: %w (%s)", opts.Owner, opts.Groupname, err, strings.TrimSpace(string(out)))
		}
	}
	return gid, nil
}

func (m *UserManager) ensureLinuxGroupMembership(ctx context.Context, opts UserOptions) (int, error) {
	gid, members, grpOK := m.lookupGroup(ctx, opts.Groupname)
	if !grpOK {
		if out, err := m.runSudo(ctx, "groupadd", "--system", opts.Groupname); err != nil {
			return 0, fmt.Errorf("create group %s: %w (%s)", opts.Groupname, err, strings.TrimSpace(string(out)))
		}
		gid, members, grpOK = m.lookupGroup(ctx, opts.Groupname)
		if !grpOK {
			return 0, fmt.Errorf("group %s created but lookup failed", opts.Groupname)
		}
	}
	if opts.Owner != "" && opts.Owner != "root" && !slices.Contains(members, opts.Owner) {
		if out, err := m.runSudo(ctx, "usermod", "-aG", opts.Groupname, opts.Owner); err != nil {
			return 0, fmt.Errorf("add %s to group %s: %w (%s)", opts.Owner, opts.Groupname, err, strings.TrimSpace(string(out)))
		}
	}
	return gid, nil
}

func (m *UserManager) ensureUserAccount(ctx context.Context, opts UserOptions, gid int) (int, error) {
	return m.ensureUserAccountWithName(ctx, opts, gid, "Fleet Assistant", "/bin/zsh")
}

func (m *UserManager) ensureUserAccountWithName(ctx context.Context, opts UserOptions, gid int, realName, shell string) (int, error) {
	if m.targetOS() == "linux" {
		return m.ensureLinuxUserAccount(ctx, opts, gid)
	}
	uid, _, _, usrOK := m.lookupUser(ctx, opts.Username)
	if usrOK {
		return uid, nil
	}
	uid = m.findFreeID(ctx, "/Users", "UniqueID", 450)
	record := "/Users/" + opts.Username
	for _, c := range [][]string{
		{"dscl", ".", "-create", record},
		{"dscl", ".", "-create", record, "UserShell", shell},
		{"dscl", ".", "-create", record, "RealName", realName},
		{"dscl", ".", "-create", record, "UniqueID", strconv.Itoa(uid)},
		{"dscl", ".", "-create", record, "PrimaryGroupID", strconv.Itoa(gid)},
		{"dscl", ".", "-create", record, "NFSHomeDirectory", opts.HomeDir},
		{"dscl", ".", "-create", record, "IsHidden", "1"},
	} {
		if out, err := m.runSudo(ctx, c...); err != nil {
			return 0, fmt.Errorf("dscl create %s: %w (%s)", opts.Username, err, strings.TrimSpace(string(out)))
		}
	}
	return uid, nil
}

// ServiceUserSpec configures provisioning a dedicated non-login service account (e.g. _fleet-hub, _fleet-plugins).
type ServiceUserSpec struct {
	Username   string
	Groupname  string
	RealName   string
	HomeDir    string
	RunDir     string
	StateDir   string
	Owner      string
	Dirs       []string
	DirMode    string
	RunDirMode string
}

// ServiceUserStatus reports the resolved identity and directories for a provisioned service user.
type ServiceUserStatus struct {
	Username    string `json:"username"`
	Groupname   string `json:"groupname"`
	Exists      bool   `json:"exists"`
	UID         int    `json:"uid,omitempty"`
	GID         int    `json:"gid,omitempty"`
	GroupExists bool   `json:"group_exists"`
	HomeDir     string `json:"home_dir"`
	StateDir    string `json:"state_dir"`
	RunDir      string `json:"run_dir,omitempty"`
}

// EnsureServiceUser creates or verifies a service group, hidden service user, and owned state/run directories.
func (m *UserManager) EnsureServiceUser(ctx context.Context, spec ServiceUserSpec) (ServiceUserStatus, error) {
	if _, err := ValidateACLUsername(spec.Username); err != nil {
		return ServiceUserStatus{}, err
	}
	if _, err := ValidateACLUsername(spec.Groupname); err != nil {
		return ServiceUserStatus{}, err
	}
	home := cmp.Or(strings.TrimSpace(spec.HomeDir), spec.StateDir, "/var/empty")
	opts := UserOptions{
		Username:  spec.Username,
		Groupname: spec.Groupname,
		HomeDir:   home,
		RunDir:    spec.RunDir,
		Owner:     strings.TrimSpace(spec.Owner),
	}
	gid, err := m.ensureGroupMembershipWithName(ctx, opts, cmp.Or(spec.RealName, spec.Groupname)+" Group")
	if err != nil {
		return ServiceUserStatus{}, err
	}
	uid, err := m.ensureUserAccountWithName(ctx, opts, gid, cmp.Or(spec.RealName, spec.Username), "/usr/bin/false")
	if err != nil {
		return ServiceUserStatus{}, err
	}
	dirMode := cmp.Or(spec.DirMode, "0750")
	for _, dir := range spec.Dirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		if err := rejectSymlinkAtPath(dir); err != nil {
			return ServiceUserStatus{}, err
		}
		if out, err := m.runSudo(ctx, "mkdir", "-p", dir); err != nil {
			return ServiceUserStatus{}, fmt.Errorf("mkdir %s: %w (%s)", dir, err, strings.TrimSpace(string(out)))
		}
		if out, err := m.runSudo(ctx, "chown", fmt.Sprintf("%d:%d", uid, gid), dir); err != nil {
			return ServiceUserStatus{}, fmt.Errorf("chown %s: %w (%s)", dir, err, strings.TrimSpace(string(out)))
		}
		if out, err := m.runSudo(ctx, "chmod", dirMode, dir); err != nil {
			return ServiceUserStatus{}, fmt.Errorf("chmod %s: %w (%s)", dir, err, strings.TrimSpace(string(out)))
		}
	}
	if strings.TrimSpace(spec.RunDir) != "" {
		if err := rejectSymlinkAtPath(spec.RunDir); err != nil {
			return ServiceUserStatus{}, err
		}
		if out, err := m.runSudo(ctx, "mkdir", "-p", spec.RunDir); err != nil {
			return ServiceUserStatus{}, fmt.Errorf("mkdir %s: %w (%s)", spec.RunDir, err, strings.TrimSpace(string(out)))
		}
		if out, err := m.runSudo(ctx, "chown", fmt.Sprintf("%d:%d", uid, gid), spec.RunDir); err != nil {
			return ServiceUserStatus{}, fmt.Errorf("chown %s: %w (%s)", spec.RunDir, err, strings.TrimSpace(string(out)))
		}
		if out, err := m.runSudo(ctx, "chmod", cmp.Or(spec.RunDirMode, "0750"), spec.RunDir); err != nil {
			return ServiceUserStatus{}, fmt.Errorf("chmod %s: %w (%s)", spec.RunDir, err, strings.TrimSpace(string(out)))
		}
	}
	return ServiceUserStatus{
		Username:    spec.Username,
		Groupname:   spec.Groupname,
		Exists:      true,
		UID:         uid,
		GID:         gid,
		GroupExists: true,
		HomeDir:     home,
		StateDir:    spec.StateDir,
		RunDir:      spec.RunDir,
	}, nil
}

// EnsurePluginsUser provisions the isolated `_fleet-plugins` service user, group, and state dir.
func (m *UserManager) EnsurePluginsUser(ctx context.Context, _ string) (ServiceUserStatus, error) {
	return m.EnsureServiceUser(ctx, ServiceUserSpec{
		Username:  paths.DefaultPluginsUser,
		Groupname: paths.DefaultPluginsGroup,
		RealName:  "Fleet Plugins Service",
		HomeDir:   paths.DefaultPluginsStateDir,
		StateDir:  paths.DefaultPluginsStateDir,
		Dirs:      []string{paths.DefaultPluginsStateDir},
		DirMode:   "0750",
	})
}

func rejectSymlinkAtPath(p string) error {
	clean := filepath.Clean(strings.TrimSpace(p))
	if clean == "" {
		return nil
	}
	info, err := os.Lstat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink at %s", clean)
	}
	return nil
}

func validateRemoveDirTarget(label, dirPath string, requireFleetAssistantName bool) (string, error) {
	raw := strings.TrimSpace(dirPath)
	if raw == "" {
		return "", fmt.Errorf("%s is required", label)
	}
	if !filepath.IsAbs(raw) {
		return "", fmt.Errorf("%s must be an absolute path: %q", label, dirPath)
	}
	clean := filepath.Clean(raw)
	if slices.Contains([]string{"/", "/System", "/Library", "/Applications", "/Users", "/home", "/root", "/etc", "/private", "/private/etc", "/private/var", "/var", "/tmp", "/private/tmp", "/usr", "/bin", "/sbin"}, clean) {
		return "", fmt.Errorf("refusing protected path for %s: %s", label, clean)
	}
	if requireFleetAssistantName && !strings.Contains(strings.ToLower(filepath.Base(clean)), "fleet-assistant") {
		return "", fmt.Errorf("refusing unexpected %s target: %s", label, clean)
	}
	if err := rejectSymlinkAtPath(clean); err != nil {
		return "", err
	}
	return clean, nil
}

func (m *UserManager) prepareAssistantDirs(ctx context.Context, opts UserOptions, stateDir string, uid, gid int) error {
	ownedDirs := []string{
		opts.HomeDir,
		filepath.Join(opts.HomeDir, ".local"),
		stateDir,
		filepath.Join(stateDir, "vault"),
		filepath.Join(stateDir, "models"),
	}
	for _, dir := range ownedDirs {
		if err := rejectSymlinkAtPath(dir); err != nil {
			return err
		}
	}
	for _, item := range []string{
		paths.AssistantRPCTokenPath(stateDir),
		filepath.Join(stateDir, "assistant.db"),
		filepath.Join(stateDir, "assistant.json"),
	} {
		if err := rejectSymlinkAtPath(item); err != nil {
			return err
		}
	}
	if err := rejectSymlinkAtPath(opts.RunDir); err != nil {
		return err
	}
	for _, dir := range ownedDirs {
		if out, err := m.runSudo(ctx, "mkdir", "-p", dir); err != nil {
			return fmt.Errorf("mkdir %s: %w (%s)", dir, err, strings.TrimSpace(string(out)))
		}
	}
	if out, err := m.runSudo(ctx, "chown", "-R", fmt.Sprintf("%d:%d", uid, gid), opts.HomeDir); err != nil {
		return fmt.Errorf("chown %s: %w (%s)", opts.HomeDir, err, strings.TrimSpace(string(out)))
	}
	if out, err := m.runSudo(ctx, "chmod", "0750", opts.HomeDir, stateDir); err != nil {
		return fmt.Errorf("chmod %s: %w (%s)", opts.HomeDir, err, strings.TrimSpace(string(out)))
	}
	if out, err := m.runSudo(ctx, "mkdir", "-p", opts.RunDir); err != nil {
		return fmt.Errorf("mkdir %s: %w (%s)", opts.RunDir, err, strings.TrimSpace(string(out)))
	}
	if opts.Owner != "" {
		ownerTarget := fmt.Sprintf("%s:%d", opts.Owner, gid)
		if out, err := m.runSudo(ctx, "chown", ownerTarget, opts.RunDir); err != nil {
			return fmt.Errorf("chown %s: %w (%s)", opts.RunDir, err, strings.TrimSpace(string(out)))
		}
	}
	if out, err := m.runSudo(ctx, "chmod", "1770", opts.RunDir); err != nil {
		return fmt.Errorf("chmod %s: %w (%s)", opts.RunDir, err, strings.TrimSpace(string(out)))
	}
	if m.targetOS() == "linux" {
		m.ensureLinuxTmpfiles(ctx, opts)
	}
	return nil
}

func randomTokenHex() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func readFileNoFollow(p string) ([]byte, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, 1<<20))
}

func (m *UserManager) provisionSecrets(ctx context.Context, owner, ownerStateDir, assistantStateDir string, uid, gid int) error {
	if m != nil && m.Run != nil {
		// Under test command mock, do not mutate host filesystem outside temp dirs unless caller created them.
		return nil
	}
	for _, p := range []string{ownerStateDir, assistantStateDir, paths.AssistantRPCTokenPath(assistantStateDir)} {
		if err := rejectSymlinkAtPath(p); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(ownerStateDir, 0o700); err != nil {
		return err
	}
	var ownerUID, ownerGID *int
	if owner != "" && IsRoot() {
		if oU, oG, lErr := paths.LookupUIDGID(owner); lErr == nil {
			ownerUID, ownerGID = &oU, &oG
		}
	}

	for _, p := range []string{paths.AdminTokenPath(ownerStateDir), paths.AssistantApprovalKeyPath(ownerStateDir)} {
		if err := rejectSymlinkAtPath(p); err != nil {
			return err
		}
		if _, err := os.Lstat(p); err != nil {
			tok, rErr := randomTokenHex()
			if rErr != nil {
				return rErr
			}
			if _, wErr := paths.WriteFileAtomic(p, []byte(tok+"\n"), 0o600, ownerUID, ownerGID); wErr != nil {
				return wErr
			}
		}
	}

	ownerRPCTokPath := paths.AssistantOwnerRPCTokenPath(ownerStateDir)
	if err := rejectSymlinkAtPath(ownerRPCTokPath); err != nil {
		return err
	}
	var rpcTok string
	if raw, err := readFileNoFollow(ownerRPCTokPath); err == nil && len(strings.TrimSpace(string(raw))) >= 32 {
		rpcTok = strings.TrimSpace(string(raw))
	} else {
		var rErr error
		rpcTok, rErr = randomTokenHex()
		if rErr != nil {
			return rErr
		}
		if _, wErr := paths.WriteFileAtomic(ownerRPCTokPath, []byte(rpcTok+"\n"), 0o600, ownerUID, ownerGID); wErr != nil {
			return wErr
		}
	}

	return m.installAssistantRPCToken(ctx, rpcTok, paths.AssistantRPCTokenPath(assistantStateDir), uid, gid)
}

func (m *UserManager) installAssistantRPCToken(ctx context.Context, rpcTok, astRPCTokPath string, uid, gid int) error {
	if err := rejectSymlinkAtPath(filepath.Dir(astRPCTokPath)); err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp("", "fleet-rpc-tok-*")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := tmpFile.WriteString(rpcTok + "\n"); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}
	if out, cErr := m.runSudo(ctx, "install", "-m", "0640", "-o", strconv.Itoa(uid), "-g", strconv.Itoa(gid), tmpPath, astRPCTokPath); cErr != nil {
		return fmt.Errorf("install rpc.token: %w (%s)", cErr, strings.TrimSpace(string(out)))
	}
	return nil
}

func (m *UserManager) migrateModels(ctx context.Context, ownerStateDir, assistantStateDir string, uid, gid int) int {
	srcMatches, err := filepath.Glob(filepath.Join(ownerStateDir, "models", "*.bin"))
	if err != nil || len(srcMatches) == 0 {
		return 0
	}
	sort.Strings(srcMatches)
	dstDir := filepath.Join(assistantStateDir, "models")
	if err := rejectSymlinkAtPath(assistantStateDir); err != nil {
		return 0
	}
	if err := rejectSymlinkAtPath(dstDir); err != nil {
		return 0
	}
	copied := 0
	for _, src := range srcMatches {
		srcInfo, sErr := os.Lstat(src)
		if sErr != nil || srcInfo.IsDir() || srcInfo.Mode()&os.ModeSymlink != 0 {
			continue
		}
		dst := filepath.Join(dstDir, filepath.Base(src))
		if dstInfo, dErr := os.Lstat(dst); dErr == nil {
			if dstInfo.Mode()&os.ModeSymlink != 0 || dstInfo.Size() == srcInfo.Size() {
				continue
			}
		}
		if m != nil && m.Run != nil {
			if _, cErr := m.runSudo(ctx, "install", "-m", "0644", "-o", strconv.Itoa(uid), "-g", strconv.Itoa(gid), src, dst); cErr == nil {
				copied++
			}
			continue
		}
		tmpOut, tErr := os.CreateTemp("", "fleet-model-*")
		if tErr != nil {
			continue
		}
		tmpName := tmpOut.Name()
		inF, oErr := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if oErr != nil {
			_ = tmpOut.Close()
			_ = os.Remove(tmpName)
			continue
		}
		_, cpErr := io.Copy(tmpOut, inF)
		_ = inF.Close()
		_ = tmpOut.Close()
		if cpErr == nil {
			if _, iErr := m.runSudo(ctx, "install", "-m", "0644", "-o", strconv.Itoa(uid), "-g", strconv.Itoa(gid), tmpName, dst); iErr == nil {
				copied++
			}
		}
		_ = os.Remove(tmpName)
	}
	return copied
}

func (m *UserManager) runAsUser(ctx context.Context, username string, args ...string) ([]byte, error) {
	if m != nil && m.Run != nil {
		return m.Run(ctx, "sudo", append([]string{"-u", username, "-H"}, args...)...)
	}
	return exec.CommandContext(ctx, "sudo", append([]string{"-u", username, "-H"}, args...)...).CombinedOutput()
}

// SetupPythonVenv creates or updates ~/.local/venv under homeDir and installs packages via uv/pip.
func (m *UserManager) SetupPythonVenv(ctx context.Context, username, homeDir string, packages []string) error {
	venvDir := filepath.Join(homeDir, ".local", "venv")
	uvBin, _ := exec.LookPath("uv")
	if uvBin == "" {
		for _, cand := range []string{"/opt/homebrew/bin/uv", "/usr/local/bin/uv", "/usr/bin/uv", filepath.Join(homeDir, ".local", "bin", "uv")} {
			if fi, err := os.Stat(cand); err == nil && !fi.IsDir() {
				uvBin = cand
				break
			}
		}
	}
	pyPath := filepath.Join(venvDir, "bin", "python3")
	if uvBin != "" {
		if _, err := os.Stat(pyPath); err != nil {
			if out, cErr := m.runAsUser(ctx, username, uvBin, "venv", venvDir); cErr != nil {
				return fmt.Errorf("uv venv failed: %w (%s)", cErr, strings.TrimSpace(string(out)))
			}
		}
		if len(packages) > 0 {
			args := append([]string{uvBin, "pip", "install", "--python", pyPath}, packages...)
			if out, cErr := m.runAsUser(ctx, username, args...); cErr != nil {
				return fmt.Errorf("uv pip install failed: %w (%s)", cErr, strings.TrimSpace(string(out)))
			}
		}
		return nil
	}
	sysPy, _ := exec.LookPath("python3")
	if sysPy == "" {
		return fmt.Errorf("neither uv nor python3 found")
	}
	if _, err := os.Stat(pyPath); err != nil {
		if out, cErr := m.runAsUser(ctx, username, sysPy, "-m", "venv", venvDir); cErr != nil {
			return fmt.Errorf("python3 -m venv failed: %w (%s)", cErr, strings.TrimSpace(string(out)))
		}
	}
	if len(packages) > 0 {
		pipArgs := append([]string{pyPath, "-m", "pip", "install"}, packages...)
		if out, cErr := m.runAsUser(ctx, username, pipArgs...); cErr != nil {
			return fmt.Errorf("pip install failed: %w (%s)", cErr, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// RemoveUser stops assistant daemons, deletes the assistant OS user & group, and optionally deletes HomeDir.
func (m *UserManager) RemoveUser(ctx context.Context, opts UserOptions, deleteHome bool) error {
	osName := m.targetOS()
	opts = resolveUserOptsForOS(opts, osName)
	cleanUser, err := ValidateACLUsername(opts.Username)
	if err != nil {
		return err
	}
	cleanGroup, err := ValidateACLUsername(opts.Groupname)
	if err != nil {
		return err
	}
	var cleanRunDir string
	if strings.TrimSpace(opts.RunDir) != "" {
		cleanRunDir, err = validateRemoveDirTarget("run_dir", opts.RunDir, true)
		if err != nil {
			return err
		}
	}
	var cleanHomeDir string
	if deleteHome {
		cleanHomeDir, err = validateRemoveDirTarget("home_dir", opts.HomeDir, false)
		if err != nil {
			return err
		}
		homeRoot := "/Users"
		if osName == "linux" {
			homeRoot = "/home"
		}
		if !strings.HasPrefix(cleanHomeDir, homeRoot+"/") || cleanHomeDir == filepath.Join(homeRoot, opts.Owner) || filepath.Dir(cleanHomeDir) != homeRoot {
			return fmt.Errorf("refusing home_dir removal outside %s/<user>: %s", homeRoot, cleanHomeDir)
		}
	}
	if m.Run == nil {
		_ = UninstallDaemon(paths.AssistantLabel) //nolint:contextcheck // launchctl/systemd helper manages its own bounded timeout
	}
	if osName == "linux" {
		return m.removeLinuxUser(ctx, opts.Owner, cleanUser, cleanGroup, cleanRunDir, cleanHomeDir, deleteHome)
	}
	if _, _, _, ok := m.lookupUser(ctx, cleanUser); ok {
		if out, err := m.runSudo(ctx, "dscl", ".", "-delete", "/Users/"+cleanUser); err != nil {
			return fmt.Errorf("delete user %s: %w (%s)", cleanUser, err, strings.TrimSpace(string(out)))
		}
	}
	if _, _, ok := m.lookupGroup(ctx, cleanGroup); ok {
		if opts.Owner != "" && opts.Owner != "root" {
			_, _ = m.runSudo(ctx, "dseditgroup", "-o", "edit", "-d", opts.Owner, "-t", "user", cleanGroup)
		}
		_, _ = m.runSudo(ctx, "dseditgroup", "-o", "delete", cleanGroup)
	}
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
