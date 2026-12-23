package system

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/release"
)

// LighthouseUpdateOpts configures UpdateLighthouseFromRelease.
type LighthouseUpdateOpts struct {
	StateDir           string
	Owner              string
	TargetBin          string
	SymlinkPath        string
	ReleaseDir         string
	LocalAPI           string
	Force              bool
	Fetcher            *release.Fetcher
	TokenFile          string // optional override for tests; empty uses paths.ReleaseTokenPath()
	HealthcheckTimeout time.Duration
	SkipDaemonControl  bool // for unit tests without launchd
	HealthcheckFn      func(apiURL string) bool
	IfNoneMatch        string
	OnETag             func(etag string)
}

func lighthouseHealthHeaders(apiURL, stateDir string, includeDefaultEdgeDir bool) map[string]string {
	u, err := url.Parse(strings.TrimSpace(apiURL))
	if err != nil || !strings.EqualFold(u.Scheme, "http") {
		return nil
	}
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	isLoopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if addr, aErr := netip.ParseAddr(host); aErr == nil && addr.Unmap().IsLoopback() {
		isLoopback = true
	}
	if !isLoopback {
		return nil
	}
	var candidates []string
	if strings.TrimSpace(stateDir) != "" {
		candidates = append(candidates, paths.EdgeTokenPath(stateDir))
	}
	if includeDefaultEdgeDir {
		candidates = append(candidates, filepath.Join(paths.DefaultEdgeDir, "edge.token"))
	}
	for _, p := range candidates {
		if raw, err := os.ReadFile(p); err == nil {
			if tok := strings.TrimSpace(string(raw)); tok != "" {
				return map[string]string{
					"X-Fleet-Edge-Token": tok,
					"X-Fleet-Client-IP":  "127.0.0.1",
				}
			}
		}
	}
	return nil
}

func waitHealthy(apiURL, stateDir string, skipDaemonControl bool, timeout time.Duration, checkFn func(string) bool) bool {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	if checkFn == nil {
		hc := &http.Client{Timeout: 2 * time.Second}
		if strings.HasPrefix(strings.TrimSpace(apiURL), "https://") {
			hc.Transport = &http.Transport{TLSClientConfig: client.PQClientTLSConfig("")}
		}
		checkFn = func(u string) bool {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, strings.TrimRight(u, "/")+"/v1/sync", nil)
			if err != nil {
				return false
			}
			for k, v := range lighthouseHealthHeaders(u, stateDir, !skipDaemonControl) {
				req.Header.Set(k, v)
			}
			resp, err := hc.Do(req)
			if err != nil {
				return false
			}
			_ = resp.Body.Close()
			return resp.StatusCode == http.StatusOK
		}
	}
	deadline := time.Now().Add(timeout)
	for {
		if checkFn(apiURL) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func restartAndVerifyLighthouse(opts LighthouseUpdateOpts, targetBin, prevBin, owner, stateDir string) error {
	ensureServe := func() error {
		if opts.SkipDaemonControl {
			return nil
		}
		if LaunchdLoaded(paths.ServeLabel) && RestartService(paths.ServeLabel) == nil {
			return nil
		}
		return InstallServeDaemon(targetBin, owner, stateDir, stateDir)
	}
	rollbackServe := func(cause error) error {
		errs := []error{cause}
		if rbErr := RollbackBinary(targetBin, prevBin); rbErr != nil {
			errs = append(errs, fmt.Errorf("rollback binary: %w", rbErr))
		}
		if srvErr := ensureServe(); srvErr != nil {
			errs = append(errs, fmt.Errorf("restore serve daemon: %w", srvErr))
		}
		return errors.Join(errs...)
	}

	var daemonErrs []error
	if !opts.SkipDaemonControl {
		if err := InstallServeDaemon(targetBin, owner, stateDir, stateDir); err != nil {
			return rollbackServe(err)
		}
		if LaunchdLoaded(paths.DDNSLabel) {
			if err := InstallDDNSDaemon(targetBin, owner, stateDir, stateDir); err != nil {
				daemonErrs = append(daemonErrs, fmt.Errorf("ddns daemon: %w", err))
			}
		}
		if LaunchdLoaded(paths.SlackerLabel) {
			_ = UninstallDaemon(paths.SlackerLabel)
		}
		if LaunchdLoaded(paths.EdgeLabel) {
			if err := InstallEdgeDaemon(targetBin, stateDir, stateDir); err != nil {
				daemonErrs = append(daemonErrs, fmt.Errorf("edge daemon: %w", err))
			}
		}
		if LaunchdLoaded(paths.AssistantLabel) {
			if err := InstallAssistantDaemon(targetBin, paths.DefaultAssistantUser, "", ""); err != nil {
				daemonErrs = append(daemonErrs, fmt.Errorf("assistant daemon: %w", err))
			}
		}
	}
	if !opts.SkipDaemonControl || opts.HealthcheckFn != nil {
		localAPI := cmp.Or(opts.LocalAPI, fmt.Sprintf("http://127.0.0.1:%d", paths.APIPort()))
		if !waitHealthy(localAPI, stateDir, opts.SkipDaemonControl, opts.HealthcheckTimeout, opts.HealthcheckFn) {
			errs := append([]error{fmt.Errorf("new fleet serve failed health check; rolled back")}, daemonErrs...)
			return rollbackServe(errors.Join(errs...))
		}
	}
	if len(daemonErrs) > 0 {
		return errors.Join(daemonErrs...)
	}
	return nil
}

func fleetArtifactKeys(m *release.Manifest) []string {
	var keys []string
	for k := range m.Artifacts {
		if strings.HasPrefix(k, "fleet/") {
			keys = append(keys, k)
		}
	}
	return keys
}

func publishedArtifactsMatch(dir string, m *release.Manifest) bool {
	for _, k := range fleetArtifactKeys(m) {
		a := m.Artifacts[k]
		if !release.FileMatches(filepath.Join(dir, a.File), a) {
			return false
		}
	}
	return true
}

// fetchNewerRelease fetches and verifies the latest GitHub release and refuses it when it is older than the
// running binary or the release already published locally. It also returns the published manifest (or nil).
func fetchNewerRelease(ctx context.Context, fetcher *release.Fetcher, releaseDir, ifNoneMatch string, force bool) (*release.Latest, *release.Manifest, error) {
	// A local copy that is absent or no longer verifies (e.g. after a key rotation) bypasses If-None-Match so it is replaced.
	pub, _ := release.ReadPublished(releaseDir, fetcher.Anchor)
	var published *release.Manifest
	effectiveINM := ""
	if pub != nil && pub.Manifest != nil {
		published = pub.Manifest
		if !force {
			effectiveINM = strings.TrimSpace(ifNoneMatch)
		}
	}
	latest, err := fetcher.FetchLatestIfChanged(ctx, effectiveINM)
	if err != nil {
		return nil, nil, err
	}
	if err := latest.Manifest.CheckNotOlder(release.CurrentSeq()); err != nil {
		return nil, nil, err
	}
	if published != nil {
		if err := latest.Manifest.CheckNotOlder(published.Seq); err != nil {
			return nil, nil, err
		}
	}
	return latest, published, nil
}

// stageReleaseArtifacts downloads and verifies every fleet artifact into a root-owned staging directory
// beside releaseDir. The caller removes the returned directory.
func stageReleaseArtifacts(ctx context.Context, fetcher *release.Fetcher, latest *release.Latest, releaseDir string) (string, error) {
	m := latest.Manifest
	uid, gid := rootIDs()
	parent := filepath.Dir(releaseDir)
	if err := paths.EnsureDir(parent, 0o755, uid, gid); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(parent, ".release-stage-*")
	if err != nil {
		return "", err
	}
	// The host binary is smoke-tested as the owner (not root), so the owner must be able to read it.
	if err := os.Chmod(stage, 0o755); err != nil {
		_ = os.RemoveAll(stage)
		return "", err
	}
	for _, k := range fleetArtifactKeys(m) {
		a := m.Artifacts[k]
		u, ok := latest.AssetURL(a.File)
		if !ok {
			_ = os.RemoveAll(stage)
			return "", fmt.Errorf("release %s lists %s but has no %s asset", m.ShortCommit(), k, a.File)
		}
		if err := fetcher.DownloadArtifact(ctx, u, a, filepath.Join(stage, a.File)); err != nil {
			_ = os.RemoveAll(stage)
			return "", err
		}
	}
	return stage, nil
}

func readReleaseToken(tokenFile string) string {
	if tok := strings.TrimSpace(os.Getenv("FLEET_RELEASE_TOKEN")); tok != "" {
		return tok
	}
	p := cmp.Or(strings.TrimSpace(tokenFile), paths.ReleaseTokenPath())
	if strings.TrimSpace(tokenFile) == "" && IsRoot() && !RootTrustedPath(p) {
		return ""
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// UpdateLighthouseFromRelease installs and republishes the latest CI-signed release on the lighthouse.
// It verifies the GitHub release manifest against the compiled-in trust anchor, downloads every fleet
// artifact into a root-owned staging directory, installs the host binary (rolling back if `fleet serve`
// fails its health check), and only then publishes the manifest, signature, and artifacts to the
// root-owned release directory that `fleet serve` hands to the other Macs. Nothing is built locally.
func UpdateLighthouseFromRelease(opts LighthouseUpdateOpts) (bool, error) {
	if !IsRoot() && !opts.SkipDaemonControl {
		return false, errors.New("lighthouse release update must run as root")
	}
	owner := opts.Owner
	stateDir := cmp.Or(opts.StateDir, paths.StateDirForOwner(owner))
	targetBin := cmp.Or(opts.TargetBin, paths.InstalledBinaryPath())
	symlinkPath := cmp.Or(opts.SymlinkPath, paths.SymlinkPath())
	releaseDir := cmp.Or(opts.ReleaseDir, paths.ReleaseDir())
	fetcher := opts.Fetcher
	if fetcher == nil {
		if !release.UpdatesEnabled() {
			return false, nil
		}
		fetcher = &release.Fetcher{Token: readReleaseToken(opts.TokenFile)}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	latest, published, err := fetchNewerRelease(ctx, fetcher, releaseDir, opts.IfNoneMatch, opts.Force)
	if err != nil {
		if errors.Is(err, release.ErrNotModified) {
			return false, nil
		}
		return false, err
	}
	m := latest.Manifest
	hostKey := release.FleetArtifactKey(runtime.GOOS, runtime.GOARCH)
	hostArt, ok := m.Artifact(hostKey)
	if !ok {
		return false, fmt.Errorf("release %s has no %s artifact", m.ShortCommit(), hostKey)
	}
	upToDate := published != nil && published.Commit == m.Commit &&
		publishedArtifactsMatch(releaseDir, m) && release.FileMatches(targetBin, hostArt)
	if upToDate && !opts.Force {
		if opts.OnETag != nil && latest.ETag != "" {
			opts.OnETag(latest.ETag)
		}
		return false, nil
	}

	stage, err := stageReleaseArtifacts(ctx, fetcher, latest, releaseDir)
	if err != nil {
		return false, err
	}
	defer func() { _ = os.RemoveAll(stage) }()

	if !release.FileMatches(targetBin, hostArt) {
		prevBin, err := InstallBinaryAtomicForOwner(filepath.Join(stage, hostArt.File), targetBin, symlinkPath, owner)
		if err != nil {
			return false, err
		}
		if err := restartAndVerifyLighthouse(opts, targetBin, prevBin, owner, stateDir); err != nil {
			return false, err
		}
	}
	if err := publishRelease(releaseDir, stage, m, latest.ManifestBytes, latest.Signature, latest.MLDSASignature); err != nil {
		return false, err
	}
	if opts.OnETag != nil && latest.ETag != "" {
		opts.OnETag(latest.ETag)
	}
	return true, nil
}

// publishRelease atomically replaces the contents of releaseDir with the verified staged release.
// Artifacts and signatures are written before the manifest, so a reader never sees a manifest without its files.
func publishRelease(releaseDir, stage string, m *release.Manifest, manifestBytes []byte, sig, mldsaSig string) error {
	uid, gid := rootIDs()
	if err := paths.EnsureDir(releaseDir, 0o755, uid, gid); err != nil {
		return err
	}
	keep := map[string]bool{
		release.ManifestFile:       true,
		release.SignatureFile:      true,
		release.MLDSASignatureFile: true,
	}
	for _, k := range fleetArtifactKeys(m) {
		a := m.Artifacts[k]
		keep[a.File] = true
		if err := copyFileAtomic(filepath.Join(stage, a.File), filepath.Join(releaseDir, a.File)); err != nil {
			return err
		}
	}
	if _, err := paths.WriteFileAtomic(filepath.Join(releaseDir, release.SignatureFile), []byte(sig+"\n"), 0o644, uid, gid); err != nil {
		return err
	}
	if _, err := paths.WriteFileAtomic(filepath.Join(releaseDir, release.MLDSASignatureFile), []byte(mldsaSig+"\n"), 0o644, uid, gid); err != nil {
		return err
	}
	if _, err := paths.WriteFileAtomic(filepath.Join(releaseDir, release.ManifestFile), manifestBytes, 0o644, uid, gid); err != nil {
		return err
	}
	if entries, err := os.ReadDir(releaseDir); err == nil {
		for _, e := range entries {
			if !keep[e.Name()] {
				_ = os.RemoveAll(filepath.Join(releaseDir, e.Name()))
			}
		}
	}
	return nil
}

// ClientUpdateOpts configures UpdateClientFromRelease.
type ClientUpdateOpts struct {
	APIURL         string
	ManifestBytes  []byte
	Signature      string
	MLDSASignature string
	TargetBin      string
	SymlinkPath    string
	// Anchor overrides the compiled-in trust anchor (tests only).
	Anchor *release.TrustAnchor
}

// UpdateClientFromRelease installs the fleet binary named by a signed release manifest that the
// lighthouse relays. The lighthouse is only a mirror: the manifest must verify against this binary's
// compiled-in trust anchor, must not be older than the running release, and the downloaded binary
// must match the manifest's size and SHA-256 before it is installed.
func UpdateClientFromRelease(opts ClientUpdateOpts) (bool, error) {
	if opts.Anchor == nil && !release.UpdatesEnabled() {
		return false, nil
	}
	if len(opts.ManifestBytes) == 0 {
		return false, errors.New("the lighthouse has not published a signed release yet")
	}
	m, err := release.VerifyWithKeys(opts.ManifestBytes, opts.Signature, opts.MLDSASignature, opts.Anchor)
	if err != nil {
		return false, err
	}
	if err := m.CheckNotOlder(release.CurrentSeq()); err != nil {
		return false, err
	}
	key := release.FleetArtifactKey(runtime.GOOS, runtime.GOARCH)
	want, ok := m.Artifact(key)
	if !ok {
		return false, fmt.Errorf("release %s has no %s artifact", m.ShortCommit(), key)
	}
	targetBin := cmp.Or(opts.TargetBin, paths.InstalledBinaryPath())
	symlinkPath := cmp.Or(opts.SymlinkPath, paths.SymlinkPath())
	if release.FileMatches(targetBin, want) {
		_ = EnsureSymlink(targetBin, symlinkPath)
		return false, nil
	}

	tmpDir, err := os.MkdirTemp("", "fleet-dl-*")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	dlPath := filepath.Join(tmpDir, "fleet.new")
	dlQuery := fmt.Sprintf("/v1/binary?os=%s&arch=%s", runtime.GOOS, runtime.GOARCH)
	if _, _, err := client.Download(opts.APIURL, dlQuery, dlPath, 60*time.Second); err != nil {
		return false, err
	}
	if !release.FileMatches(dlPath, want) {
		return false, fmt.Errorf("downloaded binary does not match signed release %s (%s)", m.ShortCommit(), key)
	}
	if err := os.Chmod(dlPath, 0o755); err != nil {
		return false, err
	}
	if _, err := InstallBinaryAtomic(dlPath, targetBin, symlinkPath); err != nil {
		return false, err
	}
	return true, nil
}
