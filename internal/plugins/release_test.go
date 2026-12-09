package plugins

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
	"strings"
	"sync/atomic"
	"testing"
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
