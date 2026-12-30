package plugins

import (
	"cmp"
	"context"
	"crypto/sha256"
	_ "embed"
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

	"github.com/bdatdo0601/fleet/internal/version"
)

const (
	// PocketIDPluginName is the built-in Fleet plugin name for Pocket ID (Passkey OIDC).
	PocketIDPluginName = "pocket-id"
	// PocketIDGitHubRepo is the upstream GitHub release repository for Pocket ID binaries.
	PocketIDGitHubRepo = "pocket-id/pocket-id"
	// SlackerPluginName is the built-in Fleet plugin name for Slack Socket Mode & MCP.
	SlackerPluginName = "slacker"
	// ObservabilityPluginName is the built-in Fleet plugin name for VictoriaMetrics and VictoriaLogs.
	ObservabilityPluginName = "observability"
	// VictoriaMetricsGitHubRepo is the upstream GitHub release repository for VictoriaMetrics binaries.
	VictoriaMetricsGitHubRepo = "VictoriaMetrics/VictoriaMetrics"
	// VictoriaLogsGitHubRepo is the upstream GitHub release repository for VictoriaLogs binaries.
	VictoriaLogsGitHubRepo = "VictoriaMetrics/VictoriaLogs"
)

//go:embed builtin_skills/fleet-slack/SKILL.md
var builtinSlackerSkill []byte

//go:embed builtin_skills/fleet-observability/SKILL.md
var builtinObservabilitySkill []byte

// BuiltinInstallOpts configures installation of a first-class built-in Fleet plugin.
type BuiltinInstallOpts struct {
	Domain  string
	AppURL  string
	GOOS    string
	GOARCH  string
	Fetcher *ReleaseFetcher
}

var builtinRegistry = map[string]bool{
	PocketIDPluginName:      true,
	SlackerPluginName:       true,
	ObservabilityPluginName: true,
}

// CoreBootPlugins lists Layer 1 built-in plugins that run as boot-level system daemons
// so Passkey SSO and observability survive headless reboots without a GUI desktop login.
var CoreBootPlugins = []string{
	PocketIDPluginName,
	ObservabilityPluginName,
}

// IsCoreBootPlugin reports whether name is a Layer 1 core built-in plugin managed as a boot-level daemon.
func IsCoreBootPlugin(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case PocketIDPluginName, ObservabilityPluginName:
		return true
	default:
		return false
	}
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

// BuiltinManifest returns the canonical manifest for a built-in plugin by name.
func BuiltinManifest(name, ver, appURL string) (Manifest, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case PocketIDPluginName:
		return BuiltinPocketIDManifest(ver, appURL), nil
	case SlackerPluginName:
		return BuiltinSlackerManifest(ver), nil
	case ObservabilityPluginName:
		return BuiltinObservabilityManifest(ver), nil
	default:
		return Manifest{}, fmt.Errorf("unknown built-in plugin %q", name)
	}
}

// BuiltinSlackerManifest returns the canonical normalized manifest for the built-in slacker plugin.
func BuiltinSlackerManifest(ver string) Manifest {
	resolvedVer := cmp.Or(strings.TrimSpace(ver), version.Version, "dev")
	m := Manifest{
		Name:         SlackerPluginName,
		Version:      resolvedVer,
		Description:  "Multi-account Slack Socket Mode dispatcher, MCP server & UI (mesh-only)",
		Source:       "builtin:" + SlackerPluginName,
		Capabilities: []string{CapabilitySpawn, CapabilityTrackedPaths, CapabilityConversation},
		Service: &ServiceConfig{
			Upstream: "http://127.0.0.1:18421",
			Health:   "/healthz",
			Command:  []string{"fleet", "plugin-runtime", SlackerPluginName},
			Env: map[string]string{
				"HOST":     "127.0.0.1",
				"PORT":     "18421",
				"DATA_DIR": "${DATA_DIR}",
			},
		},
		Edge: &EdgeConfig{
			Subdomain: SlackerPluginName,
			Exposure:  EdgeExposureAdminOnly,
			Auth: &EdgeAuthConfig{
				Mode:         EdgeAuthModeSSO,
				MachinePaths: []string{"/healthz"},
			},
		},
		ToolProvider: &ToolProviderConfig{
			Protocol: "mcp-http",
			Endpoint: "http://127.0.0.1:18421/mcp",
		},
		Packs: []PackManifest{
			{
				Slug:        "fleet-slack",
				Description: "Multi-account Slack messaging, search, reactions, and dispatcher mappings",
				SkillDir:    "skills/fleet-slack",
				Endpoint:    "http://127.0.0.1:18421/mcp",
				Exposure:    PackExposureConfig{Profile: "any"},
				Approval:    PackApprovalConfig{Default: "writes_only"},
			},
		},
		MCP: &MCPConfig{
			URL:       "http://127.0.0.1:18421/mcp",
			Transport: "streamable-http",
			Exposure:  "all_devices",
		},
		Conversation: &ConversationConfig{
			Provider: "slack",
			ReadTool: "mcp__slacker__read_messages",
		},
		Events: &EventsConfig{
			EmitsPrefix: "slack.",
			StreamSources: []PluginStreamSourceConfig{
				{Name: "events", URL: "http://127.0.0.1:18421/events/stream"},
			},
			Subscribes: []string{"topic.binding.upserted", "topic.binding.closed"},
			Webhook:    "http://127.0.0.1:18421/webhooks/fleet",
		},
		Skills: []string{"skills/fleet-slack"},
		Secrets: &SecretsConfig{
			Vault: defaultSecretsVault,
			Item:  "plugin-" + SlackerPluginName,
			Fields: []SecretFieldSpec{
				{
					Env:         "APP_TOKEN",
					Field:       "app_token",
					Required:    true,
					Description: "Slack Socket Mode app-level token (xapp-...)",
				},
				{
					Env:         "USER_TOKEN",
					Field:       "user_token",
					Required:    true,
					Description: "Slack workspace OAuth user token (xoxp-...)",
				},
				{
					Env:         "BOT_TOKEN",
					Field:       "bot_token",
					Description: "Optional Slack bot OAuth token (xoxb-...)",
				},
				{
					Env:         "SIGNING_SECRET",
					Field:       "signing_secret",
					Description: "Optional Slack Events API HTTP webhook signing secret",
				},
			},
		},
	}
	return normalizeManifest(m)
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
			Exposure:  EdgeExposureMeshOnly,
			Auth: &EdgeAuthConfig{
				Mode: EdgeAuthModeNone,
			},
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

func preserveBuiltinSecrets(stateDir, name string, m *Manifest) {
	if m == nil || m.Secrets == nil {
		return
	}
	existing, err := LoadOne(stateDir, name)
	if err != nil || existing.Manifest.Secrets == nil {
		return
	}
	if existing.Manifest.Secrets.Vault != "" {
		m.Secrets.Vault = existing.Manifest.Secrets.Vault
	}
	if existing.Manifest.Secrets.Item != "" {
		m.Secrets.Item = existing.Manifest.Secrets.Item
	}
	if len(existing.Manifest.Secrets.Profiles) > 0 {
		m.Secrets.Profiles = append([]string(nil), existing.Manifest.Secrets.Profiles...)
	}
}

func installBuiltinSlacker(stateDir string) (InstalledPlugin, ReleaseState, error) {
	tmpStage, err := os.MkdirTemp("", "fleet-builtin-slacker-*")
	if err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	defer func() { _ = os.RemoveAll(tmpStage) }()

	skillDir := filepath.Join(tmpStage, skillsSubdir, "fleet-slack")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), builtinSlackerSkill, 0o644); err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}

	relVer := cmp.Or(strings.TrimSpace(version.Version), "dev")
	manifest := BuiltinSlackerManifest(relVer)
	preserveBuiltinSecrets(stateDir, SlackerPluginName, &manifest)

	inst, err := stageAndInstallBuiltin(stateDir, manifest, tmpStage)
	if err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	st := ReleaseState{
		Source:      "builtin:" + SlackerPluginName,
		Tag:         version.String(),
		InstalledAt: now,
		CheckedAt:   now,
	}
	if err := SaveReleaseState(inst.Dir, st); err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	return inst, st, nil
}

// InstallBuiltin downloads, SHA-256 verifies, and installs a first-class built-in Fleet plugin (e.g. pocket-id, slacker).
func InstallBuiltin(ctx context.Context, stateDir, name, tag string, opts BuiltinInstallOpts) (InstalledPlugin, ReleaseState, error) {
	cleanName := strings.ToLower(strings.TrimSpace(name))
	switch cleanName {
	case SlackerPluginName:
		return installBuiltinSlacker(stateDir)
	case ObservabilityPluginName:
		return installBuiltinObservability(ctx, stateDir, tag, opts)
	case PocketIDPluginName:
	default:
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
	payload, etag, err := resolveBuiltinReleasePayload(
		ctx,
		opts.Fetcher,
		PocketIDGitHubRepo,
		tag,
		func(string) []string { return []string{assetName, "checksums.txt"} },
	)
	if err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	hexDigest, err := downloadVerifiedBinaryFromPayload(
		ctx,
		opts.Fetcher,
		payload,
		assetName,
		"checksums.txt",
		filepath.Join(tmpStage, runtimeSubdir, PocketIDPluginName),
	)
	if err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	relTag := payload.TagName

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
	switch inst.Manifest.Name {
	case SlackerPluginName:
		prevState, _ := LoadReleaseState(inst.Dir)
		wantTag := version.String()
		if prevState.Tag == wantTag {
			return UpdateResult{Name: inst.Manifest.Name, OldTag: prevState.Tag, NewTag: wantTag, Plugin: inst}, nil
		}
		updatedInst, newState, err := installBuiltinSlacker(stateDir)
		if err != nil {
			return UpdateResult{Name: inst.Manifest.Name, OldTag: prevState.Tag, Plugin: inst, Err: err}, err
		}
		return UpdateResult{
			Name:    inst.Manifest.Name,
			OldTag:  prevState.Tag,
			NewTag:  newState.Tag,
			Updated: true,
			Plugin:  updatedInst,
		}, nil
	case ObservabilityPluginName:
		return updateBuiltinObservability(ctx, stateDir, inst, fetcher)
	case PocketIDPluginName:
		return updateBuiltinPocketID(ctx, stateDir, inst, fetcher)
	default:
		return UpdateResult{Name: inst.Manifest.Name, Plugin: inst}, nil
	}
}

func updateBuiltinPocketID(ctx context.Context, stateDir string, inst InstalledPlugin, fetcher *ReleaseFetcher) (UpdateResult, error) {
	prevState, _ := LoadReleaseState(inst.Dir)
	res := UpdateResult{Name: inst.Manifest.Name, OldTag: prevState.Tag, Plugin: inst}
	store, tErr := fetcher.effectiveTrustStore(stateDir)
	if tErr != nil {
		res.Err = tErr
		return res, tErr
	}
	pol, hasPol := fetcher.trustPolicy(PocketIDGitHubRepo, store)
	if shouldSkipUnsignedAutoUpdate(fetcher, pol, hasPol) {
		res.SkippedReason = UnsignedAutoUpdateSkipReason
		return res, nil
	}
	now := time.Now().UTC().Format(time.RFC3339)
	assetName := pocketIDAssetName("", "")

	var (
		payload ghReleasePayload
		etag    string
		notMod  bool
		err     error
	)
	if webBase := fetcher.webBase(); webBase != "" {
		latestTag, ok, wErr := fetcher.resolveLatestTagViaWeb(ctx, PocketIDGitHubRepo)
		if wErr != nil {
			res.Err = wErr
			return res, wErr
		}
		if ok {
			if skippedRes, skipped := checkReleaseUpdateSkip(inst, prevState, latestTag, prevState.ETag, now, false); skipped {
				return skippedRes, nil
			}
			payload = directReleasePayload(webBase, PocketIDGitHubRepo, latestTag, assetName, "checksums.txt")
		}
	}
	if payload.TagName == "" && !notMod {
		payload, etag, notMod, err = fetcher.fetchReleaseMetadata(ctx, PocketIDGitHubRepo, "", prevState.ETag)
		if err != nil {
			res.Err = err
			return res, err
		}
		if skippedRes, skipped := checkReleaseUpdateSkip(inst, prevState, payload.TagName, etag, now, notMod); skipped {
			return skippedRes, nil
		}
	}

	tmpStage, err := os.MkdirTemp("", "fleet-builtin-upd-*")
	if err != nil {
		res.Err = err
		return res, err
	}
	defer func() { _ = os.RemoveAll(tmpStage) }()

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
