package assistant

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	mcpMaxHTTPResponseBytes    = 4 * 1024 * 1024
	mcpMaxStdioLineBytes       = 4 * 1024 * 1024
	mcpAppMaxHTMLBytes         = 512 * 1024
	mcpProtocolVersion         = "2026-07-28"
	mcpLegacyProtocolVersion   = "2024-11-05"
	MCPElicitationApprovalTool = "mcp_elicitation"
	maxMCPElicitationAutoRound = 3
)

// FleetCaller identifies the verified mesh caller or local assistant invoking a loopback plugin MCP server.
type FleetCaller struct {
	Name    string
	Group   string
	Kind    string
	Profile string
	Tags    []string
}

type fleetCallerContextKey struct{}

// WithFleetCaller attaches verified caller identity metadata to ctx for loopback plugin MCP requests.
func WithFleetCaller(ctx context.Context, caller FleetCaller) context.Context {
	return context.WithValue(ctx, fleetCallerContextKey{}, caller)
}

// FleetCallerFromContext extracts verified caller identity metadata attached via WithFleetCaller.
func FleetCallerFromContext(ctx context.Context) (FleetCaller, bool) {
	if ctx == nil {
		return FleetCaller{}, false
	}
	c, ok := ctx.Value(fleetCallerContextKey{}).(FleetCaller)
	if !ok || (c.Name == "" && c.Group == "" && c.Kind == "" && c.Profile == "" && len(c.Tags) == 0) {
		return FleetCaller{}, false
	}
	return c, true
}

type mcpJSONRPCError struct {
	Method  string
	Code    int
	Message string
}

func (e *mcpJSONRPCError) Error() string {
	return fmt.Sprintf("MCP %s: %s", e.Method, e.Message)
}

type mcpHTTPStatusError struct {
	Status  int
	RPCCode int
	Message string
}

func (e *mcpHTTPStatusError) Error() string {
	return e.Message
}

func isMCPMethodUnsupportedError(err error) bool {
	if rpcErr, ok := errors.AsType[*mcpJSONRPCError](err); ok {
		if rpcErr.Code == -32601 {
			return true
		}
		msg := strings.ToLower(rpcErr.Message)
		return strings.Contains(msg, "method not supported") ||
			strings.Contains(msg, "method not found") ||
			strings.Contains(msg, "unknown method") ||
			strings.Contains(msg, "unsupported method") ||
			strings.Contains(msg, "not implemented")
	}
	return false
}

func isMCPProtocolVersionError(err error) bool {
	if rpcErr, ok := errors.AsType[*mcpJSONRPCError](err); ok && rpcErr.Code == -32022 {
		return true
	}
	if httpErr, ok := errors.AsType[*mcpHTTPStatusError](err); ok && httpErr.RPCCode == -32022 {
		return true
	}
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "protocol version") ||
		strings.Contains(msg, "protocolversion") ||
		strings.Contains(msg, "mcp-protocol-version") ||
		strings.Contains(msg, "unsupported version")
}

func isIgnorableInitializedNotifyError(err error) bool {
	if isMCPMethodUnsupportedError(err) {
		return true
	}
	if httpErr, ok := errors.AsType[*mcpHTTPStatusError](err); ok {
		switch httpErr.Status {
		case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
			return true
		}
	}
	return false
}

func shouldFallbackFromDiscover(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	if httpErr, ok := errors.AsType[*mcpHTTPStatusError](err); ok {
		switch httpErr.Status {
		case http.StatusBadRequest:
			return httpErr.RPCCode != -32020
		case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusUnprocessableEntity, http.StatusNotImplemented:
			return true
		default:
			return false
		}
	}
	if _, ok := errors.AsType[*mcpJSONRPCError](err); ok {
		return true
	}
	if _, ok := errors.AsType[*json.SyntaxError](err); ok {
		return true
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	msg := err.Error()
	return strings.Contains(msg, "missing matching JSON-RPC response") ||
		strings.Contains(msg, "no matching JSON-RPC response in SSE")
}

func mcpClientInfo() map[string]string {
	return map[string]string{"name": "Fleet Assistant", "version": "1.0.0"}
}

func mcpClientCapabilities() map[string]any {
	return map[string]any{"elicitation": map[string]any{"form": map[string]any{}}}
}

func mcpStatelessMeta() map[string]any {
	return map[string]any{
		"io.modelcontextprotocol/protocolVersion":    mcpProtocolVersion,
		"io.modelcontextprotocol/clientInfo":         mcpClientInfo(),
		"io.modelcontextprotocol/clientCapabilities": mcpClientCapabilities(),
	}
}

// ExternalTool describes one discovered tool from a configured stdio or HTTP MCP server.
type ExternalTool struct {
	FullName        string
	ServerName      string
	RemoteName      string
	Description     string
	InputSchema     map[string]any
	RequireApproval bool
	ReadOnly        bool
	Destructive     bool
	UIResourceURI   string
}

// MCPResourceContent represents one text resource read from an MCP server via resources/read.
type MCPResourceContent struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType,omitempty"`
	Text     string `json:"text"`
}

func mcpToolRequiresApproval(cfg MCPServerConfig, remoteName string, readOnlyHint *bool) bool {
	if slices.Contains(cfg.RequireApprovalTools, remoteName) {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(cfg.ApprovalPolicy)) {
	case MCPApprovalPolicyAll:
		return true
	case MCPApprovalPolicyWritesOnly:
		return readOnlyHint == nil || !*readOnlyHint
	case MCPApprovalPolicyNone:
		return false
	default:
		return slices.Contains(cfg.RequireApprovalTools, "*")
	}
}

// MCPServerStatus summarizes one configured MCP server and its discovered tools.
type MCPServerStatus struct {
	Name            string   `json:"name"`
	Transport       string   `json:"transport"`
	LoadMode        string   `json:"load_mode,omitempty"`
	Enabled         bool     `json:"enabled"`
	Connected       bool     `json:"connected,omitempty"`
	Dormant         bool     `json:"dormant,omitempty"`
	Status          string   `json:"status,omitempty"`
	ToolCount       int      `json:"tool_count"`
	Tools           []string `json:"tools,omitempty"`
	Error           string   `json:"error,omitempty"`
	OAuthEnabled    bool     `json:"oauth_enabled,omitempty"`
	OAuthAuthorized bool     `json:"oauth_authorized,omitempty"`
	OAuthExpiresAt  string   `json:"oauth_expires_at,omitempty"`
	OAuthScope      string   `json:"oauth_scope,omitempty"`
}

// MCPRestartResult summarizes restarting one configured MCP server and re-discovering its tools.
type MCPRestartResult struct {
	Name              string   `json:"name"`
	Transport         string   `json:"transport,omitempty"`
	LoadMode          string   `json:"load_mode,omitempty"`
	Status            string   `json:"status"`
	WasConnected      bool     `json:"was_connected"`
	PreviousToolCount int      `json:"previous_tool_count"`
	ToolCount         int      `json:"tool_count"`
	Tools             []string `json:"tools,omitempty"`
	AddedTools        []string `json:"added_tools,omitempty"`
	RemovedTools      []string `json:"removed_tools,omitempty"`
	ActiveInTopic     bool     `json:"active_in_topic,omitempty"`
	Error             string   `json:"error,omitempty"`
	NextStep          string   `json:"next_step,omitempty"`
}

type mcpClientConn struct {
	cfg             MCPServerConfig
	cmd             *exec.Cmd
	stdin           io.WriteCloser
	stdout          io.ReadCloser
	reader          *bufio.Reader
	httpClient      *http.Client
	oauth           *MCPOAuthManager
	sessionMu       sync.RWMutex
	sessionID       string
	protocolVersion string
	mu              sync.Mutex
	nextID          atomic.Int64
	tools           []ExternalTool
	started         bool
}

func (c *mcpClientConn) getSessionID() string {
	c.sessionMu.RLock()
	defer c.sessionMu.RUnlock()
	return c.sessionID
}

func (c *mcpClientConn) setSessionID(sid string) {
	c.sessionMu.Lock()
	c.sessionID = sid
	c.sessionMu.Unlock()
}

func (c *mcpClientConn) effectiveProtocolVersion() string {
	return cmp.Or(c.protocolVersion, mcpProtocolVersion)
}

func (c *mcpClientConn) useStatelessMeta() bool {
	return c.cfg.Transport == "http" && c.effectiveProtocolVersion() == mcpProtocolVersion
}

// MCPManager lazily spawns/connects and calls configured stdio or HTTP/SSE MCP servers.
type MCPManager struct {
	mu               sync.Mutex
	conns            map[string]*mcpClientConn
	configs          map[string]MCPServerConfig
	reader           OPReaderFunc
	httpClient       *http.Client
	customHTTPClient bool
	oauth            *MCPOAuthManager
}

// NewMCPManager creates an MCPManager configured from cfg.MCPServers.
func NewMCPManager(servers []MCPServerConfig, reader OPReaderFunc) *MCPManager {
	httpCli := &http.Client{Timeout: 30 * time.Second}
	m := &MCPManager{
		conns:      make(map[string]*mcpClientConn),
		configs:    make(map[string]MCPServerConfig),
		reader:     reader,
		httpClient: httpCli,
		oauth:      NewMCPOAuthManager(nil, httpCli),
	}
	m.Reload(servers)
	return m
}

// SetOAuthStore attaches persistent token storage for OAuth-enabled HTTP MCP servers.
func (m *MCPManager) SetOAuthStore(store MCPOAuthTokenStore) {
	if m.oauth != nil {
		m.oauth.SetStore(store)
	}
}

// SetOPReader updates the 1Password secret reader used when resolving MCP env_refs and header_refs.
func (m *MCPManager) SetOPReader(fn OPReaderFunc) {
	m.mu.Lock()
	m.reader = fn
	m.mu.Unlock()
}

// OAuth returns the underlying MCPOAuthManager.
func (m *MCPManager) OAuth() *MCPOAuthManager {
	return m.oauth
}

// IsConnected reports whether the named MCP server currently has an active started connection.
func (m *MCPManager) IsConnected(name string) bool {
	clean := strings.ToLower(strings.TrimSpace(name))
	m.mu.Lock()
	conn := m.conns[clean]
	m.mu.Unlock()
	return conn != nil && conn.isStarted()
}

// ResetServer closes and evicts any cached connection for name so the next call re-initializes cleanly.
func (m *MCPManager) ResetServer(name string) {
	clean := strings.ToLower(strings.TrimSpace(name))
	m.mu.Lock()
	conn, ok := m.conns[clean]
	if ok {
		delete(m.conns, clean)
	}
	m.mu.Unlock()
	if ok && conn != nil {
		conn.close()
	}
}

// RestartServer closes any active connection for name, starts a fresh connection/session, and re-discovers tools.
func (m *MCPManager) RestartServer(ctx context.Context, name string) (MCPRestartResult, error) {
	clean := strings.ToLower(strings.TrimSpace(name))
	m.mu.Lock()
	cfg, ok := m.configs[clean]
	if !ok {
		m.mu.Unlock()
		return MCPRestartResult{}, fmt.Errorf("MCP server %q not enabled", clean)
	}
	oldConn := m.conns[clean]
	reader := m.reader
	newConn := &mcpClientConn{cfg: cfg, httpClient: m.httpClientForServerLocked(cfg.URL), oauth: m.oauth}
	// Acquire newConn.mu before publishing in m.conns (lock order: m.mu -> conn.mu).
	newConn.mu.Lock()
	m.conns[clean] = newConn
	m.mu.Unlock()

	var wasConnected bool
	var prevNames []string
	if oldConn != nil {
		oldConn.mu.Lock()
		wasConnected = oldConn.started
		if len(oldConn.tools) > 0 {
			prevNames = make([]string, 0, len(oldConn.tools))
			for _, t := range oldConn.tools {
				prevNames = append(prevNames, t.RemoteName)
			}
		}
		oldConn.resetStdioLocked()
		oldConn.mu.Unlock()
	}

	if err := newConn.ensureStartedLocked(ctx, reader); err != nil {
		newConn.mu.Unlock()
		m.mu.Lock()
		if m.conns[clean] == newConn {
			delete(m.conns, clean)
		}
		m.mu.Unlock()
		return MCPRestartResult{
			Name:              clean,
			Transport:         cfg.Transport,
			LoadMode:          NormalizeMCPLoadMode(cfg.LoadMode),
			Status:            "error",
			WasConnected:      wasConnected,
			PreviousToolCount: len(prevNames),
			Error:             err.Error(),
		}, err
	}

	nextTools := append([]ExternalTool(nil), newConn.tools...)
	newConn.mu.Unlock()

	nextNames := make([]string, 0, len(nextTools))
	for _, t := range nextTools {
		nextNames = append(nextNames, t.RemoteName)
	}
	var added, removed []string
	if wasConnected {
		added, removed = diffStringSets(prevNames, nextNames)
	}
	return MCPRestartResult{
		Name:              clean,
		Transport:         cfg.Transport,
		LoadMode:          NormalizeMCPLoadMode(cfg.LoadMode),
		Status:            "restarted",
		WasConnected:      wasConnected,
		PreviousToolCount: len(prevNames),
		ToolCount:         len(nextNames),
		Tools:             nextNames,
		AddedTools:        added,
		RemovedTools:      removed,
	}, nil
}

func diffStringSets(prev, next []string) (added, removed []string) {
	prevSet := make(map[string]bool, len(prev))
	for _, s := range prev {
		prevSet[s] = true
	}
	nextSet := make(map[string]bool, len(next))
	for _, s := range next {
		nextSet[s] = true
	}
	for s := range nextSet {
		if !prevSet[s] {
			added = append(added, s)
		}
	}
	for s := range prevSet {
		if !nextSet[s] {
			removed = append(removed, s)
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	return added, removed
}

func mcpConfigEqual(a, b MCPServerConfig) bool {
	ab, _ := json.Marshal(NormalizeMCPServerConfig(a))
	bb, _ := json.Marshal(NormalizeMCPServerConfig(b))
	return bytes.Equal(ab, bb)
}

// Reload updates configured servers and closes any disabled, removed, or modified connections.
func (m *MCPManager) Reload(servers []MCPServerConfig) {
	next := make(map[string]MCPServerConfig, len(servers))
	for _, raw := range servers {
		srv := NormalizeMCPServerConfig(raw)
		if srv.Name == "" || !srv.Enabled {
			continue
		}
		next[srv.Name] = srv
	}
	var toClose []*mcpClientConn
	m.mu.Lock()
	for name, conn := range m.conns {
		cfg, keep := next[name]
		if !keep || !mcpConfigEqual(conn.cfg, cfg) {
			toClose = append(toClose, conn)
			delete(m.conns, name)
		}
	}
	m.configs = next
	m.mu.Unlock()
	for _, conn := range toClose {
		conn.close()
	}
}

// Close terminates all running stdio MCP server subprocesses.
func (m *MCPManager) Close() {
	m.mu.Lock()
	toClose := make([]*mcpClientConn, 0, len(m.conns))
	for name, conn := range m.conns {
		toClose = append(toClose, conn)
		delete(m.conns, name)
	}
	m.mu.Unlock()
	for _, conn := range toClose {
		conn.close()
	}
}

func (m *MCPManager) ensureConn(ctx context.Context, name string) (*mcpClientConn, error) {
	m.mu.Lock()
	cfg, ok := m.configs[name]
	if !ok {
		m.mu.Unlock()
		return nil, fmt.Errorf("MCP server %q not enabled", name)
	}
	conn, exists := m.conns[name]
	if !exists {
		conn = &mcpClientConn{cfg: cfg, httpClient: m.httpClientForServerLocked(cfg.URL), oauth: m.oauth}
		m.conns[name] = conn
	}
	reader := m.reader
	m.mu.Unlock()

	if err := conn.ensureStarted(ctx, reader); err != nil {
		return nil, err
	}
	return conn, nil
}

// TestServer performs an ephemeral initialize + tools/list handshake against srv without modifying active state.
func (m *MCPManager) TestServer(ctx context.Context, srv MCPServerConfig) ([]ExternalTool, error) {
	norm := NormalizeMCPServerConfig(srv)
	if err := ValidateMCPServerConfig(norm, false); err != nil {
		return nil, err
	}
	m.mu.Lock()
	reader := m.reader
	httpCli := m.httpClientForServerLocked(norm.URL)
	oauthMgr := m.oauth
	m.mu.Unlock()
	conn := &mcpClientConn{cfg: norm, httpClient: httpCli, oauth: oauthMgr}
	defer conn.close()
	if err := conn.ensureStarted(ctx, reader); err != nil {
		return nil, err
	}
	return conn.snapshotTools(), nil
}

// ListServerStatuses inspects each configured server and returns status + discovered tool names.
func (m *MCPManager) ListServerStatuses(ctx context.Context, servers []MCPServerConfig) []MCPServerStatus {
	out := make([]MCPServerStatus, 0, len(servers))
	for _, raw := range servers {
		srv := NormalizeMCPServerConfig(raw)
		st := MCPServerStatus{
			Name:      srv.Name,
			Transport: srv.Transport,
			LoadMode:  NormalizeMCPLoadMode(srv.LoadMode),
			Enabled:   srv.Enabled,
		}
		if srv.OAuth != nil && srv.OAuth.Enabled {
			st.OAuthEnabled = true
			if m.oauth != nil {
				ost := m.oauth.TokenStatus(srv.Name)
				st.OAuthAuthorized = ost.Authorized
				st.OAuthExpiresAt = ost.ExpiresAt
				st.OAuthScope = ost.Scope
			}
		}
		if !srv.Enabled {
			st.Status = "disabled"
			out = append(out, st)
			continue
		}
		if st.OAuthEnabled && !st.OAuthAuthorized && srv.OAuth.RefreshTokenOPRef == "" {
			st.Error = fmt.Sprintf("OAuth authorization required: run 'fleet assistant mcp-auth %s' or connect in Settings", srv.Name)
			st.Status = "error"
			out = append(out, st)
			continue
		}
		if st.LoadMode == MCPLoadModeOnDemand {
			m.mu.Lock()
			conn := m.conns[srv.Name]
			m.mu.Unlock()
			if conn != nil && conn.isStarted() {
				tools := conn.snapshotTools()
				st.Connected = true
				st.Status = "connected"
				st.ToolCount = len(tools)
				for _, t := range tools {
					st.Tools = append(st.Tools, t.RemoteName)
				}
			} else {
				st.Dormant = true
				st.Status = "on_demand_ready"
			}
			out = append(out, st)
			continue
		}
		conn, err := m.ensureConn(ctx, srv.Name)
		if err != nil {
			st.Error = err.Error()
			st.Status = "error"
			out = append(out, st)
			continue
		}
		tools := conn.snapshotTools()
		st.Connected = true
		st.Status = "connected"
		st.ToolCount = len(tools)
		for _, t := range tools {
			st.Tools = append(st.Tools, t.RemoteName)
		}
		out = append(out, st)
	}
	return out
}

// ListTools ensures enabled MCP servers are initialized and returns their namespaced tools.
func (m *MCPManager) ListTools(ctx context.Context) []ExternalTool {
	m.mu.Lock()
	names := make([]string, 0, len(m.configs))
	for name := range m.configs {
		names = append(names, name)
	}
	m.mu.Unlock()
	slices.Sort(names)

	var out []ExternalTool
	for _, name := range names {
		conn, err := m.ensureConn(ctx, name)
		if err != nil {
			continue
		}
		out = append(out, conn.snapshotTools()...)
	}
	return out
}

// ListToolsForServers ensures the specified enabled MCP servers are initialized and returns their namespaced tools.
func (m *MCPManager) ListToolsForServers(ctx context.Context, serverNames []string) []ExternalTool {
	seen := make(map[string]bool, len(serverNames))
	m.mu.Lock()
	names := make([]string, 0, len(serverNames))
	for _, raw := range serverNames {
		clean := strings.ToLower(strings.TrimSpace(raw))
		if clean == "" || seen[clean] {
			continue
		}
		if _, ok := m.configs[clean]; !ok {
			continue
		}
		seen[clean] = true
		names = append(names, clean)
	}
	m.mu.Unlock()
	slices.Sort(names)

	var out []ExternalTool
	for _, name := range names {
		conn, err := m.ensureConn(ctx, name)
		if err != nil {
			continue
		}
		out = append(out, conn.snapshotTools()...)
	}
	return out
}

// ListDefaultAndActiveTools ensures default-loaded and explicitly active on-demand MCP servers are initialized and returns their namespaced tools.
func (m *MCPManager) ListDefaultAndActiveTools(ctx context.Context, activeServers map[string]bool) []ExternalTool {
	m.mu.Lock()
	names := make([]string, 0, len(m.configs))
	for name, cfg := range m.configs {
		if NormalizeMCPLoadMode(cfg.LoadMode) == MCPLoadModeDefault || activeServers[name] {
			names = append(names, name)
		}
	}
	m.mu.Unlock()
	slices.Sort(names)

	var out []ExternalTool
	for _, name := range names {
		conn, err := m.ensureConn(ctx, name)
		if err != nil {
			continue
		}
		out = append(out, conn.snapshotTools()...)
	}
	return out
}

// FindTool looks up a namespaced external tool by FullName without waking unrelated on-demand servers.
func (m *MCPManager) FindTool(ctx context.Context, fullName string) (ExternalTool, bool) {
	if rest, ok := strings.CutPrefix(fullName, "mcp__"); ok {
		m.mu.Lock()
		bestServer := ""
		for name := range m.configs {
			if strings.HasPrefix(rest, name+"__") && len(name) > len(bestServer) {
				bestServer = name
			}
		}
		m.mu.Unlock()
		if bestServer != "" {
			conn, err := m.ensureConn(ctx, bestServer)
			if err != nil {
				return ExternalTool{}, false
			}
			for _, t := range conn.snapshotTools() {
				if t.FullName == fullName {
					return t, true
				}
			}
			return ExternalTool{}, false
		}
	}
	for _, t := range m.ListTools(ctx) {
		if t.FullName == fullName {
			return t, true
		}
	}
	return ExternalTool{}, false
}

// CallTool invokes a namespaced external MCP tool (mcp__<server>__<tool>).
func (m *MCPManager) CallTool(ctx context.Context, fullName string, args map[string]any) (any, error) {
	return m.CallToolWithElicitation(ctx, fullName, args, "", nil)
}

// CallToolWithElicitation invokes an external MCP tool, optionally supplying 2026-07-28 elicitation retry fields.
func (m *MCPManager) CallToolWithElicitation(ctx context.Context, fullName string, args map[string]any, requestState string, inputResponses map[string]any) (any, error) {
	tool, ok := m.FindTool(ctx, fullName)
	if !ok {
		return nil, fmt.Errorf("external MCP tool %q not found", fullName)
	}
	conn, err := m.ensureConn(ctx, tool.ServerName)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	reader := m.reader
	m.mu.Unlock()
	return conn.callToolWithElicitation(ctx, reader, tool.RemoteName, args, requestState, inputResponses)
}

// ReadResource reads a resource (such as an MCP App ui:// HTML bundle) from a configured server.
func (m *MCPManager) ReadResource(ctx context.Context, serverName, uri string) (MCPResourceContent, error) {
	conn, err := m.ensureConn(ctx, strings.TrimSpace(serverName))
	if err != nil {
		return MCPResourceContent{}, err
	}
	m.mu.Lock()
	reader := m.reader
	m.mu.Unlock()
	return conn.readResource(ctx, reader, uri)
}
