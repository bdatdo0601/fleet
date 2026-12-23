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

	"github.com/bdatdo0601/fleet/internal/memory"
)

func (d *Daemon) callGatewayMemorySearch(ctx context.Context, raw json.RawMessage, meta mcpCallerMeta, fallbackSID string) (any, error) {
	a, err := decodeMCPArgs[struct {
		Query     string `json:"query"`
		Scope     string `json:"scope"`
		Kind      string `json:"kind"`
		Pinned    bool   `json:"pinned"`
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
	if a.Pinned {
		q.Set("pinned", "true")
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
		Scope      string             `json:"scope"`
		Key        string             `json:"key"`
		Kind       string             `json:"kind"`
		Pinned     *bool              `json:"pinned"`
		ValidUntil string             `json:"valid_until"`
		Summary    string             `json:"summary"`
		Body       string             `json:"body"`
		Links      []memory.EdgeInput `json:"links"`
		SessionID  string             `json:"session_id"`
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
		"summary": a.Summary,
		"body":    a.Body,
		"source":  "fleet",
		"harness": meta.Harness,
	}
	if a.Pinned != nil {
		body["pinned"] = *a.Pinned
	}
	if a.ValidUntil != "" {
		body["valid_until"] = a.ValidUntil
	}
	if len(a.Links) > 0 {
		body["links"] = a.Links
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

func (d *Daemon) callGatewayMemoryLink(ctx context.Context, raw json.RawMessage, meta mcpCallerMeta, fallbackSID string) (any, error) {
	a, err := decodeMCPArgs[struct {
		SrcScope  string `json:"src_scope"`
		SrcKey    string `json:"src_key"`
		Rel       string `json:"rel"`
		DstScope  string `json:"dst_scope"`
		DstKey    string `json:"dst_key"`
		Reason    string `json:"reason"`
		SessionID string `json:"session_id"`
	}](raw)
	if err != nil {
		return nil, err
	}
	sid := cmp.Or(a.SessionID, fallbackSID)
	defaultScope := func() string {
		if repo := d.callerRepoSlug(ctx, meta, sid); repo != "" {
			return "repo:" + repo
		}
		return "global"
	}
	ss, sk := splitGatewayScopeKey(a.SrcScope, a.SrcKey, defaultScope)
	ds, dk := splitGatewayScopeKey(a.DstScope, a.DstKey, func() string { return ss })
	return d.callGatewayAPI(ctx, http.MethodPost, "/v1/memory/edges", map[string]any{
		"src_scope":  ss,
		"src_key":    sk,
		"rel":        a.Rel,
		"dst_scope":  ds,
		"dst_key":    dk,
		"reason":     a.Reason,
		"session_id": sid,
	}, 15*time.Second)
}

func (d *Daemon) callGatewayMemoryFeedback(ctx context.Context, raw json.RawMessage, meta mcpCallerMeta, fallbackSID string) (any, error) {
	a, err := decodeMCPArgs[struct {
		Scope     string `json:"scope"`
		Key       string `json:"key"`
		Outcome   string `json:"outcome"`
		Note      string `json:"note"`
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
	return d.callGatewayAPI(ctx, http.MethodPost, "/v1/memory/feedback", map[string]any{
		"scope":      scope,
		"key":        key,
		"mode":       "manual",
		"outcome":    a.Outcome,
		"note":       a.Note,
		"session_id": sid,
	}, 15*time.Second)
}

func (d *Daemon) callGatewayMemoryGraph(ctx context.Context, raw json.RawMessage) (any, error) {
	a, err := decodeMCPArgs[struct {
		Scope       string `json:"scope"`
		Kind        string `json:"kind"`
		Rel         string `json:"rel"`
		CenterScope string `json:"center_scope"`
		CenterKey   string `json:"center_key"`
		MaxHops     int    `json:"max_hops"`
		Limit       int    `json:"limit"`
	}](raw)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	if a.Scope != "" {
		q.Set("scope", a.Scope)
	}
	if a.Kind != "" {
		q.Set("kind", a.Kind)
	}
	if a.Rel != "" {
		q.Set("rel", a.Rel)
	}
	if a.CenterScope != "" {
		q.Set("center_scope", a.CenterScope)
	}
	if a.CenterKey != "" {
		q.Set("center_key", a.CenterKey)
	}
	if a.MaxHops > 0 {
		q.Set("max_hops", strconv.Itoa(a.MaxHops))
	}
	if a.Limit > 0 {
		q.Set("limit", strconv.Itoa(a.Limit))
	}
	qs := ""
	if enc := q.Encode(); enc != "" {
		qs = "?" + enc
	}
	return d.callGatewayAPI(ctx, http.MethodGet, "/v1/memory/graph"+qs, nil, 15*time.Second)
}
