package node

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	fleetMeshCIDR       = netip.MustParsePrefix("10.213.0.0/16")
	blockedLoopbackPort = map[int]bool{
		443:  true,
		1411: true,
		7443: true,
	}
)

// browserFilterProxy is a loopback HTTP and HTTPS CONNECT proxy that blocks
// agent Chrome from reaching the Fleet mesh domain, mesh CIDR (10.213.0.0/16),
// and lighthouse loopback admin/IdP ports.
type browserFilterProxy struct {
	mu         sync.RWMutex
	meshDomain string
	lookupIP   func(ctx context.Context, host string) ([]netip.Addr, error)

	ln        net.Listener
	server    *http.Server
	transport *http.Transport
	dialer    *net.Dialer
}

func startBrowserFilterProxy(meshDomain, listenAddr string) (*browserFilterProxy, error) {
	addr := strings.TrimSpace(listenAddr)
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	p := newBrowserFilterProxy(meshDomain, nil)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	p.ln = ln
	p.server = &http.Server{
		Handler:           p,
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if sErr := p.server.Serve(ln); sErr != nil && !errors.Is(sErr, http.ErrServerClosed) {
			_ = sErr
		}
	}()
	return p, nil
}

func newBrowserFilterProxy(meshDomain string, lookupIP func(ctx context.Context, host string) ([]netip.Addr, error)) *browserFilterProxy {
	d := &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}
	p := &browserFilterProxy{
		meshDomain: normalizeMeshDomain(meshDomain),
		lookupIP:   lookupIP,
		dialer:     d,
	}
	p.transport = &http.Transport{
		Proxy:               nil,
		DialContext:         p.dialFilteredContext,
		ForceAttemptHTTP2:   false,
		MaxIdleConns:        64,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	return p
}

func normalizeMeshDomain(domain string) string {
	d := strings.ToLower(strings.TrimSpace(domain))
	return strings.TrimSuffix(strings.TrimPrefix(d, "*."), ".")
}

func (p *browserFilterProxy) SetMeshDomain(domain string) {
	p.mu.Lock()
	p.meshDomain = normalizeMeshDomain(domain)
	p.mu.Unlock()
}

func (p *browserFilterProxy) getMeshDomain() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.meshDomain
}

func (p *browserFilterProxy) Addr() string {
	if p == nil || p.ln == nil {
		return ""
	}
	return p.ln.Addr().String()
}

func (p *browserFilterProxy) Close() error {
	if p == nil {
		return nil
	}
	if p.transport != nil {
		p.transport.CloseIdleConnections()
	}
	if p.server != nil {
		return p.server.Close()
	}
	if p.ln != nil {
		return p.ln.Close()
	}
	return nil
}

func (p *browserFilterProxy) resolveIPs(ctx context.Context, host string) []netip.Addr {
	if p.lookupIP != nil {
		addrs, err := p.lookupIP(ctx, host)
		if err != nil {
			return nil
		}
		return addrs
	}
	lCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupNetIP(lCtx, "ip", host)
	if err != nil {
		return nil
	}
	return addrs
}

func parseTargetHostPort(rawHost string, defaultPort int) (host string, port int, ok bool) {
	h := strings.TrimSpace(rawHost)
	if h == "" {
		return "", 0, false
	}
	if parsedHost, portStr, err := net.SplitHostPort(h); err == nil {
		p, pErr := strconv.Atoi(portStr)
		if pErr != nil || p <= 0 || p > 65535 {
			return "", 0, false
		}
		return strings.Trim(strings.ToLower(strings.TrimSuffix(parsedHost, ".")), "[]"), p, true
	}
	// Handle bare IPv6 literals or hostnames without an explicit port.
	clean := strings.Trim(strings.ToLower(strings.TrimSuffix(h, ".")), "[]")
	if clean == "" {
		return "", 0, false
	}
	return clean, defaultPort, true
}

func isMeshDomainHost(host, meshDomain string) bool {
	if meshDomain == "" {
		return false
	}
	return host == meshDomain || strings.HasSuffix(host, "."+meshDomain)
}

func isBlockedIPAddr(addr netip.Addr, port int) (string, bool) {
	u := addr.Unmap()
	if fleetMeshCIDR.Contains(u) {
		return fmt.Sprintf("agent browser blocked mesh address %s (%s)", u, fleetMeshCIDR), true
	}
	if u.IsLoopback() && blockedLoopbackPort[port] {
		return fmt.Sprintf("agent browser blocked lighthouse loopback port %s:%d", u, port), true
	}
	return "", false
}

func (p *browserFilterProxy) checkDestination(ctx context.Context, host string, port int) (string, bool) {
	meshDomain := p.getMeshDomain()
	if isMeshDomainHost(host, meshDomain) {
		return fmt.Sprintf("agent browser blocked mesh domain %s", host), true
	}
	if host == "localhost" && blockedLoopbackPort[port] {
		return fmt.Sprintf("agent browser blocked lighthouse loopback port localhost:%d", port), true
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return isBlockedIPAddr(addr, port)
	}
	if host == "localhost" {
		return "", false
	}
	for _, addr := range p.resolveIPs(ctx, host) {
		if reason, blocked := isBlockedIPAddr(addr, port); blocked {
			return fmt.Sprintf("%s (resolved from %s)", reason, host), true
		}
	}
	return "", false
}

func (p *browserFilterProxy) dialFilteredContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, ok := parseTargetHostPort(addr, 80)
	if !ok {
		return nil, fmt.Errorf("invalid destination address %q", addr)
	}
	if reason, blocked := p.checkDestination(ctx, host, port); blocked {
		return nil, &blockedProxyError{reason: reason}
	}
	return p.dialer.DialContext(ctx, network, net.JoinHostPort(host, strconv.Itoa(port)))
}

type blockedProxyError struct {
	reason string
}

func (e *blockedProxyError) Error() string { return e.reason }

func (p *browserFilterProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	p.handleHTTP(w, r)
}

func (p *browserFilterProxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	host, port, ok := parseTargetHostPort(r.Host, 443)
	if !ok {
		http.Error(w, "invalid CONNECT target", http.StatusBadRequest)
		return
	}
	if reason, blocked := p.checkDestination(r.Context(), host, port); blocked {
		http.Error(w, reason, http.StatusForbidden)
		return
	}
	upstream, err := p.dialFilteredContext(r.Context(), "tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		if bErr, ok := errors.AsType[*blockedProxyError](err); ok {
			http.Error(w, bErr.reason, http.StatusForbidden)
			return
		}
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer func() { _ = upstream.Close() }()

	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "proxy hijacking unsupported", http.StatusInternalServerError)
		return
	}
	clientConn, buf, err := hijacker.Hijack()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer func() { _ = clientConn.Close() }()

	if _, err := io.WriteString(clientConn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() {
		if buf != nil && buf.Reader.Buffered() > 0 {
			_, _ = io.CopyN(upstream, buf, int64(buf.Reader.Buffered()))
		}
		_, _ = io.Copy(upstream, clientConn)
		if tc, ok := upstream.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		done <- struct{}{}
	}()
	go func() {
		_, _ = io.Copy(clientConn, upstream)
		if tc, ok := clientConn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		done <- struct{}{}
	}()
	<-done
}

func (p *browserFilterProxy) handleHTTP(w http.ResponseWriter, r *http.Request) {
	defaultPort := 80
	if strings.EqualFold(r.URL.Scheme, "https") {
		defaultPort = 443
	}
	rawHost := r.URL.Host
	if rawHost == "" {
		rawHost = r.Host
	}
	host, port, ok := parseTargetHostPort(rawHost, defaultPort)
	if !ok {
		http.Error(w, "invalid target host", http.StatusBadRequest)
		return
	}
	if reason, blocked := p.checkDestination(r.Context(), host, port); blocked {
		http.Error(w, reason, http.StatusForbidden)
		return
	}

	outReq := r.Clone(r.Context())
	outReq.RequestURI = ""
	if outReq.URL.Scheme == "" {
		outReq.URL.Scheme = "http"
	}
	if outReq.URL.Host == "" {
		outReq.URL.Host = net.JoinHostPort(host, strconv.Itoa(port))
	}
	outReq.Header.Del("Proxy-Connection")
	outReq.Header.Del("Proxy-Authorization")

	resp, err := p.transport.RoundTrip(outReq)
	if err != nil {
		if bErr, ok := errors.AsType[*blockedProxyError](err); ok {
			http.Error(w, bErr.reason, http.StatusForbidden)
			return
		}
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer func() { _ = resp.Body.Close() }()

	copyProxyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func copyProxyHeaders(dst, src http.Header) {
	for k, vals := range src {
		if strings.EqualFold(k, "Proxy-Connection") || strings.EqualFold(k, "Connection") {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}
