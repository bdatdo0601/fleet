package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/memory"
	"github.com/bdatdo0601/fleet/internal/pki"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const testPassphrase = "correct horse battery staple"

func haveNebula(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("nebula"); err != nil {
		t.Skip("nebula not installed")
	}
	if _, err := exec.LookPath("nebula-cert"); err != nil {
		t.Skip("nebula-cert not installed")
	}
}

func makeKeypair(t *testing.T, dir, name string) (string, string) {
	t.Helper()
	key := filepath.Join(dir, name+".key")
	pub := filepath.Join(dir, name+".pub")
	if err := pki.Keygen(key, pub); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(pub)
	if err != nil {
		t.Fatal(err)
	}
	return key, string(b)
}

func runNebulaTest(t *testing.T, cfg, pkiDir, ca, cert, keyPath string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(pkiDir, "ca.crt"), []byte(ca), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkiDir, "host.crt"), []byte(cert), 0o644); err != nil {
		t.Fatal(err)
	}
	keyBytes, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkiDir, "host.key"), keyBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(pkiDir, "config.yml")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("nebula", "-test", "-config", cfgPath).CombinedOutput()
	if err != nil {
		t.Fatalf("nebula -test failed: %v\n%s", err, string(out))
	}
}

var (
	coreTemplateOnce sync.Once
	coreTemplateDir  string
	coreTemplateErr  error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if coreTemplateDir != "" {
		_ = os.RemoveAll(coreTemplateDir)
	}
	os.Exit(code)
}

func initCoreTemplateState(t *testing.T) string {
	t.Helper()
	coreTemplateOnce.Do(func() {
		dir, err := os.MkdirTemp("", "fleet-core-tmpl-*")
		if err != nil {
			coreTemplateErr = err
			return
		}
		key := filepath.Join(dir, "lighthouse.key")
		pub := filepath.Join(dir, "lighthouse.pub")
		if err := pki.Keygen(key, pub); err != nil {
			coreTemplateErr = err
			return
		}
		pubBytes, err := os.ReadFile(pub)
		if err != nil {
			coreTemplateErr = err
			return
		}
		f, err := Initialize(InitOpts{
			Root:             filepath.Join(dir, "state"),
			Host:             "home.example.com",
			Port:             443,
			LanIP:            "192.168.1.50",
			Passphrase:       testPassphrase,
			LighthousePubkey: string(pubBytes),
		})
		if err != nil {
			coreTemplateErr = err
			return
		}
		_ = f.Close()
		coreTemplateDir = dir
	})
	if coreTemplateErr != nil {
		t.Fatalf("init core template state: %v", coreTemplateErr)
	}
	return coreTemplateDir
}

func copyCoreDir(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, ent := range entries {
		sp := filepath.Join(src, ent.Name())
		dp := filepath.Join(dst, ent.Name())
		if ent.IsDir() {
			copyCoreDir(t, sp, dp)
			continue
		}
		data, err := os.ReadFile(sp)
		if err != nil {
			t.Fatal(err)
		}
		info, err := ent.Info()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dp, data, info.Mode().Perm()); err != nil {
			t.Fatal(err)
		}
	}
}

func newTestFleet(t *testing.T) (*Fleet, string, string) {
	t.Helper()
	tmpl := initCoreTemplateState(t)
	tmp := t.TempDir()
	copyCoreDir(t, tmpl, tmp)
	pkiDir := filepath.Join(tmp, "etc")
	if err := os.MkdirAll(pkiDir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLEET_NEBULA_ETC", pkiDir)
	t.Setenv("FLEET_API_PORT", "7443")

	f, err := Open(filepath.Join(tmp, "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f, tmp, filepath.Join(tmp, "lighthouse.key")
}

func TestInitializeAndRefuseTwice(t *testing.T) {
	haveNebula(t)
	f, tmp, lhKey := newTestFleet(t)

	lh, err := f.Registry.Lighthouse()
	if err != nil || lh == nil {
		t.Fatalf("missing lighthouse: %v", err)
	}
	if lh.Name != "lighthouse" || lh.IP != "10.213.0.1" || lh.Grp != "lighthouse" {
		t.Fatalf("unexpected lighthouse: %+v", lh)
	}
	st, err := os.Stat(filepath.Join(tmp, "state"))
	if err != nil || st.Mode().Perm() != 0o700 {
		t.Fatalf("expected 0700 state dir, got %v %v", st.Mode().Perm(), err)
	}
	kst, err := os.Stat(filepath.Join(tmp, "state", "ca.key"))
	if err != nil || kst.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 ca.key, got %v %v", kst.Mode().Perm(), err)
	}
	keyText, _ := os.ReadFile(filepath.Join(tmp, "state", "ca.key"))
	if !strings.Contains(string(keyText), "ENCRYPTED") {
		t.Fatalf("expected encrypted ca.key")
	}

	if _, err := Initialize(InitOpts{
		Root:             filepath.Join(tmp, "state"),
		Host:             "x",
		Port:             1,
		Passphrase:       testPassphrase,
		LighthousePubkey: lh.Pubkey,
	}); err == nil {
		t.Fatal("expected Initialize to refuse twice")
	}

	cfg, err := f.ConfigFor(lh)
	if err != nil || cfg == nil {
		t.Fatal(err)
	}
	caPEM, _ := f.CAPem()
	runNebulaTest(t, *cfg, filepath.Join(tmp, "etc"), caPEM, lh.Cert, lhKey)
	if !strings.Contains(*cfg, "port: 7443") {
		t.Fatalf("expected port: 7443 in lighthouse config")
	}
}

func TestInitializeCustomNameAndValidation(t *testing.T) {
	haveNebula(t)
	tmp := t.TempDir()
	_, pub := makeKeypair(t, tmp, "home-hub")
	if _, err := Initialize(InitOpts{
		Root:             filepath.Join(tmp, "bad"),
		Name:             "Bad Name!",
		Host:             "home.example.com",
		Port:             443,
		Passphrase:       testPassphrase,
		LighthousePubkey: pub,
	}); err == nil || !strings.Contains(err.Error(), "invalid lighthouse name") {
		t.Fatalf("expected invalid lighthouse name error, got %v", err)
	}

	f, err := Initialize(InitOpts{
		Root:             filepath.Join(tmp, "state"),
		Name:             "home-hub",
		Host:             "home.example.com",
		Port:             443,
		Passphrase:       testPassphrase,
		LighthousePubkey: pub,
	})
	if err != nil {
		t.Fatalf("Initialize custom name failed: %v", err)
	}
	defer func() { _ = f.Close() }()
	lh, err := f.Registry.Lighthouse()
	if err != nil || lh == nil || lh.Name != "home-hub" {
		t.Fatalf("expected lighthouse named home-hub, got %+v (%v)", lh, err)
	}
}

func TestApproveRevokeSetGroupIdentifyAndNumericIPSort(t *testing.T) {
	haveNebula(t)
	f, tmp, _ := newTestFleet(t)
	pkiDir := filepath.Join(tmp, "etc")

	lapKey, lapPub := makeKeypair(t, tmp, "laptop")
	resp, err := f.Approve(ApproveOpts{
		Name: "laptop", Pubkey: lapPub, Kind: "mac", Group: "admin", Passphrase: testPassphrase,
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.IP != "10.213.0.2" {
		t.Fatalf("expected 10.213.0.2, got %s", resp.IP)
	}
	meta, err := pki.Info(resp.Cert)
	if err != nil {
		t.Fatal(err)
	}
	if len(meta.Groups) != 1 || meta.Groups[0] != "admin" || len(meta.Networks) != 1 || meta.Networks[0] != "10.213.0.2/16" {
		t.Fatalf("unexpected cert meta: %+v", meta)
	}
	if err := pki.Verify(resp.CA, resp.Cert); err != nil {
		t.Fatal(err)
	}
	if resp.API != "http://10.213.0.1:7443" {
		t.Fatalf("unexpected api: %s", resp.API)
	}
	runNebulaTest(t, *resp.Config, pkiDir, resp.CA, resp.Cert, lapKey)

	_, offPub := makeKeypair(t, tmp, "office")
	offResp, err := f.Approve(ApproveOpts{
		Name: "office", Pubkey: offPub, Kind: "mac", Group: "managed", Passphrase: testPassphrase,
	})
	if err != nil || offResp.IP != "10.213.0.3" {
		t.Fatalf("unexpected office resp: %+v, err=%v", offResp, err)
	}

	// Duplicate without --replace returns 409
	_, err = f.Approve(ApproveOpts{Name: "laptop", Pubkey: lapPub, Kind: "mac", Group: "admin", Passphrase: testPassphrase})
	if fe, ok := errors.AsType[*FleetError](err); !ok || fe.Status != 409 {
		t.Fatalf("expected 409 FleetError, got %v", err)
	}
	second, err := f.Approve(ApproveOpts{
		Name: "laptop", Pubkey: lapPub, Kind: "mac", Group: "admin", Passphrase: testPassphrase, Replace: true,
	})
	if err != nil || second.IP != resp.IP {
		t.Fatalf("replace failed: %+v, %v", second, err)
	}
	bl, _ := f.Registry.Blocklist()
	if len(bl) == 0 || bl[0] != meta.Fingerprint {
		t.Fatalf("expected old fingerprint %s in blocklist %v", meta.Fingerprint, bl)
	}

	// Wrong passphrase returns 401 and does not register
	_, badPub := makeKeypair(t, tmp, "x")
	_, err = f.Approve(ApproveOpts{Name: "x", Pubkey: badPub, Kind: "mac", Group: "admin", Passphrase: "nope"})
	if fe, ok := errors.AsType[*FleetError](err); !ok || fe.Status != 401 || !strings.Contains(fe.Msg, "wrong CA passphrase") {
		t.Fatalf("expected 401 wrong passphrase, got %v", err)
	}
	if dev, _ := f.Registry.Get("x"); dev != nil {
		t.Fatalf("failed signing should not register device")
	}

	// Mobile cert
	_, phPub := makeKeypair(t, tmp, "phone")
	phResp, err := f.Approve(ApproveOpts{
		Name: "phone", Pubkey: phPub, Kind: "mobile", Group: "admin", Passphrase: testPassphrase,
	})
	if err != nil || phResp.Config != nil || phResp.Lighthouse == nil || phResp.Lighthouse.Address != "home.example.com:443" {
		t.Fatalf("unexpected mobile resp: %+v, %v", phResp, err)
	}
	hrs, err := pki.HoursUntil(phResp.NotAfter)
	if err != nil || hrs < 8750 || hrs > 8761 {
		t.Fatalf("unexpected mobile cert hours: %d, %v", hrs, err)
	}

	// Identify
	if d, _ := f.Identify("127.0.0.1"); d == nil || d.Name != "lighthouse" {
		t.Fatalf("expected lighthouse on loopback")
	}
	if d, _ := f.Identify("10.213.0.2"); d == nil || d.Name != "laptop" || !IsAdmin(d) {
		t.Fatalf("expected admin laptop")
	}
	if d, _ := f.Identify("10.213.0.3"); d == nil || d.Name != "office" || IsAdmin(d) {
		t.Fatalf("expected managed office")
	}
	if d, _ := f.Identify("10.213.9.9"); d != nil {
		t.Fatalf("unexpected unregistered device: %+v", d)
	}
	if d, _ := f.Identify("192.168.1.20"); d != nil {
		t.Fatalf("unexpected LAN IP match: %+v", d)
	}
	if err := f.Revoke("office"); err != nil {
		t.Fatal(err)
	}
	if d, _ := f.Identify("10.213.0.3"); d != nil {
		t.Fatalf("revoked device should not identify")
	}

	// SetGroup
	sgResp, err := f.SetGroup("laptop", "managed", testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	sgMeta, _ := pki.Info(sgResp.Cert)
	if len(sgMeta.Groups) != 1 || sgMeta.Groups[0] != "managed" {
		t.Fatalf("expected managed group, got %v", sgMeta.Groups)
	}
}

type fakeCoreNodeConn struct {
	broker  *agents.NodeBroker
	handler func(agents.RPCRequest) agents.RPCResponse
}

func (c *fakeCoreNodeConn) WriteText(data []byte) error {
	var f agents.NodeFrame
	if json.Unmarshal(data, &f) == nil && f.Type == "rpc_req" && f.RPCReq != nil && c.handler != nil {
		go func(req agents.RPCRequest) {
			resp := c.handler(req)
			resp.ID = req.ID
			c.broker.HandleRPCResponse(resp)
		}(*f.RPCReq)
	}
	return nil
}

func (c *fakeCoreNodeConn) Close() error { return nil }

func TestSpawnAgentLighthouseDefaultsRepoToHomeAndFailsFastOffline(t *testing.T) {
	f, _, _ := newTestFleet(t)

	// Offline target fails fast with device_offline.
	if _, err := f.SpawnAgent(context.Background(), InternalAdminCaller(), SpawnAgentRequest{
		Device: "lighthouse",
		Prompt: "install uv",
	}); err == nil {
		t.Fatal("expected device_offline error when node disconnected")
	} else if capErr, ok := errors.AsType[*agents.CapabilityError](err); !ok || capErr.Code != agents.ErrCodeDeviceOffline {
		t.Fatalf("expected device_offline CapabilityError, got %T %v", err, err)
	}

	// Register mock connected lighthouse node and verify default harness=agy, backend=app, repo=~.
	f.Broker.Register("lighthouse", &fakeCoreNodeConn{
		broker: f.Broker,
		handler: func(req agents.RPCRequest) agents.RPCResponse {
			var p agents.NodeSpawnParams
			_ = json.Unmarshal(req.Params, &p)
			res, _ := json.Marshal(agents.NodeSpawnResult{
				Backend: p.Backend,
				RawID:   "conv-lh-1",
				Name:    p.Name,
				Session: &agents.SessionSnapshot{
					Harness: p.Harness, Backend: p.Backend, RawID: "conv-lh-1",
					CWD: p.RepoPath, Name: p.Name, ExplicitName: true, State: "working",
				},
			})
			return agents.RPCResponse{Result: res}
		},
	}, agents.NodeHello{Device: "lighthouse", Providers: agents.DefaultProviderProfiles()})

	res, err := f.SpawnAgent(context.Background(), InternalAdminCaller(), SpawnAgentRequest{
		Device: "lighthouse",
		Prompt: "install uv",
	})
	if err != nil {
		t.Fatalf("SpawnAgent on lighthouse failed: %v", err)
	}
	if res.TargetDevice != "lighthouse" || res.Harness != "agy" || res.Backend != "app" || res.RepoPath != "~" {
		t.Fatalf("expected TargetDevice=lighthouse Harness=agy Backend=app RepoPath=~, got %+v", res)
	}
	if list, err := f.Agents.ListPaths("lighthouse", ""); err != nil || len(list) != 0 {
		t.Fatalf("expected ~ not recorded as project repo path, got %+v (err=%v)", list, err)
	}
	if _, err := f.SpawnAgent(context.Background(), InternalAdminCaller(), SpawnAgentRequest{
		Device: "laptop",
		Prompt: "fix bug",
	}); err == nil || !strings.Contains(err.Error(), "unknown harness") {
		t.Fatalf("expected unknown harness error on non-lighthouse device with empty harness, got %v", err)
	}
}

func TestSpawnAndKillAgentAuthBoundaries(t *testing.T) {
	f, tmp, _ := newTestFleet(t)

	_, lapPub := makeKeypair(t, tmp, "laptop")
	if _, err := f.Approve(ApproveOpts{
		Name: "laptop", Pubkey: lapPub, Kind: "mac", Group: "managed", Passphrase: testPassphrase,
	}); err != nil {
		t.Fatal(err)
	}
	_, officePub := makeKeypair(t, tmp, "office")
	if _, err := f.Approve(ApproveOpts{
		Name: "office", Pubkey: officePub, Kind: "mac", Group: "managed", Passphrase: testPassphrase,
	}); err != nil {
		t.Fatal(err)
	}

	// nil caller must fail closed for both SpawnAgent and KillAgent.
	if _, err := f.SpawnAgent(context.Background(), nil, SpawnAgentRequest{
		Harness: "claude", Device: "lighthouse", Prompt: "hi",
	}); err == nil {
		t.Fatal("expected SpawnAgent with nil caller to fail")
	} else if fe, ok := errors.AsType[*FleetError](err); !ok || fe.Status != 401 {
		t.Fatalf("expected 401 FleetError, got %v", err)
	}
	if _, err := f.KillAgent(nil, "some-session"); err == nil {
		t.Fatal("expected KillAgent with nil caller to fail")
	} else if fe, ok := errors.AsType[*FleetError](err); !ok || fe.Status != 401 {
		t.Fatalf("expected 401 FleetError, got %v", err)
	}

	// Non-admin cross-device SpawnAgent fails closed with 403.
	laptopDev := &registry.Device{Name: "laptop", Grp: "managed"}
	if _, err := f.SpawnAgent(context.Background(), laptopDev, SpawnAgentRequest{
		Harness: "claude", Device: "office", Prompt: "hi",
	}); err == nil {
		t.Fatal("expected non-admin cross-device SpawnAgent to fail")
	} else if fe, ok := errors.AsType[*FleetError](err); !ok || fe.Status != 403 {
		t.Fatalf("expected 403 FleetError, got %v", err)
	}

	// Register a session on office and verify non-admin laptop cannot kill it.
	sess, err := f.Agents.ApplyNodeEvent("office", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "claude",
			RawID:   "sess1",
			State:   "working",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.KillAgent(laptopDev, sess.SessionID); err == nil {
		t.Fatal("expected non-admin cross-device KillAgent to fail")
	} else if fe, ok := errors.AsType[*FleetError](err); !ok || fe.Status != 403 {
		t.Fatalf("expected 403 FleetError, got %v", err)
	}

	// IPv4-mapped IPv6 addresses should unmap and identify properly.
	if d, err := f.Identify("::ffff:127.0.0.1"); err != nil || d == nil || d.Name != "lighthouse" {
		t.Fatalf("expected loopback v4-mapped IPv6 to identify lighthouse, got %+v err=%v", d, err)
	}
	if d, err := f.Identify("::ffff:10.213.0.2"); err != nil || d == nil || d.Name != "laptop" {
		t.Fatalf("expected mesh v4-mapped IPv6 to identify laptop, got %+v err=%v", d, err)
	}
}

func TestInitializeCleansUpPartialFilesOnFailure(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "state")
	// Invalid pubkey causes f.sign inside Initialize to fail after CA and DBs were created.
	if _, err := Initialize(InitOpts{
		Root:             root,
		Host:             "home.example.com",
		Port:             443,
		Passphrase:       testPassphrase,
		LighthousePubkey: "not-a-valid-pubkey",
	}); err == nil {
		t.Fatal("expected Initialize to fail with invalid pubkey")
	}
	for _, name := range []string{"ca.key", "ca.crt", "fleet.db", "agents.db", "events.db", "memory.db", "assistant.db"} {
		if _, err := os.Stat(filepath.Join(root, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s to be cleaned up after failed Initialize, stat err=%v", name, err)
		}
	}
}

func TestSpawnAgentDefaultsOmittedRepoToDedicatedWorkspaceFolder(t *testing.T) {
	f, tmp, _ := newTestFleet(t)

	_, lapPub := makeKeypair(t, tmp, "laptop")
	if _, err := f.Approve(ApproveOpts{
		Name: "laptop", Pubkey: lapPub, Kind: "mac", Group: "managed", Passphrase: testPassphrase,
	}); err != nil {
		t.Fatal(err)
	}
	_, officePub := makeKeypair(t, tmp, "office")
	if _, err := f.Approve(ApproveOpts{
		Name: "office", Pubkey: officePub, Kind: "mac", Group: "managed", Passphrase: testPassphrase,
	}); err != nil {
		t.Fatal(err)
	}

	if err := agents.SaveRoutingConfig(f.AgentConfigPath, agents.RoutingConfig{
		Devices: map[string]agents.DeviceWorkspace{
			"laptop": {WorkspaceDir: "~/workspace/acme-app"},
		},
		DefaultDevices: []string{"laptop"},
	}); err != nil {
		t.Fatal(err)
	}

	var lapParams, officeParams []agents.NodeSpawnParams
	registerMock := func(dev string, dst *[]agents.NodeSpawnParams) {
		f.Broker.Register(dev, &fakeCoreNodeConn{
			broker: f.Broker,
			handler: func(req agents.RPCRequest) agents.RPCResponse {
				var p agents.NodeSpawnParams
				_ = json.Unmarshal(req.Params, &p)
				*dst = append(*dst, p)
				res, _ := json.Marshal(agents.NodeSpawnResult{
					Backend: p.Backend,
					RawID:   "conv-" + p.Name,
					Name:    p.Name,
					Session: &agents.SessionSnapshot{
						Harness: p.Harness, Backend: p.Backend, RawID: "conv-" + p.Name,
						CWD: p.RepoPath, Name: p.Name, ExplicitName: true, State: "working",
					},
				})
				return agents.RPCResponse{Result: res}
			},
		}, agents.NodeHello{Device: dev, Providers: agents.DefaultProviderProfiles()})
	}
	registerMock("laptop", &lapParams)
	registerMock("office", &officeParams)

	// Omitted repo_path on a non-lighthouse device with an unrelated workspace_dir must get ~/workspace/<session_name>, NOT workspace_dir.
	res1, err := f.SpawnAgent(context.Background(), InternalAdminCaller(), SpawnAgentRequest{
		Harness: "agy",
		Device:  "laptop",
		Name:    "restaurant-mcp-eval",
		Prompt:  "build mcp server",
	})
	if err != nil {
		t.Fatalf("SpawnAgent with omitted repo_path on laptop failed: %v", err)
	}
	if res1.RepoPath != "~/workspace/restaurant-mcp-eval" || len(lapParams) != 1 || lapParams[0].RepoPath != "~/workspace/restaurant-mcp-eval" || !lapParams[0].CreateRepoDir {
		t.Fatalf("expected RepoPath=~/workspace/restaurant-mcp-eval with CreateRepoDir=true, got res=%+v params=%+v", res1, lapParams)
	}
	if list, err := f.Agents.ListPaths("laptop", ""); err != nil {
		t.Fatalf("ListPaths(laptop) failed: %v", err)
	} else {
		for _, p := range list {
			if p.Source == "spawn" || strings.Contains(p.Path, "acme-app") {
				t.Fatalf("expected no spawn-sourced or acme-app tracked path, got %+v", list)
			}
		}
	}

	// Omitted repo_path and Name on a device without workspace_dir gets ~/workspace/<generated-session-name>.
	res2, err := f.SpawnAgent(context.Background(), InternalAdminCaller(), SpawnAgentRequest{
		Harness: "claude",
		Device:  "office",
		Prompt:  "standalone research",
	})
	if err != nil {
		t.Fatalf("SpawnAgent with omitted repo_path on office failed: %v", err)
	}
	wantRepo2 := "~/workspace/" + res2.SessionName
	if res2.RepoPath != wantRepo2 || len(officeParams) != 1 || officeParams[0].RepoPath != wantRepo2 || !officeParams[0].CreateRepoDir {
		t.Fatalf("expected RepoPath=%q with CreateRepoDir=true, got res=%+v params=%+v", wantRepo2, res2, officeParams)
	}

	// Explicit repo_path sets CreateRepoDir=false.
	res3, err := f.SpawnAgent(context.Background(), InternalAdminCaller(), SpawnAgentRequest{
		Harness:  "claude",
		Device:   "laptop",
		RepoPath: "~/workspace/custom-app",
		Prompt:   "work in custom-app",
	})
	if err != nil {
		t.Fatalf("SpawnAgent with explicit repo_path failed: %v", err)
	}
	if res3.RepoPath != "~/workspace/custom-app" || len(lapParams) != 2 || lapParams[1].CreateRepoDir {
		t.Fatalf("expected explicit repo_path with CreateRepoDir=false, got res=%+v params=%+v", res3, lapParams)
	}

	// Typo in explicit device name returns a 400 with a fuzzy "did you mean" suggestion.
	if _, err := f.SpawnAgent(context.Background(), InternalAdminCaller(), SpawnAgentRequest{
		Harness: "claude",
		Device:  "lapto",
		Prompt:  "typo check",
	}); err == nil || !strings.Contains(err.Error(), `did you mean "laptop"`) {
		t.Fatalf("expected fuzzy device suggestion for lapto, got %v", err)
	}
}

func TestSpawnAgentDeduplicatesAcrossMachinesAndMapsSessionExistsConflict(t *testing.T) {
	for _, strat := range []string{agents.StrategyRoundRobin, agents.StrategyLeastAgents} {
		t.Run(strat, func(t *testing.T) {
			f, tmp, _ := newTestFleet(t)

			_, lapPub := makeKeypair(t, tmp, "laptop")
			if _, err := f.Approve(ApproveOpts{
				Name: "laptop", Pubkey: lapPub, Kind: "mac", Group: "managed", Passphrase: testPassphrase,
			}); err != nil {
				t.Fatal(err)
			}
			_, officePub := makeKeypair(t, tmp, "office")
			if _, err := f.Approve(ApproveOpts{
				Name: "office", Pubkey: officePub, Kind: "mac", Group: "managed", Passphrase: testPassphrase,
			}); err != nil {
				t.Fatal(err)
			}

			if err := agents.SaveRoutingConfig(f.AgentConfigPath, agents.RoutingConfig{
				Devices: map[string]agents.DeviceWorkspace{
					"laptop": {WorkspaceDir: "~/workspace"},
					"office": {WorkspaceDir: "~/workspace"},
				},
				DefaultDevices:  []string{"laptop", "office"},
				DefaultStrategy: strat,
			}); err != nil {
				t.Fatal(err)
			}

			var (
				mu           sync.Mutex
				calls        = map[string]int{}
				delayFirst   = true
				firstStarted = make(chan struct{})
			)
			registerMock := func(dev string) {
				f.Broker.Register(dev, &fakeCoreNodeConn{
					broker: f.Broker,
					handler: func(req agents.RPCRequest) agents.RPCResponse {
						var p agents.NodeSpawnParams
						_ = json.Unmarshal(req.Params, &p)
						mu.Lock()
						calls[dev]++
						shouldDelay := delayFirst
						if shouldDelay {
							delayFirst = false
							close(firstStarted)
						}
						mu.Unlock()
						if shouldDelay {
							time.Sleep(25 * time.Millisecond)
						}
						res, _ := json.Marshal(agents.NodeSpawnResult{
							Backend: p.Backend,
							RawID:   "raw-" + dev + "-" + p.Name,
							Name:    p.Name,
							Session: &agents.SessionSnapshot{
								Harness: p.Harness, Backend: p.Backend, RawID: "raw-" + dev + "-" + p.Name,
								CWD: p.RepoPath, Name: p.Name, ExplicitName: true, State: "working",
							},
						})
						return agents.RPCResponse{Result: res}
					},
				}, agents.NodeHello{Device: dev, Providers: agents.DefaultProviderProfiles()})
			}
			registerMock("laptop")
			registerMock("office")

			req := SpawnAgentRequest{
				Source:     "slack",
				DedupeKey:  "acme:EvDup1",
				MessageKey: "slack:acme:C0123456789:1700000001.748249",
				Harness:    "codex",
				Name:       "slack-acme-c0123456789-1700000001-748249",
				Devices:    []string{"laptop", "office"},
				Strategy:   strat,
				RepoPath:   "~/workspace/acme",
				Prompt:     "handle slack task",
			}

			// Concurrent duplicate with the same DedupeKey must wait on spawnMu, hit spawn_dedup,
			// and return Deduplicated=true without dispatching to the second machine.
			var wg sync.WaitGroup
			results := make([]SpawnAgentResult, 2)
			errs := make([]error, 2)
			wg.Go(func() {
				results[0], errs[0] = f.SpawnAgent(context.Background(), InternalAdminCaller(), req)
			})
			<-firstStarted
			wg.Go(func() {
				results[1], errs[1] = f.SpawnAgent(context.Background(), InternalAdminCaller(), req)
			})
			wg.Wait()

			if errs[0] != nil || errs[1] != nil {
				t.Fatalf("concurrent SpawnAgent failed: err0=%v err1=%v", errs[0], errs[1])
			}
			if results[0].Deduplicated || !results[1].Deduplicated {
				t.Fatalf("expected results[0] launched and results[1] deduplicated, got r0=%+v r1=%+v", results[0], results[1])
			}
			if results[1].TargetDevice != results[0].TargetDevice {
				t.Fatalf("expected deduplicated result on same device %q, got %q", results[0].TargetDevice, results[1].TargetDevice)
			}

			// Different DedupeKey with same MessageKey must also deduplicate to the first machine.
			reqMsgDup := req
			reqMsgDup.DedupeKey = "acme:EvOther"
			resMsg, err := f.SpawnAgent(context.Background(), InternalAdminCaller(), reqMsgDup)
			if err != nil {
				t.Fatalf("message_key dedupe SpawnAgent failed: %v", err)
			}
			if !resMsg.Deduplicated || resMsg.TargetDevice != results[0].TargetDevice {
				t.Fatalf("expected message_key deduplicated on %q, got %+v", results[0].TargetDevice, resMsg)
			}

			mu.Lock()
			totalCalls := calls["laptop"] + calls["office"]
			mu.Unlock()
			if totalCalls != 1 {
				t.Fatalf("expected exactly 1 node.spawn RPC across both machines, got %+v", calls)
			}
		})
	}

	// Node already-exists error (both ErrorStatus=409 and legacy ErrorStatus=0) maps to 409 for manual spawns
	// and deduplicates cleanly when DedupeKey/MessageKey is present.
	for _, errStatus := range []int{http.StatusConflict, 0} {
		t.Run(fmt.Sprintf("already_exists_status_%d", errStatus), func(t *testing.T) {
			f, tmp, _ := newTestFleet(t)
			_, lapPub := makeKeypair(t, tmp, "laptop")
			if _, err := f.Approve(ApproveOpts{
				Name: "laptop", Pubkey: lapPub, Kind: "mac", Group: "managed", Passphrase: testPassphrase,
			}); err != nil {
				t.Fatal(err)
			}
			f.Broker.Register("laptop", &fakeCoreNodeConn{
				broker: f.Broker,
				handler: func(req agents.RPCRequest) agents.RPCResponse {
					var p agents.NodeSpawnParams
					_ = json.Unmarshal(req.Params, &p)
					return agents.RPCResponse{
						Error:       "session '" + p.Name + "' already exists. Attach with: fleet session codex attach " + p.Name,
						ErrorStatus: errStatus,
					}
				},
			}, agents.NodeHello{Device: "laptop", Providers: agents.DefaultProviderProfiles()})

			// Manual spawn without dedupe keys returns 409 Conflict, not 502.
			_, err := f.SpawnAgent(context.Background(), InternalAdminCaller(), SpawnAgentRequest{
				Harness:  "codex",
				Device:   "laptop",
				Name:     "existing-sess",
				RepoPath: "~/workspace/existing",
			})
			if err == nil {
				t.Fatal("expected conflict error on manual duplicate spawn")
			}
			if fe, ok := errors.AsType[*FleetError](err); !ok || fe.Status != http.StatusConflict {
				t.Fatalf("expected 409 FleetError, got %T %v", err, err)
			}

			// Keyed spawn recovers cleanly as Deduplicated=true.
			res, err := f.SpawnAgent(context.Background(), InternalAdminCaller(), SpawnAgentRequest{
				Source:     "slack",
				DedupeKey:  "EvAlready",
				MessageKey: "slack:default:C1:1700.1",
				Harness:    "codex",
				Device:     "laptop",
				Name:       "existing-sess",
				RepoPath:   "~/workspace/existing",
			})
			if err != nil {
				t.Fatalf("expected keyed already-exists spawn to succeed as deduplicated, got %v", err)
			}
			if !res.Deduplicated || res.Status != "deduplicated" || res.TargetDevice != "laptop" {
				t.Fatalf("unexpected keyed already-exists result: %+v", res)
			}
		})
	}
}

func TestSpawnAgentPluginDefaultPolicyAuto(t *testing.T) {
	f, tmp, _ := newTestFleet(t)
	_, lapPub := makeKeypair(t, tmp, "laptop")
	if _, err := f.Approve(ApproveOpts{
		Name: "laptop", Pubkey: lapPub, Kind: "mac", Group: "managed", Passphrase: testPassphrase,
	}); err != nil {
		t.Fatal(err)
	}
	if err := agents.SaveRoutingConfig(f.AgentConfigPath, agents.RoutingConfig{
		Devices:        map[string]agents.DeviceWorkspace{"laptop": {WorkspaceDir: "~/workspace"}},
		DefaultDevices: []string{"laptop"},
		DefaultPolicy:  "auto",
	}); err != nil {
		t.Fatal(err)
	}

	var (
		mu       sync.Mutex
		policies []string
	)
	f.Broker.Register("laptop", &fakeCoreNodeConn{
		broker: f.Broker,
		handler: func(req agents.RPCRequest) agents.RPCResponse {
			var p agents.NodeSpawnParams
			_ = json.Unmarshal(req.Params, &p)
			mu.Lock()
			policies = append(policies, p.Policy)
			mu.Unlock()
			res, _ := json.Marshal(agents.NodeSpawnResult{
				Backend: p.Backend,
				RawID:   "raw-" + p.Name,
				Name:    p.Name,
			})
			return agents.RPCResponse{Result: res}
		},
	}, agents.NodeHello{Device: "laptop", Providers: agents.DefaultProviderProfiles()})

	cases := []struct {
		name   string
		source string
		policy string
		want   string
	}{
		{name: "plugin_default_auto", source: "plugin:slacker", policy: "", want: "auto"},
		{name: "plugin_explicit_safe", source: "plugin:slacker", policy: "safe", want: "safe"},
		{name: "plugin_explicit_auto", source: "plugin:slacker", policy: "auto", want: "auto"},
		{name: "ui_default_auto", source: "ui", policy: "", want: "auto"},
		{name: "empty_source_default_auto", source: "", policy: "", want: "auto"},
	}
	for i, tc := range cases {
		_, err := f.SpawnAgent(context.Background(), InternalAdminCaller(), SpawnAgentRequest{
			Source:   tc.source,
			Harness:  "agy",
			Device:   "laptop",
			Name:     fmt.Sprintf("sess-%d-%s", i, tc.name),
			Policy:   tc.policy,
			RepoPath: "~/workspace/proj",
			Prompt:   "test task",
		})
		if err != nil {
			t.Fatalf("%s: SpawnAgent failed: %v", tc.name, err)
		}
	}

	mu.Lock()
	got := append([]string(nil), policies...)
	mu.Unlock()
	if len(got) != len(cases) {
		t.Fatalf("expected %d dispatched policies, got %d", len(cases), len(got))
	}
	for i, tc := range cases {
		if got[i] != tc.want {
			t.Fatalf("%s: dispatched policy = %q, want %q", tc.name, got[i], tc.want)
		}
	}
}

func TestPublishAgentTransitionRecoveryFromWaiting(t *testing.T) {
	f, _, _ := newTestFleet(t)

	// "" -> working (initial session seed) is suppressed.
	f.publishAgentTransition(agents.StateTransition{
		SessionID:    "laptop:claude:s0",
		Device:       "laptop",
		Harness:      "claude",
		Name:         "s0",
		OldState:     "",
		NewState:     "working",
		StateChanged: true,
		ChangedAt:    "2026-12-01T19:59:00Z",
	})
	// idle -> working, waiting_process -> working, and waiting_permission -> working are all published as info.
	f.publishAgentTransition(agents.StateTransition{
		SessionID:    "laptop:claude:s1",
		Device:       "laptop",
		Harness:      "claude",
		Name:         "s1",
		OldState:     "idle",
		NewState:     "working",
		StateChanged: true,
		ChangedAt:    "2026-12-01T20:00:00Z",
	})
	f.publishAgentTransition(agents.StateTransition{
		SessionID:    "laptop:claude:s1b",
		Device:       "laptop",
		Harness:      "claude",
		Name:         "s1b",
		OldState:     "waiting_process",
		NewState:     "working",
		StateChanged: true,
		ChangedAt:    "2026-12-01T20:00:30Z",
	})
	f.publishAgentTransition(agents.StateTransition{
		SessionID:    "laptop:claude:s2",
		Device:       "laptop",
		Harness:      "claude",
		Name:         "s2",
		OldState:     "waiting_permission",
		NewState:     "working",
		StateChanged: true,
		ChangedAt:    "2026-12-01T20:01:00Z",
	})

	evs, err := f.Events.List(events.Filter{TypePrefix: "agent.transition", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, ev := range evs {
		seen[ev.Subject] = ev.Severity
	}
	if _, ok := seen["laptop:claude:s0"]; ok {
		t.Fatal("expected empty->working initial transition to remain suppressed")
	}
	for _, sid := range []string{"laptop:claude:s1", "laptop:claude:s1b", "laptop:claude:s2"} {
		sev, ok := seen[sid]
		if !ok {
			t.Fatalf("expected %s working transition to be published", sid)
		}
		if sev != "info" {
			t.Fatalf("expected %s transition severity=info, got %q", sid, sev)
		}
	}

	f.publishAgentTransition(agents.StateTransition{
		SessionID:    "laptop:codex:s3",
		Device:       "laptop",
		Harness:      "codex",
		Name:         "s3",
		Repo:         "fleet",
		Branch:       "feat/test",
		CWD:          "/Users/test/workspace/fleet",
		OldState:     "working",
		NewState:     "idle",
		StateChanged: true,
		ChangedAt:    "2026-12-01T20:02:00Z",
	})
	evs2, err := f.Events.List(events.Filter{TypePrefix: "agent.transition", Subject: "laptop:codex:s3", Limit: 5})
	if err != nil || len(evs2) == 0 {
		t.Fatalf("expected s3 transition published, got %+v err=%v", evs2, err)
	}
	if evs2[0].Payload["repo"] != "fleet" || evs2[0].Payload["branch"] != "feat/test" || evs2[0].Payload["cwd"] != "/Users/test/workspace/fleet" {
		t.Fatalf("expected repo/branch/cwd in transition payload, got %+v", evs2[0].Payload)
	}
}

func TestAssistantDepsMemorySearchScopeAll(t *testing.T) {
	f, _, _ := newTestFleet(t)
	if _, err := f.Memory.Upsert(memory.UpsertParams{
		Scope:   "global",
		Key:     "spawn-merge-proactively",
		Kind:    "preference",
		Summary: "Let spawned sessions merge proactively",
		Body:    "Pass merge when ready in spawn prompts.",
		Source:  "fleet",
		Device:  "lighthouse",
	}); err != nil {
		t.Fatal(err)
	}

	deps := NewAssistantDeps(f)
	res, err := deps.MemorySearch("spawn merge", "all", "", "", 5)
	if err != nil {
		t.Fatalf("MemorySearch(scope=all) failed: %v", err)
	}
	items, ok := res.([]memory.Item)
	if !ok || len(items) == 0 || items[0].Key != "spawn-merge-proactively" {
		t.Fatalf("expected spawn-merge-proactively hit for scope=all, got %#v", res)
	}
}

func TestAssistantDepsMemorySetEndToEndOnMigratedDB(t *testing.T) {
	f, tmp, _ := newTestFleet(t)
	_ = f.Memory.Close()

	dbPath := filepath.Join(tmp, "migrated-memory.db")
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = rawDB.Exec(`
		CREATE TABLE memories (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			scope TEXT NOT NULL, key TEXT NOT NULL, kind TEXT NOT NULL, tier TEXT NOT NULL,
			status TEXT NOT NULL, summary TEXT NOT NULL, body TEXT NOT NULL, content_hash TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT 'fleet', locked INTEGER NOT NULL DEFAULT 0,
			device TEXT NOT NULL DEFAULT '', harness TEXT NOT NULL DEFAULT '', session_id TEXT NOT NULL DEFAULT '',
			origin_path TEXT NOT NULL DEFAULT '', superseded_by TEXT NOT NULL DEFAULT '',
			revision INTEGER NOT NULL DEFAULT 1, created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
			source_mtime TEXT NOT NULL DEFAULT '', embedding BLOB, embedding_model TEXT NOT NULL DEFAULT '',
			UNIQUE(scope, key)
		);
		CREATE TABLE memory_revisions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			memory_id INTEGER NOT NULL, scope TEXT NOT NULL, key TEXT NOT NULL, revision INTEGER NOT NULL,
			kind TEXT NOT NULL, tier TEXT NOT NULL, status TEXT NOT NULL, summary TEXT NOT NULL,
			body TEXT NOT NULL, source TEXT NOT NULL, device TEXT NOT NULL, harness TEXT NOT NULL,
			session_id TEXT NOT NULL, reason TEXT NOT NULL, created_at TEXT NOT NULL
		);
	`)
	if err != nil {
		t.Fatal(err)
	}
	_ = rawDB.Close()

	st, err := memory.Open(dbPath)
	if err != nil {
		t.Fatalf("memory.Open: %v", err)
	}
	f.Memory = st

	deps := NewAssistantDeps(f)
	savedAny, err := deps.MemorySet("assistant", "lighthouse-note", "project", "searchable", "Note summary", "Saved by lighthouse assistant.")
	if err != nil {
		t.Fatalf("deps.MemorySet failed: %v", err)
	}
	saved, ok := savedAny.(memory.UpsertResult)
	if !ok || saved.Action != "created" || saved.Item.Key != "lighthouse-note" {
		t.Fatalf("unexpected MemorySet result: %#v", savedAny)
	}

	gotAny, err := deps.MemoryGet("assistant", "lighthouse-note")
	if err != nil {
		t.Fatalf("deps.MemoryGet failed: %v", err)
	}
	got, ok := gotAny.(memory.ItemDetail)
	if !ok || got.Item.Body != "Saved by lighthouse assistant." {
		t.Fatalf("unexpected MemoryGet result: %#v", gotAny)
	}
}

func setupTwoNodeSpawnFleet(t *testing.T) (*Fleet, string) {
	t.Helper()
	f, tmp, _ := newTestFleet(t)
	for _, dev := range []string{"laptop", "workstation"} {
		_, pub := makeKeypair(t, tmp, dev)
		if _, err := f.Approve(ApproveOpts{
			Name: dev, Pubkey: pub, Kind: "mac", Group: "managed", Passphrase: testPassphrase,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := agents.SaveRoutingConfig(f.AgentConfigPath, agents.RoutingConfig{
		Devices: map[string]agents.DeviceWorkspace{
			"laptop":      {WorkspaceDir: "~/workspace"},
			"workstation": {WorkspaceDir: "~/workspace"},
		},
		DefaultDevices:  []string{"laptop", "workstation"},
		DefaultStrategy: agents.StrategyLeastAgents,
	}); err != nil {
		t.Fatal(err)
	}
	return f, tmp
}

func TestSpawnAgentTimeoutPinsRetryAndKillsDuplicates(t *testing.T) {
	t.Run("timeout_then_live_session_deduplicates_without_second_spawn", func(t *testing.T) {
		f, _ := setupTwoNodeSpawnFleet(t)
		f.spawnRPCTimeout = 60 * time.Millisecond

		// laptop already has 2 live sessions, so least_agents chooses workstation.
		for _, rid := range []string{"agy-1", "agy-2"} {
			if _, err := f.Agents.ApplyNodeEvent("laptop", agents.NodeEventPush{
				Session: agents.SessionSnapshot{Harness: "antigravity", Backend: agents.BackendApp, RawID: rid, State: "working"},
			}); err != nil {
				t.Fatal(err)
			}
		}

		var mu sync.Mutex
		calls := map[string]int{}
		releaseFirst := make(chan struct{})
		defer close(releaseFirst)
		register := func(dev string, handler func(agents.RPCRequest) agents.RPCResponse) {
			f.Broker.Register(dev, &fakeCoreNodeConn{broker: f.Broker, handler: handler}, agents.NodeHello{
				Device: dev, Providers: agents.DefaultProviderProfiles(),
			})
		}
		register("laptop", func(_ agents.RPCRequest) agents.RPCResponse {
			mu.Lock()
			calls["laptop"]++
			mu.Unlock()
			return agents.RPCResponse{}
		})
		register("workstation", func(_ agents.RPCRequest) agents.RPCResponse {
			mu.Lock()
			calls["workstation"]++
			mu.Unlock()
			// Exceed f.spawnRPCTimeout so the hub returns 504, then release once the first call times out.
			<-releaseFirst
			return agents.RPCResponse{}
		})

		req := SpawnAgentRequest{
			Source:     "slack",
			DedupeKey:  "acme:EvTimeout1",
			MessageKey: "slack:acme:C0123456789:1700000100.199929",
			Harness:    "codex",
			Name:       "slack-acme-c0123456789-1700000100-199929",
			Devices:    []string{"laptop", "workstation"},
			Strategy:   agents.StrategyLeastAgents,
			RepoPath:   "~/workspace/acme-app",
			Prompt:     "investigate",
		}
		if _, err := f.SpawnAgent(context.Background(), InternalAdminCaller(), req); err == nil {
			t.Fatal("expected first SpawnAgent call to time out")
		}

		// Simulate workstation's Codex SessionStart arriving after the hub RPC timeout.
		if _, err := f.Agents.ApplyNodeEvent("workstation", agents.NodeEventPush{
			Session: agents.SessionSnapshot{
				Harness: "codex", Backend: agents.BackendRex, RawID: "01a25176-c156-7b70-8f20-4841856c7d64",
				Name: req.Name, ExplicitName: true, State: "working",
			},
		}); err != nil {
			t.Fatal(err)
		}

		// Slack retry must deduplicate to workstation without calling laptop or workstation again.
		res, err := f.SpawnAgent(context.Background(), InternalAdminCaller(), req)
		if err != nil {
			t.Fatalf("retry SpawnAgent failed: %v", err)
		}
		if !res.Deduplicated || res.TargetDevice != "workstation" {
			t.Fatalf("expected deduplicated retry on workstation, got %+v", res)
		}
		mu.Lock()
		lapCalls, mbpCalls := calls["laptop"], calls["workstation"]
		mu.Unlock()
		if lapCalls != 0 || mbpCalls != 1 {
			t.Fatalf("expected calls laptop=0 workstation=1, got laptop=%d workstation=%d", lapCalls, mbpCalls)
		}
	})

	t.Run("timeout_then_early_retry_stays_sticky_to_original_device", func(t *testing.T) {
		f, _ := setupTwoNodeSpawnFleet(t)
		f.spawnRPCTimeout = 60 * time.Millisecond

		// Give laptop 1 session so workstation is initially preferred, then add 2 sessions to workstation before retry
		// to verify pending target_device pins the retry back to workstation instead of routing to laptop.
		if _, err := f.Agents.ApplyNodeEvent("laptop", agents.NodeEventPush{
			Session: agents.SessionSnapshot{Harness: "antigravity", Backend: agents.BackendApp, RawID: "lap-1", State: "working"},
		}); err != nil {
			t.Fatal(err)
		}

		var mu sync.Mutex
		calls := map[string]int{}
		f.Broker.Register("laptop", &fakeCoreNodeConn{
			broker: f.Broker,
			handler: func(_ agents.RPCRequest) agents.RPCResponse {
				mu.Lock()
				calls["laptop"]++
				mu.Unlock()
				return agents.RPCResponse{}
			},
		}, agents.NodeHello{Device: "laptop", Providers: agents.DefaultProviderProfiles()})

		attempt := 0
		releaseFirst := make(chan struct{})
		defer close(releaseFirst)
		f.Broker.Register("workstation", &fakeCoreNodeConn{
			broker: f.Broker,
			handler: func(_ agents.RPCRequest) agents.RPCResponse {
				mu.Lock()
				calls["workstation"]++
				attempt++
				cur := attempt
				mu.Unlock()
				if cur == 1 {
					<-releaseFirst
					return agents.RPCResponse{}
				}
				return agents.RPCResponse{
					Error:       "session 'slack-acme-c0123456789-1700000100-199929' already exists",
					ErrorStatus: http.StatusConflict,
				}
			},
		}, agents.NodeHello{Device: "workstation", Providers: agents.DefaultProviderProfiles()})

		req := SpawnAgentRequest{
			Source:     "slack",
			DedupeKey:  "acme:EvSticky",
			MessageKey: "slack:acme:C0123456789:1700000100.222222",
			Harness:    "codex",
			Name:       "slack-acme-c0123456789-1700000100-222222",
			Devices:    []string{"laptop", "workstation"},
			Strategy:   agents.StrategyLeastAgents,
			RepoPath:   "~/workspace/acme-app",
		}
		if _, err := f.SpawnAgent(context.Background(), InternalAdminCaller(), req); err == nil {
			t.Fatal("expected first call to time out")
		}
		for _, rid := range []string{"ws-1", "ws-2"} {
			if _, err := f.Agents.ApplyNodeEvent("workstation", agents.NodeEventPush{
				Session: agents.SessionSnapshot{Harness: "codex", Backend: agents.BackendRex, RawID: rid, State: "working"},
			}); err != nil {
				t.Fatal(err)
			}
		}

		res, err := f.SpawnAgent(context.Background(), InternalAdminCaller(), req)
		if err != nil {
			t.Fatalf("sticky retry failed: %v", err)
		}
		if !res.Deduplicated || res.TargetDevice != "workstation" {
			t.Fatalf("expected sticky retry on workstation, got %+v", res)
		}
		mu.Lock()
		lapCalls, mbpCalls := calls["laptop"], calls["workstation"]
		mu.Unlock()
		if lapCalls != 0 || mbpCalls != 2 {
			t.Fatalf("expected calls laptop=0 workstation=2, got laptop=%d workstation=%d", lapCalls, mbpCalls)
		}
	})

	t.Run("deterministic_failure_clears_pending_so_retry_can_failover", func(t *testing.T) {
		f, _ := setupTwoNodeSpawnFleet(t)
		if _, err := f.Agents.ApplyNodeEvent("laptop", agents.NodeEventPush{
			Session: agents.SessionSnapshot{Harness: "antigravity", Backend: agents.BackendApp, RawID: "lap-busy", State: "working"},
		}); err != nil {
			t.Fatal(err)
		}

		f.Broker.Register("workstation", &fakeCoreNodeConn{
			broker: f.Broker,
			handler: func(_ agents.RPCRequest) agents.RPCResponse {
				return agents.RPCResponse{Error: "rex new failed: rex not running"}
			},
		}, agents.NodeHello{Device: "workstation", Providers: agents.DefaultProviderProfiles()})
		f.Broker.Register("laptop", &fakeCoreNodeConn{
			broker: f.Broker,
			handler: func(req agents.RPCRequest) agents.RPCResponse {
				var p agents.NodeSpawnParams
				_ = json.Unmarshal(req.Params, &p)
				raw, _ := json.Marshal(agents.NodeSpawnResult{
					Backend: p.Backend, RawID: "lap-ok-1", Name: p.Name,
					Session: &agents.SessionSnapshot{
						Harness: p.Harness, Backend: p.Backend, RawID: "lap-ok-1",
						CWD: p.RepoPath, Name: p.Name, ExplicitName: true, State: "working",
					},
				})
				return agents.RPCResponse{Result: raw}
			},
		}, agents.NodeHello{Device: "laptop", Providers: agents.DefaultProviderProfiles()})

		req := SpawnAgentRequest{
			Source:     "slack",
			DedupeKey:  "acme:EvFailover",
			MessageKey: "slack:acme:C0123456789:1700000100.333333",
			Harness:    "codex",
			Name:       "slack-acme-c0123456789-1700000100-333333",
			Devices:    []string{"laptop", "workstation"},
			Strategy:   agents.StrategyLeastAgents,
			RepoPath:   "~/workspace/acme-app",
		}
		if _, err := f.SpawnAgent(context.Background(), InternalAdminCaller(), req); err == nil {
			t.Fatal("expected deterministic spawn error from workstation")
		}
		if rec, err := f.Agents.LookupSpawnDedup(req.DedupeKey, req.MessageKey); err != nil || rec != nil {
			t.Fatalf("expected pending receipt cleared after deterministic error, got %+v err=%v", rec, err)
		}

		// Retry targeting laptop should succeed.
		req.Devices = []string{"laptop"}
		res, err := f.SpawnAgent(context.Background(), InternalAdminCaller(), req)
		if err != nil {
			t.Fatalf("expected failover retry to laptop to succeed, got %v", err)
		}
		if res.TargetDevice != "laptop" || res.Status != "launched" {
			t.Fatalf("unexpected failover result: %+v", res)
		}
	})

	t.Run("reconcile_kills_duplicate_spawn_and_preserves_same_pid_process", func(t *testing.T) {
		f, _ := setupTwoNodeSpawnFleet(t)

		var mu sync.Mutex
		closedCalls := map[string][]agents.NodeCloseParams{}
		registerCloseMock := func(dev string) {
			f.Broker.Register(dev, &fakeCoreNodeConn{
				broker: f.Broker,
				handler: func(req agents.RPCRequest) agents.RPCResponse {
					if req.Method == agents.RPCNodeClose {
						var p agents.NodeCloseParams
						_ = json.Unmarshal(req.Params, &p)
						mu.Lock()
						closedCalls[dev] = append(closedCalls[dev], p)
						mu.Unlock()
					}
					return agents.RPCResponse{Result: json.RawMessage(`{"ok":true}`)}
				},
			}, agents.NodeHello{Device: dev, Providers: agents.DefaultProviderProfiles()})
		}
		registerCloseMock("workstation")
		registerCloseMock("laptop")

		sessName := "slack-acme-c0123456789-1700000100-444444"
		if err := f.Agents.RecordPendingSpawnDedup("acme:EvDupKill", "slack:acme:C0123456789:1700000100.444444", agents.SpawnReceipt{
			TargetDevice: "workstation", Harness: "codex", Backend: agents.BackendRex, SessionName: sessName,
		}); err != nil {
			t.Fatal(err)
		}

		pidMbp := 42471
		pidLap := 5594
		mbpSess, err := f.Agents.ApplyNodeEvent("workstation", agents.NodeEventPush{
			Session: agents.SessionSnapshot{
				Harness: "codex", Backend: agents.BackendRex, RawID: "01a25176-c156-7b70-8f20-4841856c7d64",
				PID: &pidMbp, Name: sessName, ExplicitName: true, State: "working",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		// Same-device same-PID phantom row must be marked closed without calling RPCNodeClose on workstation.
		mbpPhantom, err := f.Agents.ApplyNodeEvent("workstation", agents.NodeEventPush{
			Session: agents.SessionSnapshot{
				Harness: "codex", Backend: agents.BackendRex, RawID: "pid-42471",
				PID: &pidMbp, Name: sessName, ExplicitName: true, State: "working",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		// Duplicate session spawned on laptop must receive RPCNodeClose and be marked closed.
		lapDup, err := f.Agents.ApplyNodeEvent("laptop", agents.NodeEventPush{
			Session: agents.SessionSnapshot{
				Harness: "codex", Backend: agents.BackendRex, RawID: "01a25177-7859-7ae3-9a9f-c6780cef5a45",
				PID: &pidLap, Name: sessName, ExplicitName: true, State: "working",
			},
		})
		if err != nil {
			t.Fatal(err)
		}

		f.ReconcileDuplicateSpawn(t.Context(), lapDup)

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			ph, _ := f.Agents.GetSession(mbpPhantom.SessionID)
			dup, _ := f.Agents.GetSession(lapDup.SessionID)
			if ph.State == "closed" && dup.State == "closed" {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

		win, _ := f.Agents.GetSession(mbpSess.SessionID)
		ph, _ := f.Agents.GetSession(mbpPhantom.SessionID)
		dup, _ := f.Agents.GetSession(lapDup.SessionID)
		if win.State == "closed" {
			t.Fatalf("expected primary session %s to stay open, got %+v", mbpSess.SessionID, win)
		}
		if ph.State != "closed" || ph.CloseReason != "coalesced_pid_session" {
			t.Fatalf("expected phantom session closed with coalesced_pid_session, got %+v", ph)
		}
		if dup.State != "closed" || dup.CloseReason != "duplicate_spawn" {
			t.Fatalf("expected duplicate session closed with duplicate_spawn, got %+v", dup)
		}
		mu.Lock()
		mbpClosed := len(closedCalls["workstation"])
		lapClosed := len(closedCalls["laptop"])
		mu.Unlock()
		if mbpClosed != 0 || lapClosed != 1 {
			t.Fatalf("expected RPCNodeClose workstation=0 laptop=1, got workstation=%d laptop=%d", mbpClosed, lapClosed)
		}
	})
}
