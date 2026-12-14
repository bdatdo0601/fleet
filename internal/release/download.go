package release

import (
	"cmp"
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
	"strings"
	"time"
)

// MaxArtifactBytes caps any single downloaded release artifact.
const MaxArtifactBytes = 256 << 20

const maxMetadataBytes = 1 << 20

// ErrNotModified is returned by FetchLatestIfChanged when GitHub returns 304 Not Modified.
var ErrNotModified = errors.New("release not modified")

// Fetcher downloads signed releases from GitHub.
type Fetcher struct {
	// Client defaults to an http.Client with a 5 minute timeout.
	Client *http.Client
	// APIBase defaults to https://api.github.com.
	APIBase string
	// Repo defaults to TrustedRepo().
	Repo string
	// AllowHTTP permits http:// URLs (tests only).
	AllowHTTP bool
	// Anchor overrides the compiled-in trust anchor (tests only); nil uses TrustedAnchor().
	Anchor *TrustAnchor
	// Token is an optional GitHub bearer token for fetching releases from a private repository.
	// It is sent only to the GitHub API host and stripped on cross-host redirects.
	Token string
}

// Latest is the verified latest release.
type Latest struct {
	Tag            string
	ETag           string
	Manifest       *Manifest
	ManifestBytes  []byte
	Signature      string
	MLDSASignature string
	assetURLs      map[string]string
}

// Published holds a verified release loaded from a local directory.
type Published struct {
	Manifest       *Manifest
	ManifestBytes  []byte
	Signature      string
	MLDSASignature string
}

// AssetURL returns the download URL for a release asset file name.
func (l *Latest) AssetURL(file string) (string, bool) {
	u, ok := l.assetURLs[file]
	return u, ok
}

func (f *Fetcher) apiHost() string {
	base := strings.TrimRight(f.APIBase, "/")
	if base == "" {
		base = "https://api.github.com"
	}
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

func (f *Fetcher) client() *http.Client {
	if f.Client != nil {
		return f.Client
	}
	return &http.Client{
		Timeout: 5 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if err := f.checkURL(req.URL.String()); err != nil {
				return err
			}
			if len(via) > 0 && !f.isTrustedRedirectHost(via[0].URL, req.URL) {
				return fmt.Errorf("release redirect to untrusted host %q blocked", req.URL.Hostname())
			}
			if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
				req.Header.Del("Authorization")
				req.Header.Del("X-GitHub-Api-Version")
			}
			return nil
		},
	}
}

func (f *Fetcher) isTrustedRedirectHost(orig, target *url.URL) bool {
	if orig == nil || target == nil {
		return false
	}
	origHost := strings.ToLower(strings.TrimSpace(orig.Hostname()))
	targetHost := strings.ToLower(strings.TrimSpace(target.Hostname()))
	if origHost == "" || targetHost == "" {
		return false
	}
	if targetHost == origHost {
		return true
	}
	isGitHubOrigin := origHost == "github.com" || origHost == "api.github.com" || strings.HasSuffix(origHost, ".github.com") || strings.HasSuffix(origHost, ".githubusercontent.com")
	if isGitHubOrigin && (targetHost == "github.com" || strings.HasSuffix(targetHost, ".githubusercontent.com")) {
		return true
	}
	return false
}

func (f *Fetcher) checkURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("invalid release URL %q", raw)
	}
	if u.Scheme == "https" || (f.AllowHTTP && u.Scheme == "http") {
		return nil
	}
	return fmt.Errorf("release URL must use https: %q", raw)
}

func (f *Fetcher) get(ctx context.Context, rawURL, accept string) (*http.Response, error) {
	return f.getConditional(ctx, rawURL, accept, "")
}

func (f *Fetcher) getConditional(ctx context.Context, rawURL, accept, ifNoneMatch string) (*http.Response, error) {
	if err := f.checkURL(rawURL); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "fleet-sync")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if inm := strings.TrimSpace(ifNoneMatch); inm != "" {
		req.Header.Set("If-None-Match", inm)
	}
	if tok := strings.TrimSpace(f.Token); tok != "" && strings.EqualFold(req.URL.Host, f.apiHost()) {
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	}
	resp, err := f.client().Do(req)
	if err != nil {
		return nil, err
	}
	if resp.Request != nil && resp.Request.URL != nil {
		if err := f.checkURL(resp.Request.URL.String()); err != nil {
			_ = resp.Body.Close()
			return nil, err
		}
	}
	if resp.StatusCode == http.StatusNotModified {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		return nil, ErrNotModified
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("GET %s: HTTP %d: %s", rawURL, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return resp, nil
}

func (f *Fetcher) getSmall(ctx context.Context, rawURL, accept string) ([]byte, error) {
	b, _, err := f.getSmallConditional(ctx, rawURL, accept, "")
	return b, err
}

func (f *Fetcher) getSmallConditional(ctx context.Context, rawURL, accept, ifNoneMatch string) ([]byte, string, error) {
	resp, err := f.getConditional(ctx, rawURL, accept, ifNoneMatch)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxMetadataBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(b) > maxMetadataBytes {
		return nil, "", fmt.Errorf("GET %s: response too large", rawURL)
	}
	return b, strings.TrimSpace(resp.Header.Get("ETag")), nil
}

// FetchLatestIfChanged downloads, verifies, and returns the latest published release manifest,
// or returns ErrNotModified if ifNoneMatch matches the GitHub API ETag.
func (f *Fetcher) FetchLatestIfChanged(ctx context.Context, ifNoneMatch string) (*Latest, error) {
	repo := f.Repo
	if repo == "" {
		r, err := TrustedRepo()
		if err != nil {
			return nil, err
		}
		repo = r
	}
	base := strings.TrimRight(f.APIBase, "/")
	if base == "" {
		base = "https://api.github.com"
	}
	raw, etag, err := f.getSmallConditional(ctx, base+"/repos/"+repo+"/releases/latest", "application/vnd.github+json", ifNoneMatch)
	if err != nil {
		return nil, err
	}
	var rel struct {
		TagName string `json:"tag_name"`
		Assets  []struct {
			Name       string `json:"name"`
			APIURL     string `json:"url"`
			BrowserURL string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(raw, &rel); err != nil {
		return nil, fmt.Errorf("decode latest release: %w", err)
	}
	urls := make(map[string]string, len(rel.Assets))
	hasToken := strings.TrimSpace(f.Token) != ""
	for _, a := range rel.Assets {
		if hasToken && strings.TrimSpace(a.APIURL) != "" {
			urls[a.Name] = a.APIURL
		} else {
			urls[a.Name] = cmp.Or(a.BrowserURL, a.APIURL)
		}
	}
	mURL, ok1 := urls[ManifestFile]
	sURL, ok2 := urls[SignatureFile]
	msURL, ok3 := urls[MLDSASignatureFile]
	if !ok1 || !ok2 || !ok3 {
		return nil, fmt.Errorf("release %s is missing %s, %s, or %s", rel.TagName, ManifestFile, SignatureFile, MLDSASignatureFile)
	}
	mBytes, err := f.getSmall(ctx, mURL, "application/octet-stream")
	if err != nil {
		return nil, err
	}
	sig, err := f.getSmall(ctx, sURL, "application/octet-stream")
	if err != nil {
		return nil, err
	}
	mldsaSig, err := f.getSmall(ctx, msURL, "application/octet-stream")
	if err != nil {
		return nil, err
	}
	m, err := VerifyWithKeys(mBytes, string(sig), string(mldsaSig), f.Anchor)
	if err != nil {
		return nil, fmt.Errorf("release %s: %w", rel.TagName, err)
	}
	return &Latest{
		Tag:            rel.TagName,
		ETag:           etag,
		Manifest:       m,
		ManifestBytes:  mBytes,
		Signature:      strings.TrimSpace(string(sig)),
		MLDSASignature: strings.TrimSpace(string(mldsaSig)),
		assetURLs:      urls,
	}, nil
}

// DownloadArtifact streams rawURL into dst (created 0755 in dst's directory) and verifies want's size and SHA-256.
// dst is replaced atomically only after verification succeeds.
func (f *Fetcher) DownloadArtifact(ctx context.Context, rawURL string, want Artifact, dst string) error {
	if want.Size <= 0 || want.Size > MaxArtifactBytes {
		return fmt.Errorf("artifact %s has invalid size %d", want.File, want.Size)
	}
	resp, err := f.get(ctx, rawURL, "application/octet-stream")
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.ContentLength > MaxArtifactBytes {
		return fmt.Errorf("artifact %s response size %d exceeds max %d", want.File, resp.ContentLength, MaxArtifactBytes)
	}
	return WriteVerified(io.LimitReader(resp.Body, MaxArtifactBytes+1), want, dst)
}

// WriteVerified copies r into dst atomically after checking want's size and SHA-256.
func WriteVerified(r io.Reader, want Artifact, dst string) error {
	if want.Size <= 0 || want.Size > MaxArtifactBytes {
		return fmt.Errorf("artifact %s has invalid size %d", want.File, want.Size)
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".*.dl")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpName)
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, want.Size+1))
	if err != nil {
		_ = tmp.Close()
		return err
	}
	if n != want.Size {
		_ = tmp.Close()
		return fmt.Errorf("artifact %s: size %d, want %d", want.File, n, want.Size)
	}
	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, want.SHA256) {
		_ = tmp.Close()
		return fmt.Errorf("artifact %s: sha256 %s, want %s", want.File, got, want.SHA256)
	}
	if err := tmp.Chmod(0o755); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	ok = true
	return nil
}

// FileMatches reports whether path exists with exactly want's size and SHA-256.
func FileMatches(path string, want Artifact) bool {
	fh, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = fh.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, fh)
	if err != nil || n != want.Size {
		return false
	}
	return strings.EqualFold(hex.EncodeToString(h.Sum(nil)), want.SHA256)
}

// ReadPublished loads and re-verifies the release published in dir against anchor (nil: compiled-in).
// It returns (nil, nil) when nothing is published yet.
func ReadPublished(dir string, anchor *TrustAnchor) (*Published, error) {
	mBytes, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sig, err := os.ReadFile(filepath.Join(dir, SignatureFile))
	if err != nil {
		return nil, err
	}
	mldsaSig, err := os.ReadFile(filepath.Join(dir, MLDSASignatureFile))
	if err != nil {
		return nil, err
	}
	m, err := VerifyWithKeys(mBytes, string(sig), string(mldsaSig), anchor)
	if err != nil {
		return nil, fmt.Errorf("published release in %s: %w", dir, err)
	}
	return &Published{
		Manifest:       m,
		ManifestBytes:  mBytes,
		Signature:      strings.TrimSpace(string(sig)),
		MLDSASignature: strings.TrimSpace(string(mldsaSig)),
	}, nil
}
