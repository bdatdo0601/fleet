package system

import (
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/paths"
)

func TestBuildSystemdUnits(t *testing.T) {
	// Root daemon with timer + watch paths -> Type=oneshot, RootPathEnv only, no /opt/homebrew.
	syncUnit, err := BuildSystemdServiceUnit(DaemonOpts{
		Label:      paths.SyncLabel,
		Args:       []string{"/usr/local/libexec/fleet/fleet", "sync"},
		Interval:   300,
		LogPath:    "/var/log/fleet-sync.log",
		WorkDir:    "/usr/local/libexec/fleet",
		WatchPaths: []string{"/home/test/.fleet/nebula-restart.req"},
	})
	if err != nil {
		t.Fatalf("BuildSystemdServiceUnit root failed: %v", err)
	}
	for _, want := range []string{
		"Type=oneshot",
		"ExecStart=/usr/local/libexec/fleet/fleet sync",
		`Environment="PATH=` + paths.RootPathEnv + `"`,
		"StandardOutput=append:/var/log/fleet-sync.log",
		"WorkingDirectory=/usr/local/libexec/fleet",
	} {
		if !strings.Contains(syncUnit, want) {
			t.Fatalf("expected %q in sync unit:\n%s", want, syncUnit)
		}
	}
	if strings.Contains(syncUnit, "/opt/homebrew") || strings.Contains(syncUnit, "Restart=always") {
		t.Fatalf("unexpected homebrew or Restart=always in oneshot sync unit:\n%s", syncUnit)
	}

	timerUnit := BuildSystemdTimerUnit(DaemonOpts{
		Label:    paths.SyncLabel,
		Interval: 300,
	})
	if !strings.Contains(timerUnit, "OnUnitActiveSec=300s") || !strings.Contains(timerUnit, "Unit="+paths.SyncLabel+".service") {
		t.Fatalf("unexpected timer unit:\n%s", timerUnit)
	}

	pathUnit := BuildSystemdPathUnit(DaemonOpts{
		Label:      paths.SyncLabel,
		WatchPaths: []string{"/home/test/.fleet/nebula-restart.req"},
	})
	if !strings.Contains(pathUnit, "PathModified=/home/test/.fleet/nebula-restart.req") || !strings.Contains(pathUnit, "Unit="+paths.SyncLabel+".service") {
		t.Fatalf("unexpected path unit:\n%s", pathUnit)
	}

	// User daemon -> Type=simple, Restart=always, HOME + merged PATH, quoted args with spaces.
	if u, err := user.Current(); err == nil && u.Username != "" && u.HomeDir != "" {
		serveUnit, err := BuildSystemdServiceUnit(DaemonOpts{
			Label:     paths.ServeLabel,
			Args:      []string{"/usr/local/libexec/fleet/fleet", "serve", "--note", "hello world"},
			User:      u.Username,
			KeepAlive: true,
			LogPath:   filepath.Join(u.HomeDir, ".fleet", "serve.log"),
			WorkDir:   filepath.Join(u.HomeDir, ".fleet"),
		})
		if err != nil {
			t.Fatalf("BuildSystemdServiceUnit user failed: %v", err)
		}
		for _, want := range []string{
			"Type=simple",
			"User=" + u.Username,
			`ExecStart=/usr/local/libexec/fleet/fleet serve --note "hello world"`,
			"Restart=always",
			filepath.Join(u.HomeDir, ".local", "bin"),
			"WantedBy=multi-user.target",
		} {
			if !strings.Contains(serveUnit, want) {
				t.Fatalf("expected %q in serve unit:\n%s", want, serveUnit)
			}
		}
	}

	// Per-user systemd service unit.
	home := t.TempDir()
	t.Setenv("HOME", home)
	userUnit, err := BuildSystemdUserUnit(AgentOpts{
		Label:     paths.NodeLabel,
		Args:      []string{"/usr/local/bin/fleet", "node", "run"},
		LogPath:   filepath.Join(home, ".local", "state", "fleet-node", "node.log"),
		WorkDir:   home,
		KeepAlive: true,
		ExtraPath: "/extra/bin",
		PathEnv:   "/usr/bin",
		Shell:     "/bin/bash",
	})
	if err != nil {
		t.Fatalf("BuildSystemdUserUnit failed: %v", err)
	}
	for _, want := range []string{
		"Type=simple",
		"ExecStart=/usr/local/bin/fleet node run",
		`Environment="SHELL=/bin/bash"`,
		"/extra/bin",
		"Restart=always",
		"WantedBy=default.target",
	} {
		if !strings.Contains(userUnit, want) {
			t.Fatalf("expected %q in user unit:\n%s", want, userUnit)
		}
	}
}

func TestParseSystemctlMainPID(t *testing.T) {
	if got := parseSystemctlMainPID("4219\n"); got != 4219 {
		t.Fatalf("parseSystemctlMainPID = %d, want 4219", got)
	}
	if got := parseSystemctlMainPID("0\n"); got != 0 {
		t.Fatalf("parseSystemctlMainPID(0) = %d, want 0", got)
	}
	if got := parseSystemctlMainPID("invalid\n"); got != 0 {
		t.Fatalf("parseSystemctlMainPID(invalid) = %d, want 0", got)
	}
}

func TestSystemdSecurityValidationAndQuoting(t *testing.T) {
	if _, err := BuildSystemdServiceUnit(DaemonOpts{
		Label: "bad$(id)",
		Args:  []string{"/usr/bin/true"},
	}); err == nil {
		t.Fatal("expected invalid systemd label rejected")
	}
	if _, err := BuildSystemdServiceUnit(DaemonOpts{
		Label: "fleet-ok",
		Args:  []string{"/usr/bin/true", "a\nExecStartPre=/bin/evil"},
	}); err == nil {
		t.Fatal("expected newline in ExecStart arg rejected")
	}
	if _, err := BuildSystemdUserUnit(AgentOpts{
		Label:   "fleet-ok",
		Args:    []string{"/usr/bin/true"},
		PathEnv: "/usr/bin\nExecStartPre=/bin/evil",
	}); err == nil {
		t.Fatal("expected newline in PathEnv rejected")
	}
	if got := systemdQuoteArg("foo%i"); got != "foo%%i" {
		t.Fatalf("expected %% escaped as %%%% in systemdQuoteArg, got %q", got)
	}
	if err := reloadSystemdDaemonDetached("bad;id", true, false, false); err == nil {
		t.Fatal("expected invalid label rejected in reloadSystemdDaemonDetached")
	}
}
