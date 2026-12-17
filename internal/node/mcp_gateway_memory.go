package node

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func (d *Daemon) callGatewayMemorySearch(ctx context.Context, raw json.RawMessage, meta mcpCallerMeta, fallbackSID string) (any, error) {
	a, err := decodeMCPArgs[struct {
		Query     string `json:"query"`
		Scope     string `json:"scope"`
		Kind      string `json:"kind"`
		Tier      string `json:"tier"`
		Limit     *int   `json:"limit"`
		SessionID string `json:"session_id"`
	}](raw)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	if strings.TrimSpace(a.Query) != "" {
		q.Set("q", strings.TrimSpace(a.Query))
	}
	switch strings.TrimSpace(a.Scope) {
	case "", "current":
		if repo := d.callerRepoSlug(ctx, meta, cmp.Or(a.SessionID, fallbackSID)); repo != "" {
			q.Set("scopes", "global,repo:"+repo)
		} else {
			q.Set("scope", "global")
		}
	case "all":
	default:
		q.Set("scope", strings.TrimSpace(a.Scope))
	}
	if a.Kind != "" {
		q.Set("kind", a.Kind)
	}
	if a.Tier != "" {
		q.Set("tier", a.Tier)
	}
	if a.Limit != nil && *a.Limit > 0 {
		q.Set("limit", strconv.Itoa(*a.Limit))
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	return d.callGatewayAPI(ctx, http.MethodGet, "/v1/memory"+qs, nil, 15*time.Second)
}

func (d *Daemon) callGatewayMemoryGet(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeMCPArgs[struct {
		Scope          string `json:"scope"`
		Key            string `json:"key"`
		IncludeHistory bool   `json:"include_history"`
	}](raw)
	if err != nil {
		return nil, err
	}
	scope, key := splitGatewayScopeKey(a.Scope, a.Key, func() string { return "global" })
	q := url.Values{"scope": {scope}, "key": {key}}
	if a.IncludeHistory {
		q.Set("history", "true")
	}
	return d.callGatewayAPI(ctx, http.MethodGet, "/v1/memory/item?"+q.Encode(), nil, 15*time.Second)
}

func (d *Daemon) callGatewayMemorySet(ctx context.Context, raw json.RawMessage, meta mcpCallerMeta, fallbackSID string) (any, error) {
	a, err := decodeMCPArgs[struct {
		Scope     string `json:"scope"`
		Key       string `json:"key"`
		Kind      string `json:"kind"`
		Tier      string `json:"tier"`
		Summary   string `json:"summary"`
		Body      string `json:"body"`
		SessionID string `json:"session_id"`
	}](raw)
	if err != nil {
		return nil, err
	}
	sid := cmp.Or(a.SessionID, fallbackSID)
	scope, key := splitGatewayScopeKey(a.Scope, a.Key, func() string {
		if repo := d.callerRepoSlug(ctx, meta, sid); repo != "" {
			return "repo:" + repo
		}
		return "global"
	})
	body := map[string]any{
		"scope":   scope,
		"key":     key,
		"kind":    cmp.Or(a.Kind, "project"),
		"tier":    a.Tier,
		"summary": a.Summary,
		"body":    a.Body,
		"source":  "fleet",
		"harness": meta.Harness,
	}
	if sid != "" {
		body["session_id"] = sid
	}
	return d.callGatewayAPI(ctx, http.MethodPost, "/v1/memory", body, 15*time.Second)
}

func (d *Daemon) callGatewayMemoryDelete(ctx context.Context, raw json.RawMessage, meta mcpCallerMeta, fallbackSID string) (any, error) {
	a, err := decodeMCPArgs[struct {
		Scope     string `json:"scope"`
		Key       string `json:"key"`
		SessionID string `json:"session_id"`
	}](raw)
	if err != nil {
		return nil, err
	}
	sid := cmp.Or(a.SessionID, fallbackSID)
	scope, key := splitGatewayScopeKey(a.Scope, a.Key, func() string {
		if repo := d.callerRepoSlug(ctx, meta, sid); repo != "" {
			return "repo:" + repo
		}
		return "global"
	})
	q := url.Values{"scope": {scope}, "key": {key}, "harness": {meta.Harness}}
	if sid != "" {
		q.Set("session_id", sid)
	}
	return d.callGatewayAPI(ctx, http.MethodDelete, "/v1/memory/item?"+q.Encode(), nil, 15*time.Second)
}
