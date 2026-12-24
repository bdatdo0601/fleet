package assistant

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

func safeMCPDialContext(allowedLoopbackPort string) func(context.Context, string, string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, fmt.Errorf("invalid target address %q", addr)
		}
		cleanHost := strings.Trim(strings.TrimSpace(host), "[]")
		ips, err := resolveHostIPs(ctx, cleanHost)
		if err != nil {
			return nil, err
		}
		for _, ip := range ips {
			uip := ip.Unmap()
			if uip.IsLoopback() {
				if allowedLoopbackPort != "" && port == allowedLoopbackPort && !isFleetControlPort(port) {
					continue
				}
				return nil, newErr(fmt.Sprintf("MCP egress to loopback %s:%s blocked", cleanHost, port), http.StatusForbidden)
			}
			if IsBlockedEgressAddr(uip) {
				return nil, newErr(fmt.Sprintf("MCP egress to %q (%s) blocked: private/internal/mesh IP", cleanHost, uip), http.StatusForbidden)
			}
		}
		return (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ips[0].Unmap().String(), port))
	}
}

func resolveHostIPs(ctx context.Context, cleanHost string) ([]netip.Addr, error) {
	if literal, parseErr := netip.ParseAddr(cleanHost); parseErr == nil {
		return []netip.Addr{literal}, nil
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", cleanHost)
	if err != nil {
		return nil, fmt.Errorf("dns lookup failed for %q: %w", cleanHost, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("no IP addresses resolved for %q", cleanHost)
	}
	return ips, nil
}

func safeMCPCheckRedirect(initialHost, initialScheme string) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if req.URL.Scheme != "https" && req.URL.Scheme != "http" {
			return newErr("MCP redirect to non-http/https scheme blocked", http.StatusForbidden)
		}
		if req.URL.Scheme != "https" && (initialScheme == "https" || (len(via) > 0 && via[len(via)-1].URL.Scheme == "https")) {
			return newErr("MCP redirect HTTPS to HTTP downgrade blocked", http.StatusForbidden)
		}
		if initialHost != "" && !strings.EqualFold(req.URL.Hostname(), initialHost) {
			return newErr(fmt.Sprintf("MCP cross-host redirect from %q to %q blocked", initialHost, req.URL.Hostname()), http.StatusForbidden)
		}
		return nil
	}
}

const defaultMCPHTTPCallTimeout = 10 * time.Minute

func newSafeMCPHTTPClient(srvURL string) *http.Client {
	parsed, _ := url.Parse(strings.TrimSpace(srvURL))
	var allowedLoopbackPort, initialHost, initialScheme string
	if parsed != nil {
		initialHost = parsed.Hostname()
		initialScheme = parsed.Scheme
		if isLoopbackURL(srvURL) && !isFleetControlTargetURL(parsed) {
			allowedLoopbackPort = urlEffectivePort(parsed)
		}
	}
	dialFn := safeMCPDialContext(allowedLoopbackPort)
	var tr *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = base.Clone()
		tr.DialContext = dialFn
		tr.TLSHandshakeTimeout = 10 * time.Second
	} else {
		tr = &http.Transport{
			DialContext:         dialFn,
			TLSHandshakeTimeout: 10 * time.Second,
		}
	}
	// Rely on per-request context deadlines instead of a fixed 30s http.Client.Timeout so
	// long-running MCP tools (e.g. fleet-desktop desktop_run_task) are not aborted prematurely.
	return &http.Client{
		Transport:     tr,
		CheckRedirect: safeMCPCheckRedirect(initialHost, initialScheme),
	}
}

func (m *MCPManager) httpClientForServerLocked(srvURL string) *http.Client {
	if m.customHTTPClient && m.httpClient != nil {
		return m.httpClient
	}
	return newSafeMCPHTTPClient(srvURL)
}

func (c *mcpClientConn) resolveHTTPHeadersLocked(ctx context.Context, opReader OPReaderFunc, forceRefresh bool) (http.Header, []string, error) {
	hdr := make(http.Header)
	var secrets []string
	for k, v := range c.cfg.Headers {
		hdr.Set(k, v)
	}
	for k, ref := range c.cfg.HeaderRefs {
		val, err := opReader(ctx, ref)
		if err != nil {
			return nil, nil, fmt.Errorf("resolve header %s for MCP %s: %w", k, c.cfg.Name, err)
		}
		hdr.Set(k, val)
		secrets = append(secrets, val)
	}
	if c.cfg.OAuth != nil && c.cfg.OAuth.Enabled && c.oauth != nil {
		tok, oauthSecrets, err := c.oauth.GetAccessToken(ctx, c.cfg, opReader, forceRefresh)
		secrets = append(secrets, oauthSecrets...)
		if err != nil {
			return nil, secrets, errors.New(scrubAllSecrets(err.Error(), secrets))
		}
		if tok != "" {
			hdr.Set("Authorization", "Bearer "+tok)
			secrets = append(secrets, tok)
		}
	}
	return hdr, secrets, nil
}

func scrubAllSecrets(text string, secrets []string) string {
	out := text
	for _, s := range secrets {
		out = scrubSecret(out, s)
		if _, tok, ok := strings.Cut(strings.TrimSpace(s), " "); ok && len(strings.TrimSpace(tok)) >= 8 {
			out = scrubSecret(out, strings.TrimSpace(tok))
		}
	}
	return out
}

func (c *mcpClientConn) doHTTPPostOnce(ctx context.Context, opReader OPReaderFunc, httpCli *http.Client, protoVer string, stateless bool, raw []byte, extraHeaders map[string]string, forceRefresh bool) (int, http.Header, []byte, []string, error) {
	hdrs, secrets, err := c.resolveHTTPHeadersLocked(ctx, opReader, forceRefresh)
	if err != nil {
		return 0, nil, nil, secrets, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL, bytes.NewReader(raw))
	if err != nil {
		return 0, nil, nil, secrets, errors.New(scrubAllSecrets(err.Error(), secrets))
	}
	for k, vals := range hdrs {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", protoVer)
	if stateless {
		for k, v := range extraHeaders {
			req.Header.Set(k, v)
		}
	}
	if sid := c.getSessionID(); sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}
	req.Header.Del("X-Fleet-Caller-Name")
	req.Header.Del("X-Fleet-Caller-Group")
	req.Header.Del("X-Fleet-Caller-Kind")
	req.Header.Del("X-Fleet-Caller-Profile")
	req.Header.Del("X-Fleet-Caller-Tags")
	if isLoopbackURL(c.cfg.URL) {
		if caller, ok := FleetCallerFromContext(ctx); ok {
			if caller.Name != "" {
				req.Header.Set("X-Fleet-Caller-Name", caller.Name)
			}
			if caller.Group != "" {
				req.Header.Set("X-Fleet-Caller-Group", caller.Group)
			}
			if caller.Kind != "" {
				req.Header.Set("X-Fleet-Caller-Kind", caller.Kind)
			}
			if caller.Profile != "" {
				req.Header.Set("X-Fleet-Caller-Profile", caller.Profile)
			}
			if len(caller.Tags) > 0 {
				req.Header.Set("X-Fleet-Caller-Tags", strings.Join(caller.Tags, ","))
			}
		}
	}
	resp, err := httpCli.Do(req)
	if err != nil {
		return 0, nil, nil, secrets, errors.New(scrubAllSecrets(err.Error(), secrets))
	}
	defer func() { _ = resp.Body.Close() }()
	if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
		c.setSessionID(sid)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, mcpMaxHTTPResponseBytes+1))
	if err != nil {
		return 0, nil, nil, secrets, errors.New(scrubAllSecrets(err.Error(), secrets))
	}
	return resp.StatusCode, resp.Header.Clone(), body, secrets, nil
}

func (c *mcpClientConn) httpPostLocked(ctx context.Context, opReader OPReaderFunc, payload any, wantID int64, extraHeaders map[string]string) (json.RawMessage, error) {
	return c.httpPost(ctx, opReader, c.httpClient, c.effectiveProtocolVersion(), c.useStatelessMeta(), payload, wantID, extraHeaders)
}

func (c *mcpClientConn) httpPost(ctx context.Context, opReader OPReaderFunc, httpCli *http.Client, protoVer string, stateless bool, payload any, wantID int64, extraHeaders map[string]string) (json.RawMessage, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultMCPHTTPCallTimeout)
		defer cancel()
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	status, respHdr, body, secrets, err := c.doHTTPPostOnce(ctx, opReader, httpCli, protoVer, stateless, raw, extraHeaders, false)
	if err != nil {
		return nil, err
	}
	if status == http.StatusUnauthorized && c.cfg.OAuth != nil && c.cfg.OAuth.Enabled && c.oauth != nil {
		c.setSessionID("")
		status, respHdr, body, secrets, err = c.doHTTPPostOnce(ctx, opReader, httpCli, protoVer, stateless, raw, extraHeaders, true)
		if err != nil {
			return nil, err
		}
	}
	if len(body) > mcpMaxHTTPResponseBytes {
		return nil, fmt.Errorf("MCP HTTP response exceeded %d byte limit", mcpMaxHTTPResponseBytes)
	}
	if status >= 400 {
		var rpcErrEnv struct {
			Error *struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(body, &rpcErrEnv)
		rpcCode := 0
		if rpcErrEnv.Error != nil {
			rpcCode = rpcErrEnv.Error.Code
		}
		return nil, &mcpHTTPStatusError{
			Status:  status,
			RPCCode: rpcCode,
			Message: scrubAllSecrets(fmt.Sprintf("MCP HTTP %d: %s", status, strings.TrimSpace(string(body))), secrets),
		}
	}
	if wantID == 0 {
		return nil, nil
	}
	ct := strings.ToLower(respHdr.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		res, sErr := extractSSEJSONRPC(body, wantID)
		if sErr != nil {
			return nil, errors.New(scrubAllSecrets(sErr.Error(), secrets))
		}
		return res, nil
	}
	return body, nil
}

func (c *mcpClientConn) httpCallLocked(ctx context.Context, opReader OPReaderFunc, method string, reqBody any, id int64, extraHeaders map[string]string) (json.RawMessage, error) {
	return c.httpCall(ctx, opReader, c.httpClient, c.effectiveProtocolVersion(), c.useStatelessMeta(), method, reqBody, id, extraHeaders)
}

func (c *mcpClientConn) httpCall(ctx context.Context, opReader OPReaderFunc, httpCli *http.Client, protoVer string, stateless bool, method string, reqBody any, id int64, extraHeaders map[string]string) (json.RawMessage, error) {
	var hdrs map[string]string
	if stateless {
		hdrs = make(map[string]string, len(extraHeaders)+1)
		maps.Copy(hdrs, extraHeaders)
		hdrs["Mcp-Method"] = method
	}
	body, err := c.httpPost(ctx, opReader, httpCli, protoVer, stateless, reqBody, id, hdrs)
	if err != nil {
		return nil, err
	}
	res, matched, rErr := parseJSONRPCResponse(body, id, method)
	if rErr != nil {
		return nil, rErr
	}
	if !matched {
		return nil, fmt.Errorf("MCP %s: missing matching JSON-RPC response id %d", method, id)
	}
	return res, nil
}

func extractSSEJSONRPC(body []byte, wantID int64) ([]byte, error) {
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(make([]byte, 0, 64*1024), max(2*1024*1024, mcpMaxHTTPResponseBytes))
	var dataLines []string
	checkBlock := func() ([]byte, bool) {
		if len(dataLines) == 0 {
			return nil, false
		}
		joined := strings.TrimSpace(strings.Join(dataLines, "\n"))
		dataLines = nil
		if joined == "" || joined == "[DONE]" {
			return nil, false
		}
		var probe struct {
			ID *int64 `json:"id"`
		}
		if json.Unmarshal([]byte(joined), &probe) == nil && probe.ID != nil && *probe.ID == wantID {
			return []byte(joined), true
		}
		return nil, false
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			if matched, ok := checkBlock(); ok {
				return matched, nil
			}
			continue
		}
		if rest, ok := strings.CutPrefix(line, "data:"); ok {
			dataLines = append(dataLines, strings.TrimSpace(rest))
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read MCP SSE stream: %w", err)
	}
	if matched, ok := checkBlock(); ok {
		return matched, nil
	}
	return nil, fmt.Errorf("no matching JSON-RPC response in SSE stream")
}

func parseJSONRPCResponse(raw []byte, id int64, method string) (json.RawMessage, bool, error) {
	var resp struct {
		ID     *int64          `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, false, err
	}
	if resp.ID == nil || *resp.ID != id {
		return nil, false, nil
	}
	if resp.Error != nil {
		return nil, true, &mcpJSONRPCError{
			Method:  method,
			Code:    resp.Error.Code,
			Message: resp.Error.Message,
		}
	}
	return resp.Result, true, nil
}
