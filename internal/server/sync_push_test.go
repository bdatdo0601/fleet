package server

import (
	"context"
	"crypto/ed25519"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/release"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
	"github.com/bdatdo0601/fleet/internal/ws"
)

func connectTestNodeWS(t *testing.T, f *core.Fleet, wsURL, adminToken string, dev *registry.Device) (*ws.WSConn, agents.NodeWelcome) {
	t.Helper()
	f.IdentifyOverride = func(string) *registry.Device { return dev }
	defer func() { f.IdentifyOverride = nil }()
	conn, err := ws.DialWSWithHeaders(t.Context(), wsURL, nil, map[string]string{
		"X-Fleet-Admin-Token": adminToken,
	})
	if err != nil {
		t.Fatalf("ws.DialWS(%s): %v", dev.Name, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	helloBytes, _ := json.Marshal(agents.NodeFrame{
		Type:  "hello",
		Hello: &agents.NodeHello{Device: dev.Name, Version: "test"},
	})
	if err := conn.WriteText(helloBytes); err != nil {
		t.Fatalf("write hello(%s): %v", dev.Name, err)
	}
	readCtx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	raw, err := conn.ReadText(readCtx)
	if err != nil {
		t.Fatalf("read welcome(%s): %v", dev.Name, err)
	}
	var frame agents.NodeFrame
	if err := json.Unmarshal(raw, &frame); err != nil || frame.Welcome == nil {
		t.Fatalf("expected welcome frame, got %s (err=%v)", string(raw), err)
	}
	return conn, *frame.Welcome
}

func readSyncNebulaFrame(t *testing.T, conn *ws.WSConn) agents.NodeSyncNebula {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	raw, err := conn.ReadText(ctx)
	if err != nil {
		t.Fatalf("expected sync_nebula frame: %v", err)
	}
	var frame agents.NodeFrame
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatalf("unmarshal frame: %v", err)
	}
	if frame.Type != "sync_nebula" || frame.SyncNebula == nil {
		t.Fatalf("expected sync_nebula frame, got %+v", frame)
	}
	return *frame.SyncNebula
}

func TestPushBasedSyncRoutesAndMutationPushes(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	_, laptopDev := approveTestDevice(t, f, tmp, "laptop", "mac", "admin")
	_, officeDev := approveTestDevice(t, f, tmp, "office", "mac", "managed")
	lhDev, _ := f.Registry.Lighthouse()

	// Publish a signed release so welcome and sync/push report release_seq.
	relDir := f.ReleaseDir
	_ = os.MkdirAll(relDir, 0o755)
	payload := []byte("push-sync-test-bin")
	sum := sha256.Sum256(payload)
	_ = os.WriteFile(filepath.Join(relDir, "fleet-darwin-arm64"), payload, 0o755)
	relPub, relPriv, _ := ed25519.GenerateKey(rand.Reader)
	mlPriv, _ := mldsa.GenerateKey(mldsa.MLDSA87())
	f.ReleaseAnchor = &release.TrustAnchor{Ed25519: []ed25519.PublicKey{relPub}, MLDSA: []*mldsa.PublicKey{mlPriv.PublicKey()}}
	manifestBytes, _ := json.Marshal(release.Manifest{
		Schema:  release.SchemaVersion,
		Version: "0.1.0",
		Commit:  "0123456789abcdef0123456789abcdef01234567",
		Seq:     777,
		BuiltAt: "2026-12-13T00:00:00Z",
		Artifacts: map[string]release.Artifact{
			"fleet/darwin/arm64": {File: "fleet-darwin-arm64", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(payload))},
		},
	})
	_ = os.WriteFile(filepath.Join(relDir, release.ManifestFile), manifestBytes, 0o644)
	_ = os.WriteFile(filepath.Join(relDir, release.SignatureFile), []byte(release.Sign(manifestBytes, relPriv)+"\n"), 0o644)
	mlSig, _ := release.SignMLDSA(manifestBytes, mlPriv)
	_ = os.WriteFile(filepath.Join(relDir, release.MLDSASignatureFile), []byte(mlSig+"\n"), 0o644)

	// 1. SetGroup bumps sync_epoch, writes lighthouse sync-now.req (config), and pushes over WS.
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/node/ws"
	connLaptop, welcome := connectTestNodeWS(t, f, wsURL, f.AdminToken, laptopDev)
	if welcome.ReleaseSeq != 777 {
		t.Fatalf("expected welcome.ReleaseSeq=777, got %d", welcome.ReleaseSeq)
	}

	if _, err := f.SetGroup("office", "admin", testPass); err != nil {
		t.Fatalf("SetGroup: %v", err)
	}
	sn := readSyncNebulaFrame(t, connLaptop)
	if sn.Scope != core.SyncScopeConfig || sn.Reason != "set_group:office" || sn.SyncEpoch == 0 {
		t.Fatalf("unexpected SetGroup push frame: %+v", sn)
	}
	req, err := core.ReadSyncNow(f.Root)
	if err != nil || req == nil || req.Scope != core.SyncScopeConfig || req.Reason != "set_group:office" {
		t.Fatalf("unexpected sync-now.req after SetGroup: %+v err=%v", req, err)
	}

	// 2. SetTLS / ClearTLS push config sync and bump sync_epoch.
	prevEpoch := sn.SyncEpoch
	if err := f.SetTLS(tlsdns.Config{Domain: "mesh.example.test", PrivateDNS: true}); err != nil {
		t.Fatalf("SetTLS: %v", err)
	}
	snTLS := readSyncNebulaFrame(t, connLaptop)
	if snTLS.Scope != core.SyncScopeConfig || snTLS.Reason != "tls_changed" || snTLS.SyncEpoch <= prevEpoch {
		t.Fatalf("unexpected SetTLS push frame: %+v", snTLS)
	}
	if err := f.ClearTLS(); err != nil {
		t.Fatalf("ClearTLS: %v", err)
	}
	snClear := readSyncNebulaFrame(t, connLaptop)
	if snClear.Scope != core.SyncScopeConfig || snClear.SyncEpoch <= snTLS.SyncEpoch {
		t.Fatalf("unexpected ClearTLS push frame: %+v", snClear)
	}

	// 3. Reconnecting WS welcome carries latest sync_epoch and release_seq.
	connOffice, welcome2 := connectTestNodeWS(t, f, wsURL, f.AdminToken, officeDev)
	if welcome2.SyncEpoch != snClear.SyncEpoch || welcome2.ReleaseSeq != 777 {
		t.Fatalf("expected welcome2 SyncEpoch=%d ReleaseSeq=777, got %+v", snClear.SyncEpoch, welcome2)
	}
	_, _ = connectTestNodeWS(t, f, wsURL, f.AdminToken, lhDev)

	// 4. POST /v1/sync/push supports targeted push and broadcast with skip_lighthouse.
	var pushResp struct {
		OK            bool     `json:"ok"`
		Scope         string   `json:"scope"`
		SyncEpoch     uint64   `json:"sync_epoch"`
		ReleaseSeq    int64    `json:"release_seq"`
		PushedDevices []string `json:"pushed_devices"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/sync/push", map[string]any{
		"device":          "laptop",
		"scope":           "release",
		"reason":          "release_published",
		"skip_lighthouse": true,
	}, 5*time.Second, nil, &pushResp); err != nil {
		t.Fatalf("POST /v1/sync/push (targeted): %v", err)
	}
	if !pushResp.OK || pushResp.Scope != core.SyncScopeRelease || pushResp.ReleaseSeq != 777 || len(pushResp.PushedDevices) != 1 || pushResp.PushedDevices[0] != "laptop" {
		t.Fatalf("unexpected targeted /v1/sync/push response: %+v", pushResp)
	}
	snPush := readSyncNebulaFrame(t, connLaptop)
	if snPush.Scope != core.SyncScopeRelease || snPush.Reason != "release_published" || snPush.ReleaseSeq != 777 {
		t.Fatalf("unexpected targeted /v1/sync/push WS frame: %+v", snPush)
	}

	pushResp = struct {
		OK            bool     `json:"ok"`
		Scope         string   `json:"scope"`
		SyncEpoch     uint64   `json:"sync_epoch"`
		ReleaseSeq    int64    `json:"release_seq"`
		PushedDevices []string `json:"pushed_devices"`
	}{}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/sync/push", map[string]any{
		"scope":           "release",
		"reason":          "release_broadcast",
		"skip_lighthouse": true,
	}, 5*time.Second, nil, &pushResp); err != nil {
		t.Fatalf("POST /v1/sync/push (broadcast): %v", err)
	}
	if len(pushResp.PushedDevices) != 2 || pushResp.PushedDevices[0] != "laptop" || pushResp.PushedDevices[1] != "office" {
		t.Fatalf("expected [laptop office] pushed (lighthouse skipped), got %+v", pushResp.PushedDevices)
	}
	_ = readSyncNebulaFrame(t, connLaptop)
	_ = readSyncNebulaFrame(t, connOffice)

	// 5. POST /v1/release/check triggers release-scoped sync-now.req and enforces cooldown.
	var relCheck1 struct {
		OK              bool `json:"ok"`
		Triggered       bool `json:"triggered"`
		CooldownSeconds int  `json:"cooldown_seconds"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/release/check", map[string]any{"reason": "ci_done"}, 5*time.Second, nil, &relCheck1); err != nil {
		t.Fatalf("POST /v1/release/check (1): %v", err)
	}
	if !relCheck1.OK || !relCheck1.Triggered {
		t.Fatalf("expected first release check triggered, got %+v", relCheck1)
	}
	reqRel, err := core.ReadSyncNow(f.Root)
	if err != nil || reqRel == nil || reqRel.Scope != core.SyncScopeRelease || reqRel.Reason != "ci_done" {
		t.Fatalf("unexpected sync-now.req after release check: %+v err=%v", reqRel, err)
	}
	var relCheck2 struct {
		OK              bool `json:"ok"`
		Triggered       bool `json:"triggered"`
		CooldownSeconds int  `json:"cooldown_seconds"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/release/check", nil, 5*time.Second, nil, &relCheck2); err != nil {
		t.Fatalf("POST /v1/release/check (2): %v", err)
	}
	if !relCheck2.OK || relCheck2.Triggered || relCheck2.CooldownSeconds <= 0 {
		t.Fatalf("expected cooldown on immediate second release check, got %+v", relCheck2)
	}

	// 6. Non-admin device is forbidden from /v1/sync/push and /v1/release/check.
	_, managedDev := approveTestDevice(t, f, tmp, "tablet", "mac", "managed")
	f.IdentifyOverride = func(string) *registry.Device { return managedDev }
	defer func() { f.IdentifyOverride = nil }()
	for _, path := range []string{"/v1/sync/push", "/v1/release/check"} {
		err := client.Call(srv.URL, http.MethodPost, path, nil, 5*time.Second, nil, nil)
		apiErr, ok := errors.AsType[*client.APIError](err)
		if !ok || apiErr.StatusCode != http.StatusForbidden {
			t.Fatalf("expected 403 for managed device on %s, got %v", path, err)
		}
	}
}
