package plugins

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

var essentialPersesPluginPrefixes = []string{
	"Prometheus-",
	"VictoriaLogs-",
	"LogExplorer-",
	"LogsTable-",
	"TimeSeriesChart-",
	"StatChart-",
	"GaugeChart-",
	"BarChart-",
	"Table-",
	"TimeSeriesTable-",
	"Markdown-",
	"StaticListVariable-",
	"DatasourceVariable-",
}

// BuiltinObservabilityManifest returns the canonical normalized manifest for builtin:observability.
func BuiltinObservabilityManifest(ver string) Manifest {
	m := Manifest{
		Name:        ObservabilityPluginName,
		Version:     cmp.Or(strings.TrimSpace(ver), "latest"),
		Description: "VictoriaMetrics, VictoriaLogs, scale-to-zero Perses dashboards (10m idle), and MCP assistant skill",
		Source:      "builtin:" + ObservabilityPluginName,
		Service: &ServiceConfig{
			Upstream: "http://127.0.0.1:18429",
			Health:   "/healthz",
			Command:  []string{"fleet", "plugin-runtime", ObservabilityPluginName},
			Env: map[string]string{
				"HOST":                "127.0.0.1",
				"PORT":                "18429",
				"VM_PORT":             "18428",
				"VL_PORT":             "18431",
				"PERSES_PORT":         "18430",
				"VM_MEMORY_LIMIT":     "128MB",
				"VM_RETENTION":        "90d",
				"VL_MEMORY_LIMIT":     "64MB",
				"VL_RETENTION":        "30d",
				"PERSES_IDLE_TIMEOUT": "10m",
				"DATA_DIR":            "${DATA_DIR}",
				"RUNTIME_DIR":         "${PLUGIN_DIR}/runtime",
			},
		},
		Edge: &EdgeConfig{
			Subdomain: ObservabilityPluginName,
			Exposure:  defaultEdgeExposure,
			Auth: &EdgeAuthConfig{
				Mode:         EdgeAuthModeSSO,
				MachinePaths: []string{"/healthz", "/mcp"},
			},
		},
		MCP: &MCPConfig{
			URL:       "http://127.0.0.1:18429/mcp",
			Transport: "streamable-http",
			Exposure:  "personal_devices",
		},
		Skills: []string{"skills/fleet-observability"},
	}
	return normalizeManifest(m)
}

func victoriaAssetNames(base, tag, goos, goarch string) (archiveName, checksumsName string) {
	osName := cmp.Or(strings.TrimSpace(goos), runtime.GOOS)
	archName := cmp.Or(strings.TrimSpace(goarch), runtime.GOARCH)
	prefix := fmt.Sprintf("%s-%s-%s-%s", base, osName, archName, tag)
	return prefix + ".tar.gz", prefix + "_checksums.txt"
}

func persesAssetNames(tag, goos, goarch string) (archiveName, checksumsName string) {
	osName := cmp.Or(strings.TrimSpace(goos), runtime.GOOS)
	archName := cmp.Or(strings.TrimSpace(goarch), runtime.GOARCH)
	ver := strings.TrimPrefix(strings.TrimSpace(tag), "v")
	return fmt.Sprintf("perses_%s_%s_%s.tar.gz", ver, osName, archName), fmt.Sprintf("perses_%s_checksums.txt", ver)
}

func isEssentialPersesPluginArchive(cleanSlash string) bool {
	if !strings.HasPrefix(cleanSlash, "plugins-archive/") || !strings.HasSuffix(cleanSlash, ".tar.gz") {
		return false
	}
	base := filepath.Base(cleanSlash)
	for _, pref := range essentialPersesPluginPrefixes {
		if strings.HasPrefix(base, pref) {
			return true
		}
	}
	return false
}

func extractSelectedFromTarGz(tarPath string, matchFn func(cleanSlash string) (relDest string, perm os.FileMode, ok bool), dstRoot string) error {
	f, err := os.Open(tarPath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("open gzip: %w", err)
	}
	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(gz)
	count := 0
	var totalBytes int64
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar header: %w", err)
		}
		count++
		if count > maxExtractEntries {
			return fmt.Errorf("archive exceeds %d entry limit", maxExtractEntries)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		clean := strings.TrimPrefix(filepath.ToSlash(filepath.Clean(hdr.Name)), "./")
		if clean == "" || strings.HasPrefix(clean, "../") || strings.Contains(clean, "/../") {
			return fmt.Errorf("unsafe archive entry %q", hdr.Name)
		}
		relDest, perm, ok := matchFn(clean)
		if !ok {
			continue
		}
		target, err := safeArchivePath(dstRoot, relDest)
		if err != nil || target == "" {
			if err != nil {
				return err
			}
			continue
		}
		var modeBits int64 = 0o644
		if perm&0o111 != 0 {
			modeBits = 0o755
		}
		if err := writeTarRegularFile(tr, target, modeBits, hdr.Size, &totalBytes); err != nil {
			return err
		}
	}
	return nil
}

func fetchAndExtractVictoriaBinary(
	ctx context.Context,
	fetcher *ReleaseFetcher,
	payload ghReleasePayload,
	archiveBase, binName, goos, goarch, runtimeDir string,
) (assetName, hexDigest string, err error) {
	tarName, sumName := victoriaAssetNames(archiveBase, payload.TagName, goos, goarch)
	tarAsset, sumAsset, err := findReleaseAssetsByName(payload.Assets, tarName, sumName)
	if err != nil {
		return "", "", err
	}
	dlDir, err := os.MkdirTemp("", "fleet-vic-dl-*")
	if err != nil {
		return "", "", err
	}
	defer func() { _ = os.RemoveAll(dlDir) }()

	tarPath, hexDigest, err := fetcher.downloadVerifiedTarball(ctx, tarAsset, sumAsset, dlDir)
	if err != nil {
		return "", "", err
	}
	var extracted bool
	err = extractSelectedFromTarGz(tarPath, func(clean string) (string, os.FileMode, bool) {
		if filepath.Base(clean) == binName {
			extracted = true
			return binName, 0o755, true
		}
		return "", 0, false
	}, runtimeDir)
	if err != nil {
		return "", "", err
	}
	if !extracted {
		return "", "", fmt.Errorf("archive %s does not contain %s", tarName, binName)
	}
	return tarName, hexDigest, nil
}

func fetchAndExtractPerses(
	ctx context.Context,
	fetcher *ReleaseFetcher,
	goos, goarch, runtimeDir string,
) (tag, assetName, hexDigest string, err error) {
	payload, _, _, err := fetcher.fetchReleaseMetadata(ctx, PersesGitHubRepo, "", "")
	if err != nil {
		return "", "", "", err
	}
	tarName, sumName := persesAssetNames(payload.TagName, goos, goarch)
	tarAsset, sumAsset, err := findReleaseAssetsByName(payload.Assets, tarName, sumName)
	if err != nil {
		return "", "", "", err
	}
	dlDir, err := os.MkdirTemp("", "fleet-perses-dl-*")
	if err != nil {
		return "", "", "", err
	}
	defer func() { _ = os.RemoveAll(dlDir) }()

	tarPath, hexDigest, err := fetcher.downloadVerifiedTarball(ctx, tarAsset, sumAsset, dlDir)
	if err != nil {
		return "", "", "", err
	}
	var extractedBin bool
	err = extractSelectedFromTarGz(tarPath, func(clean string) (string, os.FileMode, bool) {
		if clean == "perses" || filepath.Base(clean) == "perses" && !strings.Contains(clean, "/") {
			extractedBin = true
			return "perses", 0o755, true
		}
		if isEssentialPersesPluginArchive(clean) {
			return filepath.ToSlash(filepath.Join("plugins-archive", filepath.Base(clean))), 0o644, true
		}
		return "", 0, false
	}, runtimeDir)
	if err != nil {
		return "", "", "", err
	}
	if !extractedBin {
		return "", "", "", fmt.Errorf("archive %s does not contain perses binary", tarName)
	}
	return payload.TagName, tarName, hexDigest, nil
}

func installBuiltinObservability(ctx context.Context, stateDir, tag string, opts BuiltinInstallOpts) (InstalledPlugin, ReleaseState, error) {
	vmPayload, etag, _, err := opts.Fetcher.fetchReleaseMetadata(ctx, VictoriaMetricsGitHubRepo, tag, "")
	if err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	return stageObservabilityFromPayload(ctx, stateDir, tag, etag, vmPayload, opts)
}

func stageObservabilityFromPayload(
	ctx context.Context,
	stateDir, pinnedTag, etag string,
	vmPayload ghReleasePayload,
	opts BuiltinInstallOpts,
) (InstalledPlugin, ReleaseState, error) {
	tmpStage, err := os.MkdirTemp("", "fleet-builtin-obs-*")
	if err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	defer func() { _ = os.RemoveAll(tmpStage) }()

	runtimeDir := filepath.Join(tmpStage, runtimeSubdir)
	vmAsset, vmHex, err := fetchAndExtractVictoriaBinary(
		ctx, opts.Fetcher, vmPayload, "victoria-metrics", "victoria-metrics-prod", opts.GOOS, opts.GOARCH, runtimeDir,
	)
	if err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}

	vlPayload, _, _, err := opts.Fetcher.fetchReleaseMetadata(ctx, VictoriaLogsGitHubRepo, "", "")
	if err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	if _, _, err := fetchAndExtractVictoriaBinary(
		ctx, opts.Fetcher, vlPayload, "victoria-logs", "victoria-logs-prod", opts.GOOS, opts.GOARCH, runtimeDir,
	); err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}

	if _, _, _, err := fetchAndExtractPerses(ctx, opts.Fetcher, opts.GOOS, opts.GOARCH, runtimeDir); err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}

	skillDir := filepath.Join(tmpStage, skillsSubdir, "fleet-observability")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), builtinObservabilitySkill, 0o644); err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}

	manifest := BuiltinObservabilityManifest(strings.TrimPrefix(vmPayload.TagName, "v"))
	if trimmedTag := strings.TrimSpace(pinnedTag); trimmedTag != "" {
		manifest.Source = "builtin:" + ObservabilityPluginName + "@" + trimmedTag
	}
	inst, err := stageAndInstallBuiltin(stateDir, manifest, tmpStage)
	if err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	st := ReleaseState{
		Source:      "builtin:" + ObservabilityPluginName,
		Tag:         vmPayload.TagName,
		ETag:        etag,
		AssetName:   vmAsset,
		SHA256:      vmHex,
		InstalledAt: now,
		CheckedAt:   now,
	}
	if err := SaveReleaseState(inst.Dir, st); err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	return inst, st, nil
}

func updateBuiltinObservability(ctx context.Context, stateDir string, inst InstalledPlugin, fetcher *ReleaseFetcher) (UpdateResult, error) {
	prevState, _ := LoadReleaseState(inst.Dir)
	res := UpdateResult{Name: inst.Manifest.Name, OldTag: prevState.Tag, Plugin: inst}

	payload, etag, notMod, err := fetcher.fetchReleaseMetadata(ctx, VictoriaMetricsGitHubRepo, "", prevState.ETag)
	if err != nil {
		res.Err = err
		return res, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if skippedRes, skipped := checkReleaseUpdateSkip(inst, prevState, payload.TagName, etag, now, notMod); skipped {
		return skippedRes, nil
	}
	updatedInst, newState, err := stageObservabilityFromPayload(ctx, stateDir, "", etag, payload, BuiltinInstallOpts{Fetcher: fetcher})
	if err != nil {
		res.Err = err
		return res, err
	}
	return UpdateResult{
		Name:    inst.Manifest.Name,
		OldTag:  prevState.Tag,
		NewTag:  newState.Tag,
		Updated: true,
		Plugin:  updatedInst,
	}, nil
}
