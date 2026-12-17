package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
)

func buildServerTestPluginTarGz(t *testing.T, files map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		mode := int64(0o644)
		if strings.HasSuffix(name, ".mjs") || strings.HasSuffix(name, ".sh") {
			mode = 0o755
		}
		hdr := &tar.Header{Name: name, Mode: mode, Size: int64(len(content))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestPluginSyncCheckUpgradeAndFanout(t *testing.T) {
	origInstall := pluginInstallAgentFn
	origFetcher := pluginReleaseFetcher
	t.Cleanup(func() {
		pluginInstallAgentFn = origInstall
		pluginReleaseFetcher = origFetcher
	})

	var agentMu sync.Mutex
	var agentInstalls []string
	pluginInstallAgentFn = func(_ string, inst plugins.InstalledPlugin) error {
		agentMu.Lock()
		agentInstalls = append(agentInstalls, inst.Manifest.Name+":"+inst.Manifest.Version)
		agentMu.Unlock()
		return nil
	}

	tarV1, hexV1 := buildServerTestPluginTarGz(t, map[string]string{
		"manifest.json": `{
  "name": "demo-sync",
  "version": "1.0.0",
  "source": "github:acme/demo-sync",
  "service": { "upstream": "http://127.0.0.1:18910", "command": ["node", "./runtime/daemon.mjs"] },
  "skills": ["./skills/demo-sync"]
}`,
		"skills/demo-sync/SKILL.md": "---\nname: demo-sync\ndescription: v1 skill\nfleet_tags: [*]\nfleet_delivery: mcp\n---\nv1 skill body\n",
		"runtime/daemon.mjs":        "console.log('v1');\n",
	})
	tarV2, hexV2 := buildServerTestPluginTarGz(t, map[string]string{
		"manifest.json": `{
  "name": "demo-sync",
  "version": "1.1.0",
  "source": "github:acme/demo-sync",
  "service": { "upstream": "http://127.0.0.1:18910", "command": ["node", "./runtime/daemon.mjs"] },
  "skills": ["./skills/demo-sync"]
}`,
		"skills/demo-sync/SKILL.md": "---\nname: demo-sync\ndescription: v2 skill\nfleet_tags: [*]\nfleet_delivery: mcp\n---\nv2 skill body\n",
		"runtime/daemon.mjs":        "console.log('v2');\n",
	})

	var currentTag atomic.Value
	currentTag.Store("v1")
	var demoMetaHits, disabledMetaHits atomic.Int32
	var ghURL string
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag, _ := currentTag.Load().(string)
		switch r.URL.Path {
		case "/repos/acme/demo-sync/releases/latest":
			demoMetaHits.Add(1)
			etag := `"` + tag + `"`
			if r.Header.Get("If-None-Match") == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("ETag", etag)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": tag,
				"assets": []map[string]string{
					{"name": "demo-sync-plugin.tar.gz", "browser_download_url": ghURL + "/dl/" + tag + ".tar.gz"},
					{"name": "SHA256SUMS", "browser_download_url": ghURL + "/dl/" + tag + ".sums"},
				},
			})
		case "/repos/acme/disabled/releases/latest":
			disabledMetaHits.Add(1)
			http.NotFound(w, r)
		case "/dl/v1.tar.gz":
			_, _ = w.Write(tarV1)
		case "/dl/v1.sums":
			_, _ = w.Write([]byte(hexV1 + "  demo-sync-plugin.tar.gz\n"))
		case "/dl/v2.tar.gz":
			_, _ = w.Write(tarV2)
		case "/dl/v2.sums":
			_, _ = w.Write([]byte(hexV2 + "  demo-sync-plugin.tar.gz\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghSrv.Close()
	ghURL = ghSrv.URL
	pluginReleaseFetcher = &plugins.ReleaseFetcher{Client: ghSrv.Client(), APIBase: ghSrv.URL, AllowHTTP: true}

	f, eng, _, srv, tmp := setupTestAssistantServer(t)
	eng.Start(t.Context())
	defer eng.Stop()
	_, laptopDev := approveTestDevice(t, f, tmp, "laptop", "mac", "admin")
	_, officeDev := approveTestDevice(t, f, tmp, "office", "mac", "managed")
	f.EdgeToken = "test-edge-token"

	// Install auto_update=false plugin on disk to confirm background checks skip it.
	disabledSrc := filepath.Join(t.TempDir(), "disabled-plug")
	if err := os.MkdirAll(disabledSrc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(disabledSrc, "manifest.json"), []byte(`{"name":"disabled-plug","version":"1.0.0","source":"github:acme/disabled","auto_update":false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := plugins.Install(f.Root, disabledSrc); err != nil {
		t.Fatal(err)
	}

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/node/ws"
	connLaptop, _ := connectTestNodeWS(t, f, wsURL, f.AdminToken, laptopDev)

	// Install v1 via API and consume the initial v1 catalog/skills broadcast before starting step 1.
	st, _, body := doRawReq(t, srv.URL+"/v1/plugins/install", http.MethodPost, `{"target":"github:acme/demo-sync"}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("install v1 failed: status=%d body=%s", st, string(body))
	}
	var gotSkillsV1, gotCatalogV1 bool
	for !gotSkillsV1 || !gotCatalogV1 {
		fr := readWSFrameMatching(t, connLaptop, func(fr agents.NodeFrame) bool {
			return fr.Type == "skills_delta" || fr.Type == "catalog_delta"
		})
		if fr.Type == "skills_delta" && fr.SkillsDelta != nil {
			for _, sk := range fr.SkillsDelta.Skills {
				if sk.Name == "demo-sync" && strings.Contains(sk.Content, "v1 skill body") {
					gotSkillsV1 = true
				}
			}
		}
		if fr.Type == "catalog_delta" && fr.CatalogDelta != nil {
			gotCatalogV1 = true
		}
	}

	edgeCh, unsubEdge := f.SubscribeEdgeState()
	defer unsubEdge()

	// 1. Named check hits ETag 304 (no upgrade), and immediate repeat hits 15s cooldown.
	hitsBefore := demoMetaHits.Load()
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/check", http.MethodPost, `{"name":"demo-sync","reason":"test_noop"}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"triggered":true`) {
		t.Fatalf("expected first check triggered, got %d body=%s", st, string(body))
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && demoMetaHits.Load() <= hitsBefore {
		time.Sleep(15 * time.Millisecond)
	}
	if demoMetaHits.Load() <= hitsBefore {
		t.Fatalf("expected async check to hit release API")
	}

	var cdResp struct {
		OK              bool `json:"ok"`
		Triggered       bool `json:"triggered"`
		CooldownSeconds int  `json:"cooldown_seconds"`
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/check", http.MethodPost, `{"name":"demo-sync"}`, nil, "")
	if st != http.StatusOK || json.Unmarshal(body, &cdResp) != nil || !cdResp.OK || cdResp.Triggered || cdResp.CooldownSeconds <= 0 {
		t.Fatalf("expected cooldown on immediate repeat check, got status=%d body=%s", st, string(body))
	}

	// 2. Publish v2 and trigger check-all -> upgrades plugin, restarts agent, wakes edge, pushes WS skills_delta + catalog_delta.
	currentTag.Store("v2")
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/check", http.MethodPost, `{"reason":"webhook_v2"}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"triggered":true`) {
		t.Fatalf("expected check-all triggered, got %d body=%s", st, string(body))
	}

	// Verify WS node receives updated skills_delta (with v2 skill) and catalog_delta.
	var gotSkillsV2, gotCatalog bool
	for !gotSkillsV2 || !gotCatalog {
		fr := readWSFrameMatching(t, connLaptop, func(fr agents.NodeFrame) bool {
			return fr.Type == "skills_delta" || fr.Type == "catalog_delta"
		})
		if fr.Type == "skills_delta" && fr.SkillsDelta != nil {
			for _, sk := range fr.SkillsDelta.Skills {
				if sk.Name == "demo-sync" && strings.Contains(sk.Content, "v2 skill body") {
					gotSkillsV2 = true
				}
			}
		}
		if fr.Type == "catalog_delta" && fr.CatalogDelta != nil {
			gotCatalog = true
		}
	}

	// Verify edge state notification fired.
	select {
	case <-edgeCh:
	case <-time.After(3 * time.Second):
		t.Fatal("expected SubscribeEdgeState wake after plugin auto-update")
	}

	// Verify release state and agent reinstall hook reflect v2, and auto_update=false was skipped.
	inst, err := plugins.LoadOne(f.Root, "demo-sync")
	if err != nil {
		t.Fatal(err)
	}
	relSt, err := plugins.LoadReleaseState(inst.Dir)
	if err != nil || relSt.Tag != "v2" {
		t.Fatalf("expected release state Tag=v2, got %+v err=%v", relSt, err)
	}
	agentMu.Lock()
	installsCopy := append([]string(nil), agentInstalls...)
	agentMu.Unlock()
	if len(installsCopy) < 2 || installsCopy[len(installsCopy)-1] != "demo-sync:1.1.0" {
		t.Fatalf("expected agent reinstall on v2 upgrade, got %v", installsCopy)
	}
	if disabledMetaHits.Load() != 0 {
		t.Fatalf("expected 0 release checks for auto_update=false plugin, got %d", disabledMetaHits.Load())
	}

	// 3. Unknown named plugin returns 404; non-admin managed device gets 403.
	st, _, _ = doRawReq(t, srv.URL+"/v1/plugins/check", http.MethodPost, `{"name":"missing-plugin"}`, nil, "")
	if st != http.StatusNotFound {
		t.Fatalf("expected 404 for missing plugin check, got %d", st)
	}
	f.IdentifyOverride = func(string) *registry.Device { return officeDev }
	defer func() { f.IdentifyOverride = nil }()
	st, _, _ = doRawReq(t, srv.URL+"/v1/plugins/check", http.MethodPost, `{}`, map[string]string{
		tlsdns.HeaderEdgeToken: "test-edge-token",
		tlsdns.HeaderClientIP:  officeDev.IP,
	}, "")
	if st != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin device on POST /v1/plugins/check, got %d", st)
	}
}

func TestPluginSyncPeriodicBackoffAndExplicitBypass(t *testing.T) {
	origInstall := pluginInstallAgentFn
	origFetcher := pluginReleaseFetcher
	t.Cleanup(func() {
		pluginInstallAgentFn = origInstall
		pluginReleaseFetcher = origFetcher
	})
	pluginInstallAgentFn = func(string, plugins.InstalledPlugin) error { return nil }

	tarV1, hexV1 := buildServerTestPluginTarGz(t, map[string]string{
		"manifest.json": `{"name":"backoff-app","version":"1.0.0","source":"github:acme/backoff-app"}`,
	})
	tarV2, hexV2 := buildServerTestPluginTarGz(t, map[string]string{
		"manifest.json": `{"name":"backoff-app","version":"1.0.1","source":"github:acme/backoff-app"}`,
	})

	var failMode atomic.Bool
	failMode.Store(true)
	var tag atomic.Value
	tag.Store("v1")
	var metaHits atomic.Int32
	var ghURL string
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		curTag, _ := tag.Load().(string)
		switch r.URL.Path {
		case "/repos/acme/backoff-app/releases/latest":
			metaHits.Add(1)
			if failMode.Load() {
				http.Error(w, "upstream error", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": curTag,
				"assets": []map[string]string{
					{"name": "backoff-app-plugin.tar.gz", "browser_download_url": ghURL + "/dl/" + curTag + ".tar.gz"},
					{"name": "SHA256SUMS", "browser_download_url": ghURL + "/dl/" + curTag + ".sums"},
				},
			})
		case "/dl/v1.tar.gz":
			_, _ = w.Write(tarV1)
		case "/dl/v1.sums":
			_, _ = w.Write([]byte(hexV1 + "  backoff-app-plugin.tar.gz\n"))
		case "/dl/v2.tar.gz":
			_, _ = w.Write(tarV2)
		case "/dl/v2.sums":
			_, _ = w.Write([]byte(hexV2 + "  backoff-app-plugin.tar.gz\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghSrv.Close()
	ghURL = ghSrv.URL
	pluginReleaseFetcher = &plugins.ReleaseFetcher{Client: ghSrv.Client(), APIBase: ghSrv.URL, AllowHTTP: true}

	stateDir := t.TempDir()
	failMode.Store(false)
	if _, _, err := plugins.InstallFromRelease(context.Background(), stateDir, "github:acme/backoff-app", pluginReleaseFetcher); err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	var mu sync.Mutex
	curNow := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	mgr := &pluginManager{
		fleet: &core.Fleet{Root: stateDir},
		logW:  &logBuf,
		sync: pluginSyncState{
			nowFn: func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return curNow
			},
		},
	}
	waitWorkerIdle := func() {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			mgr.sync.mu.Lock()
			running := mgr.sync.workerRunning
			mgr.sync.mu.Unlock()
			if !running {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("timed out waiting for plugin sync worker to go idle")
	}

	// 1. Periodic check hits 500 -> enters 2m backoff.
	failMode.Store(true)
	tag.Store("v2")
	metaHits.Store(0)
	mgr.triggerCheck("", "periodic")
	waitWorkerIdle()
	if metaHits.Load() != 1 || !strings.Contains(logBuf.String(), "backoff 2m0s") {
		t.Fatalf("expected 1 failed hit with 2m0s backoff, hits=%d log=%q", metaHits.Load(), logBuf.String())
	}

	// 2. Another periodic check 30s later is skipped by backoff (0 hits).
	mu.Lock()
	curNow = curNow.Add(30 * time.Second)
	mu.Unlock()
	mgr.triggerCheck("", "periodic")
	waitWorkerIdle()
	if metaHits.Load() != 1 {
		t.Fatalf("expected periodic check within backoff to be skipped (hits=%d)", metaHits.Load())
	}

	// 3. Explicit check bypasses backoff and upgrades to v2 immediately.
	failMode.Store(false)
	triggered, _, err := mgr.triggerCheck("backoff-app", "admin_plugin_check")
	if err != nil || !triggered {
		t.Fatalf("expected explicit check triggered, got triggered=%v err=%v", triggered, err)
	}
	waitWorkerIdle()
	if metaHits.Load() != 2 {
		t.Fatalf("expected explicit check to bypass backoff (hits=%d)", metaHits.Load())
	}
	inst, err := plugins.LoadOne(stateDir, "backoff-app")
	if err != nil {
		t.Fatal(err)
	}
	relSt, err := plugins.LoadReleaseState(inst.Dir)
	if err != nil || relSt.Tag != "v2" {
		t.Fatalf("expected upgraded Tag=v2 after backoff bypass, got %+v err=%v", relSt, err)
	}
}

func TestPluginSyncRateLimitBackoffRespectsResetAcrossPlugins(t *testing.T) {
	origInstall := pluginInstallAgentFn
	origFetcher := pluginReleaseFetcher
	t.Cleanup(func() {
		pluginInstallAgentFn = origInstall
		pluginReleaseFetcher = origFetcher
	})
	pluginInstallAgentFn = func(string, plugins.InstalledPlugin) error { return nil }

	tarA1, hexA1 := buildServerTestPluginTarGz(t, map[string]string{
		"manifest.json": `{"name":"app-a","version":"1.0.0","source":"github:acme/app-a"}`,
	})
	tarA2, hexA2 := buildServerTestPluginTarGz(t, map[string]string{
		"manifest.json": `{"name":"app-a","version":"1.0.1","source":"github:acme/app-a"}`,
	})
	tarB1, hexB1 := buildServerTestPluginTarGz(t, map[string]string{
		"manifest.json": `{"name":"app-b","version":"1.0.0","source":"github:acme/app-b"}`,
	})
	tarB2, hexB2 := buildServerTestPluginTarGz(t, map[string]string{
		"manifest.json": `{"name":"app-b","version":"1.0.1","source":"github:acme/app-b"}`,
	})

	var curNowMu sync.Mutex
	curNow := time.Date(2026, 12, 15, 20, 0, 0, 0, time.UTC)
	resetAt := curNow.Add(40 * time.Minute)
	getNow := func() time.Time {
		curNowMu.Lock()
		defer curNowMu.Unlock()
		return curNow
	}

	var rateLimited atomic.Bool
	var tag atomic.Value
	tag.Store("v1")
	var metaHits atomic.Int32
	var ghURL string
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		curTag, _ := tag.Load().(string)
		writeMeta := func(app string) {
			metaHits.Add(1)
			if rateLimited.Load() {
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
				http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": curTag,
				"assets": []map[string]string{
					{"name": app + "-plugin.tar.gz", "browser_download_url": ghURL + "/dl/" + app + "/" + curTag + ".tar.gz"},
					{"name": "SHA256SUMS", "browser_download_url": ghURL + "/dl/" + app + "/" + curTag + ".sums"},
				},
			})
		}
		switch r.URL.Path {
		case "/repos/acme/app-a/releases/latest":
			writeMeta("app-a")
		case "/repos/acme/app-b/releases/latest":
			writeMeta("app-b")
		case "/dl/app-a/v1.tar.gz":
			_, _ = w.Write(tarA1)
		case "/dl/app-a/v1.sums":
			_, _ = w.Write([]byte(hexA1 + "  app-a-plugin.tar.gz\n"))
		case "/dl/app-a/v2.tar.gz":
			_, _ = w.Write(tarA2)
		case "/dl/app-a/v2.sums":
			_, _ = w.Write([]byte(hexA2 + "  app-a-plugin.tar.gz\n"))
		case "/dl/app-b/v1.tar.gz":
			_, _ = w.Write(tarB1)
		case "/dl/app-b/v1.sums":
			_, _ = w.Write([]byte(hexB1 + "  app-b-plugin.tar.gz\n"))
		case "/dl/app-b/v2.tar.gz":
			_, _ = w.Write(tarB2)
		case "/dl/app-b/v2.sums":
			_, _ = w.Write([]byte(hexB2 + "  app-b-plugin.tar.gz\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghSrv.Close()
	ghURL = ghSrv.URL
	pluginReleaseFetcher = &plugins.ReleaseFetcher{Client: ghSrv.Client(), APIBase: ghSrv.URL, AllowHTTP: true}

	stateDir := t.TempDir()
	if _, _, err := plugins.InstallFromRelease(context.Background(), stateDir, "github:acme/app-a", pluginReleaseFetcher); err != nil {
		t.Fatal(err)
	}
	if _, _, err := plugins.InstallFromRelease(context.Background(), stateDir, "github:acme/app-b", pluginReleaseFetcher); err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	mgr := &pluginManager{
		fleet: &core.Fleet{Root: stateDir},
		logW:  &logBuf,
		sync:  pluginSyncState{nowFn: getNow},
	}
	waitWorkerIdle := func() {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			mgr.sync.mu.Lock()
			running := mgr.sync.workerRunning
			mgr.sync.mu.Unlock()
			if !running {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("timed out waiting for plugin sync worker to go idle")
	}

	// 1. Periodic sweep hits 403 on first plugin -> enters 40m5s backoff and skips second plugin in same sweep.
	rateLimited.Store(true)
	tag.Store("v2")
	metaHits.Store(0)
	mgr.triggerCheck("", "periodic")
	waitWorkerIdle()
	if metaHits.Load() != 1 || !strings.Contains(logBuf.String(), "backoff 40m5s") {
		t.Fatalf("expected 1 hit and 40m5s rate-limit backoff across plugins, hits=%d log=%q", metaHits.Load(), logBuf.String())
	}

	// 2. Subsequent periodic sweep 20m later still skips both plugins (0 additional hits).
	curNowMu.Lock()
	curNow = curNow.Add(20 * time.Minute)
	curNowMu.Unlock()
	mgr.triggerCheck("", "periodic")
	waitWorkerIdle()
	if metaHits.Load() != 1 {
		t.Fatalf("expected periodic check within rate-limit window to be skipped, hits=%d", metaHits.Load())
	}

	// 3. Explicit admin check bypasses rate-limit backoff immediately even while rate limited.
	triggered, _, err := mgr.triggerCheck("app-a", "admin_plugin_check")
	if err != nil || !triggered {
		t.Fatalf("expected explicit check triggered, got triggered=%v err=%v", triggered, err)
	}
	waitWorkerIdle()
	if metaHits.Load() != 2 {
		t.Fatalf("expected explicit check to hit API once, got hits=%d", metaHits.Load())
	}

	// 4. Advance past rate-limit reset window -> periodic sweep retries and upgrades both plugins.
	rateLimited.Store(false)
	curNowMu.Lock()
	curNow = curNow.Add(21 * time.Minute)
	curNowMu.Unlock()
	mgr.triggerCheck("", "periodic")
	waitWorkerIdle()
	if metaHits.Load() != 4 {
		t.Fatalf("expected periodic sweep after reset to check both plugins, got hits=%d", metaHits.Load())
	}

	for _, name := range []string{"app-a", "app-b"} {
		inst, err := plugins.LoadOne(stateDir, name)
		if err != nil {
			t.Fatal(err)
		}
		relSt, err := plugins.LoadReleaseState(inst.Dir)
		if err != nil || relSt.Tag != "v2" {
			t.Fatalf("%s: expected Tag=v2, got %+v err=%v", name, relSt, err)
		}
	}
}
