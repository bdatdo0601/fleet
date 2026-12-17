package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"
)

func (c *mcpClientConn) findToolSchemaLocked(remoteName string) map[string]any {
	for _, t := range c.tools {
		if t.RemoteName == remoteName {
			return t.InputSchema
		}
	}
	return nil
}

func (c *mcpClientConn) callToolWithElicitation(ctx context.Context, opReader OPReaderFunc, remoteName string, args map[string]any, requestState string, inputResponses map[string]any) (any, error) {
	if opReader == nil {
		opReader = defaultOPReader
	}
	if c.cfg.Transport == "http" {
		return c.callToolHTTP(ctx, opReader, remoteName, args, requestState, inputResponses)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.started {
		return nil, errors.New("MCP server not running")
	}
	params := buildMCPCallToolParams(remoteName, args, false, requestState, inputResponses)
	raw, err := c.rpcCallWithHeadersLocked(ctx, opReader, "tools/call", params, nil)
	if err != nil {
		return nil, err
	}
	return c.decodeToolCallResult(raw, remoteName, args)
}

func buildMCPCallToolParams(remoteName string, args map[string]any, stateless bool, requestState string, inputResponses map[string]any) map[string]any {
	params := map[string]any{
		"name":      remoteName,
		"arguments": cmp.Or[any](args, map[string]any{}),
	}
	if stateless {
		params["_meta"] = mcpStatelessMeta()
	}
	if strings.TrimSpace(requestState) != "" {
		params["requestState"] = requestState
	}
	if len(inputResponses) > 0 {
		params["inputResponses"] = inputResponses
	}
	return params
}

func (c *mcpClientConn) callToolHTTP(ctx context.Context, opReader OPReaderFunc, remoteName string, args map[string]any, requestState string, inputResponses map[string]any) (any, error) {
	c.mu.Lock()
	if !c.started {
		c.mu.Unlock()
		return nil, errors.New("MCP server not running")
	}
	httpCli := c.httpClient
	protoVer := c.effectiveProtocolVersion()
	stateless := c.useStatelessMeta()
	var extraHeaders map[string]string
	if stateless {
		extraHeaders = map[string]string{"Mcp-Name": encodeMCPHeaderValue(remoteName)}
		maps.Copy(extraHeaders, collectMCPHeaderParams(c.findToolSchemaLocked(remoteName), args))
	}
	c.mu.Unlock()

	params := buildMCPCallToolParams(remoteName, args, stateless, requestState, inputResponses)
	id := c.nextID.Add(1)
	reqBody := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "tools/call",
		"params":  params,
	}
	raw, err := c.httpCall(ctx, opReader, httpCli, protoVer, stateless, "tools/call", reqBody, id, extraHeaders)
	if err != nil {
		return nil, err
	}
	return c.decodeToolCallResult(raw, remoteName, args)
}

func extractUIResourceURIFromMeta(meta map[string]any) string {
	if len(meta) == 0 {
		return ""
	}
	if uiObj, ok := meta["ui"].(map[string]any); ok {
		if u := strings.TrimSpace(strArg(uiObj, "resourceUri")); strings.HasPrefix(u, "ui://") {
			return u
		}
	}
	if u := strings.TrimSpace(strArg(meta, "ui/resourceUri")); strings.HasPrefix(u, "ui://") {
		return u
	}
	return ""
}

func (c *mcpClientConn) readResource(ctx context.Context, opReader OPReaderFunc, uri string) (MCPResourceContent, error) {
	cleanURI := strings.TrimSpace(uri)
	if cleanURI == "" {
		return MCPResourceContent{}, newErr("MCP resource URI is required", http.StatusBadRequest)
	}
	if opReader == nil {
		opReader = defaultOPReader
	}
	var (
		raw json.RawMessage
		err error
	)
	if c.cfg.Transport == "http" {
		c.mu.Lock()
		if !c.started {
			c.mu.Unlock()
			return MCPResourceContent{}, errors.New("MCP server not running")
		}
		httpCli := c.httpClient
		protoVer := c.effectiveProtocolVersion()
		stateless := c.useStatelessMeta()
		c.mu.Unlock()

		params := map[string]any{"uri": cleanURI}
		if stateless {
			params["_meta"] = mcpStatelessMeta()
		}
		id := c.nextID.Add(1)
		reqBody := map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"method":  "resources/read",
			"params":  params,
		}
		raw, err = c.httpCall(ctx, opReader, httpCli, protoVer, stateless, "resources/read", reqBody, id, nil)
	} else {
		c.mu.Lock()
		if !c.started {
			c.mu.Unlock()
			return MCPResourceContent{}, errors.New("MCP server not running")
		}
		raw, err = c.rpcCallWithHeadersLocked(ctx, opReader, "resources/read", map[string]any{"uri": cleanURI}, nil)
		c.mu.Unlock()
	}
	if err != nil {
		return MCPResourceContent{}, err
	}
	var env struct {
		Contents []struct {
			URI      string `json:"uri"`
			MimeType string `json:"mimeType"`
			Text     string `json:"text"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return MCPResourceContent{}, fmt.Errorf("parse MCP resources/read result: %w", err)
	}
	for _, item := range env.Contents {
		if strings.TrimSpace(item.Text) == "" {
			continue
		}
		if len(item.Text) > mcpAppMaxHTMLBytes {
			return MCPResourceContent{}, fmt.Errorf("MCP App resource exceeds %d byte limit", mcpAppMaxHTMLBytes)
		}
		return MCPResourceContent{
			URI:      cmp.Or(strings.TrimSpace(item.URI), cleanURI),
			MimeType: strings.TrimSpace(item.MimeType),
			Text:     item.Text,
		}, nil
	}
	return MCPResourceContent{}, newErr(fmt.Sprintf("MCP resource %q returned no text content", cleanURI), http.StatusNotFound)
}

func (c *mcpClientConn) decodeToolCallResult(raw json.RawMessage, remoteName string, args map[string]any) (any, error) {
	if ch, ok := parseMCPElicitationChallenge(raw, c.cfg.Name, "mcp__"+c.cfg.Name+"__"+remoteName, remoteName, args); ok {
		return nil, &MCPElicitationRequiredError{Challenge: ch}
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return string(raw), nil //nolint:nilerr // Plain-text MCP result fallback
	}
	return out, nil
}
