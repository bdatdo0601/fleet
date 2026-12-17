package plugins

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func buildTestPluginTarGz(t *testing.T, files map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		mode := int64(0o644)
		if strings.HasSuffix(name, ".sh") || strings.HasSuffix(name, ".mjs") {
			mode = 0o755
		}
		hdr := &tar.Header{
			Name: name,
			Mode: mode,
			Size: int64(len(content)),
		}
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

func TestParseSourceRef(t *testing.T) {
	t.Parallel()
	if repo, tag, ok := ParseSourceRef("github:bdatdo0601/big-boi"); !ok || repo != "bdatdo0601/big-boi" || tag != "" {
		t.Fatalf("got repo=%q tag=%q ok=%v", repo, tag, ok)
	}
	if repo, tag, ok := ParseSourceRef("github:bdatdo0601/big-boi@v2.0.1"); !ok || repo != "bdatdo0601/big-boi" || tag != "v2.0.1" {
		t.Fatalf("got repo=%q tag=%q ok=%v", repo, tag, ok)
	}
	for _, bad := range []string{"", "https://github.com/a/b", "github:a/../b", "github:onlyowner", "github:a/b@../evil"} {
		if _, _, ok := ParseSourceRef(bad); ok {
			t.Fatalf("expected invalid source %q", bad)
		}
	}
}

func TestInstallFromReleaseUpdateAllAndETag304(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	var currentTag atomic.Value
	currentTag.Store("develop-v1")
	var currentTar, currentSums []byte

	tarV1, hexV1 := buildTestPluginTarGz(t, map[string]string{
		"manifest.json": `{
  "name": "big-boi",
  "version": "2.0.0",
  "source": "github:bdatdo0601/big-boi",
  "service": { "upstream": "http://127.0.0.1:7810", "command": ["node", "./runtime/daemon.mjs"] },
  "skills": ["./skills/big-boi"]
}`,
		"skills/big-boi/SKILL.md": "---\nname: big-boi\ndescription: v1\n---\nBody\n",
		"runtime/daemon.mjs":      "console.log('v1');\n",
	})
	currentTar = tarV1
	currentSums = []byte(hexV1 + "  big-boi-plugin.tar.gz\n")

	var serverURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag, _ := currentTag.Load().(string)
		switch r.URL.Path {
		case "/repos/bdatdo0601/big-boi/releases/latest":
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
					{"name": "big-boi-plugin.tar.gz", "browser_download_url": serverURL + "/dl/" + tag + ".tar.gz"},
					{"name": "SHA256SUMS", "browser_download_url": serverURL + "/dl/" + tag + ".sums"},
				},
			})
		case "/dl/" + tag + ".tar.gz":
			_, _ = w.Write(currentTar)
		case "/dl/" + tag + ".sums":
			_, _ = w.Write(currentSums)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	serverURL = srv.URL

	fetcher := &ReleaseFetcher{Client: srv.Client(), APIBase: srv.URL, AllowHTTP: true}
	ctx := context.Background()

	inst, st, err := InstallFromRelease(ctx, stateDir, "github:bdatdo0601/big-boi", fetcher)
	if err != nil {
		t.Fatalf("InstallFromRelease failed: %v", err)
	}
	if st.Tag != "develop-v1" || st.SHA256 != hexV1 {
		t.Fatalf("unexpected release state: %+v", st)
	}
	if _, err := os.Stat(filepath.Join(inst.Dir, "runtime", "daemon.mjs")); err != nil {
		t.Fatalf("expected extracted runtime/daemon.mjs: %v", err)
	}

	// Second check hits ETag 304 -> Updated=false
	results, err := UpdateAll(ctx, stateDir, fetcher)
	if err != nil || len(results) != 1 || results[0].Updated || results[0].Err != nil {
		t.Fatalf("expected 304 no-op update, got %+v err=%v", results, err)
	}

	// Publish v2 -> UpdateAll upgrades cleanly
	tarV2, hexV2 := buildTestPluginTarGz(t, map[string]string{
		"manifest.json": `{
  "name": "big-boi",
  "version": "2.0.1",
  "source": "github:bdatdo0601/big-boi",
  "service": { "upstream": "http://127.0.0.1:7810", "command": ["node", "./runtime/daemon.mjs"] },
  "skills": ["./skills/big-boi"]
}`,
		"skills/big-boi/SKILL.md": "---\nname: big-boi\ndescription: v2\n---\nBody v2\n",
		"runtime/daemon.mjs":      "console.log('v2');\n",
	})
	currentTar = tarV2
	currentSums = []byte(hexV2 + "  big-boi-plugin.tar.gz\n")
	currentTag.Store("develop-v2")

	results, err = UpdateAll(ctx, stateDir, fetcher)
	if err != nil || len(results) != 1 || !results[0].Updated || results[0].NewTag != "develop-v2" {
		t.Fatalf("expected v2 upgrade, got %+v err=%v", results, err)
	}
	rawRuntime, err := os.ReadFile(filepath.Join(inst.Dir, "runtime", "daemon.mjs"))
	if err != nil || !strings.Contains(string(rawRuntime), "v2") {
		t.Fatalf("expected v2 runtime contents, got %q err=%v", string(rawRuntime), err)
	}
}

func TestInstallFromReleaseRejectsSHA256Mismatch(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	tarBytes, _ := buildTestPluginTarGz(t, map[string]string{
		"manifest.json": `{"name":"bad","version":"1.0.0"}`,
	})
	var serverURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/bdatdo0601/bad/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v1",
				"assets": []map[string]string{
					{"name": "bad-plugin.tar.gz", "browser_download_url": serverURL + "/dl.tar.gz"},
					{"name": "SHA256SUMS", "browser_download_url": serverURL + "/sums"},
				},
			})
		case "/dl.tar.gz":
			_, _ = w.Write(tarBytes)
		case "/sums":
			_, _ = w.Write([]byte(strings.Repeat("0", 64) + "  bad-plugin.tar.gz\n"))
		}
	}))
	defer srv.Close()
	serverURL = srv.URL

	fetcher := &ReleaseFetcher{Client: srv.Client(), APIBase: srv.URL, AllowHTTP: true}
	if _, _, err := InstallFromRelease(context.Background(), stateDir, "github:bdatdo0601/bad", fetcher); err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected SHA-256 mismatch error, got %v", err)
	}
}

func TestSemverMajorGuard(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		tag     string
		wantMaj int
		wantOK  bool
	}{
		{"v3.0.0", 3, true},
		{"2.19.3", 2, true},
		{"v1.2.0-rc.1", 1, true},
		{"develop-v1", 0, false},
		{"develop-20261210204132-f182101", 0, false},
		{"latest", 0, false},
		{"", 0, false},
	} {
		maj, ok := parseSemverMajor(tc.tag)
		if ok != tc.wantOK || maj != tc.wantMaj {
			t.Fatalf("parseSemverMajor(%q) = (%d, %v), want (%d, %v)", tc.tag, maj, ok, tc.wantMaj, tc.wantOK)
		}
	}

	for _, tc := range []struct {
		oldTag string
		newTag string
		want   bool
	}{
		{"v2.19.3", "v3.0.0", true},
		{"2.0.0", "3.1.0", true},
		{"v2.19.3", "v2.20.0", false},
		{"v3.0.0", "v3.1.0", false},
		{"develop-v1", "develop-v2", false},
		{"develop-20261210-aaa", "develop-20261210-bbb", false},
		{"", "v3.0.0", false},
	} {
		if got := isMajorVersionBump(tc.oldTag, tc.newTag); got != tc.want {
			t.Fatalf("isMajorVersionBump(%q, %q) = %v, want %v", tc.oldTag, tc.newTag, got, tc.want)
		}
	}
}

func TestUpdatePluginSkipsMajorBump(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	var currentTag atomic.Value
	currentTag.Store("v1.2.0")
	var dlHits atomic.Int32

	tarV1, hexV1 := buildTestPluginTarGz(t, map[string]string{
		"manifest.json": `{
  "name": "app",
  "version": "1.2.0",
  "source": "github:acme/app"
}`,
	})

	var serverURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag, _ := currentTag.Load().(string)
		switch r.URL.Path {
		case "/repos/acme/app/releases/latest":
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
					{"name": "app-plugin.tar.gz", "browser_download_url": serverURL + "/dl/" + tag + ".tar.gz"},
					{"name": "SHA256SUMS", "browser_download_url": serverURL + "/dl/" + tag + ".sums"},
				},
			})
		case "/dl/" + tag + ".tar.gz":
			dlHits.Add(1)
			_, _ = w.Write(tarV1)
		case "/dl/" + tag + ".sums":
			_, _ = w.Write([]byte(hexV1 + "  app-plugin.tar.gz\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	serverURL = srv.URL

	fetcher := &ReleaseFetcher{Client: srv.Client(), APIBase: srv.URL, AllowHTTP: true}
	ctx := context.Background()

	if _, _, err := InstallFromRelease(ctx, stateDir, "github:acme/app", fetcher); err != nil {
		t.Fatalf("InstallFromRelease failed: %v", err)
	}
	dlHits.Store(0)

	currentTag.Store("v2.0.0")
	results, err := UpdateAll(ctx, stateDir, fetcher)
	if err != nil || len(results) != 1 || results[0].Updated || results[0].Err != nil {
		t.Fatalf("expected skipped major bump, got %+v err=%v", results, err)
	}
	if results[0].NewTag != "v2.0.0" || !strings.Contains(results[0].SkippedReason, "major version bump") {
		t.Fatalf("unexpected skipped result: %+v", results[0])
	}
	if dlHits.Load() != 0 {
		t.Fatalf("expected 0 tarball downloads on skipped major bump, got %d", dlHits.Load())
	}

	// Subsequent check hits 304 without downloading.
	results, err = UpdateAll(ctx, stateDir, fetcher)
	if err != nil || len(results) != 1 || results[0].Updated || results[0].Err != nil || dlHits.Load() != 0 {
		t.Fatalf("expected 304 no-op after skipped major bump, got %+v dlHits=%d err=%v", results, dlHits.Load(), err)
	}
}

func TestPickReleaseAssetsForTarget(t *testing.T) {
	t.Parallel()

	multiArch := []ghReleaseAsset{
		{Name: "big-boi-plugin-v2.0.0-darwin-arm64.tar.gz", URL: "https://example.com/darwin-arm64.tar.gz"},
		{Name: "big-boi-plugin-v2.0.0-darwin-amd64.tar.gz", URL: "https://example.com/darwin-amd64.tar.gz"},
		{Name: "big-boi-plugin-v2.0.0-linux-amd64.tar.gz", URL: "https://example.com/linux-amd64.tar.gz"},
		{Name: "SHA256SUMS", URL: "https://example.com/SHA256SUMS"},
	}

	tarAsset, sumAsset, err := pickReleaseAssetsForTarget(multiArch, "darwin", "arm64")
	if err != nil || tarAsset.Name != "big-boi-plugin-v2.0.0-darwin-arm64.tar.gz" || sumAsset.Name != "SHA256SUMS" {
		t.Fatalf("darwin/arm64 pick = (%+v, %+v, %v)", tarAsset, sumAsset, err)
	}

	tarAsset, _, err = pickReleaseAssetsForTarget(multiArch, "linux", "amd64")
	if err != nil || tarAsset.Name != "big-boi-plugin-v2.0.0-linux-amd64.tar.gz" {
		t.Fatalf("linux/amd64 pick = (%+v, %v)", tarAsset, err)
	}

	if _, _, err := pickReleaseAssetsForTarget(multiArch, "linux", "arm64"); err == nil || !strings.Contains(err.Error(), "no plugin bundle for linux/arm64") {
		t.Fatalf("expected clear error for missing target linux/arm64, got %v", err)
	}

	legacy := []ghReleaseAsset{
		{Name: "big-boi-plugin.tar.gz", URL: "https://example.com/legacy.tar.gz"},
		{Name: "SHA256SUMS", URL: "https://example.com/SHA256SUMS"},
	}
	tarAsset, _, err = pickReleaseAssetsForTarget(legacy, "linux", "arm64")
	if err != nil || tarAsset.Name != "big-boi-plugin.tar.gz" {
		t.Fatalf("legacy fallback pick = (%+v, %v)", tarAsset, err)
	}
}

func TestAutoUpdateGitHubReposAndMatching(t *testing.T) {
	t.Parallel()
	disabled := false

	cases := []struct {
		name      string
		manifest  Manifest
		wantRepos []string
		matchRepo string
		wantMatch bool
	}{
		{
			name:      "github unpinned",
			manifest:  Manifest{Name: "big-boi", Source: "github:bdatdo0601/big-boi"},
			wantRepos: []string{"bdatdo0601/big-boi"},
			matchRepo: "BDATDO0601/big-boi",
			wantMatch: true,
		},
		{
			name:      "github pinned tag",
			manifest:  Manifest{Name: "big-boi", Source: "github:bdatdo0601/big-boi@v2.0.0"},
			wantRepos: nil,
			matchRepo: "bdatdo0601/big-boi",
			wantMatch: false,
		},
		{
			name:      "auto_update disabled",
			manifest:  Manifest{Name: "big-boi", Source: "github:bdatdo0601/big-boi", AutoUpdate: &disabled},
			wantRepos: nil,
			matchRepo: "bdatdo0601/big-boi",
			wantMatch: false,
		},
		{
			name:      "builtin pocket-id",
			manifest:  Manifest{Name: "pocket-id", Source: "builtin:pocket-id"},
			wantRepos: []string{PocketIDGitHubRepo},
			matchRepo: PocketIDGitHubRepo,
			wantMatch: true,
		},
		{
			name:      "builtin observability",
			manifest:  Manifest{Name: "observability", Source: "builtin:observability"},
			wantRepos: []string{VictoriaMetricsGitHubRepo},
			matchRepo: VictoriaMetricsGitHubRepo,
			wantMatch: true,
		},
		{
			name:      "builtin slacker",
			manifest:  Manifest{Name: "slacker", Source: "builtin:slacker"},
			wantRepos: nil,
			matchRepo: "bdatdo0601/fleet",
			wantMatch: false,
		},
	}

	for _, tc := range cases {
		got := AutoUpdateGitHubRepos(tc.manifest)
		if !slices.Equal(got, tc.wantRepos) {
			t.Fatalf("%s: AutoUpdateGitHubRepos = %v, want %v", tc.name, got, tc.wantRepos)
		}
		if m := MatchesAutoUpdateRepo(tc.manifest, tc.matchRepo); m != tc.wantMatch {
			t.Fatalf("%s: MatchesAutoUpdateRepo(%q) = %v, want %v", tc.name, tc.matchRepo, m, tc.wantMatch)
		}
	}
	if MatchesAutoUpdateRepo(Manifest{Name: "big-boi", Source: "github:bdatdo0601/big-boi"}, " ") {
		t.Fatal("expected empty repo not to match")
	}
}

func TestGenericPluginUpdateUsesWebRedirectAndFallsBack(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	tarV1, hexV1 := buildTestPluginTarGz(t, map[string]string{
		"manifest.json": `{"name":"demo","version":"1.0.0","source":"github:acme/demo"}`,
	})
	tarV11, hexV11 := buildTestPluginTarGz(t, map[string]string{
		"manifest.json": `{"name":"demo","version":"1.1.0","source":"github:acme/demo"}`,
	})
	tarV12, hexV12 := buildTestPluginTarGz(t, map[string]string{
		"manifest.json": `{"name":"demo","version":"1.2.0","source":"github:acme/demo"}`,
	})

	var dlAuthHeader atomic.Value
	dlAuthHeader.Store("")
	dlSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth := r.Header.Get("Authorization"); auth != "" {
			dlAuthHeader.Store(auth)
		}
		switch r.URL.Path {
		case "/v1.0.0.tar.gz":
			_, _ = w.Write(tarV1)
		case "/v1.0.0.sums":
			_, _ = w.Write([]byte(hexV1 + "  demo-plugin.tar.gz\n"))
		case "/v1.1.0.tar.gz":
			_, _ = w.Write(tarV11)
		case "/v1.1.0.sums":
			_, _ = w.Write([]byte(hexV11 + "  demo-plugin.tar.gz\n"))
		case "/v1.2.0.tar.gz":
			_, _ = w.Write(tarV12)
		case "/v1.2.0.sums":
			_, _ = w.Write([]byte(hexV12 + "  demo-plugin.tar.gz\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer dlSrv.Close()

	var currentTag atomic.Value
	currentTag.Store("v1.0.0")
	var webPrivateMode atomic.Bool
	var headHits atomic.Int32
	webSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/acme/demo/releases/latest" {
			headHits.Add(1)
			if webPrivateMode.Load() {
				http.NotFound(w, r)
				return
			}
			tag, _ := currentTag.Load().(string)
			w.Header().Set("Location", "/acme/demo/releases/tag/"+tag)
			w.WriteHeader(http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	defer webSrv.Close()

	var latestAPIHits, tagAPIHits atomic.Int32
	var apiAuthHeader atomic.Value
	apiAuthHeader.Store("")
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiAuthHeader.Store(r.Header.Get("Authorization"))
		tag, _ := currentTag.Load().(string)
		writeRelease := func(relTag string) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": relTag,
				"assets": []map[string]string{
					{"name": "demo-plugin.tar.gz", "browser_download_url": dlSrv.URL + "/" + relTag + ".tar.gz"},
					{"name": "SHA256SUMS", "browser_download_url": dlSrv.URL + "/" + relTag + ".sums"},
				},
			})
		}
		switch r.URL.Path {
		case "/repos/acme/demo/releases/latest":
			latestAPIHits.Add(1)
			writeRelease(tag)
		case "/repos/acme/demo/releases/tags/" + tag:
			tagAPIHits.Add(1)
			writeRelease(tag)
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiSrv.Close()

	fetcher := &ReleaseFetcher{
		APIBase:   apiSrv.URL,
		WebBase:   webSrv.URL,
		AllowHTTP: true,
	}
	ctx := context.Background()

	if _, _, err := InstallFromRelease(ctx, stateDir, "github:acme/demo", fetcher); err != nil {
		t.Fatalf("InstallFromRelease failed: %v", err)
	}
	latestAPIHits.Store(0)
	tagAPIHits.Store(0)
	headHits.Store(0)

	// 1. No-op update checks WebBase HEAD only -> 0 API hits.
	results, err := UpdateAll(ctx, stateDir, fetcher)
	if err != nil || len(results) != 1 || results[0].Updated || results[0].Err != nil {
		t.Fatalf("expected no-op update, got %+v err=%v", results, err)
	}
	if headHits.Load() != 1 || latestAPIHits.Load() != 0 || tagAPIHits.Load() != 0 {
		t.Fatalf("expected 1 HEAD and 0 API calls on no-op, got head=%d latestAPI=%d tagAPI=%d", headHits.Load(), latestAPIHits.Load(), tagAPIHits.Load())
	}

	// 2. Major bump v2.0.0 is skipped via WebBase HEAD -> 0 API hits.
	currentTag.Store("v2.0.0")
	results, err = UpdateAll(ctx, stateDir, fetcher)
	if err != nil || len(results) != 1 || results[0].Updated || results[0].Err != nil || !strings.Contains(results[0].SkippedReason, "major version bump") {
		t.Fatalf("expected skipped major bump, got %+v err=%v", results, err)
	}
	if headHits.Load() != 2 || latestAPIHits.Load() != 0 || tagAPIHits.Load() != 0 {
		t.Fatalf("expected 0 API calls on major bump skip, got head=%d latestAPI=%d tagAPI=%d", headHits.Load(), latestAPIHits.Load(), tagAPIHits.Load())
	}

	// 3. Minor bump v1.1.0 hits tags endpoint once to list assets, never /releases/latest.
	currentTag.Store("v1.1.0")
	results, err = UpdateAll(ctx, stateDir, fetcher)
	if err != nil || len(results) != 1 || !results[0].Updated || results[0].NewTag != "v1.1.0" {
		t.Fatalf("expected v1.1.0 upgrade, got %+v err=%v", results, err)
	}
	if headHits.Load() != 3 || latestAPIHits.Load() != 0 || tagAPIHits.Load() != 1 {
		t.Fatalf("expected 1 tag API hit and 0 latest API hits, got head=%d latestAPI=%d tagAPI=%d", headHits.Load(), latestAPIHits.Load(), tagAPIHits.Load())
	}

	// 4. WebBase 404 (private repo) falls back to APIBase /releases/latest.
	webPrivateMode.Store(true)
	currentTag.Store("v1.2.0")
	results, err = UpdateAll(ctx, stateDir, fetcher)
	if err != nil || len(results) != 1 || !results[0].Updated || results[0].NewTag != "v1.2.0" {
		t.Fatalf("expected fallback upgrade to v1.2.0, got %+v err=%v", results, err)
	}
	if latestAPIHits.Load() != 1 {
		t.Fatalf("expected 1 /releases/latest fallback hit, got %d", latestAPIHits.Load())
	}

	// 5. Authenticated fetcher skips WebBase HEAD, sends Bearer token only to APIBase, never to dlSrv.
	headBefore := headHits.Load()
	latestBefore := latestAPIHits.Load()
	dlAuthHeader.Store("")
	authFetcher := &ReleaseFetcher{
		APIBase:     apiSrv.URL,
		WebBase:     webSrv.URL,
		AllowHTTP:   true,
		GitHubToken: "ghp_secret",
	}
	webPrivateMode.Store(false)
	currentTag.Store("v1.1.0")
	// Reset release state tag to v1.0.0 so UpdatePlugin downloads v1.1.0 from dlSrv.
	inst, err := LoadOne(stateDir, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveReleaseState(inst.Dir, ReleaseState{Source: "github:acme/demo", Tag: "v1.0.0"}); err != nil {
		t.Fatal(err)
	}
	res, err := UpdatePlugin(ctx, stateDir, "demo", authFetcher)
	if err != nil || !res.Updated || res.NewTag != "v1.1.0" {
		t.Fatalf("expected authenticated update to v1.1.0, got %+v err=%v", res, err)
	}
	if headHits.Load() != headBefore || latestAPIHits.Load() != latestBefore+1 {
		t.Fatalf("expected authenticated update to query APIBase directly, headDelta=%d latestDelta=%d", headHits.Load()-headBefore, latestAPIHits.Load()-latestBefore)
	}
	if got := apiAuthHeader.Load().(string); got != "Bearer ghp_secret" {
		t.Fatalf("expected Bearer token on APIBase, got %q", got)
	}
	if got := dlAuthHeader.Load().(string); got != "" {
		t.Fatalf("expected no Authorization header leaked to asset host, got %q", got)
	}
}

func TestParseRateLimitError(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 20, 0, 0, 0, time.UTC)
	resetAt := now.Add(35 * time.Minute)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/a/reset/releases/latest":
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(resetAt.Unix(), 10))
			http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
		case "/repos/a/retry-after/releases/latest":
			w.Header().Set("Retry-After", "120")
			http.Error(w, "too many requests", http.StatusTooManyRequests)
		case "/repos/a/body-only/releases/latest":
			http.Error(w, `{"message":"API rate limit exceeded for 1.2.3.4"}`, http.StatusForbidden)
		case "/repos/a/plain-403/releases/latest":
			http.Error(w, "forbidden", http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	fetcher := &ReleaseFetcher{Client: srv.Client(), APIBase: srv.URL, AllowHTTP: true}
	ctx := context.Background()

	_, _, _, err := fetcher.fetchReleaseMetadata(ctx, "a/reset", "", "")
	rlErr, ok := errors.AsType[*RateLimitError](err)
	if !ok {
		t.Fatalf("expected *RateLimitError for 403 reset, got %T: %v", err, err)
	}
	if got := rlErr.RetryDelay(now); got != 35*time.Minute+5*time.Second {
		t.Fatalf("RetryDelay(reset) = %s, want 35m5s", got)
	}

	_, _, _, err = fetcher.fetchReleaseMetadata(ctx, "a/retry-after", "", "")
	rlErr, ok = errors.AsType[*RateLimitError](err)
	if !ok {
		t.Fatalf("expected *RateLimitError for 429 retry-after, got %T: %v", err, err)
	}
	if got := rlErr.RetryDelay(now); got != 120*time.Second {
		t.Fatalf("RetryDelay(retry-after) = %s, want 2m0s", got)
	}

	_, _, _, err = fetcher.fetchReleaseMetadata(ctx, "a/body-only", "", "")
	rlErr, ok = errors.AsType[*RateLimitError](err)
	if !ok {
		t.Fatalf("expected *RateLimitError for 403 body message, got %T: %v", err, err)
	}
	if got := rlErr.RetryDelay(now); got != 0 {
		t.Fatalf("RetryDelay(body-only) = %s, want 0", got)
	}

	_, _, _, err = fetcher.fetchReleaseMetadata(ctx, "a/plain-403", "", "")
	if err == nil {
		t.Fatal("expected error for plain 403")
	}
	if _, isRL := errors.AsType[*RateLimitError](err); isRL {
		t.Fatalf("expected plain 403 not to be classified as RateLimitError: %v", err)
	}
}
