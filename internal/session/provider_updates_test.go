package session

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type providerTestEnv struct {
	t            *testing.T
	base         string
	homeDir      string
	localBin     string
	brewPrefix   string
	brewBin      string
	statePath    string
	brewLog      string
	brewConfig   string
	selfLog      string
	selfVersions string
	tmuxState    string
	rexState     string
	agyDataDir   string
}

type fakeBrewConfig struct {
	Casks     []string           `json:"casks"`
	Formulae  []string           `json:"formulae"`
	Outdated  brewOutdatedReport `json:"outdated"`
	FailCmd   string             `json:"fail_cmd,omitempty"`
	FailItems []string           `json:"fail_items,omitempty"`
}

type fakeTmuxState struct {
	Sessions []string                     `json:"sessions"`
	Panes    map[string][]fakeTmuxPane    `json:"panes"`
	Options  map[string]map[string]string `json:"options"`
}

type fakeTmuxPane struct {
	ID   string `json:"id"`
	Dead bool   `json:"dead"`
	PID  string `json:"pid"`
	Cmd  string `json:"cmd"`
}

type fakeRexState struct {
	Sessions []rexSession `json:"sessions"`
}

func newProviderTestEnv(t *testing.T) *providerTestEnv {
	t.Helper()
	base := t.TempDir()
	homeDir := filepath.Join(base, "home")
	localBin := filepath.Join(homeDir, ".local", "bin")
	brewPrefix := filepath.Join(base, "homebrew")
	brewBin := filepath.Join(brewPrefix, "bin")
	xdgState := filepath.Join(base, "xdg-state")
	agyDataDir := filepath.Join(base, "agy-data")

	for _, d := range []string{localBin, brewBin, xdgState, filepath.Join(agyDataDir, "daemon")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	env := &providerTestEnv{
		t:            t,
		base:         base,
		homeDir:      homeDir,
		localBin:     localBin,
		brewPrefix:   brewPrefix,
		brewBin:      brewBin,
		statePath:    filepath.Join(xdgState, "fleet-session", "provider-updates.json"),
		brewLog:      filepath.Join(base, "brew-calls.json"),
		brewConfig:   filepath.Join(base, "brew-config.json"),
		selfLog:      filepath.Join(base, "self-calls.json"),
		selfVersions: filepath.Join(base, "self-versions.json"),
		tmuxState:    filepath.Join(base, "tmux-state.json"),
		rexState:     filepath.Join(base, "rex-state.json"),
		agyDataDir:   agyDataDir,
	}

	t.Setenv("HOME", homeDir)
	t.Setenv("XDG_STATE_HOME", xdgState)
	t.Setenv("FLEET_AGY_APP_DATA_DIR", agyDataDir)
	t.Setenv("FLEET_SESSION_LEGACY_STATE", "")
	t.Setenv("FLEET_SKIP_PROVIDER_UPDATES", "")
	t.Setenv("FLEET_PROVIDER_UPDATE_INTERVAL", "")
	t.Setenv("PATH", env.pathEnv())

	env.writeJSON(env.brewLog, []any{})
	env.writeJSON(env.selfLog, []any{})
	env.writeJSON(env.selfVersions, map[string]string{})
	env.writeJSON(env.brewConfig, fakeBrewConfig{})
	env.writeJSON(env.tmuxState, fakeTmuxState{Panes: map[string][]fakeTmuxPane{}, Options: map[string]map[string]string{}})
	env.writeJSON(env.rexState, fakeRexState{})

	return env
}

func (pe *providerTestEnv) pathEnv() string {
	return strings.Join([]string{pe.localBin, pe.brewBin, "/usr/bin", "/bin"}, string(os.PathListSeparator))
}

func (pe *providerTestEnv) writeJSON(path string, v any) {
	pe.t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		pe.t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		pe.t.Fatal(err)
	}
}

func (pe *providerTestEnv) writeExec(path, content string) {
	pe.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		pe.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		pe.t.Fatal(err)
	}
}

func (pe *providerTestEnv) installFakeBrew(cfg fakeBrewConfig) {
	pe.writeJSON(pe.brewConfig, cfg)
	pe.writeExec(filepath.Join(pe.brewBin, "brew"), fmt.Sprintf(`#!/usr/bin/env python3
import json, os, sys
from pathlib import Path

cfg_path = Path(%q)
log_path = Path(%q)
prefix = %q

cfg = json.loads(cfg_path.read_text())
log = json.loads(log_path.read_text())
args = sys.argv[1:]
log.append({"args": args, "no_auto_update": os.environ.get("HOMEBREW_NO_AUTO_UPDATE", "")})
log_path.write_text(json.dumps(log))

if args == ["--prefix"]:
    print(prefix)
    sys.exit(0)
if args == ["list", "--cask"]:
    for c in cfg.get("casks", []):
        print(c)
    sys.exit(0)
if args == ["list", "--formula"]:
    for f in cfg.get("formulae", []):
        print(f)
    sys.exit(0)
if args == ["update"]:
    if cfg.get("fail_cmd") == "update":
        sys.stderr.write("brew update failed\n")
        sys.exit(1)
    sys.exit(0)
if args[:3] == ["outdated", "--json=v2", "--greedy"]:
    if cfg.get("fail_cmd") == "outdated":
        sys.stderr.write("brew outdated failed\n")
        sys.exit(1)
    wanted = set(args[3:])
    outdated = cfg.get("outdated", {})
    res = {
        "formulae": [f for f in outdated.get("formulae", []) if f["name"] in wanted],
        "casks": [c for c in outdated.get("casks", []) if c["name"] in wanted],
    }
    print(json.dumps(res))
    sys.exit(0)
if args and args[0] == "upgrade":
    target = args[-1]
    if target in cfg.get("fail_items", []):
        sys.stderr.write(f"upgrade failed for {target}\n")
        sys.exit(1)
    sys.exit(0)
sys.stderr.write(f"unexpected brew args: {args}\n")
sys.exit(1)
`, pe.brewConfig, pe.brewLog, pe.brewPrefix))
}

func (pe *providerTestEnv) installBrewManagedBin(name string) {
	pe.writeExec(filepath.Join(pe.brewBin, name), "#!/bin/sh\necho '"+name+" 1.0.0'\n")
}

func (pe *providerTestEnv) installFakeTmux(st fakeTmuxState) {
	pe.writeJSON(pe.tmuxState, st)
	pe.writeExec(filepath.Join(pe.brewBin, "tmux"), fmt.Sprintf(`#!/usr/bin/env python3
import json, sys
from pathlib import Path

st = json.loads(Path(%q).read_text())
args = sys.argv[1:]
if args == ["list-sessions", "-F", "#{session_name}"]:
    for s in st.get("sessions", []):
        print(s)
    sys.exit(0)
if args[:2] == ["list-panes", "-s"]:
    target = args[3].lstrip("=")
    for p in st.get("panes", {}).get(target, []):
        dead = "1" if p.get("dead") else "0"
        print(f"{p['id']}\t{dead}\t{p['pid']}\t{p['cmd']}")
    sys.exit(0)
if args[:3] == ["show-options", "-pqv", "-t"]:
    pane = args[3]
    opt = args[4]
    val = st.get("options", {}).get(pane, {}).get(opt, "")
    if val:
        print(val)
        sys.exit(0)
    sys.exit(2)
sys.exit(1)
`, pe.tmuxState))
}

func (pe *providerTestEnv) installFakeRex(dir string, st fakeRexState) {
	pe.writeJSON(pe.rexState, st)
	pe.writeExec(filepath.Join(dir, "rex"), fmt.Sprintf(`#!/usr/bin/env python3
import json, sys
from pathlib import Path

st = json.loads(Path(%q).read_text())
args = sys.argv[1:]
while args:
    if args[0].startswith("--autostart="):
        args = args[1:]
    elif args[0] == "--autostart" and len(args) > 1:
        args = args[2:]
    else:
        break
if args == ["ls", "--json"]:
    print(json.dumps({"sessions": st.get("sessions", [])}))
    sys.exit(0)
sys.exit(1)
`, pe.rexState))
}

func (pe *providerTestEnv) installFakeSelfUpdater(dir, name, initialVer, updatedVer string, fail bool) {
	vers := pe.readVersions()
	vers[name] = initialVer
	pe.writeJSON(pe.selfVersions, vers)

	failStr := "False"
	if fail {
		failStr = "True"
	}
	pe.writeExec(filepath.Join(dir, name), fmt.Sprintf(`#!/usr/bin/env python3
import json, sys
from pathlib import Path

vers_path = Path(%q)
log_path = Path(%q)
name = %q
updated_ver = %q
should_fail = %s

args = sys.argv[1:]
vers = json.loads(vers_path.read_text())
if args == ["--version"]:
    print(vers.get(name, ""))
    sys.exit(0)
if args == ["update"]:
    log = json.loads(log_path.read_text())
    log.append({"name": name, "args": args})
    log_path.write_text(json.dumps(log))
    if should_fail:
        sys.stderr.write(f"{name} update failed\n")
        sys.exit(1)
    vers[name] = updated_ver
    vers_path.write_text(json.dumps(vers))
    sys.exit(0)
sys.exit(1)
`, pe.selfVersions, pe.selfLog, name, updatedVer, failStr))
}

func (pe *providerTestEnv) readBrewCalls() [][]string {
	pe.t.Helper()
	b, err := os.ReadFile(pe.brewLog)
	if err != nil {
		pe.t.Fatal(err)
	}
	var raw []struct {
		Args         []string `json:"args"`
		NoAutoUpdate string   `json:"no_auto_update"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		pe.t.Fatal(err)
	}
	out := make([][]string, len(raw))
	for i, r := range raw {
		if r.NoAutoUpdate != "1" {
			pe.t.Fatalf("expected HOMEBREW_NO_AUTO_UPDATE=1 on brew call %v, got %q", r.Args, r.NoAutoUpdate)
		}
		out[i] = r.Args
	}
	return out
}

func (pe *providerTestEnv) readSelfCalls() []string {
	pe.t.Helper()
	b, err := os.ReadFile(pe.selfLog)
	if err != nil {
		pe.t.Fatal(err)
	}
	var raw []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		pe.t.Fatal(err)
	}
	out := make([]string, len(raw))
	for i, r := range raw {
		out[i] = r.Name
	}
	return out
}

func (pe *providerTestEnv) readVersions() map[string]string {
	pe.t.Helper()
	b, err := os.ReadFile(pe.selfVersions)
	if err != nil {
		pe.t.Fatal(err)
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		pe.t.Fatal(err)
	}
	return m
}

func resultMap(results []ProviderUpdateResult) map[string]ProviderUpdateResult {
	m := make(map[string]ProviderUpdateResult, len(results))
	for _, r := range results {
		m[r.Name] = r
	}
	return m
}

func TestSyncProviderUpdatesBrewBatchAndPinned(t *testing.T) {
	pe := newProviderTestEnv(t)
	pe.installFakeBrew(fakeBrewConfig{
		Casks:    []string{"claude-code@latest", "antigravity-cli", "codex", "antigravity"},
		Formulae: []string{"rex", "tmux"},
		Outdated: brewOutdatedReport{
			Casks: []brewOutdatedEntry{
				{Name: "claude-code@latest", InstalledVersions: []string{"2.1.339"}, CurrentVersion: "2.1.341"},
				{Name: "codex", InstalledVersions: []string{"0.172.0"}, CurrentVersion: "0.175.0", Pinned: true},
				{Name: "antigravity", InstalledVersions: []string{"2.39.0"}, CurrentVersion: "2.40.0"},
			},
			Formulae: []brewOutdatedEntry{
				{Name: "tmux", InstalledVersions: []string{"3.8"}, CurrentVersion: "3.8a"},
			},
		},
	})
	for _, bin := range []string{"claude", "agy", "codex", "rex"} {
		pe.installBrewManagedBin(bin)
	}
	pe.installFakeTmux(fakeTmuxState{Panes: map[string][]fakeTmuxPane{}, Options: map[string]map[string]string{}})

	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	results, err := SyncProviderUpdates(t.Context(), ProviderUpdateOpts{
		StatePath: pe.statePath,
		PathEnv:   pe.pathEnv(),
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("SyncProviderUpdates failed: %v", err)
	}
	byName := resultMap(results)

	if r := byName["claude"]; !r.Updated || r.Method != "brew-cask" || r.OldVersion != "2.1.339" || r.NewVersion != "2.1.341" {
		t.Fatalf("unexpected claude result: %+v", r)
	}
	if r := byName["agy"]; r.Updated || r.Method != "brew-cask" || r.SkippedReason != "" || r.Err != nil {
		t.Fatalf("expected agy up to date, got %+v", r)
	}
	if r := byName["codex"]; r.Updated || r.SkippedReason != "pinned" || !r.LogSkipped {
		t.Fatalf("expected codex pinned skip, got %+v", r)
	}
	if r := byName["antigravity-app"]; !r.Updated || r.Method != "brew-cask" || r.NewVersion != "2.40.0" {
		t.Fatalf("unexpected antigravity-app result: %+v", r)
	}
	if r := byName["rex"]; r.Updated || r.Method != "brew-formula" || r.Err != nil {
		t.Fatalf("expected rex up to date via formula, got %+v", r)
	}
	if r := byName["tmux"]; !r.Updated || r.Method != "brew-formula" || r.OldVersion != "3.8" || r.NewVersion != "3.8a" {
		t.Fatalf("unexpected tmux result: %+v", r)
	}

	calls := pe.readBrewCalls()
	updateCount := 0
	outdatedCount := 0
	for _, c := range calls {
		if slices.Equal(c, []string{"update"}) {
			updateCount++
		}
		if len(c) >= 3 && c[0] == "outdated" {
			outdatedCount++
		}
	}
	if updateCount != 1 || outdatedCount != 1 {
		t.Fatalf("expected 1 brew update and 1 batched brew outdated, got calls=%v", calls)
	}

	// Second immediate run must throttle completely with zero brew calls.
	pe.writeJSON(pe.brewLog, []any{})
	results2, err := SyncProviderUpdates(t.Context(), ProviderUpdateOpts{
		StatePath: pe.statePath,
		PathEnv:   pe.pathEnv(),
		Now:       func() time.Time { return now.Add(5 * time.Minute) },
	})
	if err != nil {
		t.Fatalf("second SyncProviderUpdates failed: %v", err)
	}
	for _, r := range results2 {
		if r.SkippedReason != "throttled" {
			t.Fatalf("expected %s throttled, got %+v", r.Name, r)
		}
	}
	if got := pe.readBrewCalls(); len(got) != 0 {
		t.Fatalf("expected 0 brew calls when throttled, got %v", got)
	}
}

func TestSyncProviderUpdatesStandalonePrecedenceAndSelfUpdate(t *testing.T) {
	pe := newProviderTestEnv(t)
	// Shadowed brew installs exist, plus standalone binaries in ~/.local/bin.
	pe.installFakeBrew(fakeBrewConfig{
		Casks:    []string{"claude-code@latest", "codex"},
		Formulae: []string{"tmux"},
	})
	pe.installBrewManagedBin("claude")
	pe.installBrewManagedBin("codex")
	pe.installFakeTmux(fakeTmuxState{Panes: map[string][]fakeTmuxPane{}, Options: map[string]map[string]string{}})

	pe.installFakeSelfUpdater(pe.localBin, "claude", "2.1.337 (Claude Code)", "2.1.341 (Claude Code)", false)
	pe.installFakeSelfUpdater(pe.localBin, "agy", "1.5.27", "1.5.27", false)
	pe.installFakeSelfUpdater(pe.localBin, "codex", "codex-cli 0.175.0", "codex-cli 0.176.0", false)

	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	results, err := SyncProviderUpdates(t.Context(), ProviderUpdateOpts{
		StatePath: pe.statePath,
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("SyncProviderUpdates failed: %v", err)
	}
	byName := resultMap(results)

	if r := byName["claude"]; !r.Updated || r.Method != "self-update" || r.OldVersion != "2.1.337 (Claude Code)" || r.NewVersion != "2.1.341 (Claude Code)" {
		t.Fatalf("unexpected standalone claude result: %+v", r)
	}
	if r := byName["agy"]; r.Updated || r.Method != "self-update" || r.Err != nil {
		t.Fatalf("expected standalone agy unchanged, got %+v", r)
	}
	if r := byName["codex"]; !r.Updated || r.Method != "self-update" || r.OldVersion != "codex-cli 0.175.0" || r.NewVersion != "codex-cli 0.176.0" {
		t.Fatalf("unexpected standalone codex result: %+v", r)
	}

	selfCalls := pe.readSelfCalls()
	if !slices.Contains(selfCalls, "claude") || !slices.Contains(selfCalls, "agy") || !slices.Contains(selfCalls, "codex") {
		t.Fatalf("expected self-update calls for claude/agy/codex, got %v", selfCalls)
	}
	for _, c := range pe.readBrewCalls() {
		if len(c) > 0 && c[0] == "upgrade" {
			t.Fatalf("did not expect brew upgrade for shadowed standalone binaries, got %v", c)
		}
	}
}

func TestSyncProviderUpdatesPerProviderActiveSessionIsolation(t *testing.T) {
	pe := newProviderTestEnv(t)
	pe.installFakeBrew(fakeBrewConfig{
		Casks:    []string{"claude-code@latest", "antigravity-cli", "codex", "antigravity"},
		Formulae: []string{"rex", "tmux"},
		Outdated: brewOutdatedReport{
			Casks: []brewOutdatedEntry{
				{Name: "claude-code@latest", InstalledVersions: []string{"2.1.339"}, CurrentVersion: "2.1.341"},
				{Name: "antigravity-cli", InstalledVersions: []string{"1.5.26"}, CurrentVersion: "1.5.27"},
				{Name: "codex", InstalledVersions: []string{"0.172.0"}, CurrentVersion: "0.175.0"},
				{Name: "antigravity", InstalledVersions: []string{"2.39.0"}, CurrentVersion: "2.40.0"},
			},
			Formulae: []brewOutdatedEntry{
				{Name: "rex", InstalledVersions: []string{"1.0.0"}, CurrentVersion: "1.0.1"},
				{Name: "tmux", InstalledVersions: []string{"3.8"}, CurrentVersion: "3.8a"},
			},
		},
	})
	for _, bin := range []string{"claude", "agy", "codex"} {
		pe.installBrewManagedBin(bin)
	}
	// Active tmux claude session + active rex agy session.
	pe.installFakeTmux(fakeTmuxState{
		Sessions: []string{"claude-work"},
		Panes: map[string][]fakeTmuxPane{
			"claude-work": {{ID: "%1", Dead: false, PID: "999999", Cmd: "claude"}},
		},
		Options: map[string]map[string]string{
			"%1": {"@claude_managed": "1"},
		},
	})
	pe.installFakeRex(pe.brewBin, fakeRexState{
		Sessions: []rexSession{{Label: "agy-work", SessionID: "rex-123"}},
	})

	// Active Antigravity app session backed by live fake hub.
	var mu sync.Mutex
	archived := false
	const testCSRF = "csrf-provider-test"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-antigravity-csrf-token") != testCSRF {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/product.v1.ConversationService/GetConversation":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "11111111-1111-4111-8111-000000000001",
				"annotations": map[string]any{
					"title":    "work",
					"archived": archived,
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	hubBytes, _ := json.Marshal(agyHubInfo{
		PID:       os.Getpid(),
		HTTPPort:  port,
		HTTPSPort: port,
		LSVersion: "2.39.0",
		CSRFToken: testCSRF,
	})
	if err := os.WriteFile(filepath.Join(pe.agyDataDir, "daemon", fmt.Sprintf("hub_%d.json", port)), hubBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeAppSessionState(HarnessAgy, "work", appSessionState{
		Name:           "work",
		ConversationID: "11111111-1111-4111-8111-000000000001",
		Directory:      pe.base,
	}); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	results, err := SyncProviderUpdates(t.Context(), ProviderUpdateOpts{
		StatePath: pe.statePath,
		PathEnv:   pe.pathEnv(),
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("SyncProviderUpdates failed: %v", err)
	}
	byName := resultMap(results)

	for _, activeName := range []string{"claude", "agy", "antigravity-app", "rex", "tmux"} {
		r := byName[activeName]
		if r.Updated || r.SkippedReason != "active session" || !r.LogSkipped {
			t.Fatalf("expected %s skipped for active session with LogSkipped=true, got %+v", activeName, r)
		}
	}
	if r := byName["codex"]; !r.Updated || r.NewVersion != "0.175.0" {
		t.Fatalf("expected idle codex to update while others busy, got %+v", r)
	}

	// Second run 5 minutes later while still active: still skipped, LogSkipped=false (deferred log cooldown).
	results2, err := SyncProviderUpdates(t.Context(), ProviderUpdateOpts{
		StatePath: pe.statePath,
		PathEnv:   pe.pathEnv(),
		Now:       func() time.Time { return now.Add(5 * time.Minute) },
	})
	if err != nil {
		t.Fatalf("second SyncProviderUpdates failed: %v", err)
	}
	byName2 := resultMap(results2)
	if r := byName2["antigravity-app"]; r.SkippedReason != "active session" || r.LogSkipped {
		t.Fatalf("expected antigravity-app deferred without repeated log, got %+v", r)
	}
	if r := byName2["codex"]; r.SkippedReason != "throttled" {
		t.Fatalf("expected codex throttled on second run, got %+v", r)
	}

	// Archive the Antigravity app session; next sync 10 minutes later must update antigravity-app immediately.
	mu.Lock()
	archived = true
	mu.Unlock()
	results3, err := SyncProviderUpdates(t.Context(), ProviderUpdateOpts{
		StatePath: pe.statePath,
		PathEnv:   pe.pathEnv(),
		Now:       func() time.Time { return now.Add(10 * time.Minute) },
	})
	if err != nil {
		t.Fatalf("third SyncProviderUpdates failed: %v", err)
	}
	byName3 := resultMap(results3)
	if r := byName3["antigravity-app"]; !r.Updated || r.NewVersion != "2.40.0" {
		t.Fatalf("expected antigravity-app to update immediately after session closed, got %+v", r)
	}
}

func TestSyncProviderUpdatesErrorCooldownKillSwitchForceAndLocks(t *testing.T) {
	pe := newProviderTestEnv(t)
	pe.installFakeSelfUpdater(pe.localBin, "claude", "2.1.337", "2.1.341", true)
	pe.installFakeSelfUpdater(pe.localBin, "codex", "0.175.0", "0.176.0", false)

	// Kill switch disables checks when Force is false.
	t.Setenv("FLEET_SKIP_PROVIDER_UPDATES", "1")
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	resSkip, err := SyncProviderUpdates(t.Context(), ProviderUpdateOpts{
		StatePath: pe.statePath,
		PathEnv:   pe.pathEnv(),
		Now:       func() time.Time { return now },
	})
	if err != nil || len(resSkip) != 0 {
		t.Fatalf("expected kill switch to return nil, got res=%+v err=%v", resSkip, err)
	}

	// Hold codex upgrade.lock with current PID; Force bypasses kill switch.
	codexLock := upgradeLockPath(HarnessCodex)
	if err := os.MkdirAll(filepath.Dir(codexLock), 0o755); err != nil {
		t.Fatal(err)
	}
	releaseCodexLock, err := acquireUpgradeLock(codexLock)
	if err != nil {
		t.Fatal(err)
	}

	res1, err := SyncProviderUpdates(t.Context(), ProviderUpdateOpts{
		StatePath: pe.statePath,
		PathEnv:   pe.pathEnv(),
		Force:     true,
		Now:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("SyncProviderUpdates failed: %v", err)
	}
	by1 := resultMap(res1)
	if by1["claude"].Err == nil {
		t.Fatalf("expected claude update error, got %+v", by1["claude"])
	}
	if by1["codex"].SkippedReason != "upgrade in progress" {
		t.Fatalf("expected codex skipped due to active lock, got %+v", by1["codex"])
	}
	releaseCodexLock()

	// Also verify Start rejects agy app session when agy upgrade.lock is active.
	agyLock := upgradeLockPath(HarnessAgy)
	if err := os.MkdirAll(filepath.Dir(agyLock), 0o755); err != nil {
		t.Fatal(err)
	}
	releaseAgyLock, err := acquireUpgradeLock(agyLock)
	if err != nil {
		t.Fatal(err)
	}
	_, startErr := Start(StartOpts{Harness: HarnessAgy, Name: "blocked", Directory: pe.base})
	releaseAgyLock()
	if startErr == nil || !strings.Contains(startErr.Error(), "upgrade is running") {
		t.Fatalf("expected agy app Start to fail while upgrade.lock held, got %v", startErr)
	}

	// Unset kill switch and test ErrorCooldown: claude must throttle within 30m and retry after 31m.
	t.Setenv("FLEET_SKIP_PROVIDER_UPDATES", "")
	pe.installFakeSelfUpdater(pe.localBin, "claude", "2.1.337", "2.1.341", false)

	res2, err := SyncProviderUpdates(t.Context(), ProviderUpdateOpts{
		StatePath: pe.statePath,
		PathEnv:   pe.pathEnv(),
		Now:       func() time.Time { return now.Add(10 * time.Minute) },
	})
	if err != nil {
		t.Fatalf("second SyncProviderUpdates failed: %v", err)
	}
	by2 := resultMap(res2)
	if by2["claude"].SkippedReason != "throttled" {
		t.Fatalf("expected claude throttled during error cooldown, got %+v", by2["claude"])
	}
	if !by2["codex"].Updated {
		t.Fatalf("expected codex to update once lock released, got %+v", by2["codex"])
	}

	res3, err := SyncProviderUpdates(t.Context(), ProviderUpdateOpts{
		StatePath: pe.statePath,
		PathEnv:   pe.pathEnv(),
		Now:       func() time.Time { return now.Add(31 * time.Minute) },
	})
	if err != nil {
		t.Fatalf("third SyncProviderUpdates failed: %v", err)
	}
	by3 := resultMap(res3)
	if !by3["claude"].Updated || by3["claude"].NewVersion != "2.1.341" {
		t.Fatalf("expected claude retry after error cooldown, got %+v", by3["claude"])
	}
}
