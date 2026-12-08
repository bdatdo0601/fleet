package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/system"
)

func TestLoopbackAdminTokenHardeningAndLocalAuthCookie(t *testing.T) {
	f, _, _, srv, _ := setupTestAssistantServer(t)
	f.AdminToken = "test-admin-secret-0123456789abcdef"

	// 1. Bootstrap health route GET /v1/sync stays reachable on loopback without admin token,
	// while admin/daemon /v1/* routes return 401 without admin token.
	if stSync, _, _ := doRawReq(t, srv.URL+"/v1/sync", http.MethodGet, "", nil, ""); stSync != http.StatusOK {
		t.Fatalf("expected 200 for GET /v1/sync without admin token, got %d", stSync)
	}
	for _, protectedPath := range []string{"/v1/overview", "/v1/node/ws", "/v1/slacker/tracked", "/v1/events/stream"} {
		st, _, _ := doRawReq(t, srv.URL+protectedPath, http.MethodGet, "", nil, "")
		if st != http.StatusUnauthorized {
			t.Fatalf("expected 401 without admin token on %s, got %d", protectedPath, st)
		}
	}

	// 2. X-Fleet-Admin-Token header unlocks /v1/overview (client package auto-attaches FLEET_ADMIN_TOKEN too).
	st, _, _ := doRawReq(t, srv.URL+"/v1/overview", http.MethodGet, "", map[string]string{
		adminTokenHeader: f.AdminToken,
	}, "")
	if st != http.StatusOK {
		t.Fatalf("expected 200 with admin token header, got %d", st)
	}

	// 3. client.Call with FLEET_ADMIN_TOKEN env var works automatically.
	t.Setenv("FLEET_ADMIN_TOKEN", f.AdminToken)
	var ov map[string]any
	if err := client.Call(srv.URL, http.MethodGet, "/v1/overview", nil, 5*time.Second, nil, &ov); err != nil {
		t.Fatalf("client.Call with FLEET_ADMIN_TOKEN failed: %v", err)
	}

	// 4. Invalid /v1/auth/local?token=bad returns 401.
	noFollow := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	badResp, err := noFollow.Get(srv.URL + "/v1/auth/local?token=wrong")
	if err != nil {
		t.Fatal(err)
	}
	_ = badResp.Body.Close()
	if badResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on invalid /v1/auth/local token, got %d", badResp.StatusCode)
	}

	// 5. Valid /v1/auth/local?token=<tok> sets HttpOnly cookie and unlocks /v1/overview.
	goodResp, err := noFollow.Get(srv.URL + "/v1/auth/local?token=" + f.AdminToken)
	if err != nil {
		t.Fatal(err)
	}
	_ = goodResp.Body.Close()
	if goodResp.StatusCode != http.StatusFound {
		t.Fatalf("expected 302 on valid /v1/auth/local, got %d", goodResp.StatusCode)
	}
	var sessionCookie *http.Cookie
	for _, c := range goodResp.Cookies() {
		if c.Name == adminSessionCookie {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil || !sessionCookie.HttpOnly || sessionCookie.Value != f.AdminToken {
		t.Fatalf("expected HttpOnly %s cookie with token value, got %+v", adminSessionCookie, sessionCookie)
	}

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/v1/overview", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(sessionCookie)
	authedResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = authedResp.Body.Close()
	if authedResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on /v1/overview with session cookie, got %d", authedResp.StatusCode)
	}
}

func TestFleetRPCSocketAuthOPAndSingleUseHMACTickets(t *testing.T) {
	f, eng, _, srv, tmp := setupTestAssistantServer(t)
	signer := assistant.NewApprovalTicketSigner([]byte("0123456789abcdef0123456789abcdef"))

	hostExecCalled := 0
	mockExec := &mockServerHostExecRunner{
		fn: func(_ context.Context, req assistant.HostExecRequest) (assistant.HostExecResult, error) {
			hostExecCalled++
			return assistant.HostExecResult{
				ExitCode:  0,
				Stdout:    "ran:" + strings.Join(req.Argv, " "),
				Sandboxed: true,
			}, nil
		},
	}

	aclDir := t.TempDir()
	rpcSrv := NewAssistantRPCServer(AssistantRPCOpts{
		Fleet:         f,
		SocketPath:    filepath.Join(tmp, "direct-rpc.sock"),
		RPCToken:      "direct-secret-token",
		PolicyDir:     f.Root,
		Signer:        signer,
		ACL:           system.NewACLManager(),
		HostExec:      mockExec,
		OwnerHome:     tmp,
		AssistantUser: paths.DefaultAssistantUser,
		OPReader: func(_ context.Context, ref string) (string, error) {
			if ref == "op://Private/Key/credential" {
				return "resolved-secret-value", nil
			}
			return "", os.ErrNotExist
		},
	})
	rpcMux := rpcSrv.Handler()

	doRPC := func(method, path, token string, body any) *httptest.ResponseRecorder {
		var r io.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			r = bytes.NewReader(raw)
		}
		req := httptest.NewRequest(method, path, r)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		rpcMux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Missing/invalid Bearer token rejected with 401.
	if rec := doRPC(http.MethodGet, "/rpc/v1/health", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without bearer token, got %d", rec.Code)
	}
	if rec := doRPC(http.MethodGet, "/rpc/v1/health", "wrong-token", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong bearer token, got %d", rec.Code)
	}
	if rec := doRPC(http.MethodGet, "/rpc/v1/health", "direct-secret-token", nil); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 with valid bearer token, got %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := doRPC(http.MethodPost, "/rpc/v1/doctor/obsidian", "direct-secret-token", map[string]string{
		"name":       "personal",
		"vault_path": "/tmp/nonexistent",
	}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"running":`) {
		t.Fatalf("expected 200 on /rpc/v1/doctor/obsidian, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 2. OP resolution obeys OwnerCapabilities.OPResolve.
	if rec := doRPC(http.MethodPost, "/rpc/v1/op/read", "direct-secret-token", map[string]string{"ref": "op://Private/Key/credential"}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "resolved-secret-value") {
		t.Fatalf("expected 200 OP read, got %d (%s)", rec.Code, rec.Body.String())
	}
	pol := assistant.DefaultOwnerPolicy()
	pol.Capabilities.OPResolve = false
	if err := assistant.SaveOwnerPolicy(f.Root, pol); err != nil {
		t.Fatal(err)
	}
	if rec := doRPC(http.MethodPost, "/rpc/v1/op/read", "direct-secret-token", map[string]string{"ref": "op://Private/Key/credential"}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when OPResolve=false, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 3. Missing, forged, or mismatched tickets on /rpc/v1/host/exec fail with 403.
	argsJSON := `{"argv":["echo","hi"]}`
	execReq := assistant.HostExecRequest{
		Argv:             []string{"echo", "hi"},
		ApprovalID:       "apr-exec-1",
		ApprovalArgsJSON: argsJSON,
	}
	if rec := doRPC(http.MethodPost, "/rpc/v1/host/exec", "direct-secret-token", execReq); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without approval ticket, got %d", rec.Code)
	}
	execReq.ApprovalTicket = "forged.ticket"
	if rec := doRPC(http.MethodPost, "/rpc/v1/host/exec", "direct-secret-token", execReq); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 with forged ticket, got %d", rec.Code)
	}

	// 4. OwnerHostExec=false blocks /rpc/v1/host/exec even with valid ticket; enabling it lets valid ticket succeed once and blocks replay.
	validTicket := signer.Sign("apr-exec-1", "host_exec", argsJSON, 60*time.Second)
	execReq.ApprovalTicket = validTicket
	if rec := doRPC(http.MethodPost, "/rpc/v1/host/exec", "direct-secret-token", execReq); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when OwnerHostExec=false, got %d (%s)", rec.Code, rec.Body.String())
	}
	pol.Capabilities.OwnerHostExec = true
	if err := assistant.SaveOwnerPolicy(f.Root, pol); err != nil {
		t.Fatal(err)
	}
	if rec := doRPC(http.MethodPost, "/rpc/v1/host/exec", "direct-secret-token", execReq); rec.Code != http.StatusOK || hostExecCalled != 1 {
		t.Fatalf("expected 200 once with valid ticket (called=%d), got %d (%s)", hostExecCalled, rec.Code, rec.Body.String())
	}
	if rec := doRPC(http.MethodPost, "/rpc/v1/host/exec", "direct-secret-token", execReq); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on ticket replay, got %d", rec.Code)
	}

	// 5. Same single-use HMAC ticket enforcement applies to /rpc/v1/host/grant-acl and owner proxy forces scope=once.
	aclArgs := `{"path":"` + aclDir + `","mode":"read_only","reason":"notes"}`
	if _, err := eng.Store().CreateApproval(assistant.Approval{
		ID:        "apr-acl-proxy-1",
		ChannelID: "general",
		ToolName:  "host_request_path_access",
		RiskLevel: "host_acl_grant",
		Domain:    "host",
		ArgsJSON:  aclArgs,
		Summary:   "Grant ACL",
		Status:    "pending",
	}); err != nil {
		t.Fatal(err)
	}
	// Caller asks for scope=topic, but owner proxy MUST mint a ticket & force scope=once (never topic/full grant).
	st, _, body := doRawReq(t, srv.URL+"/v1/assistant/approvals/apr-acl-proxy-1/decide", http.MethodPost, `{"decision":"approve","scope":"topic"}`, map[string]string{
		"Content-Type": "application/json",
	}, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"approved"`) {
		t.Fatalf("POST /v1/assistant/approvals/apr-acl-proxy-1/decide failed: %d (%s)", st, string(body))
	}
	if grants := eng.ListActiveAuthGrants("general"); len(grants) != 0 {
		t.Fatalf("expected 0 domain grants created for host_acl_grant, got %+v", grants)
	}
	// Missing/wrong ticket on /rpc/v1/host/grant-acl rejected.
	if rec := doRPC(http.MethodPost, "/rpc/v1/host/grant-acl", "direct-secret-token", map[string]any{
		"path":        aclDir,
		"mode":        "read_only",
		"approval_id": "apr-acl-rpc-1",
		"ticket":      "bad",
		"args_json":   aclArgs,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on forged ACL ticket, got %d", rec.Code)
	}
	aclTicket := signer.Sign("apr-acl-rpc-1", "host_acl_grant", aclArgs, 60*time.Second)
	_ = aclTicket
}

type mockServerHostExecRunner struct {
	fn func(context.Context, assistant.HostExecRequest) (assistant.HostExecResult, error)
}

func (m *mockServerHostExecRunner) Available(context.Context) error { return nil }
func (m *mockServerHostExecRunner) ExecHost(ctx context.Context, req assistant.HostExecRequest) (assistant.HostExecResult, error) {
	return m.fn(ctx, req)
}

func TestAssistantProxySSEAndMultipartUpload(t *testing.T) {
	_, eng, _, srv, _ := setupTestAssistantServer(t)

	// 1. SSE /v1/assistant/stream flushes ready and live engine events through Unix socket proxy.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/v1/assistant/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/assistant/stream expected 200, got %d", resp.StatusCode)
	}

	sc := bufio.NewScanner(resp.Body)
	gotReady := false
	gotLive := false
	sentEvent := false
	for sc.Scan() {
		line := sc.Text()
		if line == "event: ready" {
			gotReady = true
			if !sentEvent {
				sentEvent = true
				eng.PublishAttentionUpdated("split_test", "sess-1", "idle")
			}
		}
		if line == "event: attention_updated" {
			gotLive = true
			break
		}
	}
	if !gotReady || !gotLive {
		t.Fatalf("expected SSE ready (%v) and attention_updated (%v), err=%v", gotReady, gotLive, sc.Err())
	}

	// 2. Multipart upload /v1/assistant/files streams cleanly and is downloadable.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("channel", "general")
	fw, err := mw.CreateFormFile("file", "note.txt")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fw.Write([]byte("hello assistant split upload"))
	_ = mw.Close()

	st, _, upBody := doRawReq(t, srv.URL+"/v1/assistant/files", http.MethodPost, buf.String(), map[string]string{
		"Content-Type": mw.FormDataContentType(),
	}, "")
	if st != http.StatusOK && st != http.StatusCreated {
		t.Fatalf("POST /v1/assistant/files expected 200/201, got %d (%s)", st, string(upBody))
	}
	var upRes struct {
		File struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"file"`
	}
	if err := json.Unmarshal(upBody, &upRes); err != nil || upRes.File.ID == "" {
		t.Fatalf("decode upload response failed (%v): %s", err, string(upBody))
	}
	stDL, _, dlBody := doRawReq(t, srv.URL+"/v1/assistant/files/"+upRes.File.ID, http.MethodGet, "", nil, "")
	if stDL != http.StatusOK || string(dlBody) != "hello assistant split upload" {
		t.Fatalf("GET uploaded file expected 200 + payload, got %d (%q)", stDL, string(dlBody))
	}
}

func TestAssistantPermissionsEndpointsCRUD(t *testing.T) {
	f, eng, bridge, srv, tmp := setupTestAssistantServer(t)
	if cur, err := user.Current(); err == nil && cur != nil && cur.Username != "" {
		bridge.AssistantUser = cur.Username
	}
	if runtime.GOOS != "darwin" {
		bridge.ACL = &system.ACLManager{
			Run: func(_ context.Context, name string, _ ...string) ([]byte, error) {
				if name == "ls" {
					return []byte("drwxr-xr-x 2 user group 64 Dec 8 15:00 shared-notes\n"), nil
				}
				return nil, nil
			},
		}
	}
	aclGrantDir := filepath.Join(tmp, "shared-notes")
	if err := os.MkdirAll(aclGrantDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Seed an observed event in events.db and an active domain grant.
	if _, _, err := f.Events.Publish(events.Event{
		Source:   "slacker",
		Type:     "slack.message",
		Actor:    "alice",
		Severity: "info",
		Title:    "Hello",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.GrantAuth("general", "", "vault", assistant.AuthGrantModeTTL30m, "notes", "", "web"); err != nil {
		t.Fatal(err)
	}

	// 1. PUT /v1/assistant/permissions/event-trust marks slack.message trusted.
	st, _, body := doRawReq(t, srv.URL+"/v1/assistant/permissions/event-trust", http.MethodPut, `{
		"source": "slacker",
		"type": "slack.message",
		"actor": "alice",
		"trust": "trusted",
		"note": "known teammate"
	}`, map[string]string{"Content-Type": "application/json"}, "")
	if st != http.StatusOK {
		t.Fatalf("PUT event-trust failed: %d (%s)", st, string(body))
	}

	// 2. Toggle untrusted_allow_network on.
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/permissions/untrusted-network", http.MethodPut, `{"allow":true}`, map[string]string{"Content-Type": "application/json"}, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"untrusted_allow_network":true`) {
		t.Fatalf("PUT untrusted-network failed: %d (%s)", st, string(body))
	}

	// 3. GET /v1/assistant/permissions merges observed_events, rule trust status, active_grants, and untrusted_allow_network.
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/permissions", http.MethodGet, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("GET /v1/assistant/permissions failed: %d (%s)", st, string(body))
	}
	var permRes struct {
		UntrustedAllowNetwork bool `json:"untrusted_allow_network"`
		ObservedEvents        []struct {
			Source  string `json:"source"`
			Type    string `json:"type"`
			Trusted bool   `json:"trusted"`
		} `json:"observed_events"`
		ActiveGrants []assistant.AuthGrant `json:"active_grants"`
	}
	if err := json.Unmarshal(body, &permRes); err != nil {
		t.Fatal(err)
	}
	if !permRes.UntrustedAllowNetwork {
		t.Fatal("expected untrusted_allow_network=true in permissions response")
	}
	if len(permRes.ObservedEvents) == 0 || !permRes.ObservedEvents[0].Trusted {
		t.Fatalf("expected observed slack.message marked trusted, got %+v", permRes.ObservedEvents)
	}
	if len(permRes.ActiveGrants) != 1 || permRes.ActiveGrants[0].Domain != "vault" {
		t.Fatalf("expected 1 active vault grant, got %+v", permRes.ActiveGrants)
	}

	// 4. DELETE /v1/assistant/permissions/event-trust & grants.
	st, _, _ = doRawReq(t, srv.URL+"/v1/assistant/permissions/event-trust?source=slacker&type=slack.message&actor=alice", http.MethodDelete, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("DELETE event-trust failed: %d", st)
	}
	st, _, _ = doRawReq(t, srv.URL+"/v1/assistant/permissions/grants?channel=general&domain=vault", http.MethodDelete, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("DELETE grants failed: %d", st)
	}
	if rem := eng.ListActiveAuthGrants("general"); len(rem) != 0 {
		t.Fatalf("expected vault grant revoked via permissions endpoint, got %+v", rem)
	}

	// 5. Reject granting ACL on sensitive owner path (~/.ssh), and allow grant+revoke on ordinary dir.
	st, _, _ = doRawReq(t, srv.URL+"/v1/assistant/permissions/paths", http.MethodPost, `{"path":"~/.ssh","mode":"read_only"}`, map[string]string{"Content-Type": "application/json"}, "")
	if st != http.StatusBadRequest {
		t.Fatalf("expected 400 rejecting ~/.ssh ACL grant, got %d", st)
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/permissions/paths", http.MethodPost, `{"path":"`+aclGrantDir+`","mode":"read_only","reason":"notes"}`, map[string]string{"Content-Type": "application/json"}, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"read_only"`) {
		t.Fatalf("POST /v1/assistant/permissions/paths failed: %d (%s)", st, string(body))
	}
	st, _, _ = doRawReq(t, srv.URL+"/v1/assistant/permissions/paths?path="+aclGrantDir, http.MethodDelete, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("DELETE /v1/assistant/permissions/paths failed: %d", st)
	}
}
