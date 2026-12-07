package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"
)

func extractMCPAppResourceURI(ext ExternalTool, res any) string {
	if resMap, ok := res.(map[string]any); ok {
		if meta, ok := resMap["_meta"].(map[string]any); ok {
			if uri := extractUIResourceURIFromMeta(meta); uri != "" {
				return uri
			}
		}
		if uri := extractUIResourceURIFromMeta(resMap); uri != "" {
			return uri
		}
	}
	if strings.HasPrefix(strings.TrimSpace(ext.UIResourceURI), "ui://") {
		return strings.TrimSpace(ext.UIResourceURI)
	}
	return ""
}

func (e *Engine) maybeAttachMCPAppWidget(ctx context.Context, ext ExternalTool, args map[string]any, res any, tctx *toolExecContext) {
	if e == nil || e.mcp == nil || tctx == nil || tctx.Widgets == nil {
		return
	}
	uri := extractMCPAppResourceURI(ext, res)
	if uri == "" {
		return
	}
	rc, err := e.mcp.ReadResource(ctx, ext.ServerName, uri)
	if err != nil {
		return
	}
	html := stripHTMLCodeFence(rc.Text)
	if html == "" || validateWidgetHTML(html) != nil {
		return
	}
	title := cmp.Or(ext.RemoteName, "MCP App")
	summary := fmt.Sprintf("Interactive MCP App from %s (%s)", ext.ServerName, ext.RemoteName)
	appendWidget(tctx.Widgets, WidgetPayload{
		Kind:    "html",
		Title:   title,
		Summary: summary,
		HTML:    html,
		Data: map[string]any{
			"mcp_app":      true,
			"server":       ext.ServerName,
			"resource_uri": uri,
			"tool_name":    ext.RemoteName,
			"tool_input":   args,
			"tool_result":  res,
		},
	})
}

// CallWidgetMCPTool proxies a read-only, non-approval MCP tool call from a bound MCP App widget.
func (e *Engine) CallWidgetMCPTool(ctx context.Context, channelID string, msgID int64, widgetIndex int, toolName string, args map[string]any) (any, error) {
	if e == nil || e.store == nil || e.mcp == nil {
		return nil, newErr("assistant MCP widget proxy unavailable", http.StatusServiceUnavailable)
	}
	widgets, err := e.store.GetMessageWidgets(channelID, msgID)
	if err != nil {
		return nil, err
	}
	if widgetIndex < 0 || widgetIndex >= len(widgets) {
		return nil, newErr("widget index out of range", http.StatusNotFound)
	}
	w := widgets[widgetIndex]
	dataMap, _ := w.Data.(map[string]any)
	isMCPApp, _ := dataMap["mcp_app"].(bool)
	server := strings.TrimSpace(strArg(dataMap, "server"))
	if !isMCPApp || server == "" {
		return nil, newErr("widget is not bound to an MCP App server", http.StatusForbidden)
	}
	cleanTool := strings.TrimSpace(toolName)
	if cleanTool == "" || strings.Contains(cleanTool, "/") || strings.Contains(cleanTool, "\\") || strings.Contains(cleanTool, "__") {
		return nil, newErr("invalid MCP App tool name", http.StatusBadRequest)
	}
	fullName := "mcp__" + server + "__" + cleanTool
	ext, ok := e.mcp.FindTool(ctx, fullName)
	if !ok {
		return nil, newErr(fmt.Sprintf("MCP tool %q not found on server %q", cleanTool, server), http.StatusNotFound)
	}
	if !ext.ReadOnly || ext.RequireApproval || ext.Destructive {
		return nil, newErr("widget MCP tool calls only allow read-only, non-approval tools; submit via chat instead", http.StatusForbidden)
	}
	if args == nil {
		args = map[string]any{}
	}
	return e.mcp.CallTool(ctx, fullName, args)
}
