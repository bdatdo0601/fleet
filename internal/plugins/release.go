package plugins

import (
	"archive/tar"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/paths"
)

const (
	releaseStateFileName = ".release-state.json"
	maxMetadataJSONBytes = 1 << 20
	maxReleaseTarBytes   = 256 << 20
	maxExtractEntries    = 8192
)

var (
	ghOwnerRepoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	ghTagRe       = regexp.MustCompile(`^[A-Za-z0-9_.+/@~:-]{1,128}$`)
	semverMajorRe = regexp.MustCompile(`^v?([0-9]+)\.([0-9]+)(?:\.[0-9]+)?(?:[-+].*)?$`)
)

// ReleaseState records the installed GitHub release metadata inside the plugin directory.
type ReleaseState struct {
	Source      string `json:"source"`
	Tag         string `json:"tag"`
	ETag        string `json:"etag,omitempty"`
	AssetName   string `json:"asset_name,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
	InstalledAt string `json:"installed_at,omitempty"`
	CheckedAt   string `json:"checked_at,omitempty"`
}

// ReleaseFetcher downloads plugin releases from GitHub over HTTPS.
type ReleaseFetcher struct {
	Client      *http.Client
	APIBase     string
	AllowHTTP   bool
	GitHubToken string
}

// UpdateResult summarizes an auto-update check or upgrade for a single plugin.
type UpdateResult struct {
	Name          string
	OldTag        string
	NewTag        string
	Updated       bool
	SkippedReason string
	Plugin        InstalledPlugin
	Err           error
}

func parseSemverMajor(tag string) (int, bool) {
	m := semverMajorRe.FindStringSubmatch(strings.TrimSpace(tag))
	if len(m) < 2 {
		return 0, false
	}
	major, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	return major, true
}

func isMajorVersionBump(oldTag, newTag string) bool {
	oldMajor, okOld := parseSemverMajor(oldTag)
	newMajor, okNew := parseSemverMajor(newTag)
	return okOld && okNew && newMajor > oldMajor
}

func majorBumpSkipReason(pluginName, oldTag, newTag string) string {
	return fmt.Sprintf(
		"major version bump %s -> %s blocked by auto-update; back up data and run 'fleet plugin install %s@%s' to upgrade",
		oldTag, newTag, pluginName, newTag,
	)
}

type verifiedRelease struct {
	Tag        string
	ETag       string
	AssetName  string
	Tarball    string
	SHA256Hex  string
	NotModfied bool
}

// ParseSourceRef parses `github:<owner>/<repo>` or `github:<owner>/<repo>@<tag>`.
func ParseSourceRef(raw string) (repo, tag string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "github:") {
		return "", "", false
	}
	rest := strings.TrimPrefix(trimmed, "github:")
	if r, t, hasTag := strings.Cut(rest, "@"); hasTag {
		repo, tag = r, t
		if tag == "" || !ghTagRe.MatchString(tag) || strings.Contains(tag, "..") {
			return "", "", false
		}
	} else {
		repo = rest
	}
	if !ghOwnerRepoRe.MatchString(repo) || strings.Contains(repo, "..") {
		return "", "", false
	}
	return repo, tag, true
}

// LoadReleaseState reads .release-state.json from pluginDir, returning zero state if absent.
func LoadReleaseState(pluginDir string) (ReleaseState, error) {
	raw, err := os.ReadFile(filepath.Join(pluginDir, releaseStateFileName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ReleaseState{}, nil
		}
		return ReleaseState{}, err
	}
	var st ReleaseState
	if err := json.Unmarshal(raw, &st); err != nil {
		return ReleaseState{}, fmt.Errorf("parse %s: %w", releaseStateFileName, err)
	}
	return st, nil
}

// SaveReleaseState persists .release-state.json atomically with mode 0600.
func SaveReleaseState(pluginDir string, st ReleaseState) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = paths.WriteFileAtomic(filepath.Join(pluginDir, releaseStateFileName), b, 0o600, nil, nil)
	return err
}

func (f *ReleaseFetcher) httpClient() *http.Client {
	if f != nil && f.Client != nil {
		return f.Client
	}
	return &http.Client{Timeout: 2 * time.Minute}
}

func (f *ReleaseFetcher) checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("invalid release URL %q", raw)
	}
	if u.Scheme == "https" || (f != nil && f.AllowHTTP && u.Scheme == "http") {
		return nil
	}
	return fmt.Errorf("release URL must use https: %q", raw)
}

func (f *ReleaseFetcher) githubToken() string {
	if f != nil && strings.TrimSpace(f.GitHubToken) != "" {
		return strings.TrimSpace(f.GitHubToken)
	}
	return cmp.Or(strings.TrimSpace(os.Getenv("GH_TOKEN")), strings.TrimSpace(os.Getenv("GITHUB_TOKEN")))
}

func (f *ReleaseFetcher) doGet(ctx context.Context, rawURL, accept, ifNoneMatch string) (*http.Response, error) {
	if err := f.checkURL(rawURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "fleet-plugin")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
	}
	if tok := f.githubToken(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := f.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.Request != nil && resp.Request.URL != nil {
		if err := f.checkURL(resp.Request.URL.String()); err != nil {
			_ = resp.Body.Close()
			return nil, err
		}
	}
	return resp, nil
}

type ghReleaseAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

type ghReleasePayload struct {
	TagName string           `json:"tag_name"`
	Assets  []ghReleaseAsset `json:"assets"`
}

func parseSHA256Sums(raw []byte, wantName string) (string, error) {
	for line := range strings.SplitSeq(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		sum := strings.ToLower(strings.TrimSpace(fields[0]))
		file := strings.TrimPrefix(strings.TrimSpace(fields[1]), "*")
		if file == wantName && len(sum) == 64 {
			if _, err := hex.DecodeString(sum); err == nil {
				return sum, nil
			}
		}
	}
	return "", fmt.Errorf("SHA256SUMS missing digest for %s", wantName)
}

var knownReleasePlatformTokens = []string{
	"darwin-arm64", "darwin_arm64",
	"darwin-amd64", "darwin_amd64",
	"linux-arm64", "linux_arm64",
	"linux-amd64", "linux_amd64",
	"windows-amd64", "windows_amd64",
}

func assetHasTargetToken(lowerName, goos, goarch string) bool {
	dash := strings.ToLower(goos + "-" + goarch)
	under := strings.ToLower(goos + "_" + goarch)
	return strings.Contains(lowerName, dash) || strings.Contains(lowerName, under)
}

func assetHasAnyPlatformToken(lowerName string) bool {
	for _, tok := range knownReleasePlatformTokens {
		if strings.Contains(lowerName, tok) {
			return true
		}
	}
	return false
}

func pickReleaseAssets(assets []ghReleaseAsset) (tarAsset, sumAsset ghReleaseAsset, err error) {
	return pickReleaseAssetsForTarget(assets, runtime.GOOS, runtime.GOARCH)
}

func pickReleaseAssetsForTarget(assets []ghReleaseAsset, goos, goarch string) (tarAsset, sumAsset ghReleaseAsset, err error) {
	var targetMatch ghReleaseAsset
	var agnosticMatch ghReleaseAsset
	var sawPlatformAsset bool
	var available []string

	for _, a := range assets {
		if a.Name == "SHA256SUMS" {
			sumAsset = a
			continue
		}
		if !strings.HasSuffix(a.Name, ".tar.gz") && !strings.HasSuffix(a.Name, ".tgz") {
			continue
		}
		available = append(available, a.Name)
		lower := strings.ToLower(a.Name)
		switch {
		case assetHasTargetToken(lower, goos, goarch):
			if targetMatch.Name == "" || strings.Contains(lower, "plugin") {
				targetMatch = a
			}
		case assetHasAnyPlatformToken(lower):
			sawPlatformAsset = true
		case agnosticMatch.Name == "" || strings.Contains(lower, "plugin"):
			agnosticMatch = a
		}
	}

	switch {
	case targetMatch.URL != "":
		tarAsset = targetMatch
	case agnosticMatch.URL != "":
		tarAsset = agnosticMatch
	case sawPlatformAsset:
		return ghReleaseAsset{}, ghReleaseAsset{}, fmt.Errorf(
			"release has no plugin bundle for %s/%s (available: %s)",
			goos,
			goarch,
			strings.Join(available, ", "),
		)
	default:
		return ghReleaseAsset{}, ghReleaseAsset{}, errors.New("release does not contain a .tar.gz plugin bundle asset")
	}

	if sumAsset.URL == "" {
		return ghReleaseAsset{}, ghReleaseAsset{}, errors.New("release does not contain a SHA256SUMS asset")
	}
	return tarAsset, sumAsset, nil
}

func (f *ReleaseFetcher) fetchReleaseMetadata(ctx context.Context, repo, tag, prevETag string) (ghReleasePayload, string, bool, error) {
	base := "https://api.github.com"
	if f != nil && strings.TrimSpace(f.APIBase) != "" {
		base = strings.TrimRight(strings.TrimSpace(f.APIBase), "/")
	}
	endpoint := base + "/repos/" + repo + "/releases/latest"
	if tag != "" {
		endpoint = base + "/repos/" + repo + "/releases/tags/" + url.PathEscape(tag)
	}
	resp, err := f.doGet(ctx, endpoint, "application/vnd.github+json", prevETag)
	if err != nil {
		return ghReleasePayload{}, "", false, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusNotModified {
		return ghReleasePayload{}, resp.Header.Get("ETag"), true, nil
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return ghReleasePayload{}, "", false, fmt.Errorf("GET %s: HTTP %d: %s", endpoint, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataJSONBytes+1))
	if err != nil {
		return ghReleasePayload{}, "", false, err
	}
	if len(raw) > maxMetadataJSONBytes {
		return ghReleasePayload{}, "", false, errors.New("release metadata JSON exceeds size limit")
	}
	var payload ghReleasePayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return ghReleasePayload{}, "", false, fmt.Errorf("decode release JSON: %w", err)
	}
	return payload, resp.Header.Get("ETag"), false, nil
}

func (f *ReleaseFetcher) downloadVerifiedTarball(ctx context.Context, tarAsset, sumAsset ghReleaseAsset, tmpDir string) (string, string, error) {
	sumResp, err := f.doGet(ctx, sumAsset.URL, "application/octet-stream", "")
	if err != nil {
		return "", "", err
	}
	sumBytes, err := io.ReadAll(io.LimitReader(sumResp.Body, maxMetadataJSONBytes+1))
	_ = sumResp.Body.Close()
	if err != nil {
		return "", "", err
	}
	if sumResp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("download SHA256SUMS: HTTP %d", sumResp.StatusCode)
	}
	wantHex, err := parseSHA256Sums(sumBytes, tarAsset.Name)
	if err != nil {
		return "", "", err
	}

	tarResp, err := f.doGet(ctx, tarAsset.URL, "application/octet-stream", "")
	if err != nil {
		return "", "", err
	}
	defer func() { _ = tarResp.Body.Close() }()
	if tarResp.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("download %s: HTTP %d", tarAsset.Name, tarResp.StatusCode)
	}

	tarPath := filepath.Join(tmpDir, "bundle.tar.gz")
	out, err := os.OpenFile(tarPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", "", err
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(out, h), io.LimitReader(tarResp.Body, maxReleaseTarBytes+1))
	closeErr := out.Close()
	if copyErr != nil {
		return "", "", copyErr
	}
	if closeErr != nil {
		return "", "", closeErr
	}
	if n > maxReleaseTarBytes {
		return "", "", fmt.Errorf("release tarball %s exceeds %d byte limit", tarAsset.Name, maxReleaseTarBytes)
	}
	gotHex := hex.EncodeToString(h.Sum(nil))
	if gotHex != wantHex {
		return "", "", fmt.Errorf("SHA-256 mismatch for %s: got %s want %s", tarAsset.Name, gotHex, wantHex)
	}
	return tarPath, gotHex, nil
}

func safeArchivePath(destRoot, name string) (string, error) {
	cleaned := filepath.Clean(filepath.FromSlash(strings.TrimPrefix(name, "./")))
	if cleaned == "." || cleaned == "" {
		return "", nil
	}
	if filepath.IsAbs(cleaned) || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("archive entry %q escapes extraction root", name)
	}
	target := filepath.Join(destRoot, cleaned)
	rootPrefix := filepath.Clean(destRoot) + string(filepath.Separator)
	if !strings.HasPrefix(target, rootPrefix) {
		return "", fmt.Errorf("archive entry %q escapes extraction root", name)
	}
	return target, nil
}

func extractTarGzSafe(tarPath, destDir string) (string, error) {
	f, err := os.Open(tarPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return "", fmt.Errorf("open gzip: %w", err)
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
			return "", fmt.Errorf("read tar header: %w", err)
		}
		count++
		if count > maxExtractEntries {
			return "", fmt.Errorf("archive exceeds %d entry limit", maxExtractEntries)
		}
		target, err := safeArchivePath(destDir, hdr.Name)
		if err != nil || target == "" {
			if err != nil {
				return "", err
			}
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return "", err
			}
		case tar.TypeReg:
			if err := writeTarRegularFile(tr, target, hdr.Mode, hdr.Size, &totalBytes); err != nil {
				return "", err
			}
		default:
			return "", fmt.Errorf("unsupported tar entry type %q for %s (symlinks/special files disallowed)", hdr.Typeflag, hdr.Name)
		}
	}
	return findExtractedManifestRoot(destDir)
}

func writeTarRegularFile(tr io.Reader, target string, mode, size int64, totalBytes *int64) error {
	if size < 0 || size > maxPluginRuntimeBytes {
		return fmt.Errorf("tar file %s has invalid size %d", target, size)
	}
	*totalBytes += size
	if *totalBytes > maxReleaseTarBytes {
		return fmt.Errorf("extracted archive exceeds %d byte limit", maxReleaseTarBytes)
	}
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	perm := os.FileMode(0o644)
	if mode&0o111 != 0 {
		perm = 0o755
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.CopyN(out, tr, size); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func findExtractedManifestRoot(destDir string) (string, error) {
	if _, err := os.Stat(filepath.Join(destDir, manifestFileName)); err == nil {
		return destDir, nil
	}
	entries, err := os.ReadDir(destDir)
	if err != nil {
		return "", err
	}
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		cand := filepath.Join(destDir, ent.Name())
		if _, err := os.Stat(filepath.Join(cand, manifestFileName)); err == nil {
			return cand, nil
		}
	}
	return "", errors.New("extracted archive is missing manifest.json")
}

// FetchReleaseManifest downloads the manifest from a GitHub release source ref without installing the plugin.
func FetchReleaseManifest(ctx context.Context, sourceRef string, fetcher *ReleaseFetcher) (Manifest, error) {
	repo, tag, ok := ParseSourceRef(sourceRef)
	if !ok {
		return Manifest{}, fmt.Errorf("invalid source ref %q", sourceRef)
	}
	payload, _, _, err := fetcher.fetchReleaseMetadata(ctx, repo, tag, "")
	if err != nil {
		return Manifest{}, err
	}
	tarAsset, sumAsset, err := pickReleaseAssets(payload.Assets)
	if err != nil {
		return Manifest{}, err
	}
	tmpDir, err := os.MkdirTemp("", "fleet-plugin-meta-*")
	if err != nil {
		return Manifest{}, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	tarPath, _, err := fetcher.downloadVerifiedTarball(ctx, tarAsset, sumAsset, tmpDir)
	if err != nil {
		return Manifest{}, err
	}
	extractDir := filepath.Join(tmpDir, "extract")
	root, err := extractTarGzSafe(tarPath, extractDir)
	if err != nil {
		return Manifest{}, err
	}
	_, m, err := readAndValidateManifest(root)
	if err != nil {
		return Manifest{}, err
	}
	if m.Source == "" {
		m.Source = "github:" + repo
	}
	return m, nil
}

// InstallFromRelease downloads, verifies SHA-256, extracts, and installs a plugin from a GitHub release.
func InstallFromRelease(ctx context.Context, stateDir, sourceRef string, fetcher *ReleaseFetcher) (InstalledPlugin, ReleaseState, error) {
	repo, tag, ok := ParseSourceRef(sourceRef)
	if !ok {
		return InstalledPlugin{}, ReleaseState{}, fmt.Errorf("invalid plugin source %q (expected github:<owner>/<repo>[@tag])", sourceRef)
	}
	rel, err := fetcher.fetchVerifiedRelease(ctx, repo, tag, "")
	if err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	if rel.Tarball == "" {
		return InstalledPlugin{}, ReleaseState{}, errors.New("release download did not produce a tarball")
	}
	defer func() { _ = os.RemoveAll(filepath.Dir(rel.Tarball)) }()

	extractDir := filepath.Join(filepath.Dir(rel.Tarball), "extract")
	root, err := extractTarGzSafe(rel.Tarball, extractDir)
	if err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	inst, err := Install(stateDir, root)
	if err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	if inst.Manifest.Source == "" {
		inst.Manifest.Source = "github:" + repo
		_ = persistManifestSource(inst.Dir, inst.Manifest)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	st := ReleaseState{
		Source:      "github:" + repo,
		Tag:         rel.Tag,
		ETag:        rel.ETag,
		AssetName:   rel.AssetName,
		SHA256:      rel.SHA256Hex,
		InstalledAt: now,
		CheckedAt:   now,
	}
	if err := SaveReleaseState(inst.Dir, st); err != nil {
		return InstalledPlugin{}, ReleaseState{}, err
	}
	return inst, st, nil
}

func (f *ReleaseFetcher) fetchVerifiedRelease(ctx context.Context, repo, tag, prevETag string) (verifiedRelease, error) {
	payload, etag, notModified, err := f.fetchReleaseMetadata(ctx, repo, tag, prevETag)
	if err != nil {
		return verifiedRelease{}, err
	}
	if notModified {
		return verifiedRelease{ETag: cmp.Or(etag, prevETag), NotModfied: true}, nil
	}
	tarAsset, sumAsset, err := pickReleaseAssets(payload.Assets)
	if err != nil {
		return verifiedRelease{}, err
	}
	tmpDir, err := os.MkdirTemp("", "fleet-plugin-dl-*")
	if err != nil {
		return verifiedRelease{}, err
	}
	tarPath, hexSum, err := f.downloadVerifiedTarball(ctx, tarAsset, sumAsset, tmpDir)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return verifiedRelease{}, err
	}
	return verifiedRelease{
		Tag:       payload.TagName,
		ETag:      etag,
		AssetName: tarAsset.Name,
		Tarball:   tarPath,
		SHA256Hex: hexSum,
	}, nil
}

func persistManifestSource(pluginDir string, m Manifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = paths.WriteFileAtomic(filepath.Join(pluginDir, manifestFileName), b, 0o600, nil, nil)
	return err
}

func checkReleaseUpdateSkip(inst InstalledPlugin, prevState ReleaseState, payloadTag, etag, now string, notMod bool) (UpdateResult, bool) {
	res := UpdateResult{Name: inst.Manifest.Name, OldTag: prevState.Tag, Plugin: inst}
	if notMod || (payloadTag != "" && payloadTag == prevState.Tag) {
		prevState.CheckedAt = now
		prevState.ETag = cmp.Or(etag, prevState.ETag)
		_ = SaveReleaseState(inst.Dir, prevState)
		res.NewTag = prevState.Tag
		return res, true
	}
	if isMajorVersionBump(prevState.Tag, payloadTag) {
		prevState.CheckedAt = now
		prevState.ETag = cmp.Or(etag, prevState.ETag)
		_ = SaveReleaseState(inst.Dir, prevState)
		res.NewTag = payloadTag
		res.SkippedReason = majorBumpSkipReason(inst.Manifest.Name, prevState.Tag, payloadTag)
		return res, true
	}
	return res, false
}

// UpdatePlugin checks GitHub Releases for an installed plugin and atomically upgrades if a new tag exists.
func UpdatePlugin(ctx context.Context, stateDir, name string, fetcher *ReleaseFetcher) (UpdateResult, error) {
	inst, err := LoadOne(stateDir, name)
	if err != nil {
		return UpdateResult{Name: name, Err: err}, err
	}
	if bName, bTag, isBuiltin := ParseBuiltinRef(inst.Manifest.Source); isBuiltin && bName != "" {
		if bTag != "" {
			return UpdateResult{Name: inst.Manifest.Name, Plugin: inst, OldTag: bTag, NewTag: bTag}, nil
		}
		return updateBuiltinPlugin(ctx, stateDir, inst, fetcher)
	}
	repo, pinnedTag, ok := ParseSourceRef(inst.Manifest.Source)
	if !ok {
		return UpdateResult{Name: inst.Manifest.Name, Plugin: inst}, nil
	}
	if pinnedTag != "" {
		// Pinned tag overrides auto-update checks unless explicitly checked via tag.
		return UpdateResult{Name: inst.Manifest.Name, Plugin: inst, OldTag: pinnedTag, NewTag: pinnedTag}, nil
	}
	prevState, _ := LoadReleaseState(inst.Dir)
	res := UpdateResult{Name: inst.Manifest.Name, OldTag: prevState.Tag, Plugin: inst}

	payload, etag, notMod, err := fetcher.fetchReleaseMetadata(ctx, repo, "", prevState.ETag)
	if err != nil {
		res.Err = err
		return res, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if skippedRes, skipped := checkReleaseUpdateSkip(inst, prevState, payload.TagName, etag, now, notMod); skipped {
		return skippedRes, nil
	}

	tarAsset, sumAsset, err := pickReleaseAssets(payload.Assets)
	if err != nil {
		res.Err = err
		return res, err
	}
	tmpDir, err := os.MkdirTemp("", "fleet-plugin-upd-*")
	if err != nil {
		res.Err = err
		return res, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	tarPath, hexSum, err := fetcher.downloadVerifiedTarball(ctx, tarAsset, sumAsset, tmpDir)
	if err != nil {
		res.Err = err
		return res, err
	}
	root, err := extractTarGzSafe(tarPath, filepath.Join(tmpDir, "extract"))
	if err != nil {
		res.Err = err
		return res, err
	}
	_, candManifest, err := readAndValidateManifest(root)
	if err != nil || candManifest.Name != inst.Manifest.Name {
		if err == nil {
			err = fmt.Errorf("release plugin name %q does not match installed plugin %q", candManifest.Name, inst.Manifest.Name)
		}
		res.Err = err
		return res, err
	}
	updatedInst, err := Install(stateDir, root)
	if err != nil {
		res.Err = err
		return res, err
	}
	if updatedInst.Manifest.Source == "" {
		updatedInst.Manifest.Source = "github:" + repo
		_ = persistManifestSource(updatedInst.Dir, updatedInst.Manifest)
	}
	newState := ReleaseState{
		Source:      "github:" + repo,
		Tag:         payload.TagName,
		ETag:        etag,
		AssetName:   tarAsset.Name,
		SHA256:      hexSum,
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

// AutoUpdateGitHubRepos returns the GitHub owner/repo strings watched for auto-updates of m.
func AutoUpdateGitHubRepos(m Manifest) []string {
	if !m.AutoUpdateEnabled() {
		return nil
	}
	if repo, pinnedTag, ok := ParseSourceRef(m.Source); ok && pinnedTag == "" {
		return []string{repo}
	}
	if bName, bTag, ok := ParseBuiltinRef(m.Source); ok && bTag == "" {
		switch bName {
		case PocketIDPluginName:
			return []string{PocketIDGitHubRepo}
		case ObservabilityPluginName:
			return []string{VictoriaMetricsGitHubRepo}
		}
	}
	return nil
}

// MatchesAutoUpdateRepo reports whether a GitHub release event for repo should trigger an auto-update check for m.
func MatchesAutoUpdateRepo(m Manifest, repo string) bool {
	clean := strings.TrimSpace(repo)
	if clean == "" {
		return false
	}
	for _, cand := range AutoUpdateGitHubRepos(m) {
		if strings.EqualFold(clean, cand) {
			return true
		}
	}
	return false
}

// UpdateAll updates all installed plugins that declare a source and do not disable auto_update.
func UpdateAll(ctx context.Context, stateDir string, fetcher *ReleaseFetcher) ([]UpdateResult, error) {
	all, err := LoadAll(stateDir)
	if err != nil {
		return nil, err
	}
	results := make([]UpdateResult, 0, len(all))
	for _, p := range all {
		if !p.Manifest.AutoUpdateEnabled() {
			continue
		}
		res, _ := UpdatePlugin(ctx, stateDir, p.Manifest.Name, fetcher)
		results = append(results, res)
	}
	return results, nil
}
