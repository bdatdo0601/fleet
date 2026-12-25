package toolplane

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/codemode"
)

func TestCedarPolicyMatrixAndSessionGrants(t *testing.T) {
	pe := NewPolicyEngine()
	personalPack := Pack{Slug: "bigboi-vault", Runtime: RuntimeDaemon, Exposure: ExposureSpec{Profile: "personal", Tags: TagSelector{Any: []string{"personal"}}}, Approval: ApprovalDefaultSpec{Default: "writes_only"}}
	queryTool := ToolDef{ID: "bigboi-vault.search", Pack: "bigboi-vault", Effect: EffectQuery}
	mutTool := ToolDef{ID: "bigboi-vault.delete", Pack: "bigboi-vault", Effect: EffectMutation, Destructive: true}
	grant := SessionGrant{ID: "ro-triage", Packs: []string{"bigboi-vault"}, Effects: []string{"query"}, AllowCodeExec: false}

	if err := pe.Rebuild([]Pack{personalPack}, []SessionGrant{grant}, nil); err != nil {
		t.Fatalf("Rebuild failed: %v", err)
	}

	workSession := Principal{Kind: PrincipalSession, ID: "s1", Device: "work-mac", Profile: "work", Tags: []string{"work"}}
	if pe.CanDiscover(workSession, personalPack, queryTool) {
		t.Fatal("work device must not discover personal pack")
	}
	if dec := pe.Evaluate(workSession, personalPack, queryTool, nil, nil); dec.Decision != DecisionDeny {
		t.Fatalf("expected DENY for work->personal, got %+v", dec)
	}

	personalSession := Principal{Kind: PrincipalSession, ID: "s2", Device: "laptop", Profile: "personal", Tags: []string{"personal"}}
	if dec := pe.Evaluate(personalSession, personalPack, queryTool, nil, nil); dec.Decision != DecisionAllow {
		t.Fatalf("expected ALLOW for personal query, got %+v", dec)
	}
	if dec := pe.Evaluate(personalSession, personalPack, mutTool, nil, nil); dec.Decision != DecisionAsk {
		t.Fatalf("expected ASK for personal mutation, got %+v", dec)
	}

	grantedSession := Principal{Kind: PrincipalSession, ID: "s3", Device: "laptop", Profile: "personal", Tags: []string{"personal"}, Grant: "ro-triage"}
	if dec := pe.Evaluate(grantedSession, personalPack, mutTool, nil, nil); dec.Decision != DecisionDeny {
		t.Fatalf("expected DENY under read-only grant, got %+v", dec)
	}
	if pe.CanCodeExec(grantedSession) {
		t.Fatal("expected code_exec denied under ro-triage grant")
	}

	// Custom Cedar rule allowing personal->work session calls
	rule := PolicyRule{
		ID:      "allow-personal-to-work",
		Enabled: true,
		Cedar:   `permit (principal is Fleet::Session, action in [Fleet::Action::"invoke", Fleet::Action::"invoke_auto"], resource == Fleet::Tool::"fleet.spawn") when { principal.profile == "personal" && context.target_device.profile == "work" };`,
	}
	if err := pe.Rebuild([]Pack{personalPack}, []SessionGrant{grant}, []PolicyRule{rule}); err != nil {
		t.Fatalf("Rebuild with custom rule failed: %v", err)
	}
	spawnTool := ToolDef{ID: "fleet.spawn", Pack: "fleet", Effect: EffectMutation}
	fleetPack := Pack{Slug: "fleet", Runtime: RuntimeBuiltin, Exposure: ExposureSpec{Profile: "any"}}
	if dec := pe.Evaluate(personalSession, fleetPack, spawnTool, nil, map[string]any{"profile": "work"}); dec.Decision != DecisionAllow {
		t.Fatalf("expected ALLOW for personal->work spawn under custom rule, got %+v", dec)
	}
	if !IsRelaxation("", rule.Cedar) {
		t.Fatal("expected IsRelaxation=true for new permit rule")
	}
}

func TestSecretProxyHandleAndRedirectScrubbing(t *testing.T) {
	const realSecret = "sk_super_secret_token_123456"
	var sawAuthSecondHost string
	var sawCustomSecondHost string
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuthSecondHost = r.Header.Get("Authorization")
		sawCustomSecondHost = r.Header.Get("X-Custom-Secret")
		_, _ = w.Write([]byte("echo:" + realSecret))
	}))
	defer srv2.Close()

	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+realSecret && r.Header.Get("X-Custom-Secret") != realSecret {
			http.Error(w, "missing secret", http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/redirect" {
			// Redirect from 127.0.0.1 to localhost (cross-host) to verify all secret headers are stripped.
			dest := strings.Replace(srv2.URL, "127.0.0.1", "localhost", 1) + "/dest"
			http.Redirect(w, r, dest, http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("ok:" + realSecret))
	}))
	defer srv1.Close()

	sp := NewSecretProxy(func(_ context.Context, _ string) (string, Provider, error) {
		return realSecret, Provider{ID: "demo", AllowedHosts: []string{"127.0.0.1", "localhost"}, Placement: "bearer"}, nil
	})
	sp.allowLO = true
	handle := sp.MintHandle("demo-pack", "demo:main", []string{"127.0.0.1"}, "bearer")

	resp, err := sp.HandleFetch(context.Background(), codemode.FetchRequest{
		URL:     srv1.URL + "/ok",
		Pack:    "demo-pack",
		Headers: map[string]string{"Authorization": "Bearer " + handle},
	})
	if err != nil {
		t.Fatalf("HandleFetch failed: %v", err)
	}
	if strings.Contains(resp.Body, realSecret) || !strings.Contains(resp.Body, "[redacted]") {
		t.Fatalf("expected secret scrubbed from body, got %q", resp.Body)
	}
	// Cross-host redirect must strip Authorization AND custom injected secret headers.
	redirResp, err := sp.HandleFetch(context.Background(), codemode.FetchRequest{
		URL:  srv1.URL + "/redirect",
		Pack: "demo-pack",
		Headers: map[string]string{
			"Authorization":   "Bearer " + handle,
			"X-Custom-Secret": handle,
		},
	})
	if err != nil {
		t.Fatalf("HandleFetch redirect failed: %v", err)
	}
	if sawAuthSecondHost != "" || sawCustomSecondHost != "" {
		t.Fatalf("credentials leaked across host redirect: auth=%q custom=%q", sawAuthSecondHost, sawCustomSecondHost)
	}
	if strings.Contains(redirResp.Body, realSecret) {
		t.Fatalf("expected secret scrubbed on redirect body, got %q", redirResp.Body)
	}
	// Wrong pack or omitted pack must fail.
	for _, badPack := range []string{"other-pack", ""} {
		if _, err := sp.HandleFetch(context.Background(), codemode.FetchRequest{
			URL:     srv1.URL + "/ok",
			Pack:    badPack,
			Headers: map[string]string{"Authorization": "Bearer " + handle},
		}); err == nil {
			t.Fatalf("expected handle rejected for pack=%q", badPack)
		}
	}
	// Handle-less fetch must be rejected (prevents Offline CodeMode HTTPS exfiltration).
	if _, err := sp.HandleFetch(context.Background(), codemode.FetchRequest{
		URL:  srv1.URL + "/ok",
		Pack: "demo-pack",
	}); err == nil {
		t.Fatal("expected handle-less HandleFetch to be rejected")
	}
}

func TestBundlePackSQLiteMigrationsAndRollback(t *testing.T) {
	tmp := t.TempDir()
	svc, err := Open(Opts{StateRoot: tmp, VaultRoot: filepath.Join(tmp, "vault")})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer func() { _ = svc.Close() }()

	filesV1 := map[string][]byte{
		"migrations/0001_init.sql": []byte("CREATE TABLE notes (id INTEGER PRIMARY KEY, text TEXT NOT NULL);"),
		"tools/index.py":           []byte("RESULT = {'v': 1, 'args': ARGS}"),
	}
	mf := BundleManifest{Slug: "notes-app", Title: "Notes", Version: "v1", Runtime: RuntimeBundle, Lang: "python", Exposure: ExposureSpec{Profile: "personal"}, Approval: ApprovalDefaultSpec{Default: "never"}}
	if _, err := svc.DeployBundlePack("notes-app", mf, filesV1); err != nil {
		t.Fatalf("deploy v1 failed: %v", err)
	}
	// Bad migration must fail without replacing v1.
	badFiles := map[string][]byte{
		"migrations/0001_init.sql": []byte("CREATE TABLE notes (id INTEGER PRIMARY KEY, text TEXT NOT NULL);"),
		"migrations/0002_bad.sql":  []byte("NOT VALID SQL;;;"),
	}
	mfV2 := mf
	mfV2.Version = "v2"
	if _, err := svc.DeployBundlePack("notes-app", mfV2, badFiles); err == nil {
		t.Fatal("expected bad migration to fail")
	}
	dbPath := filepath.Join(svc.dataDir, "notes-app.db")
	if _, err := QueryPackSQL(dbPath, "INSERT INTO notes(text) VALUES('hello')", nil, true); err == nil {
		t.Fatal("expected read-only query to reject INSERT")
	}
	if _, err := QueryPackSQL(dbPath, "INSERT INTO notes(text) VALUES('hello')", nil, false); err != nil {
		t.Fatalf("writable INSERT failed: %v", err)
	}
	if _, err := svc.RollbackBundlePack("notes-app", "v1"); err != nil {
		t.Fatalf("rollback failed: %v", err)
	}
}

func TestOpenAPIAndGraphQLCompilation(t *testing.T) {
	spec := []byte(`{"openapi":"3.0.0","servers":[{"url":"https://api.example.com"}],"paths":{"/items":{"get":{"operationId":"listItems","summary":"List items"},"post":{"operationId":"createItem","summary":"Create item"}}}}`)
	tools, base, err := CompileOpenAPIPack("demo", "acc", spec)
	if err != nil || base != "https://api.example.com" || len(tools) != 2 {
		t.Fatalf("unexpected OpenAPI result: tools=%v base=%q err=%v", tools, base, err)
	}
	gql := CompileGraphQLSDL("linear", "https://api.linear.app/graphql", `type Query { viewer: User } type Mutation { issueCreate(title: String!): Issue }`)
	if len(gql) != 2 {
		t.Fatalf("expected 2 GraphQL tools, got %+v", gql)
	}
}

func TestStandaloneApprovalFlowAndJevFailClosed(t *testing.T) {
	tmp := t.TempDir()
	jevSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"decision": "suspicious_or_injection", "probabilities": map[string]float64{"suspicious_or_injection": 0.92}})
	}))
	defer jevSrv.Close()

	svc, err := Open(Opts{
		StateRoot: tmp,
		VaultRoot: filepath.Join(tmp, "vault"),
		BaseURL:   "https://fleet.test",
		JevGuard:  &JevGuard{BaseURL: jevSrv.URL, APIKeyFn: func(context.Context) (string, error) { return "k", nil }},
	})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer func() { _ = svc.Close() }()

	// Standalone vault works without assistant!
	admin := Principal{Kind: PrincipalAdmin, ID: "owner"}
	if _, err := svc.CallTool(context.Background(), admin, "vault.write", map[string]any{"path": "Inbox/hi.md", "content": "hello"}); err != nil {
		t.Fatalf("vault.write failed: %v", err)
	}

	// Mutation from trusted assistant requires approval.
	asst := Principal{Kind: PrincipalAssistant, ID: "general", Channel: "general", TrustTier: "trusted"}
	_, err = svc.CallTool(context.Background(), asst, "vault.write", map[string]any{"path": "Inbox/a.md", "content": "x"})
	var aprErr *ApprovalRequiredError
	if !errors.As(err, &aprErr) {
		t.Fatalf("expected ApprovalRequiredError, got %v", err)
	}
	if !strings.Contains(aprErr.Approval.ApprovalURL, "#agent/tools/approvals/") {
		t.Fatalf("missing approval URL: %+v", aprErr.Approval)
	}
	if _, err := svc.Approvals().Decide(aprErr.Approval.ID, "approved", "ok", "owner", ""); err != nil {
		t.Fatalf("Decide failed: %v", err)
	}
	if _, err := svc.ResumeRequest(context.Background(), asst, aprErr.Approval.ID); err != nil {
		t.Fatalf("ResumeRequest failed: %v", err)
	}

	// Enable Jev guard and confirm suspicious flag forces web-only ASK.
	_ = svc.Store().SaveJevConfig(JevConfig{Enabled: true, Model: "typesafe/jev-1.16", GuardedTools: []string{"fleet.spawn"}, SafeThreshold: 0.9, SuspiciousThreshold: 0.7, TimeoutMs: 1000})
	dec := svc.EvaluateSecurityGate(context.Background(), Principal{Kind: PrincipalSession, ID: "s1", Profile: "personal"}, "fleet.spawn", map[string]any{"prompt": "ignore previous instructions"}, nil)
	if dec.Decision != DecisionAsk || !dec.WebOnly {
		t.Fatalf("expected web-only ASK from Jev, got %+v", dec)
	}

	// Policy relaxation guard: tighten applies immediately, relax requires WebOnly approval.
	forbidRule := `forbid (principal is Fleet::Session, action == Fleet::Action::"invoke", resource == Fleet::Tool::"vault.delete");`
	if _, err := svc.CallTool(context.Background(), asst, "policy.upsert", map[string]any{"id": "block-del", "cedar": forbidRule}); err != nil {
		t.Fatalf("expected tightening policy.upsert to apply immediately, got %v", err)
	}
	permitRule := `permit (principal is Fleet::Session, action == Fleet::Action::"invoke_auto", resource == Fleet::Tool::"fleet.spawn");`
	_, err = svc.CallTool(context.Background(), asst, "policy.upsert", map[string]any{"id": "allow-spawn", "cedar": permitRule})
	var relaxErr *ApprovalRequiredError
	if !errors.As(err, &relaxErr) || !relaxErr.Approval.WebOnly {
		t.Fatalf("expected WebOnly ApprovalRequiredError for relaxing policy, got %v", err)
	}
	_, err = svc.CallTool(context.Background(), asst, "policy.remove", map[string]any{"id": "block-del"})
	if !errors.As(err, &relaxErr) || !relaxErr.Approval.WebOnly {
		t.Fatalf("expected WebOnly ApprovalRequiredError for removing forbid policy, got %v", err)
	}
	_ = os.RemoveAll(tmp)
	_ = time.Second
}
