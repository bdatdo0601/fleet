package plugins

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func writeTestTrustStore(t *testing.T, stateDir string, store PluginTrustStore) {
	t.Helper()
	b, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(PluginTrustStorePath(stateDir), append(b, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func generateTestEd25519Keypair(t *testing.T) (pubB64, pubRawURL string, priv ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(pub), base64.RawURLEncoding.EncodeToString(pub), priv
}

func TestVerifySHA256SumsSignature(t *testing.T) {
	t.Parallel()
	pubStd, pubRawURL, priv := generateTestEd25519Keypair(t)
	otherPub, _, _ := generateTestEd25519Keypair(t)

	sums := []byte(strings.Repeat("a", 64) + "  demo-plugin.tar.gz\n")
	rawSig := ed25519.Sign(priv, sums)
	b64Sig := []byte(base64.StdEncoding.EncodeToString(rawSig) + "\n")
	rawURLSig := []byte(base64.RawURLEncoding.EncodeToString(rawSig))

	if err := VerifySHA256SumsSignature(sums, rawSig, []string{pubStd}); err != nil {
		t.Fatalf("expected raw signature with std pubkey to verify: %v", err)
	}
	if err := VerifySHA256SumsSignature(sums, b64Sig, []string{pubRawURL}); err != nil {
		t.Fatalf("expected base64 signature with rawurl pubkey to verify: %v", err)
	}
	if err := VerifySHA256SumsSignature(sums, rawURLSig, []string{otherPub, pubStd}); err != nil {
		t.Fatalf("expected second trusted key to verify: %v", err)
	}

	tampered := []byte(strings.Repeat("b", 64) + "  demo-plugin.tar.gz\n")
	if err := VerifySHA256SumsSignature(tampered, rawSig, []string{pubStd}); err == nil {
		t.Fatal("expected tampered SHA256SUMS to fail signature verification")
	}
	if err := VerifySHA256SumsSignature(sums, rawSig, []string{otherPub}); err == nil {
		t.Fatal("expected wrong key to fail signature verification")
	}
	if err := VerifySHA256SumsSignature(sums, nil, []string{pubStd}); err == nil {
		t.Fatal("expected empty signature to fail")
	}
	if err := VerifySHA256SumsSignature(sums, rawSig, nil); err == nil {
		t.Fatal("expected empty trusted keys to fail")
	}
}

func TestTrustStoreLoadSaveAndLookup(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()

	empty, err := LoadPluginTrustStore(stateDir)
	if err != nil || len(empty) != 0 {
		t.Fatalf("expected empty trust store when file absent, got %+v err=%v", empty, err)
	}

	want := PluginTrustStore{
		"Acme/Demo": {
			TrustedKeys:  []string{"key1"},
			PinnedTag:    "v1.0.0",
			PinnedSHA256: strings.Repeat("c", 64),
		},
	}
	writeTestTrustStore(t, stateDir, want)
	loaded, err := LoadPluginTrustStore(stateDir)
	if err != nil {
		t.Fatalf("LoadPluginTrustStore failed: %v", err)
	}
	pol, ok := loaded.Lookup("acme/demo")
	if !ok || pol.PinnedTag != "v1.0.0" || len(pol.TrustedKeys) != 1 {
		t.Fatalf("case-insensitive Lookup failed: pol=%+v ok=%v", pol, ok)
	}
}

func TestReleaseTrustPolicyVerificationAndAutoUpdateSkip(t *testing.T) {
	t.Parallel()
	pubStd, _, priv := generateTestEd25519Keypair(t)
	wrongPub, _, _ := generateTestEd25519Keypair(t)

	tarV1, hexV1 := buildTestPluginTarGz(t, map[string]string{
		"manifest.json": `{"name":"trusted","version":"1.0.0","source":"github:acme/trusted"}`,
	})
	tarV2, hexV2 := buildTestPluginTarGz(t, map[string]string{
		"manifest.json": `{"name":"trusted","version":"1.1.0","source":"github:acme/trusted"}`,
	})
	sumsV1 := []byte(hexV1 + "  trusted-plugin.tar.gz\n")
	sumsV2 := []byte(hexV2 + "  trusted-plugin.tar.gz\n")
	sigV1 := []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, sumsV1)))
	sigV2 := []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, sumsV2)))

	var currentTag atomic.Value
	currentTag.Store("v1.0.0")
	var currentTar, currentSums, currentSig []byte
	var includeSig atomic.Bool
	var dlHits atomic.Int32
	currentTar, currentSums, currentSig = tarV1, sumsV1, sigV1
	includeSig.Store(true)

	var baseURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tag, _ := currentTag.Load().(string)
		switch r.URL.Path {
		case "/repos/acme/trusted/releases/latest":
			assets := []map[string]string{
				{"name": "trusted-plugin.tar.gz", "browser_download_url": baseURL + "/dl/" + tag + ".tar.gz"},
				{"name": "SHA256SUMS", "browser_download_url": baseURL + "/dl/" + tag + ".sums"},
			}
			if includeSig.Load() {
				assets = append(assets, map[string]string{
					"name":                 "SHA256SUMS.sig",
					"browser_download_url": baseURL + "/dl/" + tag + ".sig",
				})
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"tag_name": tag, "assets": assets})
		case "/dl/" + tag + ".tar.gz":
			dlHits.Add(1)
			_, _ = w.Write(currentTar)
		case "/dl/" + tag + ".sums":
			_, _ = w.Write(currentSums)
		case "/dl/" + tag + ".sig":
			_, _ = w.Write(currentSig)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	baseURL = srv.URL

	ctx := context.Background()

	// 1. Valid Ed25519 signature succeeds.
	stateDir := t.TempDir()
	trust := PluginTrustStore{"acme/trusted": {TrustedKeys: []string{pubStd}}}
	fetcher := &ReleaseFetcher{Client: srv.Client(), APIBase: srv.URL, AllowHTTP: true, TrustStore: &trust, AutoUpdate: true}
	inst, st, err := InstallFromRelease(ctx, stateDir, "github:acme/trusted", fetcher)
	if err != nil {
		t.Fatalf("expected signed release to install, got %v", err)
	}
	if inst.Manifest.Name != "trusted" || st.Tag != "v1.0.0" {
		t.Fatalf("unexpected installed state: %+v %+v", inst.Manifest, st)
	}

	// 2. Auto-update with valid signature upgrades cleanly.
	currentTag.Store("v1.1.0")
	currentTar, currentSums, currentSig = tarV2, sumsV2, sigV2
	res, err := UpdatePlugin(ctx, stateDir, "trusted", fetcher)
	if err != nil || !res.Updated || res.NewTag != "v1.1.0" {
		t.Fatalf("expected signed auto-update to succeed, got %+v err=%v", res, err)
	}

	// 3. Tampered SHA256SUMS rejected before tarball download.
	currentTag.Store("v1.2.0")
	currentSums = []byte(strings.Repeat("0", 64) + "  trusted-plugin.tar.gz\n")
	dlHits.Store(0)
	if _, err := UpdatePlugin(ctx, stateDir, "trusted", fetcher); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("expected signature verification error for tampered SHA256SUMS, got %v", err)
	}
	if dlHits.Load() != 0 {
		t.Fatalf("expected 0 tarball downloads when signature fails, got %d", dlHits.Load())
	}

	// 4. Wrong trusted key rejected before tarball download.
	currentSums = sumsV2
	wrongTrust := PluginTrustStore{"acme/trusted": {TrustedKeys: []string{wrongPub}}}
	wrongFetcher := &ReleaseFetcher{Client: srv.Client(), APIBase: srv.URL, AllowHTTP: true, TrustStore: &wrongTrust}
	if _, _, err := InstallFromRelease(ctx, t.TempDir(), "github:acme/trusted", wrongFetcher); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("expected wrong key to fail, got %v", err)
	}
	if dlHits.Load() != 0 {
		t.Fatalf("expected 0 tarball downloads for wrong key, got %d", dlHits.Load())
	}

	// 5. Missing SHA256SUMS.sig asset rejected when trusted keys are required.
	includeSig.Store(false)
	if _, _, err := InstallFromRelease(ctx, t.TempDir(), "github:acme/trusted", fetcher); err == nil || !strings.Contains(err.Error(), "SHA256SUMS.sig") {
		t.Fatalf("expected missing SHA256SUMS.sig error, got %v", err)
	}

	// 6. Pinned tag + SHA256 succeeds without SHA256SUMS.sig, rejects wrong tag/digest.
	currentTag.Store("v1.0.0")
	currentTar, currentSums = tarV1, sumsV1
	pinTrust := PluginTrustStore{"acme/trusted": {PinnedTag: "v1.0.0", PinnedSHA256: hexV1}}
	pinFetcher := &ReleaseFetcher{Client: srv.Client(), APIBase: srv.URL, AllowHTTP: true, TrustStore: &pinTrust, AutoUpdate: true}
	if _, _, err := InstallFromRelease(ctx, t.TempDir(), "github:acme/trusted", pinFetcher); err != nil {
		t.Fatalf("expected pinned tag+sha256 to install without sig, got %v", err)
	}
	currentTag.Store("v1.1.0")
	currentTar, currentSums = tarV2, sumsV2
	if _, _, err := InstallFromRelease(ctx, t.TempDir(), "github:acme/trusted", pinFetcher); err == nil || !strings.Contains(err.Error(), "pinned") {
		t.Fatalf("expected mismatched pinned release to fail, got %v", err)
	}

	// 7. Unsigned auto-update skips cleanly without error or tarball download.
	currentTag.Store("v1.1.0")
	emptyTrust := PluginTrustStore{}
	autoUnsignedFetcher := &ReleaseFetcher{Client: srv.Client(), APIBase: srv.URL, AllowHTTP: true, TrustStore: &emptyTrust, AutoUpdate: true}
	dlHits.Store(0)
	skipRes, err := UpdatePlugin(ctx, stateDir, "trusted", autoUnsignedFetcher)
	if err != nil || skipRes.Updated || skipRes.SkippedReason != UnsignedAutoUpdateSkipReason {
		t.Fatalf("expected clean unsigned auto-update skip, got %+v err=%v", skipRes, err)
	}
	if dlHits.Load() != 0 {
		t.Fatalf("expected 0 downloads when unsigned auto-update is skipped, got %d", dlHits.Load())
	}

	// 8. Loading plugin-trust.json from stateDir automatically enforces policy when Fetcher.TrustStore is nil.
	diskTrustDir := t.TempDir()
	writeTestTrustStore(t, diskTrustDir, wrongTrust)
	includeSig.Store(true)
	currentSig = sigV2
	nilStoreFetcher := &ReleaseFetcher{Client: srv.Client(), APIBase: srv.URL, AllowHTTP: true}
	if _, _, err := InstallFromRelease(ctx, diskTrustDir, "github:acme/trusted", nilStoreFetcher); err == nil || !strings.Contains(err.Error(), "signature") {
		t.Fatalf("expected disk plugin-trust.json to reject untrusted release, got %v", err)
	}
}

func TestBuiltinPluginsSkipUnsignedAutoUpdate(t *testing.T) {
	ctx := context.Background()
	stateDir := t.TempDir()
	emptyTrust := PluginTrustStore{}
	fetcher := &ReleaseFetcher{TrustStore: &emptyTrust, AutoUpdate: true}

	for _, name := range []string{PocketIDPluginName, ObservabilityPluginName} {
		pDir := filepath.Join(stateDir, "plugins", name)
		if err := os.MkdirAll(pDir, 0o755); err != nil {
			t.Fatal(err)
		}
		mf := Manifest{Name: name, Version: "v1.0.0", Source: "builtin:" + name}
		raw, _ := json.Marshal(mf)
		if err := os.WriteFile(filepath.Join(pDir, manifestFileName), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := UpdatePlugin(ctx, stateDir, name, fetcher)
		if err != nil {
			t.Fatalf("UpdatePlugin(%s) unexpected error: %v", name, err)
		}
		if res.Updated || res.SkippedReason != UnsignedAutoUpdateSkipReason {
			t.Fatalf("expected %s unsigned auto-update skipped, got %+v", name, res)
		}
	}
}
