package server

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/node"
	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/release"
	"github.com/bdatdo0601/fleet/internal/session"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
	"github.com/bdatdo0601/fleet/internal/ws"
)

const testPass = "correct horse battery staple"

func TestMain(m *testing.M) {
	tmp, err := os.MkdirTemp("", "fleet-server-test-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "mkdtemp: %v\n", err)
		os.Exit(1)
	}
	for _, kv := range []struct {
		key string
		dir string
	}{
		{"FLEET_NEBULA_ETC", filepath.Join(tmp, "etc")},
		{"FLEET_RELEASE_DIR", filepath.Join(tmp, "release")},
		{"FLEET_ASSISTANT_RUN_DIR", filepath.Join(tmp, "run")},
	} {
		if os.Getenv(kv.key) == "" {
			_ = os.MkdirAll(kv.dir, 0o755)
			_ = os.Setenv(kv.key, kv.dir)
		}
	}
	code := m.Run()
	_ = os.RemoveAll(tmp)
	os.Exit(code)
}

func startTestAssistant(t *testing.T, f *core.Fleet, tmp string) (*assistant.Engine, *AssistantBridge, *AssistantRPCServer) {
	t.Helper()
	sockDir, err := os.MkdirTemp("", "fltsock-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })

	signer := assistant.NewApprovalTicketSigner([]byte("0123456789abcdef0123456789abcdef"))
	rpcSock := filepath.Join(sockDir, "fleet-rpc.sock")
	asstSock := filepath.Join(sockDir, "assistant.sock")

	checkOP := func(_ context.Context, tokenPath string) (string, bool, string, error) {
		if assistant.ResolveOPToken(tokenPath) == "" {
			return "/usr/bin/op", false, "", errors.New("OP_SERVICE_ACCOUNT_TOKEN not configured")
		}
		return "/usr/bin/op", true, "test-service-account", nil
	}
	var bridge *AssistantBridge
	rpcSrv := NewAssistantRPCServer(AssistantRPCOpts{
		Fleet:         f,
		SocketPath:    rpcSock,
		RPCToken:      "test-rpc-token",
		PolicyDir:     f.Root,
		Signer:        signer,
		OwnerHome:     tmp,
		AssistantUser: paths.DefaultAssistantUser,
		OnCatalogChanged: func() {
			if bridge != nil {
				pushAllOnlineNodes(context.Background(), f, bridge.NodeBundle)
			}
		},
		OPCheckFn: checkOP,
		OPVaultsFn: func(_ context.Context, _ string) ([]assistant.OPVaultMeta, error) {
			return nil, nil
		},
		OPReader: func(_ context.Context, ref string) (string, error) {
			return "", fmt.Errorf("mock op reader: unexpected ref %s", ref)
		},
	})
	rpcLn, err := net.Listen("unix", rpcSock)
	if err != nil {
		t.Fatal(err)
	}
	rpcHTTP := &http.Server{Handler: rpcSrv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = rpcHTTP.Serve(rpcLn) }()
	t.Cleanup(func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = rpcHTTP.Shutdown(shutCtx)
	})

	rpcClient := assistant.NewFleetRPCClient(rpcSock, "test-rpc-token")
	remoteDeps := assistant.NewRemoteFleetDeps(rpcClient)

	asstRoot := filepath.Join(tmp, "assistant-state")
	// Flush after the engine stops and before t.TempDir removes the spool.
	t.Cleanup(observability.DefaultHose(asstRoot).Close)
	eng, err := assistant.Open(
		filepath.Join(asstRoot, "assistant.db"),
		filepath.Join(asstRoot, "assistant.json"),
		filepath.Join(asstRoot, "assistant-vault"),
		remoteDeps,
	)
	if err != nil {
		t.Fatal(err)
	}
	eng.SetUserSpaceMode(true)
	eng.SetOPReader(assistant.NewRemoteOPReader(rpcClient))
	eng.SetOPClient(assistant.NewRemoteOPClient(rpcClient))
	eng.SetPluginLoader(assistant.NewRemotePluginLoader(rpcClient))
	_ = eng.ReloadPlugins(t.Context())
	eng.Probes.CheckOP = assistant.RemoteOPChecker(rpcClient)
	eng.Probes.ListVaults = assistant.RemoteOPVaultLister(rpcClient)
	eng.SetTrustedDeviceFunc(remoteDeps.IsTrustedDevice)
	if sb := eng.Sandbox(); sb != nil {
		sb.SetPaths(asstRoot, rpcSock)
	}

	asstLn, err := net.Listen("unix", asstSock)
	if err != nil {
		t.Fatal(err)
	}
	asstHTTP := &http.Server{Handler: NewAssistantDaemonHandler(eng, true), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = asstHTTP.Serve(asstLn) }()
	t.Cleanup(func() {
		eng.Stop()
		_ = eng.Close()
		remoteDeps.Close()
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = asstHTTP.Shutdown(shutCtx)
	})

	bridge = NewAssistantBridge(AssistantBridgeOpts{
		SocketPath:    asstSock,
		Fleet:         f,
		Signer:        signer,
		PolicyDir:     f.Root,
		OwnerHome:     tmp,
		AssistantUser: paths.DefaultAssistantUser,
		OPCheckFn:     checkOP,
	})
	f.OnAgentProgress = func(s agents.Session) { bridge.PublishProgress(s) }
	f.OnAgentAttention = func(source, id, state string) { bridge.PublishAttention(source, id, state) }
	return eng, bridge, rpcSrv
}

func setupTestAssistantServer(t *testing.T) (*core.Fleet, *assistant.Engine, *AssistantBridge, *httptest.Server, string) {
	t.Helper()
	if _, err := exec.LookPath("nebula-cert"); err != nil {
		t.Skip("nebula-cert not installed")
	}
	tmp := t.TempDir()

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
	f.ReleaseDir = filepath.Join(tmp, "release")
	t.Cleanup(func() { _ = f.Close() })
	eng, bridge, _ := startTestAssistant(t, f, tmp)

	srv := httptest.NewServer(NewHandler(f, true, bridge))
	t.Cleanup(srv.Close)
	return f, eng, bridge, srv, tmp
}

func setupTestServer(t *testing.T) (*core.Fleet, *httptest.Server, string) {
	t.Helper()
	f, _, _, srv, tmp := setupTestAssistantServer(t)
	return f, srv, tmp
}

func TestAPIFlowAuthBinaryAndClientVersion(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)

	// 1. Sync over loopback records client version and returns config
	var syncRes core.SyncResult
	err := client.Call(srv.URL, http.MethodGet, "/v1/sync?os=darwin&arch=arm64", nil, 5*time.Second, nil, &syncRes)
	if err != nil {
		t.Fatalf("sync failed: %v", err)
	}
	if syncRes.Name != "lighthouse" || syncRes.IP != "10.213.0.1" || syncRes.ReleaseManifest != "" {
		t.Fatalf("unexpected initial sync: %+v", syncRes)
	}
	lhDev, _ := f.Registry.Get("lighthouse")
	if lhDev.ClientVersion == nil || !strings.HasPrefix(*lhDev.ClientVersion, "go/") {
		t.Fatalf("expected recorded client_version, got %v", lhDev.ClientVersion)
	}

	// 2. Publish a signed release and verify /v1/sync relays it and /v1/binary serves the artifact.
	relDir := f.ReleaseDir
	_ = os.MkdirAll(relDir, 0o755)
	payload := []byte("fake-macho-binary-content")
	sum := sha256.Sum256(payload)
	shaHex := hex.EncodeToString(sum[:])
	_ = os.WriteFile(filepath.Join(relDir, "fleet-darwin-arm64"), payload, 0o755)
	linuxPayload := []byte("fake-elf-binary-content")
	linuxSum := sha256.Sum256(linuxPayload)
	linuxShaHex := hex.EncodeToString(linuxSum[:])
	_ = os.WriteFile(filepath.Join(relDir, "fleet-linux-amd64"), linuxPayload, 0o755)
	_ = os.WriteFile(filepath.Join(relDir, "fleet-linux-arm64"), linuxPayload, 0o755)
	relPub, relPriv, _ := ed25519.GenerateKey(rand.Reader)
	mlPriv, _ := mldsa.GenerateKey(mldsa.MLDSA87())
	manifestBytes, _ := json.Marshal(release.Manifest{
		Schema:  release.SchemaVersion,
		Version: "0.1.0",
		Commit:  "1234567890abcdef",
		Seq:     100,
		BuiltAt: "2026-12-01T00:00:00Z",
		Artifacts: map[string]release.Artifact{
			release.FleetArtifactKey("darwin", "arm64"): {File: "fleet-darwin-arm64", SHA256: shaHex, Size: int64(len(payload))},
			release.FleetArtifactKey("linux", "amd64"):  {File: "fleet-linux-amd64", SHA256: linuxShaHex, Size: int64(len(linuxPayload))},
			release.FleetArtifactKey("linux", "arm64"):  {File: "fleet-linux-arm64", SHA256: linuxShaHex, Size: int64(len(linuxPayload))},
		},
	})
	mlSig, err := release.SignMLDSA(manifestBytes, mlPriv)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(relDir, release.ManifestFile), manifestBytes, 0o644)
	_ = os.WriteFile(filepath.Join(relDir, release.SignatureFile), []byte(release.Sign(manifestBytes, relPriv)), 0o644)
	_ = os.WriteFile(filepath.Join(relDir, release.MLDSASignatureFile), []byte(mlSig), 0o644)

	// An untrusted signature means nothing is served.
	if _, _, _, err := f.BinaryForPlatform("darwin", "arm64"); err == nil {
		t.Fatal("expected BinaryForPlatform to refuse a release signed by an untrusted key")
	}
	f.ReleaseAnchor = &release.TrustAnchor{
		Ed25519: []ed25519.PublicKey{relPub},
		MLDSA:   []*mldsa.PublicKey{mlPriv.PublicKey()},
	}
	if _, gotLinuxSHA, _, err := f.BinaryForPlatform("linux", "amd64"); err != nil || gotLinuxSHA != linuxShaHex {
		t.Fatalf("BinaryForPlatform(linux, amd64) = sha=%q err=%v", gotLinuxSHA, err)
	}
	if _, gotLinuxARM, _, err := f.BinaryForPlatform("linux", "arm64"); err != nil || gotLinuxARM != linuxShaHex {
		t.Fatalf("BinaryForPlatform(linux, arm64) = sha=%q err=%v", gotLinuxARM, err)
	}
	if _, _, _, err := f.BinaryForPlatform("windows", "amd64"); err == nil {
		t.Fatal("expected BinaryForPlatform(windows, amd64) to fail")
	}

	var syncWithBin core.SyncResult
	if err := client.Call(srv.URL, http.MethodGet, "/v1/sync?os=darwin&arch=arm64", nil, 5*time.Second, nil, &syncWithBin); err != nil {
		t.Fatal(err)
	}
	if syncWithBin.BinaryVersion != "go/1234567" || syncWithBin.ReleaseManifest != string(manifestBytes) || syncWithBin.ReleaseSignature == "" || syncWithBin.ReleaseMLDSASignature == "" {
		t.Fatalf("expected signed release metadata in sync, got %+v", syncWithBin)
	}
	if _, err := release.VerifyWithKeys([]byte(syncWithBin.ReleaseManifest), syncWithBin.ReleaseSignature, syncWithBin.ReleaseMLDSASignature, f.ReleaseAnchor); err != nil {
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
	t.Parallel()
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
	mu.Lock()
	deliveredCopy := append([]string(nil), delivered...)
	mu.Unlock()
	if len(deliveredCopy) == 0 || !strings.Contains(deliveredCopy[0], "hidden system message") {
		t.Fatalf("expected antigravity delivery to include visible ack hint, got %+v", deliveredCopy)
	}
	_, fuEvts, fuEvtErr := f.Agents.ListSessionEvents("lighthouse:antigravity:conv-e2e-1", []string{agents.EventFollowUp}, 10)
	if fuEvtErr != nil || len(fuEvts) != 1 {
		t.Fatalf("expected 1 follow_up event, got %+v err=%v", fuEvts, fuEvtErr)
	}
	if fuEvts[0].Payload["via"] != "agentapi" || !strings.Contains(fuEvts[0].Summary, "what is status?") {
		t.Fatalf("unexpected follow_up event: %+v", fuEvts[0])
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
	t.Parallel()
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
		serveDone <- serveMultiUntilCanceled(ctx, srv, []net.Listener{ln})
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
	t.Parallel()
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
	payload, err := buildOverviewPayload(t.Context(), f, lhDev, time.Now().UTC(), tlsMgr, nil)
	if err != nil {
		t.Fatalf("buildOverviewPayload with nil Memory/Curator failed: %v", err)
	}
	tlsSummary, ok := payload["tls"].(map[string]any)
	if !ok || tlsSummary == nil {
		t.Fatalf("expected tls summary in admin overview payload, got %#v", payload["tls"])
	}
}

func writeSelfSignedP384Cert(t *testing.T, tlsDir, domain string) {
	t.Helper()
	if err := os.MkdirAll(tlsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: domain},
		DNSNames:     []string{domain},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(60 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	var certBuf bytes.Buffer
	_ = pem.Encode(&certBuf, &pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	if err := os.WriteFile(filepath.Join(tlsDir, "fullchain.pem"), certBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tlsDir, "privkey.pem"), keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPlaintextMeshHTTPLockdownWhenHTTPSReady(t *testing.T) {
	t.Parallel()
	f, _, tmp := setupTestServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "admin")
	f.EdgeToken = "edge-secret-token"

	domain := "home.example.com"
	if err := f.SetTLS(tlsdns.Config{
		Domain:     domain,
		ZoneID:     "Z123",
		Profile:    "fleet-ddns",
		PrivateDNS: true,
	}); err != nil {
		t.Fatal(err)
	}
	writeSelfSignedP384Cert(t, paths.TLSDir(f.Root), domain)

	h := NewHandler(f, true)

	// 1. Direct mesh peer GET /v1/sync and GET /v1/binary remain allowed for bootstrap/updates.
	reqSync := httptest.NewRequest(http.MethodGet, "/v1/sync", nil)
	reqSync.RemoteAddr = office.IP + ":54321"
	reqSync.Host = "10.213.0.1:7443"
	recSync := httptest.NewRecorder()
	h.ServeHTTP(recSync, reqSync)
	if recSync.Code != http.StatusOK {
		t.Fatalf("expected direct mesh GET /v1/sync to succeed (200), got %d: %s", recSync.Code, recSync.Body.String())
	}

	reqBin := httptest.NewRequest(http.MethodGet, "/v1/binary?os=darwin&arch=arm64", nil)
	reqBin.RemoteAddr = office.IP + ":54321"
	reqBin.Host = "10.213.0.1:7443"
	recBin := httptest.NewRecorder()
	h.ServeHTTP(recBin, reqBin)
	// 404 is expected because no release binary is published in tmp release dir (must not be 426).
	if recBin.Code == http.StatusUpgradeRequired {
		t.Fatalf("expected direct mesh GET /v1/binary not to return 426, got %d: %s", recBin.Code, recBin.Body.String())
	}

	// 2. Other direct mesh HTTP routes are blocked with 426 Upgrade Required.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/overview"},
		{http.MethodGet, "/v1/devices"},
		{http.MethodPost, "/v1/sync"},
		{http.MethodPost, "/v1/usage"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.RemoteAddr = office.IP + ":54321"
		req.Host = "10.213.0.1:7443"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUpgradeRequired || !strings.Contains(rec.Body.String(), "https://"+domain) {
			t.Fatalf("expected 426 with https://%s for direct mesh %s %s, got %d: %s", domain, tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// 3. Edge-proxied requests (loopback + EdgeToken + ClientIP) are allowed.
	reqEdge := httptest.NewRequest(http.MethodGet, "/v1/overview", nil)
	reqEdge.RemoteAddr = "127.0.0.1:54321"
	reqEdge.Host = domain
	reqEdge.Header.Set(tlsdns.HeaderEdgeToken, f.EdgeToken)
	reqEdge.Header.Set(tlsdns.HeaderClientIP, office.IP)
	reqEdge.Header.Set("X-Forwarded-Proto", "https")
	recEdge := httptest.NewRecorder()
	h.ServeHTTP(recEdge, reqEdge)
	if recEdge.Code != http.StatusOK {
		t.Fatalf("expected edge-proxied GET /v1/overview to succeed (200), got %d: %s", recEdge.Code, recEdge.Body.String())
	}

	// 4. Direct loopback requests (on lighthouse itself) are allowed.
	reqLocal := httptest.NewRequest(http.MethodGet, "/v1/overview", nil)
	reqLocal.RemoteAddr = "127.0.0.1:54321"
	reqLocal.Host = "127.0.0.1:7443"
	recLocal := httptest.NewRecorder()
	h.ServeHTTP(recLocal, reqLocal)
	if recLocal.Code != http.StatusOK {
		t.Fatalf("expected direct loopback GET /v1/overview to succeed (200), got %d: %s", recLocal.Code, recLocal.Body.String())
	}

	// 5. Non-member LAN client must receive 403 without leaking the private HTTPS domain in a 426.
	reqLAN := httptest.NewRequest(http.MethodGet, "/v1/overview", nil)
	reqLAN.RemoteAddr = "192.168.1.99:54321"
	reqLAN.Host = "192.168.1.50:7443"
	recLAN := httptest.NewRecorder()
	h.ServeHTTP(recLAN, reqLAN)
	if recLAN.Code != http.StatusForbidden || strings.Contains(recLAN.Body.String(), domain) {
		t.Fatalf("expected 403 without domain leak for non-member LAN probe, got %d: %s", recLAN.Code, recLAN.Body.String())
	}
}

func TestEventSSEExitsOnWriteErrorsAndClosedSub(t *testing.T) {
	t.Parallel()
	admin := &registry.Device{Name: "lighthouse", Grp: "admin"}

	// Closed sub returns immediately.
	sub := make(chan events.Event)
	close(sub)
	done := make(chan error, 1)
	go func() {
		done <- serveEventSSEWithTrust(newFailingSSEWriter(10), httptest.NewRequest(http.MethodGet, "/v1/events/stream", nil), admin, sub, time.Hour, nil)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("expected nil on closed sub, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("serveEventSSE did not exit when sub closed")
	}

	// Write error on initial ready exits immediately.
	if err := serveEventSSEWithTrust(newFailingSSEWriter(0), httptest.NewRequest(http.MethodGet, "/v1/events/stream", nil), admin, make(chan events.Event), time.Hour, nil); err != nil {
		t.Fatalf("expected nil on initial write error, got %v", err)
	}

	// Write error on keepalive exits immediately.
	doneKA := make(chan error, 1)
	go func() {
		doneKA <- serveEventSSEWithTrust(newFailingSSEWriter(1), httptest.NewRequest(http.MethodGet, "/v1/events/stream", nil), admin, make(chan events.Event), 10*time.Millisecond, nil)
	}()
	select {
	case err := <-doneKA:
		if err != nil {
			t.Fatalf("expected nil on keepalive write error, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("serveEventSSE did not exit on keepalive write error")
	}

	// Write error on event write exits immediately.
	evSub := make(chan events.Event, 1)
	evSub <- events.Event{ID: 1, Type: "test", Source: "device:lighthouse"}
	doneEv := make(chan error, 1)
	go func() {
		doneEv <- serveEventSSEWithTrust(newFailingSSEWriter(1), httptest.NewRequest(http.MethodGet, "/v1/events/stream", nil), admin, evSub, time.Hour, nil)
	}()
	select {
	case err := <-doneEv:
		if err != nil {
			t.Fatalf("expected nil on event write error, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("serveEventSSE did not exit on event write error")
	}
}

func TestCuratorNilGuardAndManagedDeviceIsolation(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")
	_, studio := approveTestDevice(t, f, tmp, "studio", "mac", "managed")

	// 1. fleet.Curator == nil returns 503 on POST /v1/memory/curator and /v1/memory/curator/run.
	origCurator := f.Curator
	f.Curator = nil
	t.Cleanup(func() { f.Curator = origCurator })
	for _, tc := range []struct {
		path string
		body map[string]any
	}{
		{"/v1/memory/curator", map[string]any{"disable": true}},
		{"/v1/memory/curator/run", map[string]any{"limit": 1}},
	} {
		err := client.Call(srv.URL, http.MethodPost, tc.path, tc.body, 5*time.Second, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "HTTP 503") {
			t.Fatalf("expected 503 on %s with nil curator, got %v", tc.path, err)
		}
	}

	// 2. Seed memories & proposals across global, repo, office, studio.
	if _, err := f.Memory.Upsert(memory.UpsertParams{Scope: "global", Key: "g1", Kind: "preference", Body: "global", Source: "human"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Memory.Upsert(memory.UpsertParams{Scope: "repo:fleet", Key: "r1", Kind: "preference", Body: "repo", Device: "office"}); err != nil {
		t.Fatal(err)
	}
	offMem, err := f.Memory.Upsert(memory.UpsertParams{Scope: "device:office", Key: "o1", Kind: "reference", Body: "office note", Device: "office"})
	if err != nil {
		t.Fatal(err)
	}
	stuMem, err := f.Memory.Upsert(memory.UpsertParams{Scope: "device:studio", Key: "s1", Kind: "reference", Body: "studio secret", Device: "studio"})
	if err != nil {
		t.Fatal(err)
	}
	propOffice, err := f.Memory.CreateProposal(memory.ProposalParams{
		Action: "update", SourceMemoryID: offMem.Item.ID, TargetScope: "device:office", TargetKey: "o1",
		Kind: "reference", Tier: "searchable", Summary: "off", Body: "office", Reason: "r",
	})
	if err != nil {
		t.Fatal(err)
	}
	propStudioTarget, err := f.Memory.CreateProposal(memory.ProposalParams{
		Action: "update", SourceMemoryID: stuMem.Item.ID, TargetScope: "device:studio", TargetKey: "s1",
		Kind: "reference", Tier: "searchable", Summary: "stu", Body: "studio", Reason: "r",
	})
	if err != nil {
		t.Fatal(err)
	}
	propStudioPromote, err := f.Memory.CreateProposal(memory.ProposalParams{
		Action: "promote_global", SourceMemoryID: stuMem.Item.ID, TargetScope: "global", TargetKey: "leak-check",
		Kind: "reference", Tier: "always", Summary: "from studio", Body: "studio secret", Reason: "r",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed paths, repos, and node/routing config for office and studio.
	if err := f.Agents.RecordPath("office", "/Users/off/workspace/fleet", "fleet", "manual", true); err != nil {
		t.Fatal(err)
	}
	if err := f.Agents.RecordPath("studio", "/Users/stu/workspace/secret", "secret", "manual", true); err != nil {
		t.Fatal(err)
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/agents/config", map[string]any{
		"devices": map[string]any{
			"office": map[string]any{"workspace_dir": "/Users/off/workspace"},
			"studio": map[string]any{"workspace_dir": "/Users/stu/workspace"},
		},
		"default_devices": []string{"office", "studio"},
	}, 5*time.Second, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.Agents.UpsertNode(agents.NodeHello{Device: "office", Version: "1.0"}, true); err != nil {
		t.Fatal(err)
	}
	if err := f.Agents.UpsertNode(agents.NodeHello{Device: "studio", Version: "1.0"}, true); err != nil {
		t.Fatal(err)
	}

	// Switch caller to managed device "office".
	f.IdentifyOverride = func(string) *registry.Device { return office }
	t.Cleanup(func() { f.IdentifyOverride = nil })

	// 2a. GET /v1/memory/scopes excludes device:studio.
	var scopesRes struct {
		Scopes []string `json:"scopes"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/memory/scopes", nil, 5*time.Second, nil, &scopesRes); err != nil {
		t.Fatalf("GET /v1/memory/scopes failed: %v", err)
	}
	for _, sc := range scopesRes.Scopes {
		if sc == "device:studio" {
			t.Fatalf("managed office should not see device:studio in scopes: %v", scopesRes.Scopes)
		}
	}

	// 2b. GET /v1/memory/proposals excludes studio-targeted and studio-sourced proposals, and rejects ?id= for studio.
	var propsRes struct {
		Proposals []memory.Proposal `json:"proposals"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/memory/proposals", nil, 5*time.Second, nil, &propsRes); err != nil {
		t.Fatalf("GET /v1/memory/proposals failed: %v", err)
	}
	if len(propsRes.Proposals) != 1 || propsRes.Proposals[0].ID != propOffice.ID {
		t.Fatalf("expected only office proposal %d, got %+v", propOffice.ID, propsRes.Proposals)
	}
	for _, forbiddenID := range []int64{propStudioTarget.ID, propStudioPromote.ID} {
		err := client.Call(srv.URL, http.MethodGet, fmt.Sprintf("/v1/memory/proposals?id=%d", forbiddenID), nil, 5*time.Second, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "HTTP 403") {
			t.Fatalf("expected 403 for studio proposal %d, got %v", forbiddenID, err)
		}
	}

	// 2c. GET /v1/agents/paths forbids ?device=studio and scopes default query to office only.
	if err := client.Call(srv.URL, http.MethodGet, "/v1/agents/paths?device=studio", nil, 5*time.Second, nil, nil); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("expected 403 for GET /v1/agents/paths?device=studio, got %v", err)
	}
	var pathsRes struct {
		Paths      []agents.TrackedPath `json:"paths"`
		Repos      []string             `json:"repos"`
		Workspaces map[string][]string  `json:"workspaces"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/agents/paths", nil, 5*time.Second, nil, &pathsRes); err != nil {
		t.Fatalf("GET /v1/agents/paths failed: %v", err)
	}
	if len(pathsRes.Paths) == 0 {
		t.Fatal("expected office paths, got none")
	}
	for _, p := range pathsRes.Paths {
		if p.Device != "office" || strings.Contains(p.Path, "/Users/stu") {
			t.Fatalf("expected only office paths, got %+v", pathsRes.Paths)
		}
	}
	if len(pathsRes.Repos) != 1 || pathsRes.Repos[0] != "fleet" {
		t.Fatalf("expected only office repos, got %+v", pathsRes.Repos)
	}
	if _, hasStudioWS := pathsRes.Workspaces["studio"]; hasStudioWS {
		t.Fatalf("expected studio workspaces excluded, got %+v", pathsRes.Workspaces)
	}

	// 2d. GET /v1/providers returns only office for managed caller.
	var provRes core.ProvidersResult
	if err := client.Call(srv.URL, http.MethodGet, "/v1/providers", nil, 5*time.Second, nil, &provRes); err != nil {
		t.Fatalf("GET /v1/providers failed: %v", err)
	}
	if len(provRes.Nodes) != 1 || provRes.Nodes[0].Device != "office" {
		t.Fatalf("expected only office node in /v1/providers, got %+v", provRes.Nodes)
	}
	if _, hasStudioCfg := provRes.Config.Devices["studio"]; hasStudioCfg {
		t.Fatalf("expected studio excluded from Config.Devices, got %+v", provRes.Config.Devices)
	}
	if len(provRes.Config.DefaultDevices) != 1 || provRes.Config.DefaultDevices[0] != "office" {
		t.Fatalf("expected only office in DefaultDevices, got %+v", provRes.Config.DefaultDevices)
	}

	// Admin still sees both devices in /v1/providers, /v1/memory/scopes, and /v1/memory/proposals.
	f.IdentifyOverride = nil
	if err := client.Call(srv.URL, http.MethodGet, "/v1/providers", nil, 5*time.Second, nil, &provRes); err != nil {
		t.Fatal(err)
	}
	if len(provRes.Nodes) < 2 {
		t.Fatalf("expected admin to see all nodes, got %+v", provRes.Nodes)
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/memory/proposals", nil, 5*time.Second, nil, &propsRes); err != nil {
		t.Fatal(err)
	}
	if len(propsRes.Proposals) != 3 {
		t.Fatalf("expected admin to see all 3 proposals, got %d", len(propsRes.Proposals))
	}
	_ = studio
}

func TestHardenedOriginLoggingBodyLimitAndAssetETag(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")
	f.EdgeToken = "edge-secret-token"
	domain := "home.example.com"
	h := NewHandler(f, true)

	// 1. checkBrowserOrigin trusts X-Forwarded-Proto: https ONLY when viaEdge == true.
	reqNonEdge := httptest.NewRequest(http.MethodPost, "http://"+domain+"/v1/usage", strings.NewReader(`{"harness":"claude"}`))
	reqNonEdge.RemoteAddr = "127.0.0.1:1234"
	reqNonEdge.Host = domain
	reqNonEdge.Header.Set("Origin", "https://"+domain)
	if err := checkBrowserOrigin(reqNonEdge, f, false); err == nil {
		t.Fatal("expected checkBrowserOrigin with viaEdge=false and https Origin on plain HTTP to fail")
	}
	reqNonEdgeSpoof := httptest.NewRequest(http.MethodPost, "http://"+domain+"/v1/usage", nil)
	reqNonEdgeSpoof.Host = domain
	reqNonEdgeSpoof.Header.Set("Origin", "https://"+domain)
	reqNonEdgeSpoof.Header.Set("X-Forwarded-Proto", "https")
	if err := checkBrowserOrigin(reqNonEdgeSpoof, f, false); err == nil {
		t.Fatal("expected spoofed X-Forwarded-Proto with viaEdge=false to be ignored and blocked")
	}
	if err := checkBrowserOrigin(reqNonEdgeSpoof, f, true); err != nil {
		t.Fatalf("expected viaEdge=true with X-Forwarded-Proto: https and matching Origin to pass, got %v", err)
	}

	// End-to-end check: edge proxy headers + Origin: https://... succeeds.
	reqEdge := httptest.NewRequest(http.MethodGet, "/v1/overview", nil)
	reqEdge.RemoteAddr = "127.0.0.1:54321"
	reqEdge.Host = "127.0.0.1"
	reqEdge.Header.Set(tlsdns.HeaderEdgeToken, f.EdgeToken)
	reqEdge.Header.Set(tlsdns.HeaderClientIP, office.IP)
	reqEdge.Header.Set("X-Forwarded-Proto", "https")
	reqEdge.Header.Set("Origin", "https://127.0.0.1")
	recEdge := httptest.NewRecorder()
	h.ServeHTTP(recEdge, reqEdge)
	if recEdge.Code != http.StatusOK {
		t.Fatalf("expected 200 for viaEdge https Origin, got %d: %s", recEdge.Code, recEdge.Body.String())
	}

	// 2. makeAuthRoute scrubs sensitive query parameters from logs.
	u, _ := url.Parse("/v1/assistant/mcp/oauth/callback?code=sec123&state=st456&token=tok789&access_token=at000&os=darwin")
	redacted := redactedRequestURI(u)
	for _, secret := range []string{"sec123", "st456", "tok789", "at000"} {
		if strings.Contains(redacted, secret) {
			t.Fatalf("expected %q scrubbed from %q", secret, redacted)
		}
	}
	if !strings.Contains(redacted, "os=darwin") || !strings.Contains(redacted, "code=REDACTED") {
		t.Fatalf("unexpected redacted URI: %q", redacted)
	}

	// Capture stderr from non-quiet handler to verify request log uses redacted URI.
	var logBuf bytes.Buffer
	noisyHandler := NewHandler(f, false, &logBuf)
	reqLog := httptest.NewRequest(http.MethodGet, "/v1/sync?token=topsecret123&os=darwin", nil)
	reqLog.RemoteAddr = "127.0.0.1:1111"
	noisyHandler.ServeHTTP(httptest.NewRecorder(), reqLog)
	logged := logBuf.String()
	if strings.Contains(logged, "topsecret123") || !strings.Contains(logged, "token=REDACTED") {
		t.Fatalf("expected token scrubbed from stderr log, got %q", logged)
	}

	// 3. readJSONBodyLimit enforces MaxBytesReader and returns 413 even when ContentLength is -1 (chunked/unknown).
	bigBody := fmt.Sprintf(`{"data":%q}`, strings.Repeat("a", 200))
	reqChunked := httptest.NewRequest(http.MethodPost, "/v1/usage", strings.NewReader(bigBody))
	reqChunked.ContentLength = -1
	reqChunked.Header.Set("Content-Type", "application/json")
	var dst map[string]any
	errLimit := readJSONBodyLimit(httptest.NewRecorder(), reqChunked, &dst, 64)
	var fe *core.FleetError
	if !errors.As(errLimit, &fe) || fe.HTTPStatus() != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 FleetError for oversized unknown-length JSON, got %v", errLimit)
	}

	// End-to-end chunked oversized request over HTTP server returns 413.
	prBody, pwBody := io.Pipe()
	go func() {
		_, _ = pwBody.Write([]byte(`{"harness":"claude","padding":"`))
		_, _ = pwBody.Write(bytes.Repeat([]byte("x"), MaxBody+64))
		_, _ = pwBody.Write([]byte(`"}`))
		_ = pwBody.Close()
	}()
	httpReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/usage", prBody)
	httpReq.Header.Set("Content-Type", "application/json")
	resp413, err := srv.Client().Do(httpReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp413.Body.Close()
	if resp413.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected HTTP 413 on streamed oversized body, got %d", resp413.StatusCode)
	}

	// 4. serveEmbeddedAsset sets ETag and returns 304 Not Modified on matching If-None-Match.
	stRoot, _, rootBody := doRawReq(t, srv.URL+"/", http.MethodGet, "", nil, "")
	if stRoot != http.StatusOK || len(rootBody) == 0 {
		t.Fatalf("expected 200 for /, got %d", stRoot)
	}
	jsPath, _ := extractEmbeddedAssets(t, string(rootBody))
	st, hdr, body := doRawReq(t, srv.URL+jsPath, http.MethodGet, "", nil, "")
	if st != http.StatusOK || len(body) == 0 {
		t.Fatalf("expected 200 with body for %s, got %d", jsPath, st)
	}
	etag := hdr.Get("ETag")
	if etag == "" {
		t.Fatalf("expected ETag header on %s", jsPath)
	}
	for _, inm := range []string{etag, "W/" + etag, `"other", ` + etag} {
		st304, hdr304, body304 := doRawReq(t, srv.URL+jsPath, http.MethodGet, "", map[string]string{"If-None-Match": inm}, "")
		if st304 != http.StatusNotModified || len(body304) != 0 || hdr304.Get("ETag") != etag {
			t.Fatalf("If-None-Match=%q expected 304 empty body + ETag %q, got status=%d len=%d etag=%q", inm, etag, st304, len(body304), hdr304.Get("ETag"))
		}
	}
	st404, _, _ := doRawReq(t, srv.URL+"/assets/does-not-exist.js", http.MethodGet, "", nil, "")
	if st404 != http.StatusNotFound {
		t.Fatalf("expected 404 for missing asset, got %d", st404)
	}
}

func TestNodeWSPreHelloCapAndTimeout(t *testing.T) {
	t.Parallel()
	f, _, _ := setupTestServer(t)
	mux := http.NewServeMux()
	route := makeAuthRoute(f, true, nil)
	registerNodeWSRouteWithConfig(mux, f, nil, route, nodeWSConfig{
		maxPreHello:     2,
		preHelloTimeout: 100 * time.Millisecond,
		pingInterval:    defaultNodeWSPingInterval,
		pongTimeout:     defaultNodeWSPongTimeout,
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/node/ws"

	// 1. Open 2 connections without sending hello -> 3rd connection is rejected with 503.
	c1, err := ws.DialWS(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatalf("dial c1: %v", err)
	}
	defer func() { _ = c1.Close() }()
	c2, err := ws.DialWS(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatalf("dial c2: %v", err)
	}
	defer func() { _ = c2.Close() }()

	resp3, err := srv.Client().Get(srv.URL + "/v1/node/ws")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp3.Body.Close()
	if resp3.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when pre-hello cap (2) is reached, got %d", resp3.StatusCode)
	}

	// 2. Sending hello on c1 frees its pre-hello slot immediately and keeps c1 alive past preHelloTimeout.
	helloRaw, _ := json.Marshal(agents.NodeFrame{
		Type:  "hello",
		Hello: &agents.NodeHello{Device: "lighthouse", Version: "1.0"},
	})
	if err := c1.WriteText(helloRaw); err != nil {
		t.Fatalf("c1 write hello: %v", err)
	}

	// Poll briefly for server to process hello and release slot, then c3 can connect!
	var c3 *ws.WSConn
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		c3, err = ws.DialWS(t.Context(), wsURL, nil)
		if err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("expected pre-hello slot freed after c1 hello, got dial error: %v", err)
	}
	defer func() { _ = c3.Close() }()

	// 3. c2 never sends hello -> server closes c2 after ~100ms preHelloTimeout.
	readDone := make(chan error, 1)
	go func() {
		_, rErr := c2.ReadText(t.Context())
		readDone <- rErr
	}()
	select {
	case rErr := <-readDone:
		if rErr == nil {
			t.Fatal("expected c2 read error after pre-hello timeout")
		}
	case <-time.After(time.Second):
		t.Fatal("expected c2 to be closed after pre-hello timeout")
	}

	// 4. c1 (which completed hello) remains open past preHelloTimeout and accepts heartbeat frames.
	time.Sleep(150 * time.Millisecond)
	hbRaw, _ := json.Marshal(agents.NodeFrame{
		Type:      "heartbeat",
		Heartbeat: &agents.NodeHeartbeat{RawIDs: []string{}},
	})
	if err := c1.WriteText(hbRaw); err != nil {
		t.Fatalf("expected authenticated c1 to stay open past pre-hello timeout, got write err: %v", err)
	}
}

func TestNodeWSFailClosedNonHelloPongRevokeAndShutdown(t *testing.T) {
	t.Parallel()
	f, _, tmp := setupTestServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")

	// 1. Fail closed when bundleFn returns an error (welcome keeps hashes/false, pushNodeSync skips).
	bundleErr := errors.New("bundle backend down")
	failingBundle := func(context.Context, []string, bool) (NodeBundleResult, error) {
		return NodeBundleResult{}, bundleErr
	}
	w := buildNodeWelcome(t.Context(), f, failingBundle, office, agents.NodeHello{
		Device:            "office",
		SkillManifestHash: "keep-skill-hash",
		CatalogHash:       "keep-catalog-hash",
	})
	if w.SkillsChanged || w.CatalogChanged || len(w.Skills) != 0 || len(w.Tools) != 0 {
		t.Fatalf("expected buildNodeWelcome fail-closed, got %+v", w)
	}
	if w.SkillManifestHash != "keep-skill-hash" || w.CatalogHash != "keep-catalog-hash" {
		t.Fatalf("expected existing hashes preserved on bundle error, got %+v", w)
	}

	mux := http.NewServeMux()
	route := makeAuthRoute(f, true, nil)
	var wsWG sync.WaitGroup
	registerNodeWSRouteWithConfig(mux, f, failingBundle, route, nodeWSConfig{
		maxPreHello:     8,
		preHelloTimeout: time.Second,
		pingInterval:    5 * time.Second,
		pongTimeout:     110 * time.Millisecond,
		wsWG:            &wsWG,
	})
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srvCtx, cancelSrv := context.WithCancel(t.Context())
	defer cancelSrv()
	httpSrv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = serveMultiUntilCanceled(srvCtx, httpSrv, []net.Listener{ln}) }()
	wsURL := "ws://" + ln.Addr().String() + "/v1/node/ws"

	// 2. Non-hello frame before hello is rejected (server closes connection immediately).
	preConn, err := ws.DialWS(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatalf("dial preConn: %v", err)
	}
	hbRaw, _ := json.Marshal(agents.NodeFrame{Type: "heartbeat", Heartbeat: &agents.NodeHeartbeat{}})
	_ = preConn.WriteText(hbRaw)
	if _, rErr := preConn.ReadText(t.Context()); rErr == nil {
		t.Fatal("expected pre-hello heartbeat frame to close connection")
	}
	_ = preConn.Close()

	// 3. Connect with valid hello -> pushNodeSync skips empty deltas -> pong timeout drops idle peer.
	c1, err := ws.DialWS(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatalf("dial c1: %v", err)
	}
	defer func() { _ = c1.Close() }()
	helloRaw, _ := json.Marshal(agents.NodeFrame{
		Type:  "hello",
		Hello: &agents.NodeHello{Device: "lighthouse"},
	})
	if err := c1.WriteText(helloRaw); err != nil {
		t.Fatal(err)
	}
	wFrame := readWSFrameMatching(t, c1, func(fr agents.NodeFrame) bool { return fr.Type == "welcome" })
	if wFrame.Welcome == nil || wFrame.Welcome.SkillsChanged || wFrame.Welcome.CatalogChanged {
		t.Fatalf("expected welcome with fail-closed changed=false, got %+v", wFrame.Welcome)
	}
	pushNodeSync(t.Context(), f, failingBundle, "lighthouse")
	// Peer sends no pongs -> pongTimeout fires and disconnects c1.
	if _, rErr := c1.ReadText(t.Context()); rErr == nil {
		t.Fatal("expected c1 closed on pong timeout")
	}

	// 4. Revoke disconnects active managed node connection via fleet.Broker.Disconnect.
	f.IdentifyOverride = func(string) *registry.Device { return office }
	cRev, err := ws.DialWS(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatalf("dial cRev: %v", err)
	}
	defer func() { _ = cRev.Close() }()
	helloOffice, _ := json.Marshal(agents.NodeFrame{
		Type:  "hello",
		Hello: &agents.NodeHello{Device: "office"},
	})
	if err := cRev.WriteText(helloOffice); err != nil {
		t.Fatal(err)
	}
	_ = readWSFrameMatching(t, cRev, func(fr agents.NodeFrame) bool { return fr.Type == "welcome" })
	if !f.Broker.IsOnline("office") {
		t.Fatal("expected office online before Revoke")
	}
	if err := f.Revoke("office"); err != nil {
		t.Fatalf("Revoke failed: %v", err)
	}
	if f.Broker.IsOnline("office") {
		t.Fatal("expected office disconnected from Broker after Revoke")
	}
	if _, rErr := cRev.ReadText(t.Context()); rErr == nil {
		t.Fatal("expected revoked node WS connection closed immediately")
	}

	// 5. Active hijacked WS connection exits via BaseContext and finishes wsWG on shutdown.
	f.IdentifyOverride = nil
	cShut, err := ws.DialWS(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatalf("dial cShut: %v", err)
	}
	defer func() { _ = cShut.Close() }()
	if err := cShut.WriteText(helloRaw); err != nil {
		t.Fatal(err)
	}
	_ = readWSFrameMatching(t, cShut, func(fr agents.NodeFrame) bool { return fr.Type == "welcome" })

	cancelSrv()
	wgDone := make(chan struct{})
	go func() {
		wsWG.Wait()
		close(wgDone)
	}()
	select {
	case <-wgDone:
	case <-time.After(3 * time.Second):
		t.Fatal("wsWG did not drain active hijacked WS handlers on server shutdown")
	}
}

func TestNodeWSReconnectClearsNodeDisconnectedHealthAndEmitsRecovered(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	pubFile := filepath.Join(tmp, "lighthouse.pub")
	if err := pki.Keygen(filepath.Join(tmp, "lighthouse.key"), pubFile); err != nil {
		t.Fatal(err)
	}
	lhPub, err := os.ReadFile(pubFile)
	if err != nil {
		t.Fatal(err)
	}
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
	mbp := &registry.Device{Name: "mbp", IP: "10.213.0.2", Kind: "mac", Grp: "managed"}
	f.IdentifyOverride = func(string) *registry.Device { return mbp }

	if _, err := f.Agents.UpsertDeviceHealth(agents.DeviceHealthReport{
		Device: "mbp",
		Issues: []agents.HealthIssue{{
			Code:     "node_disconnected",
			Severity: "warn",
			Feature:  "node",
			Summary:  "fleet-node is running locally but disconnected from lighthouse WebSocket",
		}},
	}); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	route := makeAuthRoute(f, true, nil)
	var wsWG sync.WaitGroup
	registerNodeWSRouteWithConfig(mux, f, nil, route, nodeWSConfig{
		maxPreHello:     4,
		preHelloTimeout: time.Second,
		pingInterval:    5 * time.Second,
		pongTimeout:     time.Second,
		wsWG:            &wsWG,
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/node/ws"
	conn, err := ws.DialWS(t.Context(), wsURL, nil)
	if err != nil {
		t.Fatalf("dial node ws: %v", err)
	}
	defer func() { _ = conn.Close() }()

	helloRaw, _ := json.Marshal(agents.NodeFrame{
		Type:  "hello",
		Hello: &agents.NodeHello{Device: "mbp", Version: "1.0"},
	})
	if err := conn.WriteText(helloRaw); err != nil {
		t.Fatal(err)
	}
	_ = readWSFrameMatching(t, conn, func(fr agents.NodeFrame) bool { return fr.Type == "welcome" })

	rep, err := f.Agents.GetDeviceHealth("mbp")
	if err != nil || rep == nil || rep.Status != "ok" || len(rep.Issues) != 0 {
		t.Fatalf("expected mbp device_health cleared to ok on WS hello, got %+v err=%v", rep, err)
	}
	recEvs, err := f.Events.List(events.Filter{TypePrefix: "infra.device_recovered", Subject: "device:mbp", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(recEvs) != 1 || recEvs[0].Actor != "mbp" {
		t.Fatalf("expected 1 infra.device_recovered event for mbp on WS reconnect, got %+v", recEvs)
	}
}
