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
