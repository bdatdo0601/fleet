package assistant

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCredentialHTTPWithOAuthAndSandboxStaging(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	seenTokens := []string{}
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		mu.Lock()
		seenTokens = append(seenTokens, auth)
		mu.Unlock()
		switch r.URL.Path {
		case "/gmail/v1/users/me/messages/m1/attachments/att1":
			if auth == "Bearer expired-tok" {
				http.Error(w, "unauthorized expired-tok", http.StatusUnauthorized)
				return
			}
			pdfBytes := []byte("%PDF-1.4\nCSC Invoice 127.75\n")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"size": len(pdfBytes),
				"data": base64.RawURLEncoding.EncodeToString(pdfBytes),
			})
		case "/raw/chart.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(makeTestPNGBytes(t, 10, 10))
		default:
			http.NotFound(w, r)
		}
	}))
	defer apiSrv.Close()

	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "fresh-tok-999",
			"refresh_token": "ref-tok-123",
			"token_type":    "Bearer",
			"expires_in":    3600,
		})
	}))
	defer tokenSrv.Close()

	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	eng.credHTTPClient = apiSrv.Client()
	eng.mcp.OAuth().SetHTTPClient(tokenSrv.Client())
	eng.mcp.OAuth().allowLoopback = true

	cfg := eng.Config()
	cfg.Enabled = true
	cfg.Sandbox.Enabled = true
	cfg.MCPServers = []MCPServerConfig{{
		Name:           "google-gmail",
		Transport:      "http",
		URL:            apiSrv.URL + "/mcp",
		Enabled:        true,
		ApprovalPolicy: MCPApprovalPolicyWritesOnly,
		OAuth: &MCPOAuthConfig{
			Enabled:  true,
			ClientID: "cid",
			TokenURL: tokenSrv.URL + "/token",
		},
	}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	if err := eng.store.UpsertMCPOAuthToken(MCPOAuthToken{
		ServerName:   "google-gmail",
		AccessToken:  "expired-tok",
		RefreshToken: "ref-tok-123",
		TokenURL:     tokenSrv.URL + "/token",
		ExpiresAt:    time.Now().UTC().Add(1 * time.Hour).Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}

	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config()}

	// 1. GET with oauth_server + decode_json_base64_field + save_to_sandbox auto-allows under writes_only,
	//    refreshes on 401, and writes decoded PDF to /work/in/csc.pdf.
	raw, err := eng.executeTool(t.Context(), ToolCall{
		ID: "h1", Type: "function",
		Function: ToolCallFunction{
			Name:      "http_request_with_credential",
			Arguments: `{"oauth_server":"google-gmail","url":"` + apiSrv.URL + `/gmail/v1/users/me/messages/m1/attachments/att1","save_to_sandbox":"in/csc.pdf","decode_json_base64_field":"data"}`,
		},
	}, tctx)
	if err != nil {
		t.Fatalf("http_request_with_credential OAuth Gmail attachment failed: %v", err)
	}
	if !strings.Contains(raw, `"sandbox_path":"/work/in/csc.pdf"`) || !strings.Contains(raw, `"mime_type":"application/pdf"`) {
		t.Fatalf("unexpected tool result: %s", raw)
	}
	workDir, _ := eng.sandbox.WorkDir("general")
	savedPDF, err := os.ReadFile(filepath.Join(workDir, "in", "csc.pdf"))
	if err != nil || !strings.Contains(string(savedPDF), "CSC Invoice 127.75") {
		t.Fatalf("expected decoded PDF on disk, got %q err=%v", string(savedPDF), err)
	}
	mu.Lock()
	if len(seenTokens) != 2 || seenTokens[0] != "Bearer expired-tok" || seenTokens[1] != "Bearer fresh-tok-999" {
		mu.Unlock()
		t.Fatalf("expected 401 refresh retry sequence, got %v", seenTokens)
	}
	mu.Unlock()

	// 2. Raw binary image save without decode_json_base64_field.
	rawImg, err := eng.executeTool(t.Context(), ToolCall{
		ID: "h2", Type: "function",
		Function: ToolCallFunction{
			Name:      "http_request_with_credential",
			Arguments: `{"oauth_server":"google-gmail","url":"` + apiSrv.URL + `/raw/chart.png","save_to_sandbox":"chart.png"}`,
		},
	}, tctx)
	if err != nil || !strings.Contains(rawImg, `"sandbox_path":"/work/in/chart.png"`) || !strings.Contains(rawImg, `"is_image":true`) {
		t.Fatalf("unexpected raw image save result: %s err=%v", rawImg, err)
	}

	// 3. POST under writes_only requires HITL approval.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "h3", Type: "function",
		Function: ToolCallFunction{
			Name:      "http_request_with_credential",
			Arguments: `{"oauth_server":"google-gmail","method":"POST","url":"` + apiSrv.URL + `/gmail/v1/users/me/messages/send"}`,
		},
	}, tctx); !isApprovalErr(err) {
		t.Fatalf("expected POST under writes_only to require approval, got %v", err)
	}

	// 4. Non-allowlisted host is rejected.
	if _, err := eng.executeTool(t.Context(), ToolCall{
		ID: "h4", Type: "function",
		Function: ToolCallFunction{
			Name:      "http_request_with_credential",
			Arguments: `{"oauth_server":"google-gmail","url":"https://evil.example.com/steal"}`,
		},
	}, tctx); err == nil || !strings.Contains(err.Error(), "allowlisted") {
		t.Fatalf("expected host allowlist rejection, got %v", err)
	}
}

func TestCredentialSecurityOPRefMismatchAndPlainHTTP(t *testing.T) {
	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeOP := filepath.Join(binDir, "op")
	script := `#!/bin/sh
cat <<'EOF'
{
  "id": "item-1",
  "title": "GitHub",
  "vault": {"id": "v1", "name": "Personal"},
  "urls": [{"href": "https://api.github.com", "primary": true}],
  "fields": [{"label": "token", "reference": "op://Personal/GitHub/token"}]
}
EOF
`
	if err := os.WriteFile(fakeOP, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("OP_SERVICE_ACCOUNT_TOKEN", "ops_test_fake")

	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	// 1. op_ref pointing to another 1Password item than meta.Fields[].Reference must fail with 403.
	tctx := &toolExecContext{ChannelID: "general", Source: "chat", BypassHITL: true, Config: eng.Config()}
	_, err = eng.prepareOPRefCredentialRequest(
		t.Context(),
		"op://Private/OtherItem/secret",
		map[string]any{"item": "GitHub"},
		`{}`,
		CredentialHTTPRequest{Method: http.MethodGet, URL: "https://api.github.com/user"},
		tctx,
	)
	if err == nil || !strings.Contains(err.Error(), "does not belong to the specified 1Password item") {
		t.Fatalf("expected op_ref mismatch 403 error, got %v", err)
	}

	// 2. Plain HTTP for non-loopback target is rejected in ExecuteCredentialHTTPBytes.
	_, _, err = ExecuteCredentialHTTPBytes(t.Context(), eng.Config(), NewOPReader(eng.opTokenPath), nil, CredentialHTTPRequest{
		Method:       http.MethodGet,
		URL:          "http://api.github.com/user",
		OPRef:        "op://Personal/GitHub/token",
		AllowedHosts: []string{"api.github.com"},
	})
	if err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("expected HTTPS requirement error on plain http URL, got %v", err)
	}
}
