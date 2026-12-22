package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/ws"
)

func TestVNCCLIConnectAutoLoginListLockAndFirewall(t *testing.T) {
	tmp := t.TempDir()
	etcDir := filepath.Join(tmp, "etc")
	if err := os.MkdirAll(etcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_NEBULA_ETC", etcDir)
	t.Setenv("XDG_STATE_HOME", filepath.Join(tmp, "state"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmp, "config"))

	var loginCalled atomic.Bool
	var revokedAll atomic.Bool
	var deletedID atomic.Value
	deletedID.Store("")
	var createdCount atomic.Int32

	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/vnc/leases", func(w http.ResponseWriter, r *http.Request) {
		if createdCount.Add(1) == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "expired"})
			return
		}
		if r.Header.Get(auth.HeaderCLISession) != "cli-tok-vnc" {
			http.Error(w, "missing cli session", http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(vncCreateLeaseResp{
			Lease: registry.RexLease{
				ID:           "vnc-lease-1",
				Service:      "vnc",
				TargetDevice: "mbpppf2",
				CallerDevice: "laptop",
				AuthMode:     "bearer_token",
				TrustScore:   95,
				TrustTier:    "trusted_workday",
				ExpiresAt:    time.Now().UTC().Add(30 * time.Minute).Format(time.RFC3339),
			},
			Token:  "secret-vnc-tok",
			WSPath: "/v1/vnc/ws?lease_id=vnc-lease-1",
		})
	})
	mux.HandleFunc("GET /v1/vnc/ws", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-vnc-tok" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		bc, err := ws.UpgradeBinary(w, r, "")
		if err != nil {
			return
		}
		defer func() { _ = bc.Close() }()
		_, _ = io.WriteString(bc, "RFB 003.008\n")
		_, _ = io.Copy(bc, bc)
	})
	mux.HandleFunc("GET /v1/vnc/leases", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"online_agents": []string{"mbpppf2"},
			"leases": []registry.RexLease{
				{ID: "vnc-lease-1", Service: "vnc", TargetDevice: "mbpppf2", CallerDevice: "laptop", AuthMode: "bearer_token", TrustScore: 95, ExpiresAt: "2027-01-01T00:00:00Z"},
			},
		})
	})
	mux.HandleFunc("DELETE /v1/vnc/leases/{id}", func(w http.ResponseWriter, r *http.Request) {
		deletedID.Store(r.PathValue("id"))
		_ = json.NewEncoder(w).Encode(map[string]bool{"revoked": true})
	})
	mux.HandleFunc("POST /v1/rex/leases/revoke-all", func(w http.ResponseWriter, _ *http.Request) {
		revokedAll.Store(true)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "revoked": 1})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	nodeBytes, _ := json.Marshal(client.NodeConfig{Name: "laptop", API: srv.URL})
	if err := os.WriteFile(filepath.Join(etcDir, "fleet.json"), nodeBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	origLogin := rexAutoLoginFn
	origOpen := openVNCAppFn
	t.Cleanup(func() {
		rexAutoLoginFn = origLogin
		openVNCAppFn = origOpen
	})
	rexAutoLoginFn = func(_ *IO) error {
		loginCalled.Store(true)
		return auth.SaveCLISessionToken("cli-tok-vnc")
	}

	vncURLCh := make(chan string, 1)
	openVNCAppFn = func(u string) {
		vncURLCh <- u
	}

	done := make(chan int, 1)
	var out, errBuf bytes.Buffer
	go func() {
		done <- Run([]string{"vnc", "connect", "mbpppf2", "--ttl", "30"}, &IO{
			Stdin:  strings.NewReader(""),
			Stdout: &out,
			Stderr: &errBuf,
		})
	}()

	var vncURL string
	select {
	case vncURL = <-vncURLCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for Screen Sharing URL; err=%s", errBuf.String())
	}
	if !loginCalled.Load() {
		t.Fatal("expected auto cli-login on initial 401")
	}
	addr := strings.TrimPrefix(vncURL, "vnc://")
	c, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		t.Fatalf("dial local VNC proxy %s: %v", addr, err)
	}
	banner := make([]byte, len("RFB 003.008\n"))
	if _, err := io.ReadFull(c, banner); err != nil {
		t.Fatalf("read banner: %v", err)
	}
	if string(banner) != "RFB 003.008\n" {
		t.Fatalf("unexpected banner %q", banner)
	}
	_ = c.Close()

	// ls, lock, lockdown, harden-firewall --dry-run.
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"vnc", "ls"}, "mbpppf2"},
		{[]string{"vnc", "lock", "mbpppf2"}, "Locked 1 VNC lease"},
		{[]string{"vnc", "lockdown"}, "Locked all Rex leases"},
		{[]string{"vnc", "harden-firewall", "--dry-run"}, "block drop in quick on ! lo0 proto tcp to any port 5900"},
	} {
		var o, e bytes.Buffer
		rc := Run(tc.args, &IO{Stdin: strings.NewReader(""), Stdout: &o, Stderr: &e})
		if rc != 0 || !strings.Contains(o.String(), tc.want) {
			t.Fatalf("%v rc=%d out=%q err=%q (want %q)", tc.args, rc, o.String(), e.String(), tc.want)
		}
	}
	if !revokedAll.Load() || deletedID.Load() != "vnc-lease-1" {
		t.Fatalf("expected revoke-all and delete vnc-lease-1, got revokedAll=%v deleted=%v", revokedAll.Load(), deletedID.Load())
	}
}
