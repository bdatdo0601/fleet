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

type pinnedIPsKey struct{}

func withPinnedIPs(ctx context.Context, ips []netip.Addr) context.Context {
	if len(ips) == 0 {
		return ctx
	}
	return context.WithValue(ctx, pinnedIPsKey{}, ips)
}

func pinnedIPsFromContext(ctx context.Context) []netip.Addr {
	if ctx == nil {
		return nil
	}
	ips, _ := ctx.Value(pinnedIPsKey{}).([]netip.Addr)
	return ips
}

// SecretProxy mints short-lived opaque fltsec_ handles and performs SSRF-guarded HTTP requests
// with in-memory credential placement and response secret scrubbing (no TLS MITM).
type SecretProxy struct {
	mu      sync.RWMutex
	handles map[string]secretHandle
	resolve func(ctx context.Context, accountID string) (secret string, prov Provider, err error)
	lookup  func(ctx context.Context, host string) ([]netip.Addr, error)
	client  *http.Client
	pinned  *http.Client
	allowLO bool
}

// NewSecretProxy constructs a SecretProxy backed by resolveFn.
func NewSecretProxy(resolveFn func(context.Context, string) (string, Provider, error)) *SecretProxy {
	baseDialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		ips := pinnedIPsFromContext(ctx)
		if len(ips) == 0 {
			return baseDialer.DialContext(ctx, network, addr)
		}
		_, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		var lastErr error
		for _, ip := range ips {
			conn, dErr := baseDialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if dErr == nil {
				return conn, nil
			}
			lastErr = dErr
		}
		return nil, lastErr
	}
	return &SecretProxy{
		handles: make(map[string]secretHandle),
		resolve: resolveFn,
		lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		},
		pinned: &http.Client{
			Timeout:       30 * time.Second,
			Transport:     tr,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (sp *SecretProxy) evictExpiredLocked(now time.Time) {
	for k, v := range sp.handles {
		if now.After(v.ExpiresAt) {
			delete(sp.handles, k)
		}
	}
}

// MintHandle issues a 1-hour opaque fltsec_ handle bound to pack, accountID, allowedHosts, and placement.
func (sp *SecretProxy) MintHandle(pack, accountID string, allowedHosts []string, placement string) string {
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	h := secretHandlePrefix + hex.EncodeToString(raw[:])
	now := time.Now()
	sp.mu.Lock()
	sp.evictExpiredLocked(now)
	sp.handles[h] = secretHandle{
		Handle:       h,
		Pack:         strings.TrimSpace(pack),
		AccountID:    accountID,
		AllowedHosts: slices.Clone(allowedHosts),
		Placement:    placement,
		ExpiresAt:    now.Add(secretHandleTTL),
	}
	sp.mu.Unlock()
	return h
}

func (sp *SecretProxy) lookupHandle(handle, pack string) (secretHandle, bool) {
	now := time.Now()
	sp.mu.RLock()
	h, ok := sp.handles[handle]
	sp.mu.RUnlock()
	if !ok {
		return secretHandle{}, false
	}
	if now.After(h.ExpiresAt) {
		sp.mu.Lock()
		sp.evictExpiredLocked(now)
		sp.mu.Unlock()
		return secretHandle{}, false
	}
	if h.Pack != "" && strings.TrimSpace(pack) != h.Pack {
		return secretHandle{}, false
	}
	return h, true
}

func applyPlacement(req *http.Request, placement, secret string) (headerName, queryKey string) {
	p := strings.TrimSpace(placement)
	switch {
	case p == "" || strings.EqualFold(p, "bearer"):
		req.Header.Set("Authorization", "Bearer "+secret)
		return "Authorization", ""
	case strings.HasPrefix(strings.ToLower(p), "header:"):
		name := strings.TrimSpace(p[len("header:"):])
		if name != "" {
			req.Header.Set(name, secret)
			return name, ""
		}
	case strings.HasPrefix(strings.ToLower(p), "query:"):
		name := strings.TrimSpace(p[len("query:"):])
		if name != "" && req.URL != nil {
			q := req.URL.Query()
			q.Set(name, secret)
			req.URL.RawQuery = q.Encode()
			return "", name
		}
	case strings.EqualFold(p, "basic"):
		req.Header.Set("Authorization", "Basic "+secret)
		return "Authorization", ""
	}
	return "", ""
}

func scrubSecret(text, secret string) string {
	if secret == "" || len(secret) < 4 {
		return text
	}
	return strings.ReplaceAll(text, secret, "[redacted]")
}

func scrubSecrets(text string, secrets []string) string {
	for _, s := range secrets {
		text = scrubSecret(text, s)
	}
	return text
}

func (sp *SecretProxy) checkHost(ctx context.Context, target *url.URL, allowHosts []string) ([]netip.Addr, error) {
	if target == nil || target.Hostname() == "" {
		return nil, newErr(400, "invalid_url", "invalid target URL")
	}
	host := strings.ToLower(target.Hostname())
	isLoopback := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if target.Scheme != "https" && (!sp.allowLO || !isLoopback || target.Scheme != "http") {
		return nil, newErr(403, "insecure_scheme", "credentialed fetch requires HTTPS")
	}
	if len(allowHosts) > 0 && !codemode.HostMatchesAllowlist(host, allowHosts) {
		return nil, newErr(403, "host_denied", fmt.Sprintf("host %q is not in provider allowed_hosts", host))
	}
	if sp.allowLO && isLoopback {
		return nil, nil
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if codemode.IsBlockedEgressAddr(addr) {
			return nil, newErr(403, "ssrf_blocked", "blocked private/internal/mesh IP")
		}
		return []netip.Addr{addr.Unmap()}, nil
	}
	ips, err := sp.lookup(ctx, host)
	if err != nil || len(ips) == 0 {
		return nil, newErr(502, "dns_failed", "DNS lookup failed for "+host)
	}
	if slices.ContainsFunc(ips, codemode.IsBlockedEgressAddr) {
		return nil, newErr(403, "ssrf_blocked", "blocked private/internal/mesh IP")
	}
	return ips, nil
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

	var usedSecrets []string
	var allowLists [][]string
	secretHeaders := make(map[string]bool)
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
			if _, err := sp.checkHost(ctx, u, h.AllowedHosts); err != nil {
				return codemode.FetchResponse{}, err
			}
			secret, _, rErr := sp.resolve(ctx, h.AccountID)
			if rErr != nil {
				return codemode.FetchResponse{}, rErr
			}
			usedSecrets = append(usedSecrets, secret)
			if len(h.AllowedHosts) > 0 {
				allowLists = append(allowLists, h.AllowedHosts)
			}
			secretHeaders[http.CanonicalHeaderKey(k)] = true
			headers.Set(k, strings.ReplaceAll(v, tok, secret))
			continue
		}
		headers.Set(k, v)
	}
	if len(usedSecrets) == 0 {
		return codemode.FetchResponse{}, newErr(403, "handle_required", "fetch requires a valid pack-bound secret handle")
	}
	ips, err := sp.checkAllAllowLists(ctx, u, allowLists)
	if err != nil {
		return codemode.FetchResponse{}, err
	}
	return sp.doWithSafeRedirects(ctx, method, u, headers, req.Body, usedSecrets, secretHeaders, nil, allowLists, ips)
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
	var usedSecrets []string
	var allowLists [][]string
	secretHeaders := make(map[string]bool)
	var secretQueryKeys []string
	var ips []netip.Addr
	if strings.TrimSpace(accountID) != "" {
		var secret string
		var prov Provider
		secret, prov, err = sp.resolve(ctx, accountID)
		if err != nil {
			return codemode.FetchResponse{}, err
		}
		usedSecrets = append(usedSecrets, secret)
		if len(prov.AllowedHosts) > 0 {
			allowLists = append(allowLists, prov.AllowedHosts)
		}
		ips, err = sp.checkHost(ctx, u, prov.AllowedHosts)
		if err != nil {
			return codemode.FetchResponse{}, err
		}
		tmpReq := &http.Request{URL: u, Header: headers}
		hdrName, qKey := applyPlacement(tmpReq, prov.Placement, secret)
		if hdrName != "" {
			secretHeaders[http.CanonicalHeaderKey(hdrName)] = true
		}
		if qKey != "" {
			secretQueryKeys = append(secretQueryKeys, qKey)
		}
	} else {
		ips, err = sp.checkHost(ctx, u, nil)
		if err != nil {
			return codemode.FetchResponse{}, err
		}
	}
	return sp.doWithSafeRedirects(ctx, method, u, headers, body, usedSecrets, secretHeaders, secretQueryKeys, allowLists, ips)
}

func (sp *SecretProxy) checkAllAllowLists(ctx context.Context, target *url.URL, allowLists [][]string) ([]netip.Addr, error) {
	if len(allowLists) == 0 {
		return sp.checkHost(ctx, target, nil)
	}
	var ips []netip.Addr
	for _, al := range allowLists {
		var err error
		ips, err = sp.checkHost(ctx, target, al)
		if err != nil {
			return nil, err
		}
	}
	return ips, nil
}

func (sp *SecretProxy) doWithSafeRedirects(
	ctx context.Context,
	method string,
	curURL *url.URL,
	headers http.Header,
	body string,
	secrets []string,
	secretHeaders map[string]bool,
	secretQueryKeys []string,
	allowLists [][]string,
	curIPs []netip.Addr,
) (codemode.FetchResponse, error) {
	cli := sp.client
	if cli == nil {
		cli = sp.pinned
	}
	origHost := strings.ToLower(curURL.Hostname())
	curHeaders := headers.Clone()
	curBody := body

	for hop := 0; hop <= maxProxyRedirects; hop++ {
		var bodyReader io.Reader
		if curBody != "" {
			bodyReader = strings.NewReader(curBody)
		}
		hopCtx := withPinnedIPs(ctx, curIPs)
		outReq, err := http.NewRequestWithContext(hopCtx, method, curURL.String(), bodyReader)
		if err != nil {
			return codemode.FetchResponse{}, newErr(400, "invalid_request", scrubSecrets(err.Error(), secrets))
		}
		outReq.Header = curHeaders.Clone()
		resp, err := cli.Do(outReq)
		if err != nil {
			return codemode.FetchResponse{}, newErr(502, "fetch_failed", scrubSecrets(err.Error(), secrets))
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
			// Strip all injected credentials on cross-host redirects.
			if nextHost != origHost {
				curHeaders.Del("Authorization")
				curHeaders.Del("Proxy-Authorization")
				curHeaders.Del("Cookie")
				curHeaders.Del("X-Api-Key")
				for hdr := range secretHeaders {
					curHeaders.Del(hdr)
				}
				if len(secretQueryKeys) > 0 && nextURL.RawQuery != "" {
					q := nextURL.Query()
					for _, qk := range secretQueryKeys {
						q.Del(qk)
					}
					nextURL.RawQuery = q.Encode()
				}
				nextIPs, cErr := sp.checkHost(ctx, nextURL, nil)
				if cErr != nil {
					return codemode.FetchResponse{}, cErr
				}
				curIPs = nextIPs
			} else {
				nextIPs, cErr := sp.checkAllAllowLists(ctx, nextURL, allowLists)
				if cErr != nil {
					return codemode.FetchResponse{}, cErr
				}
				curIPs = nextIPs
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
				outHeaders[k] = scrubSecrets(vals[0], secrets)
			}
		}
		return codemode.FetchResponse{
			Status:  resp.StatusCode,
			Headers: outHeaders,
			Body:    scrubSecrets(string(raw), secrets),
		}, nil
	}
	return codemode.FetchResponse{}, newErr(502, "too_many_redirects", "exceeded redirect limit")
}
