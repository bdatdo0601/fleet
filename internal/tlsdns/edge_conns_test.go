package tlsdns

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

func TestEdgeRevocationBlocksMeshOnlyPluginAndCancelsActiveStream(t *testing.T) {
	stateDir := t.TempDir()
	if _, err := EnsureEdgeToken(stateDir); err != nil {
		t.Fatal(err)
	}
	streamStarted := make(chan struct{})
	streamCanceled := make(chan struct{})
	pluginUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stream" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: hello\n\n"))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			close(streamStarted)
			<-r.Context().Done()
			close(streamCanceled)
			return
		}
		_, _ = w.Write([]byte("mesh-ok"))
	}))
	defer pluginUpstream.Close()

	srcDir := filepath.Join(t.TempDir(), "big-boi")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `{"name":"big-boi","version":"2.0.0","service":{"upstream":"` + pluginUpstream.URL + `"},"edge":{"subdomain":"bigboi","exposure":"mesh_only"}}`
	if err := os.WriteFile(filepath.Join(srcDir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(stateDir, srcDir); err != nil {
		t.Fatal(err)
	}

	fleetUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("fleet-ok"))
	}))
	defer fleetUpstream.Close()

	var mu sync.Mutex
	snap := DNSSnapshot{
		Domain:          "fleet.example.com",
		Enabled:         true,
		LighthouseIP:    "10.213.0.1",
		RevocationEpoch: 1,
		ActiveDevices: map[string]EdgeDeviceInfo{
			"10.213.0.4": {Name: "office", IP: "10.213.0.4", Group: "managed", Profile: "work"},
		},
	}
	tracker := newEdgeConnTracker()
	proxyHandler, err := newHTTPSProxyWithTracker(fleetUpstream.URL, stateDir, tracker, nil, func(context.Context) (DNSSnapshot, error) {
		mu.Lock()
		defer mu.Unlock()
		return snap, nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Active managed device reaches mesh_only plugin.
	req := httptest.NewRequest(http.MethodGet, "https://bigboi.fleet.example.com/api/ping", nil)
	req.Host = "bigboi.fleet.example.com"
	req.RemoteAddr = "10.213.0.4:51234"
	rec := httptest.NewRecorder()
	proxyHandler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "mesh-ok" {
		t.Fatalf("expected 200 for active managed peer on mesh_only plugin, got %d %q", rec.Code, rec.Body.String())
	}

	// 2. Open long-lived SSE stream through edge proxy.
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		sReq := httptest.NewRequest(http.MethodGet, "https://bigboi.fleet.example.com/stream", nil)
		sReq.Host = "bigboi.fleet.example.com"
		sReq.RemoteAddr = "10.213.0.4:51235"
		sRec := httptest.NewRecorder()
		proxyHandler.ServeHTTP(sRec, sReq)
	}()

	select {
	case <-streamStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for proxied stream to start")
	}

	// 3. Revoke device in snapshot and apply immediately via tracker.
	mu.Lock()
	snap = DNSSnapshot{
		Domain:          "fleet.example.com",
		Enabled:         true,
		LighthouseIP:    "10.213.0.1",
		RevocationEpoch: 2,
		ActiveDevices: map[string]EdgeDeviceInfo{
			"10.213.0.1": {Name: "lighthouse", IP: "10.213.0.1", Group: "lighthouse", Profile: "personal"},
		},
	}
	nextSnap := snap
	mu.Unlock()
	tracker.ApplySnapshot(nextSnap)

	select {
	case <-streamCanceled:
	case <-time.After(3 * time.Second):
		t.Fatal("expected active stream to cancel immediately after revocation")
	}
	<-streamDone

	// 4. Subsequent request from revoked IP to mesh_only plugin is rejected with 403.
	req2 := httptest.NewRequest(http.MethodGet, "https://bigboi.fleet.example.com/api/ping", nil)
	req2.Host = "bigboi.fleet.example.com"
	req2.RemoteAddr = "10.213.0.4:51236"
	rec2 := httptest.NewRecorder()
	proxyHandler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for revoked peer on mesh_only plugin, got %d", rec2.Code)
	}
}

func TestCachedRecordProviderEdgeEventsSSEUpdatesImmediately(t *testing.T) {
	stateDir := t.TempDir()
	edgeTok, err := EnsureEdgeToken(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.AdminTokenPath(stateDir), []byte("admin-tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	pushCh := make(chan DNSSnapshot, 2)
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(HeaderEdgeToken) != edgeTok || r.Header.Get("X-Fleet-Admin-Token") != "admin-tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/v1/edge/events" {
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			for {
				select {
				case <-done:
					return
				case <-r.Context().Done():
					return
				case s := <-pushCh:
					b, _ := json.Marshal(s)
					_, _ = w.Write([]byte("event: edge_state\ndata: " + string(b) + "\n\n"))
					if fl != nil {
						fl.Flush()
					}
				}
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(srv.CloseClientConnections)
	t.Cleanup(func() { close(done) })

	gotCh := make(chan DNSSnapshot, 2)
	recProv, getFn := newCachedRecordProviderWithEvents(srv.URL, stateDir, nil, func(s DNSSnapshot) {
		gotCh <- s
	})

	ctx := t.Context()
	go recProv.StartEdgeEventsLoop(ctx)

	pushCh <- DNSSnapshot{
		Domain:          "fleet.example.com",
		Enabled:         true,
		RevocationEpoch: 5,
		ActiveDevices: map[string]EdgeDeviceInfo{
			"10.213.0.1": {Name: "lighthouse", IP: "10.213.0.1", Group: "lighthouse"},
		},
	}

	select {
	case got := <-gotCh:
		if got.RevocationEpoch != 5 || len(got.ActiveDevices) != 1 {
			t.Fatalf("unexpected SSE snapshot: %+v", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SSE edge_state update")
	}

	cached, err := getFn(context.Background())
	if err != nil || cached.RevocationEpoch != 5 {
		t.Fatalf("expected cached epoch 5, got %+v err=%v", cached, err)
	}
}
