package node

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
)

func TestProbeSocketLiveRequiresListeningSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "probe-uds-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	// 1. Regular file is not a live socket.
	regular := filepath.Join(dir, "not-a-sock")
	if err := os.WriteFile(regular, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ProbeSocketLive(regular) {
		t.Fatal("expected ProbeSocketLive=false for regular file")
	}

	// 2. Listening Unix socket returns true.
	sockPath := filepath.Join(dir, "live.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, aErr := ln.Accept()
			if aErr != nil {
				return
			}
			_ = c.Close()
		}
	}()
	if !ProbeSocketLive(sockPath) {
		_ = ln.Close()
		t.Fatal("expected ProbeSocketLive=true for listening Unix socket")
	}

	// 3. Closed socket returns false (even if path remains).
	_ = ln.Close()
	<-done
	if ProbeSocketLive(sockPath) {
		t.Fatal("expected ProbeSocketLive=false after listener closed")
	}
}

func TestFallbackLinksAndCapabilityErrorAttachment(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	d, err := New(Opts{
		Device:              "mac-1",
		APIURL:              "https://fleet.example.com",
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Claude Rex session has "Open in Rex" fallback link.
	rexTS := &trackedSession{
		harness:    "claude",
		backend:    agents.BackendRex,
		rawID:      "cl-1",
		rexSession: "claude-work",
		rexBlock:   "blk-7",
		state:      "waiting_permission",
		artifacts:  map[string]agents.ArtifactInfo{},
	}
	snap := d.toSnapshot(rexTS)
	if len(snap.FallbackLinks) == 0 || snap.FallbackLinks[0].Kind != "rex" || snap.FallbackLinks[0].Label != "Open in Rex" {
		t.Fatalf("expected rex fallback link on snapshot, got %+v", snap.FallbackLinks)
	}

	// Claude App session attaches "Open in Claude" fallback link to CapabilityError.
	appTS := &trackedSession{
		harness:   "claude",
		backend:   agents.BackendApp,
		rawID:     "cl-app-1",
		remoteURL: "https://claude.ai/code/session_abc",
		state:     "waiting_permission",
		artifacts: map[string]agents.ArtifactInfo{},
	}
	d.mu.Lock()
	d.sessions["cl-app-1"] = appTS
	d.mu.Unlock()
	_, capErr := d.deliverRespondPending(t.Context(), agents.NodeRespondPendingParams{
		SessionID: "mac-1:claude:cl-app-1",
		Harness:   "claude",
		Backend:   agents.BackendApp,
		FullRawID: "cl-app-1",
		Decision:  agents.DecisionApprove,
	})
	if capErr == nil || capErr.Code != agents.ErrCodeCapabilityUnsupported {
		t.Fatalf("expected capability_unsupported for claude:app, got %+v", capErr)
	}
	if len(capErr.FallbackLinks) == 0 || capErr.FallbackLinks[0].Kind != "app" || capErr.FallbackLinks[0].Label != "Open in Claude" {
		t.Fatalf("expected app fallback link on CapabilityError, got %+v", capErr.FallbackLinks)
	}
}

func TestWelcomePeerInboxAndAckFlow(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	d, err := New(Opts{
		Device:              "mac-1",
		APIURL:              "http://127.0.0.1:7443",
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
	})
	if err != nil {
		t.Fatal(err)
	}
	d.openOutbox()
	d.mu.Lock()
	d.out = nil
	d.mu.Unlock()

	d.applyWelcome(&agents.NodeWelcome{
		ConnEpoch: 7,
		PeerInbox: []agents.PeerInboxItem{
			{ID: "inbox-1", TargetSession: "mac-1:claude:abc", Kind: "watch", Body: "peer idle"},
			{ID: "inbox-1", TargetSession: "mac-1:claude:abc", Kind: "watch", Body: "peer idle"},
			{ID: "inbox-2", TargetSession: "mac-1:claude:abc", Kind: "watch", Body: "peer waiting"},
		},
	})
	d.mu.Lock()
	gotEpoch := d.connEpoch
	d.mu.Unlock()
	if gotEpoch != 7 {
		t.Fatalf("expected connEpoch=7 after welcome, got %d", gotEpoch)
	}

	drained := d.drainPeerInbox("mac-1:claude:abc", "abc")
	if len(drained) != 2 {
		t.Fatalf("expected 2 deduplicated inbox items drained, got %d (%+v)", len(drained), drained)
	}

	d.mu.Lock()
	var ackIDs []string
	for _, fr := range d.out {
		if fr.Type == "peer_inbox_ack" && fr.PeerInboxAck != nil {
			ackIDs = append(ackIDs, fr.PeerInboxAck.IDs...)
		}
	}
	d.mu.Unlock()
	if !slices.Equal(ackIDs, []string{"inbox-1", "inbox-2"}) {
		t.Fatalf("expected peer_inbox_ack for [inbox-1 inbox-2], got %v", ackIDs)
	}
}

func TestPendingCodexArchivePersistsAndReplaysOnHandshake(t *testing.T) {
	t.Setenv("FLEET_AGY_APP_DATA_DIR", t.TempDir())
	stateDir := t.TempDir()
	threadID := "11111111-2222-4333-8444-555555555555"

	// 1. Daemon 1 records a pending Codex archive (simulating offline codex app-server).
	d1, err := New(Opts{
		Device:              "mac-1",
		APIURL:              "http://127.0.0.1:7443",
		StateDir:            stateDir,
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
	})
	if err != nil {
		t.Fatal(err)
	}
	d1.recordPendingCodexArchives([]string{threadID})

	// 2. Daemon 2 restarts from stateDir, loads pending archive, and replays it on handshake.
	d2, err := New(Opts{
		Device:              "mac-1",
		APIURL:              "http://127.0.0.1:7443",
		StateDir:            stateDir,
		DisableCodexAppSrv:  true,
		DisableStreamTailer: true,
		ProbeProvidersFn:    agents.DefaultProviderProfiles,
	})
	if err != nil {
		t.Fatal(err)
	}
	d2.mu.Lock()
	loadedPending := d2.pendingCodexArchives[threadID]
	d2.mu.Unlock()
	if !loadedPending {
		t.Fatal("expected pendingCodexArchives restored from sessions.json")
	}

	mt := newMockCodexTransport()
	client := newCodexAppServerClient(d2, "")
	client.dialFn = func(context.Context) (codexTransport, error) { return mt, nil }
	d2.codexAS = client

	archivedCh := make(chan string, 1)
	go func() {
		for raw := range mt.outCh {
			var req codexRPCMsg
			if json.Unmarshal(raw, &req) != nil {
				continue
			}
			idRaw, _ := json.Marshal(req.ID)
			switch req.Method {
			case "initialize":
				mt.inCh <- []byte(`{"id":` + string(idRaw) + `,"result":{"userAgent":"codex-test"}}`)
			case "thread/loaded/list":
				mt.inCh <- []byte(`{"id":` + string(idRaw) + `,"result":{"data":[]}}`)
			case "thread/archive":
				var p struct {
					ThreadID string `json:"threadId"`
				}
				_ = json.Unmarshal(req.Params, &p)
				mt.inCh <- []byte(`{"id":` + string(idRaw) + `,"result":{}}`)
				archivedCh <- p.ThreadID
			}
		}
	}()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.runOnce(ctx) }()

	select {
	case got := <-archivedCh:
		if got != threadID {
			t.Fatalf("expected replayed thread/archive for %s, got %s", threadID, got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for replayed thread/archive on handshake")
	}

	// Verify pendingCodexArchives cleared after successful replay.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		d2.mu.Lock()
		still := d2.pendingCodexArchives[threadID]
		d2.mu.Unlock()
		if !still {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	d2.mu.Lock()
	still := d2.pendingCodexArchives[threadID]
	d2.mu.Unlock()
	if still {
		t.Fatal("expected pendingCodexArchives cleared after successful replay")
	}
	_ = mt.Close()
	<-done
}
