package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/events"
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

func TestAssistantRoutingEndpoints(t *testing.T) {
	t.Parallel()
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answers":{"needs_frontier":{"type":"noul","noul":0.93}}}`))
		case "/chat/completions":
			var req struct {
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"model=" + req.Model + "\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":5,\"cost\":0.01}}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer mockLLM.Close()

	_, eng, _, srv, _ := setupTestAssistantServer(t)
	eng.Start(t.Context())
	defer eng.Stop()

	cfg := assistant.DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-or-test"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"design system"}`, nil, ""); st != http.StatusAccepted {
		t.Fatalf("POST message expected 202, got %d: %s", st, string(b))
	}

	var aprID string
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) && aprID == "" {
		var res struct {
			Approvals []assistant.Approval `json:"approvals"`
		}
		if err := client.Call(srv.URL, http.MethodGet, "/v1/assistant/approvals?status=pending", nil, 3*time.Second, nil, &res); err == nil && len(res.Approvals) > 0 {
			aprID = res.Approvals[0].ID
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if aprID == "" {
		t.Fatalf("expected pending frontier_escalation approval")
	}

	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/approvals/"+aprID+"/decide", http.MethodPost, `{"decision":"approve","scope":"topic"}`, nil, ""); st != http.StatusOK {
		t.Fatalf("POST approve scope=topic failed: %d (%s)", st, string(b))
	}

	var hasGrant bool
	deadline2 := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline2) && !hasGrant {
		var msgRes struct {
			Messages []assistant.Message      `json:"messages"`
			Grant    *assistant.FrontierGrant `json:"grant"`
		}
		if err := client.Call(srv.URL, http.MethodGet, "/v1/assistant/messages?channel=general", nil, 3*time.Second, nil, &msgRes); err == nil {
			if msgRes.Grant != nil && msgRes.Grant.TurnsUsed >= 1 {
				hasGrant = true
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !hasGrant {
		t.Fatalf("expected active grant returned by GET /v1/assistant/messages")
	}

	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/channels/general/grant", http.MethodDelete, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"ok":true`) {
		t.Fatalf("DELETE grant failed: %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/channels/general/retry-frontier", http.MethodPost, `{"replace_message_id":0,"prompt":"retry me","grant_topic":true}`, nil, ""); st != http.StatusAccepted || !strings.Contains(string(b), `"event"`) {
		t.Fatalf("POST retry-frontier failed: %d (%s)", st, string(b))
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

func TestAssistantAutoApproveRoutes(t *testing.T) {
	t.Parallel()
	var step atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answers":{"needs_frontier":{"type":"noul","noul":0.95}}}`))
		case "/chat/completions":
			w.Header().Set("Content-Type", "text/event-stream")
			if step.Add(1) == 1 {
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_srv\",\"type\":\"function\",\"function\":{\"name\":\"vault_write\",\"arguments\":\"{\\\"path\\\":\\\"Projects/ServerAuto.md\\\",\\\"content\\\":\\\"ok\\\"}\"}}]}}]}\n\n"))
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
			} else {
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"server auto-approve done\"}}]}\n\n"))
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			}
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer mockLLM.Close()

	_, eng, _, srv, _ := setupTestAssistantServer(t)
	eng.Start(t.Context())
	defer eng.Stop()

	// Persist auto_approve via POST /v1/assistant/config and verify /v1/overview reflects it.
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/config", http.MethodPost, `{"enabled":true,"base_url":"`+mockLLM.URL+`","api_key":"sk-or-test","auto_approve":true,"discord":{"auto_approve":true}}`, nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"auto_approve":true`) {
		t.Fatalf("POST /v1/assistant/config failed: %d (%s)", st, string(b))
	}
	var ov map[string]any
	if err := client.Call(srv.URL, http.MethodGet, "/v1/overview", nil, 5*time.Second, nil, &ov); err != nil {
		t.Fatal(err)
	}
	asstMap := ov["assistant"].(map[string]any)
	if asstMap["auto_approve"] != true {
		t.Fatalf("expected overview assistant.auto_approve=true, got %+v", asstMap)
	}

	// Disable global auto_approve, then verify per-message auto_approve:true bypasses HITL once.
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/config", http.MethodPost, `{"enabled":true,"base_url":"`+mockLLM.URL+`","api_key":"sk-or-test","auto_approve":false,"discord":{"auto_approve":false}}`, nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"auto_approve":false`) {
		t.Fatalf("POST /v1/assistant/config disable failed: %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"write Projects/ServerAuto.md","auto_approve":true}`, nil, ""); st != http.StatusAccepted {
		t.Fatalf("POST /v1/assistant/messages expected 202, got %d (%s)", st, string(b))
	}

	dl := time.Now().Add(4 * time.Second)
	var done bool
	for time.Now().Before(dl) && !done {
		var msgRes struct {
			Messages []assistant.Message `json:"messages"`
		}
		if err := client.Call(srv.URL, http.MethodGet, "/v1/assistant/messages?channel=general", nil, 3*time.Second, nil, &msgRes); err == nil {
			for _, m := range msgRes.Messages {
				if m.Role == "assistant" && strings.Contains(m.Content, "server auto-approve done") {
					done = true
					break
				}
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !done {
		t.Fatalf("expected per-message auto_approve=true turn to complete without HITL")
	}
	var aprRes struct {
		Approvals []assistant.Approval `json:"approvals"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/assistant/approvals?status=pending", nil, 3*time.Second, nil, &aprRes); err != nil {
		t.Fatal(err)
	}
	if len(aprRes.Approvals) != 0 {
		t.Fatalf("expected 0 pending approvals for auto_approve:true message, got %+v", aprRes.Approvals)
	}
}

type fakeServerNodeConn struct {
	broker  *agents.NodeBroker
	handler func(agents.RPCRequest) agents.RPCResponse
}

func (c *fakeServerNodeConn) WriteText(data []byte) error {
	var f agents.NodeFrame
	if json.Unmarshal(data, &f) == nil && f.Type == "rpc_req" && f.RPCReq != nil && c.handler != nil {
		go func(req agents.RPCRequest) {
			resp := c.handler(req)
			resp.ID = req.ID
			c.broker.HandleRPCResponse(resp)
		}(*f.RPCReq)
	}
	return nil
}

func (c *fakeServerNodeConn) Close() error { return nil }

func tryServeMockTriageEscalation(w http.ResponseWriter, bodyBytes []byte) bool {
	var req struct {
		Stream   bool `json:"stream"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(bodyBytes, &req) != nil || req.Stream {
		return false
	}
	var payload struct {
		Packets []map[string]any `json:"packets"`
	}
	for _, m := range req.Messages {
		if m.Role == "user" {
			_ = json.Unmarshal([]byte(m.Content), &payload)
		}
	}
	if len(payload.Packets) == 0 {
		return false
	}
	decs := make([]map[string]any, 0, len(payload.Packets))
	for _, p := range payload.Packets {
		did, _ := p["digest_id"].(string)
		topID, _ := p["active_topic_id"].(string)
		subj, _ := p["subject"].(string)
		decs = append(decs, map[string]any{
			"digest_id":        did,
			"action":           "escalate_topic",
			"notify_mode":      "urgent",
			"channel":          "general",
			"matched_topic_id": topID,
			"headline":         subj,
		})
	}
	rawDecs, _ := json.Marshal(map[string]any{"decisions": decs})
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"choices": []map[string]any{{"message": map[string]any{"content": string(rawDecs)}}},
	})
	return true
}

func TestWatchReceiptAndDeregisterWakeup(t *testing.T) {
	t.Parallel()
	var step atomic.Int32
	var gotExitWakeup atomic.Bool
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answers":{"needs_frontier":{"type":"noul","noul":0.1},"idle_status":{"choice":"terminal_complete","probabilities":{"terminal_complete":0.95}}}}`))
		case "/chat/completions":
			bodyBytes, _ := io.ReadAll(r.Body)
			if tryServeMockTriageEscalation(w, bodyBytes) {
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			switch step.Add(1) {
			case 1:
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc_sp\",\"type\":\"function\",\"function\":{\"name\":\"fleet_spawn_agent\",\"arguments\":\"{\\\"harness\\\":\\\"agy\\\",\\\"device\\\":\\\"office\\\",\\\"name\\\":\\\"ui-agy-srv1\\\",\\\"repo_path\\\":\\\"/tmp/repo\\\",\\\"prompt\\\":\\\"check\\\"}\"}}]}}]}\n\n"))
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
			case 2:
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Spawned ui-agy-srv1.\"}}]}\n\n"))
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			default:
				if strings.Contains(string(bodyBytes), "closed") &&
					(strings.Contains(string(bodyBytes), "office:antigravity:conv-srv-123") || strings.Contains(string(bodyBytes), "office:antigravity:conv-srv-exp")) {
					gotExitWakeup.Store(true)
				}
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Watched session exited.\"}}]}\n\n"))
				_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			}
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer mockLLM.Close()

	f, eng, _, srv, tmp := setupTestAssistantServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")
	f.Broker.Register("office", &fakeServerNodeConn{
		broker: f.Broker,
		handler: func(req agents.RPCRequest) agents.RPCResponse {
			if req.Method == agents.RPCNodeSpawn {
				b, _ := json.Marshal(agents.NodeSpawnResult{
					Backend: agents.BackendApp,
					RawID:   "conv-srv-123",
					Name:    "ui-agy-srv1",
				})
				return agents.RPCResponse{Result: b}
			}
			return agents.RPCResponse{Result: json.RawMessage(`{"ok":true}`)}
		},
	}, agents.NodeHello{Device: "office", Providers: agents.DefaultProviderProfiles()})
	_ = office
	eng.Start(t.Context())
	defer eng.Stop()

	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/config", http.MethodPost, `{"enabled":true,"base_url":"`+mockLLM.URL+`","api_key":"sk-or-test","auto_approve":true}`, nil, ""); st != http.StatusOK {
		t.Fatalf("POST /v1/assistant/config failed: %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"spawn task","auto_approve":true}`, nil, ""); st != http.StatusAccepted {
		t.Fatalf("POST /v1/assistant/messages failed: %d (%s)", st, string(b))
	}

	var watch agents.Watch
	dl := time.Now().Add(4 * time.Second)
	for time.Now().Before(dl) {
		var res struct {
			Watches []agents.Watch `json:"watches"`
		}
		if err := client.Call(srv.URL, http.MethodGet, "/v1/sessions/watches?watcher=assistant", nil, 3*time.Second, nil, &res); err == nil && len(res.Watches) > 0 {
			watch = res.Watches[0]
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if watch.ID == "" || watch.TargetName != "ui-agy-srv1" {
		t.Fatalf("expected created assistant watch, got %+v", watch)
	}

	if _, err := f.Agents.ApplyNodeEvent("office", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness:      "antigravity",
			Backend:      agents.BackendApp,
			RawID:        "conv-srv-123",
			Name:         "ui-agy-srv1",
			ExplicitName: true,
			State:        "working",
			CWD:          "/tmp/repo",
		},
	}); err != nil {
		t.Fatalf("ApplyNodeEvent working failed: %v", err)
	}

	var watchesAfterHB struct {
		Watches []agents.Watch `json:"watches"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/sessions/watches?watcher=assistant", nil, 3*time.Second, nil, &watchesAfterHB); err != nil || len(watchesAfterHB.Watches) == 0 {
		t.Fatalf("GET /v1/sessions/watches failed: %v", err)
	}
	if watchesAfterHB.Watches[0].TargetSession != "office:antigravity:conv-srv-123" {
		t.Fatalf("expected node event to bind target_session=office:antigravity:conv-srv-123, got %+v", watchesAfterHB.Watches[0])
	}

	if err := f.Agents.MarkSessionClosed("office:antigravity:conv-srv-123", "archived_in_ui"); err != nil {
		t.Fatalf("MarkSessionClosed failed: %v", err)
	}

	time.Sleep(150 * time.Millisecond)
	if gotExitWakeup.Load() {
		t.Fatalf("expected default spawn watch NOT to wake assistant on MarkSessionClosed")
	}

	var watchesAfterExit struct {
		Watches []agents.Watch `json:"watches"`
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/sessions/watches?watcher=assistant", nil, 3*time.Second, nil, &watchesAfterExit); err != nil {
		t.Fatalf("GET /v1/sessions/watches after close failed: %v", err)
	}
	if len(watchesAfterExit.Watches) != 0 {
		t.Fatalf("expected closed watch to be cleaned up, got %+v", watchesAfterExit.Watches)
	}

	// Explicit watch for "closed" still wakes assistant on MarkSessionClosed and cleans up.
	explicitSess, err := f.Agents.ApplyNodeEvent("office", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness:      "antigravity",
			Backend:      agents.BackendApp,
			RawID:        "conv-srv-exp",
			Name:         "ui-agy-srv-explicit",
			ExplicitName: true,
			State:        "working",
			CWD:          "/tmp/repo",
		},
	})
	if err != nil {
		t.Fatalf("ApplyNodeEvent explicit working failed: %v", err)
	}
	explicitTop, tErr := eng.Store().CreateTopic(assistant.Topic{
		ChannelID: "general", ContextEpoch: 1, Title: "Explicit Closed Watch", Status: assistant.TopicStatusOngoing,
	})
	if tErr != nil {
		t.Fatalf("CreateTopic explicit failed: %v", tErr)
	}
	if err := eng.AttachSessionToTopic(explicitSess.SessionID, explicitTop.ID, "test", true); err != nil {
		t.Fatalf("AttachSessionToTopic explicit failed: %v", err)
	}
	if _, err := f.Agents.CreateWatch(agents.CreateWatchParams{
		WatcherDevice:  agents.AssistantDevice,
		WatcherSession: agents.AssistantSessionID("general"),
		TopicID:        explicitTop.ID,
		Target:         explicitSess.SessionID,
		Events:         []string{"closed"},
	}); err != nil {
		t.Fatalf("CreateWatch explicit closed failed: %v", err)
	}
	if err := f.Agents.MarkSessionClosed(explicitSess.SessionID, "archived_in_ui"); err != nil {
		t.Fatalf("MarkSessionClosed explicit failed: %v", err)
	}
	dl2 := time.Now().Add(4 * time.Second)
	for time.Now().Before(dl2) && !gotExitWakeup.Load() {
		time.Sleep(25 * time.Millisecond)
	}
	if !gotExitWakeup.Load() {
		t.Fatalf("expected explicit closed watch to wake assistant on MarkSessionClosed")
	}
	if err := client.Call(srv.URL, http.MethodGet, "/v1/sessions/watches?watcher=assistant", nil, 3*time.Second, nil, &watchesAfterExit); err != nil {
		t.Fatalf("GET /v1/sessions/watches after explicit close failed: %v", err)
	}
	if len(watchesAfterExit.Watches) != 0 {
		t.Fatalf("expected explicit closed watch to be cleaned up, got %+v", watchesAfterExit.Watches)
	}
}

func TestWatchWakeupOnIdleFromWaitingProcessAndFlapSuppression(t *testing.T) {
	t.Parallel()
	var idleWakeups atomic.Int32
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/alpha/decisions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"answers":{"needs_frontier":{"type":"noul","noul":0.1},"idle_status":{"choice":"terminal_complete","probabilities":{"terminal_complete":0.95}}}}`))
		case "/chat/completions":
			bodyBytes, _ := io.ReadAll(r.Body)
			if tryServeMockTriageEscalation(w, bodyBytes) {
				return
			}
			if strings.Contains(string(bodyBytes), "office:claude:idle-srv-1") && strings.Contains(string(bodyBytes), "idle") {
				idleWakeups.Add(1)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Watched session is idle.\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer mockLLM.Close()

	f, eng, _, srv, tmp := setupTestAssistantServer(t)
	_, _ = approveTestDevice(t, f, tmp, "office", "mac", "managed")
	eng.Start(t.Context())
	defer eng.Stop()

	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/config", http.MethodPost, `{"enabled":true,"base_url":"`+mockLLM.URL+`","api_key":"sk-or-test","auto_approve":true}`, nil, ""); st != http.StatusOK {
		t.Fatalf("POST /v1/assistant/config failed: %d (%s)", st, string(b))
	}

	idleTop, tErr := eng.Store().CreateTopic(assistant.Topic{
		ChannelID: "general", ContextEpoch: 1, Title: "Idle Worker Watch", Status: assistant.TopicStatusOngoing,
	})
	if tErr != nil {
		t.Fatalf("CreateTopic idle failed: %v", tErr)
	}
	if err := eng.AttachSessionToTopic("office:claude:idle-srv-1", idleTop.ID, "test", true); err != nil {
		t.Fatalf("AttachSessionToTopic idle failed: %v", err)
	}
	if _, err := f.Agents.CreateWatch(agents.CreateWatchParams{
		WatcherDevice:  agents.AssistantDevice,
		WatcherSession: agents.AssistantSessionID("general"),
		TopicID:        idleTop.ID,
		Target:         "office/idle-worker",
		Events:         []string{"idle", "closed"},
		AllowPending:   true,
	}); err != nil {
		t.Fatalf("CreateWatch failed: %v", err)
	}

	if _, err := f.Agents.ApplyNodeEvent("office", agents.NodeEventPush{
		EventKind: agents.EventStateUpdate,
		Session: agents.SessionSnapshot{
			Harness:      "claude",
			Backend:      agents.BackendRex,
			RawID:        "idle-srv-1",
			Name:         "idle-worker",
			ExplicitName: true,
			State:        "waiting_process",
			LastDigest:   &agents.TurnDigest{TurnNumber: 1, FinalAssistant: "Finished edits; waiting on bg task."},
		},
	}); err != nil {
		t.Fatalf("ApplyNodeEvent waiting_process failed: %v", err)
	}

	if _, err := f.Agents.ApplyNodeEvent("office", agents.NodeEventPush{
		EventKind: agents.EventStateUpdate,
		Session: agents.SessionSnapshot{
			Harness:      "claude",
			Backend:      agents.BackendRex,
			RawID:        "idle-srv-1",
			Name:         "idle-worker",
			ExplicitName: true,
			State:        "idle",
			LastDigest:   &agents.TurnDigest{TurnNumber: 1, FinalAssistant: "Finished edits; waiting on bg task."},
		},
	}); err != nil {
		t.Fatalf("ApplyNodeEvent idle failed: %v", err)
	}

	dl := time.Now().Add(8 * time.Second)
	for time.Now().Before(dl) && idleWakeups.Load() < 1 {
		time.Sleep(25 * time.Millisecond)
	}
	if got := idleWakeups.Load(); got != 1 {
		t.Fatalf("expected 1 assistant wakeup on waiting_process -> idle, got %d", got)
	}

	// Transient idle -> waiting_process -> idle flap with same digest must NOT wake the assistant again.
	for _, st := range []string{"waiting_process", "idle"} {
		if _, err := f.Agents.ApplyNodeEvent("office", agents.NodeEventPush{
			EventKind: agents.EventStateUpdate,
			Session: agents.SessionSnapshot{
				Harness:      "claude",
				Backend:      agents.BackendRex,
				RawID:        "idle-srv-1",
				Name:         "idle-worker",
				ExplicitName: true,
				State:        st,
				LastDigest:   &agents.TurnDigest{TurnNumber: 1, FinalAssistant: "Finished edits; waiting on bg task."},
			},
		}); err != nil {
			t.Fatalf("ApplyNodeEvent flap %s failed: %v", st, err)
		}
	}
	// Wait briefly for the follow-up flap transition to enter single-path Digest/Triage (no hidden ingress suppression).
	dlFlap := time.Now().Add(8 * time.Second)
	for time.Now().Before(dlFlap) && idleWakeups.Load() < 2 {
		time.Sleep(25 * time.Millisecond)
	}
	if got := idleWakeups.Load(); got != 2 {
		t.Fatalf("expected single-path agent.watch idle flap to route through triage without hidden ingress drops, got %d", got)
	}
}

func TestAssistantObserverResetAndConfigIntegration(t *testing.T) {
	t.Parallel()
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if stream, _ := body["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Got it, I will track the Q4 launch date.\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\ndata: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": `[{"scope":"assistant","key":"q4-launch-date","kind":"commitment","tier":"always","summary":"Q4 launch date is December 15","body":"Q4 launch date targeted for December 15.","evidence_msg_ids":[1]}]`}}},
		})
	}))
	defer mockLLM.Close()

	_, eng, _, srv, _ := setupTestAssistantServer(t)
	eng.Start(t.Context())
	defer eng.Stop()

	cfgReq := map[string]any{
		"enabled":               true,
		"base_url":              mockLLM.URL,
		"api_key":               "sk-or-test",
		"observer_idle_minutes": 20,
		"git_auto_commit":       false,
	}
	var cfgResp struct {
		Config assistant.ConfigView `json:"config"`
	}
	if err := client.Call(srv.URL, http.MethodPost, "/v1/assistant/config", cfgReq, 5*time.Second, nil, &cfgResp); err != nil {
		t.Fatalf("POST /v1/assistant/config failed: %v", err)
	}
	if cfgResp.Config.ObserverIdleMinutes != 20 {
		t.Fatalf("expected observer_idle_minutes=20, got %+v", cfgResp.Config)
	}

	// Send one chat turn, wait for assistant reply, then reset with clear_history=true.
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"Remember our Q4 launch date is December 15."}`, nil, ""); st != http.StatusAccepted {
		t.Fatalf("POST /v1/assistant/messages expected 202, got %d (%s)", st, string(b))
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var msgResp struct {
			Messages []assistant.Message `json:"messages"`
		}
		if err := client.Call(srv.URL, http.MethodGet, "/v1/assistant/messages?channel=general&limit=20", nil, 3*time.Second, nil, &msgResp); err == nil && len(msgResp.Messages) >= 2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/channels/general/reset", http.MethodPost, `{"clear_history":true}`, nil, ""); st != http.StatusOK {
		t.Fatalf("POST /v1/assistant/channels/general/reset expected 200, got %d (%s)", st, string(b))
	}

	// Verify legacy flat-file OBSERVATIONS.md is retired and extraction runs into unified memory.db.
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/vault/file?path=_agent/memory/OBSERVATIONS.md", http.MethodGet, "", nil, ""); st != http.StatusNotFound {
		t.Fatalf("expected legacy OBSERVATIONS.md to be absent (404), got %d (%s)", st, string(b))
	}

	memDeadline := time.Now().Add(5 * time.Second)
	var memBody string
	for time.Now().Before(memDeadline) {
		st, _, b := doRawReq(t, srv.URL+"/v1/memory?scope=assistant", http.MethodGet, "", nil, "")
		memBody = string(b)
		if st == http.StatusOK && strings.Contains(memBody, "December 15") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !strings.Contains(memBody, "December 15") {
		_, _, extBody := doRawReq(t, srv.URL+"/v1/assistant/memory/extractions?limit=10", http.MethodGet, "", nil, "")
		t.Fatalf("expected unified memory (scope=assistant) to capture pre-reset turn, got memory=%s extractions=%s", memBody, string(extBody))
	}
}

func TestAssistantChannelActiveRunAndCancelAPI(t *testing.T) {
	t.Parallel()
	started := make(chan struct{}, 1)
	stopMock := make(chan struct{})
	mockLLM := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-stopMock:
		}
	}))
	defer func() {
		close(stopMock)
		mockLLM.Close()
	}()

	_, eng, _, srv, _ := setupTestAssistantServer(t)
	eng.Start(t.Context())
	defer eng.Stop()

	cfg := assistant.DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-test"
	cfg.Routing.Mode = assistant.RoutingModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"long task"}`, nil, ""); st != http.StatusAccepted {
		t.Fatalf("POST message expected 202, got %d (%s)", st, string(b))
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for LLM stream to start")
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"queued followup"}`, nil, ""); st != http.StatusAccepted {
		t.Fatalf("POST second message expected 202, got %d (%s)", st, string(b))
	}

	type msgPollResp struct {
		ActiveRun   *assistant.ActiveRun  `json:"active_run"`
		ActiveRuns  []assistant.ActiveRun `json:"active_runs"`
		QueuedCount int                   `json:"queued_count"`
		Topics      []assistant.TopicView `json:"topics"`
	}
	var msgResp msgPollResp
	deadline := time.Now().Add(3 * time.Second)
	for {
		msgResp = msgPollResp{}
		if err := client.Call(srv.URL, http.MethodGet, "/v1/assistant/messages?channel=general", nil, 3*time.Second, nil, &msgResp); err != nil {
			t.Fatalf("GET /v1/assistant/messages failed: %v", err)
		}
		topicQueued := false
		for _, top := range msgResp.Topics {
			if top.QueuedCount == 1 {
				topicQueued = true
				break
			}
		}
		if msgResp.ActiveRun != nil && msgResp.ActiveRun.ChannelID == "general" && len(msgResp.ActiveRuns) == 1 && msgResp.QueuedCount == 1 && topicQueued {
			break
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if msgResp.ActiveRun == nil || msgResp.ActiveRun.ChannelID != "general" {
		t.Fatalf("expected active_run for general, got %+v", msgResp.ActiveRun)
	}
	if msgResp.QueuedCount != 1 {
		t.Fatalf("expected queued_count=1, got %d", msgResp.QueuedCount)
	}

	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/channels/general/cancel", http.MethodPost, `{"clear_queued":true}`, nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"cancelled_run":true`) || !strings.Contains(string(b), `"cancelled_queued":1`) {
		t.Fatalf("POST cancel unexpected response: %d %s", st, string(b))
	}
}

func TestAssistantTopicEndpoints(t *testing.T) {
	t.Parallel()
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/chat/completions" {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"topic-reply\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer mockLLM.Close()

	_, eng, _, srv, _ := setupTestAssistantServer(t)
	eng.Start(t.Context())
	defer eng.Stop()

	cfg := assistant.DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-test"
	cfg.Routing.Mode = assistant.RoutingModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// Create two topics via HTTP.
	st, _, b1 := doRawReq(t, srv.URL+"/v1/assistant/topics", http.MethodPost, `{"channel":"general","title":"DNS Issue"}`, nil, "")
	if st != http.StatusCreated {
		t.Fatalf("POST /v1/assistant/topics expected 201, got %d (%s)", st, string(b1))
	}
	var c1 struct {
		Topic assistant.Topic `json:"topic"`
	}
	_ = json.Unmarshal(b1, &c1)

	st, _, b2 := doRawReq(t, srv.URL+"/v1/assistant/topics", http.MethodPost, `{"channel":"general","title":"Flight Search"}`, nil, "")
	if st != http.StatusCreated {
		t.Fatalf("POST second topic expected 201, got %d (%s)", st, string(b2))
	}
	var c2 struct {
		Topic assistant.Topic `json:"topic"`
	}
	_ = json.Unmarshal(b2, &c2)

	// Send message explicitly into Topic 1.
	st, _, msgRaw := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost,
		fmt.Sprintf(`{"channel":"general","topic_id":%q,"content":"check cert"}`, c1.Topic.ID), nil, "")
	if st != http.StatusAccepted {
		t.Fatalf("POST message with topic_id expected 202, got %d (%s)", st, string(msgRaw))
	}
	var postMsg struct {
		Message assistant.Message `json:"message"`
	}
	_ = json.Unmarshal(msgRaw, &postMsg)

	// Wait for assistant reply on Topic 1.
	deadline := time.Now().Add(4 * time.Second)
	var filteredCount int
	for time.Now().Before(deadline) {
		var res struct {
			Messages []assistant.Message   `json:"messages"`
			Topics   []assistant.TopicView `json:"topics"`
		}
		if err := client.Call(srv.URL, http.MethodGet, "/v1/assistant/messages?channel=general&topic_id="+url.QueryEscape(c1.Topic.ID), nil, 3*time.Second, nil, &res); err == nil {
			filteredCount = len(res.Messages)
			if filteredCount >= 2 && len(res.Topics) >= 2 {
				break
			}
		}
		time.Sleep(30 * time.Millisecond)
	}
	if filteredCount < 2 {
		t.Fatalf("expected >= 2 messages in topic-filtered query, got %d", filteredCount)
	}

	// Move message to Topic 2, then split into new topic.
	if st, _, b := doRawReq(t, fmt.Sprintf("%s/v1/assistant/messages/%d/topic", srv.URL, postMsg.Message.ID), http.MethodPost, fmt.Sprintf(`{"topic_id":%q}`, c2.Topic.ID), nil, ""); st != http.StatusOK || !strings.Contains(string(b), c2.Topic.ID) {
		t.Fatalf("move message topic failed: %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, fmt.Sprintf("%s/v1/assistant/messages/%d/topic", srv.URL, postMsg.Message.ID), http.MethodPost, `{"split":true}`, nil, ""); st != http.StatusOK || strings.Contains(string(b), c2.Topic.ID) {
		t.Fatalf("split message topic failed: %d (%s)", st, string(b))
	}

	// PATCH topic pin + done status, and verify GET /v1/assistant/topics?include_archived=0 hides done topic.
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/topics/"+url.PathEscape(c1.Topic.ID), http.MethodPatch, `{"pinned":true,"status":"done"}`, nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"status":"done"`) {
		t.Fatalf("PATCH topic failed: %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/topics?channel=general&include_archived=0", http.MethodGet, "", nil, ""); st != http.StatusOK || strings.Contains(string(b), c1.Topic.ID) {
		t.Fatalf("expected done topic excluded when include_archived=0, got %d (%s)", st, string(b))
	}

	// Create #work channel, add a topic in #work, and verify channel=all aggregates across channels.
	if st, _, bCh := doRawReq(t, srv.URL+"/v1/assistant/channels", http.MethodPost, `{"id":"work","title":"Work"}`, nil, ""); st != http.StatusOK && st != http.StatusCreated {
		t.Fatalf("POST /v1/assistant/channels (#work) expected 200/201, got %d (%s)", st, string(bCh))
	}
	st, _, bWork := doRawReq(t, srv.URL+"/v1/assistant/topics", http.MethodPost, `{"channel":"work","title":"Work Migration"}`, nil, "")
	if st != http.StatusCreated {
		t.Fatalf("POST /v1/assistant/topics (#work) expected 201, got %d (%s)", st, string(bWork))
	}
	var cWork struct {
		Topic assistant.Topic `json:"topic"`
	}
	_ = json.Unmarshal(bWork, &cWork)

	st, _, bAll := doRawReq(t, srv.URL+"/v1/assistant/topics?channel=all", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET /v1/assistant/topics?channel=all expected 200, got %d (%s)", st, string(bAll))
	}
	var allRes struct {
		Channel string                `json:"channel"`
		Topics  []assistant.TopicView `json:"topics"`
	}
	_ = json.Unmarshal(bAll, &allRes)
	if allRes.Channel != "all" {
		t.Fatalf("expected channel=all, got %q", allRes.Channel)
	}
	byID := make(map[string]assistant.TopicView, len(allRes.Topics))
	for _, tv := range allRes.Topics {
		byID[tv.ID] = tv
	}
	if byID[c1.Topic.ID].ChannelID != "general" || byID[c2.Topic.ID].ChannelID != "general" || byID[cWork.Topic.ID].ChannelID != "work" {
		t.Fatalf("expected topics from both general and work in channel=all, got %+v", byID)
	}

	if st, _, bAllOngoing := doRawReq(t, srv.URL+"/v1/assistant/topics?channel=all&include_archived=0", http.MethodGet, "", nil, ""); st != http.StatusOK ||
		strings.Contains(string(bAllOngoing), c1.Topic.ID) ||
		!strings.Contains(string(bAllOngoing), c2.Topic.ID) ||
		!strings.Contains(string(bAllOngoing), cWork.Topic.ID) {
		t.Fatalf("expected channel=all&include_archived=0 to exclude done topic and keep ongoing across channels, got %d (%s)", st, string(bAllOngoing))
	}

	// Merge c1 into c2 and verify c1 disappears while $c1-slug alias still routes to c2.
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/topics/"+url.PathEscape(c1.Topic.ID)+"/merge", http.MethodPost, fmt.Sprintf(`{"target_topic_id":%q}`, c2.Topic.ID), nil, ""); st != http.StatusOK || !strings.Contains(string(b), c2.Topic.ID) {
		t.Fatalf("POST merge failed: %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/topics?channel=general&include_archived=1", http.MethodGet, "", nil, ""); st != http.StatusOK || strings.Contains(string(b), c1.Topic.ID) {
		t.Fatalf("expected merged source topic removed, got %d (%s)", st, string(b))
	}

	// Cross-channel batch merge (c2 in #general -> cWork in #work), channel move via PATCH, batch status update, tidy, and schedules builtin:topic_lifecycle.
	st, _, bBatchSrc := doRawReq(t, srv.URL+"/v1/assistant/topics", http.MethodPost, `{"channel":"general","title":"General Batch Source"}`, nil, "")
	if st != http.StatusCreated {
		t.Fatalf("POST /v1/assistant/topics expected 201, got %d (%s)", st, string(bBatchSrc))
	}
	var cBatchSrc struct {
		Topic assistant.Topic `json:"topic"`
	}
	_ = json.Unmarshal(bBatchSrc, &cBatchSrc)

	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/topics/merge", http.MethodPost, fmt.Sprintf(`{"source_topic_ids":[%q,%q],"target_topic_id":%q,"title":"Unified Work Hub"}`, c2.Topic.ID, cBatchSrc.Topic.ID, cWork.Topic.ID), nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"Unified Work Hub"`) || !strings.Contains(string(b), `"merged_count":2`) {
		t.Fatalf("POST /v1/assistant/topics/merge failed: %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/topics/"+url.PathEscape(cWork.Topic.ID), http.MethodPatch, `{"channel_id":"general"}`, nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"channel_id":"general"`) {
		t.Fatalf("PATCH /v1/assistant/topics/{id} channel_id move failed: %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/topics/batch", http.MethodPost, fmt.Sprintf(`{"topic_ids":[%q],"status":"done"}`, cWork.Topic.ID), nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"status":"done"`) {
		t.Fatalf("POST /v1/assistant/topics/batch failed: %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/topics/tidy", http.MethodPost, `{}`, nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"ok":true`) {
		t.Fatalf("POST /v1/assistant/topics/tidy failed: %d (%s)", st, string(b))
	}
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/schedules", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"builtin:topic_lifecycle"`) {
		t.Fatalf("GET /v1/assistant/schedules missing builtin:topic_lifecycle: %d (%s)", st, string(b))
	}
}

func TestAssistantMCPRestartEndpoint(t *testing.T) {
	t.Parallel()
	_, eng, _, srv, _ := setupTestAssistantServer(t)

	var mu sync.Mutex
	toolsList := []string{"ping"}
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     int64  `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": "2024-11-05"}})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			mu.Lock()
			list := append([]string(nil), toolsList...)
			mu.Unlock()
			items := make([]map[string]any, 0, len(list))
			for _, name := range list {
				items = append(items, map[string]any{"name": name, "inputSchema": map[string]any{"type": "object"}})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"tools": items}})
		}
	}))
	defer mcpSrv.Close()

	cfg := assistant.DefaultConfig()
	cfg.MCPServers = []assistant.MCPServerConfig{
		{Name: "ext", Transport: "http", URL: mcpSrv.URL, Enabled: true},
		{Name: "disabled_ext", Transport: "http", URL: mcpSrv.URL, Enabled: false},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// Warm initial connection so tools/list caches ["ping"].
	if st, _, b := doRawReq(t, srv.URL+"/v1/assistant/mcp", http.MethodGet, "", nil, ""); st != http.StatusOK || !strings.Contains(string(b), `"ping"`) {
		t.Fatalf("GET /v1/assistant/mcp unexpected: %d %s", st, string(b))
	}

	// Expose a new capability and restart via POST /v1/assistant/mcp/ext/restart.
	mu.Lock()
	toolsList = []string{"ping", "new_tool"}
	mu.Unlock()
	st, _, body := doRawReq(t, srv.URL+"/v1/assistant/mcp/ext/restart", http.MethodPost, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("POST /v1/assistant/mcp/ext/restart expected 200, got %d (%s)", st, string(body))
	}
	var res assistant.MCPRestartResult
	if err := json.Unmarshal(body, &res); err != nil {
		t.Fatalf("decode restart response: %v (%s)", err, string(body))
	}
	if res.Status != "restarted" || !res.WasConnected || res.ToolCount != 2 || len(res.AddedTools) != 1 || res.AddedTools[0] != "new_tool" {
		t.Fatalf("unexpected restart result: %+v", res)
	}

	// Unknown server returns 404; disabled server returns 400.
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/mcp/missing/restart", http.MethodPost, "", nil, ""); st != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown server, got %d", st)
	}
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/mcp/disabled_ext/restart", http.MethodPost, "", nil, ""); st != http.StatusBadRequest {
		t.Fatalf("expected 400 for disabled server, got %d", st)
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

func TestAssistantAttentionSummaryChannelsAndTopicPatch(t *testing.T) {
	t.Parallel()
	_, eng, _, srv, _ := setupTestAssistantServer(t)

	cfg := assistant.DefaultConfig()
	cfg.Enabled = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	if _, err := eng.Store().UpsertChannel("work", "#work", "Work", ""); err != nil {
		t.Fatal(err)
	}
	top, err := eng.Store().CreateTopic(assistant.Topic{
		ChannelID:    "work",
		ContextEpoch: 1,
		Title:        "CI triage item",
		Status:       assistant.TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}

	// PATCH needs_user=true updates topic, /v1/overview, and /v1/assistant/channels attention_count.
	st, _, body := doRawReq(t, srv.URL+"/v1/assistant/topics/"+top.ID, http.MethodPatch, `{"needs_user":true}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"needs_user":true`) {
		t.Fatalf("PATCH /v1/assistant/topics/{id} needs_user=true unexpected: %d %s", st, string(body))
	}

	st, _, ovBody := doRawReq(t, srv.URL+"/v1/overview", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET /v1/overview unexpected: %d", st)
	}
	var ov struct {
		Assistant struct {
			NeedsUserTopics  int            `json:"needs_user_topics"`
			ChannelAttention map[string]int `json:"channel_attention"`
		} `json:"assistant"`
	}
	if err := json.Unmarshal(ovBody, &ov); err != nil {
		t.Fatal(err)
	}
	if ov.Assistant.NeedsUserTopics != 1 || ov.Assistant.ChannelAttention["work"] != 1 {
		t.Fatalf("expected needs_user_topics=1 and work attention=1, got %+v", ov.Assistant)
	}

	st, _, chBody := doRawReq(t, srv.URL+"/v1/assistant/channels", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET /v1/assistant/channels unexpected: %d", st)
	}
	var chRes struct {
		Channels []assistant.Channel `json:"channels"`
	}
	if err := json.Unmarshal(chBody, &chRes); err != nil {
		t.Fatal(err)
	}
	var opsCount int
	for _, ch := range chRes.Channels {
		if ch.ID == "work" {
			opsCount = ch.AttentionCount
		}
	}
	if opsCount != 1 {
		t.Fatalf("expected work attention_count=1, got %d (%+v)", opsCount, chRes.Channels)
	}

	// PATCH status=done clears needs_user and drops attention counts back to 0.
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/topics/"+top.ID, http.MethodPatch, `{"status":"done"}`, nil, "")
	if st != http.StatusOK || strings.Contains(string(body), `"needs_user":true`) {
		t.Fatalf("PATCH /v1/assistant/topics/{id} status=done unexpected: %d %s", st, string(body))
	}
	st, _, ovBody2 := doRawReq(t, srv.URL+"/v1/overview", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatal(st)
	}
	var ov2 struct {
		Assistant struct {
			NeedsUserTopics int `json:"needs_user_topics"`
		} `json:"assistant"`
	}
	_ = json.Unmarshal(ovBody2, &ov2)
	if ov2.Assistant.NeedsUserTopics != 0 {
		t.Fatalf("expected needs_user_topics=0 after done, got %+v", ov2.Assistant)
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

func TestApprovalDecidePayloads(t *testing.T) {
	t.Parallel()
	_, eng, _, srv, _ := setupTestAssistantServer(t)
	stStore := eng.Store()

	mkApr := func(id string) string {
		apr, err := stStore.CreateApproval(assistant.Approval{
			ID:        id,
			ChannelID: "general",
			ToolName:  "write_file",
			ArgsJSON:  `{"path":"foo.txt"}`,
			Summary:   "Write foo.txt",
		})
		if err != nil {
			t.Fatal(err)
		}
		return apr.ID
	}

	cases := []struct {
		name       string
		payload    string
		wantStatus int
		wantState  string
	}{
		{name: "decision approve", payload: `{"decision":"approve"}`, wantStatus: http.StatusOK, wantState: "approved"},
		{name: "decision deny", payload: `{"decision":"deny"}`, wantStatus: http.StatusOK, wantState: "denied"},
		{name: "legacy approve true", payload: `{"approve":true}`, wantStatus: http.StatusOK, wantState: "approved"},
		{name: "legacy approve false", payload: `{"approve":false}`, wantStatus: http.StatusOK, wantState: "denied"},
		{name: "empty body", payload: `{}`, wantStatus: http.StatusBadRequest},
	}

	for i, tc := range cases {
		id := mkApr(fmt.Sprintf("apr-decide-%d", i))
		st, _, body := doRawReq(t, srv.URL+"/v1/assistant/approvals/"+id+"/decide", http.MethodPost, tc.payload, nil, "")
		if st != tc.wantStatus {
			t.Fatalf("%s: expected status %d, got %d (%s)", tc.name, tc.wantStatus, st, string(body))
		}
		if tc.wantState != "" {
			var res struct {
				Approval assistant.Approval `json:"approval"`
			}
			if err := json.Unmarshal(body, &res); err != nil {
				t.Fatalf("%s: decode response: %v", tc.name, err)
			}
			if res.Approval.Status != tc.wantState {
				t.Fatalf("%s: expected approval status %q, got %q", tc.name, tc.wantState, res.Approval.Status)
			}
		}
	}
}

func TestAssistantSchedulesAndTimerPatchHTTPRoutes(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")

	// 1. Create a cron timer.
	st, _, body := doRawReq(t, srv.URL+"/v1/assistant/timers", http.MethodPost,
		`{"channel_id":"briefing","name":"weekly-brag","prompt":"Draft weekly brag","schedule_kind":"cron","cron_expr":"0 16 * * 5"}`,
		nil, "")
	if st != http.StatusOK {
		t.Fatalf("POST /v1/assistant/timers expected 200, got %d (%s)", st, string(body))
	}
	var tmrResp struct {
		Timer assistant.Timer `json:"timer"`
	}
	if err := json.Unmarshal(body, &tmrResp); err != nil {
		t.Fatal(err)
	}

	// 2. GET /v1/assistant/schedules aggregates timers + builtin schedules.
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/schedules?include_inactive=1", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET /v1/assistant/schedules expected 200, got %d (%s)", st, string(body))
	}
	var sv assistant.SchedulesView
	if err := json.Unmarshal(body, &sv); err != nil {
		t.Fatal(err)
	}
	if len(sv.Timers) != 1 || sv.Timers[0].ID != tmrResp.Timer.ID {
		t.Fatalf("unexpected schedules view: %+v", sv)
	}
	if sv.Counts.ActiveTimers != 1 {
		t.Fatalf("unexpected schedules counts: %+v", sv.Counts)
	}

	// 3. PATCH /v1/assistant/timers/{id} pauses and updates prompt.
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/timers/"+tmrResp.Timer.ID, http.MethodPatch,
		`{"enabled":false,"prompt":"Updated brag prompt"}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"enabled":false`) || !strings.Contains(string(body), `"Updated brag prompt"`) {
		t.Fatalf("PATCH /v1/assistant/timers/{id} unexpected: %d %s", st, string(body))
	}

	// 4. GET /v1/overview includes active_schedules.
	st, _, body = doRawReq(t, srv.URL+"/v1/overview", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"active_schedules"`) {
		t.Fatalf("GET /v1/overview expected active_schedules, got %d %s", st, string(body))
	}

	// 5. Managed device gets 403 on schedule and timer patch routes.
	f.IdentifyOverride = func(string) *registry.Device { return office }
	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/v1/assistant/schedules"},
		{http.MethodPatch, "/v1/assistant/timers/" + tmrResp.Timer.ID},
	} {
		st, _, _ := doRawReq(t, srv.URL+tc.path, tc.method, `{}`, nil, "")
		if st != http.StatusForbidden {
			t.Fatalf("managed %s %s expected 403, got %d", tc.method, tc.path, st)
		}
	}
}

func TestAssistantWatchDeleteHTTPRoute(t *testing.T) {
	t.Parallel()
	f, srv, tmp := setupTestServer(t)
	_, office := approveTestDevice(t, f, tmp, "office", "mac", "managed")

	watch, err := f.Agents.CreateWatch(agents.CreateWatchParams{
		WatcherDevice:  agents.AssistantDevice,
		WatcherSession: agents.AssistantSessionID("work"),
		TargetDevice:   "laptop",
		TargetName:     "demo-session",
		AllowPending:   true,
	})
	if err != nil {
		t.Fatalf("CreateWatch: %v", err)
	}

	st, _, body := doRawReq(t, srv.URL+"/v1/assistant/schedules?include_inactive=1", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET /v1/assistant/schedules expected 200, got %d (%s)", st, string(body))
	}
	var sv assistant.SchedulesView
	if err := json.Unmarshal(body, &sv); err != nil {
		t.Fatal(err)
	}
	if len(sv.Watches) != 1 || sv.Watches[0].ID != watch.ID {
		t.Fatalf("expected watch %s in schedules, got %+v", watch.ID, sv.Watches)
	}

	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/watches/not-a-watch", http.MethodDelete, "", nil, "")
	if st != http.StatusBadRequest {
		t.Fatalf("DELETE invalid watch id expected 400, got %d (%s)", st, string(body))
	}

	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/watches/"+watch.ID, http.MethodDelete, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"deleted":1`) {
		t.Fatalf("DELETE /v1/assistant/watches/{id} expected 200 deleted=1, got %d (%s)", st, string(body))
	}

	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/schedules?include_inactive=1", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET /v1/assistant/schedules after delete expected 200, got %d (%s)", st, string(body))
	}
	var svAfter assistant.SchedulesView
	if err := json.Unmarshal(body, &svAfter); err != nil {
		t.Fatal(err)
	}
	if len(svAfter.Watches) != 0 {
		t.Fatalf("expected 0 watches after delete, got %+v", svAfter.Watches)
	}

	f.IdentifyOverride = func(string) *registry.Device { return office }
	st, _, _ = doRawReq(t, srv.URL+"/v1/assistant/watches/w-123", http.MethodDelete, "", nil, "")
	if st != http.StatusForbidden {
		t.Fatalf("managed DELETE /v1/assistant/watches/{id} expected 403, got %d", st)
	}
}

func TestAssistantTopicModelHTTPPersistence(t *testing.T) {
	t.Parallel()
	_, eng, _, srv, _ := setupTestAssistantServer(t)
	cfg := assistant.DefaultConfig()
	cfg.Enabled = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// POST /v1/assistant/topics with optional model persists it.
	st, _, body := doRawReq(t, srv.URL+"/v1/assistant/topics", http.MethodPost,
		`{"channel":"general","title":"Model Topic","model":"anthropic/claude-sonnet-5.5"}`, nil, "")
	if st != http.StatusCreated || !strings.Contains(string(body), `"model":"anthropic/claude-sonnet-5.5"`) {
		t.Fatalf("POST /v1/assistant/topics with model unexpected: %d %s", st, string(body))
	}
	var created struct {
		Topic assistant.Topic `json:"topic"`
	}
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatal(err)
	}

	// PATCH /v1/assistant/topics/{id} updates model and surfaces in GET /topics and GET /messages.
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/topics/"+url.PathEscape(created.Topic.ID), http.MethodPatch,
		`{"model":"google/gemini-4-neon"}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"model":"google/gemini-4-neon"`) {
		t.Fatalf("PATCH /v1/assistant/topics/{id} model unexpected: %d %s", st, string(body))
	}

	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/topics?channel=general", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"model":"google/gemini-4-neon"`) {
		t.Fatalf("GET /v1/assistant/topics missing persisted model: %d %s", st, string(body))
	}

	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/messages?channel=general&limit=20", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"model":"google/gemini-4-neon"`) {
		t.Fatalf("GET /v1/assistant/messages missing persisted topic model: %d %s", st, string(body))
	}

	// PATCH {"model":""} clears persisted topic model.
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/topics/"+url.PathEscape(created.Topic.ID), http.MethodPatch,
		`{"model":""}`, nil, "")
	if st != http.StatusOK || strings.Contains(string(body), `"model":`) {
		t.Fatalf("PATCH /v1/assistant/topics/{id} clear model unexpected: %d %s", st, string(body))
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

func TestAssistantReadReceiptsAndPresenceHTTP(t *testing.T) {
	t.Parallel()
	_, eng, _, srv, _ := setupTestAssistantServer(t)

	// 1. Extended POST /v1/assistant/presence accepts visible, active, route, channel_id, topic_id.
	presBody := `{"visible":true,"active":true,"route":"chat","channel_id":"general","topic_id":"t-1"}`
	st, _, rawPres := doRawReq(t, srv.URL+"/v1/assistant/presence", http.MethodPost, presBody, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawPres), `"ok":true`) {
		t.Fatalf("POST /v1/assistant/presence failed: %d %s", st, string(rawPres))
	}

	// 2. POST /v1/assistant/receipts records channel watermark, messages, approvals, and outbox items.
	recBody := `{"source":"web","channel_id":"general","up_to_message_id":42,"approval_ids":["apr-http-1"],"outbox_ids":[9]}`
	st, _, rawRec := doRawReq(t, srv.URL+"/v1/assistant/receipts", http.MethodPost, recBody, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawRec), `"recorded":3`) {
		t.Fatalf("POST /v1/assistant/receipts expected recorded:3, got %d %s", st, string(rawRec))
	}
	if !eng.IsMessageRead("general", 42) || !eng.IsApprovalReadOrDecided("apr-http-1") || !eng.IsOutboxRead(9) {
		t.Fatal("expected receipts recorded via HTTP to be readable from Engine")
	}

	// Record another receipt in fleet-ops and verify GET filtering.
	if st, _, _ := doRawReq(t, srv.URL+"/v1/assistant/receipts", http.MethodPost, `{"channel_id":"fleet-ops","approval_ids":["apr-http-2"]}`, nil, ""); st != http.StatusOK {
		t.Fatalf("POST /v1/assistant/receipts fleet-ops failed: %d", st)
	}
	st, _, rawList := doRawReq(t, srv.URL+"/v1/assistant/receipts?channel=fleet-ops&limit=10", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET /v1/assistant/receipts failed: %d %s", st, string(rawList))
	}
	var listRes struct {
		Receipts []assistant.ReadReceipt `json:"receipts"`
	}
	if err := json.Unmarshal(rawList, &listRes); err != nil {
		t.Fatalf("unmarshal receipts failed: %v", err)
	}
	if len(listRes.Receipts) != 1 || listRes.Receipts[0].ItemID != "apr-http-2" {
		t.Fatalf("expected 1 receipt for fleet-ops filter, got %+v", listRes.Receipts)
	}
}

func TestApprovalDecideBroadcastsAndClearsPending(t *testing.T) {
	t.Parallel()
	_, eng, _, srv, _ := setupTestAssistantServer(t)
	stStore := eng.Store()

	doneTopic, err := stStore.CreateTopic(assistant.Topic{
		ChannelID:    "general",
		ContextEpoch: 1,
		Title:        "Closed Topic",
		Status:       assistant.TopicStatusDone,
	})
	if err != nil {
		t.Fatal(err)
	}
	openTopic, err := stStore.CreateTopic(assistant.Topic{
		ChannelID:    "general",
		ContextEpoch: 1,
		Title:        "Open Topic",
		Status:       assistant.TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}

	aprOpen, err := stStore.CreateApproval(assistant.Approval{
		ID:        "apr-http-open",
		ChannelID: "general",
		TopicID:   openTopic.ID,
		ToolName:  "vault_write",
		ArgsJSON:  `{"path":"Projects/Open.md"}`,
		Summary:   "Write Open.md",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stStore.CreateApproval(assistant.Approval{
		ID:        "apr-http-closed",
		ChannelID: "general",
		TopicID:   doneTopic.ID,
		ToolName:  "vault_write",
		ArgsJSON:  `{"path":"Projects/Closed.md"}`,
		Summary:   "Closed topic approval",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := stStore.CreateApproval(assistant.Approval{
		ID:        "apr-http-ops",
		ChannelID: "fleet-ops",
		ToolName:  "vault_write",
		ArgsJSON:  `{"path":"Projects/Ops.md"}`,
		Summary:   "Ops approval",
	}); err != nil {
		t.Fatal(err)
	}

	// Filtered active_only + channel returns only general's ongoing approval.
	st, _, rawFiltered := doRawReq(t, srv.URL+"/v1/assistant/approvals?status=pending&channel=general&active_only=1&limit=20", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET filtered approvals failed: %d %s", st, string(rawFiltered))
	}
	var filteredRes struct {
		Approvals []assistant.Approval `json:"approvals"`
	}
	if err := json.Unmarshal(rawFiltered, &filteredRes); err != nil {
		t.Fatal(err)
	}
	if len(filteredRes.Approvals) != 1 || filteredRes.Approvals[0].ID != aprOpen.ID {
		t.Fatalf("expected only %s in filtered general active pending approvals, got %+v", aprOpen.ID, filteredRes.Approvals)
	}

	// Subscribe to SSE before deciding so we verify connected clients receive approval_decided and attention_updated.
	sub, _ := eng.SubscribeWithSeq()
	defer eng.Unsubscribe(sub)

	st, _, rawDecide := doRawReq(t, srv.URL+"/v1/assistant/approvals/"+aprOpen.ID+"/decide", http.MethodPost, `{"decision":"approve"}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("POST decide failed: %d %s", st, string(rawDecide))
	}
	var decideRes struct {
		Approval assistant.Approval `json:"approval"`
	}
	if err := json.Unmarshal(rawDecide, &decideRes); err != nil || decideRes.Approval.Status != "approved" {
		t.Fatalf("expected approved status in decide response, got %s (%v)", string(rawDecide), err)
	}

	var gotDecided, gotAttention bool
	dl := time.After(2 * time.Second)
	for !gotDecided || !gotAttention {
		select {
		case ev := <-sub:
			if ev.Type == "approval_decided" {
				if apr, ok := ev.Data.(assistant.Approval); ok && apr.ID == aprOpen.ID && apr.Status == "approved" {
					gotDecided = true
				}
			}
			if ev.Type == "attention_updated" {
				gotAttention = true
			}
		case <-dl:
			t.Fatalf("timed out waiting for SSE broadcast (gotDecided=%v gotAttention=%v)", gotDecided, gotAttention)
		}
	}

	// Subsequent filtered GET returns 0 pending approvals for general.
	st, _, rawAfter := doRawReq(t, srv.URL+"/v1/assistant/approvals?status=pending&channel=general&active_only=1&limit=20", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET approvals after decide failed: %d %s", st, string(rawAfter))
	}
	var afterRes struct {
		Approvals []assistant.Approval `json:"approvals"`
	}
	if err := json.Unmarshal(rawAfter, &afterRes); err != nil {
		t.Fatal(err)
	}
	if len(afterRes.Approvals) != 0 {
		t.Fatalf("expected 0 pending approvals in general after decide, got %+v", afterRes.Approvals)
	}
}

type failingSSEWriter struct {
	hdr       http.Header
	status    int
	failAfter int
	writes    int
	flushes   int
}

func newFailingSSEWriter(failAfter int) *failingSSEWriter {
	return &failingSSEWriter{hdr: make(http.Header), failAfter: failAfter}
}

func (f *failingSSEWriter) Header() http.Header        { return f.hdr }
func (f *failingSSEWriter) WriteHeader(statusCode int) { f.status = statusCode }
func (f *failingSSEWriter) Flush()                     { f.flushes++ }
func (f *failingSSEWriter) Write(p []byte) (int, error) {
	f.writes++
	if f.writes > f.failAfter {
		return 0, errors.New("client disconnected")
	}
	return len(p), nil
}

func TestAssistantSSEExitsOnCloseAndWriteErrors(t *testing.T) {
	t.Parallel()
	// 1. Closed subscriber channel returns immediately instead of busy-looping.
	sub := make(chan assistant.StreamEvent)
	close(sub)
	fw := newFailingSSEWriter(100)
	req := httptest.NewRequest(http.MethodGet, "/v1/assistant/stream", nil)
	done := make(chan error, 1)
	go func() {
		done <- serveAssistantSSE(fw, req, sub, time.Hour, 0)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("expected nil on closed sub, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("serveAssistantSSE did not exit when sub closed")
	}

	// 2. Write error on initial ready event exits immediately.
	sub2 := make(chan assistant.StreamEvent)
	ctx2, cancel2 := context.WithCancel(t.Context())
	defer cancel2()
	req2 := httptest.NewRequest(http.MethodGet, "/v1/assistant/stream", nil).WithContext(ctx2)
	if err := serveAssistantSSE(newFailingSSEWriter(0), req2, sub2, time.Hour, 0); err != nil {
		t.Fatalf("expected nil on initial write error, got %v", err)
	}

	// 3. Write error on keepalive exits immediately.
	sub3 := make(chan assistant.StreamEvent)
	ctx3, cancel3 := context.WithCancel(t.Context())
	defer cancel3()
	req3 := httptest.NewRequest(http.MethodGet, "/v1/assistant/stream", nil).WithContext(ctx3)
	done3 := make(chan error, 1)
	go func() {
		done3 <- serveAssistantSSE(newFailingSSEWriter(1), req3, sub3, 10*time.Millisecond, 0)
	}()
	select {
	case err := <-done3:
		if err != nil {
			t.Fatalf("expected nil on keepalive write error, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("serveAssistantSSE did not exit on keepalive write error")
	}

	// 4. Write error on event write exits immediately.
	sub4 := make(chan assistant.StreamEvent, 1)
	sub4 <- assistant.StreamEvent{Type: "ping", Data: map[string]any{"ok": true}}
	ctx4, cancel4 := context.WithCancel(t.Context())
	defer cancel4()
	req4 := httptest.NewRequest(http.MethodGet, "/v1/assistant/stream", nil).WithContext(ctx4)
	done4 := make(chan error, 1)
	go func() {
		done4 <- serveAssistantSSE(newFailingSSEWriter(1), req4, sub4, time.Hour, 0)
	}()
	select {
	case err := <-done4:
		if err != nil {
			t.Fatalf("expected nil on event write error, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("serveAssistantSSE did not exit on event write error")
	}
}

func TestAssistantTTSEndpoint(t *testing.T) {
	t.Parallel()
	mockTTS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/audio/speech" {
			http.NotFound(w, r)
			return
		}
		var req map[string]any
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatalf("decode upstream tts payload: %v", err)
		}
		if req["input"] != "Hello from Fleet." {
			t.Fatalf("unexpected upstream tts text: %v", req["input"])
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte("MP3-AUDIO-BYTES"))
	}))
	defer mockTTS.Close()

	_, eng, _, srv, _ := setupTestAssistantServer(t)
	cfg := assistant.DefaultConfig()
	cfg.TTS = assistant.TTSConfig{
		Provider: "openai",
		BaseURL:  mockTTS.URL,
		APIKey:   "sk-test-tts",
		Voice:    "alloy",
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}

	st, hdr, raw := doRawReq(t, srv.URL+"/v1/assistant/tts", http.MethodPost, `{"text":"**Hello** from [Fleet](https://example.com)."}`, map[string]string{"Content-Type": "application/json"}, "")
	if st != http.StatusOK {
		t.Fatalf("POST /v1/assistant/tts failed: %d %s", st, string(raw))
	}
	if ct := hdr.Get("Content-Type"); ct != "audio/mpeg" {
		t.Fatalf("expected audio/mpeg Content-Type, got %q", ct)
	}
	if prov := hdr.Get("X-Fleet-TTS-Provider"); prov != "openai" {
		t.Fatalf("expected openai provider header, got %q", prov)
	}
	if string(raw) != "MP3-AUDIO-BYTES" {
		t.Fatalf("unexpected audio body: %q", string(raw))
	}

	stErr, _, _ := doRawReq(t, srv.URL+"/v1/assistant/tts", http.MethodPost, `{"text":""}`, map[string]string{"Content-Type": "application/json"}, "")
	if stErr != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty tts text, got %d", stErr)
	}

	stAdd, _, rawAdd := doRawReq(t, srv.URL+"/v1/assistant/speech-hints", http.MethodPost, `{"add":["OpenRouter","Kokoro"]}`, map[string]string{"Content-Type": "application/json"}, "")
	if stAdd != http.StatusOK || !strings.Contains(string(rawAdd), "Kokoro") {
		t.Fatalf("POST /v1/assistant/speech-hints failed: %d %s", stAdd, string(rawAdd))
	}
	stGet, _, rawGet := doRawReq(t, srv.URL+"/v1/assistant/speech-hints", http.MethodGet, "", nil, "")
	if stGet != http.StatusOK || !strings.Contains(string(rawGet), "OpenRouter") || !strings.Contains(string(rawGet), "Charm") {
		t.Fatalf("GET /v1/assistant/speech-hints failed: %d %s", stGet, string(rawGet))
	}
}

func TestAssistantAuthGrantsAndHITLPolicyAPI(t *testing.T) {
	t.Parallel()
	_, srv, _ := setupTestServer(t)

	// 1. Grant domain-scoped authorization via POST /v1/assistant/channels/general/auth-grant and see it in /v1/assistant/messages.
	stGrant, _, rawGrant := doRawReq(t, srv.URL+"/v1/assistant/channels/general/auth-grant", http.MethodPost, `{"domain":"agents","mode":"ttl_30m","purpose":"deploy fixes"}`, map[string]string{"Content-Type": "application/json"}, "")
	if stGrant != http.StatusOK || !strings.Contains(string(rawGrant), `"ttl_30m"`) || !strings.Contains(string(rawGrant), `"deploy fixes"`) {
		t.Fatalf("POST auth-grant failed: %d %s", stGrant, string(rawGrant))
	}

	stMsgs, _, rawMsgs := doRawReq(t, srv.URL+"/v1/assistant/messages?channel=general", http.MethodGet, "", nil, "")
	if stMsgs != http.StatusOK || !strings.Contains(string(rawMsgs), `"auth_grants"`) || !strings.Contains(string(rawMsgs), `"deploy fixes"`) {
		t.Fatalf("GET /v1/assistant/messages missing auth_grants: %d %s", stMsgs, string(rawMsgs))
	}

	// 2. Inspect and update HITL policy via GET/PUT /v1/assistant/hitl.
	stPut, _, rawPut := doRawReq(t, srv.URL+"/v1/assistant/hitl", http.MethodPut, `{
		"default_grant_duration": "ttl_2h",
		"default_policy": {"domains": {"vault": "auto"}},
		"channel_policies": {"general": {"domains": {"agents": "ask"}}}
	}`, map[string]string{"Content-Type": "application/json"}, "")
	if stPut != http.StatusOK || !strings.Contains(string(rawPut), `"ttl_2h"`) {
		t.Fatalf("PUT /v1/assistant/hitl failed: %d %s", stPut, string(rawPut))
	}

	stHitl, _, rawHitl := doRawReq(t, srv.URL+"/v1/assistant/hitl?channel=general", http.MethodGet, "", nil, "")
	if stHitl != http.StatusOK || !strings.Contains(string(rawHitl), `"ttl_2h"`) || !strings.Contains(string(rawHitl), `"deploy fixes"`) {
		t.Fatalf("GET /v1/assistant/hitl failed: %d %s", stHitl, string(rawHitl))
	}

	// 3. Revoke via DELETE /v1/assistant/channels/general/auth-grant.
	stDel, _, _ := doRawReq(t, srv.URL+"/v1/assistant/channels/general/auth-grant?domain=agents", http.MethodDelete, "", nil, "")
	if stDel != http.StatusOK {
		t.Fatalf("DELETE auth-grant failed: %d", stDel)
	}
	_, _, rawMsgsAfter := doRawReq(t, srv.URL+"/v1/assistant/messages?channel=general", http.MethodGet, "", nil, "")
	if strings.Contains(string(rawMsgsAfter), `"deploy fixes"`) {
		t.Fatalf("expected auth_grant revoked from /v1/assistant/messages, got %s", string(rawMsgsAfter))
	}

	// 4. DELETE /v1/assistant/channels/{id} removes custom channel and rejects system channels.
	if stCr, _, crB := doRawReq(t, srv.URL+"/v1/assistant/channels", http.MethodPost, `{"id":"custom-del","title":"#custom-del"}`, nil, ""); stCr != http.StatusOK {
		t.Fatalf("POST /v1/assistant/channels custom-del failed: %d (%s)", stCr, string(crB))
	}
	if stBad, _, _ := doRawReq(t, srv.URL+"/v1/assistant/channels/general", http.MethodDelete, "", nil, ""); stBad != http.StatusBadRequest {
		t.Fatalf("DELETE /v1/assistant/channels/general expected 400, got %d", stBad)
	}
	if stDelCh, _, delBody := doRawReq(t, srv.URL+"/v1/assistant/channels/custom-del", http.MethodDelete, "", nil, ""); stDelCh != http.StatusOK || !strings.Contains(string(delBody), `"deleted":"custom-del"`) {
		t.Fatalf("DELETE /v1/assistant/channels/custom-del expected 200, got %d (%s)", stDelCh, string(delBody))
	}
}

func TestDigestPacketsAndBriefingHTTPRoutes(t *testing.T) {
	t.Parallel()
	_, eng, _, srv, _ := setupTestAssistantServer(t)
	stStore := eng.Store()

	now := time.Now().UTC()
	var pktIDs []string
	for idx, spec := range []struct {
		cat, ch, subj, title, sev string
	}{
		{"github", "work", "github:org/repo#10", "PR #10 opened", "info"},
		{"infra", "general", "host:web-1", "High CPU on web-1", "warn"},
		{"slack", "work", "slack:work:C555:1700.1", "Slack thread noise", "info"},
	} {
		pkt, _, err := stStore.AppendEventToDigestPacket(assistant.AppendDigestEventInput{
			TraceKey: spec.subj, Category: spec.cat, Subject: spec.subj, SuggestedChannel: spec.ch,
			Title: spec.title, Severity: spec.sev, Trusted: true,
			SettleTier: assistant.SettleTierConfig{ID: "fast", MaxEventsPerPacket: 10},
			RawEvent: assistant.DigestRawEvent{
				RawEventID: int64(200 + idx), EventType: spec.cat + ".event", Source: spec.cat, Title: spec.title, Severity: spec.sev, Trusted: true,
			},
			Now: now.Add(-time.Duration(idx) * time.Second),
		})
		if err != nil {
			t.Fatal(err)
		}
		pktIDs = append(pktIDs, pkt.ID)
	}

	// 1. GET /v1/assistant/triage/digests paginates collecting packets.
	st, _, rawPage1 := doRawReq(t, srv.URL+"/v1/assistant/triage/digests?packet_state=collecting&limit=2", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET /v1/assistant/triage/digests page 1 failed: %d %s", st, string(rawPage1))
	}
	var page1 assistant.DigestPage
	if err := json.Unmarshal(rawPage1, &page1); err != nil {
		t.Fatal(err)
	}
	if len(page1.Items) != 2 || !page1.HasMore || page1.NextCursor == "" || page1.CollectingCount != 3 {
		t.Fatalf("unexpected digest packet page1: %+v", page1)
	}
	st, _, rawPage2 := doRawReq(t, srv.URL+"/v1/assistant/triage/digests?packet_state=collecting&limit=2&before="+url.QueryEscape(page1.NextCursor), http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET /v1/assistant/triage/digests page 2 failed: %d %s", st, string(rawPage2))
	}
	var page2 assistant.DigestPage
	_ = json.Unmarshal(rawPage2, &page2)
	if len(page2.Items) != 1 || page2.HasMore {
		t.Fatalf("unexpected digest packet page2: %+v", page2)
	}

	// 2. GET /v1/assistant/triage/digests/{id} returns raw_events.
	st, _, rawSingle := doRawReq(t, srv.URL+"/v1/assistant/triage/digests/"+pktIDs[0], http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawSingle), pktIDs[0]) {
		t.Fatalf("GET /v1/assistant/triage/digests/{id} failed: %d %s", st, string(rawSingle))
	}

	// 3. POST /v1/assistant/triage/digests/{id}/triage seals and triages one packet -> GET /v1/assistant/briefing + /digests.
	st, _, rawForce := doRawReq(t, srv.URL+"/v1/assistant/triage/digests/"+pktIDs[1]+"/triage", http.MethodPost, `{}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawForce), `"packet_state":"triaged"`) {
		t.Fatalf("POST /v1/assistant/triage/digests/{id}/triage failed: %d %s", st, string(rawForce))
	}
	st, _, rawBoard := doRawReq(t, srv.URL+"/v1/assistant/briefing", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawBoard), "High CPU on web-1") {
		t.Fatalf("GET /v1/assistant/briefing missing triaged item: %d %s", st, string(rawBoard))
	}
	var board assistant.LiveBriefingBoard
	_ = json.Unmarshal(rawBoard, &board)
	if len(board.Items) != 1 {
		t.Fatalf("expected 1 briefing item on board, got %+v", board.Items)
	}
	st, _, rawLinks := doRawReq(t, srv.URL+"/v1/assistant/briefing/"+board.Items[0].ID+"/digests", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawLinks), pktIDs[1]) {
		t.Fatalf("GET /v1/assistant/briefing/{id}/digests failed: %d %s", st, string(rawLinks))
	}
}

func TestAssistantEscalateBusEventHTTPRoute(t *testing.T) {
	t.Parallel()
	f, eng, _, srv, _ := setupTestAssistantServer(t)

	if _, err := eng.Store().UpsertChannel("work", "#work", "Work", ""); err != nil {
		t.Fatal(err)
	}

	ev, created, err := f.Events.Publish(events.Event{
		Type:     "infra.alert",
		Severity: "error",
		Source:   "node:office",
		Title:    "Disk usage above 90%",
		Summary:  "/var/lib/docker near capacity",
	})
	if err != nil || !created {
		t.Fatalf("Publish event failed: created=%v err=%v", created, err)
	}

	st, _, rawEsc := doRawReq(
		t,
		fmt.Sprintf("%s/v1/assistant/events/%d/escalate", srv.URL, ev.ID),
		http.MethodPost,
		`{"channel_id":"work","note":"Prune unused images"}`,
		nil,
		"",
	)
	if st != http.StatusOK || !strings.Contains(string(rawEsc), `"channel_id":"work"`) || !strings.Contains(string(rawEsc), `"topic_id":"`) {
		t.Fatalf("POST /v1/assistant/events/%d/escalate failed: %d %s", ev.ID, st, string(rawEsc))
	}

	stBad, _, _ := doRawReq(t, srv.URL+"/v1/assistant/events/not-a-number/escalate", http.MethodPost, `{}`, nil, "")
	if stBad != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid event id, got %d", stBad)
	}
}

func TestAssistantInboxQueueAndCancelHTTPRoutes(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := assistant.Open(
		filepath.Join(tmp, "assistant.db"),
		filepath.Join(tmp, "assistant.json"),
		filepath.Join(tmp, "vault"),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	callerGroup := "admin"
	mux := http.NewServeMux()
	routeFn := func(adminOnly bool, fn func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			dev := &registry.Device{Name: "laptop", Grp: callerGroup}
			if adminOnly && dev.Grp != "admin" {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "admin required"})
				return
			}
			if err := fn(w, r, dev); err != nil {
				status := http.StatusInternalServerError
				var se interface{ HTTPStatus() int }
				if errors.As(err, &se) {
					status = se.HTTPStatus()
				}
				writeJSON(w, status, map[string]string{"error": err.Error()})
			}
		}
	}
	registerAssistantRoutes(mux, eng, routeFn)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	stStore := eng.Store()

	evQueued, ins, err := stStore.EnqueueInboxTopic("general", "top-q1", "event", "http-q-1", map[string]any{"prompt": "Queued item"}, "")
	if err != nil || !ins {
		t.Fatalf("EnqueueInboxTopic failed: ins=%v err=%v", ins, err)
	}

	st, _, rawList := doRawReq(t, srv.URL+"/v1/assistant/inbox?status=queued&limit=10", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawList), `"queued":1`) || !strings.Contains(string(rawList), `"workers":`) || !strings.Contains(string(rawList), "Queued item") {
		t.Fatalf("GET /v1/assistant/inbox unexpected: %d %s", st, string(rawList))
	}

	st, _, rawCancel := doRawReq(t, fmt.Sprintf("%s/v1/assistant/inbox/%d/cancel", srv.URL, evQueued.ID), http.MethodPost, `{}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawCancel), `"cancelled":true`) || !strings.Contains(string(rawCancel), `"status":"cancelled"`) {
		t.Fatalf("POST /v1/assistant/inbox/{id}/cancel failed: %d %s", st, string(rawCancel))
	}

	st, _, rawRetry := doRawReq(t, fmt.Sprintf("%s/v1/assistant/inbox/%d/retry", srv.URL, evQueued.ID), http.MethodPost, `{}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawRetry), `"status":"queued"`) {
		t.Fatalf("POST /v1/assistant/inbox/{id}/retry failed: %d %s", st, string(rawRetry))
	}

	st, _, rawStop := doRawReq(t, fmt.Sprintf("%s/v1/assistant/inbox/%d/stop", srv.URL, evQueued.ID), http.MethodPost, `{}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawStop), `"ok":true`) {
		t.Fatalf("POST /v1/assistant/inbox/{id}/stop failed: %d %s", st, string(rawStop))
	}

	st, _, rawRun := doRawReq(t, fmt.Sprintf("%s/v1/assistant/inbox/%d/run", srv.URL, evQueued.ID), http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawRun), `"inbox":`) || !strings.Contains(string(rawRun), `"steps":`) {
		t.Fatalf("GET /v1/assistant/inbox/{id}/run failed: %d %s", st, string(rawRun))
	}

	st, _, rawEsc := doRawReq(t, fmt.Sprintf("%s/v1/assistant/inbox/%d/escalate", srv.URL, evQueued.ID), http.MethodPost, `{"channel_id":"general"}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawEsc), `"topic_id":`) {
		t.Fatalf("POST /v1/assistant/inbox/{id}/escalate failed: %d %s", st, string(rawEsc))
	}

	topPol, _ := stStore.CreateTopic(assistant.Topic{ChannelID: "general", Title: "Strict topic"})
	st, _, rawTop := doRawReq(t, fmt.Sprintf("%s/v1/assistant/topics/%s", srv.URL, topPol.ID), http.MethodPatch, `{"approval_policy":"require_approval"}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawTop), `"require_approval"`) {
		t.Fatalf("PATCH /v1/assistant/topics/{id} approval_policy failed: %d %s", st, string(rawTop))
	}

	st, _, rawRepeat := doRawReq(t, fmt.Sprintf("%s/v1/assistant/inbox/%d/cancel", srv.URL, evQueued.ID), http.MethodPost, `{}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawRepeat), `"cancelled":false`) {
		t.Fatalf("expected repeat cancel to return cancelled=false, got %d %s", st, string(rawRepeat))
	}

	st, _, _ = doRawReq(t, srv.URL+"/v1/assistant/inbox/not-a-num/cancel", http.MethodPost, `{}`, nil, "")
	if st != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid inbox id, got %d", st)
	}

	st, _, _ = doRawReq(t, srv.URL+"/v1/assistant/inbox/999999/cancel", http.MethodPost, `{}`, nil, "")
	if st != http.StatusNotFound {
		t.Fatalf("expected 404 for missing inbox id, got %d", st)
	}

	callerGroup = "managed"
	st, _, _ = doRawReq(t, srv.URL+"/v1/assistant/inbox", http.MethodGet, "", nil, "")
	if st != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin GET /v1/assistant/inbox, got %d", st)
	}
}

func TestAssistantWidgetActionHTTP409(t *testing.T) {
	t.Parallel()
	_, eng, _, srv, _ := setupTestAssistantServer(t)
	stStore := eng.Store()
	msg, err := stStore.AppendMessage(assistant.Message{
		ChannelID:    "general",
		ContextEpoch: 1,
		Role:         "assistant",
		Content:      "Pick an option",
		Widgets: []assistant.WidgetPayload{{
			Kind: "choices",
			Data: map[string]any{
				"choices": []any{
					map[string]any{"label": "Retry", "value": "retry job"},
					map[string]any{"label": "Skip", "value": "skip job"},
				},
			},
			ActionState: &assistant.WidgetActionState{Status: "open"},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	body := fmt.Sprintf(`{"channel":"general","content":"retry job","widget_action":{"message_id":%d,"widget_index":0,"label":"Retry","choice_index":0}}`, msg.ID)
	st, _, raw := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, body, nil, "")
	if st != http.StatusAccepted {
		t.Fatalf("first widget action expected 202, got %d (%s)", st, string(raw))
	}

	updated, gErr := stStore.GetMessageByID(msg.ID)
	if gErr != nil || updated == nil || len(updated.Widgets) != 1 || updated.Widgets[0].ActionState == nil {
		t.Fatalf("expected updated widget action state, got %+v (err=%v)", updated, gErr)
	}
	if updated.Widgets[0].ActionState.Status != "selected" || updated.Widgets[0].ActionState.SelectedLabel != "Retry" {
		t.Fatalf("expected selected Retry, got %+v", updated.Widgets[0].ActionState)
	}

	st2, _, raw2 := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, body, nil, "")
	if st2 != http.StatusConflict {
		t.Fatalf("repeat widget action expected 409 Conflict, got %d (%s)", st2, string(raw2))
	}
}

func TestAssistantMessagesSnapshotSeqAndSSEReadySeq(t *testing.T) {
	t.Parallel()
	_, eng, _, srv, _ := setupTestAssistantServer(t)

	// 1. Initial GET returns snapshot_seq matching engine sequence.
	st, _, rawGet1 := doRawReq(t, srv.URL+"/v1/assistant/messages?channel=general", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET messages failed: %d %s", st, string(rawGet1))
	}
	var payload1 struct {
		SnapshotSeq uint64 `json:"snapshot_seq"`
	}
	if err := json.Unmarshal(rawGet1, &payload1); err != nil {
		t.Fatal(err)
	}

	// 2. POST returns event_seq > snapshot_seq, and subsequent GET advances snapshot_seq.
	st, _, rawPost := doRawReq(t, srv.URL+"/v1/assistant/messages", http.MethodPost, `{"channel":"general","content":"hi seq"}`, nil, "")
	if st != http.StatusAccepted {
		t.Fatalf("POST messages failed: %d %s", st, string(rawPost))
	}
	var postPayload struct {
		EventSeq uint64 `json:"event_seq"`
	}
	if err := json.Unmarshal(rawPost, &postPayload); err != nil {
		t.Fatal(err)
	}
	if postPayload.EventSeq <= payload1.SnapshotSeq {
		t.Fatalf("expected event_seq (%d) > initial snapshot_seq (%d)", postPayload.EventSeq, payload1.SnapshotSeq)
	}

	st, _, rawGet2 := doRawReq(t, srv.URL+"/v1/assistant/messages?channel=general", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("second GET messages failed: %d %s", st, string(rawGet2))
	}
	var payload2 struct {
		SnapshotSeq uint64 `json:"snapshot_seq"`
	}
	if err := json.Unmarshal(rawGet2, &payload2); err != nil {
		t.Fatal(err)
	}
	if payload2.SnapshotSeq < postPayload.EventSeq {
		t.Fatalf("expected second snapshot_seq (%d) >= event_seq (%d)", payload2.SnapshotSeq, postPayload.EventSeq)
	}

	// 3. serveAssistantSSE emits ready {"seq":<startSeq>} and includes seq + run_id in subsequent frames.
	sub, startSeq := eng.SubscribeWithSeq()
	eng.Unsubscribe(sub)

	readyChan := make(chan assistant.StreamEvent)
	close(readyChan)
	rec1 := httptest.NewRecorder()
	req1 := httptest.NewRequest(http.MethodGet, "/v1/assistant/stream", nil)
	if err := serveAssistantSSE(rec1, req1, readyChan, time.Hour, startSeq); err != nil {
		t.Fatalf("serveAssistantSSE ready failed: %v", err)
	}
	wantReady := fmt.Sprintf("event: ready\ndata: {\"seq\":%d}\n\n", startSeq)
	if !strings.Contains(rec1.Body.String(), wantReady) {
		t.Fatalf("expected %q in SSE output, got %q", wantReady, rec1.Body.String())
	}

	// Verify serveAssistantSSE preserves seq and run_id on emitted frames.
	ch := make(chan assistant.StreamEvent, 1)
	ch <- assistant.StreamEvent{
		Type:      "run.started",
		Seq:       startSeq + 1,
		RunID:     "ev-123",
		ChannelID: "general",
		Data:      assistant.ActiveRun{RunID: "ev-123", ChannelID: "general", Phase: "thinking"},
	}
	close(ch)
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/v1/assistant/stream", nil)
	if err := serveAssistantSSE(rec2, req2, ch, time.Hour, startSeq); err != nil {
		t.Fatalf("serveAssistantSSE failed: %v", err)
	}
	out2 := rec2.Body.String()
	if !strings.Contains(out2, "event: run.started") ||
		!strings.Contains(out2, fmt.Sprintf("\"seq\":%d", startSeq+1)) ||
		!strings.Contains(out2, "\"run_id\":\"ev-123\"") {
		t.Fatalf("expected seq and run_id in SSE frame, got %q", out2)
	}
}

func TestAssistantMessagesGzipNegotiation(t *testing.T) {
	t.Parallel()
	_, eng, _, srv, _ := setupTestAssistantServer(t)

	largeText := strings.Repeat("Large chat thread content line for gzip compression. ", 140)
	if _, err := eng.Store().AppendMessage(assistant.Message{
		ChannelID:    "work",
		ContextEpoch: 1,
		Role:         "assistant",
		Content:      largeText,
	}); err != nil {
		t.Fatal(err)
	}

	noDecompressClient := &http.Client{
		Transport: &http.Transport{DisableCompression: true},
	}

	// 1. Accept-Encoding: gzip returns gzipped JSON when response exceeds threshold.
	reqGz, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/v1/assistant/messages?channel=work", nil)
	if err != nil {
		t.Fatal(err)
	}
	reqGz.Header.Set("Accept-Encoding", "gzip, deflate")
	respGz, err := noDecompressClient.Do(reqGz)
	if err != nil {
		t.Fatal(err)
	}
	rawGz, readErr := io.ReadAll(respGz.Body)
	_ = respGz.Body.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if respGz.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for gzip request, got %d", respGz.StatusCode)
	}
	if got := respGz.Header.Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("expected Content-Encoding: gzip, got %q", got)
	}
	if got := respGz.Header.Get("Vary"); !strings.Contains(got, "Accept-Encoding") {
		t.Fatalf("expected Vary: Accept-Encoding, got %q", got)
	}
	gzReader, err := gzip.NewReader(bytes.NewReader(rawGz))
	if err != nil {
		t.Fatalf("gzip.NewReader failed: %v", err)
	}
	plainFromGz, err := io.ReadAll(gzReader)
	_ = gzReader.Close()
	if err != nil {
		t.Fatalf("gunzip failed: %v", err)
	}
	if !strings.Contains(string(plainFromGz), largeText) {
		t.Fatalf("expected gunzipped payload to contain message content")
	}

	// 2. Accept-Encoding: identity returns uncompressed JSON.
	reqPlain, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/v1/assistant/messages?channel=work", nil)
	if err != nil {
		t.Fatal(err)
	}
	reqPlain.Header.Set("Accept-Encoding", "identity")
	respPlain, err := noDecompressClient.Do(reqPlain)
	if err != nil {
		t.Fatal(err)
	}
	rawPlain, readPlainErr := io.ReadAll(respPlain.Body)
	_ = respPlain.Body.Close()
	if readPlainErr != nil {
		t.Fatal(readPlainErr)
	}
	if got := respPlain.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("expected empty Content-Encoding for identity, got %q", got)
	}
	if !strings.Contains(string(rawPlain), largeText) {
		t.Fatalf("expected plain payload to contain message content")
	}
}

func TestTriageAndEventRulesHTTPRoutes(t *testing.T) {
	t.Parallel()
	f, eng, _, srv, _ := setupTestAssistantServer(t)
	stStore := eng.Store()

	pubEv, _, _ := f.Events.Publish(events.Event{
		Type: "github.pr.opened", Severity: "info", Source: "github", Subject: "github:org/repo#42", Title: "Open PR #42",
	})
	pkt, _, err := stStore.AppendEventToDigestPacket(assistant.AppendDigestEventInput{
		TraceKey: "github:org/repo#42", Category: "github", Subject: "github:org/repo#42", SuggestedChannel: "general",
		Title: "PR #42 needs look", Summary: "Check CI", Severity: "info", Trusted: false,
		SettleTier: assistant.SettleTierConfig{ID: "immediate", MaxEventsPerPacket: 10},
		RawEvent: assistant.DigestRawEvent{
			RawEventID: pubEv.ID, EventType: pubEv.Type, Source: pubEv.Source, Title: pubEv.Title, Severity: pubEv.Severity,
		},
		Now: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	br, err := stStore.CreateBriefingItem(assistant.BriefingItem{
		ID: "br-triage-1", ChannelID: "general", TraceKey: "github:org/repo#42", Category: "github",
		Subject: "github:org/repo#42", Headline: "PR #42 needs look", Summary: "Check CI",
		State: assistant.BriefingStateActive, Urgency: "action",
	}, pkt.ID, assistant.BriefingDigestRoleCreated)
	if err != nil {
		t.Fatal(err)
	}

	// 1. GET /v1/assistant/triage/status & /prompt-preview
	st, _, rawStatus := doRawReq(t, srv.URL+"/v1/assistant/triage/status", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawStatus), `"max_pending_digests"`) {
		t.Fatalf("GET /v1/assistant/triage/status failed: %d %s", st, string(rawStatus))
	}
	st, _, rawPrompt := doRawReq(t, srv.URL+"/v1/assistant/triage/prompt-preview", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawPrompt), `"system_prompt"`) {
		t.Fatalf("GET /v1/assistant/triage/prompt-preview failed: %d %s", st, string(rawPrompt))
	}

	// 2. GET /v1/assistant/events/decisions and trace endpoints
	eng.HandleBusEvent(t.Context(), pubEv)
	st, _, rawDecs := doRawReq(t, srv.URL+"/v1/assistant/events/decisions?raw_event_ids="+fmt.Sprint(pubEv.ID), http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawDecs), `"decisions"`) {
		t.Fatalf("GET /v1/assistant/events/decisions failed: %d %s", st, string(rawDecs))
	}
	st, _, rawAllDecs := doRawReq(t, srv.URL+"/v1/assistant/triage/decisions?limit=10", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawAllDecs), `"decisions"`) {
		t.Fatalf("GET /v1/assistant/triage/decisions failed: %d %s", st, string(rawAllDecs))
	}
	st, _, rawEvTrace := doRawReq(t, srv.URL+fmt.Sprintf("/v1/assistant/events/%d/trace", pubEv.ID), http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawEvTrace), `"decisions"`) {
		t.Fatalf("GET /v1/assistant/events/{id}/trace failed: %d %s", st, string(rawEvTrace))
	}
	st, _, rawDgTrace := doRawReq(t, srv.URL+"/v1/assistant/digest/"+pkt.ID+"/trace", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawDgTrace), `"digest"`) {
		t.Fatalf("GET /v1/assistant/digest/{id}/trace failed: %d %s", st, string(rawDgTrace))
	}
	apr, err := stStore.CreateApproval(assistant.Approval{
		ChannelID:       "general",
		ToolName:        "github_comment",
		Summary:         "Comment on PR #42",
		RiskLevel:       "external",
		HITLReason:      "untrusted_external_effect",
		HITLRule:        "external_mcp:external=ask",
		HITLEffectClass: assistant.HITLClassExternalEffect,
		TriggerDigestID: pkt.ID,
		TriggerEventIDs: []int64{pubEv.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	st, _, rawAprTrace := doRawReq(t, srv.URL+"/v1/assistant/approvals/"+apr.ID+"/trace", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawAprTrace), apr.ID) || !strings.Contains(string(rawAprTrace), `"decisions"`) {
		t.Fatalf("GET /v1/assistant/approvals/{id}/trace failed: %d %s", st, string(rawAprTrace))
	}

	// 3. POST /v1/assistant/triage/run & POST /v1/assistant/briefing/{id}/action (open_thread, done)
	st, _, rawRun := doRawReq(t, srv.URL+"/v1/assistant/triage/run", http.MethodPost, `{"mode":"sweep"}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawRun), `"ok":true`) {
		t.Fatalf("POST /v1/assistant/triage/run failed: %d %s", st, string(rawRun))
	}
	st, _, rawOpen := doRawReq(t, srv.URL+"/v1/assistant/briefing/"+br.ID+"/action", http.MethodPost, `{"action":"open_thread","channel_id":"general"}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawOpen), `"topic_id"`) {
		t.Fatalf("POST /v1/assistant/briefing/{id}/action failed: %d %s", st, string(rawOpen))
	}
	st, _, rawDone := doRawReq(t, srv.URL+"/v1/assistant/digest/"+br.ID+"/action", http.MethodPost, `{"action":"done"}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawDone), `"action":"done"`) {
		t.Fatalf("POST done action failed: %d %s", st, string(rawDone))
	}

	// 4. Triage rules opt-in start (empty), CRUD, simulate & rule suggestions
	st, _, rawListRules := doRawReq(t, srv.URL+"/v1/assistant/triage/rules", http.MethodGet, "", nil, "")
	if st != http.StatusOK || strings.Contains(string(rawListRules), "builtin-") || !strings.Contains(string(rawListRules), `"rules":[]`) {
		t.Fatalf("GET /v1/assistant/triage/rules expected empty opt-in list: %d %s", st, string(rawListRules))
	}
	st, _, rawRejectNoise := doRawReq(t, srv.URL+"/v1/assistant/triage/rules", http.MethodPost, `{"name":"Legacy Mute","match_expr":"source == \"github\"","action":"noise"}`, nil, "")
	if st != http.StatusBadRequest {
		t.Fatalf("expected noise rule rejected with 400, got %d %s", st, string(rawRejectNoise))
	}
	st, _, rawCreateRule := doRawReq(t, srv.URL+"/v1/assistant/triage/rules", http.MethodPost, `{"name":"Custom GH","match_expr":"source == \"github\"","action":"surface_briefing"}`, nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawCreateRule), `"ok":true`) {
		t.Fatalf("POST /v1/assistant/triage/rules failed: %d %s", st, string(rawCreateRule))
	}
	st, _, rawRuleSim := doRawReq(t, srv.URL+"/v1/assistant/triage/rules/simulate", http.MethodPost, `{"match_expr":"source == \"github\"","limit":10}`, nil, "")
	if st != http.StatusOK {
		t.Fatalf("POST /v1/assistant/triage/rules/simulate failed: %d %s", st, string(rawRuleSim))
	}
	var simRes struct {
		MatchCount     int `json:"match_count"`
		MatchedCount   int `json:"matched_count"`
		TotalChecked   int `json:"total_checked"`
		MatchedDigests int `json:"matched_digests"`
		MatchedEvents  int `json:"matched_events"`
	}
	if err := json.Unmarshal(rawRuleSim, &simRes); err != nil || simRes.MatchCount != 3 || simRes.MatchedCount != 3 || simRes.TotalChecked < 3 || simRes.MatchedDigests != 2 || simRes.MatchedEvents != 1 {
		t.Fatalf("unexpected rule simulate result: %+v raw=%s", simRes, string(rawRuleSim))
	}
	st, _, _ = doRawReq(t, srv.URL+"/v1/assistant/triage/rules/reset-builtins", http.MethodPost, `{}`, nil, "")
	if st != http.StatusNotFound && st != http.StatusMethodNotAllowed {
		t.Fatalf("expected removed /v1/assistant/triage/rules/reset-builtins route to fail, got %d", st)
	}
	st, _, rawSugs := doRawReq(t, srv.URL+"/v1/assistant/triage/suggestions?status=pending", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(rawSugs), `"suggestions"`) {
		t.Fatalf("GET /v1/assistant/triage/suggestions failed: %d %s", st, string(rawSugs))
	}
}

func TestMessagesExcludeClosedTopicsInAllView(t *testing.T) {
	t.Parallel()
	_, eng, _, srv, _ := setupTestAssistantServer(t)
	stStore := eng.Store()

	openTop, err := stStore.CreateTopic(assistant.Topic{ChannelID: "general", ContextEpoch: 1, Title: "Active", Status: assistant.TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}
	doneTop, err := stStore.CreateTopic(assistant.Topic{ChannelID: "general", ContextEpoch: 1, Title: "Done", Status: assistant.TopicStatusDone})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stStore.AppendMessage(assistant.Message{ChannelID: "general", ContextEpoch: 1, TopicID: openTop.ID, Role: "user", Content: "visible-ongoing-msg"}); err != nil {
		t.Fatal(err)
	}
	if _, err := stStore.AppendMessage(assistant.Message{ChannelID: "general", ContextEpoch: 1, TopicID: doneTop.ID, Role: "user", Content: "hidden-done-msg"}); err != nil {
		t.Fatal(err)
	}

	decodeMsgs := func(raw []byte) []string {
		var resp struct {
			Messages []assistant.Message `json:"messages"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatalf("decode messages failed: %v (%s)", err, string(raw))
		}
		contents := make([]string, 0, len(resp.Messages))
		for _, m := range resp.Messages {
			contents = append(contents, m.Content)
		}
		return contents
	}

	// Default All-messages view omits messages from done topics.
	st, _, rawAll := doRawReq(t, srv.URL+"/v1/assistant/messages?channel=general", http.MethodGet, "", nil, "")
	allContents := strings.Join(decodeMsgs(rawAll), ",")
	if st != http.StatusOK || !strings.Contains(allContents, "visible-ongoing-msg") || strings.Contains(allContents, "hidden-done-msg") {
		t.Fatalf("expected All view to include ongoing and exclude done message: status=%d msgs=%s", st, allContents)
	}

	// Focused topic view still returns the done topic's messages.
	st, _, rawFocused := doRawReq(t, srv.URL+"/v1/assistant/messages?channel=general&topic_id="+url.QueryEscape(doneTop.ID), http.MethodGet, "", nil, "")
	focusedContents := strings.Join(decodeMsgs(rawFocused), ",")
	if st != http.StatusOK || !strings.Contains(focusedContents, "hidden-done-msg") {
		t.Fatalf("expected focused view to return done topic message: status=%d msgs=%s", st, focusedContents)
	}

	// include_closed=1 opt-out returns both.
	st, _, rawInc := doRawReq(t, srv.URL+"/v1/assistant/messages?channel=general&include_closed=1", http.MethodGet, "", nil, "")
	incContents := strings.Join(decodeMsgs(rawInc), ",")
	if st != http.StatusOK || !strings.Contains(incContents, "hidden-done-msg") {
		t.Fatalf("expected include_closed=1 to include done topic message: status=%d msgs=%s", st, incContents)
	}
}

func TestTopicReopenAndSessionOwnershipHTTPRoutes(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := assistant.Open(
		filepath.Join(tmp, "assistant.db"),
		filepath.Join(tmp, "assistant.json"),
		filepath.Join(tmp, "vault"),
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	mux := http.NewServeMux()
	routeFn := func(_ bool, fn func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			dev := &registry.Device{Name: "laptop", Grp: "admin"}
			if err := fn(w, r, dev); err != nil {
				status := http.StatusInternalServerError
				var se interface{ HTTPStatus() int }
				if errors.As(err, &se) {
					status = se.HTTPStatus()
				}
				writeJSON(w, status, map[string]string{"error": err.Error()})
			}
		}
	}
	registerAssistantRoutes(mux, eng, routeFn)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	stStore := eng.Store()

	closedTop, err := stStore.CreateTopic(assistant.Topic{
		ChannelID: "general", ContextEpoch: 1, Title: "Done HTTP Top", Status: assistant.TopicStatusDone,
	})
	if err != nil {
		t.Fatal(err)
	}
	nowISO := time.Now().UTC().Format(time.RFC3339)
	liveBrief, err := stStore.CreateBriefingItem(assistant.BriefingItem{
		ID: "br-http-1", Category: "agent", ChannelID: "general", Subject: "mac:claude:http-1",
		Headline: "HTTP Briefing", Severity: "info", State: assistant.BriefingStateWatching, Urgency: "fyi",
		CreatedAt: nowISO, UpdatedAt: nowISO,
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	closedBrief, err := stStore.CreateBriefingItem(assistant.BriefingItem{
		ID: "br-http-closed", Category: "agent", ChannelID: "general", Subject: "mac:claude:http-2",
		Headline: "Resolved HTTP Briefing", Severity: "info", State: assistant.BriefingStateResolved, Urgency: "fyi",
		CreatedAt: nowISO, UpdatedAt: nowISO,
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}

	// Attaching session to closed topic or closed briefing returns 409.
	stCode, _, _ := doRawReq(t, srv.URL+"/v1/assistant/topics/"+url.PathEscape(closedTop.ID)+"/sessions",
		http.MethodPost, `{"session_id":"mac:claude:http-1"}`, nil, "")
	if stCode != http.StatusConflict {
		t.Fatalf("expected 409 attaching to closed topic, got %d", stCode)
	}
	stCode, _, _ = doRawReq(t, srv.URL+"/v1/assistant/briefing/"+url.PathEscape(closedBrief.ID)+"/sessions",
		http.MethodPost, `{"session_id":"mac:claude:http-1"}`, nil, "")
	if stCode != http.StatusConflict {
		t.Fatalf("expected 409 attaching to resolved briefing, got %d", stCode)
	}

	// Reopen topic via HTTP -> status becomes ongoing and accept session attach.
	stCode, _, rawReopen := doRawReq(t, srv.URL+"/v1/assistant/topics/"+url.PathEscape(closedTop.ID)+"/reopen",
		http.MethodPost, `{}`, nil, "")
	if stCode != http.StatusOK || !strings.Contains(string(rawReopen), `"ongoing"`) {
		t.Fatalf("POST /reopen failed: %d %s", stCode, string(rawReopen))
	}

	stCode, _, _ = doRawReq(t, srv.URL+"/v1/assistant/topics/"+url.PathEscape(closedTop.ID)+"/sessions",
		http.MethodPost, `{"session_id":"mac:claude:http-1","explicit_watch":true}`, nil, "")
	if stCode != http.StatusOK {
		t.Fatalf("POST /topics/{id}/sessions failed: %d", stCode)
	}

	// GET /v1/assistant/session-owners reports topic ownership + channel_id.
	stCode, _, rawOwners := doRawReq(t, srv.URL+"/v1/assistant/session-owners", http.MethodGet, "", nil, "")
	var ownersResp struct {
		Owners map[string]assistant.SessionOwnerSummary `json:"owners"`
	}
	if stCode != http.StatusOK || json.Unmarshal(rawOwners, &ownersResp) != nil {
		t.Fatalf("GET /session-owners failed: %d %s", stCode, string(rawOwners))
	}
	if own := ownersResp.Owners["mac:claude:http-1"]; own.OwnerKind != assistant.SessionOwnerKindTopic || own.OwnerID != closedTop.ID || own.ChannelID != "general" {
		t.Fatalf("unexpected topic owner summary: %+v", own)
	}

	// Detach from topic, attach to briefing, verify owner summary, then detach from briefing.
	stCode, _, _ = doRawReq(t, srv.URL+"/v1/assistant/topics/"+url.PathEscape(closedTop.ID)+"/sessions/"+url.PathEscape("mac:claude:http-1"),
		http.MethodDelete, "", nil, "")
	if stCode != http.StatusOK {
		t.Fatalf("DELETE /topics/{id}/sessions/{sid} failed: %d", stCode)
	}
	stCode, _, _ = doRawReq(t, srv.URL+"/v1/assistant/briefing/"+url.PathEscape(liveBrief.ID)+"/sessions",
		http.MethodPost, `{"session_id":"mac:claude:http-1"}`, nil, "")
	if stCode != http.StatusOK {
		t.Fatalf("POST /briefing/{id}/sessions failed: %d", stCode)
	}
	stCode, _, rawOwners2 := doRawReq(t, srv.URL+"/v1/assistant/session-owners", http.MethodGet, "", nil, "")
	if stCode != http.StatusOK || !strings.Contains(string(rawOwners2), liveBrief.ID) {
		t.Fatalf("expected briefing owner in GET /session-owners: %d %s", stCode, string(rawOwners2))
	}
	stCode, _, _ = doRawReq(t, srv.URL+"/v1/assistant/briefing/"+url.PathEscape(liveBrief.ID)+"/sessions/"+url.PathEscape("mac:claude:http-1"),
		http.MethodDelete, "", nil, "")
	if stCode != http.StatusOK {
		t.Fatalf("DELETE /briefing/{id}/sessions/{sid} failed: %d", stCode)
	}

	// POST /v1/assistant/topics with session_id + briefing_id attaches session and links briefing.
	stCode, _, rawCreated := doRawReq(t, srv.URL+"/v1/assistant/topics",
		http.MethodPost, `{"channel":"general","title":"Session Thread","session_id":"mac:claude:http-2","briefing_id":"`+liveBrief.ID+`"}`, nil, "")
	var createdResp struct {
		Topic assistant.Topic `json:"topic"`
	}
	if stCode != http.StatusCreated || json.Unmarshal(rawCreated, &createdResp) != nil || createdResp.Topic.ID == "" {
		t.Fatalf("POST /topics with session_id+briefing_id failed: %d %s", stCode, string(rawCreated))
	}
	stCode, _, rawOwners3 := doRawReq(t, srv.URL+"/v1/assistant/session-owners", http.MethodGet, "", nil, "")
	if stCode != http.StatusOK || !strings.Contains(string(rawOwners3), createdResp.Topic.ID) {
		t.Fatalf("expected newly created topic owner in /session-owners: %d %s", stCode, string(rawOwners3))
	}
	gotBrief, _ := stStore.GetBriefingItem(liveBrief.ID)
	if gotBrief == nil || len(gotBrief.LinkedTopics) == 0 || gotBrief.LinkedTopics[0].TopicID != createdResp.Topic.ID {
		t.Fatalf("expected created topic linked to briefing %s, got %+v", liveBrief.ID, gotBrief)
	}
}
