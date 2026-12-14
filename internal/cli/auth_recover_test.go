package cli

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/codes"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/pki"
)

func TestCLIAuthSetupStatusDisableAndPluginEnv(t *testing.T) {
	stateDir := t.TempDir()
	t.Setenv("FLEET_STATE_DIR", stateDir)
	t.Setenv("FLEET_NEBULA_ETC", t.TempDir())

	var out bytes.Buffer
	cio := &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &out}

	if err := cmdAuthSetup([]string{
		"--state-dir", stateDir,
		"--issuer", "https://auth.fleet.example.com",
		"--client-id", "cid-1",
		"--client-secret", "sec-1",
	}, cio); err != nil {
		t.Fatalf("cmdAuthSetup: %v", err)
	}

	env := injectPluginAuthEnv(stateDir, []string{"FOO=bar"})
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, "FLEET_AUTH_REQUIRED=true") || !strings.Contains(joined, "FLEET_IDENTITY_PUBKEY=") {
		t.Fatalf("expected plugin auth env injected, got %v", env)
	}

	out.Reset()
	if err := cmdAuthStatus([]string{"--state-dir", stateDir, "--json"}, cio); err != nil {
		t.Fatalf("cmdAuthStatus: %v", err)
	}
	if !strings.Contains(out.String(), `"enabled": true`) || !strings.Contains(out.String(), `"has_ssh_ca": true`) {
		t.Fatalf("unexpected auth status output: %s", out.String())
	}

	if err := cmdAuthDisable([]string{"--state-dir", stateDir}, cio); err != nil {
		t.Fatalf("cmdAuthDisable: %v", err)
	}
	envDisabled := injectPluginAuthEnv(stateDir, []string{"FOO=bar"})
	if len(envDisabled) != 1 {
		t.Fatalf("expected no auth env injected when disabled, got %v", envDisabled)
	}
}

func TestSyncSSHUserCARollbackAndSSHLogin(t *testing.T) {
	sshDir := t.TempDir()
	dropInDir := filepath.Join(sshDir, "sshd_config.d")
	if err := os.MkdirAll(dropInDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile := func(path, content string, mode os.FileMode) (bool, error) {
		return paths.WriteFileAtomic(path, []byte(content), mode, nil, nil)
	}
	var out bytes.Buffer
	cio := &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &out}

	// Failing sshd -t rolls back 90-fleet.conf.
	syncSSHUserCAToDirs(cio, "2026-12-13", "ssh-ed25519 AAAATEST", sshDir, dropInDir, writeTestFile, func() error {
		return errors.New("syntax error")
	})
	if _, err := os.Stat(filepath.Join(dropInDir, "90-fleet.conf")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected 90-fleet.conf rolled back on sshd -t failure, err=%v", err)
	}

	// Passing sshd -t installs both CA pub and drop-in.
	syncSSHUserCAToDirs(cio, "2026-12-13", "ssh-ed25519 AAAATEST", sshDir, dropInDir, writeTestFile, func() error {
		return nil
	})
	dropInRaw, err := os.ReadFile(filepath.Join(dropInDir, "90-fleet.conf"))
	if err != nil || !strings.Contains(string(dropInRaw), "TrustedUserCAKeys") {
		t.Fatalf("expected TrustedUserCAKeys written, got %q err=%v", string(dropInRaw), err)
	}

	// fleet ssh-login writes <key>-cert.pub from mock API.
	caSigner, _, err := auth.EnsureSSHCA(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	userPub, _, _ := ed25519.GenerateKey(rand.Reader)
	sshPub, _ := ssh.NewPublicKey(userPub)
	pubPath := filepath.Join(t.TempDir(), "id_ed25519.pub")
	_ = os.WriteFile(pubPath, ssh.MarshalAuthorizedKey(sshPub), 0o644)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/auth/ssh-cert" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			PublicKey  string   `json:"public_key"`
			Principals []string `json:"principals"`
			Hours      int      `json:"hours"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		cert, sErr := auth.SignSSHUserCert(caSigner, req.PublicKey, req.Principals, "user", req.Hours, time.Now().UTC())
		if sErr != nil {
			http.Error(w, sErr.Error(), http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(cert)
	}))
	defer srv.Close()

	etc := t.TempDir()
	t.Setenv("FLEET_NEBULA_ETC", etc)
	_ = os.WriteFile(filepath.Join(etc, "fleet.json"), []byte(`{"name":"laptop","api":"`+srv.URL+`"}`), 0o644)

	if err := cmdSSHLogin([]string{"--key", pubPath, "--principal", "datdo", "--hours", "8"}, cio); err != nil {
		t.Fatalf("cmdSSHLogin: %v", err)
	}
	certBytes, err := os.ReadFile(strings.TrimSuffix(pubPath, ".pub") + "-cert.pub")
	if err != nil || !strings.Contains(string(certBytes), "-cert-v01@openssh.com ") {
		t.Fatalf("expected -cert.pub written, got %q err=%v", string(certBytes), err)
	}
}

func TestCLIRecoverRequestApproveApplyEndToEnd(t *testing.T) {
	f, srv, tmp := setupCLIServer(t)
	etc := t.TempDir()
	t.Setenv("FLEET_NEBULA_ETC", etc)
	t.Setenv("FLEET_INSTALL_BIN", filepath.Join(t.TempDir(), "missing-bin"))

	if err := pki.Keygen(filepath.Join(etc, "host.key"), filepath.Join(etc, "host.pub")); err != nil {
		t.Fatal(err)
	}
	pubRaw, _ := os.ReadFile(filepath.Join(etc, "host.pub"))
	if _, err := f.Approve(core.ApproveOpts{
		Name:       "stranded-mac",
		Pubkey:     string(pubRaw),
		Kind:       "mac",
		Group:      "managed",
		Passphrase: testPass,
	}); err != nil {
		t.Fatal(err)
	}

	// Point node config at lighthouse test server (simulating stranded Mac).
	_ = os.WriteFile(filepath.Join(etc, "fleet.json"), []byte(`{"name":"stranded-mac","api":"`+srv.URL+`"}`), 0o644)

	var reqOut bytes.Buffer
	reqIO := &IO{Stdin: strings.NewReader(""), Stdout: &reqOut, Stderr: &reqOut}
	if err := cmdRecoverRequest(nil, reqIO); err != nil {
		t.Fatalf("cmdRecoverRequest: %v", err)
	}
	if !strings.Contains(reqOut.String(), "-----BEGIN FLEET RECOVER REQUEST-----") {
		t.Fatalf("unexpected recover request output: %s", reqOut.String())
	}

	reqFile := filepath.Join(tmp, "recover.req")
	_ = os.WriteFile(reqFile, reqOut.Bytes(), 0o600)

	var appOut bytes.Buffer
	appIO := &IO{
		Stdin:  strings.NewReader(testPass + "\n"),
		Stdout: &appOut,
		Stderr: &appOut,
	}
	if err := cmdRecoverApprove([]string{"--block", reqFile, "--passphrase-stdin"}, appIO); err != nil {
		t.Fatalf("cmdRecoverApprove: %v (out=%s)", err, appOut.String())
	}
	if !strings.Contains(appOut.String(), "-----BEGIN FLEET RECOVER RESPONSE-----") {
		t.Fatalf("unexpected recover approve output: %s", appOut.String())
	}

	var applyOut bytes.Buffer
	applyIO := &IO{Stdin: strings.NewReader(""), Stdout: &applyOut, Stderr: &applyOut}
	if err := applyRecoveryResponse(applyIO, appOut.String(), true, syncRollbackOpts{
		reloadFn: func(*IO, string, bool) string { return "" },
		writeFileFn: func(p, c string, m os.FileMode) (bool, error) {
			return paths.WriteFileAtomic(p, []byte(c), m, nil, nil)
		},
	}); err != nil {
		t.Fatalf("applyRecoveryResponse: %v", err)
	}

	gotCert, err := os.ReadFile(filepath.Join(etc, "host.crt"))
	if err != nil || !strings.Contains(string(gotCert), "BEGIN NEBULA CERTIFICATE") {
		t.Fatalf("expected recovered host.crt written, got %q err=%v", string(gotCert), err)
	}
	gotCfg, err := os.ReadFile(filepath.Join(etc, "config.yml"))
	if err != nil || !strings.Contains(string(gotCfg), "disconnect_invalid: true") {
		t.Fatalf("expected recovered config.yml written, got %q err=%v", string(gotCfg), err)
	}
	_ = codes.RecoverResponse
}

func TestCLIAuthLoginLoopbackAndBrowserChallenge(t *testing.T) {
	// 1. Loopback API URL uses direct POST /v1/auth/cli-session.
	cacheDir := t.TempDir()
	t.Setenv("FLEET_CACHE_DIR", cacheDir)
	etc := t.TempDir()
	t.Setenv("FLEET_NEBULA_ETC", etc)

	localSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/auth/cli-session" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token":      "local-cli-tok-1",
			"device":     "lighthouse",
			"subject":    "lighthouse",
			"expires_at": "2026-12-15T00:00:00Z",
		})
	}))
	defer localSrv.Close()
	_ = os.WriteFile(filepath.Join(etc, "fleet.json"), []byte(`{"name":"lighthouse","api":"`+localSrv.URL+`"}`), 0o644)

	var out bytes.Buffer
	cio := &IO{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &out}
	if err := runAuthCLILogin([]string{"--ttl-minutes", "30"}, cio, time.Millisecond); err != nil {
		t.Fatalf("loopback runAuthCLILogin: %v", err)
	}
	if got := auth.ReadCLISessionToken(); got != "local-cli-tok-1" {
		t.Fatalf("expected saved local CLI token, got %q", got)
	}

	// 2. Remote challenge flow: start -> poll (pending) -> poll (approved) -> save token, plus denied path.
	var pollCount int
	var denyMode bool
	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/auth/cli-session/start":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"challenge_id":  "chg-1",
				"secret":        "sec-1",
				"authorize_url": "https://fleet.example.com/auth/cli-approve?challenge=chg-1",
				"expires_at":    time.Now().Add(time.Minute).UTC().Format(time.RFC3339),
			})
		case "/v1/auth/cli-session/poll":
			pollCount++
			if denyMode {
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "denied"})
				return
			}
			if pollCount == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "pending"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":     "approved",
				"token":      "remote-cli-tok-2",
				"device":     "laptop",
				"subject":    "dat@example.com",
				"expires_at": "2026-12-15T00:00:00Z",
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer remoteSrv.Close()

	out.Reset()
	if err := runRemoteAuthCLILogin(remoteSrv.URL, 20, true, cio, time.Millisecond); err != nil {
		t.Fatalf("remote runRemoteAuthCLILogin: %v", err)
	}
	if !strings.Contains(out.String(), "https://fleet.example.com/auth/cli-approve?challenge=chg-1") {
		t.Fatalf("expected authorize URL printed, got %q", out.String())
	}
	if got := auth.ReadCLISessionToken(); got != "remote-cli-tok-2" {
		t.Fatalf("expected saved remote CLI token, got %q", got)
	}

	denyMode = true
	if err := runRemoteAuthCLILogin(remoteSrv.URL, 20, true, cio, time.Millisecond); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("expected denied error from runRemoteAuthCLILogin, got %v", err)
	}
	if !isLoopbackAPIURL("http://127.0.0.1:7443") || !isLoopbackAPIURL("http://localhost:7443") || isLoopbackAPIURL("https://fleet.example.com") || isLoopbackAPIURL("http://10.213.0.1:7443") {
		t.Fatal("unexpected isLoopbackAPIURL classification")
	}
}
