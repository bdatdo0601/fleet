package server

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
	"github.com/bdatdo0601/fleet/internal/ws"
)

func TestRevokeUnifiedKillSwitchOrchestration(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	approveTestDevice(t, f, tmp, "office", "mac", "managed")
	approveTestDevice(t, f, tmp, "laptop", "mac", "admin")

	// Seed a watch owned by office so we verify revoke cancels it.
	if _, err := f.Agents.CreateWatch(agents.CreateWatchParams{
		WatcherSession: "office/s1",
		WatcherDevice:  "office",
		Target:         "laptop/s2",
		AllowPending:   true,
	}); err != nil {
		t.Fatalf("CreateWatch: %v", err)
	}

	// Connect laptop over /v1/node/ws to observe sync_nebula push.
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/node/ws"
	conn, err := ws.DialWSWithHeaders(t.Context(), wsURL, nil, map[string]string{
		"X-Fleet-Admin-Token": f.AdminToken,
	})
	if err != nil {
		t.Fatalf("ws.DialWS: %v", err)
	}
	defer func() { _ = conn.Close() }()
	helloBytes, _ := json.Marshal(agents.NodeFrame{
		Type:  "hello",
		Hello: &agents.NodeHello{ProtocolVersion: agents.ProtocolVersionV3, Device: "laptop", Version: "test"},
	})
	if err := conn.WriteText(helloBytes); err != nil {
		t.Fatalf("write hello: %v", err)
	}
	readCtx, readCancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer readCancel()
	if _, err := conn.ReadText(readCtx); err != nil {
		t.Fatalf("read welcome: %v", err)
	}

	// Subscribe to /v1/edge/events SSE stream.
	sseCtx := t.Context()
	sseReq, _ := http.NewRequestWithContext(sseCtx, http.MethodGet, srv.URL+"/v1/edge/events", nil)
	sseReq.Header.Set("X-Fleet-Admin-Token", f.AdminToken)
	sseResp, err := (&http.Client{}).Do(sseReq)
	if err != nil {
		t.Fatalf("GET /v1/edge/events: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()

	snapCh := make(chan tlsdns.DNSSnapshot, 4)
	go func() {
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			line := sc.Text()
			if strings.HasPrefix(line, "data:") {
				var snap tlsdns.DNSSnapshot
				if json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(line, "data:"))), &snap) == nil {
					snapCh <- snap
				}
			}
		}
	}()

	// Wait for initial snapshot containing office.
	select {
	case initSnap := <-snapCh:
		if _, ok := initSnap.ActiveDevices["10.213.0.2"]; !ok {
			t.Fatalf("expected office in initial ActiveDevices, got %+v", initSnap.ActiveDevices)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial edge SSE snapshot")
	}

	// Revoke office via POST /v1/revoke.
	if err := client.Call(srv.URL, http.MethodPost, "/v1/revoke", map[string]string{"name": "office"}, 5*time.Second, nil, nil); err != nil {
		t.Fatalf("POST /v1/revoke: %v", err)
	}

	// 1. Edge SSE receives immediate revocation snapshot without office.
	select {
	case nextSnap := <-snapCh:
		if nextSnap.RevocationEpoch == 0 {
			t.Fatalf("expected bumped revocation_epoch, got %+v", nextSnap)
		}
		if _, ok := nextSnap.ActiveDevices["10.213.0.2"]; ok {
			t.Fatalf("expected office removed from ActiveDevices after revoke")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for revocation SSE snapshot")
	}

	// 2. Lighthouse sync-now.req written.
	syncRaw, err := os.ReadFile(filepath.Join(f.Root, core.SyncNowReqFile))
	if err != nil {
		t.Fatalf("expected sync-now.req written on lighthouse: %v", err)
	}
	if !strings.Contains(string(syncRaw), "revoke:office") {
		t.Fatalf("unexpected sync-now.req content: %s", string(syncRaw))
	}

	// 3. Online peer WS receives sync_nebula frame.
	syncCtx, syncCancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer syncCancel()
	rawFrame, err := conn.ReadText(syncCtx)
	if err != nil {
		t.Fatalf("expected sync_nebula frame over WS: %v", err)
	}
	var frame agents.NodeFrame
	if err := json.Unmarshal(rawFrame, &frame); err != nil {
		t.Fatalf("unmarshal WS frame: %v", err)
	}
	if frame.Type != "sync_nebula" || frame.SyncNebula == nil || frame.SyncNebula.Reason != "revoke:office" {
		t.Fatalf("unexpected WS frame: %+v", frame)
	}

	// 4. Watches owned by office were canceled.
	watches, err := f.Agents.ListWatches("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(watches) != 0 {
		t.Fatalf("expected office's watches canceled on revoke, got %+v", watches)
	}

	// 5. device.revoked event was published.
	evs, err := f.Events.List(events.Filter{TypePrefix: "device.revoked", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Subject != "office" {
		t.Fatalf("expected device.revoked event for office, got %+v", evs)
	}
}
