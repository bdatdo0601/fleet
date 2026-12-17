package plugins

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

type ghReleaseAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

type ghReleasePayload struct {
	TagName string           `json:"tag_name"`
	Assets  []ghReleaseAsset `json:"assets"`
}

func (f *ReleaseFetcher) apiBase() string {
	if f != nil && strings.TrimSpace(f.APIBase) != "" {
		return strings.TrimRight(strings.TrimSpace(f.APIBase), "/")
	}
	return "https://api.github.com"
}

func (f *ReleaseFetcher) apiHost() string {
	u, err := url.Parse(f.apiBase())
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

func (f *ReleaseFetcher) webBase() string {
	if f != nil && strings.TrimSpace(f.WebBase) != "" {
		return strings.TrimRight(strings.TrimSpace(f.WebBase), "/")
	}
	if f == nil || strings.TrimSpace(f.APIBase) == "" || strings.EqualFold(f.apiHost(), "api.github.com") {
		return "https://github.com"
	}
	return ""
}

func (f *ReleaseFetcher) httpClient() *http.Client {
	if f != nil && f.Client != nil {
		return f.Client
	}
	return &http.Client{
		Timeout: 2 * time.Minute,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if err := f.checkURL(req.URL.String()); err != nil {
				return err
			}
			if len(via) > 0 && !strings.EqualFold(req.URL.Host, via[0].URL.Host) {
				req.Header.Del("Authorization")
				req.Header.Del("X-GitHub-Api-Version")
			}
			return nil
		},
	}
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
	if tok := f.githubToken(); tok != "" && strings.EqualFold(req.URL.Host, f.apiHost()) {
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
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

func (f *ReleaseFetcher) fetchReleaseMetadata(ctx context.Context, repo, tag, prevETag string) (ghReleasePayload, string, bool, error) {
	base := f.apiBase()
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
		body := strings.TrimSpace(string(b))
		if rlErr := parseRateLimitError(endpoint, resp, body); rlErr != nil {
			return ghReleasePayload{}, "", false, rlErr
		}
		return ghReleasePayload{}, "", false, fmt.Errorf("GET %s: HTTP %d: %s", endpoint, resp.StatusCode, body)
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

// RateLimitError represents a GitHub API rate-limit (HTTP 403/429) response.
type RateLimitError struct {
	URL        string
	StatusCode int
	ResetAt    time.Time
	RetryAfter time.Duration
	Message    string
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("GET %s: HTTP %d: %s", e.URL, e.StatusCode, e.Message)
}

// RetryDelay returns how long callers should wait before retrying after a rate limit.
func (e *RateLimitError) RetryDelay(now time.Time) time.Duration {
	if e == nil {
		return 0
	}
	if e.RetryAfter > 0 {
		return e.RetryAfter
	}
	if !e.ResetAt.IsZero() && e.ResetAt.After(now) {
		return e.ResetAt.Sub(now) + 5*time.Second
	}
	return 0
}

func parseRateLimitError(endpoint string, resp *http.Response, body string) *RateLimitError {
	if resp == nil {
		return nil
	}
	rem := strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining"))
	ra := strings.TrimSpace(resp.Header.Get("Retry-After"))
	isRateLimit := resp.StatusCode == http.StatusTooManyRequests ||
		(resp.StatusCode == http.StatusForbidden && (rem == "0" || ra != "" || strings.Contains(strings.ToLower(body), "rate limit")))
	if !isRateLimit {
		return nil
	}
	var retryAfter time.Duration
	if ra != "" {
		if secs, err := strconv.Atoi(ra); err == nil && secs > 0 {
			retryAfter = time.Duration(secs) * time.Second
		} else if t, err := http.ParseTime(ra); err == nil {
			if d := time.Until(t); d > 0 {
				retryAfter = d
			}
		}
	}
	var resetAt time.Time
	if rawReset := strings.TrimSpace(resp.Header.Get("X-RateLimit-Reset")); rawReset != "" {
		if epoch, err := strconv.ParseInt(rawReset, 10, 64); err == nil && epoch > 0 {
			resetAt = time.Unix(epoch, 0).UTC()
		}
	}
	return &RateLimitError{
		URL:        endpoint,
		StatusCode: resp.StatusCode,
		ResetAt:    resetAt,
		RetryAfter: retryAfter,
		Message:    body,
	}
}

func (f *ReleaseFetcher) extractLatestTagFromRedirect(reqURL *url.URL, resp *http.Response, repo string) (string, bool) {
	if reqURL == nil || resp == nil {
		return "", false
	}
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return "", false
	}
	locRaw := strings.TrimSpace(resp.Header.Get("Location"))
	if locRaw == "" {
		return "", false
	}
	locURL, err := reqURL.Parse(locRaw)
	if err != nil || f.checkURL(locURL.String()) != nil || !strings.EqualFold(locURL.Host, reqURL.Host) {
		return "", false
	}
	prefix, rawTag, found := strings.Cut(locURL.EscapedPath(), "/releases/tag/")
	if !found || !strings.EqualFold(strings.TrimPrefix(prefix, "/"), repo) {
		return "", false
	}
	unescaped, err := url.PathUnescape(rawTag)
	if err != nil {
		return "", false
	}
	tag := strings.TrimSpace(unescaped)
	if tag == "" || !ghTagRe.MatchString(tag) || strings.Contains(tag, "..") {
		return "", false
	}
	return tag, true
}

func (f *ReleaseFetcher) resolveLatestTagViaWeb(ctx context.Context, repo string) (string, bool, error) {
	webBase := f.webBase()
	if webBase == "" {
		return "", false, nil
	}
	rawURL := webBase + "/" + repo + "/releases/latest"
	if err := f.checkURL(rawURL); err != nil {
		return "", false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, rawURL, nil)
	if err != nil {
		return "", false, err
	}
	req.Header.Set("User-Agent", "fleet-plugin")

	noRedirect := *f.httpClient()
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	resp, doErr := noRedirect.Do(req)
	if doErr == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		tag, ok := f.extractLatestTagFromRedirect(req.URL, resp, repo)
		return tag, ok, nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", false, ctxErr
	}
	return "", false, nil
}

func escapeGitHubTagPath(tag string) string {
	parts := strings.Split(tag, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return strings.Join(parts, "/")
}

func directReleasePayload(webBase, repo, tag string, assetNames ...string) ghReleasePayload {
	base := strings.TrimRight(webBase, "/") + "/" + repo + "/releases/download/" + escapeGitHubTagPath(tag) + "/"
	assets := make([]ghReleaseAsset, 0, len(assetNames))
	for _, name := range assetNames {
		if strings.TrimSpace(name) == "" {
			continue
		}
		assets = append(assets, ghReleaseAsset{
			Name: name,
			URL:  base + url.PathEscape(name),
		})
	}
	return ghReleasePayload{
		TagName: tag,
		Assets:  assets,
	}
}

func resolveBuiltinReleasePayload(
	ctx context.Context,
	fetcher *ReleaseFetcher,
	repo, pinnedTag string,
	assetNamesFn func(tag string) []string,
) (ghReleasePayload, string, error) {
	if webBase := fetcher.webBase(); webBase != "" {
		if cleanTag := strings.TrimSpace(pinnedTag); cleanTag != "" {
			return directReleasePayload(webBase, repo, cleanTag, assetNamesFn(cleanTag)...), "", nil
		}
		latestTag, ok, err := fetcher.resolveLatestTagViaWeb(ctx, repo)
		if err != nil {
			return ghReleasePayload{}, "", err
		}
		if ok {
			return directReleasePayload(webBase, repo, latestTag, assetNamesFn(latestTag)...), "", nil
		}
	}
	payload, etag, _, err := fetcher.fetchReleaseMetadata(ctx, repo, pinnedTag, "")
	return payload, etag, err
}

func resolveGenericUpdateMetadata(
	ctx context.Context,
	fetcher *ReleaseFetcher,
	inst InstalledPlugin,
	prevState ReleaseState,
	repo, now string,
) (payload ghReleasePayload, etag string, skippedRes UpdateResult, skipped bool, err error) {
	if fetcher.webBase() != "" && fetcher.githubToken() == "" {
		latestTag, ok, wErr := fetcher.resolveLatestTagViaWeb(ctx, repo)
		if wErr != nil {
			return ghReleasePayload{}, "", UpdateResult{}, false, wErr
		}
		if ok {
			if skipRes, isSkipped := checkReleaseUpdateSkip(inst, prevState, latestTag, prevState.ETag, now, false); isSkipped {
				return ghReleasePayload{}, "", skipRes, true, nil
			}
			payload, etag, _, err = fetcher.fetchReleaseMetadata(ctx, repo, latestTag, "")
			if err != nil {
				return ghReleasePayload{}, "", UpdateResult{}, false, err
			}
			if skipRes, isSkipped := checkReleaseUpdateSkip(inst, prevState, payload.TagName, etag, now, false); isSkipped {
				return ghReleasePayload{}, "", skipRes, true, nil
			}
			return payload, etag, UpdateResult{}, false, nil
		}
	}
	payload, etag, notMod, err := fetcher.fetchReleaseMetadata(ctx, repo, "", prevState.ETag)
	if err != nil {
		return ghReleasePayload{}, "", UpdateResult{}, false, err
	}
	if skipRes, isSkipped := checkReleaseUpdateSkip(inst, prevState, payload.TagName, etag, now, notMod); isSkipped {
		return ghReleasePayload{}, "", skipRes, true, nil
	}
	return payload, etag, UpdateResult{}, false, nil
}
