package server

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/system"
)

type callerContextKey struct{}

// AssistantBridgeOpts configures the owner-side proxy and internal client talking to assistant.sock.
type AssistantBridgeOpts struct {
	SocketPath    string
	SocketToken   string
	Fleet         *core.Fleet
	Signer        *assistant.ApprovalTicketSigner
	PolicyDir     string
	ACL           *system.ACLManager
	OwnerHome     string
	AssistantUser string
	OPCheckFn     func(ctx context.Context, tokenPath string) (string, bool, string, error)
}

// AssistantBridge connects the owner-privileged `fleet serve` HTTP server to the unprivileged
// `fleet-assistant` daemon over assistant.sock, minting single-use HMAC tickets for owner-host
// approvals and keeping 1Password service-account credentials exclusively on the owner daemon.
type AssistantBridge struct {
	SocketPath    string
	Fleet         *core.Fleet
	Signer        *assistant.ApprovalTicketSigner
	PolicyDir     string
	ACL           *system.ACLManager
	OwnerHome     string
	AssistantUser string
	socketToken   string
	opCheckFn     func(ctx context.Context, tokenPath string) (string, bool, string, error)

	client *http.Client
	proxy  *httputil.ReverseProxy
}

// NewAssistantBridge constructs an AssistantBridge dialed to opts.SocketPath.
func NewAssistantBridge(opts AssistantBridgeOpts) *AssistantBridge {
	sock := cmp.Or(strings.TrimSpace(opts.SocketPath), paths.AssistantSocketPath(paths.AssistantRunDir()))
	var stateRoot string
	if opts.Fleet != nil {
		stateRoot = opts.Fleet.Root
	}
	opts.PolicyDir = cmp.Or(strings.TrimSpace(opts.PolicyDir), stateRoot)
	if opts.ACL == nil {
		opts.ACL = system.NewACLManager()
	}
	opts.OwnerHome = cmp.Or(strings.TrimSpace(opts.OwnerHome), paths.HomeForUser(""))
	opts.AssistantUser = cmp.Or(strings.TrimSpace(opts.AssistantUser), paths.DefaultAssistantUser)
	if opts.OPCheckFn == nil {
		opts.OPCheckFn = assistant.CheckOPHealth
	}
	socketToken := strings.TrimSpace(opts.SocketToken)
	if socketToken == "" {
		if tokRoot := cmp.Or(strings.TrimSpace(stateRoot), opts.PolicyDir); tokRoot != "" {
			if loaded, err := assistant.LoadRPCToken(paths.AssistantOwnerRPCTokenPath(tokRoot)); err == nil {
				socketToken = strings.TrimSpace(loaded)
			}
		}
	}

	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", sock)
		},
		MaxIdleConns:          16,
		IdleConnTimeout:       60 * time.Second,
		DisableCompression:    false,
		ForceAttemptHTTP2:     false,
		ResponseHeaderTimeout: 0,
	}

	b := &AssistantBridge{
		SocketPath:    sock,
		Fleet:         opts.Fleet,
		Signer:        opts.Signer,
		PolicyDir:     opts.PolicyDir,
		ACL:           opts.ACL,
		OwnerHome:     opts.OwnerHome,
		AssistantUser: opts.AssistantUser,
		socketToken:   socketToken,
		opCheckFn:     opts.OPCheckFn,
		client: &http.Client{
			Transport: transport,
		},
	}

	target := &url.URL{Scheme: "http", Host: "assistant.local"}
	rp := &httputil.ReverseProxy{
		FlushInterval: -1,
		Transport:     transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			pr.Out.Host = "assistant.local"
			pr.Out.Header.Del(headerAssistantSocketToken)
			if b.socketToken != "" {
				pr.Out.Header.Set(headerAssistantSocketToken, b.socketToken)
			}
			pr.Out.Header.Del(headerCallerName)
			pr.Out.Header.Del(headerCallerGroup)
			pr.Out.Header.Del(headerCallerKind)
			pr.Out.Header.Del(headerCallerProfile)
			pr.Out.Header.Del(headerCallerTags)
			if caller, _ := pr.In.Context().Value(callerContextKey{}).(*registry.Device); caller != nil {
				pr.Out.Header.Set(headerCallerName, caller.Name)
				pr.Out.Header.Set(headerCallerGroup, caller.Grp)
				pr.Out.Header.Set(headerCallerKind, caller.Kind)
				pr.Out.Header.Set(headerCallerProfile, caller.Profile)
				if len(caller.Tags) > 0 {
					pr.Out.Header.Set(headerCallerTags, strings.Join(caller.Tags, ","))
				}
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			if resp.Request != nil && resp.Request.URL.Path == "/assistant-widget" && b.Fleet != nil {
				if csp := resp.Header.Get("Content-Security-Policy"); csp != "" {
					resp.Header.Set("Content-Security-Policy", widgetCSPWithFrameAncestors(csp, pluginFrameAncestors(b.Fleet)))
				}
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			if errors.Is(err, context.Canceled) {
				return
			}
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"error":  fmt.Sprintf("assistant daemon unavailable: %v", err),
				"status": http.StatusServiceUnavailable,
			})
		},
	}
	b.proxy = rp
	return b
}

// ProxyHTTP forwards an already-authenticated HTTP request to the assistant daemon.
func (b *AssistantBridge) ProxyHTTP(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
	if b == nil || b.proxy == nil {
		return &core.FleetError{Msg: "assistant bridge unavailable", Status: http.StatusServiceUnavailable}
	}
	ctx := context.WithValue(r.Context(), callerContextKey{}, caller)
	b.proxy.ServeHTTP(w, r.WithContext(ctx))
	return nil
}

// HandleOPToken stores or clears the 1Password service account token exclusively inside owner's ~/.fleet.
func (b *AssistantBridge) HandleOPToken(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
	if b == nil || b.Fleet == nil {
		return &core.FleetError{Msg: "fleet owner state unavailable", Status: http.StatusServiceUnavailable}
	}
	var req struct {
		Token string `json:"token"`
		Clear bool   `json:"clear"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		return err
	}
	tok := strings.TrimSpace(req.Token)
	if req.Clear {
		tok = ""
	} else if tok == "" {
		return &core.FleetError{Msg: "token or clear=true is required", Status: http.StatusBadRequest}
	}
	opPath := paths.OPServiceAccountTokenPath(b.Fleet.Root)
	if err := assistant.SaveOPToken(opPath, tok); err != nil {
		return err
	}
	binPath, hasToken, identity, err := b.opCheckFn(r.Context(), opPath)
	chk := assistant.DoctorCheck{
		Name:   "onepassword",
		Status: "ok",
		Detail: fmt.Sprintf("op authenticated (%s, %s)", cmp.Or(binPath, "op"), identity),
	}
	if err != nil {
		chk.Status = "warn"
		chk.Detail = err.Error()
		if !hasToken {
			chk.Hint = "Run `fleet assistant op-setup` to install a scoped OP_SERVICE_ACCOUNT_TOKEN on the lighthouse"
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": chk.Status == "ok", "check": chk})
	return nil
}

type decideApprovalRequest struct {
	Decision           string `json:"decision"`
	Approve            *bool  `json:"approve"`
	Scope              string `json:"scope"`
	Note               string `json:"note"`
	ExpectedRiskLevel  string `json:"expected_risk_level"`
	ExpectedArgsSHA256 string `json:"expected_args_sha256"`
	TrustEvent         bool   `json:"trust_event"`
	TrustEventScope    string `json:"trust_event_scope"`
}

func isNonTrustableApprovalRisk(riskLevel string) bool {
	switch strings.ToLower(strings.TrimSpace(riskLevel)) {
	case "hitl_policy", "host_exec", "host_acl_grant", "host_write", "lighthouse_spawn":
		return true
	default:
		return false
	}
}

func parseApprovalDecision(req decideApprovalRequest) (bool, error) {
	dec := strings.ToLower(strings.TrimSpace(req.Decision))
	if dec == "" && req.Approve != nil {
		if *req.Approve {
			dec = "approve"
		} else {
			dec = "deny"
		}
	}
	switch dec {
	case "approve", "approved":
		return true, nil
	case "deny", "denied":
		return false, nil
	default:
		return false, &core.FleetError{Msg: "decision must be approve or deny", Status: http.StatusBadRequest}
	}
}

func validatePendingApprovalForDecision(apr assistant.Approval, req decideApprovalRequest) error {
	if !strings.EqualFold(strings.TrimSpace(apr.Status), "pending") {
		return &core.FleetError{Msg: "approval is not pending", Status: http.StatusConflict}
	}
	if expRisk := strings.TrimSpace(req.ExpectedRiskLevel); expRisk != "" && !strings.EqualFold(expRisk, strings.TrimSpace(apr.RiskLevel)) {
		return &core.FleetError{Msg: "approval risk_level mismatch", Status: http.StatusConflict}
	}
	if expHash := strings.ToLower(strings.TrimSpace(req.ExpectedArgsSHA256)); expHash != "" {
		sum := sha256.Sum256([]byte(apr.ArgsJSON))
		gotHash := hex.EncodeToString(sum[:])
		if len(gotHash) != len(expHash) || subtle.ConstantTimeCompare([]byte(gotHash), []byte(expHash)) != 1 {
			return &core.FleetError{Msg: "approval args_sha256 mismatch", Status: http.StatusConflict}
		}
	}
	return nil
}

func (b *AssistantBridge) applyApprovalTrustEvent(
	apr assistant.Approval,
	approved bool,
	req decideApprovalRequest,
) ([]assistant.EventTrustRule, string, error) {
	if !req.TrustEvent {
		return nil, "", nil
	}
	if !approved {
		return nil, "", &core.FleetError{Msg: "trust_event requires approve decision", Status: http.StatusBadRequest}
	}
	if !apr.UntrustedTurn || len(apr.UntrustedEvents) == 0 {
		return nil, "", &core.FleetError{Msg: "approval has no untrusted event to trust", Status: http.StatusBadRequest}
	}
	if apr.WebOnlyApproval || isNonTrustableApprovalRisk(apr.RiskLevel) {
		return nil, "", &core.FleetError{Msg: "trust_event is not supported for this approval risk level", Status: http.StatusBadRequest}
	}
	normTrustScope, err := assistant.NormalizeTrustEventScope(req.TrustEventScope)
	if err != nil {
		return nil, "", &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
	}
	trustRules, err := assistant.BuildTrustRulesFromUntrustedRefs(
		apr.UntrustedEvents,
		normTrustScope,
		"trusted via HITL approval "+apr.ID,
	)
	if err != nil {
		return nil, "", &core.FleetError{Msg: err.Error(), Status: http.StatusBadRequest}
	}
	if len(trustRules) == 0 {
		return nil, "", &core.FleetError{Msg: "approval has no valid untrusted event to trust", Status: http.StatusBadRequest}
	}
	pctx := resolvePermissionContext(b.Fleet, b)
	if _, pErr := updateOwnerPolicy(pctx.policyDir, func(pol *assistant.OwnerPolicy) error {
		for _, rule := range trustRules {
			pol.EventTrust = assistant.UpsertEventTrustRule(pol.EventTrust, rule, false)
		}
		return nil
	}); pErr != nil {
		return nil, "", pErr
	}
	return trustRules, normTrustScope, nil
}

// HandleDecideApproval intercepts approval decisions on the owner daemon so host_exec and
// host_acl_grant approvals receive a 60s single-use owner HMAC ticket and are forced to once.
func (b *AssistantBridge) HandleDecideApproval(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
	if b == nil {
		return &core.FleetError{Msg: "assistant bridge unavailable", Status: http.StatusServiceUnavailable}
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		return &core.FleetError{Msg: "approval id is required", Status: http.StatusBadRequest}
	}
	var req decideApprovalRequest
	if err := readJSONBody(w, r, &req); err != nil {
		return err
	}
	approved, err := parseApprovalDecision(req)
	if err != nil {
		return err
	}
	scope := strings.TrimSpace(req.Scope)
	var ticket string

	var aprWrap struct {
		Approval assistant.Approval `json:"approval"`
	}
	if err := b.doJSON(r.Context(), http.MethodGet, "/internal/v1/approvals/"+url.PathEscape(id), nil, &aprWrap); err != nil {
		return err
	}
	if err := validatePendingApprovalForDecision(aprWrap.Approval, req); err != nil {
		return err
	}
	trustRules, normTrustScope, err := b.applyApprovalTrustEvent(aprWrap.Approval, approved, req)
	if err != nil {
		return err
	}
	if approved && (aprWrap.Approval.RiskLevel == "host_exec" || aprWrap.Approval.RiskLevel == "host_acl_grant") {
		if b.Signer == nil {
			return &core.FleetError{Msg: "approval ticket signer unavailable", Status: http.StatusServiceUnavailable}
		}
		ticket = b.Signer.Sign(aprWrap.Approval.ID, aprWrap.Approval.RiskLevel, aprWrap.Approval.ArgsJSON, 60*time.Second)
		scope = assistant.HostExecScopeOnce
	}

	payload := map[string]any{
		"approve":         approved,
		"scope":           scope,
		"note":            req.Note,
		"approval_ticket": ticket,
	}
	if req.TrustEvent {
		payload["trust_event"] = true
		payload["trust_event_scope"] = normTrustScope
	}
	var out map[string]any
	if err := b.doJSON(r.Context(), http.MethodPost, "/internal/v1/approvals/"+url.PathEscape(id)+"/decide", payload, &out); err != nil {
		return err
	}
	if len(trustRules) > 0 {
		if out == nil {
			out = map[string]any{}
		}
		out["trusted_rules"] = trustRules
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (b *AssistantBridge) doJSON(ctx context.Context, method, path string, in, out any) error {
	if b == nil || b.client == nil {
		return &core.FleetError{Msg: "assistant bridge unavailable", Status: http.StatusServiceUnavailable}
	}
	var bodyReader io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://assistant.local"+path, bodyReader)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Del(headerAssistantSocketToken)
	if b.socketToken != "" {
		req.Header.Set(headerAssistantSocketToken, b.socketToken)
	}
	req.Header.Set(headerCallerName, "local")
	req.Header.Set(headerCallerKind, "lighthouse")
	req.Header.Set(headerCallerGroup, "admin")
	req.Header.Set(headerCallerProfile, "personal")

	resp, err := b.client.Do(req)
	if err != nil {
		return &core.FleetError{Msg: fmt.Sprintf("assistant daemon unreachable: %v", err), Status: http.StatusServiceUnavailable}
	}
	defer func() { _ = resp.Body.Close() }()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var apiErr struct {
			Error  string `json:"error"`
			Status int    `json:"status"`
		}
		if json.Unmarshal(respBytes, &apiErr) == nil && apiErr.Error != "" {
			st := apiErr.Status
			if st == 0 {
				st = resp.StatusCode
			}
			return &core.FleetError{Msg: apiErr.Error, Status: st}
		}
		return &core.FleetError{Msg: strings.TrimSpace(string(respBytes)), Status: resp.StatusCode}
	}
	if out != nil && len(respBytes) > 0 {
		if err := json.Unmarshal(respBytes, out); err != nil {
			return fmt.Errorf("decode assistant response %s: %w", path, err)
		}
	}
	return nil
}

// Summary fetches the live assistant summary snapshot from assistant.sock.
func (b *AssistantBridge) Summary(ctx context.Context) (map[string]any, error) {
	var out map[string]any
	if err := b.doJSON(ctx, http.MethodGet, "/internal/v1/summary", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// NodeBundleResult holds the tag-filtered skill bundles and MCP tool catalog returned by assistant.sock.
type NodeBundleResult struct {
	Skills         []agents.SkillBundle      `json:"skills"`
	Tools          []agents.ToolCatalogEntry `json:"tools"`
	ExposedServers []string                  `json:"exposed_servers"`
}

// NodeBundle fetches tag-filtered skill bundles and MCP tool catalog from assistant.sock.
func (b *AssistantBridge) NodeBundle(ctx context.Context, tags []string, isPersonal bool) (NodeBundleResult, error) {
	q := url.Values{}
	if len(tags) > 0 {
		q.Set("tags", strings.Join(tags, ","))
	}
	if isPersonal {
		q.Set("personal", "true")
	} else {
		q.Set("personal", "false")
	}
	var out NodeBundleResult
	if err := b.doJSON(ctx, http.MethodGet, "/internal/v1/node-bundle?"+q.Encode(), nil, &out); err != nil {
		return NodeBundleResult{}, err
	}
	return out, nil
}

// AgentNotifyStates fetches configured proactive agent notify states from assistant.sock.
func (b *AssistantBridge) AgentNotifyStates(ctx context.Context) ([]string, error) {
	var out struct {
		States []string `json:"states"`
	}
	if err := b.doJSON(ctx, http.MethodGet, "/internal/v1/agent-notify-states", nil, &out); err != nil {
		return nil, err
	}
	return out.States, nil
}

// ListGrants lists all active topic/TTL domain grants across assistant channels.
func (b *AssistantBridge) ListGrants(ctx context.Context) ([]assistant.AuthGrant, error) {
	var out struct {
		Grants []assistant.AuthGrant `json:"grants"`
	}
	if err := b.doJSON(ctx, http.MethodGet, "/internal/v1/grants", nil, &out); err != nil {
		return nil, err
	}
	return out.Grants, nil
}

// RevokeGrant revokes a domain grant on assistant.sock.
func (b *AssistantBridge) RevokeGrant(ctx context.Context, channel, topicID, domain string) error {
	q := url.Values{}
	q.Set("channel", channel)
	q.Set("topic_id", topicID)
	q.Set("domain", domain)
	return b.doJSON(ctx, http.MethodDelete, "/internal/v1/grants?"+q.Encode(), nil, nil)
}

// SuggestEventTrust invokes the assistant's event-trust advisor over assistant.sock.
func (b *AssistantBridge) SuggestEventTrust(ctx context.Context, cats []events.ObservedEventCategory, rules []assistant.EventTrustRule) ([]assistant.EventTrustSuggestion, error) {
	var out struct {
		Suggestions []assistant.EventTrustSuggestion `json:"suggestions"`
	}
	payload := map[string]any{
		"categories": cats,
		"rules":      rules,
	}
	if err := b.doJSON(ctx, http.MethodPost, "/internal/v1/event-trust/suggest", payload, &out); err != nil {
		return nil, err
	}
	return out.Suggestions, nil
}

// PublishProgress forwards a zero-token session progress snapshot to assistant SSE subscribers.
func (b *AssistantBridge) PublishProgress(sess any) {
	if b == nil || sess == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = b.doJSON(ctx, http.MethodPost, "/internal/v1/notify/progress", sess, nil)
}

// PublishAttention forwards an attention update signal to assistant SSE subscribers.
func (b *AssistantBridge) PublishAttention(kind, sessionID, state string) {
	if b == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = b.doJSON(ctx, http.MethodPost, "/internal/v1/notify/attention", map[string]string{
		"kind":       kind,
		"session_id": sessionID,
		"state":      state,
	}, nil)
}

// ReloadPlugins notifies the isolated assistant daemon to refresh installed plugins, skills, and MCP servers.
func (b *AssistantBridge) ReloadPlugins(ctx context.Context) error {
	if b == nil {
		return nil
	}
	return b.doJSON(ctx, http.MethodPost, "/internal/v1/plugins/reload", struct{}{}, nil)
}

// LatestEventDecisions fetches best-effort latest decision provenance for rawEventIDs (returning nil if unavailable).
func (b *AssistantBridge) LatestEventDecisions(ctx context.Context, ids []int64) map[int64]assistant.EventDecision {
	if b == nil || len(ids) == 0 {
		return nil
	}
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		if id > 0 {
			parts = append(parts, fmt.Sprint(id))
		}
	}
	if len(parts) == 0 {
		return nil
	}
	callCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	var out struct {
		Decisions map[int64]assistant.EventDecision `json:"decisions"`
	}
	if err := b.doJSON(callCtx, http.MethodGet, "/v1/assistant/events/decisions?raw_event_ids="+url.QueryEscape(strings.Join(parts, ",")), nil, &out); err != nil {
		return nil
	}
	return out.Decisions
}

func registerAssistantProxyRoutes(
	mux *http.ServeMux,
	bridge *AssistantBridge,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	if bridge == nil {
		return
	}
	proxyAdmin := route(true, bridge.ProxyHTTP)
	mux.HandleFunc("GET /assistant-widget", route(true, func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		w.Header().Del("X-Frame-Options")
		return bridge.ProxyHTTP(w, r, caller)
	}))
	mux.HandleFunc("GET /v1/style-guide", route(false, bridge.ProxyHTTP))
	mux.HandleFunc("PUT /v1/style-guide", proxyAdmin)
	mux.HandleFunc("/v1/fleet/mcp/", route(false, bridge.ProxyHTTP))
	mux.HandleFunc("/v1/personal/", route(false, bridge.ProxyHTTP))

	// Owner-handled credential and HITL ticket-minting overrides.
	mux.HandleFunc("POST /v1/assistant/op-token", route(true, bridge.HandleOPToken))
	mux.HandleFunc("POST /v1/assistant/approvals/{id}/decide", route(true, bridge.HandleDecideApproval))

	// Explicit mobile-watch allowlist ahead of the admin-only catch-all.
	watchOrAdmin := route(false, func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		if !core.IsAdmin(caller) && !core.IsWatchDevice(caller) {
			return &core.FleetError{Msg: fmt.Sprintf("%s is not authorized for assistant route %s", caller.Name, r.URL.Path), Status: http.StatusForbidden}
		}
		return bridge.ProxyHTTP(w, r, caller)
	})
	for _, pat := range []string{
		"/v1/assistant/voice",
		"/v1/assistant/voice/",
		"/v1/assistant/approvals",
		"/v1/assistant/approvals/",
		"/v1/assistant/tts",
	} {
		mux.HandleFunc(pat, watchOrAdmin)
	}

	// All other /v1/assistant/* routes forward cleanly (SSE & multipart preserved) to assistant.sock.
	mux.HandleFunc("/v1/assistant/", proxyAdmin)
}
