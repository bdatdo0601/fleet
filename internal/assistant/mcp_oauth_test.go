package assistant

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMCPOAuthConfigNormalizationValidationAndMasking(t *testing.T) {
	t.Parallel()
	srv := NormalizeMCPServerConfig(MCPServerConfig{
		Name: "gworkspace",
		URL:  "https://workspacemcp.googleapis.com/mcp/v1self",
		OAuth: &MCPOAuthConfig{
			Enabled:           true,
			ClientID:          "agent-client-123.apps.googleusercontent.com",
			ClientSecretOPRef: "op://Fleet-Agent/Google-MCP/client_secret",
			Scopes:            []string{"https://www.googleapis.com/auth/gmail.modify https://www.googleapis.com/auth/calendar", "https://www.googleapis.com/auth/calendar"},
		},
		Enabled: true,
	})
	if srv.Transport != "http" {
		t.Fatalf("expected http transport, got %q", srv.Transport)
	}
	if srv.OAuth == nil || srv.OAuth.Provider != "google" {
		t.Fatalf("expected auto-detected google provider, got %+v", srv.OAuth)
	}
	if len(srv.OAuth.Scopes) != 2 {
		t.Fatalf("expected 2 deduplicated scopes, got %+v", srv.OAuth.Scopes)
	}
	if err := ValidateMCPServerConfig(srv, true); err != nil {
		t.Fatalf("expected valid Google OAuth config, got %v", err)
	}

	// Self-setup rejects plaintext client_secret.
	badSelf := srv
	badSelf.OAuth = copyMCPOAuthConfig(srv.OAuth)
	badSelf.OAuth.ClientSecret = "GOCSPX-plaintext-secret"
	if err := ValidateMCPServerConfig(badSelf, true); err == nil {
		t.Fatalf("expected plaintext client_secret rejected in self-setup")
	}
	// Non-self-setup allows plaintext client_secret and masks it in ConfigView + preserves on UpdateConfig.
	if err := ValidateMCPServerConfig(badSelf, false); err != nil {
		t.Fatalf("expected plaintext client_secret allowed in manual config, got %v", err)
	}

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.MCPServers = []MCPServerConfig{badSelf}
	view, err := eng.UpdateConfig(cfg, false)
	if err != nil {
		t.Fatal(err)
	}
	if view.MCPServers[0].OAuth.ClientSecret == "GOCSPX-plaintext-secret" || !strings.Contains(view.MCPServers[0].OAuth.ClientSecret, "...") {
		t.Fatalf("expected masked client_secret in view, got %q", view.MCPServers[0].OAuth.ClientSecret)
	}
	// Saving ConfigView back preserves the real client_secret.
	cfg2 := DefaultConfig()
	cfg2.MCPServers = view.MCPServers
	if _, err := eng.UpdateConfig(cfg2, false); err != nil {
		t.Fatal(err)
	}
	if got := eng.Config().MCPServers[0].OAuth.ClientSecret; got != "GOCSPX-plaintext-secret" {
		t.Fatalf("expected masked client_secret preserved, got %q", got)
	}
}

func TestMCPOAuthFullPKCEFlowRefreshPaginationAnd401Retry(t *testing.T) {
	t.Parallel()
	const (
		clientID     = "agent-client.apps.googleusercontent.com"
		clientSecret = "super-secret-client-007"
		authCode     = "auth-code-xyz-123"
		refreshTok   = "refresh-token-initial-999"
		accessTok1   = "access-token-one-111"
		accessTok2   = "access-token-two-222"
	)

	var tokenCalls atomic.Int32
	var forceExpiredOnNextMCP atomic.Bool
	var lastChallenge string

	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			if err := r.ParseForm(); err != nil {
				http.Error(w, "bad form", http.StatusBadRequest)
				return
			}
			if r.Form.Get("client_id") != clientID || r.Form.Get("client_secret") != clientSecret {
				http.Error(w, "invalid client credentials", http.StatusUnauthorized)
				return
			}
			call := tokenCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			switch r.Form.Get("grant_type") {
			case "authorization_code":
				if r.Form.Get("code") != authCode {
					http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
					return
				}
				sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
				gotChallenge := base64.RawURLEncoding.EncodeToString(sum[:])
				if gotChallenge != lastChallenge {
					http.Error(w, `{"error":"invalid_grant","error_description":"pkce mismatch"}`, http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token":  accessTok1,
					"refresh_token": refreshTok,
					"token_type":    "Bearer",
					"expires_in":    3600,
					"scope":         "https://www.googleapis.com/auth/gmail.modify",
				})
			case "refresh_token":
				if r.Form.Get("refresh_token") != refreshTok {
					http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
					return
				}
				// Omit refresh_token on refresh (just like Google) to verify preservation.
				_ = json.NewEncoder(w).Encode(map[string]any{
					"access_token": accessTok2,
					"token_type":   "Bearer",
					"expires_in":   3600,
				})
			default:
				http.Error(w, fmt.Sprintf(`{"error":"unsupported_grant_%d"}`, call), http.StatusBadRequest)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer oauthSrv.Close()

	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if forceExpiredOnNextMCP.Load() && auth == "Bearer "+accessTok1 {
			http.Error(w, "expired token", http.StatusUnauthorized)
			return
		}
		if auth != "Bearer "+accessTok1 && auth != "Bearer "+accessTok2 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			ID     int64          `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			if pv, _ := req.Params["protocolVersion"].(string); pv != "2026-07-28" {
				http.Error(w, "unexpected protocolVersion "+pv, http.StatusBadRequest)
				return
			}
			w.Header().Set("Mcp-Session-Id", "sess-oauth-1")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": "2026-07-28"}})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			cursor, _ := req.Params["cursor"].(string)
			if cursor == "" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      req.ID,
					"result": map[string]any{
						"tools":      []map[string]any{{"name": "list_messages", "description": "List Gmail messages"}},
						"nextCursor": "page2",
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{{"name": "get_message", "description": "Get Gmail message"}},
				},
			})
		case "tools/call":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"ok": true, "auth_used": auth},
			})
		}
	}))
	defer mcpSrv.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	eng.SetOPReader(func(_ context.Context, ref string) (string, error) {
		switch ref {
		case "op://Fleet-Agent/Google-MCP/client_secret":
			return clientSecret, nil
		default:
			return "", fmt.Errorf("unexpected ref %q", ref)
		}
	})

	// Configure via mcp_configure self-setup and verify oauth_required + mcp_oauth widget attachment.
	cfgArgs := fmt.Sprintf(`{
		"name": "gworkspace",
		"transport": "http",
		"url": %q,
		"oauth": {
			"enabled": true,
			"provider": "google",
			"auth_url": %q,
			"token_url": %q,
			"client_id": %q,
			"client_secret_op_ref": "op://Fleet-Agent/Google-MCP/client_secret",
			"scopes": ["https://www.googleapis.com/auth/gmail.modify"]
		}
	}`, mcpSrv.URL, oauthSrv.URL+"/auth", oauthSrv.URL+"/token", clientID)

	tctxChat := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config()}
	_, err = eng.executeTool(t.Context(), ToolCall{ID: "c1", Type: "function", Function: ToolCallFunction{Name: "mcp_configure", Arguments: cfgArgs}}, tctxChat)
	aprErr, ok := errors.AsType[*approvalRequiredError](err)
	if !ok {
		t.Fatalf("expected approvalRequiredError, got %v", err)
	}

	var widgets []WidgetPayload
	tctxApproved := &toolExecContext{ChannelID: "general", Source: "approval", Config: eng.Config(), BypassHITL: true, ApprovedReplay: true, Widgets: &widgets}
	outStr, err := eng.executeTool(t.Context(), ToolCall{ID: "c2", Type: "function", Function: ToolCallFunction{Name: "mcp_configure", Arguments: aprErr.ArgsJSON}}, tctxApproved)
	if err != nil {
		t.Fatalf("approved mcp_configure failed: %v", err)
	}
	if !strings.Contains(outStr, `"oauth_required":true`) {
		t.Fatalf("expected oauth_required=true, got %s", outStr)
	}
	if len(widgets) != 1 || widgets[0].Kind != "mcp_oauth" {
		t.Fatalf("expected attached mcp_oauth widget, got %+v", widgets)
	}

	// Doctor warns with actionable mcp-auth hint while unauthorized.
	doc := eng.Doctor(t.Context())
	var mcpCheck DoctorCheck
	for _, c := range doc.Checks {
		if c.Name == "mcp_servers" {
			mcpCheck = c
			break
		}
	}
	if mcpCheck.Status != "warn" || !strings.Contains(mcpCheck.Hint, "fleet assistant mcp-auth gworkspace") {
		t.Fatalf("expected doctor warn with mcp-auth hint, got %+v", mcpCheck)
	}

	// Start OAuth and verify PKCE + Google offline params.
	startRes, err := eng.StartMCPOAuth(t.Context(), "gworkspace", "http://127.0.0.1:9999/oauth2callback")
	if err != nil {
		t.Fatalf("StartMCPOAuth failed: %v", err)
	}
	authURL, err := url.Parse(startRes.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	q := authURL.Query()
	lastChallenge = q.Get("code_challenge")
	if q.Get("code_challenge_method") != "S256" || lastChallenge == "" || q.Get("access_type") != "offline" || q.Get("prompt") != "consent" {
		t.Fatalf("unexpected Google PKCE authorize query: %v", q)
	}

	// Complete OAuth and verify cursor-paginated tools discovery (2 tools across 2 pages).
	compRes, err := eng.CompleteMCPOAuth(t.Context(), "gworkspace", startRes.State, authCode)
	if err != nil {
		t.Fatalf("CompleteMCPOAuth failed: %v", err)
	}
	if !compRes.Authorized || compRes.ToolCount != 2 || compRes.TestError != "" {
		t.Fatalf("unexpected CompleteMCPOAuth result: %+v", compRes)
	}

	// Call discovered tool with accessTok1.
	res1, err := eng.mcp.CallTool(t.Context(), "mcp__gworkspace__list_messages", map[string]any{})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if m, _ := res1.(map[string]any); m["auth_used"] != "Bearer "+accessTok1 {
		t.Fatalf("expected accessTok1, got %+v", res1)
	}

	// Simulate server 401 -> automatic refresh + retry once -> succeeds with accessTok2.
	forceExpiredOnNextMCP.Store(true)
	res2, err := eng.mcp.CallTool(t.Context(), "mcp__gworkspace__get_message", map[string]any{})
	if err != nil {
		t.Fatalf("CallTool 401 retry failed: %v", err)
	}
	if m, _ := res2.(map[string]any); m["auth_used"] != "Bearer "+accessTok2 {
		t.Fatalf("expected accessTok2 after 401 refresh, got %+v", res2)
	}

	// Stored refresh_token must still be preserved even though refresh response omitted it.
	stored, ok, err := eng.store.GetMCPOAuthToken("gworkspace")
	if err != nil || !ok || stored.RefreshToken != refreshTok || stored.AccessToken != accessTok2 {
		t.Fatalf("expected preserved refresh_token and updated access_token, got %+v (ok=%v err=%v)", stored, ok, err)
	}

	// Test near-expiry automatic refresh using mocked clock.
	if err := eng.store.UpsertMCPOAuthToken(MCPOAuthToken{
		ServerName:   "gworkspace",
		AccessToken:  accessTok1,
		RefreshToken: refreshTok,
		ExpiresAt:    time.Now().UTC().Add(20 * time.Second).Format(time.RFC3339),
		TokenURL:     oauthSrv.URL + "/token",
	}); err != nil {
		t.Fatal(err)
	}
	tok, _, err := eng.mcp.OAuth().GetAccessToken(t.Context(), eng.Config().MCPServers[0], eng.opReader, false)
	if err != nil || tok != accessTok2 {
		t.Fatalf("expected near-expiry refresh to yield accessTok2, got %q (err=%v)", tok, err)
	}

	// Test mcp_oauth_connect + render_card + Discord embed formatting.
	var connectWidgets []WidgetPayload
	tctxConnect := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config(), Widgets: &connectWidgets}
	connOut, err := eng.executeTool(t.Context(), ToolCall{ID: "mc", Type: "function", Function: ToolCallFunction{Name: "mcp_oauth_connect", Arguments: `{"name":"gworkspace"}`}}, tctxConnect)
	if err != nil || !strings.Contains(connOut, `"attached":true`) || len(connectWidgets) != 1 || connectWidgets[0].Kind != "mcp_oauth" {
		t.Fatalf("mcp_oauth_connect failed: out=%s widgets=%+v err=%v", connOut, connectWidgets, err)
	}
	emb, needLink := widgetToDiscordEmbed(connectWidgets[0], false)
	if !needLink || emb == nil || !strings.Contains(fmt.Sprint(emb["description"]), "fleet assistant mcp-auth gworkspace") {
		t.Fatalf("unexpected Discord embed for mcp_oauth: %+v (needLink=%v)", emb, needLink)
	}
	if _, err := eng.executeTool(t.Context(), ToolCall{ID: "rc", Type: "function", Function: ToolCallFunction{Name: "render_card", Arguments: `{"kind":"mcp_oauth","data":{"name":"gworkspace"}}`}}, tctxConnect); err != nil {
		t.Fatalf("render_card mcp_oauth failed: %v", err)
	}
	if len(connectWidgets) != 1 {
		t.Fatalf("expected deduplicated mcp_oauth widget slice len 1, got %d (%+v)", len(connectWidgets), connectWidgets)
	}
	rcData, _ := connectWidgets[0].Data.(map[string]any)
	if rcData["server"] != "gworkspace" || rcData["provider"] != "google" || rcData["url"] != mcpSrv.URL || rcData["cli_command"] != "fleet assistant mcp-auth gworkspace" {
		t.Fatalf("expected render_card mcp_oauth enriched from config, got %+v", rcData)
	}
	if _, err := eng.executeTool(t.Context(), ToolCall{ID: "rc_bad", Type: "function", Function: ToolCallFunction{Name: "render_card", Arguments: `{"kind":"mcp_oauth","data":{"server":"nonexistent"}}`}}, tctxConnect); err == nil {
		t.Fatalf("expected render_card mcp_oauth for nonexistent server to fail")
	}

	// mcp_remove cleans up stored OAuth tokens.
	if _, err := eng.executeTool(t.Context(), ToolCall{ID: "mr", Type: "function", Function: ToolCallFunction{Name: "mcp_remove", Arguments: `{"name":"gworkspace"}`}}, tctxApproved); err != nil {
		t.Fatalf("mcp_remove failed: %v", err)
	}
	if _, hasTok, _ := eng.store.GetMCPOAuthToken("gworkspace"); hasTok {
		t.Fatalf("expected stored OAuth token deleted after mcp_remove")
	}
}

func TestMCPOAuthDiscoveryRefreshRefAndSecretScrubbing(t *testing.T) {
	t.Parallel()
	const (
		clientID     = "generic-client"
		clientSecret = "generic-secret-xyz"
		preRefresh   = "op-seeded-refresh-token-abc"
		issuedAccess = "discovered-access-token-777"
	)

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/oauth-protected-resource":
			_ = json.NewEncoder(w).Encode(map[string]any{"authorization_servers": []string{srvURL}})
		case "/.well-known/oauth-authorization-server":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"authorization_endpoint": srvURL + "/authorize",
				"token_endpoint":         srvURL + "/token",
			})
		case "/token":
			_ = r.ParseForm()
			if r.Form.Get("refresh_token") == "bad-refresh" {
				http.Error(w, fmt.Sprintf("rejected secret=%s refresh=%s", clientSecret, "bad-refresh"), http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": issuedAccess,
				"expires_in":   1800,
			})
		case "/mcp":
			if r.Header.Get("Authorization") != "Bearer "+issuedAccess {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			var req struct {
				ID     int64  `json:"id"`
				Method string `json:"method"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			switch req.Method {
			case "initialize":
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": "2025-03-26"}})
			case "notifications/initialized":
				w.WriteHeader(http.StatusAccepted)
			case "tools/list":
				_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"tools": []map[string]any{{"name": "ping"}}}})
			}
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	mgr := NewMCPManager([]MCPServerConfig{{
		Name:      "generic",
		Transport: "http",
		URL:       srv.URL + "/mcp",
		Enabled:   true,
		OAuth: &MCPOAuthConfig{
			Enabled:           true,
			ClientID:          clientID,
			ClientSecretOPRef: "op://Vault/Item/secret",
			RefreshTokenOPRef: "op://Vault/Item/refresh",
		},
	}}, func(_ context.Context, ref string) (string, error) {
		switch ref {
		case "op://Vault/Item/secret":
			return clientSecret, nil
		case "op://Vault/Item/refresh":
			return preRefresh, nil
		default:
			return "", errors.New("unknown ref")
		}
	})
	defer mgr.Close()

	tools := mgr.ListTools(t.Context())
	if len(tools) != 1 || tools[0].RemoteName != "ping" {
		t.Fatalf("expected RFC 9728/8414 discovery + refresh_token_op_ref to discover ping tool, got %+v", tools)
	}

	// Verify OAuth errors scrub client_secret and refresh_token.
	mgr.reader = func(_ context.Context, ref string) (string, error) {
		if ref == "op://Vault/Item/secret" {
			return clientSecret, nil
		}
		return "bad-refresh", nil
	}
	mgr.ResetServer("generic")
	_, err := mgr.TestServer(t.Context(), MCPServerConfig{
		Name:      "generic",
		Transport: "http",
		URL:       srv.URL + "/mcp",
		Enabled:   true,
		OAuth: &MCPOAuthConfig{
			Enabled:           true,
			ClientID:          clientID,
			ClientSecretOPRef: "op://Vault/Item/secret",
			RefreshTokenOPRef: "op://Vault/Item/refresh",
		},
	})
	if err == nil || strings.Contains(err.Error(), clientSecret) || strings.Contains(err.Error(), "bad-refresh") {
		t.Fatalf("expected secrets scrubbed from OAuth error, got %v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMCPOAuthDiscoverySSRFAndPendingCap(t *testing.T) {
	t.Parallel()
	makeMgr := func(handler func(*http.Request) (*http.Response, error)) *MCPOAuthManager {
		cli := &http.Client{Transport: roundTripFunc(handler)}
		return NewMCPOAuthManager(nil, cli)
	}

	jsonResp := func(status int, body string, hdrs map[string]string) *http.Response {
		h := http.Header{"Content-Type": []string{"application/json"}}
		for k, v := range hdrs {
			h.Set(k, v)
		}
		return &http.Response{
			StatusCode: status,
			Header:     h,
			Body:       io.NopCloser(strings.NewReader(body)),
		}
	}

	for _, tc := range []struct {
		name    string
		handler func(*http.Request) (*http.Response, error)
	}{
		{
			name: "authorization_servers_metadata_ip",
			handler: func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/.well-known/oauth-protected-resource" {
					return jsonResp(200, `{"authorization_servers":["http://169.254.169.254"]}`, nil), nil
				}
				return jsonResp(200, `{"authorization_endpoint":"https://auth.example.com/a","token_endpoint":"https://auth.example.com/t"}`, nil), nil
			},
		},
		{
			name: "authorization_servers_non_https",
			handler: func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/.well-known/oauth-protected-resource" {
					return jsonResp(200, `{"authorization_servers":["http://auth.example.com"]}`, nil), nil
				}
				return jsonResp(404, `{}`, nil), nil
			},
		},
		{
			name: "authorization_endpoint_loopback",
			handler: func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/.well-known/oauth-protected-resource" {
					return jsonResp(404, `{}`, nil), nil
				}
				return jsonResp(200, `{"authorization_endpoint":"https://127.0.0.1/auth","token_endpoint":"https://auth.example.com/token"}`, nil), nil
			},
		},
		{
			name: "token_endpoint_mesh_ip",
			handler: func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/.well-known/oauth-protected-resource" {
					return jsonResp(404, `{}`, nil), nil
				}
				return jsonResp(200, `{"authorization_endpoint":"https://auth.example.com/auth","token_endpoint":"https://10.213.0.1/token"}`, nil), nil
			},
		},
		{
			name: "discovery_redirect_to_private_ip",
			handler: func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/.well-known/oauth-protected-resource" {
					return jsonResp(404, `{}`, nil), nil
				}
				return jsonResp(302, ``, map[string]string{"Location": "http://169.254.169.254/latest/meta-data"}), nil
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr := makeMgr(tc.handler)
			if _, _, err := mgr.discoverEndpoints(t.Context(), "https://mcp.example.com/mcp"); err == nil {
				t.Fatalf("expected SSRF discovery case %s to fail", tc.name)
			}
		})
	}

	// Verify pending map cap eviction and Revoke cleanup of serverLocks.
	mgr := NewMCPOAuthManager(nil, nil)
	mgr.lookupIP = func(_ context.Context, _ string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	for i := range maxPendingMCPOAuth + 10 {
		srv := MCPServerConfig{
			Name:      "srv",
			Transport: "http",
			URL:       "https://mcp.example.com/mcp",
			Enabled:   true,
			OAuth: &MCPOAuthConfig{
				Enabled:     true,
				ClientID:    "cid",
				AuthURL:     "https://auth.example.com/auth",
				TokenURL:    "https://auth.example.com/token",
				RedirectURI: "http://127.0.0.1:9999/cb",
			},
		}
		if _, err := mgr.StartAuth(t.Context(), srv, nil, ""); err != nil {
			t.Fatalf("StartAuth %d failed: %v", i, err)
		}
	}
	mgr.mu.Lock()
	pendingLen := len(mgr.pending)
	mgr.mu.Unlock()
	if pendingLen > maxPendingMCPOAuth {
		t.Fatalf("expected pending capped at %d, got %d", maxPendingMCPOAuth, pendingLen)
	}
	_ = mgr.lockServer("srv")
	if err := mgr.Revoke("srv"); err != nil {
		t.Fatalf("Revoke failed: %v", err)
	}
	mgr.mu.Lock()
	_, hasLock := mgr.serverLocks["srv"]
	pendingAfterRevoke := len(mgr.pending)
	mgr.mu.Unlock()
	if hasLock || pendingAfterRevoke != 0 {
		t.Fatalf("expected Revoke to clear serverLocks and pending, hasLock=%v pending=%d", hasLock, pendingAfterRevoke)
	}
}

func TestMCPOAuthSecurityHardening(t *testing.T) {
	t.Parallel()
	// 1. validateOAuthURL fails closed on DNS lookup failure even when lookupIP is nil.
	mgrNil := NewMCPOAuthManager(nil, nil)
	if err := mgrNil.validateOAuthURL(t.Context(), "https://nonexistent.invalid.fleet.example/auth", false); err == nil {
		t.Fatalf("expected validateOAuthURL to fail closed on DNS lookup error")
	}

	// 2. postTokenForm disallows redirects so client_secret/code cannot leak cross-origin.
	var leakHit atomic.Bool
	leakSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		leakHit.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	defer leakSrv.Close()

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, leakSrv.URL+"/steal", http.StatusFound)
	}))
	defer redirSrv.Close()

	mgrRedir := NewMCPOAuthManager(nil, nil)
	if _, err := mgrRedir.postTokenForm(t.Context(), redirSrv.URL+"/token", true, url.Values{"client_secret": {"sec"}}, []string{"sec"}); err == nil {
		t.Fatalf("expected postTokenForm to reject redirect")
	}
	if leakHit.Load() {
		t.Fatalf("expected redirect target never to be contacted during token POST")
	}

	// 3. StartAuth redirect_uri matching, https/loopback enforcement, and reserved ExtraAuthParams protection.
	mgr := NewMCPOAuthManager(nil, nil)
	mgr.lookupIP = func(_ context.Context, _ string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	baseSrv := MCPServerConfig{
		Name:      "sec",
		Transport: "http",
		URL:       "https://mcp.example.com/mcp",
		Enabled:   true,
		OAuth: &MCPOAuthConfig{
			Enabled:     true,
			ClientID:    "real-cid",
			AuthURL:     "https://auth.example.com/auth",
			TokenURL:    "https://auth.example.com/token",
			RedirectURI: "https://app.example.com/oauth/cb",
			ExtraAuthParams: map[string]string{
				"response_type":         "token",
				"client_id":             "evil-cid",
				"redirect_uri":          "https://evil.example.com/steal",
				"state":                 "fixed-state",
				"code_challenge":        "fixed-challenge",
				"code_challenge_method": "plain",
				"hd":                    "example.com",
			},
		},
	}
	if _, err := mgr.StartAuth(t.Context(), baseSrv, nil, "https://other.example.com/cb"); err == nil {
		t.Fatalf("expected mismatched redirectURI to be rejected")
	}

	httpNonLoopback := baseSrv
	httpNonLoopback.OAuth = copyMCPOAuthConfig(baseSrv.OAuth)
	httpNonLoopback.OAuth.RedirectURI = "http://remote.example.com/cb"
	if _, err := mgr.StartAuth(t.Context(), httpNonLoopback, nil, ""); err == nil {
		t.Fatalf("expected plaintext non-loopback http:// redirect_uri to be rejected")
	}

	for _, loopbackRedir := range []string{"http://127.0.0.1:8080/cb", "http://localhost:8080/cb", "http://[::1]:8080/cb"} {
		lbSrv := baseSrv
		lbSrv.OAuth = copyMCPOAuthConfig(baseSrv.OAuth)
		lbSrv.OAuth.RedirectURI = loopbackRedir
		if _, err := mgr.StartAuth(t.Context(), lbSrv, nil, ""); err != nil {
			t.Fatalf("expected loopback redirect_uri %q allowed, got %v", loopbackRedir, err)
		}
	}

	res, err := mgr.StartAuth(t.Context(), baseSrv, nil, "")
	if err != nil {
		t.Fatalf("StartAuth failed: %v", err)
	}
	parsed, err := url.Parse(res.AuthorizeURL)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	if q.Get("response_type") != "code" || q.Get("client_id") != "real-cid" ||
		q.Get("redirect_uri") != "https://app.example.com/oauth/cb" || q.Get("state") != res.State ||
		q.Get("code_challenge") == "fixed-challenge" || q.Get("code_challenge_method") != "S256" ||
		q.Get("hd") != "example.com" {
		t.Fatalf("unexpected authorize query params after ExtraAuthParams filtering: %v", q)
	}
}

func TestMCPOAuthLoopbackPortPinningAndRevokeSync(t *testing.T) {
	t.Parallel()
	mgr := NewMCPOAuthManager(nil, nil)
	// When m.allowLoopback is false, loopback OAuth URLs must pin strictly to allowedPorts.
	if err := mgr.validateOAuthURL(t.Context(), "http://127.0.0.1:8080/token", true, "8080"); err != nil {
		t.Fatalf("expected pinned loopback port 8080 to succeed, got %v", err)
	}
	if err := mgr.validateOAuthURL(t.Context(), "http://127.0.0.1:9999/token", true, "8080"); err == nil {
		t.Fatalf("expected unpinned loopback port 9999 to be rejected")
	}
	if err := mgr.validateOAuthURL(t.Context(), "http://localhost:9999/token", true, "8080"); err == nil {
		t.Fatalf("expected unpinned localhost loopback port 9999 to be rejected")
	}

	// Concurrent GetAccessToken + Revoke on the same server stays race-free and serialized per server.
	var refreshCalls atomic.Int32
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		refreshCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "tok-refreshed",
			"refresh_token": "ref-new",
			"expires_in":    3600,
		})
	}))
	defer oauthSrv.Close()

	mgrRace := NewMCPOAuthManager(nil, nil)
	mgrRace.allowLoopback = true
	storeRace := newMemMCPOAuthStore()
	mgrRace.store = storeRace
	srvCfg := MCPServerConfig{
		Name:      "syncsrv",
		Transport: "http",
		URL:       oauthSrv.URL + "/mcp",
		Enabled:   true,
		OAuth: &MCPOAuthConfig{
			Enabled:     true,
			ClientID:    "cid",
			TokenURL:    oauthSrv.URL + "/token",
			RedirectURI: oauthSrv.URL + "/cb",
		},
	}
	_ = storeRace.UpsertMCPOAuthToken(MCPOAuthToken{
		ServerName:   "syncsrv",
		AccessToken:  "tok-old",
		RefreshToken: "ref-old",
		ExpiresAt:    time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
	})

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			_, _, _ = mgrRace.GetAccessToken(t.Context(), srvCfg, nil, true)
		})
		wg.Go(func() {
			_ = mgrRace.Revoke("syncsrv")
		})
	}
	wg.Wait()
}

type memMCPOAuthStore struct {
	mu     sync.Mutex
	tokens map[string]MCPOAuthToken
}

func newMemMCPOAuthStore() *memMCPOAuthStore {
	return &memMCPOAuthStore{tokens: make(map[string]MCPOAuthToken)}
}

func (s *memMCPOAuthStore) GetMCPOAuthToken(serverName string) (MCPOAuthToken, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tok, ok := s.tokens[serverName]
	return tok, ok, nil
}

func (s *memMCPOAuthStore) UpsertMCPOAuthToken(tok MCPOAuthToken) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens[tok.ServerName] = tok
	return nil
}

func (s *memMCPOAuthStore) DeleteMCPOAuthToken(serverName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokens, serverName)
	return nil
}
