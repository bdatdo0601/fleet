package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type fakeCDPBrowser struct {
	mu         sync.Mutex
	server     *http.Server
	ln         net.Listener
	port       int
	wsPath     string
	profileDir string
	alive      atomic.Bool
	tabs       atomic.Int32
	killCalls  atomic.Int32
	lastSignal atomic.Int32
}

func reserveFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func newFakeCDPBrowser(t *testing.T, profileDir, wsPath string) *fakeCDPBrowser {
	t.Helper()
	fb := &fakeCDPBrowser{
		port:       reserveFreePort(t),
		wsPath:     wsPath,
		profileDir: profileDir,
	}
	fb.tabs.Store(1)
	t.Cleanup(fb.stop)
	return fb
}

func (fb *fakeCDPBrowser) start() error {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if fb.ln != nil {
		return nil
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", fb.port))
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"Browser":              "Chrome/158.0.0.0",
			"webSocketDebuggerUrl": fmt.Sprintf("ws://127.0.0.1:%d%s", fb.port, fb.wsPath),
		})
	})
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, _ *http.Request) {
		n := int(fb.tabs.Load())
		list := make([]map[string]string, 0, n)
		for i := range n {
			list = append(list, map[string]string{
				"id":   fmt.Sprintf("tab-%d", i+1),
				"type": "page",
				"url":  "about:blank",
			})
		}
		_ = json.NewEncoder(w).Encode(list)
	})
	mux.HandleFunc("/json/new", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		fb.tabs.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]string{
			"id":   fmt.Sprintf("tab-%d", fb.tabs.Load()),
			"type": "page",
			"url":  r.URL.RawQuery,
		})
	})
	srv := &http.Server{Handler: mux}
	fb.ln = ln
	fb.server = srv
	fb.alive.Store(true)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			_ = err
		}
	}()
	return nil
}

func (fb *fakeCDPBrowser) stop() {
	fb.mu.Lock()
	srv := fb.server
	ln := fb.ln
	fb.server = nil
	fb.ln = nil
	fb.alive.Store(false)
	fb.mu.Unlock()
	if srv != nil {
		_ = srv.Close()
	}
	if ln != nil {
		_ = ln.Close()
	}
}

func TestBrowserManagerLifecycleAndAdoption(t *testing.T) {
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "state")
	profileDir := filepath.Join(tmp, "chrome-profile")
	t.Setenv("FLEET_BROWSER_PROFILE_DIR", profileDir)

	const wsPath = "/devtools/browser/test-managed-id"
	fb := newFakeCDPBrowser(t, profileDir, wsPath)
	t.Setenv("FLEET_BROWSER_PORT", strconv.Itoa(fb.port))

	const fakePID = 42424
	var startCalls atomic.Int32
	var launchedArgs []string

	makeMgr := func() *BrowserManager {
		return NewBrowserManager(BrowserManagerOpts{
			StateDir: stateDir,
			HomeDir:  tmp,
			FindChromeFn: func() string {
				return "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
			},
			StartProcFn: func(_ string, args []string) (int, error) {
				startCalls.Add(1)
				launchedArgs = append([]string(nil), args...)
				if err := os.MkdirAll(profileDir, 0o700); err != nil {
					return 0, err
				}
				content := fmt.Sprintf("%d\n%s\n", fb.port, wsPath)
				if err := os.WriteFile(filepath.Join(profileDir, "DevToolsActivePort"), []byte(content), 0o600); err != nil {
					return 0, err
				}
				if err := fb.start(); err != nil {
					return 0, err
				}
				return fakePID, nil
			},
			PIDAliveFn: func(pid int) bool {
				return pid == fakePID && fb.alive.Load()
			},
			ProcMatchesProfileFn: func(pid int, pDir string) bool {
				return pid == fakePID && pDir == profileDir
			},
			FindProfilePIDFn: func(pDir string) int {
				if pDir == profileDir && fb.alive.Load() {
					return fakePID
				}
				return 0
			},
			KillPIDFn: func(pid int, sig syscall.Signal) error {
				if pid == fakePID {
					fb.killCalls.Add(1)
					fb.lastSignal.Store(int32(sig))
					fb.stop()
				}
				return nil
			},
			PollInterval:      10 * time.Millisecond,
			PollTimeout:       time.Second,
			ReconcileInterval: 10 * time.Millisecond,
		})
	}

	ctx := context.Background()
	mgr := makeMgr()

	// 1. Default status is stopped and disabled.
	st0 := mgr.Status(ctx)
	if st0.Enabled || st0.State != "stopped" || st0.Managed || st0.Port != fb.port {
		t.Fatalf("unexpected initial status: %+v", st0)
	}

	// 2. Ensure launches Chrome with non-default user-data-dir and reaches running state.
	st1, err := mgr.Ensure(ctx, BrowserEnsureRequest{})
	if err != nil {
		t.Fatalf("Ensure failed: %v", err)
	}
	if !st1.Enabled || st1.State != "running" || !st1.Managed || st1.PID != fakePID || st1.Tabs != 1 {
		t.Fatalf("unexpected Ensure status: %+v", st1)
	}
	if startCalls.Load() != 1 {
		t.Fatalf("expected 1 start call, got %d", startCalls.Load())
	}
	joinedArgs := strings.Join(launchedArgs, " ")
	if !strings.Contains(joinedArgs, "--user-data-dir="+profileDir) || !strings.Contains(joinedArgs, fmt.Sprintf("--remote-debugging-port=%d", fb.port)) {
		t.Fatalf("unexpected launch args: %v", launchedArgs)
	}

	// 3. New BrowserManager instance adopts existing managed Chrome without re-launching.
	mgr2 := makeMgr()
	st2 := mgr2.Status(ctx)
	if !st2.Enabled || st2.State != "running" || !st2.Managed || st2.PID != fakePID {
		t.Fatalf("expected mgr2 to adopt running Chrome, got %+v", st2)
	}
	if _, err := mgr2.Ensure(ctx, BrowserEnsureRequest{}); err != nil {
		t.Fatalf("mgr2.Ensure failed: %v", err)
	}
	if startCalls.Load() != 1 {
		t.Fatalf("expected Ensure to reuse adopted Chrome without launching again, got %d starts", startCalls.Load())
	}

	// 4. OpenTab adds a tab via /json/new.
	openRes, err := mgr2.OpenTab(ctx, "https://example.com")
	if err != nil {
		t.Fatalf("OpenTab failed: %v", err)
	}
	if openRes.TargetID == "" || openRes.Status.Tabs != 2 {
		t.Fatalf("unexpected OpenTab result: %+v", openRes)
	}

	// 5. Stop terminates only the managed Chrome and sets enabled=false.
	st3, err := mgr2.Stop(ctx, true)
	if err != nil {
		t.Fatalf("Stop failed: %v", err)
	}
	if fb.killCalls.Load() != 1 || st3.Enabled || st3.State != "stopped" {
		t.Fatalf("unexpected Stop state: kills=%d status=%+v", fb.killCalls.Load(), st3)
	}
}

func TestBrowserManagerPortConflictAndReconcile(t *testing.T) {
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "state")
	profileDir := filepath.Join(tmp, "chrome-profile")
	defaultActivePort := filepath.Join(tmp, "default-DevToolsActivePort")
	t.Setenv("FLEET_BROWSER_PROFILE_DIR", profileDir)

	// Foreign CDP listener (different DevToolsActivePort path, unknown PID).
	foreign := newFakeCDPBrowser(t, filepath.Join(tmp, "other-profile"), "/devtools/browser/foreign-id")
	if err := foreign.start(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_BROWSER_PORT", strconv.Itoa(foreign.port))

	// Case A: default Chrome holds the port.
	if err := os.WriteFile(defaultActivePort, fmt.Appendf(nil, "%d\n/devtools/browser/foreign-id\n", foreign.port), 0o600); err != nil {
		t.Fatal(err)
	}

	var startCalls atomic.Int32
	var killCalls atomic.Int32
	var nowOffset atomic.Int64
	mgr := NewBrowserManager(BrowserManagerOpts{
		StateDir:                    stateDir,
		HomeDir:                     tmp,
		DefaultChromeActivePortPath: defaultActivePort,
		FindChromeFn:                func() string { return "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" },
		StartProcFn: func(_ string, _ []string) (int, error) {
			startCalls.Add(1)
			return 99999, nil
		},
		KillPIDFn: func(_ int, _ syscall.Signal) error {
			killCalls.Add(1)
			return nil
		},
		PollInterval:      10 * time.Millisecond,
		PollTimeout:       200 * time.Millisecond,
		ReconcileInterval: 10 * time.Millisecond,
		NowFn: func() time.Time {
			return time.Unix(1700000000, 0).Add(time.Duration(nowOffset.Add(int64(time.Second))))
		},
	})

	ctx := context.Background()
	st := mgr.Status(ctx)
	if st.State != "port_conflict" || !strings.Contains(st.ConflictReason, "chrome://inspect/#remote-debugging") {
		t.Fatalf("expected default Chrome conflict reason, got %+v", st)
	}

	if _, err := mgr.Ensure(ctx, BrowserEnsureRequest{}); err == nil {
		t.Fatal("expected Ensure to fail on port_conflict")
	}
	if startCalls.Load() != 0 || killCalls.Load() != 0 {
		t.Fatalf("conflict must neither spawn nor kill foreign process: starts=%d kills=%d", startCalls.Load(), killCalls.Load())
	}

	// Reconcile must also be a no-op on port_conflict.
	mgr.Reconcile(ctx)
	if startCalls.Load() != 0 {
		t.Fatalf("reconcile should not spawn during port_conflict")
	}

	// Case B: unknown non-Chrome process occupies the port.
	_ = os.Remove(defaultActivePort)
	stUnknown := mgr.Status(ctx)
	if stUnknown.State != "port_conflict" || !strings.Contains(stUnknown.ConflictReason, "occupied by another process") {
		t.Fatalf("expected generic conflict reason, got %+v", stUnknown)
	}

	// Case C: foreign listener stops -> Reconcile stays stopped when enabled=false, auto-starts when enabled=true.
	foreign.stop()
	if err := mgr.saveConfig(BrowserConfig{Enabled: false, Port: foreign.port, ProfileDir: profileDir}); err != nil {
		t.Fatal(err)
	}
	mgr.Reconcile(ctx)
	if startCalls.Load() != 0 {
		t.Fatalf("reconcile should not spawn when enabled=false")
	}

	// Enable and switch to a valid fake Chrome for Reconcile auto-restart.
	restarted := newFakeCDPBrowser(t, profileDir, "/devtools/browser/restarted")
	var rePID int32 = 51515
	mgr.opts.FindChromeFn = func() string { return "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" }
	mgr.opts.StartProcFn = func(_ string, _ []string) (int, error) {
		startCalls.Add(1)
		_ = os.MkdirAll(profileDir, 0o700)
		_ = os.WriteFile(filepath.Join(profileDir, "DevToolsActivePort"), fmt.Appendf(nil, "%d\n/devtools/browser/restarted\n", restarted.port), 0o600)
		if err := restarted.start(); err != nil {
			return 0, err
		}
		return int(rePID), nil
	}
	mgr.opts.PIDAliveFn = func(pid int) bool { return pid == int(rePID) && restarted.alive.Load() }
	mgr.opts.ProcMatchesProfileFn = func(pid int, pDir string) bool { return pid == int(rePID) && pDir == profileDir }
	mgr.opts.FindProfilePIDFn = func(pDir string) int {
		if pDir == profileDir && restarted.alive.Load() {
			return int(rePID)
		}
		return 0
	}
	if err := mgr.saveConfig(BrowserConfig{Enabled: true, Port: restarted.port, ProfileDir: profileDir}); err != nil {
		t.Fatal(err)
	}
	mgr.Reconcile(ctx)
	if startCalls.Load() != 1 {
		t.Fatalf("expected reconcile to auto-start enabled stopped browser, starts=%d", startCalls.Load())
	}
	if stAfter := mgr.Status(ctx); stAfter.State != "running" || !stAfter.Managed {
		t.Fatalf("expected running managed status after reconcile, got %+v", stAfter)
	}
}

func TestBrowserManagerNonBlockingStatusAndReapsFailedStartup(t *testing.T) {
	tmp := t.TempDir()
	stateDir := filepath.Join(tmp, "state")
	profileDir := filepath.Join(tmp, "chrome-profile")
	t.Setenv("FLEET_BROWSER_PROFILE_DIR", profileDir)
	freePort := reserveFreePort(t)
	t.Setenv("FLEET_BROWSER_PORT", strconv.Itoa(freePort))

	const fakePID = 61616
	var started atomic.Bool
	var alive atomic.Bool
	var killCalls atomic.Int32
	var lastSig atomic.Int32

	mgr := NewBrowserManager(BrowserManagerOpts{
		StateDir:     stateDir,
		HomeDir:      tmp,
		FindChromeFn: func() string { return "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" },
		StartProcFn: func(_ string, _ []string) (int, error) {
			alive.Store(true)
			started.Store(true)
			return fakePID, nil
		},
		PIDAliveFn:           func(pid int) bool { return pid == fakePID && alive.Load() },
		ProcMatchesProfileFn: func(pid int, pDir string) bool { return pid == fakePID && pDir == profileDir },
		FindProfilePIDFn:     func(string) int { return 0 },
		KillPIDFn: func(pid int, sig syscall.Signal) error {
			if pid == fakePID {
				killCalls.Add(1)
				lastSig.Store(int32(sig))
				alive.Store(false)
			}
			return nil
		},
		PollInterval: 20 * time.Millisecond,
		PollTimeout:  2 * time.Second,
	})

	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Millisecond)
	defer cancel()
	errCh := make(chan error, 1)
	go func() {
		_, err := mgr.Ensure(ctx, BrowserEnsureRequest{})
		errCh <- err
	}()

	// Wait until StartProcFn has launched and waitForBrowserReady is polling/sleeping.
	deadline := time.Now().Add(time.Second)
	for !started.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	// Status() must not block on BrowserManager.mu while Ensure sleeps in waitForBrowserReady.
	statusDone := make(chan BrowserStatus, 1)
	go func() {
		statusDone <- mgr.Status(t.Context())
	}()
	select {
	case <-statusDone:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("Status blocked while Ensure waited in waitForBrowserReady")
	}

	if err := <-errCh; err == nil {
		t.Fatal("expected Ensure to fail when Chrome never opens CDP port before timeout")
	}
	if killCalls.Load() == 0 || alive.Load() {
		t.Fatalf("expected failed Chrome startup to be reaped, kills=%d alive=%v sig=%d", killCalls.Load(), alive.Load(), lastSig.Load())
	}
}
