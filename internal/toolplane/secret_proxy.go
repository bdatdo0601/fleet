package toolplane

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/codemode"
)

const (
	secretHandlePrefix = "fltsec_"
	secretHandleTTL    = time.Hour
	maxProxyRespBytes  = 2 * 1024 * 1024
	maxProxyRedirects  = 3
)

type secretHandle struct {
	Handle       string
	Pack         string
	AccountID    string
	AllowedHosts []string
	Placement    string
	ExpiresAt    time.Time
}

// SecretProxy mints short-lived opaque fltsec_ handles and performs SSRF-guarded HTTP requests
// with in-memory credential placement and response secret scrubbing (no TLS MITM).
type SecretProxy struct {
	mu      sync.RWMutex
	handles map[string]secretHandle
	resolve func(ctx context.Context, accountID string) (secret string, prov Provider, err error)
	lookup  func(ctx context.Context, host string) ([]netip.Addr, error)
	client  *http.Client
	allowLO bool
}

// NewSecretProxy constructs a SecretProxy backed by resolveFn.
func NewSecretProxy(resolveFn func(context.Context, string) (string, Provider, error)) *SecretProxy {
	return &SecretProxy{
		handles: make(map[string]secretHandle),
		resolve: resolveFn,
		lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
	}
}

// MintHandle issues a 1-hour opaque fltsec_ handle bound to pack, accountID, allowedHosts, and placement.
func (sp *SecretProxy) MintHandle(pack, accountID string, allowedHosts []string, placement string) string {
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	h := secretHandlePrefix + hex.EncodeToString(raw[:])
	sp.mu.Lock()
	sp.handles[h] = secretHandle{
		Handle:       h,
		Pack:         pack,
		AccountID:    accountID,
		AllowedHosts: slices.Clone(allowedHosts),
		Placement:    placement,
		ExpiresAt:    time.Now().Add(secretHandleTTL),
	}
	sp.mu.Unlock()
	return h
}

func (sp *SecretProxy) lookupHandle(handle, pack string) (secretHandle, bool) {
	sp.mu.RLock()
	h, ok := sp.handles[handle]
	sp.mu.RUnlock()
	if !ok || time.Now().After(h.ExpiresAt) {
		return secretHandle{}, false
	}
	if pack != "" && h.Pack != "" && h.Pack != pack {
		return secretHandle{}, false
	}
	return h, true
}

func applyPlacement(req *http.Request, placement, secret string) {
	p := strings.TrimSpace(placement)
	switch {
	case p == "" || strings.EqualFold(p, "bearer"):
		req.Header.Set("Authorization", "Bearer "+secret)
	case strings.HasPrefix(strings.ToLower(p), "header:"):
		name := strings.TrimSpace(p[len("header:"):])
		if name != "" {
			req.Header.Set(name, secret)
		}
	case strings.HasPrefix(strings.ToLower(p), "query:"):
		name := strings.TrimSpace(p[len("query:"):])
		if name != "" && req.URL != nil {
			q := req.URL.Query()
			q.Set(name, secret)
			req.URL.RawQuery = q.Encode()
		}
	case strings.EqualFold(p, "basic"):
		req.Header.Set("Authorization", "Basic "+secret)
	}
}

func scrubSecret(text, secret string) string {
	if secret == "" || len(secret) < 4 {
		return text
	}
	return strings.ReplaceAll(text, secret, "[redacted]")
}

func (sp *SecretProxy) checkHost(ctx context.Context, target *url.URL, allowHosts []string) error {
	if target == nil || target.Hostname() == "" {
		return newErr(400, "invalid_url", "invalid target URL")
	}
	host := strings.ToLower(target.Hostname())
	isLoopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if target.Scheme != "https" && (!sp.allowLO || !isLoopback || target.Scheme != "http") {
		return newErr(403, "insecure_scheme", "credentialed fetch requires HTTPS")
	}
	if len(allowHosts) > 0 && !codemode.HostMatchesAllowlist(host, allowHosts) {
		return newErr(403, "host_denied", fmt.Sprintf("host %q is not in provider allowed_hosts", host))
	}
	if sp.allowLO && isLoopback {
		return nil
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if codemode.IsBlockedEgressAddr(addr) {
			return newErr(403, "ssrf_blocked", "blocked private/internal/mesh IP")
		}
		return nil
	}
	ips, err := sp.lookup(ctx, host)
	if err != nil || len(ips) == 0 {
		return newErr(502, "dns_failed", "DNS lookup failed for "+host)
	}
	if slices.ContainsFunc(ips, codemode.IsBlockedEgressAddr) {
		return newErr(403, "ssrf_blocked", "blocked private/internal/mesh IP")
	}
	return nil
}

// HandleFetch executes an HTTP request replacing any fltsec_ handle in headers with the real secret
// in memory, enforcing HTTPS/allowlist/SSRF checks and stripping credentials across redirects.
func (sp *SecretProxy) HandleFetch(ctx context.Context, req codemode.FetchRequest) (codemode.FetchResponse, error) {
	u, err := url.Parse(strings.TrimSpace(req.URL))
	if err != nil || u.Hostname() == "" {
		return codemode.FetchResponse{}, newErr(400, "invalid_url", "invalid fetch URL")
	}
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	if method == "" {
		method = http.MethodGet
	}

	var usedSecret string
	var allowHosts []string
	headers := make(http.Header)
	for k, v := range req.Headers {
		if idx := strings.Index(v, secretHandlePrefix); idx >= 0 {
			rest := v[idx:]
			end := strings.IndexAny(rest, " \t;,'\"")
			tok := rest
			if end >= 0 {
				tok = rest[:end]
			}
			h, ok := sp.lookupHandle(tok, req.Pack)
			if !ok {
				return codemode.FetchResponse{}, newErr(403, "invalid_handle", "secret handle invalid, expired, or wrong pack")
			}
			if err := sp.checkHost(ctx, u, h.AllowedHosts); err != nil {
				return codemode.FetchResponse{}, err
			}
			secret, _, rErr := sp.resolve(ctx, h.AccountID)
			if rErr != nil {
				return codemode.FetchResponse{}, rErr
			}
			usedSecret = secret
			allowHosts = h.AllowedHosts
			headers.Set(k, strings.ReplaceAll(v, tok, secret))
			continue
		}
		headers.Set(k, v)
	}
	if err := sp.checkHost(ctx, u, allowHosts); err != nil {
		return codemode.FetchResponse{}, err
	}
	return sp.doWithSafeRedirects(ctx, method, u, headers, req.Body, usedSecret, allowHosts)
}

// FetchWithAccount executes an HTTP request authenticated directly by an Account ID.
func (sp *SecretProxy) FetchWithAccount(ctx context.Context, accountID, method, rawURL string, headers http.Header, body string) (codemode.FetchResponse, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Hostname() == "" {
		return codemode.FetchResponse{}, newErr(400, "invalid_url", "invalid URL")
	}
	if headers == nil {
		headers = make(http.Header)
	}
	var secret string
	var allowHosts []string
	if strings.TrimSpace(accountID) != "" {
		var prov Provider
		secret, prov, err = sp.resolve(ctx, accountID)
		if err != nil {
			return codemode.FetchResponse{}, err
		}
		allowHosts = prov.AllowedHosts
		if err := sp.checkHost(ctx, u, allowHosts); err != nil {
			return codemode.FetchResponse{}, err
		}
		tmpReq := &http.Request{URL: u, Header: headers}
		applyPlacement(tmpReq, prov.Placement, secret)
	} else if err := sp.checkHost(ctx, u, nil); err != nil {
		return codemode.FetchResponse{}, err
	}
	return sp.doWithSafeRedirects(ctx, method, u, headers, body, secret, allowHosts)
}

func (sp *SecretProxy) doWithSafeRedirects(ctx context.Context, method string, curURL *url.URL, headers http.Header, body, secret string, allowHosts []string) (codemode.FetchResponse, error) {
	cli := sp.client
	if cli == nil {
		cli = &http.Client{
			Timeout:       30 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	origHost := strings.ToLower(curURL.Hostname())
	curHeaders := headers.Clone()
	curBody := body

	for hop := 0; hop <= maxProxyRedirects; hop++ {
		var bodyReader io.Reader
		if curBody != "" {
			bodyReader = strings.NewReader(curBody)
		}
		outReq, err := http.NewRequestWithContext(ctx, method, curURL.String(), bodyReader)
		if err != nil {
			return codemode.FetchResponse{}, newErr(400, "invalid_request", scrubSecret(err.Error(), secret))
		}
		outReq.Header = curHeaders.Clone()
		resp, err := cli.Do(outReq)
		if err != nil {
			return codemode.FetchResponse{}, newErr(502, "fetch_failed", scrubSecret(err.Error(), secret))
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			loc := strings.TrimSpace(resp.Header.Get("Location"))
			_ = resp.Body.Close()
			if loc == "" || hop == maxProxyRedirects {
				return codemode.FetchResponse{Status: resp.StatusCode}, nil
			}
			nextURL, pErr := curURL.Parse(loc)
			if pErr != nil {
				return codemode.FetchResponse{}, newErr(502, "invalid_redirect", "invalid redirect URL")
			}
			nextHost := strings.ToLower(nextURL.Hostname())
			// Strip injected credentials on cross-host redirects.
			if nextHost != origHost {
				curHeaders.Del("Authorization")
				curHeaders.Del("Cookie")
				curHeaders.Del("X-Api-Key")
				if err := sp.checkHost(ctx, nextURL, nil); err != nil {
					return codemode.FetchResponse{}, err
				}
			} else if err := sp.checkHost(ctx, nextURL, allowHosts); err != nil {
				return codemode.FetchResponse{}, err
			}
			if resp.StatusCode == http.StatusSeeOther {
				method = http.MethodGet
				curBody = ""
			}
			curURL = nextURL
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxProxyRespBytes))
		_ = resp.Body.Close()
		outHeaders := make(map[string]string, len(resp.Header))
		for k, vals := range resp.Header {
			if len(vals) > 0 {
				outHeaders[k] = scrubSecret(vals[0], secret)
			}
		}
		return codemode.FetchResponse{
			Status:  resp.StatusCode,
			Headers: outHeaders,
			Body:    scrubSecret(string(raw), secret),
		}, nil
	}
	return codemode.FetchResponse{}, newErr(502, "too_many_redirects", "exceeded redirect limit")
}
