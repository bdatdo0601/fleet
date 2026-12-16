package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func TestParseBuiltinRef(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in      string
		wantOK  bool
		wantTag string
	}{
		{"pocket-id", true, ""},
		{"builtin:pocket-id", true, ""},
		{"pocket-id@v2.19.3", true, "v2.19.3"},
		{"builtin:pocket-id@v2.19.3", true, "v2.19.3"},
		{"unknown-plugin", false, ""},
		{"github:bdatdo0601/big-boi", false, ""},
		{"pocket-id@../bad", false, ""},
	} {
		name, tag, ok := ParseBuiltinRef(tc.in)
		if ok != tc.wantOK || tag != tc.wantTag {
			t.Fatalf("ParseBuiltinRef(%q) = (%q, %q, %v), want ok=%v tag=%q", tc.in, name, tag, ok, tc.wantOK, tc.wantTag)
		}
	}
}

func TestBuiltinPocketIDInstallUpdateAndChecksumFailure(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	var currentTag atomic.Value
	currentTag.Store("v2.19.3")
	var currentBin, currentSums []byte

	binV1 := []byte("#!/bin/sh\necho pocket-id-v1\n")
	sumV1 := sha256.Sum256(binV1)
	assetName := pocketIDAssetName(runtime.GOOS, runtime.GOARCH)
	currentBin = binV1
	currentSums = []byte(hex.EncodeToString(sumV1[:]) + "  " + assetName + "\n")

	var serverURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag, _ := currentTag.Load().(string)
		switch r.URL.Path {
		case "/repos/pocket-id/pocket-id/releases/latest":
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
					{"name": assetName, "browser_download_url": serverURL + "/dl/" + tag + "/bin"},
					{"name": "checksums.txt", "browser_download_url": serverURL + "/dl/" + tag + "/sums"},
				},
			})
		case "/dl/" + tag + "/bin":
			_, _ = w.Write(currentBin)
		case "/dl/" + tag + "/sums":
			_, _ = w.Write(currentSums)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	serverURL = srv.URL

	fetcher := &ReleaseFetcher{Client: srv.Client(), APIBase: srv.URL, AllowHTTP: true}
	ctx := context.Background()

	// Missing domain fails cleanly.
	if _, _, err := InstallBuiltin(ctx, stateDir, PocketIDPluginName, "", BuiltinInstallOpts{Fetcher: fetcher}); err == nil {
		t.Fatal("expected error when neither domain nor AppURL is provided")
	}

	inst, st, err := InstallBuiltin(ctx, stateDir, PocketIDPluginName, "", BuiltinInstallOpts{
		Domain:  "fleet.example.com",
		Fetcher: fetcher,
	})
	if err != nil {
		t.Fatalf("InstallBuiltin failed: %v", err)
	}
	if inst.Manifest.Edge == nil || inst.Manifest.Edge.Subdomain != "auth" {
		t.Fatalf("expected auth edge subdomain, got %+v", inst.Manifest.Edge)
	}
	if inst.Manifest.Service == nil || inst.Manifest.Service.Env["APP_URL"] != "https://auth.fleet.example.com" {
		t.Fatalf("unexpected service env: %+v", inst.Manifest.Service)
	}
	if st.Tag != "v2.19.3" || st.AssetName != assetName {
		t.Fatalf("unexpected release state: %+v", st)
	}
	info, err := os.Stat(filepath.Join(inst.Dir, "runtime", "pocket-id"))
	if err != nil || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("expected executable runtime/pocket-id, info=%+v err=%v", info, err)
	}

	// Second check returns 304 not modified.
	results, err := UpdateAll(ctx, stateDir, fetcher)
	if err != nil || len(results) != 1 || results[0].Updated || results[0].Err != nil {
		t.Fatalf("expected 304 no-op, got %+v err=%v", results, err)
	}

	// Upgrade to v2.20.0 via UpdateAll preserving APP_URL.
	binV2 := []byte("#!/bin/sh\necho pocket-id-v2\n")
	sumV2 := sha256.Sum256(binV2)
	currentBin = binV2
	currentSums = []byte(hex.EncodeToString(sumV2[:]) + "  " + assetName + "\n")
	currentTag.Store("v2.20.0")

	results, err = UpdateAll(ctx, stateDir, fetcher)
	if err != nil || len(results) != 1 || !results[0].Updated || results[0].NewTag != "v2.20.0" {
		t.Fatalf("expected v2.20.0 upgrade, got %+v err=%v", results, err)
	}
	if results[0].Plugin.Manifest.Service.Env["APP_URL"] != "https://auth.fleet.example.com" {
		t.Fatalf("lost APP_URL across upgrade: %+v", results[0].Plugin.Manifest.Service.Env)
	}
	rawBin, err := os.ReadFile(filepath.Join(inst.Dir, "runtime", "pocket-id"))
	if err != nil || !strings.Contains(string(rawBin), "v2") {
		t.Fatalf("expected v2 binary, got %q err=%v", string(rawBin), err)
	}

	// Checksum mismatch fails closed.
	currentSums = []byte(strings.Repeat("a", 64) + "  " + assetName + "\n")
	currentTag.Store("v2.21.0")
	results, err = UpdateAll(ctx, stateDir, fetcher)
	if err != nil || len(results) != 1 || results[0].Err == nil || !strings.Contains(results[0].Err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected SHA-256 mismatch error, got %+v err=%v", results, err)
	}
}

func TestBuiltinPocketIDManifestVersionsAndPinnedInstall(t *testing.T) {
	t.Parallel()

	v3 := BuiltinPocketIDManifest("3.0.0", "https://auth.fleet.example.com")
	if v3.Service.Env["DB_CONNECTION_STRING"] != "${DATA_DIR}" || v3.Service.Env["CACHE_PATH"] != "${DATA_DIR}/cache" {
		t.Fatalf("unexpected v3 env: %+v", v3.Service.Env)
	}
	latest := BuiltinPocketIDManifest("latest", "https://auth.fleet.example.com")
	if latest.Service.Env["DB_CONNECTION_STRING"] != "${DATA_DIR}" || latest.Service.Env["CACHE_PATH"] != "${DATA_DIR}/cache" {
		t.Fatalf("unexpected latest env: %+v", latest.Service.Env)
	}
	v2 := BuiltinPocketIDManifest("2.19.3", "https://auth.fleet.example.com")
	if v2.Service.Env["DB_CONNECTION_STRING"] != "${DATA_DIR}/pocket-id.db" {
		t.Fatalf("unexpected v2 DB_CONNECTION_STRING: %+v", v2.Service.Env)
	}
	if _, hasCache := v2.Service.Env["CACHE_PATH"]; hasCache {
		t.Fatalf("expected no CACHE_PATH for v2 manifest, got %+v", v2.Service.Env)
	}

	stateDir := t.TempDir()
	binV2 := []byte("#!/bin/sh\necho pocket-id-v2\n")
	sumV2 := sha256.Sum256(binV2)
	assetName := pocketIDAssetName(runtime.GOOS, runtime.GOARCH)
	sums := []byte(hex.EncodeToString(sumV2[:]) + "  " + assetName + "\n")

	var latestHits atomic.Int32
	var serverURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/pocket-id/pocket-id/releases/tags/v2.19.3":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v2.19.3",
				"assets": []map[string]string{
					{"name": assetName, "browser_download_url": serverURL + "/dl/v2.19.3/bin"},
					{"name": "checksums.txt", "browser_download_url": serverURL + "/dl/v2.19.3/sums"},
				},
			})
		case "/repos/pocket-id/pocket-id/releases/latest":
			latestHits.Add(1)
			http.Error(w, "should not query latest when pinned", http.StatusInternalServerError)
		case "/dl/v2.19.3/bin":
			_, _ = w.Write(binV2)
		case "/dl/v2.19.3/sums":
			_, _ = w.Write(sums)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	serverURL = srv.URL

	fetcher := &ReleaseFetcher{Client: srv.Client(), APIBase: srv.URL, AllowHTTP: true}
	ctx := context.Background()

	inst, _, err := InstallBuiltin(ctx, stateDir, PocketIDPluginName, "v2.19.3", BuiltinInstallOpts{
		Domain:  "fleet.example.com",
		Fetcher: fetcher,
	})
	if err != nil {
		t.Fatalf("InstallBuiltin pinned failed: %v", err)
	}
	if inst.Manifest.Source != "builtin:pocket-id@v2.19.3" {
		t.Fatalf("expected pinned source, got %q", inst.Manifest.Source)
	}
	if inst.Manifest.Service.Env["DB_CONNECTION_STRING"] != "${DATA_DIR}/pocket-id.db" {
		t.Fatalf("expected v2 DB_CONNECTION_STRING for pinned v2.19.3, got %+v", inst.Manifest.Service.Env)
	}

	results, err := UpdateAll(ctx, stateDir, fetcher)
	if err != nil || len(results) != 1 || results[0].Updated || results[0].Err != nil || results[0].OldTag != "v2.19.3" {
		t.Fatalf("expected pinned no-op update, got %+v err=%v", results, err)
	}
	if latestHits.Load() != 0 {
		t.Fatalf("expected 0 /releases/latest hits for pinned plugin, got %d", latestHits.Load())
	}
}

func TestBuiltinPocketIDSkipsMajorBumpAndReconcilesV3Env(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	var currentTag atomic.Value
	currentTag.Store("v2.20.0")
	var currentBin, currentSums []byte
	var dlHits atomic.Int32

	binV2 := []byte("#!/bin/sh\necho pocket-id-v2\n")
	sumV2 := sha256.Sum256(binV2)
	assetName := pocketIDAssetName(runtime.GOOS, runtime.GOARCH)
	currentBin = binV2
	currentSums = []byte(hex.EncodeToString(sumV2[:]) + "  " + assetName + "\n")

	var serverURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag, _ := currentTag.Load().(string)
		switch r.URL.Path {
		case "/repos/pocket-id/pocket-id/releases/latest":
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
					{"name": assetName, "browser_download_url": serverURL + "/dl/" + tag + "/bin"},
					{"name": "checksums.txt", "browser_download_url": serverURL + "/dl/" + tag + "/sums"},
				},
			})
		case "/dl/" + tag + "/bin":
			dlHits.Add(1)
			_, _ = w.Write(currentBin)
		case "/dl/" + tag + "/sums":
			_, _ = w.Write(currentSums)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	serverURL = srv.URL

	fetcher := &ReleaseFetcher{Client: srv.Client(), APIBase: srv.URL, AllowHTTP: true}
	ctx := context.Background()

	inst, _, err := InstallBuiltin(ctx, stateDir, PocketIDPluginName, "", BuiltinInstallOpts{
		Domain:  "fleet.example.com",
		Fetcher: fetcher,
	})
	if err != nil {
		t.Fatalf("InstallBuiltin v2 failed: %v", err)
	}
	dlHits.Store(0)

	// Publishing v3.0.0 triggers major-version guard without downloading binary.
	currentTag.Store("v3.0.0")
	results, err := UpdateAll(ctx, stateDir, fetcher)
	if err != nil || len(results) != 1 || results[0].Updated || results[0].Err != nil {
		t.Fatalf("expected skipped major bump, got %+v err=%v", results, err)
	}
	if results[0].NewTag != "v3.0.0" || !strings.Contains(results[0].SkippedReason, "major version bump") {
		t.Fatalf("expected SkippedReason for major bump, got %+v", results[0])
	}
	if dlHits.Load() != 0 {
		t.Fatalf("expected 0 binary downloads on skipped major bump, got %d", dlHits.Load())
	}
	rawBin, err := os.ReadFile(filepath.Join(inst.Dir, "runtime", "pocket-id"))
	if err != nil || !strings.Contains(string(rawBin), "pocket-id-v2") {
		t.Fatalf("expected v2 binary preserved, got %q err=%v", string(rawBin), err)
	}

	// Subsequent check hits 304 Not Modified without downloading.
	results, err = UpdateAll(ctx, stateDir, fetcher)
	if err != nil || len(results) != 1 || results[0].Updated || results[0].Err != nil || dlHits.Load() != 0 {
		t.Fatalf("expected 304 after skipped major bump, got %+v dlHits=%d err=%v", results, dlHits.Load(), err)
	}

	// Simulate an existing v3.0.0 plugin that still had legacy DB_CONNECTION_STRING and verify v3.0.1 reconciles it.
	legacyManifest := BuiltinPocketIDManifest("2.19.3", "https://auth.fleet.example.com")
	legacyManifest.Version = "3.0.0"
	if err := persistManifestSource(inst.Dir, legacyManifest); err != nil {
		t.Fatalf("persist legacy manifest: %v", err)
	}
	if err := SaveReleaseState(inst.Dir, ReleaseState{Source: "builtin:pocket-id", Tag: "v3.0.0"}); err != nil {
		t.Fatalf("save v3.0.0 state: %v", err)
	}
	binV3 := []byte("#!/bin/sh\necho pocket-id-v3.0.1\n")
	sumV3 := sha256.Sum256(binV3)
	currentBin = binV3
	currentSums = []byte(hex.EncodeToString(sumV3[:]) + "  " + assetName + "\n")
	currentTag.Store("v3.0.1")

	results, err = UpdateAll(ctx, stateDir, fetcher)
	if err != nil || len(results) != 1 || !results[0].Updated || results[0].NewTag != "v3.0.1" {
		t.Fatalf("expected v3.0.1 upgrade, got %+v err=%v", results, err)
	}
	env := results[0].Plugin.Manifest.Service.Env
	if env["DB_CONNECTION_STRING"] != "${DATA_DIR}" || env["CACHE_PATH"] != "${DATA_DIR}/cache" {
		t.Fatalf("expected reconciled v3 env, got %+v", env)
	}
}

func TestInstallBuiltinSlackerPreservesProfilesAndSkill(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	inst, rel, err := InstallBuiltin(t.Context(), stateDir, "slacker", "", BuiltinInstallOpts{})
	if err != nil {
		t.Fatalf("InstallBuiltin slacker: %v", err)
	}
	if inst.Manifest.Name != SlackerPluginName || rel.Source != "builtin:slacker" {
		t.Fatalf("unexpected slacker install: %+v %+v", inst.Manifest, rel)
	}
	if !inst.Manifest.HasCapability(CapabilitySpawn) || !inst.Manifest.HasCapability(CapabilityTrackedPaths) || !inst.Manifest.HasCapability(CapabilityConversation) {
		t.Fatalf("expected spawn/tracked_paths/conversation capabilities, got %+v", inst.Manifest.Capabilities)
	}
	if inst.Manifest.MCP == nil || inst.Manifest.MCP.Exposure != "all_devices" {
		t.Fatalf("expected all_devices MCP exposure, got %+v", inst.Manifest.MCP)
	}
	skillBytes, err := os.ReadFile(filepath.Join(inst.Dir, "skills", "fleet-slack", "SKILL.md"))
	if err != nil {
		t.Fatalf("expected bundled fleet-slack SKILL.md: %v", err)
	}
	skillText := string(skillBytes)
	for _, want := range []string{"sync_to_fleet: true", "fleet_delivery: disk", "mcp_servers: [slacker]"} {
		if !strings.Contains(skillText, want) {
			t.Fatalf("expected fleet-slack SKILL.md to contain %q, got:\n%s", want, skillText)
		}
	}

	if err := AddManifestSecretsProfiles(stateDir, SlackerPluginName, "purplefish"); err != nil {
		t.Fatal(err)
	}
	reinstalled, _, err := InstallBuiltin(t.Context(), stateDir, "slacker", "", BuiltinInstallOpts{})
	if err != nil {
		t.Fatalf("reinstall builtin:slacker: %v", err)
	}
	if len(reinstalled.Manifest.Secrets.Profiles) != 1 || reinstalled.Manifest.Secrets.Profiles[0] != "purplefish" {
		t.Fatalf("expected preserved secrets profile purplefish across reinstall, got %+v", reinstalled.Manifest.Secrets)
	}
}

func TestBuiltinPocketIDUsesWebRedirectWithoutAPICalls(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	var currentTag atomic.Value
	currentTag.Store("v2.19.3")
	var currentBin, currentSums []byte

	binV1 := []byte("#!/bin/sh\necho pocket-id-v2.19.3\n")
	sumV1 := sha256.Sum256(binV1)
	assetName := pocketIDAssetName(runtime.GOOS, runtime.GOARCH)
	currentBin = binV1
	currentSums = []byte(hex.EncodeToString(sumV1[:]) + "  " + assetName + "\n")

	webSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag, _ := currentTag.Load().(string)
		switch r.URL.Path {
		case "/pocket-id/pocket-id/releases/latest":
			if r.Method != http.MethodHead {
				http.Error(w, "expected HEAD", http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Location", "/pocket-id/pocket-id/releases/tag/"+tag)
			w.WriteHeader(http.StatusFound)
		case "/pocket-id/pocket-id/releases/download/" + tag + "/" + assetName:
			_, _ = w.Write(currentBin)
		case "/pocket-id/pocket-id/releases/download/" + tag + "/checksums.txt":
			_, _ = w.Write(currentSums)
		case "/pocket-id/pocket-id/releases/download/v2.19.3/" + assetName:
			_, _ = w.Write(binV1)
		case "/pocket-id/pocket-id/releases/download/v2.19.3/checksums.txt":
			_, _ = w.Write([]byte(hex.EncodeToString(sumV1[:]) + "  " + assetName + "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer webSrv.Close()

	var apiHits atomic.Int32
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		apiHits.Add(1)
		w.Header().Set("X-RateLimit-Remaining", "0")
		http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
	}))
	defer apiSrv.Close()

	fetcher := &ReleaseFetcher{
		Client:    webSrv.Client(),
		APIBase:   apiSrv.URL,
		WebBase:   webSrv.URL,
		AllowHTTP: true,
	}
	ctx := context.Background()

	inst, st, err := InstallBuiltin(ctx, stateDir, PocketIDPluginName, "", BuiltinInstallOpts{
		Domain:  "fleet.example.com",
		Fetcher: fetcher,
	})
	if err != nil {
		t.Fatalf("InstallBuiltin failed: %v", err)
	}
	if st.Tag != "v2.19.3" || apiHits.Load() != 0 {
		t.Fatalf("expected v2.19.3 install with 0 API hits, got tag=%q apiHits=%d", st.Tag, apiHits.Load())
	}

	// No-op check succeeds without touching API.
	results, err := UpdateAll(ctx, stateDir, fetcher)
	if err != nil || len(results) != 1 || results[0].Updated || results[0].Err != nil || apiHits.Load() != 0 {
		t.Fatalf("expected 0-API no-op update, got %+v apiHits=%d err=%v", results, apiHits.Load(), err)
	}

	// Minor upgrade v2.19.3 -> v2.20.0 succeeds via web redirect and direct asset URL.
	binV2 := []byte("#!/bin/sh\necho pocket-id-v2.20.0\n")
	sumV2 := sha256.Sum256(binV2)
	currentBin = binV2
	currentSums = []byte(hex.EncodeToString(sumV2[:]) + "  " + assetName + "\n")
	currentTag.Store("v2.20.0")

	results, err = UpdateAll(ctx, stateDir, fetcher)
	if err != nil || len(results) != 1 || !results[0].Updated || results[0].NewTag != "v2.20.0" || apiHits.Load() != 0 {
		t.Fatalf("expected v2.20.0 upgrade with 0 API hits, got %+v apiHits=%d err=%v", results, apiHits.Load(), err)
	}
	rawBin, err := os.ReadFile(filepath.Join(inst.Dir, "runtime", "pocket-id"))
	if err != nil || !strings.Contains(string(rawBin), "v2.20.0") {
		t.Fatalf("expected updated binary contents, got %q err=%v", string(rawBin), err)
	}

	// Major bump v2.20.0 -> v3.0.0 is skipped without touching API.
	currentTag.Store("v3.0.0")
	results, err = UpdateAll(ctx, stateDir, fetcher)
	if err != nil || len(results) != 1 || results[0].Updated || results[0].Err != nil || !strings.Contains(results[0].SkippedReason, "major version bump") || apiHits.Load() != 0 {
		t.Fatalf("expected major bump skip with 0 API hits, got %+v apiHits=%d err=%v", results, apiHits.Load(), err)
	}

	// Pinned install also uses direct web download without API calls.
	pinnedDir := t.TempDir()
	pinnedInst, pinnedSt, err := InstallBuiltin(ctx, pinnedDir, PocketIDPluginName, "v2.19.3", BuiltinInstallOpts{
		Domain:  "fleet.example.com",
		Fetcher: fetcher,
	})
	if err != nil || pinnedSt.Tag != "v2.19.3" || pinnedInst.Manifest.Source != "builtin:pocket-id@v2.19.3" || apiHits.Load() != 0 {
		t.Fatalf("expected pinned install with 0 API hits, got inst=%+v st=%+v apiHits=%d err=%v", pinnedInst.Manifest, pinnedSt, apiHits.Load(), err)
	}
}
