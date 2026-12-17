package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
)

func isGoogleMCPOAuth(srv MCPServerConfig) bool {
	if srv.OAuth != nil && srv.OAuth.Provider == "google" {
		return true
	}
	return isGoogleAPIHost(srv.URL)
}

func isLoopbackHost(host string) bool {
	clean := strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	if clean == "localhost" || strings.HasSuffix(clean, ".localhost") {
		return true
	}
	if ip, err := netip.ParseAddr(clean); err == nil {
		return ip.Unmap().IsLoopback()
	}
	return false
}

func isLoopbackURL(rawURL string) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return false
	}
	return isLoopbackHost(u.Hostname())
}

func (m *MCPOAuthManager) resolveOAuthHostIPs(ctx context.Context, host string) ([]netip.Addr, error) {
	if m.lookupIP != nil {
		return m.lookupIP(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

func oauthURLPort(rawURL string) string {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	if p := strings.TrimSpace(u.Port()); p != "" {
		return p
	}
	switch strings.ToLower(strings.TrimSpace(u.Scheme)) {
	case "https":
		return "443"
	case "http":
		return "80"
	default:
		return ""
	}
}

func allowedOAuthLoopbackPorts(srv MCPServerConfig) []string {
	var ports []string
	addPort := func(raw string) {
		if p := oauthURLPort(raw); p != "" && isLoopbackURL(raw) && !slices.Contains(ports, p) {
			ports = append(ports, p)
		}
	}
	addPort(srv.URL)
	if srv.OAuth != nil {
		addPort(srv.OAuth.AuthURL)
		addPort(srv.OAuth.TokenURL)
	}
	return ports
}

func (m *MCPOAuthManager) checkOAuthIP(ip netip.Addr, rawURL string, allowLoopback bool, portAllowed func() bool) error {
	if allowLoopback && ip.Unmap().IsLoopback() {
		if !portAllowed() {
			return fmt.Errorf("OAuth URL %q loopback port %s blocked (not pinned to MCP server port)", rawURL, oauthURLPort(rawURL))
		}
		return nil
	}
	if IsBlockedEgressAddr(ip) {
		return fmt.Errorf("OAuth URL %q (%s) blocked: private/internal/mesh IP", rawURL, ip)
	}
	return nil
}

func (m *MCPOAuthManager) validateOAuthURL(ctx context.Context, rawURL string, allowLoopback bool, allowedPorts ...string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u.Hostname() == "" {
		return fmt.Errorf("invalid OAuth URL %q", rawURL)
	}
	scheme := strings.ToLower(u.Scheme)
	cleanHost := strings.Trim(strings.TrimSpace(u.Hostname()), "[]")
	if scheme != "https" && (scheme != "http" || !allowLoopback || !isLoopbackHost(cleanHost)) {
		return fmt.Errorf("OAuth URL %q must use https://", rawURL)
	}
	portAllowed := func() bool {
		if m.allowLoopback {
			return true
		}
		p := oauthURLPort(rawURL)
		return p != "" && slices.Contains(allowedPorts, p)
	}
	if ip, parseErr := netip.ParseAddr(cleanHost); parseErr == nil {
		return m.checkOAuthIP(ip, rawURL, allowLoopback, portAllowed)
	}
	if isLoopbackHost(cleanHost) {
		if !allowLoopback {
			return fmt.Errorf("OAuth URL %q blocked: loopback host not allowed", rawURL)
		}
		if !portAllowed() {
			return fmt.Errorf("OAuth URL %q loopback port %s blocked (not pinned to MCP server port)", rawURL, oauthURLPort(rawURL))
		}
		return nil
	}
	ips, lookupErr := m.resolveOAuthHostIPs(ctx, cleanHost)
	if lookupErr != nil || len(ips) == 0 {
		if lookupErr != nil {
			return fmt.Errorf("OAuth DNS lookup failed for %q: %w", cleanHost, lookupErr)
		}
		return fmt.Errorf("OAuth DNS lookup returned no IPs for %q", cleanHost)
	}
	for _, ip := range ips {
		if err := m.checkOAuthIP(ip, rawURL, allowLoopback, portAllowed); err != nil {
			return err
		}
	}
	return nil
}

func (m *MCPOAuthManager) dialOAuthTCP(allowLoopback bool, allowedPorts ...string) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("invalid OAuth address %q", addr)
		}
		cleanHost := strings.Trim(strings.TrimSpace(host), "[]")
		var ips []netip.Addr
		if literal, parseErr := netip.ParseAddr(cleanHost); parseErr == nil {
			ips = []netip.Addr{literal}
		} else {
			ips, err = m.resolveOAuthHostIPs(ctx, cleanHost)
			if err != nil {
				return nil, fmt.Errorf("OAuth DNS lookup failed for %q: %w", cleanHost, err)
			}
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("no IP addresses resolved for %q", cleanHost)
		}
		for _, ip := range ips {
			if allowLoopback && ip.Unmap().IsLoopback() {
				if !m.allowLoopback && !slices.Contains(allowedPorts, port) {
					return nil, fmt.Errorf("OAuth loopback dial to %s blocked (not pinned to MCP server port)", addr)
				}
				continue
			}
			if IsBlockedEgressAddr(ip) {
				return nil, fmt.Errorf("OAuth egress to %q (%s) blocked: private/internal/mesh IP", cleanHost, ip)
			}
		}
		dialer := &net.Dialer{Timeout: 15 * time.Second}
		return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].Unmap().String(), port))
	}
}

func (m *MCPOAuthManager) oauthHTTPClient(allowLoopback bool, allowedPorts ...string) *http.Client {
	base := m.client()
	cli := *base
	if cli.Transport == nil {
		cli.Transport = &http.Transport{
			DialContext:           m.dialOAuthTCP(allowLoopback, allowedPorts...),
			ForceAttemptHTTP2:     true,
			ResponseHeaderTimeout: 15 * time.Second,
			IdleConnTimeout:       15 * time.Second,
		}
	}
	prevRedirect := cli.CheckRedirect
	cli.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if err := m.validateOAuthURL(req.Context(), req.URL.String(), allowLoopback, allowedPorts...); err != nil {
			return err
		}
		if prevRedirect != nil {
			return prevRedirect(req, via)
		}
		return nil
	}
	return &cli
}

func (m *MCPOAuthManager) oauthTokenHTTPClient(allowLoopback bool, allowedPorts ...string) *http.Client {
	cli := m.oauthHTTPClient(allowLoopback, allowedPorts...)
	cli.CheckRedirect = func(*http.Request, []*http.Request) error {
		return errors.New("OAuth token endpoint redirects are not allowed")
	}
	return cli
}

func (m *MCPOAuthManager) fetchJSON(ctx context.Context, targetURL string, allowLoopback bool, dst any, allowedPorts ...string) error {
	if err := m.validateOAuthURL(ctx, targetURL, allowLoopback, allowedPorts...); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := m.oauthTokenHTTPClient(allowLoopback, allowedPorts...).Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, targetURL)
	}
	return json.Unmarshal(body, dst)
}

func (m *MCPOAuthManager) discoverEndpoints(ctx context.Context, serverURL string) (authURL, tokenURL string, err error) {
	u, err := url.Parse(strings.TrimSpace(serverURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", "", fmt.Errorf("invalid MCP server URL %q for OAuth discovery", serverURL)
	}
	allowLoopback := m.allowLoopback || isLoopbackURL(serverURL)
	var allowedPorts []string
	if isLoopbackURL(serverURL) {
		if p := oauthURLPort(serverURL); p != "" {
			allowedPorts = []string{p}
		}
	}
	origin := u.Scheme + "://" + u.Host
	authServerBase := origin

	var prm struct {
		AuthorizationServers []string `json:"authorization_servers"`
	}
	if m.fetchJSON(ctx, origin+"/.well-known/oauth-protected-resource", allowLoopback, &prm, allowedPorts...) == nil && len(prm.AuthorizationServers) > 0 {
		if cand := strings.TrimRight(strings.TrimSpace(prm.AuthorizationServers[0]), "/"); cand != "" {
			if vErr := m.validateOAuthURL(ctx, cand, allowLoopback, allowedPorts...); vErr != nil {
				return "", "", fmt.Errorf("OAuth discovery rejected authorization_server %q: %w", cand, vErr)
			}
			authServerBase = cand
		}
	}

	var meta struct {
		AuthorizationEndpoint string `json:"authorization_endpoint"`
		TokenEndpoint         string `json:"token_endpoint"`
	}
	metaURL := authServerBase + "/.well-known/oauth-authorization-server"
	if dErr := m.fetchJSON(ctx, metaURL, allowLoopback, &meta, allowedPorts...); dErr != nil {
		return "", "", fmt.Errorf("OAuth discovery failed at %s: %w", metaURL, dErr)
	}
	authURL = strings.TrimSpace(meta.AuthorizationEndpoint)
	tokenURL = strings.TrimSpace(meta.TokenEndpoint)
	if authURL == "" || tokenURL == "" {
		return "", "", fmt.Errorf("OAuth metadata at %s missing authorization_endpoint or token_endpoint", metaURL)
	}
	if err := m.validateOAuthURL(ctx, authURL, allowLoopback, allowedPorts...); err != nil {
		return "", "", fmt.Errorf("OAuth discovery rejected authorization_endpoint %q: %w", authURL, err)
	}
	if err := m.validateOAuthURL(ctx, tokenURL, allowLoopback, allowedPorts...); err != nil {
		return "", "", fmt.Errorf("OAuth discovery rejected token_endpoint %q: %w", tokenURL, err)
	}
	return authURL, tokenURL, nil
}

func (m *MCPOAuthManager) resolveEndpoints(ctx context.Context, srv MCPServerConfig) (authURL, tokenURL string, err error) {
	if srv.OAuth == nil {
		return "", "", errors.New("oauth config is nil")
	}
	allowLoopback := m.allowLoopback || isLoopbackURL(srv.URL)
	allowedPorts := allowedOAuthLoopbackPorts(srv)
	authURL = strings.TrimSpace(srv.OAuth.AuthURL)
	tokenURL = strings.TrimSpace(srv.OAuth.TokenURL)
	if authURL != "" && tokenURL != "" {
		if err := m.validateOAuthURL(ctx, authURL, allowLoopback, allowedPorts...); err != nil {
			return "", "", err
		}
		if err := m.validateOAuthURL(ctx, tokenURL, allowLoopback, allowedPorts...); err != nil {
			return "", "", err
		}
		return authURL, tokenURL, nil
	}
	if isGoogleMCPOAuth(srv) {
		resolvedAuth := cmp.Or(authURL, GoogleOAuthAuthURL)
		resolvedTok := cmp.Or(tokenURL, GoogleOAuthTokenURL)
		if err := m.validateOAuthURL(ctx, resolvedAuth, allowLoopback, allowedPorts...); err != nil {
			return "", "", err
		}
		if err := m.validateOAuthURL(ctx, resolvedTok, allowLoopback, allowedPorts...); err != nil {
			return "", "", err
		}
		return resolvedAuth, resolvedTok, nil
	}
	dAuth, dTok, dErr := m.discoverEndpoints(ctx, srv.URL)
	if dErr != nil {
		return "", "", dErr
	}
	resolvedAuth := cmp.Or(authURL, dAuth)
	resolvedTok := cmp.Or(tokenURL, dTok)
	if err := m.validateOAuthURL(ctx, resolvedAuth, allowLoopback, allowedPorts...); err != nil {
		return "", "", err
	}
	if err := m.validateOAuthURL(ctx, resolvedTok, allowLoopback, allowedPorts...); err != nil {
		return "", "", err
	}
	return resolvedAuth, resolvedTok, nil
}

func (m *MCPOAuthManager) resolveClientCreds(ctx context.Context, srv MCPServerConfig, opReader OPReaderFunc) (clientID, clientSecret string, secrets []string, err error) {
	if srv.OAuth == nil {
		return "", "", nil, errors.New("oauth config is nil")
	}
	if opReader == nil {
		opReader = defaultOPReader
	}
	clientID = strings.TrimSpace(srv.OAuth.ClientID)
	if ref := strings.TrimSpace(srv.OAuth.ClientIDOPRef); ref != "" {
		val, rErr := opReader(ctx, ref)
		if rErr != nil {
			return "", "", nil, fmt.Errorf("resolve oauth.client_id_op_ref for MCP %s: %w", srv.Name, rErr)
		}
		clientID = strings.TrimSpace(val)
	}
	if clientID == "" {
		return "", "", nil, fmt.Errorf("MCP %q oauth client_id is empty", srv.Name)
	}
	clientSecret = strings.TrimSpace(srv.OAuth.ClientSecret)
	if ref := strings.TrimSpace(srv.OAuth.ClientSecretOPRef); ref != "" {
		val, rErr := opReader(ctx, ref)
		if rErr != nil {
			return "", "", nil, fmt.Errorf("resolve oauth.client_secret_op_ref for MCP %s: %w", srv.Name, rErr)
		}
		clientSecret = strings.TrimSpace(val)
	}
	if clientSecret != "" {
		secrets = append(secrets, clientSecret)
	}
	return clientID, clientSecret, secrets, nil
}
