package assistant

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
)

var (
	reWidgetExternalScript = regexp.MustCompile(`(?is)<script[^>]*\bsrc\s*=\s*["']?\s*(?:https?:)?//`)
	reWidgetExternalLink   = regexp.MustCompile(`(?is)<link[^>]*\bhref\s*=\s*["']?\s*(?:https?:)?//`)
	reWidgetExternalImport = regexp.MustCompile(`(?is)@import\s+(?:url\(\s*)?["']?\s*(?:https?:)?//`)
)

func stripHTMLCodeFence(raw string) string {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "```") {
		return s
	}
	_, body, ok := strings.Cut(s, "\n")
	if !ok {
		return s
	}
	if before, after, ok := strings.CutLast(body, "```"); ok && strings.TrimSpace(after) == "" {
		return strings.TrimSpace(before)
	}
	return s
}

func validateWidgetHTML(html string) error {
	if reWidgetExternalScript.MatchString(html) || reWidgetExternalLink.MatchString(html) || reWidgetExternalImport.MatchString(html) {
		return newErr("render_widget runs offline under strict CSP (default-src 'none') so external scripts/CDNs/stylesheets cannot load; rewrite the widget using self-contained inline <svg> or <canvas> and inline <script>", http.StatusBadRequest)
	}
	return nil
}

func mcpOAuthWidgetServerName(wp WidgetPayload) string {
	if !strings.EqualFold(wp.Kind, "mcp_oauth") {
		return ""
	}
	if m, ok := wp.Data.(map[string]any); ok {
		return strings.ToLower(strings.TrimSpace(cmp.Or(strArg(m, "server"), strArg(m, "name"), strArg(m, "server_name"))))
	}
	return ""
}

func appendWidget(widgets *[]WidgetPayload, wp WidgetPayload) {
	if widgets == nil {
		return
	}
	if srvName := mcpOAuthWidgetServerName(wp); srvName != "" {
		for i, existing := range *widgets {
			if mcpOAuthWidgetServerName(existing) == srvName {
				(*widgets)[i] = wp
				return
			}
		}
	}
	*widgets = append(*widgets, wp)
}

func normalizeCardObjectSlice(raw any, wrapperKeys ...string) ([]any, bool) {
	var items []any
	switch v := raw.(type) {
	case []any:
		items = v
	case map[string]any:
		for _, k := range wrapperKeys {
			if arr, ok := v[k].([]any); ok {
				items = arr
				break
			}
		}
	default:
		return nil, false
	}
	if len(items) == 0 {
		return nil, false
	}
	out := make([]any, 0, len(items))
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			return nil, false
		}
		out = append(out, m)
	}
	return out, len(out) > 0
}

func normalizeChoicesCardData(raw any) (map[string]any, error) {
	var items []any
	switch v := raw.(type) {
	case []any:
		items = v
	case map[string]any:
		for _, k := range []string{"choices", "options", "items"} {
			if arr, ok := v[k].([]any); ok {
				items = arr
				break
			}
		}
	}
	if len(items) == 0 {
		return nil, newErr("render_card kind=\"choices\" requires data={\"choices\":[{\"label\":\"...\",\"value\":\"...\"}]}", http.StatusBadRequest)
	}
	out := make([]any, 0, len(items))
	for _, it := range items {
		switch c := it.(type) {
		case string:
			s := strings.TrimSpace(c)
			if s != "" {
				out = append(out, map[string]any{"label": s, "value": s})
			}
		case map[string]any:
			lbl := firstNonEmptyString(c, "label", "title", "text")
			val := firstNonEmptyString(c, "value", "prompt")
			lbl = cmp.Or(lbl, val)
			val = cmp.Or(val, lbl)
			if lbl != "" && val != "" {
				out = append(out, map[string]any{"label": lbl, "value": val})
			}
		}
	}
	if len(out) == 0 {
		return nil, newErr("render_card kind=\"choices\" requires at least one non-empty choice with label and value", http.StatusBadRequest)
	}
	return map[string]any{"choices": out}, nil
}

func normalizeKeyValueCardData(raw any) (map[string]any, error) {
	switch v := raw.(type) {
	case map[string]any:
		if len(v) == 0 {
			return nil, newErr("render_card kind=\"key_value\" requires a non-empty data object", http.StatusBadRequest)
		}
		return v, nil
	case []any:
		out := make(map[string]any, len(v))
		for _, it := range v {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			k := firstNonEmptyString(m, "key", "label", "name")
			if k == "" {
				continue
			}
			if val, has := m["value"]; has {
				out[k] = val
			}
		}
		if len(out) == 0 {
			return nil, newErr("render_card kind=\"key_value\" requires a non-empty data object", http.StatusBadRequest)
		}
		return out, nil
	default:
		return nil, newErr("render_card kind=\"key_value\" requires data={\"Field\":\"Value\"}", http.StatusBadRequest)
	}
}

func buildRenderWidgetPayload(args map[string]any) (WidgetPayload, error) {
	html := stripHTMLCodeFence(strArg(args, "html"))
	if html == "" {
		return WidgetPayload{}, newErr("widget html is required", http.StatusBadRequest)
	}
	if err := validateWidgetHTML(html); err != nil {
		return WidgetPayload{}, err
	}
	title := strArg(args, "title")
	summary := cmp.Or(strArg(args, "summary"), title)
	return WidgetPayload{
		Kind:    "html",
		Title:   title,
		Summary: summary,
		HTML:    html,
	}, nil
}

func normalizeMarkdownCardData(raw any) (map[string]any, error) {
	var md string
	switch v := raw.(type) {
	case string:
		md = strings.TrimSpace(v)
	case map[string]any:
		md = firstNonEmptyString(v, "markdown", "content", "text")
	}
	if md == "" {
		return nil, newErr("render_card kind=\"markdown\" requires non-empty markdown text", http.StatusBadRequest)
	}
	return map[string]any{"markdown": md}, nil
}

func (e *Engine) buildMCPOAuthCardPayload(title string, data any) (WidgetPayload, error) {
	srvName := ""
	switch v := data.(type) {
	case string:
		srvName = strings.TrimSpace(v)
	case map[string]any:
		srvName = cmp.Or(strArg(v, "server"), strArg(v, "name"), strArg(v, "server_name"))
	}
	srv, err := e.findMCPServer(srvName)
	if err != nil {
		return WidgetPayload{}, err
	}
	if srv.OAuth == nil || !srv.OAuth.Enabled {
		return WidgetPayload{}, newErr(fmt.Sprintf("MCP server %q is configured as %s without Fleet HTTP OAuth; reconfigure it with transport=\"http\" and oauth.enabled=true before attaching an mcp_oauth card", srv.Name, srv.Transport), http.StatusBadRequest)
	}
	var st MCPOAuthStatus
	if e.mcp != nil && e.mcp.OAuth() != nil {
		st = e.mcp.OAuth().TokenStatus(srv.Name)
	}
	wp := buildMCPOAuthWidget(srv, st)
	if title != "" {
		wp.Title = title
	}
	return wp, nil
}

func (e *Engine) buildLocationOptInCardPayload(title string, data any) WidgetPayload {
	dataMap, _ := data.(map[string]any)
	reason := cmp.Or(strArg(dataMap, "reason"), "Enable approximate (~1 km) location sharing for maps, local search, and flights.")
	followUp := strArg(dataMap, "follow_up")
	resolved := e.ResolveUserLocation(nil)
	cardData := map[string]any{
		"reason":    reason,
		"precision": resolved.Precision,
		"status":    resolved.Status,
	}
	if followUp != "" {
		cardData["follow_up"] = followUp
	}
	return WidgetPayload{
		Kind:  "location_opt_in",
		Title: cmp.Or(title, "Share approximate location?"),
		Data:  cardData,
	}
}

func firstNonNilArg(args map[string]any, keys ...string) (any, bool) {
	for _, k := range keys {
		if v, ok := args[k]; ok && v != nil {
			return v, true
		}
	}
	return nil, false
}

var cardTopLevelPromoteTable = map[string]struct {
	wrapKey string
	keys    []string
}{
	"choices":   {wrapKey: "choices", keys: []string{"choices", "options", "items"}},
	"agents":    {wrapKey: "agents", keys: []string{"agents", "items"}},
	"agenda":    {wrapKey: "items", keys: []string{"items", "events", "agenda"}},
	"markdown":  {keys: []string{"markdown", "text", "content", "body"}},
	"key_value": {keys: []string{"items", "pairs"}},
}

func promoteTopLevelCardData(kind string, args map[string]any) any {
	if data, ok := args["data"]; ok && data != nil {
		return data
	}
	if spec, ok := cardTopLevelPromoteTable[kind]; ok {
		if v, found := firstNonNilArg(args, spec.keys...); found {
			if spec.wrapKey != "" {
				return map[string]any{spec.wrapKey: v}
			}
			return v
		}
		return nil
	}
	switch kind {
	case "mcp_oauth":
		if strArg(args, "server") != "" || strArg(args, "name") != "" {
			return args
		}
	case "location_opt_in":
		if strArg(args, "reason") != "" || strArg(args, "follow_up") != "" {
			return args
		}
	}
	return nil
}

func (e *Engine) buildRenderCardPayload(args map[string]any) (WidgetPayload, error) {
	kind := strings.ToLower(cmp.Or(strArg(args, "kind"), "markdown"))
	title := strArg(args, "title")
	data := promoteTopLevelCardData(kind, args)
	switch kind {
	case "a2ui":
		return wrapUIDSLResult(uidsl.BuildRenderA2UIPayload(args))
	case "choices":
		norm, err := normalizeChoicesCardData(data)
		if err != nil {
			return WidgetPayload{}, err
		}
		return WidgetPayload{Kind: kind, Title: title, Data: norm}, nil
	case "agents":
		items, ok := normalizeCardObjectSlice(data, "agents", "items")
		if !ok {
			return WidgetPayload{}, newErr("render_card kind=\"agents\" requires data={\"agents\":[{\"name\":\"...\",\"device\":\"...\",\"state\":\"...\"}]}", http.StatusBadRequest)
		}
		return WidgetPayload{Kind: kind, Title: title, Data: map[string]any{"agents": items}}, nil
	case "agenda":
		items, ok := normalizeCardObjectSlice(data, "items", "events", "agenda")
		if !ok {
			return WidgetPayload{}, newErr("render_card kind=\"agenda\" requires data={\"items\":[{\"time\":\"...\",\"title\":\"...\"}]}", http.StatusBadRequest)
		}
		return WidgetPayload{Kind: kind, Title: title, Data: map[string]any{"items": items}}, nil
	case "key_value":
		norm, err := normalizeKeyValueCardData(data)
		if err != nil {
			return WidgetPayload{}, err
		}
		return WidgetPayload{Kind: kind, Title: title, Data: norm}, nil
	case "markdown":
		norm, err := normalizeMarkdownCardData(data)
		if err != nil {
			return WidgetPayload{}, err
		}
		return WidgetPayload{Kind: kind, Title: title, Data: norm}, nil
	case "mcp_oauth":
		return e.buildMCPOAuthCardPayload(title, data)
	case "location_opt_in":
		return e.buildLocationOptInCardPayload(title, data), nil
	default:
		return WidgetPayload{}, newErr(fmt.Sprintf("unsupported render_card kind %q", kind), http.StatusBadRequest)
	}
}

func isUITool(name string) bool {
	switch name {
	case "ask_form", "render_table", "render_dashboard", "render_ui", "render_card", "render_a2ui", "render_widget":
		return true
	default:
		return false
	}
}

func (e *Engine) dispatchUITool(ctx context.Context, name string, args map[string]any, tctx *toolExecContext) (any, error) {
	var (
		wp  WidgetPayload
		err error
	)
	switch name {
	case "ask_form":
		wp, err = wrapUIDSLResult(uidsl.BuildAskFormPayload(args))
	case "render_table":
		wp, err = wrapUIDSLResult(uidsl.BuildRenderTablePayload(args))
	case "render_dashboard":
		wp, err = wrapUIDSLResult(uidsl.BuildRenderDashboardPayload(args))
	case "render_ui":
		wp, err = e.execRenderUITool(ctx, args, tctx)
	case "render_card":
		wp, err = e.buildRenderCardPayload(args)
	case "render_a2ui":
		wp, err = wrapUIDSLResult(uidsl.BuildRenderA2UIPayload(args))
	default:
		wp, err = buildRenderWidgetPayload(args)
	}
	if err != nil {
		return nil, err
	}
	applyWidgetActionTTLArg(&wp, args, e.nowUTC())
	appendWidget(tctx.Widgets, wp)
	return map[string]any{
		"attached":  true,
		"kind":      wp.Kind,
		"title":     wp.Title,
		"placement": "below_text",
		"note":      "Attached below your reply. Now write your concise user-facing reply text.",
	}, nil
}
