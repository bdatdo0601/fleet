package server

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/client"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/plugins"
	"github.com/bdatdo0601/fleet/internal/registry"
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
	for _, protectedPath := range []string{"/v1/overview", "/v1/node/ws", "/v1/plugins", "/v1/events/stream"} {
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
	t.Parallel()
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
	pol.Capabilities.OwnerHostExec = false
	if err := assistant.SaveOwnerPolicy(f.Root, pol); err != nil {
		t.Fatal(err)
	}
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
	t.Parallel()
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
	t.Parallel()
	f, eng, bridge, srv, tmp := setupTestAssistantServer(t)
	if cur, err := user.Current(); err == nil && cur != nil && cur.Username != "" {
		bridge.AssistantUser = cur.Username
	}
	if runtime.GOOS != "darwin" {
		bridge.ACL = &system.ACLManager{
			Run: func(_ context.Context, name string, _ ...string) ([]byte, error) {
				switch name {
				case "ls":
					return []byte("drwxr-xr-x 2 user group 64 Dec 8 15:00 shared-notes\n"), nil
				case "getfacl":
					return []byte("user::rwx\ngroup::r-x\nother::r-x\n"), nil
				default:
					return nil, nil
				}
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
		OwnerHostExec         bool `json:"owner_host_exec"`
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
	if !slices.ContainsFunc(permRes.ObservedEvents, func(o struct {
		Source  string `json:"source"`
		Type    string `json:"type"`
		Trusted bool   `json:"trusted"`
	},
	) bool {
		return o.Source == "slacker" && o.Type == "slack.message" && o.Trusted
	}) {
		t.Fatalf("expected observed slack.message marked trusted, got %+v", permRes.ObservedEvents)
	}
	if len(permRes.ActiveGrants) != 1 || permRes.ActiveGrants[0].Domain != "vault" {
		t.Fatalf("expected 1 active vault grant, got %+v", permRes.ActiveGrants)
	}
	if !permRes.OwnerHostExec {
		t.Fatal("expected owner_host_exec=true by default in permissions response")
	}

	// 3b. PUT /v1/assistant/permissions/owner-host-exec toggles capabilities.owner_host_exec.
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/permissions/owner-host-exec", http.MethodPut, `{}`, map[string]string{"Content-Type": "application/json"}, "")
	if st != http.StatusBadRequest {
		t.Fatalf("expected 400 for PUT owner-host-exec without allow, got %d (%s)", st, string(body))
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/permissions/owner-host-exec", http.MethodPut, `{"allow":false}`, map[string]string{"Content-Type": "application/json"}, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"owner_host_exec":false`) {
		t.Fatalf("PUT owner-host-exec off failed: %d (%s)", st, string(body))
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/permissions", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"owner_host_exec":false`) || !strings.Contains(string(body), `"untrusted_allow_network":true`) {
		t.Fatalf("expected owner_host_exec=false with untrusted_allow_network kept, got %d (%s)", st, string(body))
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/permissions/owner-host-exec", http.MethodPut, `{"allow":true}`, map[string]string{"Content-Type": "application/json"}, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"owner_host_exec":true`) {
		t.Fatalf("PUT owner-host-exec on failed: %d (%s)", st, string(body))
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

func TestFleetRPCSocketOPItemMetadataAndStore(t *testing.T) {
	t.Setenv("OP_SERVICE_ACCOUNT_TOKEN", "")
	f, _, _, _, tmp := setupTestAssistantServer(t)
	wantTokPath := paths.OPServiceAccountTokenPath(f.Root)

	var seenMu sync.Mutex
	var seenTokPaths []string
	recordTokPath := func(tokenPath string) {
		seenMu.Lock()
		seenTokPaths = append(seenTokPaths, tokenPath)
		seenMu.Unlock()
	}
	rpcSrv := NewAssistantRPCServer(AssistantRPCOpts{
		Fleet:         f,
		SocketPath:    filepath.Join(tmp, "op-meta-rpc.sock"),
		RPCToken:      "op-meta-rpc-token",
		PolicyDir:     f.Root,
		OwnerHome:     tmp,
		AssistantUser: paths.DefaultAssistantUser,
		OPVaultsFn: func(_ context.Context, tokenPath string) ([]assistant.OPVaultMeta, error) {
			recordTokPath(tokenPath)
			return []assistant.OPVaultMeta{{ID: "v-fleet", Name: "FleetAgent"}}, nil
		},
		OPListItemsFn: func(_ context.Context, tokenPath, vault string) ([]assistant.OPItemMeta, error) {
			recordTokPath(tokenPath)
			return []assistant.OPItemMeta{{ID: "item-slack", Title: "Slack", Category: "API Credential", VaultName: vault}}, nil
		},
		OPGetItemMetaFn: func(_ context.Context, tokenPath, item, vault string) (assistant.OPItemDetailMeta, error) {
			recordTokPath(tokenPath)
			return assistant.OPItemDetailMeta{
				ID:        "item-slack",
				Title:     item,
				Category:  "API Credential",
				VaultName: vault,
				URLs:      []string{"https://slack.com/api"},
				Fields:    []assistant.OPFieldMeta{{Label: "token", Type: "CONCEALED", Reference: "op://FleetAgent/Slack/token"}},
			}, nil
		},
		OPStoreItemFn: func(_ context.Context, tokenPath, vault, title, category, itemURL string, fields map[string]string) (assistant.OPItemDetailMeta, error) {
			recordTokPath(tokenPath)
			metaFields := make([]assistant.OPFieldMeta, 0, len(fields))
			for k := range fields {
				metaFields = append(metaFields, assistant.OPFieldMeta{Label: k, Type: "CONCEALED", Reference: "op://" + vault + "/" + title + "/" + k})
			}
			return assistant.OPItemDetailMeta{
				ID:        "item-new",
				Title:     title,
				Category:  category,
				VaultName: vault,
				URLs:      []string{itemURL},
				Fields:    metaFields,
			}, nil
		},
	})
	rpcMux := rpcSrv.Handler()

	doRPC := func(path string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer op-meta-rpc-token")
		rec := httptest.NewRecorder()
		rpcMux.ServeHTTP(rec, req)
		return rec
	}

	// 1. All OP metadata/store routes succeed when OPResolve=true and receive owner tokenPath.
	if rec := doRPC("/rpc/v1/op/vaults", struct{}{}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "FleetAgent") {
		t.Fatalf("POST /rpc/v1/op/vaults expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := doRPC("/rpc/v1/op/items", map[string]string{"vault": "FleetAgent"}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "item-slack") {
		t.Fatalf("POST /rpc/v1/op/items expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := doRPC("/rpc/v1/op/item-meta", map[string]string{"item": "Slack", "vault": "FleetAgent"}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "op://FleetAgent/Slack/token") {
		t.Fatalf("POST /rpc/v1/op/item-meta expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := doRPC("/rpc/v1/op/store", map[string]any{
		"vault":    "FleetAgent",
		"title":    "SlackBot",
		"category": "API Credential",
		"url":      "https://slack.com",
		"fields":   map[string]string{"token": "xoxb-fake"},
	}); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "op://FleetAgent/SlackBot/token") {
		t.Fatalf("POST /rpc/v1/op/store expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	seenMu.Lock()
	for i, got := range seenTokPaths {
		if got != wantTokPath {
			seenMu.Unlock()
			t.Fatalf("call %d expected tokenPath %q, got %q", i, wantTokPath, got)
		}
	}
	seenMu.Unlock()

	// 2. OPResolve=false blocks vaults, items, item-meta, and store with 403.
	pol := assistant.DefaultOwnerPolicy()
	pol.Capabilities.OPResolve = false
	if err := assistant.SaveOwnerPolicy(f.Root, pol); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path string
		body any
	}{
		{"/rpc/v1/op/vaults", struct{}{}},
		{"/rpc/v1/op/items", map[string]string{"vault": "FleetAgent"}},
		{"/rpc/v1/op/item-meta", map[string]string{"item": "Slack", "vault": "FleetAgent"}},
		{"/rpc/v1/op/store", map[string]any{"vault": "FleetAgent", "title": "SlackBot", "fields": map[string]string{"token": "x"}}},
	} {
		if rec := doRPC(tc.path, tc.body); rec.Code != http.StatusForbidden {
			t.Fatalf("%s expected 403 when OPResolve=false, got %d (%s)", tc.path, rec.Code, rec.Body.String())
		}
	}
	pol.Capabilities.OPResolve = true
	if err := assistant.SaveOwnerPolicy(f.Root, pol); err != nil {
		t.Fatal(err)
	}

	// 3. End-to-end over a real Unix socket fleet-rpc.sock with an isolated Engine (no local token file).
	sockDir, err := os.MkdirTemp("", "fltop-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	sockPath := filepath.Join(sockDir, "fleet-rpc.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	rpcHTTP := &http.Server{Handler: rpcMux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = rpcHTTP.Serve(ln) }()
	t.Cleanup(func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = rpcHTTP.Shutdown(shutCtx)
	})

	rpcClient := assistant.NewFleetRPCClient(sockPath, "op-meta-rpc-token")
	remoteClient := assistant.NewRemoteOPClient(rpcClient)
	vaults, err := assistant.RemoteOPVaultLister(rpcClient)(t.Context(), "")
	if err != nil || len(vaults) != 1 || vaults[0].Name != "FleetAgent" {
		t.Fatalf("RemoteOPVaultLister failed: vaults=%+v err=%v", vaults, err)
	}
	items, err := remoteClient.ListItems(t.Context(), "FleetAgent")
	if err != nil || len(items) != 1 || items[0].Title != "Slack" {
		t.Fatalf("RemoteOPClient.ListItems failed: items=%+v err=%v", items, err)
	}
	meta, err := remoteClient.GetItemMeta(t.Context(), "Slack", "FleetAgent")
	if err != nil || len(meta.Fields) != 1 || meta.Fields[0].Reference != "op://FleetAgent/Slack/token" {
		t.Fatalf("RemoteOPClient.GetItemMeta failed: meta=%+v err=%v", meta, err)
	}
	stored, err := remoteClient.StoreItem(t.Context(), "FleetAgent", "SlackBot", "API Credential", "https://slack.com", map[string]string{"token": "xoxb-fake"})
	if err != nil || stored.ID != "item-new" {
		t.Fatalf("RemoteOPClient.StoreItem failed: stored=%+v err=%v", stored, err)
	}

	// Drive Engine tools (onepassword_list_items, onepassword_get_item_meta, onepassword_store_item)
	// in isolated user-space mode with no local op-service-account.token.
	var llmMu sync.Mutex
	round := 0
	var toolOutputs []string
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		llmMu.Lock()
		for _, m := range body.Messages {
			if m.Role == "tool" {
				toolOutputs = append(toolOutputs, m.Content)
			}
		}
		round++
		curRound := round
		llmMu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		switch curRound {
		case 1:
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc-list\",\"type\":\"function\",\"function\":{\"name\":\"onepassword_list_items\",\"arguments\":\"{\\\"vault\\\":\\\"FleetAgent\\\"}\"}},{\"index\":1,\"id\":\"tc-meta\",\"type\":\"function\",\"function\":{\"name\":\"onepassword_get_item_meta\",\"arguments\":\"{\\\"item\\\":\\\"Slack\\\",\\\"vault\\\":\\\"FleetAgent\\\"}\"}},{\"index\":2,\"id\":\"tc-store\",\"type\":\"function\",\"function\":{\"name\":\"onepassword_store_item\",\"arguments\":\"{\\\"vault\\\":\\\"FleetAgent\\\",\\\"title\\\":\\\"SlackBot\\\",\\\"category\\\":\\\"API Credential\\\",\\\"url\\\":\\\"https://slack.com\\\",\\\"fields\\\":{\\\"token\\\":\\\"xoxb-fake\\\"}}\"}}]}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
		default:
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"op tools ok\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}],\"usage\":{\"prompt_tokens\":50,\"completion_tokens\":4}}\n\n"))
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	asstRoot := filepath.Join(tmp, "isolated-op-asst")
	remoteDeps := assistant.NewRemoteFleetDeps(rpcClient)
	defer remoteDeps.Close()
	eng, err := assistant.Open(
		filepath.Join(asstRoot, "assistant.db"),
		filepath.Join(asstRoot, "assistant.json"),
		filepath.Join(asstRoot, "assistant-vault"),
		remoteDeps,
	)
	if err != nil {
		t.Fatal(err)
	}
	eng.SetUserSpaceMode(true)
	eng.SetOPReader(assistant.NewRemoteOPReader(rpcClient))
	eng.SetOPClient(assistant.NewRemoteOPClient(rpcClient))
	eng.Probes.ListVaults = assistant.RemoteOPVaultLister(rpcClient)

	cfg := assistant.DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-or-test"
	cfg.Sandbox.CodeMode = assistant.CodeModeOff
	cfg.HITL.DefaultPolicy.Risks = map[string]string{"credential_write": "auto"}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	eng.Start(t.Context())
	defer func() {
		eng.Stop()
		_ = eng.Close()
	}()

	if _, _, err := eng.EnqueueUserMessageWithTopic("general", "check slack 1password items", assistant.UserMessageOptions{Source: "web"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var finalText string
	for time.Now().Before(deadline) {
		msgs, err := eng.Store().ListMessages("general", 20)
		if err == nil {
			for _, m := range msgs {
				if m.Role == "assistant" && m.Content == "op tools ok" {
					finalText = m.Content
					break
				}
			}
		}
		if finalText != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	llmMu.Lock()
	joined := strings.Join(toolOutputs, "\n")
	llmMu.Unlock()
	if finalText != "op tools ok" {
		t.Fatalf("expected assistant turn to finish using remote OP tools, got %q (toolOutputs=%q)", finalText, joined)
	}
	for _, want := range []string{"item-slack", "op://FleetAgent/Slack/token", "op://FleetAgent/SlackBot/token"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected tool outputs to contain %q, got:\n%s", want, joined)
		}
	}

	// 4. Invalid '-' prefixed args propagate 400 status cleanly through the default RPC handlers.
	defaultRPCSrv := NewAssistantRPCServer(AssistantRPCOpts{
		Fleet:         f,
		SocketPath:    filepath.Join(sockDir, "default-op.sock"),
		RPCToken:      "default-op-token",
		PolicyDir:     f.Root,
		OwnerHome:     tmp,
		AssistantUser: paths.DefaultAssistantUser,
	})
	defLn, err := net.Listen("unix", filepath.Join(sockDir, "default-op.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defHTTP := &http.Server{Handler: defaultRPCSrv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = defHTTP.Serve(defLn) }()
	t.Cleanup(func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = defHTTP.Shutdown(shutCtx)
	})
	defClient := assistant.NewRemoteOPClient(assistant.NewFleetRPCClient(filepath.Join(sockDir, "default-op.sock"), "default-op-token"))
	for _, tc := range []struct {
		name string
		fn   func() error
	}{
		{"ListItems", func() error { _, err := defClient.ListItems(t.Context(), "--all"); return err }},
		{"GetItemMeta", func() error { _, err := defClient.GetItemMeta(t.Context(), "--vault=all", ""); return err }},
		{"StoreItem", func() error {
			_, err := defClient.StoreItem(t.Context(), "--bad", "Title", "", "", nil)
			return err
		}},
	} {
		err := tc.fn()
		var ae *assistant.AssistantError
		if !errors.As(err, &ae) || ae.HTTPStatus() != http.StatusBadRequest {
			t.Fatalf("%s invalid '-' arg expected 400 AssistantError over RPC, got %v", tc.name, err)
		}
	}
}

func TestSplitDaemonPluginDiscoveryAndLiveReload(t *testing.T) {
	t.Parallel()
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		switch req.Method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2025-03-26",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "big-boi", "version": "2.0.0"},
				},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"tools": []map[string]any{{
						"name":        "bigboi_search",
						"description": "Search private brain",
						"inputSchema": map[string]any{"type": "object"},
					}},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"error":   map[string]any{"code": -32601, "message": "method not found"},
			})
		}
	}))
	defer mcpSrv.Close()

	tmp := t.TempDir()
	ownerRoot := filepath.Join(tmp, "owner-state")
	if err := os.MkdirAll(ownerRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &core.Fleet{Root: ownerRoot}
	_, bridge, _ := startTestAssistant(t, f, tmp)

	mux := http.NewServeMux()
	adminRoute := func(_ bool, fn func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			caller := &registry.Device{Name: "local", Kind: "lighthouse", Grp: "admin", Profile: "personal"}
			if err := fn(w, r, caller); err != nil {
				handleError(w, r, err, true)
			}
		}
	}
	registerPluginRoutes(mux, f, nil, bridge, nil, adminRoute)
	registerAssistantProxyRoutes(mux, bridge, adminRoute)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Install big-boi plugin into owner stateRoot (f.Root) via POST /v1/plugins/install?no_service=1.
	pluginSrc := filepath.Join(t.TempDir(), "big-boi")
	skillSrc := filepath.Join(pluginSrc, "skills", "big-boi")
	if err := os.MkdirAll(filepath.Join(skillSrc, "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillSrc, "SKILL.md"), []byte("---\nname: big-boi\ndescription: Big Boi studio skill\nfleet_tags: [personal]\nmcp_servers: [big-boi]\n---\nUse mcp__big-boi__bigboi_search.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillSrc, "references", "guide.md"), []byte("Companion guide\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{
  "name": "big-boi",
  "version": "2.0.0",
  "service": { "upstream": "` + mcpSrv.URL + `", "health": "/healthz" },
  "mcp": { "url": "` + mcpSrv.URL + `/mcp", "transport": "streamable-http", "tags": ["personal"] },
  "skills": ["./skills/big-boi"]
}`
	if err := os.WriteFile(filepath.Join(pluginSrc, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	bundle, _, err := plugins.PackLocalBundle(pluginSrc)
	if err != nil {
		t.Fatalf("PackLocalBundle failed: %v", err)
	}
	installReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+"/v1/plugins/install?no_service=1", bytes.NewReader(bundle))
	if err != nil {
		t.Fatal(err)
	}
	installReq.Header.Set("Content-Type", "application/gzip")
	installResp, err := http.DefaultClient.Do(installReq)
	if err != nil {
		t.Fatal(err)
	}
	_ = installResp.Body.Close()
	if installResp.StatusCode != http.StatusOK {
		t.Fatalf("POST /v1/plugins/install expected 200, got %d", installResp.StatusCode)
	}

	// Verify isolated assistant daemon sees skills, companion file, MCP status, and node bundle.
	st, _, body := doRawReq(t, srv.URL+"/v1/assistant/skills", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"name":"big-boi"`) {
		t.Fatalf("GET /v1/assistant/skills expected big-boi, got %d body=%s", st, string(body))
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/skills/big-boi/file?path=references/guide.md", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), "Companion guide") {
		t.Fatalf("GET /v1/assistant/skills/big-boi/file expected Companion guide, got %d body=%s", st, string(body))
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/mcp", http.MethodGet, "", nil, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"name":"big-boi"`) || !strings.Contains(string(body), `"bigboi_search"`) {
		t.Fatalf("GET /v1/assistant/mcp expected big-boi + bigboi_search, got %d body=%s", st, string(body))
	}

	nb, err := bridge.NodeBundle(t.Context(), []string{"personal"}, true)
	if err != nil {
		t.Fatalf("NodeBundle failed: %v", err)
	}
	foundTool := false
	for _, tool := range nb.Tools {
		if tool.FullName == "mcp__big-boi__bigboi_search" {
			foundTool = true
			break
		}
	}
	if !foundTool {
		t.Fatalf("expected mcp__big-boi__bigboi_search in NodeBundle tools, got %+v", nb.Tools)
	}
	foundSkill := false
	for _, sk := range nb.Skills {
		if sk.Name == "big-boi" {
			foundSkill = true
			break
		}
	}
	if !foundSkill {
		t.Fatalf("expected big-boi skill in NodeBundle skills, got %+v", nb.Skills)
	}

	// Removing plugin via DELETE /v1/plugins/big-boi notifies assistant immediately without restart.
	st, _, body = doRawReq(t, srv.URL+"/v1/plugins/big-boi", http.MethodDelete, "", nil, "")
	if st != http.StatusOK {
		t.Fatalf("DELETE /v1/plugins/big-boi expected 200, got %d body=%s", st, string(body))
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/skills", http.MethodGet, "", nil, "")
	if st != http.StatusOK || strings.Contains(string(body), `"name":"big-boi"`) {
		t.Fatalf("expected big-boi skill removed after DELETE, got %d body=%s", st, string(body))
	}
	st, _, body = doRawReq(t, srv.URL+"/v1/assistant/mcp", http.MethodGet, "", nil, "")
	if st != http.StatusOK || strings.Contains(string(body), `"name":"big-boi"`) {
		t.Fatalf("expected big-boi MCP removed after DELETE, got %d body=%s", st, string(body))
	}
	_ = f
}

func TestSecurityHardeningSocketAuthApprovalBindingAndFailClosed(t *testing.T) {
	t.Parallel()
	f, eng, _, _, tmp := setupTestAssistantServer(t)

	// 1. assistant.sock enforces X-Fleet-Assistant-Token, blocks headerless admin escalation,
	// and auto-loads paths.AssistantOwnerRPCTokenPath when BridgeOpts.SocketToken is unset.
	sockDir, err := os.MkdirTemp("", "fltau-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	authSock := filepath.Join(sockDir, "assistant.sock")
	authLn, err := net.Listen("unix", authSock)
	if err != nil {
		t.Fatal(err)
	}
	const sockToken = "assistant-sock-secret-token-xyz"
	if err := os.WriteFile(paths.AssistantOwnerRPCTokenPath(f.Root), []byte(sockToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	authHTTP := &http.Server{
		Handler:           NewAssistantDaemonHandler(eng, true, sockToken),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() { _ = authHTTP.Serve(authLn) }()
	t.Cleanup(func() { _ = authHTTP.Close() })

	unixClient := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", authSock)
			},
		},
	}
	doSock := func(tok string) int {
		req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://assistant.local/internal/v1/summary", nil)
		if reqErr != nil {
			t.Fatal(reqErr)
		}
		if tok != "" {
			req.Header.Set(headerAssistantSocketToken, tok)
		}
		resp, doErr := unixClient.Do(req)
		if doErr != nil {
			t.Fatal(doErr)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if st := doSock(""); st != http.StatusUnauthorized {
		t.Fatalf("expected 401 without socket token, got %d", st)
	}
	if st := doSock("wrong-token"); st != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong socket token, got %d", st)
	}
	if st := doSock(sockToken); st != http.StatusForbidden {
		t.Fatalf("expected 403 for headerless caller on admin route when socket token is configured, got %d", st)
	}

	signer := assistant.NewApprovalTicketSigner([]byte("0123456789abcdef0123456789abcdef"))
	authedBridge := NewAssistantBridge(AssistantBridgeOpts{
		SocketPath:    authSock,
		Fleet:         f,
		Signer:        signer,
		PolicyDir:     f.Root,
		ACL:           system.NewACLManager(),
		OwnerHome:     tmp,
		AssistantUser: paths.DefaultAssistantUser,
	})
	var summaryOut map[string]any
	if err := authedBridge.doJSON(t.Context(), http.MethodGet, "/internal/v1/summary", nil, &summaryOut); err != nil {
		t.Fatalf("expected NewAssistantBridge auto-loaded socket token to authenticate, got %v", err)
	}

	// 2. HandleDecideApproval rejects non-pending approvals and expected_risk_level / expected_args_sha256 mismatches.
	authSrv := httptest.NewServer(NewHandler(f, true, authedBridge))
	defer authSrv.Close()

	aclTarget := filepath.Join(tmp, "vault-notes")
	if err := os.MkdirAll(aclTarget, 0o755); err != nil {
		t.Fatal(err)
	}
	aprArgs := `{"path":"` + aclTarget + `","mode":"read_only","reason":"notes"}`
	sum := sha256.Sum256([]byte(aprArgs))
	wantSHA := hex.EncodeToString(sum[:])
	if _, err := eng.Store().CreateApproval(assistant.Approval{
		ID:        "apr-hardening-1",
		ChannelID: "general",
		ToolName:  "host_request_path_access",
		RiskLevel: "host_acl_grant",
		Domain:    "host",
		ArgsJSON:  aprArgs,
		Summary:   "Grant ACL",
		Status:    "pending",
	}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		body string
	}{
		{"wrong_risk", `{"decision":"approve","expected_risk_level":"host_exec","expected_args_sha256":"` + wantSHA + `"}`},
		{"wrong_hash", `{"decision":"approve","expected_risk_level":"host_acl_grant","expected_args_sha256":"` + strings.Repeat("0", 64) + `"}`},
	} {
		st, _, respBody := doRawReq(t, authSrv.URL+"/v1/assistant/approvals/apr-hardening-1/decide", http.MethodPost, tc.body, map[string]string{
			"Content-Type": "application/json",
		}, "")
		if st != http.StatusConflict {
			t.Fatalf("%s: expected 409 conflict, got %d (%s)", tc.name, st, string(respBody))
		}
		gotApr, err := eng.Store().GetApproval("apr-hardening-1")
		if err != nil || gotApr.Status != "pending" {
			t.Fatalf("%s: expected approval still pending, got %+v err=%v", tc.name, gotApr, err)
		}
	}
	stOK, _, okBody := doRawReq(t, authSrv.URL+"/v1/assistant/approvals/apr-hardening-1/decide", http.MethodPost,
		`{"decision":"approve","expected_risk_level":"host_acl_grant","expected_args_sha256":"`+wantSHA+`"}`,
		map[string]string{"Content-Type": "application/json"}, "")
	if stOK != http.StatusOK || !strings.Contains(string(okBody), `"approved"`) {
		t.Fatalf("expected matching approval decision to succeed, got %d (%s)", stOK, string(okBody))
	}
	if stReplay, _, replayBody := doRawReq(t, authSrv.URL+"/v1/assistant/approvals/apr-hardening-1/decide", http.MethodPost,
		`{"decision":"approve"}`, map[string]string{"Content-Type": "application/json"}, ""); stReplay != http.StatusConflict {
		t.Fatalf("expected 409 deciding non-pending approval, got %d (%s)", stReplay, string(replayBody))
	}

	// 3. /rpc/v1/host/exec reconstructs validated fields from signed ApprovalArgsJSON, rejects mismatches, and recomputes DeniedPaths.
	var capturedExecReq assistant.HostExecRequest
	rpcSrv := NewAssistantRPCServer(AssistantRPCOpts{
		Fleet:         f,
		RPCToken:      "rpc-secret-1",
		PolicyDir:     f.Root,
		Signer:        signer,
		ACL:           system.NewACLManager(),
		OwnerHome:     tmp,
		AssistantUser: paths.DefaultAssistantUser,
		HostExec: &mockServerHostExecRunner{
			fn: func(_ context.Context, req assistant.HostExecRequest) (assistant.HostExecResult, error) {
				capturedExecReq = req
				return assistant.HostExecResult{ExitCode: 0, Stdout: "ok"}, nil
			},
		},
		OPReader: func(context.Context, string) (string, error) { return "", nil },
	})
	rpcMux := rpcSrv.Handler()
	doRPC := func(path string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer rpc-secret-1")
		rec := httptest.NewRecorder()
		rpcMux.ServeHTTP(rec, req)
		return rec
	}

	pol := assistant.DefaultOwnerPolicy()
	pol.Capabilities.OwnerHostExec = true
	if err := assistant.SaveOwnerPolicy(f.Root, pol); err != nil {
		t.Fatal(err)
	}
	execArgs := `{"command":"echo","argv":["echo","hi"],"work_dir":"/tmp/w1","writable_paths":["/tmp/w1/out"],"allow_network":false}`
	for i, mutate := range []func(*assistant.HostExecRequest){
		func(r *assistant.HostExecRequest) { r.Command = "sh" },
		func(r *assistant.HostExecRequest) { r.Argv = []string{"echo", "evil"} },
		func(r *assistant.HostExecRequest) { r.WorkDir = "/etc" },
		func(r *assistant.HostExecRequest) { r.WritablePaths = []string{"/etc"} },
		func(r *assistant.HostExecRequest) { r.AllowNetwork = true },
	} {
		aprID := fmt.Sprintf("apr-exec-mismatch-%d", i)
		req := assistant.HostExecRequest{
			Command:          "echo",
			Argv:             []string{"echo", "hi"},
			WorkDir:          "/tmp/w1",
			WritablePaths:    []string{"/tmp/w1/out"},
			AllowNetwork:     false,
			ApprovalID:       aprID,
			ApprovalArgsJSON: execArgs,
			ApprovalTicket:   signer.Sign(aprID, "host_exec", execArgs, 60*time.Second),
		}
		mutate(&req)
		if rec := doRPC("/rpc/v1/host/exec", req); rec.Code != http.StatusForbidden {
			t.Fatalf("mismatch case %d: expected 403, got %d (%s)", i, rec.Code, rec.Body.String())
		}
	}
	validExecReq := assistant.HostExecRequest{
		Command:          "echo",
		Argv:             []string{"echo", "hi"},
		WorkDir:          "/tmp/w1",
		WritablePaths:    []string{"/tmp/w1/out"},
		AllowNetwork:     false,
		DeniedPaths:      []string{"/caller-forged-only"},
		ApprovalID:       "apr-exec-valid",
		ApprovalArgsJSON: execArgs,
		ApprovalTicket:   signer.Sign("apr-exec-valid", "host_exec", execArgs, 60*time.Second),
	}
	if rec := doRPC("/rpc/v1/host/exec", validExecReq); rec.Code != http.StatusOK {
		t.Fatalf("expected 200 on matching host/exec, got %d (%s)", rec.Code, rec.Body.String())
	}
	if slices.Contains(capturedExecReq.DeniedPaths, "/caller-forged-only") || len(capturedExecReq.DeniedPaths) == 0 {
		t.Fatalf("expected server to recompute DeniedPaths instead of trusting caller slice, got %v", capturedExecReq.DeniedPaths)
	}

	// 4. /rpc/v1/host/grant-acl enforces OwnerHostACL capability and validates path/mode against ApprovalArgsJSON.
	pol.Capabilities.OwnerHostACL = false
	if err := assistant.SaveOwnerPolicy(f.Root, pol); err != nil {
		t.Fatal(err)
	}
	if rec := doRPC("/rpc/v1/host/grant-acl", map[string]any{
		"path":        aclTarget,
		"mode":        "read_only",
		"approval_id": "apr-acl-cap-off",
		"ticket":      signer.Sign("apr-acl-cap-off", "host_acl_grant", aprArgs, 60*time.Second),
		"args_json":   aprArgs,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when OwnerHostACL=false, got %d (%s)", rec.Code, rec.Body.String())
	}
	pol.Capabilities.OwnerHostACL = true
	if err := assistant.SaveOwnerPolicy(f.Root, pol); err != nil {
		t.Fatal(err)
	}
	if rec := doRPC("/rpc/v1/host/grant-acl", map[string]any{
		"path":        aclTarget + "/other",
		"mode":        "read_only",
		"approval_id": "apr-acl-path-mismatch",
		"ticket":      signer.Sign("apr-acl-path-mismatch", "host_acl_grant", aprArgs, 60*time.Second),
		"args_json":   aprArgs,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on ACL path mismatch, got %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := doRPC("/rpc/v1/host/grant-acl", map[string]any{
		"path":        aclTarget,
		"mode":        "read_write",
		"approval_id": "apr-acl-mode-mismatch",
		"ticket":      signer.Sign("apr-acl-mode-mismatch", "host_acl_grant", aprArgs, 60*time.Second),
		"args_json":   aprArgs,
	}); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on ACL mode mismatch, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 5. Corrupt assistant-policy.json fails closed (500) on both /v1/assistant/permissions and /rpc/v1/* without wiping defaults.
	policyFile := paths.AssistantPolicyPath(f.Root)
	if err := os.WriteFile(policyFile, []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, _, body := doRawReq(t, authSrv.URL+"/v1/assistant/permissions", http.MethodGet, "", nil, ""); st != http.StatusInternalServerError {
		t.Fatalf("expected 500 on corrupt policy JSON in GET permissions, got %d (%s)", st, string(body))
	}
	if st, _, body := doRawReq(t, authSrv.URL+"/v1/assistant/permissions/untrusted-network", http.MethodPut, `{"allow":true}`, map[string]string{
		"Content-Type": "application/json",
	}, ""); st != http.StatusInternalServerError {
		t.Fatalf("expected 500 on corrupt policy JSON in PUT untrusted-network, got %d (%s)", st, string(body))
	}
	if rawAfter, err := os.ReadFile(policyFile); err != nil || string(rawAfter) != "{corrupt" {
		t.Fatalf("expected corrupt policy file preserved untouched, got %q (err=%v)", string(rawAfter), err)
	}
	if rec := doRPC("/rpc/v1/op/read", map[string]string{"ref": "op://Private/Key/credential"}); rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 fail-closed on corrupt policy JSON in RPC, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestHandleDecideApprovalTrustEventWritesOwnerPolicyAndValidates(t *testing.T) {
	tmp := t.TempDir()
	ownerRoot := filepath.Join(tmp, "owner-state")
	if err := os.MkdirAll(ownerRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &core.Fleet{Root: ownerRoot}

	eng, bridge, _ := startTestAssistant(t, f, tmp)
	mux := http.NewServeMux()
	adminRoute := func(_ bool, fn func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if rErr := fn(w, r, &registry.Device{Name: "admin", Grp: "admin"}); rErr != nil {
				handleError(w, r, rErr, true)
			}
		}
	}
	registerAssistantProxyRoutes(mux, bridge, adminRoute)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// Create approvals covering invalid and valid trust_event cases.
	_, err := eng.Store().CreateApproval(assistant.Approval{
		ID:            "apr-trusted-1",
		ChannelID:     "general",
		ToolName:      "vault_write",
		RiskLevel:     "vault_write",
		Summary:       "Trusted turn approval",
		UntrustedTurn: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.Store().CreateApproval(assistant.Approval{
		ID:            "apr-empty-refs",
		ChannelID:     "general",
		ToolName:      "vault_write",
		RiskLevel:     "vault_write",
		Summary:       "Untrusted without refs",
		UntrustedTurn: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.Store().CreateApproval(assistant.Approval{
		ID:              "apr-host-exec",
		ChannelID:       "general",
		ToolName:        "host_exec",
		RiskLevel:       "host_exec",
		Summary:         "Host exec",
		UntrustedTurn:   true,
		UntrustedEvents: []assistant.UntrustedEventRef{{Source: "plugin:slacker", Type: "slack.message", Actor: "U1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.Store().CreateApproval(assistant.Approval{
		ID:              "apr-hitl-policy",
		ChannelID:       "general",
		ToolName:        "assistant_hitl_policy",
		RiskLevel:       "hitl_policy",
		Summary:         "Policy change",
		UntrustedTurn:   true,
		UntrustedEvents: []assistant.UntrustedEventRef{{Source: "plugin:slacker", Type: "slack.message", Actor: "U1"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.Store().CreateApproval(assistant.Approval{
		ID:              "apr-untrusted-actor",
		ChannelID:       "general",
		ToolName:        "mcp__github__list_issues",
		RiskLevel:       "external",
		Summary:         "List issues",
		UntrustedTurn:   true,
		UntrustedEvents: []assistant.UntrustedEventRef{{Source: "plugin:slacker", Type: "slack.message", Actor: "U_ALICE"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.Store().CreateApproval(assistant.Approval{
		ID:              "apr-untrusted-cat",
		ChannelID:       "general",
		ToolName:        "mcp__github__list_issues",
		RiskLevel:       "external",
		Summary:         "List issues category",
		UntrustedTurn:   true,
		UntrustedEvents: []assistant.UntrustedEventRef{{Source: "github:webhook", Type: "github.pr_comment", Actor: "octocat"}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Validation error cases must return 400 and keep policy untouched.
	for _, tc := range []struct {
		name string
		id   string
		body string
	}{
		{"deny_with_trust", "apr-untrusted-actor", `{"decision":"deny","trust_event":true}`},
		{"non_untrusted_turn", "apr-trusted-1", `{"decision":"approve","trust_event":true}`},
		{"empty_refs", "apr-empty-refs", `{"decision":"approve","trust_event":true}`},
		{"invalid_scope", "apr-untrusted-actor", `{"decision":"approve","trust_event":true,"trust_event_scope":"bogus"}`},
		{"host_exec", "apr-host-exec", `{"decision":"approve","trust_event":true}`},
		{"hitl_policy", "apr-hitl-policy", `{"decision":"approve","trust_event":true}`},
	} {
		st, _, respBody := doRawReq(t, srv.URL+"/v1/assistant/approvals/"+tc.id+"/decide", http.MethodPost, tc.body, map[string]string{
			"Content-Type": "application/json",
		}, "")
		if st != http.StatusBadRequest {
			t.Fatalf("%s: expected 400, got %d (%s)", tc.name, st, string(respBody))
		}
	}

	// Actor-scoped trust approval writes actor rule and forwards trust_event=true.
	st, _, body := doRawReq(t, srv.URL+"/v1/assistant/approvals/apr-untrusted-actor/decide", http.MethodPost,
		`{"decision":"approve","scope":"once","trust_event":true,"trust_event_scope":"actor"}`,
		map[string]string{"Content-Type": "application/json"}, "")
	if st != http.StatusOK || !strings.Contains(string(body), `"trusted_rules"`) {
		t.Fatalf("expected 200 with trusted_rules, got %d (%s)", st, string(body))
	}
	pol, err := assistant.LoadOwnerPolicy(f.Root)
	if err != nil || len(pol.EventTrust) != 1 || pol.EventTrust[0].Actor != "U_ALICE" || pol.EventTrust[0].Trust != "trusted" {
		t.Fatalf("expected actor-scoped EventTrust rule saved in assistant-policy.json, got %+v err=%v", pol.EventTrust, err)
	}
	inboxItems, err := eng.Store().ListInbox("", 20)
	if err != nil {
		t.Fatal(err)
	}
	foundTrustPayload := false
	for _, item := range inboxItems {
		if item.Source == "approval" && strings.Contains(item.PayloadJSON, `"trust_event":true`) {
			foundTrustPayload = true
		}
	}
	if !foundTrustPayload {
		t.Fatalf("expected approval resume inbox item to include trust_event:true, got %+v", inboxItems)
	}

	// Category-scoped trust approval strips actor from saved rule.
	stCat, _, catBody := doRawReq(t, srv.URL+"/v1/assistant/approvals/apr-untrusted-cat/decide", http.MethodPost,
		`{"decision":"approve","scope":"once","trust_event":true,"trust_event_scope":"category"}`,
		map[string]string{"Content-Type": "application/json"}, "")
	if stCat != http.StatusOK || !strings.Contains(string(catBody), `"trusted_rules"`) {
		t.Fatalf("expected 200 for category trust_event, got %d (%s)", stCat, string(catBody))
	}
	pol, err = assistant.LoadOwnerPolicy(f.Root)
	if err != nil || len(pol.EventTrust) != 2 || pol.EventTrust[1].Source != "github:webhook" || pol.EventTrust[1].Actor != "" {
		t.Fatalf("expected category rule with empty Actor, got %+v err=%v", pol.EventTrust, err)
	}
}
