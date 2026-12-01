package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/node"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/release"
	"github.com/bdatdo0601/fleet/internal/session"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
)

const testPass = "correct horse battery staple"

func setupTestServer(t *testing.T) (*core.Fleet, *httptest.Server, string) {
	t.Helper()
	if _, err := exec.LookPath("nebula-cert"); err != nil {
		t.Skip("nebula-cert not installed")
	}
	tmp := t.TempDir()
	pkiDir := filepath.Join(tmp, "etc")
	_ = os.MkdirAll(pkiDir, 0o755)
	t.Setenv("FLEET_NEBULA_ETC", pkiDir)
	t.Setenv("FLEET_RELEASE_DIR", filepath.Join(tmp, "release"))

	pubFile := filepath.Join(tmp, "lighthouse.pub")
	if err := pki.Keygen(filepath.Join(tmp, "lighthouse.key"), pubFile); err != nil {
		t.Fatal(err)
	}
	lhPub, _ := os.ReadFile(pubFile)

	f, err := core.Initialize(core.InitOpts{
		Root:             filepath.Join(tmp, "state"),
		Host:             "home.example.com",
		Port:             443,
		LanIP:            "192.168.1.50",
		Passphrase:       testPass,
		LighthousePubkey: string(lhPub),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if f.Assistant != nil {
		f.Assistant.Probes.CheckOP = func(_ context.Context, tokenPath string) (string, bool, string, error) {
			if assistant.ResolveOPToken(tokenPath) == "" {
				return "/usr/bin/op", false, "", errors.New("OP_SERVICE_ACCOUNT_TOKEN not configured")
			}
			return "/usr/bin/op", true, "test-service-account", nil
		}
		f.Assistant.Probes.ListVaults = func(_ context.Context, _ string) ([]assistant.OPVaultMeta, error) {
			return nil, nil
		}
		f.Assistant.SetOPReader(func(_ context.Context, ref string) (string, error) {
			return "", fmt.Errorf("mock op reader: unexpected ref %s", ref)
		})
	}

	srv := httptest.NewServer(NewHandler(f, true))
	t.Cleanup(srv.Close)
	return f, srv, tmp
}

func TestAPIFlowAuthBinaryAndClientVersion(t *testing.T) {
	f, srv, tmp := setupTestServer(t)

	// 1. Sync over loopback records client version and returns config
	var syncRes core.SyncResult
	err := client.Call(srv.URL, http.MethodGet, "/v1/sync?os=darwin&arch=arm64", nil, 5*time.Second, nil, &syncRes)
	if err != nil {
		t.Fatalf("sync failed: %v", err)
	}
	if syncRes.Name != "lighthouse" || syncRes.IP != "10.213.0.1" || syncRes.BinarySHA256 != "" {
		t.Fatalf("unexpected initial sync: %+v", syncRes)
	}
	lhDev, _ := f.Registry.Get("lighthouse")
	if lhDev.ClientVersion == nil || !strings.HasPrefix(*lhDev.ClientVersion, "go/") {
		t.Fatalf("expected recorded client_version, got %v", lhDev.ClientVersion)
	}

	// 2. Publish a signed release and verify /v1/sync relays it and /v1/binary serves the artifact.
	relDir := paths.ReleaseDir()
	_ = os.MkdirAll(relDir, 0o755)
	payload := []byte("fake-macho-binary-content")
	sum := sha256.Sum256(payload)
	shaHex := hex.EncodeToString(sum[:])
	_ = os.WriteFile(filepath.Join(relDir, "fleet-darwin-arm64"), payload, 0o755)
	relPub, relPriv, _ := ed25519.GenerateKey(rand.Reader)
	manifestBytes, _ := json.Marshal(release.Manifest{
		Schema:  release.SchemaVersion,
		Version: "0.1.0",
		Commit:  "1234567890abcdef",
		Seq:     100,
		BuiltAt: "2026-12-01T00:00:00Z",
		Artifacts: map[string]release.Artifact{
			release.FleetArtifactKey("darwin", "arm64"): {File: "fleet-darwin-arm64", SHA256: shaHex, Size: int64(len(payload))},
		},
	})
	_ = os.WriteFile(filepath.Join(relDir, release.ManifestFile), manifestBytes, 0o644)
	_ = os.WriteFile(filepath.Join(relDir, release.SignatureFile), []byte(release.Sign(manifestBytes, relPriv)), 0o644)

	// An untrusted signature means nothing is served.
	if _, _, _, err := f.BinaryForPlatform("darwin", "arm64"); err == nil {
		t.Fatal("expected BinaryForPlatform to refuse a release signed by an untrusted key")
	}
	f.ReleaseKeys = []ed25519.PublicKey{relPub}

	var syncWithBin core.SyncResult
	if err := client.Call(srv.URL, http.MethodGet, "/v1/sync?os=darwin&arch=arm64", nil, 5*time.Second, nil, &syncWithBin); err != nil {
		t.Fatal(err)
	}
	if syncWithBin.BinarySHA256 != shaHex || syncWithBin.BinaryVersion != "go/1234567" || syncWithBin.ReleaseManifest != string(manifestBytes) || syncWithBin.ReleaseSignature == "" {
		t.Fatalf("expected signed release metadata in sync, got %+v", syncWithBin)
	}
	if _, err := release.VerifyWithKeys([]byte(syncWithBin.ReleaseManifest), syncWithBin.ReleaseSignature, f.ReleaseKeys); err != nil {
		t.Fatalf("relayed release does not verify: %v", err)
	}
	dlPath := filepath.Join(tmp, "downloaded-fleet")
	gotSHA, gotSize, err := client.Download(srv.URL, "/v1/binary?os=darwin&arch=arm64", dlPath, 5*time.Second)
	if err != nil || gotSHA != shaHex || gotSize != int64(len(payload)) {
		t.Fatalf("download failed: sha=%s size=%d err=%v", gotSHA, gotSize, err)
	}

	// 3. Approve, duplicate 409, wrong pass 401, list, revoke, 404
	lapPubFile := filepath.Join(tmp, "lap.pub")
	_ = pki.Keygen(filepath.Join(tmp, "lap.key"), lapPubFile)
	lapPub, _ := os.ReadFile(lapPubFile)

	var appRes core.ApproveResult
	err = client.Call(srv.URL, http.MethodPost, "/v1/approve", map[string]any{
		"name": "laptop", "pubkey": string(lapPub), "group": "admin", "passphrase": testPass,
	}, 5*time.Second, nil, &appRes)
	if err != nil || appRes.IP != "10.213.0.2" {
		t.Fatalf("approve failed: %+v, %v", appRes, err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/approve", map[string]any{
		"name": "laptop", "pubkey": string(lapPub), "passphrase": testPass,
	}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 409") {
		t.Fatalf("expected HTTP 409, got %v", err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/approve", map[string]any{
		"name": "other", "pubkey": string(lapPub), "passphrase": "nope",
	}, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("expected HTTP 401, got %v", err)
	}

	// 4. Managed device allowed on sync/binary/agents, blocked on admin routes
	offPubFile := filepath.Join(tmp, "off.pub")
	_ = pki.Keygen(filepath.Join(tmp, "off.key"), offPubFile)
	offPub, _ := os.ReadFile(offPubFile)
	if _, err := f.Approve(core.ApproveOpts{Name: "office", Pubkey: string(offPub), Kind: "mac", Group: "managed", Passphrase: testPass}); err != nil {
		t.Fatal(err)
	}
	office, _ := f.Registry.Get("office")
	f.IdentifyOverride = func(string) *registry.Device { return office }

	if err := client.Call(srv.URL, http.MethodGet, "/v1/sync?os=darwin&arch=arm64", nil, 5*time.Second, nil, &syncRes); err != nil || syncRes.Name != "office" {
		t.Fatalf("managed sync failed: %+v, %v", syncRes, err)
	}
	if _, _, err := client.Download(srv.URL, "/v1/binary?os=darwin&arch=arm64", dlPath, 5*time.Second); err != nil {
		t.Fatalf("managed binary download failed: %v", err)
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/devices", nil, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 for managed on /v1/devices, got %v", err)
	}

	// 5. Stranger rejected
	f.IdentifyOverride = func(string) *registry.Device { return nil }
	if err := client.Call(srv.URL, http.MethodGet, "/v1/sync", nil, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 for stranger, got %v", err)
	}
}

func TestSessionsWSNodeEndToEndFollowUpAskAndWatches(t *testing.T) {
	f, srv, tmp := setupTestServer(t)
	_ = tmp

	var mu sync.Mutex
	delivered := []string{}
	sockPath := filepath.Join(os.TempDir(), "srv-e2e-node.sock")
	t.Cleanup(func() { _ = os.Remove(sockPath) })

	d, err := node.New(node.Opts{
		Device:            "lighthouse",
		APIURL:            srv.URL,
		SocketPath:        sockPath,
		ReconcileInterval: time.Hour,
		AgentAPIBin:       "/bin/echo",
		ProbeProvidersFn:  agents.DefaultProviderProfiles,
		RunCmdFn: func(_ context.Context, cmd []string) (int, string) {
			mu.Lock()
			delivered = append(delivered, strings.Join(cmd, " "))
			mu.Unlock()
			return 0, ""
		},
		StartSessionFn: func(_ session.StartOpts) (string, error) {
			return agents.BackendApp, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	nCtx, nCancel := context.WithCancel(t.Context())
	defer nCancel()
	go func() { _ = d.Run(nCtx) }()

	deadline := time.Now().Add(3 * time.Second)
	for !f.Broker.IsOnline("lighthouse") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !f.Broker.IsOnline("lighthouse") {
		t.Fatal("lighthouse node did not connect")
	}

	// Verify /v1/providers lists online lighthouse node.
	var provRes core.ProvidersResult
	if err := client.Call(srv.URL, http.MethodGet, "/v1/providers", nil, 5*time.Second, nil, &provRes); err != nil {
		t.Fatal(err)
	}
	if len(provRes.Nodes) == 0 || !provRes.Nodes[0].Online {
		t.Fatalf("expected online lighthouse node in /v1/providers, got %+v", provRes.Nodes)
	}

	// Push initial session working state via local UDS hook / ProcessHook.
	d.ProcessHook(t.Context(), node.HookEnvelope{
		Harness: "antigravity",
		Event:   "SessionStart",
		RawID:   "conv-e2e-1",
		CWD:     t.TempDir(),
		State:   "idle",
		Name:    "e2e-agy",
	})
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := f.Agents.GetSession("lighthouse/e2e-agy"); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Add a shared session note without waking the session.
	var noteRes struct {
		Note agents.SessionNote `json:"note"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/e2e-agy/notes", map[string]any{
		"author": "human",
		"body":   "Check edge cases first",
	}, 5*time.Second, nil, &noteRes); err != nil || noteRes.Note.Body != "Check edge cases first" {
		t.Fatalf("POST /v1/sessions/e2e-agy/notes failed: err=%v out=%+v", err, noteRes)
	}

	// Follow-up steer mode fails fast with 422 capability_unsupported.
	steerErr := client.Call(srv.URL, http.MethodPost, "/v1/sessions/e2e-agy/follow-up", map[string]any{
		"message": "change plan",
		"mode":    "steer",
	}, 5*time.Second, nil, nil)
	if steerErr == nil || !strings.Contains(steerErr.Error(), "capability_unsupported") {
		t.Fatalf("expected capability_unsupported for steer, got %v", steerErr)
	}

	// Ask resolves from next TurnDigest emitted by node!
	var askOut core.AskAgentResult
	var askErr error
	var wg sync.WaitGroup
	wg.Go(func() {
		askErr = client.Call(srv.URL, http.MethodPost, "/v1/sessions/e2e-agy/ask", map[string]any{
			"question": "what is status?",
			"timeout":  5.0,
		}, 6*time.Second, nil, &askOut)
	})
	time.Sleep(80 * time.Millisecond)

	_, _ = f.Agents.ApplyNodeEvent("lighthouse", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "antigravity",
			Backend: agents.BackendApp,
			RawID:   "conv-e2e-1",
			State:   "idle",
			LastDigest: &agents.TurnDigest{
				FinalAssistant: "Everything is green.",
			},
		},
		EventKind: agents.EventTurnDigest,
	})
	wg.Wait()
	if askErr != nil || !askOut.Answered || askOut.Answer != "Everything is green." {
		t.Fatalf("unexpected ask result: err=%v out=%+v", askErr, askOut)
	}

	// Watch + close verification.
	var watchCreate struct {
		Watch agents.Watch `json:"watch"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/watches", map[string]any{
		"session_id": "lighthouse:antigravity:other",
		"target":     "lighthouse/e2e-agy",
		"events":     []string{"closed"},
	}, 5*time.Second, nil, &watchCreate); err != nil || watchCreate.Watch.ID == "" {
		t.Fatalf("POST /v1/sessions/watches failed: err=%v out=%+v", err, watchCreate)
	}

	var wwOut agents.WatchWaitResult
	var wwErr error
	var wwWG sync.WaitGroup
	wwWG.Go(func() {
		wwErr = client.Call(srv.URL, http.MethodPost, "/v1/sessions/watches/wait", map[string]any{
			"target": "lighthouse/e2e-agy", "events": []string{"closed"}, "timeout": 3.0,
		}, 5*time.Second, nil, &wwOut)
	})
	time.Sleep(40 * time.Millisecond)

	if err := client.Call(srv.URL, http.MethodPost, "/v1/sessions/e2e-agy/close", map[string]any{}, 5*time.Second, nil, nil); err != nil {
		t.Fatalf("POST /v1/sessions/e2e-agy/close failed: %v", err)
	}
	wwWG.Wait()
	if wwErr != nil || !wwOut.Matched || wwOut.Event == nil || wwOut.Event.NewState != "closed" {
		t.Fatalf("expected watch-wait matched closed, got err=%v out=%+v", wwErr, wwOut)
	}
	_ = json.Marshal
	_ = httptest.NewServer
}

func TestServeUntilCanceledAbortsLongWatchImmediately(t *testing.T) {
	f, _, _ := setupTestServer(t)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(f, ln.Addr().String(), true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	serveDone := make(chan error, 1)
	go func() {
		serveDone <- serveUntilCanceled(ctx, srv, ln)
	}()

	pollStarted := make(chan struct{})
	pollDone := make(chan error, 1)
	go func() {
		close(pollStarted)
		var out map[string]any
		pollDone <- client.Call("http://"+ln.Addr().String(), http.MethodPost, "/v1/sessions/watches/wait", map[string]any{
			"target":        "nonexistent",
			"allow_pending": true,
			"timeout":       30.0,
		}, 35*time.Second, nil, &out)
	}()

	<-pollStarted
	time.Sleep(100 * time.Millisecond)

	start := time.Now()
	cancel()
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("serveUntilCanceled returned error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("serveUntilCanceled hung on active long-poll request")
	}
	if elapsed := time.Since(start); elapsed > 1500*time.Millisecond {
		t.Fatalf("shutdown took %v; expected immediate cancellation of long-poll", elapsed)
	}
	<-pollDone
}

func TestEdgeProxyHeadersFailClosedAndUsageAuthAndOverviewNilSafety(t *testing.T) {
	f, srv, tmp := setupTestServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")

	// 1. Loopback requests carrying proxy headers fail closed when EdgeToken is empty.
	for _, hdrs := range []map[string]string{
		{tlsdns.HeaderEdgeToken: "anything", tlsdns.HeaderClientIP: office.IP},
		{tlsdns.HeaderClientIP: office.IP},
		{"X-Forwarded-Proto": "https"},
	} {
		st, _, _ := doRawReq(t, srv.URL+"/v1/overview", http.MethodGet, "", hdrs, "")
		if st != http.StatusForbidden {
			t.Fatalf("expected 403 when EdgeToken unset and headers=%v, got %d", hdrs, st)
		}
	}

	// 2. With EdgeToken set, mismatched token or invalid X-Fleet-Client-IP is rejected (403); valid token+IP resolves caller.
	f.EdgeToken = "edge-secret-token"
	for _, hdrs := range []map[string]string{
		{tlsdns.HeaderEdgeToken: "wrong-token", tlsdns.HeaderClientIP: office.IP},
		{tlsdns.HeaderEdgeToken: "edge-secret-token", tlsdns.HeaderClientIP: "not-an-ip"},
		{tlsdns.HeaderEdgeToken: "edge-secret-token", "X-Forwarded-Proto": "https"},
	} {
		st, _, _ := doRawReq(t, srv.URL+"/v1/overview", http.MethodGet, "", hdrs, "")
		if st != http.StatusForbidden {
			t.Fatalf("expected 403 for invalid proxy headers=%v, got %d", hdrs, st)
		}
	}
	var ov struct {
		Caller struct {
			Name string `json:"name"`
		} `json:"caller"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/overview", nil, 5*time.Second, map[string]string{
		tlsdns.HeaderEdgeToken: "edge-secret-token",
		tlsdns.HeaderClientIP:  office.IP,
		"X-Forwarded-Proto":    "https",
	}, &ov); err != nil {
		t.Fatalf("valid edge proxy request failed: %v", err)
	}
	if ov.Caller.Name != "office" {
		t.Fatalf("expected forwarded caller office, got %q", ov.Caller.Name)
	}

	// 3. Non-admin POST /v1/usage forces u.Device = caller.Name.
	f.EdgeToken = ""
	f.IdentifyOverride = func(string) *registry.Device { return office }
	var usageRes struct {
		Usage []agents.HarnessUsage `json:"usage"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/usage", map[string]any{
		"harness": "claude",
		"device":  "lighthouse",
		"status":  "ok",
	}, 5*time.Second, nil, &usageRes); err != nil {
		t.Fatalf("managed POST /v1/usage failed: %v", err)
	}
	if len(usageRes.Usage) != 1 || usageRes.Usage[0].Device != "office" {
		t.Fatalf("expected u.Device forced to office, got %+v", usageRes.Usage)
	}

	// 4. buildOverviewPayload handles nil Memory/Curator and non-nil tlsMgr without panicking.
	f.IdentifyOverride = nil
	origMem, origCur := f.Memory, f.Curator
	f.Memory = nil
	f.Curator = nil
	t.Cleanup(func() {
		f.Memory = origMem
		f.Curator = origCur
	})
	lhDev, _ := f.Registry.Get("lighthouse")
	tlsMgr := tlsdns.NewManager(f.Root, f.TLSConfig, tlsdns.ACMEDeps{})
	payload, err := buildOverviewPayload(f, lhDev, time.Now().UTC(), tlsMgr)
	if err != nil {
		t.Fatalf("buildOverviewPayload with nil Memory/Curator failed: %v", err)
	}
	tlsSummary, ok := payload["tls"].(map[string]any)
	if !ok || tlsSummary == nil {
		t.Fatalf("expected tls summary in admin overview payload, got %#v", payload["tls"])
	}
}
