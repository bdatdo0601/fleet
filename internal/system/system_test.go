package system

import (
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/release"
)

func TestDaemonPlistValidation(t *testing.T) {
	plist, err := BuildDaemonPlist(DaemonOpts{
		Label:      paths.SyncLabel,
		Args:       []string{"/usr/local/libexec/fleet/fleet", "sync"},
		Interval:   300,
		LogPath:    "/var/log/fleet-sync.log",
		WorkDir:    "/usr/local/libexec/fleet",
		KeepAlive:  false,
		WatchPaths: []string{"/Users/test/.fleet/nebula-restart.req"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plist, "<key>WatchPaths</key>") || !strings.Contains(plist, "/Users/test/.fleet/nebula-restart.req") {
		t.Fatalf("expected WatchPaths in daemon plist:\n%s", plist)
	}
	if _, err := exec.LookPath("plutil"); err == nil {
		pFile := filepath.Join(t.TempDir(), "test.plist")
		_ = os.WriteFile(pFile, []byte(plist), 0o644)
		if out, err := exec.Command("plutil", "-lint", pFile).CombinedOutput(); err != nil {
			t.Fatalf("plutil -lint failed: %v\n%s\n%s", err, string(out), plist)
		}
	}

	agentPlist, err := BuildAgentPlist(AgentOpts{
		Label:     paths.SlackerWorkerLabel,
		Args:      []string{"/opt/homebrew/bin/fleet", "slacker", "worker"},
		LogPath:   "/tmp/slacker-worker.log",
		WorkDir:   "/tmp",
		KeepAlive: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(agentPlist, "<key>LimitLoadToSessionType</key>") || !strings.Contains(agentPlist, "<string>Aqua</string>") {
		t.Fatalf("expected Aqua session type in agent plist:\n%s", agentPlist)
	}
	if _, err := exec.LookPath("plutil"); err == nil {
		aFile := filepath.Join(t.TempDir(), "agent.plist")
		_ = os.WriteFile(aFile, []byte(agentPlist), 0o644)
		if out, err := exec.Command("plutil", "-lint", aFile).CombinedOutput(); err != nil {
			t.Fatalf("plutil -lint failed on agent plist: %v\n%s\n%s", err, string(out), agentPlist)
		}
	}

	if u, err := user.Current(); err == nil && u.Username != "" && u.HomeDir != "" {
		userDaemonPlist, err := BuildDaemonPlist(DaemonOpts{
			Label:   paths.ServeLabel,
			Args:    []string{"/usr/local/libexec/fleet/fleet", "serve"},
			User:    u.Username,
			LogPath: filepath.Join(u.HomeDir, ".fleet", "serve.log"),
			WorkDir: filepath.Join(u.HomeDir, ".fleet"),
		})
		if err != nil {
			t.Fatalf("BuildDaemonPlist with user failed: %v", err)
		}
		wantLocalBin := filepath.Join(u.HomeDir, ".local", "bin")
		if !strings.Contains(userDaemonPlist, wantLocalBin) {
			t.Fatalf("expected %s in user daemon PATH:\n%s", wantLocalBin, userDaemonPlist)
		}
	}
	rootDaemonPlist, err := BuildDaemonPlist(DaemonOpts{
		Label:   paths.EdgeLabel,
		Args:    []string{"/usr/local/libexec/fleet/fleet", "edge"},
		LogPath: "/var/log/fleet-edge.log",
	})
	if err != nil {
		t.Fatalf("BuildDaemonPlist root failed: %v", err)
	}
	if !strings.Contains(rootDaemonPlist, "<string>"+paths.RootPathEnv+"</string>") || strings.Contains(rootDaemonPlist, "/opt/homebrew") {
		t.Fatalf("expected root-only PATH when User is empty:\n%s", rootDaemonPlist)
	}
	if u, err := user.Current(); err == nil && u.Username != "" && u.HomeDir != "" {
		proxyPlist, err := BuildDaemonPlist(DaemonOpts{
			Label:     paths.ProxyLabel,
			Args:      []string{"/usr/local/libexec/fleet/fleet", "proxy", "run", "--state-dir", filepath.Join(u.HomeDir, ".fleet")},
			User:      u.Username,
			KeepAlive: true,
			LogPath:   filepath.Join(u.HomeDir, ".fleet", "proxy.log"),
			WorkDir:   filepath.Join(u.HomeDir, ".fleet"),
		})
		if err != nil {
			t.Fatalf("BuildDaemonPlist proxy failed: %v", err)
		}
		if !strings.Contains(proxyPlist, paths.ProxyLabel) || !strings.Contains(proxyPlist, "proxy.log") || !strings.Contains(proxyPlist, "<string>run</string>") {
			t.Fatalf("unexpected proxy plist:\n%s", proxyPlist)
		}
	}
}

func TestInstallBinaryAtomicAndRollbackAndClientUpdate(t *testing.T) {
	tmp := t.TempDir()
	goodBin := filepath.Join(tmp, "good-fleet")
	badBin := filepath.Join(tmp, "bad-fleet")
	v1Bin := filepath.Join(tmp, "v1-fleet")

	_ = os.WriteFile(v1Bin, []byte("#!/bin/sh\necho 'fleet 0.1.0 (v1)'\n"), 0o755)
	_ = os.WriteFile(goodBin, []byte("#!/bin/sh\necho 'fleet 0.1.0 (v2)'\n"), 0o755)
	_ = os.WriteFile(badBin, []byte("#!/bin/sh\necho 'broken'; exit 1\n"), 0o755)

	target := filepath.Join(tmp, "libexec", "fleet")
	symlink := filepath.Join(tmp, "bin", "fleet")

	// Install v1 first
	prev, err := InstallBinaryAtomic(v1Bin, target, symlink)
	if err != nil || prev != "" {
		t.Fatalf("v1 install failed: prev=%q err=%v", prev, err)
	}
	// Broken binary must be rejected by smoke test without overwriting v1
	if _, err := InstallBinaryAtomic(badBin, target, symlink); err == nil {
		t.Fatal("expected smoke test failure for bad binary")
	}
	out, _ := exec.Command(symlink, "version").CombinedOutput()
	if !strings.Contains(string(out), "(v1)") {
		t.Fatalf("expected v1 preserved after bad smoke test, got %q", string(out))
	}

	// Install v2 via a signed release relayed by a mock lighthouse.
	goodBytes, _ := os.ReadFile(goodBin)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/binary" && r.URL.Query().Get("os") == runtime.GOOS && r.URL.Query().Get("arch") == runtime.GOARCH {
			_, _ = w.Write(goodBytes)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)

	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	mlPriv, _ := mldsa.GenerateKey(mldsa.MLDSA87())
	anchor := &release.TrustAnchor{Ed25519: []ed25519.PublicKey{pub}, MLDSA: []*mldsa.PublicKey{mlPriv.PublicKey()}}
	mBytes, sig, mlSig := signTestRelease(t, priv, mlPriv, 100, map[string]string{release.FleetArtifactKey(runtime.GOOS, runtime.GOARCH): goodBin})
	opts := ClientUpdateOpts{APIURL: srv.URL, ManifestBytes: mBytes, Signature: sig, MLDSASignature: mlSig, TargetBin: target, SymlinkPath: symlink, Anchor: anchor}

	// A manifest signed by an untrusted key (Ed25519 or ML-DSA) is refused.
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	badBytes, badSig, badMLSig := signTestRelease(t, otherPriv, mlPriv, 100, map[string]string{release.FleetArtifactKey(runtime.GOOS, runtime.GOARCH): goodBin})
	if updated, err := UpdateClientFromRelease(ClientUpdateOpts{APIURL: srv.URL, ManifestBytes: badBytes, Signature: badSig, MLDSASignature: badMLSig, TargetBin: target, SymlinkPath: symlink, Anchor: anchor}); err == nil || updated {
		t.Fatalf("expected untrusted Ed25519 signature to be refused, got updated=%v err=%v", updated, err)
	}
	if updated, err := UpdateClientFromRelease(ClientUpdateOpts{APIURL: srv.URL, ManifestBytes: mBytes, Signature: sig, MLDSASignature: "", TargetBin: target, SymlinkPath: symlink, Anchor: anchor}); err == nil || updated {
		t.Fatalf("expected missing ML-DSA signature to be refused, got updated=%v err=%v", updated, err)
	}
	// A manifest that names a different binary than the lighthouse serves is refused.
	v3Bin := filepath.Join(tmp, "v3-fleet")
	_ = os.WriteFile(v3Bin, []byte("#!/bin/sh\necho 'fleet 0.1.0 (v3)'\n"), 0o755)
	wrongBytes, wrongSig, wrongMLSig := signTestRelease(t, priv, mlPriv, 100, map[string]string{release.FleetArtifactKey(runtime.GOOS, runtime.GOARCH): v3Bin})
	if updated, err := UpdateClientFromRelease(ClientUpdateOpts{APIURL: srv.URL, ManifestBytes: wrongBytes, Signature: wrongSig, MLDSASignature: wrongMLSig, TargetBin: target, SymlinkPath: symlink, Anchor: anchor}); err == nil || updated {
		t.Fatalf("expected served binary mismatch to be refused, got updated=%v err=%v", updated, err)
	}

	updated, err := UpdateClientFromRelease(opts)
	if err != nil || !updated {
		t.Fatalf("UpdateClientFromRelease failed: updated=%v err=%v", updated, err)
	}
	out2, _ := exec.Command(symlink, "version").CombinedOutput()
	if !strings.Contains(string(out2), "(v2)") {
		t.Fatalf("expected v2 via symlink, got %q", string(out2))
	}

	// Second call with the installed binary already matching is a no-op.
	updated2, err := UpdateClientFromRelease(opts)
	if err != nil || updated2 {
		t.Fatalf("expected no-op when installed binary matches: updated=%v err=%v", updated2, err)
	}

	// Rollback restores v1
	if err := RollbackBinary(target, target+".prev"); err != nil {
		t.Fatal(err)
	}
	out3, _ := exec.Command(symlink, "version").CombinedOutput()
	if !strings.Contains(string(out3), "(v1)") {
		t.Fatalf("expected v1 after rollback, got %q", string(out3))
	}
}

func TestParseLaunchctlPIDAndProcessStartTime(t *testing.T) {
	sample := `
gui/501/io.github.bdatdo0601.fleet.slacker-worker = {
	active count = 1
	state = running
	pid = 7015
}
`
	if got := parseLaunchctlPID(sample); got != 7015 {
		t.Fatalf("parseLaunchctlPID = %d, want 7015", got)
	}
	if got := parseLaunchctlPID("state = waiting\n"); got != 0 {
		t.Fatalf("parseLaunchctlPID(no pid) = %d, want 0", got)
	}

	tsSingleDigit, err := parseProcessStartTime("Wed Nov  5 09:04:05 2026\n")
	if err != nil {
		t.Fatalf("parseProcessStartTime single digit failed: %v", err)
	}
	wantSingle := time.Date(2026, time.November, 5, 9, 4, 5, 0, time.Local)
	if !tsSingleDigit.Equal(wantSingle) {
		t.Fatalf("got %v, want %v", tsSingleDigit, wantSingle)
	}

	tsDoubleDigit, err := parseProcessStartTime("Wed Nov 25 21:40:54 2026")
	if err != nil {
		t.Fatalf("parseProcessStartTime double digit failed: %v", err)
	}
	wantDouble := time.Date(2026, time.November, 25, 21, 40, 54, 0, time.Local)
	if !tsDoubleDigit.Equal(wantDouble) {
		t.Fatalf("got %v, want %v", tsDoubleDigit, wantDouble)
	}
	if _, err := parseProcessStartTime("   "); err == nil {
		t.Fatal("expected parseProcessStartTime(empty) to fail")
	}
}

func TestBuildAgentPlistWithPathEnvAndShell(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	withShell, err := BuildAgentPlist(AgentOpts{
		Label:     paths.SlackerWorkerLabel,
		Args:      []string{"/usr/local/libexec/fleet/fleet", "slacker", "worker"},
		LogPath:   "/tmp/slacker-worker.log",
		WorkDir:   home,
		KeepAlive: true,
		ExtraPath: "/extra/bin",
		PathEnv:   "/proto/shims:/opt/homebrew/bin:/extra/bin:/usr/bin",
		Shell:     "/bin/zsh",
	})
	if err != nil {
		t.Fatal(err)
	}
	wantPath := "/extra/bin:/proto/shims:/opt/homebrew/bin:/usr/bin:" + filepath.Join(home, ".local", "bin") + ":/opt/homebrew/sbin:/usr/local/bin:/usr/local/sbin:/bin:/usr/sbin:/sbin"
	if !strings.Contains(withShell, "<string>"+wantPath+"</string>") {
		t.Fatalf("unexpected PATH in plist:\nwant: %s\ngot:\n%s", wantPath, withShell)
	}
	if !strings.Contains(withShell, "<key>SHELL</key>\n\t\t<string>/bin/zsh</string>") {
		t.Fatalf("expected SHELL=/bin/zsh in plist:\n%s", withShell)
	}
	if _, err := exec.LookPath("plutil"); err == nil {
		pFile := filepath.Join(t.TempDir(), "agent.plist")
		if err := os.WriteFile(pFile, []byte(withShell), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("plutil", "-lint", pFile).CombinedOutput(); err != nil {
			t.Fatalf("plutil -lint failed: %v\n%s", err, string(out))
		}
	}

	withoutShell, err := BuildAgentPlist(AgentOpts{
		Label:   paths.SlackerWorkerLabel,
		Args:    []string{"/usr/local/libexec/fleet/fleet", "slacker", "worker"},
		PathEnv: "/proto/shims",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(withoutShell, "<key>SHELL</key>") {
		t.Fatalf("did not expect SHELL key when Shell is empty:\n%s", withoutShell)
	}
}

func TestReloadLaunchdServiceWaitsPastSlowShutdownAndRetriesBootstrap(t *testing.T) {
	bootoutCalls := 0
	loadedChecks := 0
	bootstrapCalls := 0
	var slept time.Duration

	err := reloadLaunchdService(
		"/Library/LaunchDaemons/io.github.bdatdo0601.fleet.serve.plist",
		func() { bootoutCalls++ },
		func() bool {
			loadedChecks++
			// Simulate a 6-second teardown (40 * 150ms > old 3s cap).
			return loadedChecks <= 40
		},
		func() (string, error) {
			bootstrapCalls++
			// Simulate transient launchd EIO (exit status 5) before succeeding.
			if bootstrapCalls < 4 {
				return "Bootstrap failed: 5: Input/output error", errors.New("exit status 5")
			}
			return "", nil
		},
		func(d time.Duration) { slept += d },
	)
	if err != nil {
		t.Fatalf("reloadLaunchdService failed: %v", err)
	}
	if bootoutCalls != 1 {
		t.Fatalf("bootoutCalls = %d, want 1", bootoutCalls)
	}
	if loadedChecks != 41 {
		t.Fatalf("loadedChecks = %d, want 41", loadedChecks)
	}
	if bootstrapCalls != 4 {
		t.Fatalf("bootstrapCalls = %d, want 4", bootstrapCalls)
	}
	wantSleep := 40*launchdUnloadPollInterval + 3*launchdBootstrapInterval
	if slept != wantSleep {
		t.Fatalf("slept = %v, want %v", slept, wantSleep)
	}
}

func TestBuildSyncDaemonOptsIntervalsAndArgs(t *testing.T) {
	lh := buildSyncDaemonOpts("/usr/local/libexec/fleet/fleet", "/usr/local/libexec/fleet", true, false, "/var/db/sync-now.req")
	if lh.Interval != paths.LighthouseSyncIntervalSeconds {
		t.Fatalf("lighthouse interval = %d, want %d", lh.Interval, paths.LighthouseSyncIntervalSeconds)
	}
	if len(lh.Args) != 3 || lh.Args[1] != "sync" || lh.Args[2] != "--scheduled" {
		t.Fatalf("unexpected lighthouse args: %v", lh.Args)
	}

	peer := buildSyncDaemonOpts("/usr/local/libexec/fleet/fleet", "/usr/local/libexec/fleet", false, false, "/home/u/.local/state/fleet-node/sync-now.req")
	if peer.Interval != paths.PeerSyncIntervalSeconds {
		t.Fatalf("peer interval = %d, want %d", peer.Interval, paths.PeerSyncIntervalSeconds)
	}
	if len(peer.Args) != 3 || peer.Args[1] != "sync" || peer.Args[2] != "--scheduled" {
		t.Fatalf("unexpected peer args: %v", peer.Args)
	}
}

func TestEnsureLaunchdDaemonCurrentOnlyReloadsOnChange(t *testing.T) {
	tmp := t.TempDir()
	plistPath := filepath.Join(tmp, paths.SyncLabel+".plist")
	oldPlist := "<?xml version=\"1.0\"?><plist><dict><key>StartInterval</key><integer>300</integer></dict></plist>\n"
	if err := os.WriteFile(plistPath, []byte(oldPlist), 0o644); err != nil {
		t.Fatal(err)
	}

	writeFn := func(path, content string, mode os.FileMode) (bool, error) {
		return paths.WriteFileAtomic(path, []byte(content), mode, nil, nil)
	}

	var reloads int
	opts := buildSyncDaemonOpts("/usr/local/libexec/fleet/fleet", "/usr/local/libexec/fleet", false, true, "/Users/test/.local/state/fleet-node/sync-now.req")
	changed, err := ensureLaunchdDaemonCurrent(opts, plistPath, writeFn, func(label, p string) error {
		reloads++
		if label != paths.SyncLabel || p != plistPath {
			t.Fatalf("unexpected reload args: label=%q path=%q", label, p)
		}
		return nil
	})
	if err != nil || !changed || reloads != 1 {
		t.Fatalf("first migration = changed=%v reloads=%d err=%v, want changed=true reloads=1", changed, reloads, err)
	}
	updatedBytes, err := os.ReadFile(plistPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(updatedBytes), "<string>--scheduled</string>") || !strings.Contains(string(updatedBytes), "<integer>900</integer>") {
		t.Fatalf("expected migrated plist to contain --scheduled and 900:\n%s", string(updatedBytes))
	}

	changed, err = ensureLaunchdDaemonCurrent(opts, plistPath, writeFn, func(string, string) error {
		reloads++
		return nil
	})
	if err != nil || changed || reloads != 1 {
		t.Fatalf("idempotent check = changed=%v reloads=%d err=%v, want changed=false reloads=1", changed, reloads, err)
	}
}
