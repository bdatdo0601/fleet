package node

import (
	"context"
	"errors"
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
)

func TestRexLocalProxyManagerRegisterProxyPeerCheckAndRevoke(t *testing.T) {
	var gotAuth, gotOrigin string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotOrigin = r.Header.Get("Origin")
		if r.URL.Path == "/stream" {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				_, _ = io.WriteString(w, "open\n")
				fl.Flush()
			}
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer up.Close()

	baseDir, err := os.MkdirTemp("/tmp", "fleet-rex-np-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(baseDir) }()

	// Refuse to overwrite non-socket file.
	badFile := filepath.Join(baseDir, "bad.sock")
	if err := os.WriteFile(badFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := NewRexLocalProxyManager(baseDir, io.Discard)
	var allowPeer atomic.Bool
	allowPeer.Store(true)
	mgr.verifyPeer = func(net.Conn) error {
		if !allowPeer.Load() {
			return errors.New("peer denied")
		}
		return nil
	}
	defer mgr.CloseAll()

	exp := time.Now().UTC().Add(10 * time.Minute).Format(time.RFC3339)
	if _, err := mgr.Register(RexLocalProxyRegisterReq{
		TargetDevice: "bad",
		LeaseID:      "l-bad",
		RexURL:       up.URL,
		Token:        "secret-1",
		ExpiresAt:    exp,
	}); err == nil || !strings.Contains(err.Error(), "non-socket") {
		t.Fatalf("expected non-socket refusal, got %v", err)
	}

	info, err := mgr.Register(RexLocalProxyRegisterReq{
		TargetDevice: "mbp",
		LeaseID:      "lease-1",
		RexURL:       up.URL,
		Token:        "secret-tok",
		ExpiresAt:    exp,
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	wantSock := filepath.Join(baseDir, "mbp.sock")
	if info.SocketPath != wantSock {
		t.Fatalf("expected stable socket %s, got %s", wantSock, info.SocketPath)
	}
	fi, err := os.Stat(wantSock)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected socket mode 0600, got %04o", fi.Mode().Perm())
	}

	// List must never expose bearer token.
	listed := mgr.List()
	if len(listed) != 1 || listed[0].LeaseID != "lease-1" {
		t.Fatalf("unexpected List(): %+v", listed)
	}

	httpClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", wantSock)
			},
		},
	}
	req, _ := http.NewRequest(http.MethodGet, "http://rex/api/whoami", nil)
	req.Header.Set("Origin", "https://evil.example")
	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("proxy request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || gotAuth != "Bearer secret-tok" || gotOrigin != "" {
		t.Fatalf("unexpected upstream headers: status=%d auth=%q origin=%q", resp.StatusCode, gotAuth, gotOrigin)
	}

	// Peer check rejects unauthorized processes.
	allowPeer.Store(false)
	reqDeny, _ := http.NewRequest(http.MethodGet, "http://rex/api/whoami", nil)
	if r2, err := httpClient.Do(reqDeny); err == nil {
		_ = r2.Body.Close()
		t.Fatal("expected denied peer to fail")
	}

	// Open a streaming request, then revoke by lease ID and confirm immediate disconnect + socket removal.
	allowPeer.Store(true)
	streamResp, err := httpClient.Get("http://rex/stream")
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	defer func() { _ = streamResp.Body.Close() }()
	readDone := make(chan error, 1)
	go func() {
		_, rErr := io.ReadAll(streamResp.Body)
		readDone <- rErr
	}()

	time.Sleep(50 * time.Millisecond)
	if n := mgr.CloseByLeaseID("lease-1"); n != 1 {
		t.Fatalf("expected CloseByLeaseID=1, got %d", n)
	}
	select {
	case <-readDone:
	case <-time.After(2 * time.Second):
		t.Fatal("expected streaming connection to drop immediately on CloseByLeaseID")
	}
	if _, err := os.Stat(wantSock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected socket removed after close, stat err=%v", err)
	}
}

func TestRexLocalProxyManagerShutdownRestoreAndRevokeErasesStore(t *testing.T) {
	var gotAuth string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer up.Close()

	baseDir, err := os.MkdirTemp("/tmp", "fleet-rex-persist-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(baseDir) }()

	allowAll := func(net.Conn) error { return nil }
	mgr1 := NewRexLocalProxyManager(baseDir, io.Discard)
	mgr1.verifyPeer = allowAll

	expFuture := time.Now().UTC().Add(15 * time.Minute).Format(time.RFC3339)
	expPast := time.Now().UTC().Add(-2 * time.Minute).Format(time.RFC3339)

	if _, err := mgr1.Register(RexLocalProxyRegisterReq{
		TargetDevice: "mini",
		LeaseID:      "lease-mini",
		RexURL:       up.URL,
		Token:        "tok-mini",
		ExpiresAt:    expFuture,
	}); err != nil {
		t.Fatalf("Register mini: %v", err)
	}
	if _, err := mgr1.Register(RexLocalProxyRegisterReq{
		TargetDevice: "mbpppf2",
		LeaseID:      "lease-mbp",
		RexURL:       up.URL,
		Token:        "tok-mbp",
		ExpiresAt:    expFuture,
	}); err != nil {
		t.Fatalf("Register mbpppf2: %v", err)
	}

	// Verify file permissions are strictly 0600.
	storePath := filepath.Join(baseDir, "proxies.json")
	fi, err := os.Stat(storePath)
	if err != nil {
		t.Fatalf("stat store: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("expected store mode 0600, got %04o", fi.Mode().Perm())
	}

	// Graceful daemon restart: Shutdown removes sockets but preserves persisted entries.
	if n := mgr1.Shutdown(); n != 2 {
		t.Fatalf("expected Shutdown=2, got %d", n)
	}
	miniSock := filepath.Join(baseDir, "mini.sock")
	if _, err := os.Stat(miniSock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected mini.sock removed after Shutdown, err=%v", err)
	}

	// Inject an expired entry into store and confirm Restore prunes it while restoring active ones.
	loaded, err := mgr1.store.Load()
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	loaded = append(loaded, persistedRexProxy{
		TargetDevice: "stale",
		LeaseID:      "lease-stale",
		RexURL:       up.URL,
		Token:        "tok-stale",
		ExpiresAt:    expPast,
	})
	if err := mgr1.store.Save(loaded); err != nil {
		t.Fatalf("store.Save: %v", err)
	}

	mgr2 := NewRexLocalProxyManager(baseDir, io.Discard)
	mgr2.verifyPeer = allowAll
	defer mgr2.CloseAll()

	if n := mgr2.Restore(); n != 2 {
		t.Fatalf("expected Restore=2, got %d", n)
	}
	afterPrune, err := mgr2.store.Load()
	if err != nil || len(afterPrune) != 2 {
		t.Fatalf("expected expired entry pruned to 2 entries, got %d err=%v", len(afterPrune), err)
	}

	httpClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", miniSock)
			},
		},
	}
	resp, err := httpClient.Get("http://rex/api/whoami")
	if err != nil {
		t.Fatalf("restored proxy GET: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || gotAuth != "Bearer tok-mini" {
		t.Fatalf("unexpected restored proxy result: status=%d auth=%q", resp.StatusCode, gotAuth)
	}

	// CloseByLeaseID must remove only mini from the store.
	if n := mgr2.CloseByLeaseID("lease-mini"); n != 1 {
		t.Fatalf("expected CloseByLeaseID=1, got %d", n)
	}
	afterLeaseClose, err := mgr2.store.Load()
	if err != nil || len(afterLeaseClose) != 1 || afterLeaseClose[0].TargetDevice != "mbpppf2" {
		t.Fatalf("expected only mbpppf2 left in store, got %+v err=%v", afterLeaseClose, err)
	}

	// CloseTarget must remove mbpppf2 and clear the file completely.
	if n := mgr2.CloseTarget("mbpppf2"); n != 1 {
		t.Fatalf("expected CloseTarget=1, got %d", n)
	}
	if _, err := os.Stat(storePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected store file deleted after last target closed, err=%v", err)
	}

	// CloseAll must also erase persisted entries.
	if _, err := mgr2.Register(RexLocalProxyRegisterReq{
		TargetDevice: "mini",
		LeaseID:      "lease-mini-2",
		RexURL:       up.URL,
		Token:        "tok-mini-2",
		ExpiresAt:    expFuture,
	}); err != nil {
		t.Fatalf("re-register mini: %v", err)
	}
	if n := mgr2.CloseAll(); n != 1 {
		t.Fatalf("expected CloseAll=1, got %d", n)
	}
	mgr3 := NewRexLocalProxyManager(baseDir, io.Discard)
	mgr3.verifyPeer = allowAll
	defer mgr3.CloseAll()
	if n := mgr3.Restore(); n != 0 {
		t.Fatalf("expected Restore=0 after CloseAll, got %d", n)
	}
}
