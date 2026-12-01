package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/node"
)

func TestSessionArtifactsAndTranscriptOverNodeWS(t *testing.T) {
	f, srv, tmp := setupTestServer(t)
	_, laptopDev := approveTestDevice(t, f, tmp, "laptop", "mac", "admin")

	t.Setenv("FLEET_AGY_APP_DATA_DIR", tmp)
	remoteDir := filepath.Join(tmp, "brain", "remote-tr-2")
	if err := os.MkdirAll(remoteDir, 0o755); err != nil {
		t.Fatal(err)
	}
	remoteLog := filepath.Join(remoteDir, "remote-agy.jsonl")
	bigRemoteBody := "REMOTE_START " + strings.Repeat("R", 100_000) + " REMOTE_END"
	if err := os.WriteFile(remoteLog, []byte(
		`{"type":"USER_INPUT","content":"<USER_REQUEST>\nscan repos\n</USER_REQUEST>"}`+"\n"+
			`{"type":"PLANNER_RESPONSE","content":"`+bigRemoteBody+`"}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := f.Agents.ApplyNodeEvent("laptop", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness:        "antigravity",
			Backend:        agents.BackendApp,
			RawID:          "remote-tr-2",
			CWD:            tmp,
			State:          "idle",
			TranscriptPath: remoteLog,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Offline node fails fast with 503 device_offline.
	err := client.Call(srv.URL, http.MethodGet, "/v1/sessions/"+urlPath("laptop:antigravity:remote-tr-2")+"/artifacts/read?kind=transcript&final_only=true", nil, 5*time.Second, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "device_offline") {
		t.Fatalf("expected device_offline error when node is offline, got %v", err)
	}

	// Connect real node.Daemon over /v1/node/ws acting as laptop.
	baseHandler := NewHandler(f, true)
	laptopSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r2 := r.Clone(r.Context())
		r2.RemoteAddr = laptopDev.IP + ":55555"
		baseHandler.ServeHTTP(w, r2)
	}))
	defer laptopSrv.Close()

	sockPath := filepath.Join(os.TempDir(), "srv-tr-node.sock")
	t.Cleanup(func() { _ = os.Remove(sockPath) })
	d, err := node.New(node.Opts{
		Device:            "laptop",
		APIURL:            laptopSrv.URL,
		SocketPath:        sockPath,
		ReconcileInterval: time.Hour,
		ProbeProvidersFn:  agents.DefaultProviderProfiles,
	})
	if err != nil {
		t.Fatal(err)
	}
	nCtx, nCancel := context.WithCancel(t.Context())
	defer nCancel()
	go func() { _ = d.Run(nCtx) }()

	deadline := time.Now().Add(3 * time.Second)
	for !f.Broker.IsOnline("laptop") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !f.Broker.IsOnline("laptop") {
		t.Fatal("laptop node did not connect to broker")
	}

	var res agents.NodeReadArtifactResult
	if err := client.Call(srv.URL, http.MethodGet, "/v1/sessions/"+urlPath("laptop:antigravity:remote-tr-2")+"/artifacts/read?kind=transcript&final_only=true&max_chars=200000", nil, 10*time.Second, nil, &res); err != nil {
		t.Fatalf("remote transcript read failed: %v", err)
	}
	if !strings.Contains(res.Content, bigRemoteBody) {
		t.Fatalf("expected full 100KB remote transcript, got len=%d", len(res.Content))
	}
}

func urlPath(s string) string {
	return strings.ReplaceAll(s, ":", "%3A")
}
