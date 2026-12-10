package plugins

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	// PocketIDPluginName is the built-in Fleet plugin name for Pocket ID (Passkey OIDC).
	PocketIDPluginName = "pocket-id"
	// PocketIDGitHubRepo is the upstream GitHub release repository for Pocket ID binaries.
	PocketIDGitHubRepo = "pocket-id/pocket-id"
)

// BuiltinInstallOpts configures installation of a first-class built-in Fleet plugin.
type BuiltinInstallOpts struct {
	Domain  string
	AppURL  string
	GOOS    string
	GOARCH  string
	Fetcher *ReleaseFetcher
}

var builtinRegistry = map[string]bool{
	PocketIDPluginName: true,
}

// ParseBuiltinRef parses `builtin:<name>[@tag]` or bare built-in plugin names (e.g. `pocket-id`, `pocket-id@v2.19.3`).
func ParseBuiltinRef(raw string) (name, tag string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", "", false
	}
	trimmed = strings.TrimPrefix(trimmed, "builtin:")
	if n, t, hasTag := strings.Cut(trimmed, "@"); hasTag {
		name, tag = strings.ToLower(strings.TrimSpace(n)), strings.TrimSpace(t)
		if tag == "" || !ghTagRe.MatchString(tag) || strings.Contains(tag, "..") {
			return "", "", false
		}
	} else {
		name = strings.ToLower(trimmed)
	}
	if !builtinRegistry[name] {
		return "", "", false
	}
	return name, tag, true
}

// BuiltinPocketIDManifest returns the canonical normalized manifest for the built-in pocket-id plugin.
func BuiltinPocketIDManifest(version, appURL string) Manifest {
	resolvedAppURL := cmp.Or(strings.TrimRight(strings.TrimSpace(appURL), "/"), "http://127.0.0.1:1411")
	env := map[string]string{
		"HOST":        "127.0.0.1",
		"PORT":        "1411",
		"APP_URL":     resolvedAppURL,
		"TRUST_PROXY": "true",
		"UPLOAD_PATH": "${DATA_DIR}/uploads",
	}
	if major, ok := parseSemverMajor(version); ok && major < 3 {
		env["DB_CONNECTION_STRING"] = "${DATA_DIR}/pocket-id.db"
	} else {
		env["DB_CONNECTION_STRING"] = "${DATA_DIR}"
		env["CACHE_PATH"] = "${DATA_DIR}/cache"
	}
	m := Manifest{
		Name:        PocketIDPluginName,
		Version:     cmp.Or(strings.TrimSpace(version), "latest"),
		Description: "Passkey-first OIDC identity provider (mesh-only)",
		Source:      "builtin:" + PocketIDPluginName,
		Service: &ServiceConfig{
			Upstream: "http://127.0.0.1:1411",
			Health:   "/healthz",
			Command:  []string{"./runtime/pocket-id"},
			Env:      env,
		},
		Secrets: &SecretsConfig{
			Vault: defaultSecretsVault,
			Item:  "plugin-" + PocketIDPluginName,
			Fields: []SecretFieldSpec{
				{
					Env:         "ENCRYPTION_KEY",
					Field:       "encryption_key",
					Required:    true,
					Generate:    "hex32",
					Description: "Pocket ID encryption key for token signing keys at rest",
				},
			},
		},
		Edge: &EdgeConfig{
			Subdomain: "auth",
			Exposure:  defaultEdgeExposure,
		},
	}
	return normalizeManifest(m)
}

func resolveBuiltinAppURL(opts BuiltinInstallOpts) (string, error) {
	if u := strings.TrimRight(strings.TrimSpace(opts.AppURL), "/"); u != "" {
		return u, nil
	}
	domain := strings.ToLower(strings.TrimRight(strings.TrimSpace(opts.Domain), "."))
	if domain == "" {
		return "", errors.New("mesh domain is required for pocket-id WebAuthn APP_URL (run on lighthouse with TLS configured, or pass --domain <mesh-domain> or --app-url <url>)")
	}
	return "https://auth." + domain, nil
}

func pocketIDAssetName(goos, goarch string) string {
	osName := cmp.Or(strings.TrimSpace(goos), runtime.GOOS)
	archName := cmp.Or(strings.TrimSpace(goarch), runtime.GOARCH)
	name := fmt.Sprintf("pocket-id_%s_%s", osName, archName)
	if osName == "windows" {
		name += ".exe"
	}
	return name
}

func findReleaseAssetsByName(assets []ghReleaseAsset, binName, sumName string) (binAsset, sumAsset ghReleaseAsset, err error) {
	for _, a := range assets {
		switch a.Name {
		case binName:
			binAsset = a
		case sumName:
			sumAsset = a
		}
	}
	if binAsset.URL == "" {
		return ghReleaseAsset{}, ghReleaseAsset{}, fmt.Errorf("release does not contain binary asset %q", binName)
	}
	if sumAsset.URL == "" {
		return ghReleaseAsset{}, ghReleaseAsset{}, fmt.Errorf("release does not contain checksums asset %q", sumName)
	}
	return binAsset, sumAsset, nil
}

func reconcilePocketIDManifestEnv(m *Manifest, version string) {
	if m == nil || m.Service == nil {
		return
	}
	major, ok := parseSemverMajor(version)
	if !ok || major < 3 {
		return
	}
	if m.Service.Env == nil {
		m.Service.Env = make(map[string]string)
	}
	if m.Service.Env["DB_CONNECTION_STRING"] == "${DATA_DIR}/pocket-id.db" {
		m.Service.Env["DB_CONNECTION_STRING"] = "${DATA_DIR}"
	}
	if strings.TrimSpace(m.Service.Env["CACHE_PATH"]) == "" {
		m.Service.Env["CACHE_PATH"] = "${DATA_DIR}/cache"
	}
}

func downloadVerifiedBinaryFromPayload(
	ctx context.Context,
	fetcher *ReleaseFetcher,
	payload ghReleasePayload,
	assetName, checksumsName, dstPath string,
) (hexDigest string, err error) {
	binAsset, sumAsset, err := findReleaseAssetsByName(payload.Assets, assetName, checksumsName)
	if err != nil {
		return "", err
	}

	sumResp, err := fetcher.doGet(ctx, sumAsset.URL, "application/octet-stream", "")
	if err != nil {
		return "", err
	}
	sumBytes, rErr := io.ReadAll(io.LimitReader(sumResp.Body, maxMetadataJSONBytes+1))
	_ = sumResp.Body.Close()
	if rErr != nil {
		return "", rErr
	}
	if sumResp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: HTTP %d", checksumsName, sumResp.StatusCode)
	}
	wantHex, err := parseSHA256Sums(sumBytes, binAsset.Name)
	if err != nil {
		return "", err
	}

	binResp, err := fetcher.doGet(ctx, binAsset.URL, "application/octet-stream", "")
	if err != nil {
		return "", err
	}
	defer func() { _ = binResp.Body.Close() }()
	if binResp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: HTTP %d", binAsset.Name, binResp.StatusCode)
	}

	if err := os.MkdirAll(filepath.Dir(dstPath), 0o755); err != nil {
		return "", err
	}
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(binResp.Body, maxReleaseTarBytes+1))
	closeErr := out.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}
	if n > maxReleaseTarBytes {
		return "", fmt.Errorf("binary %s exceeds %d byte limit", binAsset.Name, maxReleaseTarBytes)
	}
	gotHex := hex.EncodeToString(h.Sum(nil))
	if gotHex != wantHex {
		return "", fmt.Errorf("SHA-256 mismatch for %s: got %s want %s", binAsset.Name, gotHex, wantHex)
	}
	return gotHex, nil
}

func downloadVerifiedBinaryAsset(
	ctx context.Context,
	fetcher *ReleaseFetcher,
	repo, tag, prevETag, assetName, checksumsName, dstPath string,
) (relTag, etag, hexDigest string, notMod bool, err error) {
	payload, newETag, notModified, err := fetcher.fetchReleaseMetadata(ctx, repo, tag, prevETag)
	if err != nil {
		return "", "", "", false, err
	}
	if notModified {
		return "", cmp.Or(newETag, prevETag), "", true, nil
	}
	gotHex, err := downloadVerifiedBinaryFromPayload(ctx, fetcher, payload, assetName, checksumsName, dstPath)
	if err != nil {
		return "", "", "", false, err
	}
	return payload.TagName, newETag, gotHex, false, nil
}

func stageAndInstallBuiltin(stateDir string, m Manifest, tmpStage string) (InstalledPlugin, error) {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return InstalledPlugin{}, err
	}
	b = append(b, '\n')
	if err := os.WriteFile(filepath.Join(tmpStage, manifestFileName), b, 0o600); err != nil {
		return InstalledPlugin{}, err
	}
	return Install(stateDir, tmpStage)
}

// InstallBuiltin downloads, SHA-256 verifies, and installs a first-class built-in Fleet plugin (e.g. pocket-id).
func InstallBuiltin(ctx context.Context, stateDir, name, tag string, opts BuiltinInstallOpts) (InstalledPlugin, ReleaseState, error) {
	cleanName := strings.ToLower(strings.TrimSpace(name))
	if cleanName != PocketIDPluginName {
		return InstalledPlugin{}, ReleaseState{}, fmt.Errorf("unknown built-in plugin %q", name)
	}
	appURL, err := resolveBuiltinAppURL(opts)
	if err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	tmpStage, err := os.MkdirTemp("", "fleet-builtin-pocketid-*")
	if err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	defer func() { _ = os.RemoveAll(tmpStage) }()

	assetName := pocketIDAssetName(opts.GOOS, opts.GOARCH)
	relTag, etag, hexDigest, _, err := downloadVerifiedBinaryAsset(
		ctx,
		opts.Fetcher,
		PocketIDGitHubRepo,
		tag,
		"",
		assetName,
		"checksums.txt",
		filepath.Join(tmpStage, runtimeSubdir, PocketIDPluginName),
	)
	if err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}

	manifest := BuiltinPocketIDManifest(strings.TrimPrefix(relTag, "v"), appURL)
	if trimmedTag := strings.TrimSpace(tag); trimmedTag != "" {
		manifest.Source = "builtin:" + PocketIDPluginName + "@" + trimmedTag
	}
	inst, err := stageAndInstallBuiltin(stateDir, manifest, tmpStage)
	if err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	st := ReleaseState{
		Source:      "builtin:" + PocketIDPluginName,
		Tag:         relTag,
		ETag:        etag,
		AssetName:   assetName,
		SHA256:      hexDigest,
		InstalledAt: now,
		CheckedAt:   now,
	}
	if err := SaveReleaseState(inst.Dir, st); err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	return inst, st, nil
}

func updateBuiltinPlugin(ctx context.Context, stateDir string, inst InstalledPlugin, fetcher *ReleaseFetcher) (UpdateResult, error) {
	if inst.Manifest.Name != PocketIDPluginName {
		return UpdateResult{Name: inst.Manifest.Name, Plugin: inst}, nil
	}
	prevState, _ := LoadReleaseState(inst.Dir)
	res := UpdateResult{Name: inst.Manifest.Name, OldTag: prevState.Tag, Plugin: inst}

	payload, etag, notMod, err := fetcher.fetchReleaseMetadata(ctx, PocketIDGitHubRepo, "", prevState.ETag)
	if err != nil {
		res.Err = err
		return res, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if skippedRes, skipped := checkReleaseUpdateSkip(inst, prevState, payload.TagName, etag, now, notMod); skipped {
		return skippedRes, nil
	}

	tmpStage, err := os.MkdirTemp("", "fleet-builtin-upd-*")
	if err != nil {
		res.Err = err
		return res, err
	}
	defer func() { _ = os.RemoveAll(tmpStage) }()

	assetName := pocketIDAssetName("", "")
	hexDigest, err := downloadVerifiedBinaryFromPayload(
		ctx,
		fetcher,
		payload,
		assetName,
		"checksums.txt",
		filepath.Join(tmpStage, runtimeSubdir, PocketIDPluginName),
	)
	if err != nil {
		res.Err = err
		return res, err
	}

	nextManifest := inst.Manifest
	if nextManifest.Service != nil {
		svc := *nextManifest.Service
		svc.Env = maps.Clone(svc.Env)
		nextManifest.Service = &svc
	}
	nextManifest.Version = cmp.Or(strings.TrimPrefix(payload.TagName, "v"), nextManifest.Version)
	reconcilePocketIDManifestEnv(&nextManifest, payload.TagName)
	updatedInst, err := stageAndInstallBuiltin(stateDir, nextManifest, tmpStage)
	if err != nil {
		res.Err = err
		return res, err
	}
	newState := ReleaseState{
		Source:      "builtin:" + PocketIDPluginName,
		Tag:         payload.TagName,
		ETag:        etag,
		AssetName:   assetName,
		SHA256:      hexDigest,
		InstalledAt: now,
		CheckedAt:   now,
	}
	if err := SaveReleaseState(updatedInst.Dir, newState); err != nil {
		res.Err = err
		return res, err
	}
	res.Updated = true
	res.NewTag = payload.TagName
	res.Plugin = updatedInst
	return res, nil
}
