package client

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCallContextErrorParsingAndSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/json-err":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"missing field"}`))
		case "/plain-err":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte("upstream down"))
		case "/ok":
			_, _ = w.Write([]byte(`{"ok":true,"n":42}`))
		}
	}))
	defer srv.Close()

	err := CallContext(t.Context(), srv.URL, http.MethodGet, "/json-err", nil, 2*time.Second, nil, nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest || apiErr.Error() != "missing field (HTTP 400)" {
		t.Fatalf("unexpected JSON APIError: %+v (err=%v)", apiErr, err)
	}

	err = CallContext(t.Context(), srv.URL, http.MethodGet, "/plain-err", nil, 2*time.Second, nil, nil)
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadGateway || !strings.Contains(apiErr.Error(), "HTTP 502") {
		t.Fatalf("unexpected plain APIError: %+v (err=%v)", apiErr, err)
	}

	var out struct {
		OK bool `json:"ok"`
		N  int  `json:"n"`
	}
	if err := CallContext(t.Context(), srv.URL, http.MethodGet, "/ok", nil, 2*time.Second, nil, &out); err != nil {
		t.Fatalf("unexpected error on /ok: %v", err)
	}
	if !out.OK || out.N != 42 {
		t.Fatalf("unexpected decoded response: %+v", out)
	}
}

func TestCallContextBodyLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk := make([]byte, 1024*1024)
		for range 17 {
			_, _ = w.Write(chunk)
		}
	}))
	defer srv.Close()

	err := CallContext(t.Context(), srv.URL, http.MethodGet, "/huge", nil, 5*time.Second, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected response size limit error, got %v", err)
	}
}

func TestDownloadContextSHA256MismatchCleanupAndAtomicSuccess(t *testing.T) {
	dir := t.TempDir()
	dstPath := filepath.Join(dir, "fleet-bin")
	if err := os.WriteFile(dstPath, []byte("existing-good-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	goodPayload := []byte("new-release-binary-bytes")
	goodSum := sha256.Sum256(goodPayload)
	goodHex := hex.EncodeToString(goodSum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bad-sha":
			w.Header().Set("X-Fleet-SHA256", strings.Repeat("0", 64))
			_, _ = w.Write([]byte("corrupted-bytes"))
		case "/not-found":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"missing artifact"}`))
		case "/good":
			w.Header().Set("X-Fleet-SHA256", goodHex)
			_, _ = w.Write(goodPayload)
		}
	}))
	defer srv.Close()

	// SHA-256 mismatch must leave existing file intact and clean up temp file.
	_, _, err := DownloadContext(t.Context(), srv.URL, "/bad-sha", dstPath, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected SHA-256 mismatch error, got %v", err)
	}
	gotExisting, err := os.ReadFile(dstPath)
	if err != nil || string(gotExisting) != "existing-good-binary" {
		t.Fatalf("existing dstPath was clobbered: %q err=%v", gotExisting, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "fleet-bin" {
		t.Fatalf("expected no leftover temp files, got %+v err=%v", entries, err)
	}

	// HTTP 404 leaves existing file intact and no temp files.
	if _, _, err := DownloadContext(t.Context(), srv.URL, "/not-found", dstPath, 5*time.Second); err == nil {
		t.Fatal("expected 404 error")
	}

	// Good download atomically replaces dstPath and leaves no temp files.
	sha, n, err := DownloadContext(t.Context(), srv.URL, "/good", dstPath, 5*time.Second)
	if err != nil || sha != goodHex || n != int64(len(goodPayload)) {
		t.Fatalf("DownloadContext good failed: sha=%q n=%d err=%v", sha, n, err)
	}
	gotNew, err := os.ReadFile(dstPath)
	if err != nil || string(gotNew) != string(goodPayload) {
		t.Fatalf("unexpected downloaded content: %q err=%v", gotNew, err)
	}
	entries, err = os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "fleet-bin" {
		t.Fatalf("expected only fleet-bin after atomic rename, got %+v err=%v", entries, err)
	}
}

func TestPQClientTLSConfigEnforcesPQAndTLS13(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	srv.TLS = &tls.Config{
		MinVersion: tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{
			tls.X25519,
		},
	}
	srv.StartTLS()
	defer srv.Close()

	// Classical-only server must be rejected by PQClientTLSConfig.
	pqCfg := PQClientTLSConfig("")
	pqCfg.RootCAs = srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	cl := &http.Client{Transport: &http.Transport{TLSClientConfig: pqCfg}}
	if resp, err := cl.Get(srv.URL); err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected PQClientTLSConfig to reject classical-only TLS 1.3 server")
	}

	// TLS 1.2 server must also be rejected.
	srv12 := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	srv12.TLS = &tls.Config{MaxVersion: tls.VersionTLS12}
	srv12.StartTLS()
	defer srv12.Close()

	pqCfg12 := PQClientTLSConfig("")
	pqCfg12.RootCAs = srv12.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	cl12 := &http.Client{Transport: &http.Transport{TLSClientConfig: pqCfg12}}
	if resp, err := cl12.Get(srv12.URL); err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected PQClientTLSConfig to reject TLS 1.2 server")
	}

	// PQ TLS 1.3 server must succeed and negotiate X25519MLKEM768.
	srvPQ := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || r.TLS.Version != tls.VersionTLS13 || r.TLS.CurveID != tls.X25519MLKEM768 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	srvPQ.TLS = &tls.Config{
		MinVersion:       tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{tls.X25519MLKEM768},
	}
	srvPQ.StartTLS()
	defer srvPQ.Close()

	pqCfgOK := PQClientTLSConfig("")
	pqCfgOK.RootCAs = srvPQ.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	clOK := &http.Client{Transport: &http.Transport{TLSClientConfig: pqCfgOK}}
	resp, err := clOK.Get(srvPQ.URL)
	if err != nil {
		t.Fatalf("expected PQ TLS 1.3 handshake to succeed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected HTTP 200 with X25519MLKEM768, got %d", resp.StatusCode)
	}
}

func TestRedirectStripsAdminTokenAndURLHostValidation(t *testing.T) {
	t.Setenv("FLEET_ADMIN_TOKEN", "secret-admin-tok")

	crossTok := make(chan string, 1)
	sameTok := make(chan string, 1)

	evilTarget := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		crossTok <- r.Header.Get("X-Fleet-Admin-Token")
	}))
	defer evilTarget.Close()

	localSrc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redir-cross":
			http.Redirect(w, r, evilTarget.URL+"/steal", http.StatusFound)
		case "/redir-same":
			http.Redirect(w, r, "/landed", http.StatusFound)
		case "/landed":
			sameTok <- r.Header.Get("X-Fleet-Admin-Token")
		}
	}))
	defer localSrc.Close()

	if err := Call(localSrc.URL, http.MethodGet, "/redir-cross", nil, 5*time.Second, nil, nil); err != nil {
		t.Fatalf("Call cross-host redirect failed: %v", err)
	}
	if got := <-crossTok; got != "" {
		t.Fatalf("expected X-Fleet-Admin-Token stripped on cross-host redirect, got %q", got)
	}

	if err := Call(localSrc.URL, http.MethodGet, "/redir-same", nil, 5*time.Second, nil, nil); err != nil {
		t.Fatalf("Call same-host redirect failed: %v", err)
	}
	if got := <-sameTok; got != "secret-admin-tok" {
		t.Fatalf("expected X-Fleet-Admin-Token preserved on same-host redirect, got %q", got)
	}

	for _, badAPI := range []string{"", "/relative/only", "ftp://127.0.0.1:8080"} {
		if err := Call(badAPI, http.MethodGet, "/v1/overview", nil, time.Second, nil, nil); err == nil {
			t.Fatalf("expected Call to reject invalid api URL %q", badAPI)
		}
		if _, _, err := Download(badAPI, "/v1/binary", filepath.Join(t.TempDir(), "out"), time.Second); err == nil {
			t.Fatalf("expected Download to reject invalid api URL %q", badAPI)
		}
	}
}

func TestLocalEdgeHeadersAndCallOverride(t *testing.T) {
	// 1. Env var applies to plaintext loopback http/ws only.
	t.Setenv("FLEET_EDGE_TOKEN", "env-edge-tok")
	for _, u := range []string{"http://127.0.0.1:7443", "http://localhost:7443", "ws://127.0.0.1:7443/v1/node/ws"} {
		hdrs := LocalEdgeHeaders(u)
		if hdrs["X-Fleet-Edge-Token"] != "env-edge-tok" || hdrs["X-Fleet-Client-IP"] != "127.0.0.1" {
			t.Fatalf("LocalEdgeHeaders(%q) = %+v, want env edge headers", u, hdrs)
		}
	}
	for _, u := range []string{"https://127.0.0.1:443", "wss://127.0.0.1:443/v1/node/ws", "http://10.213.0.1:7443", "https://fleet.example.test"} {
		if hdrs := LocalEdgeHeaders(u); len(hdrs) != 0 {
			t.Fatalf("LocalEdgeHeaders(%q) = %+v, want empty", u, hdrs)
		}
	}

	// 2. Call attaches env edge headers and allows caller headers to override them.
	type seenHeaders struct {
		edgeTok  string
		clientIP string
	}
	seen := make(chan seenHeaders, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		seen <- seenHeaders{
			edgeTok:  r.Header.Get("X-Fleet-Edge-Token"),
			clientIP: r.Header.Get("X-Fleet-Client-IP"),
		}
	}))
	defer srv.Close()

	if err := Call(srv.URL, http.MethodGet, "/auto", nil, 2*time.Second, nil, nil); err != nil {
		t.Fatalf("Call /auto failed: %v", err)
	}
	if got := <-seen; got.edgeTok != "env-edge-tok" || got.clientIP != "127.0.0.1" {
		t.Fatalf("unexpected auto edge headers: %+v", got)
	}

	if err := Call(srv.URL, http.MethodGet, "/override", nil, 2*time.Second, map[string]string{
		"X-Fleet-Edge-Token": "caller-tok",
		"X-Fleet-Client-IP":  "10.213.0.2",
	}, nil); err != nil {
		t.Fatalf("Call /override failed: %v", err)
	}
	if got := <-seen; got.edgeTok != "caller-tok" || got.clientIP != "10.213.0.2" {
		t.Fatalf("unexpected override edge headers: %+v", got)
	}

	// 3. Disk edge.token only applies when apiURL port matches fleet.json's loopback API port.
	t.Setenv("FLEET_EDGE_TOKEN", "")
	nebDir := t.TempDir()
	stateDir := t.TempDir()
	t.Setenv("FLEET_NEBULA_ETC", nebDir)
	if err := os.WriteFile(filepath.Join(stateDir, "edge.token"), []byte("disk-edge-tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	nodeJSON := `{"name":"mini","api":"http://127.0.0.1:17443","state_dir":"` + stateDir + `"}`
	if err := os.WriteFile(filepath.Join(nebDir, "fleet.json"), []byte(nodeJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if hdrs := LocalEdgeHeaders("http://127.0.0.1:17443/v1/providers"); hdrs["X-Fleet-Edge-Token"] != "disk-edge-tok" {
		t.Fatalf("expected disk-edge-tok for matching loopback port, got %+v", hdrs)
	}
	if hdrs := LocalEdgeHeaders("http://127.0.0.1:19999/v1/providers"); len(hdrs) != 0 {
		t.Fatalf("expected empty headers for non-matching loopback port, got %+v", hdrs)
	}
}
