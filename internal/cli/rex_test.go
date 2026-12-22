package cli

import (
	"context"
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
