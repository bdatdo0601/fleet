package tlsdns

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/bdatdo0601/fleet/internal/auth"
	"github.com/bdatdo0601/fleet/internal/observability"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
)

const (
	certCheckInterval = 2 * time.Second
	dnsCacheTTL       = 5 * time.Second
	dnsMaxBackoff     = 15 * time.Second
)

type edgeAuthCtxKey struct{}

type edgeAuthInfo struct {
	peerIP   string
	token    string
	upstream *url.URL
	isPlugin bool
	identity edgeIdentityResult
}

type pluginRoute struct {
	pluginName     string
	upstream       *url.URL
	adminOnly      bool
	authCfg        *plugins.EdgeAuthConfig
	frameAncestors []string
}

func newPluginRouteLoader(stateDir string) func() map[string]pluginRoute {
	var mu sync.Mutex
	var cached map[string]pluginRoute
	var lastChecked time.Time
	return func() map[string]pluginRoute {
		mu.Lock()
		defer mu.Unlock()
		if cached != nil && time.Since(lastChecked) < certCheckInterval {
			return cached
		}
		lastChecked = time.Now()
		list, err := plugins.LoadAll(stateDir)
		if err != nil {
			return cached
		}
		next := make(map[string]pluginRoute, len(list))
		for _, p := range list {
			if p.Manifest.Edge == nil || p.Manifest.Edge.Subdomain == "" || p.Manifest.Service == nil || p.Manifest.Service.Upstream == "" {
				continue
			}
			u, uErr := url.Parse(p.Manifest.Service.Upstream)
			if uErr != nil {
				continue
			}
			var ancestors []string
			for _, fa := range p.Manifest.Edge.FrameAncestors {
				if norm := strings.ToLower(strings.TrimSpace(fa)); norm != "" {
					ancestors = append(ancestors, norm)
				}
			}
			next[strings.ToLower(p.Manifest.Edge.Subdomain)] = pluginRoute{
				pluginName:     p.Manifest.Name,
				upstream:       u,
				adminOnly:      strings.EqualFold(strings.TrimSpace(p.Manifest.Edge.Exposure), plugins.EdgeExposureAdminOnly),
				authCfg:        effectivePluginEdgeAuth(p),
				frameAncestors: ancestors,
			}
		}
		cached = next
		return cached
	}
}

func effectivePluginEdgeAuth(p plugins.InstalledPlugin) *plugins.EdgeAuthConfig {
	if p.Manifest.Edge != nil && p.Manifest.Edge.Auth != nil {
		return p.Manifest.Edge.Auth
	}
	switch strings.ToLower(strings.TrimSpace(p.Manifest.Name)) {
	case plugins.PocketIDPluginName:
		return &plugins.EdgeAuthConfig{Mode: plugins.EdgeAuthModeNone}
	case plugins.ObservabilityPluginName:
		if edge := plugins.BuiltinObservabilityManifest("").Edge; edge != nil {
			return edge.Auth
		}
	case plugins.SlackerPluginName:
		if edge := plugins.BuiltinSlackerManifest("").Edge; edge != nil {
			return edge.Auth
		}
	}
	return nil
}

func isRexHost(hostHeader, domain string) bool {
	host := strings.TrimSpace(hostHeader)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	sub, rest, ok := strings.Cut(host, ".")
	if !ok || rest == "" {
		return false
	}
	if cleanDom := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), ".")); cleanDom != "" && rest != cleanDom {
		return false
	}
	return strings.HasPrefix(sub, "rex-")
}

func hasBrowserFetchHeader(r *http.Request) bool {
	if r == nil {
		return false
	}
	return strings.TrimSpace(r.Header.Get("Origin")) != "" ||
		strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")) != "" ||
		strings.TrimSpace(r.Header.Get("Sec-Fetch-Mode")) != ""
}

func resolvePluginTarget(hostHeader, domain string, routes map[string]pluginRoute) (pluginRoute, bool) {
	if len(routes) == 0 {
		return pluginRoute{}, false
	}
	host := strings.TrimSpace(hostHeader)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(strings.TrimSuffix(strings.Trim(host, "[]"), "."))
	sub, rest, ok := strings.Cut(host, ".")
	if !ok || rest == "" {
		return pluginRoute{}, false
	}
	if cleanDom := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), ".")); cleanDom != "" && rest != cleanDom {
		return pluginRoute{}, false
	}
	route, exists := routes[sub]
	return route, exists
}

func newCachedTokenLoader(readFn func() (string, error)) func() string {
	var mu sync.Mutex
	var cachedTok string
	var tokenChecked time.Time
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		if cachedTok != "" && time.Since(tokenChecked) < certCheckInterval {
			return cachedTok
		}
		tokenChecked = time.Now()
		if tok, err := readFn(); err == nil {
			cachedTok = tok
		} else {
			cachedTok = ""
		}
		return cachedTok
	}
}

func newEdgeTokenLoader(stateDir string) func() string {
	return newCachedTokenLoader(func() (string, error) {
		return ReadEdgeToken(stateDir)
	})
}

type fileStamp struct {
	modTime time.Time
	size    int64
}

// CertLoader loads and hot-reloads fullchain.pem + privkey.pem whenever files change.
type CertLoader struct {
	fullchainPath string
	privkeyPath   string

	mu          sync.Mutex
	lastChecked time.Time
	certStamp   fileStamp
	keyStamp    fileStamp
	cached      *tls.Certificate
}

// NewCertLoader creates a CertLoader watching stateDir/tls/{fullchain.pem,privkey.pem}.
func NewCertLoader(stateDir string) *CertLoader {
	p := CertPaths(stateDir)
	return &CertLoader{
		fullchainPath: p.Fullchain,
		privkeyPath:   p.Privkey,
	}
}

func statStamp(path string) (fileStamp, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileStamp{}, err
	}
	return fileStamp{modTime: info.ModTime(), size: info.Size()}, nil
}

// GetCertificate satisfies tls.Config.GetCertificate with hot-reload on file change.
func (c *CertLoader) GetCertificate(_ *tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()
	if c.cached != nil && now.Sub(c.lastChecked) < certCheckInterval {
		return c.cached, nil
	}
	c.lastChecked = now

	cs, err1 := statStamp(c.fullchainPath)
	ks, err2 := statStamp(c.privkeyPath)
	if err1 != nil || err2 != nil {
		if c.cached != nil {
			return c.cached, nil
		}
		return nil, fmt.Errorf("TLS certificate unavailable: %w", errors.Join(err1, err2))
	}
	if c.cached != nil && cs == c.certStamp && ks == c.keyStamp {
		return c.cached, nil
	}
	pair, err := tls.LoadX509KeyPair(c.fullchainPath, c.privkeyPath)
	if err != nil {
		if c.cached != nil {
			return c.cached, nil
		}
		return nil, fmt.Errorf("load TLS keypair: %w", err)
	}
	c.certStamp = cs
	c.keyStamp = ks
	c.cached = &pair
	return c.cached, nil
}

func clientIPFromAddr(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err == nil && host != "" {
		return strings.Trim(host, "[]")
	}
	return strings.Trim(remoteAddr, "[]")
}

func peerIPFromAddr(remoteAddr string) (string, netip.Addr, bool) {
	raw := clientIPFromAddr(remoteAddr)
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return "", netip.Addr{}, false
	}
	addr = addr.Unmap()
	if !addr.IsValid() {
		return "", netip.Addr{}, false
	}
	return addr.String(), addr, true
}

func isAdminPeer(addr netip.Addr, adminIPs []string) bool {
	for _, raw := range adminIPs {
		ip, err := netip.ParseAddr(strings.TrimSpace(raw))
		if err == nil && ip.Unmap() == addr {
			return true
		}
	}
	return false
}

func resolveEdgeRecordProvider(upstreamURL, stateDir string, providers []RecordProvider) RecordProvider {
	for _, p := range providers {
		if p != nil {
			return p
		}
	}
	return NewCachedRecordProvider(upstreamURL, stateDir, nil)
}

func resolveExplicitEdgeRecordProvider(providers []RecordProvider) RecordProvider {
	for _, p := range providers {
		if p != nil {
			return p
		}
	}
	return nil
}

func isAdminGroupName(group string) bool {
	switch strings.ToLower(strings.TrimSpace(group)) {
	case "admin", "workstation", "mobile-admin", "lighthouse":
		return true
	}
	return false
}

func allowEdgeMeshPeer(ctx context.Context, addr netip.Addr, isPlugin bool, route pluginRoute, explicitProvider, fallbackProvider RecordProvider, tracker *edgeConnTracker) (DNSSnapshot, bool) {
	provider := explicitProvider
	if provider == nil && (addr.IsLoopback() || (isPlugin && route.adminOnly)) {
		provider = fallbackProvider
	}
	if addr.IsLoopback() {
		if provider != nil {
			if snap, err := provider(ctx); err == nil {
				if tracker != nil {
					tracker.ApplySnapshot(snap)
				}
				return snap, true
			}
		}
		return DNSSnapshot{}, true
	}
	if provider == nil {
		return DNSSnapshot{}, !isPlugin || !route.adminOnly
	}
	snap, err := provider(ctx)
	if err != nil {
		return DNSSnapshot{}, false
	}
	if tracker != nil {
		tracker.ApplySnapshot(snap)
	}
	if len(snap.ActiveDevices) > 0 {
		dev, ok := snap.ActiveDevices[addr.String()]
		if !ok {
			return snap, false
		}
		if isPlugin && route.adminOnly {
			return snap, isAdminGroupName(dev.Group) || isAdminPeer(addr, snap.AdminIPs)
		}
		return snap, true
	}
	if isPlugin && route.adminOnly {
		return snap, isAdminPeer(addr, snap.AdminIPs)
	}
	return snap, true
}

func buildEdgeReverseProxy(target *url.URL) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		FlushInterval: -1, // Preserve SSE streaming (/v1/assistant/stream).
		Rewrite: func(pr *httputil.ProxyRequest) {
			edgeInfo, hasAuth := pr.In.Context().Value(edgeAuthCtxKey{}).(edgeAuthInfo)
			upstream := target
			if hasAuth && edgeInfo.upstream != nil {
				upstream = edgeInfo.upstream
			}
			pr.SetURL(upstream)
			// Preserve browser Host header so server.checkBrowserOrigin matches Origin vs Host.
			pr.Out.Host = pr.In.Host
			pr.Out.Header.Del(HeaderClientIP)
			pr.Out.Header.Del(HeaderEdgeToken)
			auth.StripIdentityHeaders(pr.Out.Header)
			auth.StripCallerHeaders(pr.Out.Header)
			if hasAuth {
				pr.Out.Header.Set(HeaderClientIP, edgeInfo.peerIP)
				if !edgeInfo.isPlugin {
					pr.Out.Header.Set(HeaderEdgeToken, edgeInfo.token)
				}
				setEdgeIdentityHeaders(pr.Out.Header, edgeInfo.identity)
			}
			pr.Out.Header.Set("X-Forwarded-Proto", "https")
		},
	}
}

func setEdgeIdentityHeaders(h http.Header, id edgeIdentityResult) {
	if id.jwt != "" {
		h.Set(auth.HeaderIdentity, id.jwt)
	}
	if id.user != "" {
		h.Set(auth.HeaderUser, id.user)
	}
	if id.email != "" {
		h.Set(auth.HeaderEmail, id.email)
	}
	if id.group != "" {
		h.Set(auth.HeaderGroups, id.group)
	}
	if id.sub != "" {
		h.Set(auth.HeaderSub, id.sub)
	}
}

func newSelfEdgeOIDCHTTPClient(httpsAddr string, provider RecordProvider) *http.Client {
	_, localPort, err := net.SplitHostPort(strings.TrimSpace(httpsAddr))
	if err != nil || localPort == "" || localPort == "0" {
		localPort = fmt.Sprintf("%d", paths.HTTPSPort())
	}
	baseDialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if provider != nil {
			if host, _, splitErr := net.SplitHostPort(addr); splitErr == nil {
				if snap, sErr := provider(ctx); sErr == nil {
					dom := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(snap.Domain)), ".")
					lh := strings.ToLower(strings.TrimSpace(host))
					if dom != "" && (lh == dom || strings.HasSuffix(lh, "."+dom)) {
						addr = net.JoinHostPort("127.0.0.1", localPort)
					}
				}
			}
		}
		return baseDialer.DialContext(ctx, network, addr)
	}
	return &http.Client{Timeout: 10 * time.Second, Transport: tr}
}

func newHTTPSProxyWithTracker(upstreamURL, stateDir string, tracker *edgeConnTracker, oidcHTTP *http.Client, providers ...RecordProvider) (http.Handler, error) {
	explicitProvider := resolveExplicitEdgeRecordProvider(providers)
	fallbackProvider := resolveEdgeRecordProvider(upstreamURL, stateDir, providers)
	target, err := url.Parse(upstreamURL)
	if err != nil {
		return nil, fmt.Errorf("invalid upstream URL %q: %w", upstreamURL, err)
	}
	if tracker == nil {
		tracker = newEdgeConnTracker()
	}

	loadToken := newEdgeTokenLoader(stateDir)
	loadPlugins := newPluginRouteLoader(stateDir)
	authLoader := newEdgeAuthLoader(stateDir, oidcHTTP)
	authLoader.loadPlugins = loadPlugins
	proxy := buildEdgeReverseProxy(target)

	rawHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hasDotDotSegment(r.URL.Path) || hasDotDotSegment(r.URL.RawPath) {
			http.Error(w, "invalid path", http.StatusBadRequest)
			return
		}
		info, ok := authorizeEdgeRequest(w, r, target, loadToken, loadPlugins, authLoader, explicitProvider, fallbackProvider, tracker)
		if !ok {
			return
		}
		reqCtx, cancelReq := context.WithCancel(r.Context())
		defer cancelReq()
		connID, cleanupConn := tracker.register(info.peerIP, cancelReq)
		defer cleanupConn()
		tw := &trackableResponseWriter{
			ResponseWriter: w,
			tracker:        tracker,
			peerIP:         info.peerIP,
			connID:         connID,
		}
		ctx := context.WithValue(reqCtx, edgeAuthCtxKey{}, info)
		proxy.ServeHTTP(tw, r.WithContext(ctx))
	})
	return observability.WrapHTTPHandler("edge", func(r *http.Request) (string, string) {
		sub := observability.SubdomainFromHost(r.Host)
		if pr, ok := resolvePluginTarget(r.Host, "", loadPlugins()); ok && pr.pluginName != "" {
			return "plugin:" + pr.pluginName, sub
		}
		return "edge", sub
	}, observability.DefaultHose(stateDir), rawHandler), nil
}

func authorizeEdgeRequest(
	w http.ResponseWriter,
	r *http.Request,
	target *url.URL,
	loadToken func() string,
	loadPlugins func() map[string]pluginRoute,
	authLoader *edgeAuthLoader,
	explicitProvider, fallbackProvider RecordProvider,
	tracker *edgeConnTracker,
) (edgeAuthInfo, bool) {
	peerIP, addr, ok := peerIPFromAddr(r.RemoteAddr)
	if !ok || (!addr.IsLoopback() && !meshPrefix.Contains(addr)) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return edgeAuthInfo{}, false
	}
	isRex := isRexHost(r.Host, "")
	if isRex && hasBrowserFetchHeader(r) {
		_, _ = fmt.Fprintf(os.Stderr, "fleet edge: rex 403 browser-fetch host=%q peer_ip=%q origin=%q sec_fetch_site=%q sec_fetch_mode=%q user_agent=%q\n",
			r.Host, peerIP, r.Header.Get("Origin"), r.Header.Get("Sec-Fetch-Site"), r.Header.Get("Sec-Fetch-Mode"), r.Header.Get("User-Agent"))
		writeEdgeJSON(w, http.StatusForbidden, map[string]string{"error": "browser requests blocked on rex endpoint"})
		return edgeAuthInfo{}, false
	}
	pluginRoute, isPlugin := pluginRoute{}, false
	if !isRex {
		pluginRoute, isPlugin = resolvePluginTarget(r.Host, "", loadPlugins())
	}
	tok := ""
	if !isPlugin {
		tok = loadToken()
		if tok == "" || peerIP == "" {
			http.Error(w, "service unavailable", http.StatusServiceUnavailable)
			return edgeAuthInfo{}, false
		}
	}
	if peerIP == "" {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return edgeAuthInfo{}, false
	}
	snap, allowed := allowEdgeMeshPeer(r.Context(), addr, isPlugin, pluginRoute, explicitProvider, fallbackProvider, tracker)
	if !allowed {
		http.Error(w, "forbidden", http.StatusForbidden)
		return edgeAuthInfo{}, false
	}
	if isRex && snap.Domain != "" && !isRexHost(r.Host, snap.Domain) {
		http.Error(w, "forbidden: invalid rex host", http.StatusForbidden)
		return edgeAuthInfo{}, false
	}
	if isPlugin && snap.Domain != "" {
		if _, domainOK := resolvePluginTarget(r.Host, snap.Domain, loadPlugins()); !domainOK {
			http.Error(w, "forbidden: invalid plugin host", http.StatusForbidden)
			return edgeAuthInfo{}, false
		}
	}
	idRes, authed := authenticateEdgeTarget(w, r, authLoader, snap, peerIP, addr, isRex, isPlugin, pluginRoute)
	if !authed {
		return edgeAuthInfo{}, false
	}
	info := edgeAuthInfo{
		peerIP:   peerIP,
		token:    tok,
		upstream: target,
		isPlugin: isPlugin,
		identity: idRes,
	}
	if isPlugin && pluginRoute.upstream != nil {
		info.upstream = pluginRoute.upstream
	}
	return info, true
}

func authenticateEdgeTarget(
	w http.ResponseWriter,
	r *http.Request,
	authLoader *edgeAuthLoader,
	snap DNSSnapshot,
	peerIP string,
	addr netip.Addr,
	isRex, isPlugin bool,
	route pluginRoute,
) (edgeIdentityResult, bool) {
	if isRex {
		return edgeIdentityResult{}, true
	}
	devInfo, hasDev := snap.ActiveDevices[addr.String()]
	if authLoader.handleAuthEndpoint(w, r, snap, peerIP, devInfo, hasDev, isPlugin, route) {
		return edgeIdentityResult{}, false
	}
	return authLoader.authenticateAndMintJWT(w, r, snap, peerIP, devInfo, hasDev, isPlugin, route)
}

func dnsBackoffDuration(failCount int) time.Duration {
	if failCount <= 1 {
		return time.Second
	}
	shift := min(failCount-1, 4)
	return min(time.Second<<shift, dnsMaxBackoff)
}

type cachedRecordProvider struct {
	endpoint       string
	eventsEndpoint string
	httpClient     *http.Client
	loadToken      func() string
	onUpdate       func(DNSSnapshot)

	mu          sync.Mutex
	cached      DNSSnapshot
	fetchedAt   time.Time
	hasCached   bool
	retryAfter  time.Time
	failCount   int
	lastErr     error
	refreshing  bool
	refreshDone chan struct{}
}

func (p *cachedRecordProvider) finishRefresh(snap DNSSnapshot, err error) (DNSSnapshot, error) {
	p.mu.Lock()
	if err != nil {
		p.failCount++
		p.retryAfter = time.Now().Add(dnsBackoffDuration(p.failCount))
		p.lastErr = err
	} else {
		p.cached = snap
		p.fetchedAt = time.Now()
		p.hasCached = true
		p.failCount = 0
		p.retryAfter = time.Time{}
		p.lastErr = nil
	}
	p.refreshing = false
	if p.refreshDone != nil {
		close(p.refreshDone)
		p.refreshDone = nil
	}
	onUpdate := p.onUpdate
	if err != nil {
		if p.hasCached {
			cached := p.cached
			p.mu.Unlock()
			return cached, nil
		}
		p.mu.Unlock()
		return DNSSnapshot{}, err
	}
	p.mu.Unlock()
	if onUpdate != nil {
		onUpdate(snap)
	}
	return snap, nil
}

func (p *cachedRecordProvider) fetchOnce(ctx context.Context) (DNSSnapshot, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.endpoint, nil)
	if err != nil {
		return p.finishRefresh(DNSSnapshot{}, err)
	}
	if tok := p.loadToken(); tok != "" {
		req.Header.Set(HeaderEdgeToken, tok)
		req.Header.Set(HeaderClientIP, "127.0.0.1")
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return p.finishRefresh(DNSSnapshot{}, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return p.finishRefresh(DNSSnapshot{}, fmt.Errorf("upstream DNS records HTTP %d", resp.StatusCode))
	}
	var snap DNSSnapshot
	if err := json.NewDecoder(resp.Body).Decode(&snap); err != nil {
		return p.finishRefresh(DNSSnapshot{}, err)
	}
	return p.finishRefresh(snap, nil)
}

func (p *cachedRecordProvider) get(ctx context.Context) (DNSSnapshot, error) {
	p.mu.Lock()
	if p.hasCached {
		snap := p.cached
		shouldRefresh := time.Since(p.fetchedAt) >= dnsCacheTTL &&
			!p.refreshing &&
			(p.retryAfter.IsZero() || !time.Now().Before(p.retryAfter))
		if shouldRefresh {
			p.refreshing = true
			p.refreshDone = make(chan struct{})
			go func() {
				bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				_, _ = p.fetchOnce(bgCtx)
			}()
		}
		p.mu.Unlock()
		return snap, nil
	}
	if !p.retryAfter.IsZero() && time.Now().Before(p.retryAfter) {
		err := p.lastErr
		p.mu.Unlock()
		return DNSSnapshot{}, err
	}
	if p.refreshing {
		done := p.refreshDone
		p.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return DNSSnapshot{}, ctx.Err()
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.hasCached {
			return p.cached, nil
		}
		return DNSSnapshot{}, p.lastErr
	}
	p.refreshing = true
	p.refreshDone = make(chan struct{})
	p.mu.Unlock()

	return p.fetchOnce(ctx)
}

// NewCachedRecordProvider polls upstreamURL/v1/dns/records with TTL caching, failure backoff, and stale fallback.
func NewCachedRecordProvider(upstreamURL, stateDir string, httpClient *http.Client) RecordProvider {
	prov, _ := newCachedRecordProviderWithEvents(upstreamURL, stateDir, httpClient, nil)
	return prov.get
}

func newCachedRecordProviderWithEvents(upstreamURL, stateDir string, httpClient *http.Client, onUpdate func(DNSSnapshot)) (*cachedRecordProvider, RecordProvider) {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: 3 * time.Second}
	}
	base := strings.TrimRight(upstreamURL, "/")
	p := &cachedRecordProvider{
		endpoint:       base + "/v1/dns/records",
		eventsEndpoint: base + "/v1/edge/events",
		httpClient:     httpClient,
		loadToken:      newEdgeTokenLoader(stateDir),
		onUpdate:       onUpdate,
	}
	return p, p.get
}

// EdgeOpts configures the root-owned `fleet edge` HTTPS + DNS daemon.
type EdgeOpts struct {
	StateDir    string
	UpstreamURL string
	HTTPSAddr   string
	DNSPort     int
	Logf        func(string, ...any)
}

// EdgeTLSConfig returns the TLS 1.3 configuration used by `fleet edge`.
// It prefers post-quantum ML-KEM key exchanges and falls back to classical
// TLS 1.3 curves (X25519, P-256) for native mobile clients that lack ML-KEM support.
func EdgeTLSConfig(getCert func(*tls.ClientHelloInfo) (*tls.Certificate, error)) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		CurvePreferences: []tls.CurveID{
			tls.X25519MLKEM768,
			tls.SecP256r1MLKEM768,
			tls.SecP384r1MLKEM1024,
			tls.MLKEM1024,
			tls.X25519,
			tls.CurveP256,
		},
		GetCertificate: getCert,
	}
}

func startEdgeHTTPSListeners(
	runCtx context.Context,
	srv *http.Server,
	tlsCfg *tls.Config,
	explicitAddr, upstreamURL string,
	logf func(string, ...any),
) (chan error, int, error) {
	if explicitAddr != "" {
		ln, err := net.Listen("tcp", explicitAddr)
		if err != nil {
			return nil, 0, fmt.Errorf("listen HTTPS %s: %w", explicitAddr, err)
		}
		logf("fleet edge HTTPS listening on %s -> %s", explicitAddr, upstreamURL)
		errCh := make(chan error, 2)
		go func() {
			if sErr := srv.Serve(tls.NewListener(ln, tlsCfg)); sErr != nil && !errors.Is(sErr, http.ErrServerClosed) {
				errCh <- fmt.Errorf("HTTPS server: %w", sErr)
				return
			}
			errCh <- nil
		}()
		return errCh, 2, nil
	}
	port := paths.HTTPSPort()
	loopAddr := fmt.Sprintf("127.0.0.1:%d", port)
	meshAddr := fmt.Sprintf("%s:%d", paths.LighthouseIP, port)
	loopLN, err := net.Listen("tcp4", loopAddr)
	if err != nil {
		return nil, 0, fmt.Errorf("listen HTTPS %s: %w", loopAddr, err)
	}
	logf("fleet edge HTTPS listening on %s -> %s", loopAddr, upstreamURL)
	errCh := make(chan error, 3)
	go func() {
		if sErr := srv.Serve(tls.NewListener(loopLN, tlsCfg)); sErr != nil && !errors.Is(sErr, http.ErrServerClosed) {
			errCh <- fmt.Errorf("HTTPS loopback server: %w", sErr)
			return
		}
		errCh <- nil
	}()
	go func() {
		errCh <- BindAndWatchTCP(runCtx, meshAddr, func(_ context.Context, mLN net.Listener) {
			if sErr := srv.Serve(tls.NewListener(mLN, tlsCfg)); sErr != nil && !errors.Is(sErr, http.ErrServerClosed) && !errors.Is(sErr, net.ErrClosed) {
				logf("fleet edge mesh HTTPS %s serve ended: %v", meshAddr, sErr)
			}
		}, logf)
	}()
	return errCh, 3, nil
}

// RunEdge runs the HTTPS reverse proxy and private mesh DNS server until ctx is canceled.
// When opts.HTTPSAddr is empty, it binds 127.0.0.1:<port> immediately and watches 10.213.0.1:<port>
// continuously via netwatch so Nebula restarts rebind cleanly without ever binding 0.0.0.0.
func RunEdge(ctx context.Context, opts EdgeOpts) error {
	if opts.UpstreamURL == "" {
		opts.UpstreamURL = fmt.Sprintf("http://127.0.0.1:%d", paths.APIPort())
	}
	if opts.DNSPort <= 0 {
		opts.DNSPort = paths.DNSPort()
	}
	logf := opts.Logf
	if logf == nil {
		logf = func(format string, args ...any) {
			_, _ = fmt.Fprintf(os.Stderr, format+"\n", args...)
		}
	}

	explicitAddr := strings.TrimSpace(opts.HTTPSAddr)
	oidcAddr := explicitAddr
	if oidcAddr == "" {
		oidcAddr = fmt.Sprintf("127.0.0.1:%d", paths.HTTPSPort())
	}
	tracker := newEdgeConnTracker()
	recProv, provider := newCachedRecordProviderWithEvents(opts.UpstreamURL, opts.StateDir, nil, tracker.ApplySnapshot)
	oidcClient := newSelfEdgeOIDCHTTPClient(oidcAddr, provider)
	proxyHandler, err := newHTTPSProxyWithTracker(opts.UpstreamURL, opts.StateDir, tracker, oidcClient, provider)
	if err != nil {
		return err
	}
	loader := NewCertLoader(opts.StateDir)
	tlsCfg := EdgeTLSConfig(loader.GetCertificate)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go recProv.StartEdgeEventsLoop(runCtx)

	srv := &http.Server{
		Addr:              oidcAddr,
		Handler:           proxyHandler,
		BaseContext:       func(net.Listener) context.Context { return runCtx },
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    64 * 1024,
		TLSConfig:         tlsCfg,
	}

	errCh, remaining, err := startEdgeHTTPSListeners(runCtx, srv, tlsCfg, explicitAddr, opts.UpstreamURL, logf)
	if err != nil {
		return err
	}
	go func() {
		errCh <- ServeDNS(runCtx, opts.DNSPort, provider, logf)
	}()

	var firstErr error
	select {
	case <-ctx.Done():
	case err := <-errCh:
		remaining--
		if err != nil {
			firstErr = err
		}
		cancel()
	}
	shutCtx, shutCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer shutCancel()
	if err := srv.Shutdown(shutCtx); err != nil {
		_ = srv.Close()
	}
	for range remaining {
		if err := <-errCh; err != nil && firstErr == nil && ctx.Err() == nil {
			firstErr = err
		}
	}
	return firstErr
}
