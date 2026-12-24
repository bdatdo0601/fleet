package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"syscall"
	"time"
)

func (c *mcpClientConn) isStarted() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.started
}

func (c *mcpClientConn) snapshotTools() []ExternalTool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]ExternalTool(nil), c.tools...)
}

func (c *mcpClientConn) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.resetStdioLocked()
}

func (c *mcpClientConn) terminateStdioHandlesLocked() {
	if c.stdin != nil {
		_ = c.stdin.Close()
		c.stdin = nil
	}
	if c.cmd != nil && c.cmd.Process != nil {
		if pid := c.cmd.Process.Pid; pid > 0 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
		_ = c.cmd.Process.Kill()
	}
	if c.stdout != nil {
		_ = c.stdout.Close()
		c.stdout = nil
	}
}

func (c *mcpClientConn) finishStdioWaitLocked() {
	if c.cmd != nil {
		if c.cmd.Process != nil {
			_ = c.cmd.Wait()
		}
		c.cmd = nil
	}
	c.reader = nil
	c.tools = nil
	c.setSessionID("")
	c.protocolVersion = ""
	c.started = false
}

func (c *mcpClientConn) resetStdioLocked() {
	c.terminateStdioHandlesLocked()
	c.finishStdioWaitLocked()
}

func (c *mcpClientConn) ensureStarted(ctx context.Context, opReader OPReaderFunc) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ensureStartedLocked(ctx, opReader)
}

const mcpHandshakeTimeout = 30 * time.Second

func (c *mcpClientConn) ensureStartedLocked(ctx context.Context, opReader OPReaderFunc) error {
	if c.started {
		return nil
	}
	if opReader == nil {
		opReader = defaultOPReader
	}
	hsCtx := ctx
	if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > mcpHandshakeTimeout {
		var cancel context.CancelFunc
		hsCtx, cancel = context.WithTimeout(ctx, mcpHandshakeTimeout)
		defer cancel()
	}
	if c.cfg.Transport == "http" {
		if strings.TrimSpace(c.cfg.URL) == "" {
			return errors.New("MCP http url is empty")
		}
		if c.httpClient == nil {
			c.httpClient = newSafeMCPHTTPClient(c.cfg.URL)
		}
		c.started = true
		if err := c.handshakeLocked(hsCtx, opReader); err != nil {
			c.started = false
			c.setSessionID("")
			c.protocolVersion = ""
			return err
		}
		return nil
	}
	if err := c.startStdioLocked(hsCtx, opReader); err != nil {
		return err
	}
	if err := c.handshakeLocked(hsCtx, opReader); err != nil {
		c.resetStdioLocked()
		return err
	}
	return nil
}

func (c *mcpClientConn) sendInitializedNotifyLocked(ctx context.Context, opReader OPReaderFunc) error {
	if nErr := c.notifyLocked(ctx, opReader, "notifications/initialized"); nErr != nil && !isIgnorableInitializedNotifyError(nErr) {
		return nErr
	}
	return nil
}

func (c *mcpClientConn) handshakeHTTPLocked(ctx context.Context, opReader OPReaderFunc) error {
	c.protocolVersion = mcpProtocolVersion
	_, discoverErr := c.rpcCallLocked(ctx, opReader, "server/discover", map[string]any{
		"_meta": mcpStatelessMeta(),
	})
	if discoverErr == nil {
		return nil
	}
	if !shouldFallbackFromDiscover(ctx, discoverErr) {
		return discoverErr
	}
	if !isMCPProtocolVersionError(discoverErr) {
		_, initErr := c.rpcCallLocked(ctx, opReader, "initialize", map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    mcpClientCapabilities(),
			"clientInfo":      mcpClientInfo(),
		})
		if initErr == nil {
			return c.sendInitializedNotifyLocked(ctx, opReader)
		}
		if isMCPMethodUnsupportedError(initErr) {
			return nil
		}
		if !isMCPProtocolVersionError(initErr) {
			return initErr
		}
	}
	c.protocolVersion = mcpLegacyProtocolVersion
	if _, legErr := c.rpcCallLocked(ctx, opReader, "initialize", map[string]any{
		"protocolVersion": mcpLegacyProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      mcpClientInfo(),
	}); legErr != nil {
		return legErr
	}
	return c.sendInitializedNotifyLocked(ctx, opReader)
}

func (c *mcpClientConn) handshakeLocked(ctx context.Context, opReader OPReaderFunc) error {
	if c.cfg.Transport == "http" {
		if err := c.handshakeHTTPLocked(ctx, opReader); err != nil {
			return err
		}
	} else {
		if _, err := c.rpcCallLocked(ctx, opReader, "initialize", map[string]any{
			"protocolVersion": mcpLegacyProtocolVersion,
			"capabilities":    map[string]any{},
			"clientInfo":      mcpClientInfo(),
		}); err != nil {
			return err
		}
		if err := c.notifyLocked(ctx, opReader, "notifications/initialized"); err != nil {
			return err
		}
	}
	c.tools = nil
	cursor := ""
	for range 20 {
		params := map[string]any{}
		if c.useStatelessMeta() {
			params["_meta"] = mcpStatelessMeta()
		}
		if cursor != "" {
			params["cursor"] = cursor
		}
		rawTools, err := c.rpcCallLocked(ctx, opReader, "tools/list", params)
		if err != nil {
			return err
		}
		var res struct {
			Tools []struct {
				Name        string         `json:"name"`
				Description string         `json:"description"`
				InputSchema map[string]any `json:"inputSchema"`
				Annotations *struct {
					ReadOnlyHint    *bool `json:"readOnlyHint"`
					DestructiveHint *bool `json:"destructiveHint"`
				} `json:"annotations"`
				Meta map[string]any `json:"_meta"`
			} `json:"tools"`
			NextCursor string `json:"nextCursor"`
		}
		if err := json.Unmarshal(rawTools, &res); err != nil {
			return err
		}
		for _, t := range res.Tools {
			schema := t.InputSchema
			if schema == nil {
				schema = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			var readOnlyHint *bool
			var readOnly, destructive bool
			if t.Annotations != nil {
				readOnlyHint = t.Annotations.ReadOnlyHint
				if t.Annotations.ReadOnlyHint != nil {
					readOnly = *t.Annotations.ReadOnlyHint
				}
				if t.Annotations.DestructiveHint != nil {
					destructive = *t.Annotations.DestructiveHint
				}
			}
			c.tools = append(c.tools, ExternalTool{
				FullName:        "mcp__" + c.cfg.Name + "__" + t.Name,
				ServerName:      c.cfg.Name,
				RemoteName:      t.Name,
				Description:     cmp.Or(t.Description, "External MCP tool "+t.Name),
				InputSchema:     schema,
				RequireApproval: mcpToolRequiresApproval(c.cfg, t.Name, readOnlyHint),
				ReadOnly:        readOnly,
				Destructive:     destructive,
				UIResourceURI:   extractUIResourceURIFromMeta(t.Meta),
			})
		}
		if strings.TrimSpace(res.NextCursor) == "" {
			break
		}
		cursor = strings.TrimSpace(res.NextCursor)
	}
	return nil
}

func (c *mcpClientConn) rpcCallLocked(ctx context.Context, opReader OPReaderFunc, method string, params any) (json.RawMessage, error) {
	return c.rpcCallWithHeadersLocked(ctx, opReader, method, params, nil)
}

func (c *mcpClientConn) rpcCallWithHeadersLocked(ctx context.Context, opReader OPReaderFunc, method string, params any, extraHeaders map[string]string) (json.RawMessage, error) {
	id := c.nextID.Add(1)
	reqBody := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}
	if c.cfg.Transport == "http" {
		return c.httpCallLocked(ctx, opReader, method, reqBody, id, extraHeaders)
	}
	if err := c.writeFrameLocked(reqBody); err != nil {
		c.resetStdioLocked()
		return nil, err
	}
	for {
		line, err := c.readStdioLineLocked(ctx)
		if err != nil {
			return nil, err
		}
		trimmed := strings.TrimSpace(string(line))
		if trimmed == "" {
			continue
		}
		res, matched, rErr := parseJSONRPCResponse([]byte(trimmed), id, method)
		if matched {
			if rErr != nil {
				return nil, rErr
			}
			return res, nil
		}
	}
}
