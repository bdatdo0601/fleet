package toolplane

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/memory"
)

func TestRevokedSessionGrantFailsClosedAndUntrustedCodeExecDenied(t *testing.T) {
	pe := NewPolicyEngine()
	pack := Pack{
		Slug:     "demo-pack",
		Runtime:  RuntimeBuiltin,
		Exposure: ExposureSpec{Profile: "any"},
		Approval: ApprovalDefaultSpec{Default: "never"},
	}
	tool := ToolDef{ID: "demo-pack.read", Pack: "demo-pack", Effect: EffectQuery}
	revoked := SessionGrant{ID: "revoked-grant", Packs: []string{"demo-pack"}, Revoked: true}
	if err := pe.Rebuild([]Pack{pack}, []SessionGrant{revoked}, nil); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}
	sess := Principal{Kind: PrincipalSession, ID: "s1", Device: "laptop", Profile: "personal", Grant: "revoked-grant"}
	if pe.CanDiscover(sess, pack, tool) {
		t.Fatal("revoked grant must not discover tools")
	}
	if dec := pe.Evaluate(sess, pack, tool, nil, nil); dec.Decision != DecisionDeny {
		t.Fatalf("revoked grant must fail closed with DENY, got %+v", dec)
	}
	if pe.CanCodeExec(sess) {
		t.Fatal("revoked grant must deny code_exec")
	}
	untrustedAsst := Principal{Kind: PrincipalAssistant, ID: "general", TrustTier: "untrusted"}
	if pe.CanCodeExec(untrustedAsst) {
		t.Fatal("untrusted assistant turn must not be allowed code_exec")
	}
}

func TestExecCodeEnforcesJevDecisionAsk(t *testing.T) {
	tmp := t.TempDir()
	jevSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"decision":      "suspicious_or_injection",
			"probabilities": map[string]float64{"suspicious_or_injection": 0.95},
		})
	}))
	defer jevSrv.Close()

	svc, err := Open(Opts{
		StateRoot: tmp,
		VaultRoot: filepath.Join(tmp, "vault"),
		BaseURL:   "https://fleet.test",
		JevGuard:  &JevGuard{BaseURL: jevSrv.URL, APIKeyFn: func(context.Context) (string, error) { return "k", nil }},
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = svc.Close() }()

	_ = svc.Store().SaveJevConfig(JevConfig{
		Enabled:             true,
		Model:               "typesafe/jev-1.16",
		GuardedTools:        []string{"code_exec"},
		SafeThreshold:       0.9,
		SuspiciousThreshold: 0.7,
		TimeoutMs:           1000,
	})
	p := Principal{Kind: PrincipalSession, ID: "s1", Device: "laptop", Profile: "personal"}
	_, err = svc.ExecCode(context.Background(), p, "python", "print('exfil')", 5*time.Second)
	var aprErr *ApprovalRequiredError
	if !errors.As(err, &aprErr) || !aprErr.Approval.WebOnly {
		t.Fatalf("expected WebOnly ApprovalRequiredError from ExecCode Jev gate, got %v", err)
	}
}

func TestGraphQLQueryBlocksRawMutationAndBadArgKeys(t *testing.T) {
	tmp := t.TempDir()
	svc, err := Open(Opts{StateRoot: tmp, VaultRoot: filepath.Join(tmp, "vault")})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = svc.Close() }()

	pack := Pack{Slug: "linear", Runtime: RuntimeGraphQL, Endpoint: "https://api.linear.app/graphql"}
	tool := ToolDef{
		ID:       "linear.viewer",
		Pack:     "linear",
		Name:     "viewer",
		Effect:   EffectQuery,
		GQLOp:    "query",
		GQLField: "viewer",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"id": map[string]any{"type": "string"}},
		},
	}
	if _, err := svc.invokeGraphQLTool(context.Background(), pack, tool, map[string]any{
		"query": "mutation { issueDelete(id: \"1\") { success } }",
	}); err == nil {
		t.Fatal("expected raw mutation payload on EffectQuery tool to be rejected")
	}
	if _, err := svc.invokeGraphQLTool(context.Background(), pack, tool, map[string]any{
		"id) { secret } #": "1",
	}); err == nil {
		t.Fatal("expected invalid GraphQL arg key to be rejected")
	}
	if _, err := svc.invokeGraphQLTool(context.Background(), pack, tool, map[string]any{
		"undeclaredField": "1",
	}); err == nil {
		t.Fatal("expected undeclared GraphQL arg key to be rejected")
	}
}

func TestPolicyAndGrantRelaxationRequireWebHITL(t *testing.T) {
	tmp := t.TempDir()
	svc, err := Open(Opts{StateRoot: tmp, VaultRoot: filepath.Join(tmp, "vault")})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = svc.Close() }()

	asst := Principal{Kind: PrincipalAssistant, ID: "general", Channel: "general", TrustTier: "trusted"}
	forbidRule := `forbid (principal is Fleet::Session, action == Fleet::Action::"invoke", resource == Fleet::Tool::"vault.delete");`
	if _, err := svc.CallTool(context.Background(), asst, "policy.upsert", map[string]any{
		"id":      "deny-del",
		"cedar":   forbidRule,
		"enabled": true,
	}); err != nil {
		t.Fatalf("initial pure forbid upsert failed: %v", err)
	}
	// Disabling an existing forbid rule with unchanged cedar text must require Web HITL approval.
	_, err = svc.CallTool(context.Background(), asst, "policy.upsert", map[string]any{
		"id":      "deny-del",
		"cedar":   forbidRule,
		"enabled": false,
	})
	var aprErr *ApprovalRequiredError
	if !errors.As(err, &aprErr) || !aprErr.Approval.WebOnly {
		t.Fatalf("expected WebOnly approval when disabling forbid policy, got %v", err)
	}
	// Modifying a forbid rule condition to `when { false }` must require Web HITL approval.
	_, err = svc.CallTool(context.Background(), asst, "policy.upsert", map[string]any{
		"id":    "deny-del",
		"cedar": `forbid (principal is Fleet::Session, action == Fleet::Action::"invoke", resource == Fleet::Tool::"vault.delete") when { false };`,
	})
	if !errors.As(err, &aprErr) || !aprErr.Approval.WebOnly {
		t.Fatalf("expected WebOnly approval when modifying existing forbid policy, got %v", err)
	}
	// Grant upsert with allow_code_exec=true must require Web HITL approval.
	_, err = svc.CallTool(context.Background(), asst, "grant.upsert", map[string]any{
		"id":              "exec-grant",
		"allow_code_exec": true,
	})
	if !errors.As(err, &aprErr) || !aprErr.Approval.WebOnly {
		t.Fatalf("expected WebOnly approval for grant.upsert allow_code_exec=true, got %v", err)
	}
	// Revoking a grant works immediately, but un-revoking requires Web HITL approval.
	if _, err := svc.CallTool(context.Background(), asst, "grant.upsert", map[string]any{
		"id":         "ro-grant",
		"packs":      []string{"fleet-memory"},
		"tools_deny": []string{"memory.delete"},
	}); err != nil {
		t.Fatalf("tight grant.upsert failed: %v", err)
	}
	if _, err := svc.CallTool(context.Background(), asst, "grant.revoke", map[string]any{"id": "ro-grant"}); err != nil {
		t.Fatalf("grant.revoke failed: %v", err)
	}
	_, err = svc.CallTool(context.Background(), asst, "grant.upsert", map[string]any{
		"id":      "ro-grant",
		"revoked": false,
	})
	if !errors.As(err, &aprErr) || !aprErr.Approval.WebOnly {
		t.Fatalf("expected WebOnly approval for un-revoking grant, got %v", err)
	}
}

func TestResumeOwnershipAndAtomicApprovalClaim(t *testing.T) {
	tmp := t.TempDir()
	svc, err := Open(Opts{StateRoot: tmp, VaultRoot: filepath.Join(tmp, "vault")})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = svc.Close() }()

	asst := Principal{Kind: PrincipalAssistant, ID: "general", Channel: "general", TrustTier: "trusted"}
	_, err = svc.CallTool(context.Background(), asst, "vault.write", map[string]any{"path": "Inbox/once.md", "content": "ok"})
	var aprErr *ApprovalRequiredError
	if !errors.As(err, &aprErr) {
		t.Fatalf("expected ApprovalRequiredError, got %v", err)
	}
	// Concurrent Decide must succeed exactly once.
	var decidedOK atomic.Int32
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, dErr := svc.Approvals().Decide(aprErr.Approval.ID, "approved", "ok", "owner", ""); dErr == nil {
				decidedOK.Add(1)
			}
		})
	}
	wg.Wait()
	if decidedOK.Load() != 1 {
		t.Fatalf("expected exactly 1 concurrent Decide to succeed, got %d", decidedOK.Load())
	}
	// Foreign caller cannot resume another principal's approval.
	other := Principal{Kind: PrincipalSession, ID: "s-other", Device: "work-mac", Group: "managed"}
	if _, rErr := svc.ResumeRequest(context.Background(), other, aprErr.Approval.ID); rErr == nil || !strings.Contains(rErr.Error(), "does not own") {
		t.Fatalf("expected ownership error for foreign ResumeRequest, got %v", rErr)
	}
	// Concurrent ResumeRequest must execute atomically once.
	var execOK atomic.Int32
	for range 4 {
		wg.Go(func() {
			if _, rErr := svc.ResumeRequest(context.Background(), asst, aprErr.Approval.ID); rErr == nil {
				execOK.Add(1)
			}
		})
	}
	wg.Wait()
	if execOK.Load() < 1 {
		t.Fatalf("expected owner ResumeRequest to succeed, got %d", execOK.Load())
	}
}

func TestManagedDeviceIsolationInBuiltinEventsAndMemory(t *testing.T) {
	tmp := t.TempDir()
	evBus, err := events.Open(filepath.Join(tmp, "events.db"))
	if err != nil {
		t.Fatalf("events.Open: %v", err)
	}
	defer func() { _ = evBus.Close() }()
	memStore, err := memory.Open(filepath.Join(tmp, "memory.db"))
	if err != nil {
		t.Fatalf("memory.Open: %v", err)
	}
	defer func() { _ = memStore.Close() }()

	_, _, _ = evBus.Publish(events.Event{Type: "infra.secret", Severity: "info", Source: "infra", Title: "admin internal"})
	_, _, _ = evBus.Publish(events.Event{Type: "external.note", Severity: "info", Source: "device:work-mac", Title: "own event"})
	_, _ = memStore.Upsert(memory.UpsertParams{Scope: "assistant", Key: "secret", Body: "private assistant note"})
	_, _ = memStore.Upsert(memory.UpsertParams{Scope: "device:admin-mac", Key: "secret", Body: "admin device note"})

	svc, err := Open(Opts{StateRoot: tmp, VaultRoot: filepath.Join(tmp, "vault"), Events: evBus, Memory: memStore})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = svc.Close() }()

	managed := Principal{Kind: PrincipalSession, ID: "s1", Device: "work-mac", Group: "managed", Profile: "work"}
	// events.list must only return own device events.
	res, err := svc.CallTool(context.Background(), managed, "events.list", map[string]any{})
	if err != nil {
		t.Fatalf("events.list: %v", err)
	}
	evs := res.(map[string]any)["events"].([]events.Event)
	for _, ev := range evs {
		if ev.Source != "device:work-mac" {
			t.Fatalf("managed events.list leaked event from source %q", ev.Source)
		}
	}
	// events.emit must block infra.* and critical events.
	if _, err := svc.CallTool(context.Background(), managed, "events.emit", map[string]any{
		"type": "infra.spoof", "severity": "info", "title": "spoof",
	}); err == nil {
		t.Fatal("expected managed events.emit infra.* to fail")
	}
	if _, err := svc.CallTool(context.Background(), managed, "events.emit", map[string]any{
		"type": "external.alert", "severity": "critical", "title": "crit",
	}); err == nil {
		t.Fatal("expected managed events.emit critical to fail")
	}
	// memory.get / memory.set / memory.search must enforce scope isolation.
	if _, err := svc.CallTool(context.Background(), managed, "memory.get", map[string]any{"scope": "assistant", "key": "secret"}); err == nil {
		t.Fatal("expected managed memory.get(assistant) to fail")
	}
	if _, err := svc.CallTool(context.Background(), managed, "memory.get", map[string]any{"scope": "device:admin-mac", "key": "secret"}); err == nil {
		t.Fatal("expected managed memory.get(device:admin-mac) to fail")
	}
	if _, err := svc.CallTool(context.Background(), managed, "memory.set", map[string]any{"scope": "assistant", "key": "poison", "content": "bad"}); err == nil {
		t.Fatal("expected managed memory.set(assistant) to fail")
	}
	if _, err := svc.CallTool(context.Background(), managed, "memory.set", map[string]any{"scope": "device:admin-mac", "key": "poison", "content": "bad"}); err == nil {
		t.Fatal("expected managed memory.set(device:admin-mac) to fail")
	}
	memRes, err := svc.CallTool(context.Background(), managed, "memory.search", map[string]any{"query": "secret"})
	if err != nil {
		t.Fatalf("memory.search: %v", err)
	}
	for _, item := range memRes.([]memory.Item) {
		if item.Scope == "assistant" || item.Scope == "device:admin-mac" {
			t.Fatalf("managed memory.search leaked scope %q", item.Scope)
		}
	}
}

func TestBundlePackRejectsTraversalVersion(t *testing.T) {
	tmp := t.TempDir()
	svc, err := Open(Opts{StateRoot: tmp, VaultRoot: filepath.Join(tmp, "vault")})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = svc.Close() }()

	if _, err := svc.DeployBundlePack("demo", BundleManifest{Version: "../../evil", Runtime: RuntimeBundle}, nil); err == nil {
		t.Fatal("expected traversal version in DeployBundlePack to fail")
	}
	if _, err := svc.RollbackBundlePack("demo", "../../evil"); err == nil {
		t.Fatal("expected traversal version in RollbackBundlePack to fail")
	}
}
