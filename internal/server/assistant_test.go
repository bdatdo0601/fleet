package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestAssistantRoutesSecurityAndFlow(t *testing.T) {
	t.Parallel()
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chat/completions" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Fleet assistant ready.\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}],\"usage\":{\"prompt_tokens\":200,\"completion_tokens\":6,\"cost\":0.0001}}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer mockLLM.Close()

	f, eng, bridge, srv, tmp := setupTestAssistantServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")

	// Start assistant worker for this test.
	eng.Start(t.Context())
	defer eng.Stop()

	cfg := assistant.DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-or-test"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	vSeed, err := eng.Vault()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vSeed.WriteFile("Notes/Travel.md", "# Japan Trip\nKyoto itinerary"); err != nil {
		t.Fatal(err)
	}

	// Admin can load skills, create skill, schedule timer, and chat.
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/skills/daily-check", http.MethodPut, `{"content":"---\nname: daily-check\ndescription: Check waiting agents\nsync_to_fleet: true\n---\nRun check.\n"}`, nil, ""); st != http.StatusOK {
		t.Fatalf("PUT skill expected 200, got %d", st)
	}
	if bundle, bErr := bridge.NodeBundle(t.Context(), nil, true); bErr != nil || len(bundle.Skills) != 1 || bundle.Skills[0].Name != "daily-check" || bundle.Skills[0].Delivery != "disk" {
		t.Fatalf("expected NodeBundle to include daily-check with disk delivery, got %+v (err=%v)", bundle.Skills, bErr)
	}

	// Admin can search and install multi-file skill bundles via registry HTTP routes.
	mockSkillReg := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"skills": []map[string]any{{"id": "anthropics/skills/pdf", "source": "anthropics/skills", "skillId": "pdf", "name": "pdf", "installs": 99}},
			})
		case "/repos/anthropics/skills/commits/HEAD":
			_, _ = w.Write([]byte("0123456789abcdef0123456789abcdef01234567"))
		case "/repos/anthropics/skills/git/trees/0123456789abcdef0123456789abcdef01234567":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tree": []map[string]any{
					{"path": "skills/pdf/SKILL.md", "mode": "100644", "type": "blob", "size": 80},
					{"path": "skills/pdf/REFERENCE.md", "mode": "100644", "type": "blob", "size": 30},
				},
			})
		case "/anthropics/skills/0123456789abcdef0123456789abcdef01234567/skills/pdf/SKILL.md":
			_, _ = w.Write([]byte("---\nname: pdf\ndescription: PDF helper\nsync_to_fleet: true\n---\nUse sandbox.\n"))
		case "/anthropics/skills/0123456789abcdef0123456789abcdef01234567/skills/pdf/REFERENCE.md":
			_, _ = w.Write([]byte("PDF ref doc\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockSkillReg.Close()
	eng.Probes.SkillRegistry = &assistant.SkillRegistry{
		RegistryBaseURL:  mockSkillReg.URL,
		GitHubAPIBaseURL: mockSkillReg.URL,
		GitHubRawBaseURL: mockSkillReg.URL,
		AllowPrivateURLs: true,
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/skills/search?q=pdf", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), "anthropics/skills@pdf") {
		t.Fatalf("GET /v1/assistant/skills/search expected 200 with pdf match, got %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/skills/install", http.MethodPost, `{"source":"anthropics/skills@pdf"}`, nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"sync_to_fleet_stripped":true`) {
		t.Fatalf("POST /v1/assistant/skills/install expected 200, got %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/skills/pdf/file?path=REFERENCE.md", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), "PDF ref doc") {
		t.Fatalf("GET /v1/assistant/skills/pdf/file expected 200, got %d (%s)", st, string(b))
	}
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/skills/pdf", http.MethodDelete, "", nil, ""); st != http.StatusOK {
		t.Fatalf("DELETE /v1/assistant/skills/pdf expected 200, got %d", st)
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/vault/search?vault=all&q=Kyoto", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"vault":"agent"`) {
		t.Fatalf("GET /v1/assistant/vault/search?vault=all expected agent hit, got %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/vault/file?vault=agent&path=Notes/Travel.md", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), "Kyoto itinerary") {
		t.Fatalf("GET /v1/assistant/vault/file?vault=agent expected 200, got %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/vault/file", http.MethodPut, `{"vault":"agent","path":"Inbox/Trip.md","content":"Packed"}`, nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"vault":"agent"`) {
		t.Fatalf("PUT /v1/assistant/vault/file agent expected 200, got %d (%s)", st, string(b))
	}
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/vault/file", http.MethodPut, `{"vault":"personal","path":"Readme.md","content":"nope"}`, nil, ""); st != http.StatusNotFound {
		t.Fatalf("PUT /v1/assistant/vault/file unknown vault expected 404, got %d", st)
	}
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/vault/file?path=../bad.md", http.MethodGet, "", nil, ""); st != http.StatusBadRequest {
		t.Fatalf("vault traversal expected 400, got %d", st)
	}
	if st, hdr, wb := doRawReq(t, srv.URL+"/assistant-widget", http.MethodGet, "", nil, ""); st != http.StatusOK || hdr.Get("X-Frame-Options") != "" || !strings.Contains(hdr.Get("Content-Security-Policy"), "default-src 'none'") || !strings.Contains(hdr.Get("Content-Security-Policy"), "frame-ancestors 'self'") || !strings.Contains(string(wb), `"fleet-widget-rendered"`) || !strings.Contains(string(wb), `"DOMContentLoaded"`) || !strings.Contains(string(wb), `"theme"`) || !strings.Contains(string(wb), "root.scrollHeight") {
		t.Fatalf("widget frame expected 200 + no X-Frame-Options + strict CSP (frame-ancestors 'self') + rendered/DOMContentLoaded/theme/root.scrollHeight, got %d %+v (%s)", st, hdr, string(wb))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/doctor", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"checks"`) {
		t.Fatalf("GET /v1/assistant/doctor expected 200 with checks, got %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/op-token", http.MethodPost, `{"token":"ops_test_token"}`, nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"check"`) {
		t.Fatalf("POST /v1/assistant/op-token expected 200, got %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/outbox", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"items"`) {
		t.Fatalf("GET /v1/assistant/outbox expected 200, got %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/delegations", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"delegations"`) {
		t.Fatalf("GET /v1/assistant/delegations expected 200, got %d (%s)", st, string(b))
	}
	cleanEnv := func() []string {
		var env []string
		for _, entry := range os.Environ() {
			k, _, _ := strings.Cut(entry, "=")
			switch k {
			case "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR",
				"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_PREFIX":
				continue
			}
			env = append(env, entry)
		}
		return env
	}()
	if v, vErr := eng.Vault(); vErr == nil {
		for _, args := range [][]string{
			{"-C", v.Root, "init"},
			{"-C", v.Root, "config", "user.email", "test@fleet.local"},
			{"-C", v.Root, "config", "user.name", "Fleet Test"},
			{"-C", v.Root, "add", "-A"},
			{"-C", v.Root, "commit", "-m", "seed"},
		} {
			cmd := exec.Command("git", args...)
			cmd.Env = cleanEnv
			_ = cmd.Run()
		}
		if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/vault/history?vault=agent", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"commits"`) {
			t.Fatalf("GET /v1/assistant/vault/history expected 200, got %d (%s)", st, string(b))
		}
	}

	// Post message and wait until worker persists reply.
	st, _, body := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"hi","client_context":{"modality":"voice"}}`, nil, "")
	if st != http.StatusAccepted {
		t.Fatalf("POST message expected 202, got %d: %s", st, string(body))
	}
	var postResp struct {
		Event struct {
			PayloadJSON string `json:"payload_json"`
		} `json:"event"`
	}
	if err := json.Unmarshal(body, &postResp); err != nil || !strings.Contains(postResp.Event.PayloadJSON, `"modality":"voice"`) {
		t.Fatalf("expected voice modality in queued event payload, got %s (err=%v)", string(body), err)
	}
	deadline := time.Now().Add(4 * time.Second)
	var gotReply bool
	for time.Now().Before(deadline) {
		var res struct {
			Messages []assistant.Message `json:"messages"`
		}
		if err := client.Call(srv.URL, http.MethodGet, "/v1/assistant/messages?channel=general", nil, 3*time.Second, nil, &res); err == nil {
			for _, m := range res.Messages {
				if m.Role == "assistant" && strings.Contains(m.Content, "Fleet assistant ready.") {
					gotReply = true
					break
				}
			}
		}
		if gotReply {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !gotReply {
		t.Fatalf("expected persisted assistant reply")
	}

	// Default POST reset clears channel messages while preserving long-term memory.
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/channels/general/reset", http.MethodPost, `{}`, nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"cleared_history":true`) || !strings.Contains(string(b), `"long_term_memory_preserved":true`) {
		t.Fatalf("POST /v1/assistant/channels/general/reset failed: %d (%s)", st, string(b))
	}
	var afterReset struct {
		Messages []assistant.Message `json:"messages"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/assistant/messages?channel=general", nil, 3*time.Second, nil, &afterReset); err != nil {
		t.Fatal(err)
	}
	if len(afterReset.Messages) != 0 {
		t.Fatalf("expected #general history cleared after reset, got %+v", afterReset.Messages)
	}

	// Managed device must get 403 on assistant endpoints.
	f.IdentifyOverride = func(string) *registry.Device { return office }
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/assistant/status"},
		{http.MethodGet, "/v1/assistant/doctor"},
		{http.MethodPost, "/v1/assistant/op-token"},
		{http.MethodGet, "/v1/assistant/skills"},
		{http.MethodPost, "/v1/assistant/messages"},
	} {
		st, _, b := doRawReq(t, srv.URL+tc.path, tc.method, "{}", nil, "")
		if st != http.StatusForbidden {
			t.Fatalf("managed %s %s expected 403, got %d (%s)", tc.method, tc.path, st, string(b))
		}
		var errBody map[string]string
		_ = json.Unmarshal(b, &errBody)
	}
}

func uploadMultipartTestFile(t *testing.T, urlStr, channel, filename string, data []byte) (int, []byte) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("channel", channel); err != nil {
		t.Fatal(err)
	}
	fw, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, urlStr, &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out bytes.Buffer
	_, _ = out.ReadFrom(resp.Body)
	return resp.StatusCode, out.Bytes()
}

func TestAssistantFilesAndSandboxRoutes(t *testing.T) {
	t.Parallel()
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chat/completions" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"File inspected.\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}],\"usage\":{\"prompt_tokens\":50,\"completion_tokens\":3,\"cost\":0.0001}}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer mockLLM.Close()

	f, eng, _, srv, tmp := setupTestAssistantServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")
	eng.Start(t.Context())
	defer eng.Stop()

	cfg := assistant.DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-or-test"
	cfg.Routing.Mode = assistant.RoutingModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// Upload PNG and verify inline + attachment headers.
	pngBytes := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde")
	st, body := uploadMultipartTestFile(t, srv.URL+"/v1/assistant/files", "general", "chart.png", pngBytes)
	if st != http.StatusCreated {
		t.Fatalf("POST /v1/assistant/files PNG expected 201, got %d (%s)", st, string(body))
	}
	var upResp struct {
		File assistant.AssistantFile `json:"file"`
	}
	if err := json.Unmarshal(body, &upResp); err != nil || upResp.File.ID == "" || !upResp.File.IsImage {
		t.Fatalf("unexpected upload response: %s (err=%v)", string(body), err)
	}

	if st, hdr, _ := doRawReq(t, srv.URL+"/v1/assistant/files/"+upResp.File.ID, http.MethodGet, "", nil, ""); st != http.StatusOK || hdr.Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(hdr.Get("Content-Disposition"), "attachment;") {
		t.Fatalf("GET file download expected 200 + nosniff + attachment, got %d %+v", st, hdr)
	}
	if st, hdr, _ := doRawReq(t, srv.URL+"/v1/assistant/files/"+upResp.File.ID+"?inline=1", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.HasPrefix(hdr.Get("Content-Disposition"), "inline;") {
		t.Fatalf("GET file inline PNG expected inline disposition, got %d %+v", st, hdr)
	}

	// SVG must never be served inline (XSS safety).
	stSVG, bodySVG := uploadMultipartTestFile(t, srv.URL+"/v1/assistant/files", "general", "evil.svg", []byte("<svg onload=alert(1)/>"))
	if stSVG != http.StatusCreated {
		t.Fatalf("POST SVG expected 201, got %d", stSVG)
	}
	var svgResp struct {
		File assistant.AssistantFile `json:"file"`
	}
	_ = json.Unmarshal(bodySVG, &svgResp)
	if svgResp.File.IsImage {
		t.Fatalf("SVG must not be marked is_image=true")
	}
	if st, hdr, _ := doRawReq(t, srv.URL+"/v1/assistant/files/"+svgResp.File.ID+"?inline=1", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.HasPrefix(hdr.Get("Content-Disposition"), "attachment;") {
		t.Fatalf("SVG ?inline=1 must still force attachment, got %d %+v", st, hdr)
	}

	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/files?channel=general", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), "chart.png") {
		t.Fatalf("GET /v1/assistant/files expected chart.png, got %d (%s)", st, string(b))
	}

	// Send message with file_ids and empty text -> 202 and attaches files widget.
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"","file_ids":["`+upResp.File.ID+`"]}`, nil, ""); st != http.StatusAccepted || !strings.Contains(string(b), `"kind":"files"`) {
		t.Fatalf("POST message with file_ids expected 202 + files widget, got %d (%s)", st, string(b))
	}

	// Non-admin managed device must be rejected.
	f.IdentifyOverride = func(string) *registry.Device { return office }
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/assistant/files"},
		{http.MethodGet, "/v1/assistant/files/" + upResp.File.ID},
		{http.MethodPost, "/v1/assistant/sandbox/reset"},
	} {
		st, _, _ := doRawReq(t, srv.URL+tc.path, tc.method, "{}", nil, "")
		if st != http.StatusForbidden {
			t.Fatalf("managed %s %s expected 403, got %d", tc.method, tc.path, st)
		}
	}
}

func TestAssistantMCPOAuthRoutes(t *testing.T) {
	t.Parallel()
	oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "srv-access-tok",
				"refresh_token": "srv-refresh-tok",
				"expires_in":    3600,
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer oauthSrv.Close()

	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer srv-access-tok" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": "2025-03-26"}})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"tools": []map[string]any{{"name": "list_events"}}}})
		}
	}))
	defer mcpSrv.Close()

	_, eng, _, srv, _ := setupTestAssistantServer(t)
	cfg := assistant.DefaultConfig()
	cfg.MCPServers = []assistant.MCPServerConfig{{
		Name:      "gcal",
		Transport: "http",
		URL:       mcpSrv.URL,
		Enabled:   true,
		OAuth: &assistant.MCPOAuthConfig{
			Enabled:      true,
			Provider:     "google",
			AuthURL:      oauthSrv.URL + "/auth",
			TokenURL:     oauthSrv.URL + "/token",
			ClientID:     "test-client-id",
			ClientSecret: "test-client-secret",
			Scopes:       []string{"https://www.googleapis.com/auth/calendar"},
		},
	}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/mcp", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"oauth_enabled":true`) || strings.Contains(string(b), `"oauth_authorized":true`) {
		t.Fatalf("GET /v1/assistant/mcp unexpected: %d %s", st, string(b))
	}

	// Start -> Callback (via browser redirect) -> Authorized.
	st, _, startBody := doRawReq(t, srv.URL+"/v1/assistant/mcp/gcal/oauth/start", http.MethodPost, `{"redirect_uri":"`+srv.URL+`/v1/assistant/mcp/oauth/callback"}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("POST /oauth/start expected 200, got %d (%s)", st, string(startBody))
	}
	var startRes assistant.MCPOAuthStartResult
	if err := json.Unmarshal(startBody, &startRes); err != nil || startRes.State == "" {
		t.Fatalf("unexpected start response: %s", string(startBody))
	}

	cbURL := srv.URL + "/v1/assistant/mcp/oauth/callback?state=" + url.QueryEscape(startRes.State) + "&code=good-code"
	if st, hdr, cbBody := doRawReq(t, cbURL, http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(hdr.Get("Content-Type"), "text/html") || !strings.Contains(string(cbBody), "fleet-mcp-oauth-done") || !strings.Contains(string(cbBody), `BroadcastChannel("fleet-mcp-oauth")`) || !strings.Contains(string(cbBody), "Authorized gcal (1 tool(s) ready)") {
		t.Fatalf("GET /oauth/callback unexpected: %d %+v %s", st, hdr, string(cbBody))
	}

	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/mcp", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"oauth_authorized":true`) || !strings.Contains(string(b), `"list_events"`) {
		t.Fatalf("GET /v1/assistant/mcp after auth unexpected: %d %s", st, string(b))
	}

	// Callback escapes HTML in error parameter.
	errCB := srv.URL + "/v1/assistant/mcp/oauth/callback?error=" + url.QueryEscape("<script>alert(1)</script>")
	if st, _, b := doRawReq(t, errCB, http.MethodGet, "", nil, ""); st != http.StatusBadRequest || strings.Contains(string(b), "<script>alert(1)</script>") || !strings.Contains(string(b), "&lt;script&gt;") {
		t.Fatalf("expected escaped HTML error on callback, got %d %s", st, string(b))
	}

	// Start + manual /oauth/exchange endpoint.
	_, _, startBody2 := doRawReq(t, srv.URL+"/v1/assistant/mcp/gcal/oauth/start", http.MethodPost, `{"redirect_uri":"http://127.0.0.1:8765/oauth2callback"}`, nil, "")
	var startRes2 assistant.MCPOAuthStartResult
	_ = json.Unmarshal(startBody2, &startRes2)
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/mcp/gcal/oauth/exchange", http.MethodPost, `{"state":"`+startRes2.State+`","code":"manual-code"}`, nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"authorized":true`) {
		t.Fatalf("POST /oauth/exchange expected 200, got %d %s", st, string(b))
	}

	// DELETE revokes token.
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/mcp/gcal/oauth", http.MethodDelete, "", nil, ""); st != http.StatusOK {
		t.Fatalf("DELETE /oauth expected 200, got %d", st)
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/mcp", http.MethodGet, "", nil, ""); st != http.StatusOK || strings.Contains(string(b), `"oauth_authorized":true`) {
		t.Fatalf("GET /v1/assistant/mcp after revoke unexpected: %d %s", st, string(b))
	}
}

func TestAssistantSandboxWorkspaceAndVaultFilesEndpoints(t *testing.T) {
	t.Parallel()
	_, eng, _, srv, _ := setupTestAssistantServer(t)

	cfg := assistant.DefaultConfig()
	cfg.Enabled = true
	cfg.Sandbox.Enabled = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	v, _, err := eng.ResolveVault("")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.WriteFile("Inbox/sample.md", "# Sample\nhello\n"); err != nil {
		t.Fatal(err)
	}

	// List vault files.
	st, _, body := doRawReq(t, srv.URL+"/v1/assistant/vault/files?vault=all&q=sample", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"Inbox/sample.md"`) {
		t.Fatalf("GET /v1/assistant/vault/files unexpected: %d %s", st, string(body))
	}

	// Import vault file into sandbox /work/in/.
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/sandbox/vault-import", http.MethodPost, `{"channel":"general","vault":"agent","vault_path":"Inbox/sample.md"}`, nil, "")
	if st != http.StatusCreated || !strings.Contains(string(body), `"sample.md"`) {
		t.Fatalf("POST /v1/assistant/sandbox/vault-import unexpected: %d %s", st, string(body))
	}

	// List sandbox /work files.
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/sandbox/files?channel=general", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"in/sample.md"`) {
		t.Fatalf("GET /v1/assistant/sandbox/files unexpected: %d %s", st, string(body))
	}

	// Download sandbox file and reject path traversal.
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/sandbox/file?channel=general&path=in/sample.md", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), "# Sample") {
		t.Fatalf("GET /v1/assistant/sandbox/file unexpected: %d %s", st, string(body))
	}
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/sandbox/file?channel=general&path=../../etc/passwd", http.MethodGet, "", nil, ""); st != http.StatusBadRequest {
		t.Fatalf("expected 400 on sandbox file traversal, got %d", st)
	}

	// Delete sandbox file inside in/; reject root deletion.
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/sandbox/file?channel=general&path=in/sample.md", http.MethodDelete, "", nil, ""); st != http.StatusOK {
		t.Fatalf("DELETE /v1/assistant/sandbox/file expected 200, got %d", st)
	}
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/sandbox/file?channel=general&path=root.txt", http.MethodDelete, "", nil, ""); st != http.StatusForbidden {
		t.Fatalf("expected 403 deleting outside in/out, got %d", st)
	}

	// Reject invalid sandbox_mode on POST /v1/assistant/messages.
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"hi","sandbox_mode":"bad"}`, nil, ""); st != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid sandbox_mode, got %d", st)
	}

	// Accept valid delivery_mode and reject invalid delivery_mode on POST /v1/assistant/messages.
	if st, _, body := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"steer check","delivery_mode":"steer"}`, nil, ""); st != http.StatusAccepted {
		t.Fatalf("expected 202 with delivery_mode=steer, got %d %s", st, string(body))
	} else {
		var postRes struct {
			Event assistant.InboxEvent `json:"event"`
		}
		if err := json.Unmarshal(body, &postRes); err != nil || !strings.Contains(postRes.Event.PayloadJSON, `"delivery_mode":"steer"`) {
			t.Fatalf("expected delivery_mode=steer in event payload_json, err=%v body=%s", err, string(body))
		}
	}
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"hi","delivery_mode":"bogus"}`, nil, ""); st != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid delivery_mode, got %d", st)
	}

	// Topic-linked upload, topic filtering, and POST /v1/assistant/sandbox/cleanup.
	top, err := eng.Store().CreateTopic(assistant.Topic{
		ChannelID:    "general",
		ContextEpoch: 1,
		Title:        "Invoice Audit",
		Status:       assistant.TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	var upBuf bytes.Buffer
	mw := multipart.NewWriter(&upBuf)
	_ = mw.WriteField("channel", "general")
	_ = mw.WriteField("topic_id", top.ID)
	fw, err := mw.CreateFormFile("file", "invoice.csv")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("id,amount\n1,50\n"))
	_ = mw.Close()
	upReq, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/assistant/files", &upBuf)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upRes, err := http.DefaultClient.Do(upReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = upRes.Body.Close()
	if upRes.StatusCode != http.StatusCreated {
		t.Fatalf("POST /v1/assistant/files with topic_id expected 201, got %d", upRes.StatusCode)
	}

	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/sandbox/files?channel=general&topic_id="+top.ID, http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"in/invoice.csv"`) || !strings.Contains(string(body), `"retention_days":7`) {
		t.Fatalf("GET /v1/assistant/sandbox/files topic filter unexpected: %d %s", st, string(body))
	}

	// Invalid cleanup scope -> 400.
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/sandbox/cleanup", http.MethodPost, `{"channel":"general","scope":"bogus"}`, nil, ""); st != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid cleanup scope, got %d", st)
	}
	// Cleanup by topic removes invoice.csv.
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/sandbox/cleanup", http.MethodPost, `{"channel":"general","scope":"topic","topic_id":"`+top.ID+`"}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"removed_files":1`) {
		t.Fatalf("POST /v1/assistant/sandbox/cleanup topic unexpected: %d %s", st, string(body))
	}
}

func TestAssistantAttentionInboxHTTPAndSecurity(t *testing.T) {
	t.Parallel()
	f, eng, _, srv, tmp := setupTestAssistantServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")

	cfg := assistant.DefaultConfig()
	cfg.Enabled = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	seedTestSession(t, f, "laptop", "codex", "att1", "waiting_permission")
	top, err := eng.Store().CreateTopic(assistant.Topic{
		ChannelID:    "general",
		ContextEpoch: 1,
		Title:        "Slack alert",
		Status:       assistant.TopicStatusOngoing,
		NeedsUser:    true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = eng.Store().UpsertTopicBinding(assistant.TopicBinding{
		TopicID:   top.ID,
		Provider:  "slack",
		Account:   "work",
		ChannelID: "C700",
		RootTS:    "10.1",
		LastTS:    "10.1",
	})

	// 1. GET /v1/assistant/attention returns waiting agent and needs_user topic.
	st, _, body := doRawReq(t, srv.URL+"/v1/assistant/attention", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET /v1/assistant/attention unexpected: %d %s", st, string(body))
	}
	var feed assistant.AttentionFeed
	if err := json.Unmarshal(body, &feed); err != nil {
		t.Fatal(err)
	}
	if feed.Counts.WaitingAgents != 1 || feed.Counts.Topics != 1 || feed.Counts.Total != 2 {
		t.Fatalf("unexpected attention counts: %+v", feed.Counts)
	}

	// 2. POST ack hides waiting session.
	sid := feed.Agents[0].SessionID
	st, _, _ = doRawReq(t, srv.URL+"/v1/assistant/attention/sessions/"+url.PathEscape(sid)+"/ack", http.MethodPost, `{}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("POST session ack unexpected: %d", st)
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/attention", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatal(st)
	}
	_ = json.Unmarshal(body, &feed)
	if feed.Counts.WaitingAgents != 0 {
		t.Fatalf("expected acked session hidden, got %+v", feed.Counts)
	}

	// 3. POST investigate queues a #fleet-ops turn.
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/attention/sessions/"+url.PathEscape(sid)+"/investigate", http.MethodPost, `{}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"queued":true`) {
		t.Fatalf("POST session investigate unexpected: %d %s", st, string(body))
	}

	// 4. POST topic snooze defers the topic without creating a mute rule.
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/attention/topics/"+top.ID+"/action", http.MethodPost, `{"action":"snooze","hours":4}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"action":"snooze"`) || !strings.Contains(string(body), `"deferred_until"`) || strings.Contains(string(body), `"rule"`) {
		t.Fatalf("POST topic snooze unexpected: %d %s", st, string(body))
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/triage/rules", http.MethodPost, `{"name":"Custom route","match_expr":"source == \"github\"","action":"surface_briefing"}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("POST /v1/assistant/triage/rules unexpected: %d %s", st, string(body))
	}
	var actRes struct {
		Rule assistant.TriageRule `json:"rule"`
	}
	_ = json.Unmarshal(body, &actRes)
	if actRes.Rule.ID == "" {
		t.Fatalf("expected created triage rule ID, got %s", string(body))
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/triage/rules/"+actRes.Rule.ID, http.MethodDelete, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("DELETE /v1/assistant/triage/rules/{id} unexpected: %d %s", st, string(body))
	}

	// 5. Managed device gets 403 on all protected endpoints.
	f.IdentifyOverride = func(string) *registry.Device { return office }
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/assistant/attention"},
		{http.MethodPost, "/v1/assistant/attention/sessions/s1/ack"},
		{http.MethodPost, "/v1/assistant/attention/sessions/s1/investigate"},
		{http.MethodPost, "/v1/assistant/attention/topics/t1/action"},
		{http.MethodGet, "/v1/assistant/triage/rules"},
		{http.MethodPost, "/v1/assistant/triage/digests/dg1/triage"},
		{http.MethodDelete, "/v1/assistant/triage/rules/r1"},
	} {
		st, _, _ := doRawReq(t, srv.URL+tc.path, tc.method, `{}`, nil, "")
		if st != http.StatusForbidden {
			t.Fatalf("managed %s %s expected 403, got %d", tc.method, tc.path, st)
		}
	}
}

func TestAssistantWidgetBridgeAndMCPProxyHTTP(t *testing.T) {
	t.Parallel()
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     int64          `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": "2024-11-05"}})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{
						{
							"name":        "ping_ro",
							"description": "Read-only ping",
							"inputSchema": map[string]any{"type": "object"},
							"annotations": map[string]any{"readOnlyHint": true},
						},
						{
							"name":        "mutate_rw",
							"description": "Write tool",
							"inputSchema": map[string]any{"type": "object"},
							"annotations": map[string]any{"readOnlyHint": false},
						},
					},
				},
			})
		case "tools/call":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"pong": true, "args": req.Params["arguments"]},
			})
		}
	}))
	defer mcpSrv.Close()

	_, eng, _, srv, _ := setupTestAssistantServer(t)
	cfg := assistant.DefaultConfig()
	cfg.Enabled = true
	cfg.MCPServers = []assistant.MCPServerConfig{{
		Name:           "bridge",
		Transport:      "http",
		URL:            mcpSrv.URL,
		Enabled:        true,
		ApprovalPolicy: assistant.MCPApprovalPolicyWritesOnly,
	}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// /assistant-widget includes window.fleet bridge and MCP Apps lifecycle events.
	st, _, wb := doRawReq(t, srv.URL+"/assistant-widget", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET /assistant-widget expected 200, got %d", st)
	}
	wbStr := string(wb)
	for _, want := range []string{"window.fleet", "fleet-widget-submit", "ui/notifications/tool-input", "ui/notifications/tool-result"} {
		if !strings.Contains(wbStr, want) {
			t.Fatalf("expected /assistant-widget HTML to contain %q", want)
		}
	}

	msg, err := eng.Store().AppendMessage(assistant.Message{
		ChannelID: "general",
		Role:      "assistant",
		Content:   "MCP App",
		Widgets: []assistant.WidgetPayload{{
			Kind:  "html",
			Title: "Ping App",
			HTML:  "<div>hi</div>",
			Data:  map[string]any{"mcp_app": true, "server": "bridge", "resource_uri": "ui://bridge/ping"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Valid read-only tool call returns 200.
	callBody := fmt.Sprintf(`{"channel_id":"general","message_id":%d,"widget_index":0,"tool_name":"ping_ro","arguments":{"q":"ok"}}`, msg.ID)
	st, _, respBody := doRawReq(t, srv.URL+"/v1/assistant/widget/mcp-call", http.MethodPost, callBody, nil, "")
	if st != http.StatusOK || !strings.Contains(string(respBody), `"pong":true`) {
		t.Fatalf("POST /v1/assistant/widget/mcp-call read-only expected 200, got %d (%s)", st, string(respBody))
	}

	// Write tool call returns 403.
	badBody := fmt.Sprintf(`{"channel_id":"general","message_id":%d,"widget_index":0,"tool_name":"mutate_rw","arguments":{}}`, msg.ID)
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/widget/mcp-call", http.MethodPost, badBody, nil, ""); st != http.StatusForbidden {
		t.Fatalf("POST /v1/assistant/widget/mcp-call write tool expected 403, got %d", st)
	}
}
