package node

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
)

func (d *Daemon) callGatewayToolsSearch(ctx context.Context, rawArgs json.RawMessage, meta mcpCallerMeta) (any, error) {
	a, err := decodeMCPArgs[struct {
		Query     string `json:"query"`
		Category  string `json:"category"`
		Limit     int    `json:"limit"`
		SessionID string `json:"session_id"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	catFilter := strings.ToLower(cmp.Or(strings.TrimSpace(a.Category), "all"))
	limit := a.Limit
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	callerRepo := d.callerRepoSlug(ctx, meta, a.SessionID)
	terms := strings.Fields(strings.ToLower(strings.TrimSpace(a.Query)))

	d.gatewayMu.RLock()
	dynamicTools := slices.Clone(d.tools)
	effTags := slices.Clone(d.effectiveTags)
	d.gatewayMu.RUnlock()

	all := make([]agents.ToolCatalogEntry, 0, len(builtInExtendedCatalog)+len(dynamicTools))
	all = append(all, builtInExtendedCatalog...)
	all = append(all, dynamicTools...)

	type scored struct {
		entry agents.ToolCatalogEntry
		score int
	}
	var hits []scored
	for _, t := range all {
		if catFilter != "all" && t.Category != catFilter {
			continue
		}
		score := 0
		if len(terms) == 0 {
			score = 1
		} else {
			hay := strings.ToLower(t.FullName + " " + t.ServerName + " " + t.Description + " " + strings.Join(t.Tags, " "))
			matchedAll := true
			for _, term := range terms {
				if !strings.Contains(hay, term) {
					matchedAll = false
					break
				}
				switch {
				case strings.Contains(strings.ToLower(t.FullName), term):
					score += 4
				case strings.Contains(strings.ToLower(t.ServerName), term):
					score += 3
				default:
					score++
				}
			}
			if !matchedAll {
				continue
			}
		}
		if callerRepo != "" && slices.Contains(t.Repos, callerRepo) {
			score += 5
		}
		hits = append(hits, scored{entry: t, score: score})
	}
	slices.SortFunc(hits, func(x, y scored) int {
		if x.score != y.score {
			return y.score - x.score
		}
		return strings.Compare(x.entry.FullName, y.entry.FullName)
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]agents.ToolCatalogEntry, len(hits))
	for i, h := range hits {
		out[i] = h.entry
	}
	return map[string]any{"effective_tags": effTags, "tools": out}, nil
}

func (d *Daemon) callGatewayMemoryTool(ctx context.Context, toolName string, argsRaw json.RawMessage, meta mcpCallerMeta, sessionID string) (any, bool, error) {
	switch toolName {
	case "fleet_memory_search":
		res, err := d.callGatewayMemorySearch(ctx, argsRaw, meta, sessionID)
		return res, true, err
	case "fleet_memory_get":
		res, err := d.callGatewayMemoryGet(ctx, argsRaw)
		return res, true, err
	case "fleet_memory_set":
		res, err := d.callGatewayMemorySet(ctx, argsRaw, meta, sessionID)
		return res, true, err
	case "fleet_memory_delete":
		res, err := d.callGatewayMemoryDelete(ctx, argsRaw, meta, sessionID)
		return res, true, err
	case "fleet_memory_link":
		res, err := d.callGatewayMemoryLink(ctx, argsRaw, meta, sessionID)
		return res, true, err
	case "fleet_memory_feedback":
		res, err := d.callGatewayMemoryFeedback(ctx, argsRaw, meta, sessionID)
		return res, true, err
	case "fleet_memory_graph":
		res, err := d.callGatewayMemoryGraph(ctx, argsRaw)
		return res, true, err
	default:
		return nil, false, nil
	}
}

func (d *Daemon) callGatewayToolCall(ctx context.Context, rawArgs json.RawMessage, meta mcpCallerMeta) (any, error) {
	a, err := decodeMCPArgs[struct {
		Tool      string          `json:"tool"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		SessionID string          `json:"session_id"`
		Grant     string          `json:"grant"`
		WaitSec   int             `json:"wait_sec"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	toolName := strings.TrimSpace(cmp.Or(a.Tool, a.Name))
	if toolName == "" {
		return nil, errors.New("tool is required")
	}
	argsRaw := a.Arguments
	if len(bytes.TrimSpace(argsRaw)) == 0 {
		argsRaw = json.RawMessage(`{}`)
	}

	if res, handled, err := d.callGatewayMemoryTool(ctx, toolName, argsRaw, meta, a.SessionID); handled {
		return res, err
	}

	switch toolName {
	case "fleet_events_emit":
		return d.callGatewayEventsEmit(ctx, argsRaw)
	case "fleet_events_list":
		return d.callGatewayEventsList(ctx, argsRaw)
	case "fleet_browser_status", "fleet_browser_ensure", "fleet_browser_open", "fleet_browser_restart", "fleet_browser_stop":
		return d.callGatewayBrowserTool(ctx, toolName, argsRaw)
	case "personal_user_location":
		return d.callGatewayPersonalTool(ctx, toolName, argsRaw)
	default:
		if strings.HasPrefix(toolName, "mcp__") {
			parsedArgs := map[string]any{}
			if len(argsRaw) > 0 && string(bytes.TrimSpace(argsRaw)) != "null" {
				if err := json.Unmarshal(argsRaw, &parsedArgs); err != nil {
					return nil, err
				}
			}
			return d.callGatewayAPI(ctx, http.MethodPost, "/v1/fleet/mcp/call", map[string]any{
				"tool":      toolName,
				"arguments": parsedArgs,
			}, 60*time.Second)
		}
		if strings.Contains(toolName, ".") {
			parsedArgs := map[string]any{}
			if len(argsRaw) > 0 && string(bytes.TrimSpace(argsRaw)) != "null" {
				if err := json.Unmarshal(argsRaw, &parsedArgs); err != nil {
					return nil, err
				}
			}
			return d.callGatewayAPI(ctx, http.MethodPost, "/v1/tools/call", map[string]any{
				"tool":       toolName,
				"arguments":  parsedArgs,
				"session_id": a.SessionID,
				"grant":      a.Grant,
				"wait_sec":   a.WaitSec,
			}, 90*time.Second)
		}
		return nil, fmt.Errorf("unknown extended tool %q", toolName)
	}
}

func (d *Daemon) callGatewayToolsDescribe(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	a, err := decodeMCPArgs[struct {
		IDs       []string `json:"ids"`
		SessionID string   `json:"session_id"`
		Grant     string   `json:"grant"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	return d.callGatewayAPI(ctx, http.MethodPost, "/v1/tools/describe", map[string]any{
		"ids":        a.IDs,
		"session_id": a.SessionID,
		"grant":      a.Grant,
	}, 30*time.Second)
}

func (d *Daemon) callGatewayCodeExec(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	a, err := decodeMCPArgs[struct {
		Lang       string `json:"lang"`
		Code       string `json:"code"`
		TimeoutSec int    `json:"timeout_sec"`
		SessionID  string `json:"session_id"`
		Grant      string `json:"grant"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(a.Code) == "" {
		return nil, errors.New("code is required")
	}
	return d.callGatewayAPI(ctx, http.MethodPost, "/v1/tools/exec", map[string]any{
		"lang":        a.Lang,
		"code":        a.Code,
		"timeout_sec": a.TimeoutSec,
		"session_id":  a.SessionID,
		"grant":       a.Grant,
	}, 120*time.Second)
}

func (d *Daemon) callGatewayToolResume(ctx context.Context, rawArgs json.RawMessage) (any, error) {
	a, err := decodeMCPArgs[struct {
		RequestID string `json:"request_id"`
		SessionID string `json:"session_id"`
		Grant     string `json:"grant"`
	}](rawArgs)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(a.RequestID) == "" {
		return nil, errors.New("request_id is required")
	}
	return d.callGatewayAPI(ctx, http.MethodPost, "/v1/tools/resume/"+url.PathEscape(a.RequestID), map[string]any{
		"session_id": a.SessionID,
		"grant":      a.Grant,
	}, 60*time.Second)
}

func (d *Daemon) callGatewayPersonalTool(ctx context.Context, toolName string, _ json.RawMessage) (any, error) {
	switch toolName {
	case "personal_user_location":
		return d.callGatewayAPI(ctx, http.MethodGet, "/v1/personal/location", nil, 15*time.Second)
	default:
		return nil, fmt.Errorf("unknown personal tool %q", toolName)
	}
}

func splitGatewayScopeKey(scope, key string, fallbackFn func() string) (string, string) {
	scope = strings.TrimSpace(scope)
	key = strings.TrimSpace(key)
	if scope == "" {
		if idx := strings.IndexByte(key, '/'); idx > 0 {
			scope = key[:idx]
			key = key[idx+1:]
		} else if fallbackFn != nil {
			scope = fallbackFn()
		}
	}
	return scope, key
}

func (d *Daemon) callGatewayEventsEmit(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeMCPArgs[struct {
		Type        string `json:"type"`
		Severity    string `json:"severity"`
		Subject     string `json:"subject"`
		ChannelHint string `json:"channel_hint"`
		DedupeKey   string `json:"dedupe_key"`
		Title       string `json:"title"`
		Summary     string `json:"summary"`
	}](raw)
	if err != nil {
		return nil, err
	}
	return d.callGatewayAPI(ctx, http.MethodPost, "/v1/events", map[string]any{
		"type":         a.Type,
		"severity":     a.Severity,
		"subject":      a.Subject,
		"channel_hint": a.ChannelHint,
		"dedupe_key":   a.DedupeKey,
		"title":        a.Title,
		"summary":      a.Summary,
	}, 30*time.Second)
}

func (d *Daemon) callGatewayEventsList(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeMCPArgs[struct {
		Type     string `json:"type"`
		Severity string `json:"severity"`
		Source   string `json:"source"`
		Subject  string `json:"subject"`
		AfterID  int64  `json:"after_id"`
		Limit    int    `json:"limit"`
		Detail   string `json:"detail"`
	}](raw)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	for k, v := range map[string]string{"type": a.Type, "severity": a.Severity, "source": a.Source, "subject": a.Subject} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if a.AfterID > 0 {
		q.Set("after_id", strconv.FormatInt(a.AfterID, 10))
	}
	limit := a.Limit
	if limit <= 0 {
		limit = 20
	}
	q.Set("limit", strconv.Itoa(limit))
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	res, err := d.callGatewayAPI(ctx, http.MethodGet, "/v1/events"+qs, nil, 30*time.Second)
	if err != nil {
		return nil, err
	}
	return compactGatewayEventsList(res, a.Detail), nil
}

func (d *Daemon) callGatewayBrowserTool(ctx context.Context, toolName string, raw json.RawMessage) (any, error) {
	mgr := d.browserManager()
	switch toolName {
	case "fleet_browser_status":
		return mgr.Status(ctx), nil
	case "fleet_browser_ensure":
		p, err := decodeMCPArgs[struct {
			OpenURL string `json:"open_url"`
		}](raw)
		if err != nil {
			return nil, err
		}
		return mgr.Ensure(ctx, BrowserEnsureRequest{OpenURL: p.OpenURL})
	case "fleet_browser_open":
		p, err := decodeMCPArgs[struct {
			URL string `json:"url"`
		}](raw)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(p.URL) == "" {
			return nil, errors.New("url is required")
		}
		return mgr.OpenTab(ctx, p.URL)
	case "fleet_browser_restart":
		return mgr.Restart(ctx)
	case "fleet_browser_stop":
		return mgr.Stop(ctx, true)
	default:
		return nil, fmt.Errorf("unknown browser tool %q", toolName)
	}
}
