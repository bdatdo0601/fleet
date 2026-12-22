package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestValidateRexEndpointURLRejectsPassword(t *testing.T) {
	if _, err := validateRexEndpointURL("https://user:secret@rex-mac.mesh.test"); err == nil || !strings.Contains(err.Error(), "must not include a password") {
		t.Fatalf("expected password rejection error, got %v", err)
	}
	if u, err := validateRexEndpointURL("https://rex-mac.mesh.test"); err != nil || u.Host != "rex-mac.mesh.test" {
		t.Fatalf("expected valid URL, got u=%v err=%v", u, err)
	}
}

func TestRexLocalProxyInjectsBearerAndEnforcesPeerCheck(t *testing.T) {
	var gotAuth, gotOrigin string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotOrigin = r.Header.Get("Origin")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer up.Close()

	u, err := url.Parse(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	sockDir, err := os.MkdirTemp("/tmp", "fleet-rex-cli-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(sockDir) }()
	sockPath := filepath.Join(sockDir, "r.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	var allow atomic.Bool
	allow.Store(true)
	proxy := &rexLocalProxy{
		targetURL: u,
		token:     "in-memory-secret",
		verifyPeer: func(net.Conn) error {
			if !allow.Load() {
				return errors.New("peer denied")
			}
			return nil
		},
	}
	ctx := t.Context()
	go proxy.serve(ctx, ln)

	httpClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
			},
		},
	}
	req, _ := http.NewRequest(http.MethodGet, "http://rex/api/whoami", nil)
	req.Header.Set("Origin", "https://should-be-stripped.example")
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("proxy request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || gotAuth != "Bearer in-memory-secret" || gotOrigin != "" {
		t.Fatalf("unexpected upstream headers: status=%d auth=%q origin=%q", resp.StatusCode, gotAuth, gotOrigin)
	}

	// Disallowed peer must be dropped.
	allow.Store(false)
	req2, _ := http.NewRequest(http.MethodGet, "http://rex/api/whoami", nil)
	if resp2, err := httpClient.Do(req2); err == nil {
		_ = resp2.Body.Close()
		t.Fatal("expected rejected peer connection to fail")
	}
}

func TestCreateStableRexAppSocketValidation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))

	if _, err := createStableRexAppSocket("../escape"); err == nil {
		t.Fatal("expected invalid device name to be rejected")
	}
	badPath := filepath.Join(home, "state", "fleet-rex", "mbp.sock")
	if err := os.MkdirAll(filepath.Dir(badPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badPath, []byte("not-a-socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := createStableRexAppSocket("mbp"); err == nil || !strings.Contains(err.Error(), "non-socket") {
		t.Fatalf("expected non-socket refusal, got %v", err)
	}
}

func TestRexConnectDaemonHostedAutoLoginAndLockAll(t *testing.T) {
	sockDir, err := os.MkdirTemp("/tmp", "fleet-rex-uds-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(sockDir) }()
	t.Setenv("XDG_STATE_HOME", sockDir)
	t.Setenv("HOME", sockDir)
	nodeDir := filepath.Join(sockDir, "fleet-node")
	if err := os.MkdirAll(nodeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	nodeSock := filepath.Join(nodeDir, "node.sock")
	t.Setenv("FLEET_NODE_SOCK", nodeSock)
	ln, err := net.Listen("unix", nodeSock)
	if err != nil {
		t.Fatal(err)
	}
	var regCalled, closeAllCalled atomic.Bool
	nodeSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rex/proxy/register":
			regCalled.Store(true)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{
				"target_device": "mbp",
				"lease_id":      "lease-99",
				"socket_path":   filepath.Join(sockDir, "fleet-rex", "mbp.sock"),
				"expires_at":    time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
			})
		case "/rex/proxy/close":
			var body struct {
				All bool `json:"all"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.All {
				closeAllCalled.Store(true)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"closed":1}`)
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = nodeSrv.Serve(ln) }()
	defer func() { _ = nodeSrv.Close() }()

	var loginCalls, createCalls, deleteCalls, revokeAllCalls atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/rex/leases":
			n := createCalls.Add(1)
			if n == 1 {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"error":"cli session expired"}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"lease": map[string]any{
					"id":            "lease-99",
					"target_device": "mbp",
					"trust_score":   95,
					"trust_tier":    "trusted_workday",
					"expires_at":    time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
				},
				"token":   "tok-99",
				"rex_url": "https://rex-mbp.mesh.test",
			})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/rex/leases/"):
			deleteCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/rex/leases/revoke-all":
			revokeAllCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true,"revoked":1}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer hub.Close()

	origLogin := rexAutoLoginFn
	origOpen := openRexAppFn
	t.Cleanup(func() { rexAutoLoginFn = origLogin; openRexAppFn = origOpen })
	rexAutoLoginFn = func(*IO) error { loginCalls.Add(1); return nil }
	openRexAppFn = func() {}

	var out, errBuf bytes.Buffer
	if err := cmdRexConnect([]string{"mbp", "--allow-app", "--no-open", "--api", hub.URL}, &IO{Stdout: &out, Stderr: &errBuf}); err != nil {
		t.Fatalf("cmdRexConnect --allow-app: %v (stderr=%s)", err, errBuf.String())
	}
	if loginCalls.Load() != 1 || createCalls.Load() != 2 || !regCalled.Load() || deleteCalls.Load() != 0 {
		t.Fatalf("unexpected calls: login=%d create=%d reg=%v delete=%d", loginCalls.Load(), createCalls.Load(), regCalled.Load(), deleteCalls.Load())
	}
	if !strings.Contains(out.String(), "mbp.sock") || !strings.Contains(out.String(), "Hosted by fleet node") {
		t.Fatalf("unexpected stdout: %s", out.String())
	}

	out.Reset()
	if err := cmdRexLock([]string{"--all", "--api", hub.URL}, &IO{Stdout: &out, Stderr: &errBuf}); err != nil {
		t.Fatalf("cmdRexLock --all: %v", err)
	}
	if !closeAllCalled.Load() || revokeAllCalls.Load() != 1 {
		t.Fatalf("expected both local close-all and hub revoke-all: local=%v hub=%d", closeAllCalled.Load(), revokeAllCalls.Load())
	}
}
