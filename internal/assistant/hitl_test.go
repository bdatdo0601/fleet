package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestHITLConfigValidationAndDomainMapping(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"vault_write":      "vault",
		"vault_delete":     "vault",
		"sandbox_exec":     "sandbox",
		"sandbox_internet": "sandbox",
		"sandbox_packages": "sandbox",
		"custom_tool_exec": "sandbox",
		"agent_spawn":      "agents",
		"agent_kill":       "agents",
		"agent_permission": "agents",
		"external":         "external_mcp",
		"external_write":   "external_mcp",
		"mcp_elicitation":  "external_mcp",
		"personal_mcp":     "external_mcp",
		"credential_http":  "external_mcp",
		"assistant_config": "config_tools",
		"mcp_config":       "config_tools",
		"credential_write": "config_tools",
		"custom_tool":      "config_tools",
		"skill_install":    "config_tools",
		"skill_remove":     "config_tools",
		"host_exec":        "host",
		"host_write":       "host",
		"lighthouse_spawn": "host",
		"hitl_policy":      "",
		"model":            "",
	}
	for risk, want := range cases {
		if got := hitlDomainForRisk(risk); got != want {
			t.Fatalf("hitlDomainForRisk(%q) = %q, want %q", risk, got, want)
		}
	}

	okCfg := HITLPolicyConfig{
		DefaultGrantDuration: "ttl_2h",
		DefaultPolicy: HITLDomainPolicy{
			Domains: map[string]string{"VAULT": "AUTO"},
			Risks:   map[string]string{"host_write": "ask"},
		},
		ChannelPolicies: map[string]HITLDomainPolicy{
			"General": {Domains: map[string]string{"agents": "deny"}},
		},
	}
	if err := ValidateHITLPolicyConfig(okCfg); err != nil {
		t.Fatalf("expected valid HITL config, got %v", err)
	}
	if err := ValidateHITLPolicyConfig(HITLPolicyConfig{DefaultGrantDuration: "100h"}); err == nil {
		t.Fatal("expected invalid default_grant_duration error")
	}
	if err := ValidateHITLPolicyConfig(HITLPolicyConfig{
		DefaultPolicy: HITLDomainPolicy{Domains: map[string]string{"unknown": "auto"}},
	}); err == nil {
		t.Fatal("expected invalid domain error")
	}
	if err := ValidateHITLPolicyConfig(HITLPolicyConfig{
		DefaultPolicy: HITLDomainPolicy{Domains: map[string]string{"vault": "yolo"}},
	}); err == nil {
		t.Fatal("expected invalid mode error")
	}
}

func TestEvaluateHITLPrecendenceAndFullGrantLifecycle(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	rwDir := filepath.Join(tmp, "rw")
	if err := os.MkdirAll(rwDir, 0o755); err != nil {
		t.Fatal(err)
	}
	deps := &fakeDeps{
		lhWorker: LighthouseWorkerStatus{WorkerOnline: true, Device: "mac-mini"},
	}
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	eng.SetHostExecRunner(&mockHostExecRunner{
		fn: func(_ HostExecRequest) (HostExecResult, error) {
			return HostExecResult{ExitCode: 0, Stdout: "ok\n", Sandboxed: true}, nil
		},
	})

	nowVal := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	eng.SetNowFunc(func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return nowVal
	})
	advance := func(d time.Duration) {
		nowMu.Lock()
		nowVal = nowVal.Add(d)
		nowMu.Unlock()
	}

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.AutoApprove = true
	cfg.HostAccess = HostAccessConfig{
		Enabled:   true,
		AllowExec: true,
		Paths:     []HostPathMount{{Name: "rw", Path: rwDir, Mode: HostPathModeReadWrite}},
	}
	cfg.HITL = HITLPolicyConfig{
		DefaultGrantDuration: AuthGrantModeTTL30m,
		DefaultPolicy: HITLDomainPolicy{
			Domains: map[string]string{
				"vault": "ask", // overrides AutoApprove=true
			},
			Risks: map[string]string{
				"agent_kill": "deny",
			},
		},
		ChannelPolicies: map[string]HITLDomainPolicy{
			"ops": {Domains: map[string]string{"agents": "auto"}},
		},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.UpsertChannel(t.Context(), "ops", "#ops", "", ""); err != nil {
		t.Fatal(err)
	}

	topA, err := eng.Store().CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic A", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}
	topB, err := eng.Store().CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Topic B", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}

	ctxTopA := &toolExecContext{ChannelID: "general", TopicID: topA.ID, Source: "chat", BypassHITL: true, Config: eng.Config()}
	ctxTopB := &toolExecContext{ChannelID: "general", TopicID: topB.ID, Source: "chat", BypassHITL: true, Config: eng.Config()}
	ctxOps := &toolExecContext{ChannelID: "ops", Source: "chat", BypassHITL: false, Config: eng.Config()}
	ctxBg := &toolExecContext{ChannelID: "general", TopicID: topA.ID, Source: "event", BypassHITL: true, Config: eng.Config()}

	// 1. Explicit ask overrides global AutoApprove=true.
	if dec := eng.EvaluateHITL(eng.Config(), ctxTopA, "vault_write", "vault_write"); dec.Action != hitlActionAsk || dec.Reason != "policy_ask" || dec.EffectClass != HITLClassInternalWrite {
		t.Fatalf("expected explicit ask to override AutoApprove, got %+v", dec)
	}
	// 2. Explicit deny blocks even when BypassHITL=true.
	if dec := eng.EvaluateHITL(eng.Config(), ctxTopA, "agent_kill", "fleet_kill_agent"); dec.Action != hitlActionDeny {
		t.Fatalf("expected explicit deny to block, got %+v", dec)
	}
	// 3. Explicit auto on #ops works even when BypassHITL=false.
	if dec := eng.EvaluateHITL(eng.Config(), ctxOps, "agent_spawn", "fleet_spawn_agent"); dec.Action != hitlActionAllow || dec.Reason != "policy_auto" || dec.EffectClass != HITLClassInternalWrite {
		t.Fatalf("expected explicit channel auto policy to allow, got %+v", dec)
	}
	// 4. hitl_policy is never bypassed even on approval replay? Only Source=="approval" replays.
	if dec := eng.EvaluateHITL(eng.Config(), ctxTopA, "hitl_policy", "assistant_hitl_policy"); dec.Action != hitlActionAsk {
		t.Fatalf("expected hitl_policy always to require confirmation, got %+v", dec)
	}

	// 5. Grant domain-scoped Authorization for topic topA via DecideApprovalWithScope("topic") on vault_write.
	aprVault, err := eng.Store().CreateApproval(Approval{
		ChannelID: "general",
		TopicID:   topA.ID,
		ToolName:  "vault_write",
		ArgsJSON:  `{"path":"Notes/test.md"}`,
		Summary:   "Write protected note",
		RiskLevel: "vault_write",
		Domain:    "vault",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.DecideApprovalWithScope(aprVault.ID, true, AuthGrantModeTopic, ""); err != nil {
		t.Fatal(err)
	}
	if g := eng.ActiveAuthGrantForDomain("general", topA.ID, "vault"); g == nil || g.Mode != AuthGrantModeTopic || g.Scope != AuthGrantScopeDomain || g.Domain != "vault" {
		t.Fatalf("expected topic domain=vault grant on topA, got %+v", g)
	}

	// Domain grant covers vault_write in topA, does NOT elevate host_exec/host_write/lighthouse_spawn,
	// and host_exec stays once-only HITL (direct-chat only).
	if dec := eng.EvaluateHITL(eng.Config(), ctxTopA, "vault_write", "vault_write"); dec.Action != hitlActionAllow || dec.Reason != "grant" {
		t.Fatalf("expected vault grant to cover vault_write in topA, got %+v", dec)
	}
	for _, tc := range []struct{ risk, tool, wantReason string }{
		{"host_exec", "host_exec", "once_only_host"},
		{"host_acl_grant", "host_request_path_access", "once_only_host"},
		{"host_write", "host_write_file", "once_only_host"},
		{"lighthouse_spawn", "fleet_spawn_agent", "once_only_host"},
	} {
		if dec := eng.EvaluateHITL(eng.Config(), ctxTopA, tc.risk, tc.tool); dec.Action != hitlActionAsk || dec.Reason != tc.wantReason {
			t.Fatalf("expected %s/%s NOT covered by vault grant (want ask/%s), got %+v", tc.tool, tc.risk, tc.wantReason, dec)
		}
	}
	// Granting domain="host" is forbidden (host actions are once-only / non-grantable).
	if _, err := eng.GrantAuth("general", topA.ID, "host", AuthGrantModeTopic, "forbidden host grant", "", "user"); err == nil {
		t.Fatalf("expected domain=host grant to be rejected")
	}

	// Explicit deny STILL overrides domain grant!
	if dec := eng.EvaluateHITL(eng.Config(), ctxTopA, "agent_kill", "fleet_kill_agent"); dec.Action != hitlActionDeny {
		t.Fatalf("expected explicit deny to override grant, got %+v", dec)
	}
	// Topic B does NOT inherit Topic A's grant.
	if dec := eng.EvaluateHITL(eng.Config(), ctxTopB, "vault_write", "vault_write"); dec.Action != hitlActionAsk {
		t.Fatalf("expected topB not to inherit topA grant, got %+v", dec)
	}
	// Untrusted event turns always gate code_exec via HITL; trusted background turns still allow code_exec in user space.
	if dec := eng.EvaluateHITL(eng.Config(), ctxBg, "sandbox_exec", "code_exec"); dec.Action != hitlActionAsk || dec.Reason != "untrusted_external_effect" || dec.EffectClass != HITLClassExternalEffect {
		t.Fatalf("expected untrusted background code_exec to ask/untrusted_external_effect, got %+v", dec)
	}
	ctxTrustedBg := &toolExecContext{ChannelID: "general", TopicID: topA.ID, Source: "timer", UntrustedEvent: false, UntrustedEventSet: true, BypassHITL: true, Config: eng.Config()}
	if dec := eng.EvaluateHITL(eng.Config(), ctxTrustedBg, "sandbox_exec", "code_exec"); dec.Action != hitlActionAllow {
		t.Fatalf("expected trusted background sandbox_exec allowed in user space, got %+v", dec)
	}
	if dec := eng.EvaluateHITL(eng.Config(), ctxBg, "vault_write", "vault_write"); dec.Action != hitlActionAsk {
		t.Fatalf("expected background turn not to use vault grant, got %+v", dec)
	}

	// Closing topA revokes the topic-scoped grant.
	done := TopicStatusDone
	if _, err := eng.UpdateChannelTopic(t.Context(), topA.ID, TopicPatch{Status: &done}); err != nil {
		t.Fatal(err)
	}
	if g := eng.ActiveAuthGrantForDomain("general", topA.ID, "vault"); g != nil {
		t.Fatalf("expected topic grant revoked on close, got %+v", g)
	}

	// 6. Channel-wide session + TTL expiry check.
	if _, err := eng.GrantAuth("general", topB.ID, "vault", AuthGrantModeTTL15m, "short deploy window", "", "user"); err != nil {
		t.Fatal(err)
	}
	if g := eng.ActiveAuthGrantForDomain("general", topB.ID, "vault"); g == nil || g.Mode != AuthGrantModeTTL15m {
		t.Fatalf("expected ttl_15m grant active, got %+v", g)
	}
	advance(16 * time.Minute)
	if g := eng.ActiveAuthGrantForDomain("general", topB.ID, "vault"); g != nil {
		t.Fatalf("expected ttl_15m grant expired after 16m, got %+v", g)
	}

	if _, err := eng.GrantAuth("general", topB.ID, "vault", AuthGrantModeSession, "session work", "", "user"); err != nil {
		t.Fatal(err)
	}
	if g := eng.ActiveAuthGrantForDomain("general", topA.ID, "vault"); g == nil || g.Mode != AuthGrantModeSession {
		t.Fatalf("expected session grant to apply channel-wide, got %+v", g)
	}
	if _, err := eng.ResetChannel("general", false); err != nil {
		t.Fatal(err)
	}
	if g := eng.ActiveAuthGrantForDomain("general", topB.ID, "vault"); g != nil {
		t.Fatalf("expected session grant cleared on channel reset, got %+v", g)
	}
}

func TestAssistantHITLPolicySelfConfigAndDiscordButtons(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	// Seed default vault=auto so we can test immediate tightening vs paused relaxation.
	cfg := DefaultConfig()
	cfg.AutoApprove = true
	cfg.HITL = HITLPolicyConfig{
		DefaultGrantDuration: AuthGrantModeTTL30m,
		DefaultPolicy:        HITLDomainPolicy{Domains: map[string]string{"vault": "auto"}},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	chatCtx := &toolExecContext{ChannelID: "general", Source: "chat", BypassHITL: true, Config: eng.Config()}
	bgCtx := &toolExecContext{ChannelID: "general", Source: "timer", BypassHITL: true, Config: eng.Config()}

	// 1. assistant_config_update cannot directly mutate hitl.
	_, cfgUpdErr := eng.execAssistantConfigUpdateTool(t.Context(), map[string]any{"hitl": map[string]any{}}, `{"hitl":{}}`, chatCtx)
	var astErr *AssistantError
	if !errors.As(cfgUpdErr, &astErr) || astErr.Status != http.StatusForbidden {
		t.Fatalf("expected 403 blocking hitl via assistant_config_update, got %v", cfgUpdErr)
	}

	// 2. Background turn can inspect (get) but cannot write via assistant_hitl_policy.
	if _, err := eng.dispatchTool(t.Context(), "assistant_hitl_policy", map[string]any{"action": "get"}, "{}", bgCtx); err != nil {
		t.Fatalf("expected assistant_hitl_policy get to succeed, got %v", err)
	}
	_, bgWriteErr := eng.dispatchTool(t.Context(), "assistant_hitl_policy", map[string]any{
		"action":     "set_policy",
		"channel_id": "general",
		"domains":    map[string]any{"vault": "ask"},
	}, `{}`, bgCtx)
	if !errors.As(bgWriteErr, &astErr) || astErr.Status != http.StatusForbidden {
		t.Fatalf("expected 403 for background assistant_hitl_policy write, got %v", bgWriteErr)
	}

	// 3. Direct chat tightening (auto -> ask) applies IMMEDIATELY without confirmation pause.
	resTight, err := eng.dispatchTool(t.Context(), "assistant_hitl_policy", map[string]any{
		"action":     "set_policy",
		"channel_id": "general",
		"domains":    map[string]any{"vault": "ask"},
		"notes":      "ask on vault writes in general",
	}, `{}`, chatCtx)
	if err != nil {
		t.Fatalf("expected tightening to apply immediately, got %v", err)
	}
	resTightJSON, _ := json.Marshal(resTight)
	if !strings.Contains(string(resTightJSON), `"saved"`) {
		t.Fatalf("expected saved status on tightening, got %s", resTightJSON)
	}
	if rule := effectiveHITLRule(eng.Config().HITL, "general", "vault_write"); rule != "ask" {
		t.Fatalf("expected general vault rule=ask, got %q", rule)
	}

	// 4. Direct chat relaxation (ask -> auto) ALWAYS pauses for hitl_policy confirmation even with AutoApprove=true!
	relaxArgs := `{"action":"set_policy","channel_id":"general","domains":{"vault":"auto"}}`
	_, relaxErr := eng.dispatchTool(t.Context(), "assistant_hitl_policy", map[string]any{
		"action":     "set_policy",
		"channel_id": "general",
		"domains":    map[string]any{"vault": "auto"},
	}, relaxArgs, chatCtx)
	aprRelax, isApr := errors.AsType[*approvalRequiredError](relaxErr)
	if !isApr || aprRelax.RiskLevel != "hitl_policy" {
		t.Fatalf("expected hitl_policy confirmation for relaxation, got %v", relaxErr)
	}
	if eng.canAutoApprovePendingChallengeInScope(eng.Config(), aprRelax, true, "chat", "general", "", false, false) {
		t.Fatal("hitl_policy challenge must NEVER be auto-approved")
	}

	// Replay with ApprovedReplay=true saves it.
	aprCtx := &toolExecContext{ChannelID: "general", Source: "chat", BypassHITL: true, ApprovedReplay: true, Config: eng.Config()}
	if _, err := eng.dispatchTool(t.Context(), "assistant_hitl_policy", map[string]any{
		"action":     "set_policy",
		"channel_id": "general",
		"domains":    map[string]any{"vault": "auto"},
	}, relaxArgs, aprCtx); err != nil {
		t.Fatalf("expected approval replay of policy relaxation to succeed, got %v", err)
	}
	if rule := effectiveHITLRule(eng.Config().HITL, "general", "vault_write"); rule != "auto" {
		t.Fatalf("expected general vault rule=auto after confirm, got %q", rule)
	}

	// 5. request_grant requires hitl_policy confirmation, executes on approval replay, and revoke_grant applies immediately.
	_, grantReqErr := eng.dispatchTool(t.Context(), "assistant_hitl_policy", map[string]any{
		"action":  "request_grant",
		"domain":  "vault",
		"mode":    "ttl_2h",
		"purpose": "multi-repo migration",
	}, `{}`, chatCtx)
	aprGrant, isApr := errors.AsType[*approvalRequiredError](grantReqErr)
	if !isApr || aprGrant.RiskLevel != "hitl_policy" {
		t.Fatalf("expected hitl_policy confirmation for request_grant, got %v", grantReqErr)
	}
	var grantReplayArgs map[string]any
	if err := json.Unmarshal([]byte(aprGrant.ArgsJSON), &grantReplayArgs); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.dispatchTool(t.Context(), "assistant_hitl_policy", grantReplayArgs, aprGrant.ArgsJSON, aprCtx); err != nil {
		t.Fatalf("expected confirmed request_grant to succeed, got %v", err)
	}
	if g := eng.ActiveAuthGrantForDomain("general", "", "vault"); g == nil || g.Mode != AuthGrantModeTTL2h || g.Purpose != "multi-repo migration" {
		t.Fatalf("expected ttl_2h grant activated, got %+v", g)
	}
	if _, err := eng.dispatchTool(t.Context(), "assistant_hitl_policy", map[string]any{"action": "revoke_grant", "domain": "vault"}, `{}`, chatCtx); err != nil {
		t.Fatalf("expected immediate revoke_grant to succeed, got %v", err)
	}
	if g := eng.ActiveAuthGrantForDomain("general", "", "vault"); g != nil {
		t.Fatalf("expected grant revoked, got %+v", g)
	}

	// 6. Verify Discord button payloads for standard approvals vs hitl_policy confirmations.
	stdPayload, _ := json.Marshal(buildApprovalDiscordPayload(Approval{
		ID:        "apr-1",
		ChannelID: "general",
		TopicID:   "top-1",
		ToolName:  "vault_write",
		RiskLevel: "vault_write",
		Summary:   "Write README",
	}, "https://fleet.test/#chat/general"))
	for _, want := range []string{"Allow vault (30m)", "Allow vault (topic)", "Deny"} {
		if !strings.Contains(string(stdPayload), want) {
			t.Fatalf("expected standard Discord approval payload to contain %q, got %s", want, stdPayload)
		}
	}
	polPayload, _ := json.Marshal(buildApprovalDiscordPayload(Approval{
		ID:        "apr-2",
		ChannelID: "general",
		ToolName:  "assistant_hitl_policy",
		RiskLevel: "hitl_policy",
		Summary:   "Confirm Full Auth",
	}, ""))
	if !strings.Contains(string(polPayload), `"Confirm"`) || strings.Contains(string(polPayload), "Allow 30m") {
		t.Fatalf("expected hitl_policy Discord payload to have Confirm/Deny without grant buttons, got %s", polPayload)
	}
}

func TestTrustedEventAutoApproveAndGuardrails(t *testing.T) {
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.AutoApprove = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	ch := Channel{ID: "general"}

	// 1. Trusted event and event_batch turns allow external_mcp under AutoApprove=true.
	for _, src := range []string{"event", "event_batch"} {
		trustedCtx := &toolExecContext{
			ChannelID:         "general",
			Source:            src,
			TriggerSource:     src,
			UntrustedEvent:    false,
			UntrustedEventSet: true,
			Config:            eng.Config(),
		}
		for _, tc := range []struct{ risk, tool, args string }{
			{"external", "mcp__github__get_pull_request", `{"owner":"o","repo":"r","pull_number":1}`},
			{"credential_http", "http_request_with_credential", `{"method":"GET","url":"https://api.github.com"}`},
			{"mcp_elicitation", MCPElicitationApprovalTool, `{"server_name":"gmail","full_tool_name":"mcp__gmail__search","options":[{"value":"ALLOW_ONCE","label":"Allow once"}]}`},
		} {
			dec := eng.EvaluateHITL(eng.Config(), trustedCtx, tc.risk, tc.tool)
			if dec.Action != hitlActionAllow || dec.Reason != "auto_approve" {
				t.Fatalf("source=%s risk=%s: expected allow/auto_approve, got %+v", src, tc.risk, dec)
			}
			if !eng.canAutoApprovePendingChallengeInScope(eng.Config(), &approvalRequiredError{
				ToolName:  tc.tool,
				RiskLevel: tc.risk,
				ArgsJSON:  tc.args,
			}, false, src, "general", "", false, true) {
				t.Fatalf("source=%s risk=%s: expected canAutoApprovePendingChallengeInScope=true", src, tc.risk)
			}
		}

		route := eng.resolveTurnRoute(t.Context(), eng.Config(), ch, src, "check PR", "", nil, nil, turnOptions{
			TriggerSource:     src,
			UntrustedEvent:    false,
			UntrustedEventSet: true,
		})
		if !route.BypassHITL {
			t.Fatalf("source=%s: expected trusted resolveTurnRoute BypassHITL=true", src)
		}

		// Once-only host tools remain denied on non-direct-chat turns even when trusted + AutoApprove=true.
		for _, hostRisk := range []string{"host_exec", "host_write", "host_acl_grant", "lighthouse_spawn"} {
			dec := eng.EvaluateHITL(eng.Config(), trustedCtx, hostRisk, hostRisk)
			if dec.Action != hitlActionDeny || dec.Reason != "direct_chat_only" {
				t.Fatalf("source=%s hostRisk=%s: expected deny/direct_chat_only, got %+v", src, hostRisk, dec)
			}
		}
	}

	// 2. Trusted event with AutoApprove=false ignores /yolo in prompt text.
	cfgOff := eng.Config()
	cfgOff.AutoApprove = false
	offRoute := eng.resolveTurnRoute(t.Context(), cfgOff, ch, "event", "/yolo check PR", "", nil, nil, turnOptions{
		TriggerSource:     "event",
		UntrustedEvent:    false,
		UntrustedEventSet: true,
	})
	if offRoute.BypassHITL {
		t.Fatal("expected trusted event turn with AutoApprove=false to ignore /yolo")
	}

	// 3. Explicit ask/deny policy on external_mcp / mcp_elicitation overrides AutoApprove=true on trusted events.
	cfgAsk := eng.Config()
	cfgAsk.HITL.DefaultPolicy.Risks = map[string]string{
		"external":        "ask",
		"mcp_elicitation": "deny",
	}
	trustedAskCtx := &toolExecContext{
		ChannelID:         "general",
		Source:            "event",
		TriggerSource:     "event",
		BypassHITL:        true,
		UntrustedEvent:    false,
		UntrustedEventSet: true,
		Config:            cfgAsk,
	}
	if dec := eng.EvaluateHITL(cfgAsk, trustedAskCtx, "external", "mcp__github__get_pull_request"); dec.Action != hitlActionAsk || dec.Reason != "policy_ask" || dec.EffectClass != HITLClassExternalEffect {
		t.Fatalf("expected explicit ask policy to override AutoApprove on trusted event, got %+v", dec)
	}
	if dec := eng.EvaluateHITL(cfgAsk, trustedAskCtx, "mcp_elicitation", MCPElicitationApprovalTool); dec.Action != hitlActionDeny || dec.Reason != "denied_by_policy" {
		t.Fatalf("expected explicit deny policy on mcp_elicitation to override BypassHITL, got %+v", dec)
	}

	// 4. Untrusted event/event_batch (explicit or missing metadata) and event_digest remain gated.
	for _, tc := range []struct {
		name              string
		source            string
		untrustedEvent    bool
		untrustedEventSet bool
	}{
		{"event_untrusted", "event", true, true},
		{"event_unset", "event", false, false},
		{"batch_untrusted", "event_batch", true, true},
		{"batch_unset", "event_batch", false, false},
		{"digest_always_untrusted", "event_digest", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := &toolExecContext{
				ChannelID:         "general",
				Source:            tc.source,
				TriggerSource:     tc.source,
				BypassHITL:        true,
				UntrustedEvent:    tc.untrustedEvent,
				UntrustedEventSet: tc.untrustedEventSet,
				Config:            eng.Config(),
			}
			if dec := eng.EvaluateHITL(eng.Config(), ctx, "external", "mcp__github__get_pull_request"); dec.Action != hitlActionAsk || dec.Reason != "untrusted_external_effect" || dec.EffectClass != HITLClassExternalEffect {
				t.Fatalf("expected ask/untrusted_external_effect, got %+v", dec)
			}
			if eng.canAutoApprovePendingChallengeInScope(eng.Config(), &approvalRequiredError{
				ToolName:  "mcp__github__get_pull_request",
				RiskLevel: "external",
				ArgsJSON:  `{}`,
			}, true, tc.source, "general", "", tc.untrustedEvent, tc.untrustedEventSet) {
				t.Fatal("expected canAutoApprovePendingChallengeInScope=false")
			}
			route := eng.resolveTurnRoute(t.Context(), eng.Config(), ch, tc.source, "check", "", nil, nil, turnOptions{
				TriggerSource:     tc.source,
				AutoApprove:       true,
				UntrustedEvent:    tc.untrustedEvent,
				UntrustedEventSet: tc.untrustedEventSet,
			})
			if route.BypassHITL {
				t.Fatal("expected resolveTurnRoute BypassHITL=false")
			}
		})
	}

	// 5. Targeted HITL: offline sandbox_exec (read_only) is autonomous even on untrusted turns,
	// while external/code_exec effects ask with untrusted_external_effect.
	untrustedSandboxCtx := &toolExecContext{
		ChannelID:         "general",
		Source:            "event",
		TriggerSource:     "event",
		BypassHITL:        true,
		UntrustedEvent:    true,
		UntrustedEventSet: true,
		Config:            eng.Config(),
	}
	if dec := eng.EvaluateHITL(eng.Config(), untrustedSandboxCtx, "sandbox_exec", "sandbox_exec"); dec.Action != hitlActionAllow || dec.Reason != "read_only_sandbox" || dec.EffectClass != HITLClassReadOnly {
		t.Fatalf("expected read_only_sandbox autonomous allow on sandbox_exec even with UntrustedEvent, got %+v", dec)
	}
	if dec := eng.EvaluateHITL(eng.Config(), untrustedSandboxCtx, "external", "code_exec"); dec.Action != hitlActionAsk || dec.Reason != "untrusted_external_effect" || dec.EffectClass != HITLClassExternalEffect {
		t.Fatalf("expected untrusted_external_effect HITL gate on external/code_exec even with BypassHITL=true, got %+v", dec)
	}
}

func TestUntrustedEventsPropagateToApprovalAndTrustResume(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	// 1. Mixed trusted/untrusted proactive batch records only untrusted event refs.
	now := time.Now().UTC()
	batch := []events.Event{
		{ID: 1, Type: "usage.alert", Source: "fleet", Actor: "system", Title: "quota ok"},
		{ID: 2, Type: "slack.message", Source: "plugin:slacker", Actor: "U_EXT", Title: "ping"},
	}
	if _, err := eng.recordOpenDigest(t.Context(), "general", "mixed-batch", "", "", "test", batch, "error"); err != nil {
		t.Fatal(err)
	}
	eng.RunTriageSweep(t.Context(), now, TriageSweepOptions{Mode: "sweep", Force: true})
	inboxBatch, err := eng.store.ListInbox("", 10)
	if err != nil || len(inboxBatch) == 0 {
		t.Fatalf("expected batch inbox item, got %+v err=%v", inboxBatch, err)
	}
	var batchPayload map[string]any
	if err := json.Unmarshal([]byte(inboxBatch[0].PayloadJSON), &batchPayload); err != nil {
		t.Fatal(err)
	}
	batchRefs := extractUntrustedEventRefsFromPayload(batchPayload)
	if len(batchRefs) != 1 || batchRefs[0].Source != "plugin:slacker" || batchRefs[0].Type != "slack.message" || batchRefs[0].Actor != "U_EXT" {
		t.Fatalf("expected only untrusted slack ref in batch payload, got %+v (payload=%s)", batchRefs, inboxBatch[0].PayloadJSON)
	}
	_ = eng.store.FinishInbox(inboxBatch[0].ID, "done", "")

	// 2. Coalesced untrusted wakeups merge untrusted_events refs.
	top, err := eng.store.CreateTopic(Topic{ChannelID: "general", Title: "Coalesce topic"})
	if err != nil {
		t.Fatal(err)
	}
	_, _, _ = eng.enqueueEventTurnWithProvenance(
		t.Context(),
		events.Event{ID: 11, Source: "github:webhook", Type: "github.pr_comment", Actor: "octocat", Title: "c1"},
		"general", top.ID, false, []UntrustedEventRef{{Source: "github:webhook", Type: "github.pr_comment", Actor: "octocat"}}, "test", ActorTypeSystem,
	)
	_, _, _ = eng.enqueueEventTurnWithProvenance(
		t.Context(),
		events.Event{ID: 12, Source: "plugin:slacker", Type: "slack.message", Actor: "U2", Title: "c2"},
		"general", top.ID, false, []UntrustedEventRef{{Source: "plugin:slacker", Type: "slack.message", Actor: "U2"}}, "test", ActorTypeSystem,
	)
	chosen, err := eng.store.ClaimNextInbox()
	if err != nil || chosen == nil {
		t.Fatalf("expected coalesced inbox wakeup, got %+v err=%v", chosen, err)
	}
	var coalPayload map[string]any
	if err := json.Unmarshal([]byte(chosen.PayloadJSON), &coalPayload); err != nil {
		t.Fatal(err)
	}
	coalRefs := extractUntrustedEventRefsFromPayload(coalPayload)
	if len(coalRefs) != 2 {
		t.Fatalf("expected 2 merged untrusted_events refs, got %+v", coalRefs)
	}
	_ = eng.store.FinishInbox(chosen.ID, "done", "")

	// 3. conversation.reconcile_ambiguous preserves underlying event ref in ambigEv.Payload.
	eng.emitConversationReconcileAmbiguityEvent(
		t.Context(),
		top,
		TopicBinding{Provider: "slack", ChannelID: "C123", ThreadTS: "1.1"},
		events.Event{ID: 13, Source: "plugin:slacker", Type: "slack.message", Actor: "U_AMBIG", Title: "ambig"},
		conversationReadSnapshot{},
		"ambiguous",
		0.5,
		0.5,
	)
	_, _, _ = eng.enqueueEventTurnWithProvenance(t.Context(), events.Event{
		ID:      14,
		Source:  "conversation_reconcile",
		Type:    "conversation.reconcile_ambiguous",
		Actor:   "U_AMBIG",
		Payload: map[string]any{"untrusted_event": true, "untrusted_events": []UntrustedEventRef{{Source: "plugin:slacker", Type: "slack.message", Actor: "U_AMBIG"}}},
	}, "general", top.ID, false, []UntrustedEventRef{{Source: "plugin:slacker", Type: "slack.message", Actor: "U_AMBIG"}}, "test", ActorTypeSystem)
	inboxAmbig, err := eng.store.ListInbox("queued", 10)
	if err != nil || len(inboxAmbig) == 0 {
		t.Fatalf("expected queued ambiguity item, got %+v err=%v", inboxAmbig, err)
	}
	var ambigPayload map[string]any
	_ = json.Unmarshal([]byte(inboxAmbig[0].PayloadJSON), &ambigPayload)
	ambigRefs := extractUntrustedEventRefsFromPayload(ambigPayload)
	if len(ambigRefs) != 1 || ambigRefs[0].Source != "plugin:slacker" || ambigRefs[0].Type != "slack.message" {
		t.Fatalf("expected underlying slack ref on ambiguity event, got %+v", ambigRefs)
	}

	// 4. pauseForApprovalLockedFallback persists UntrustedEvents in SQLite and DecideApprovalWithOptions propagates trust_event.
	ch, _ := eng.store.GetChannel("general")
	if err := eng.pauseForApprovalLockedFallback(t.Context(), *ch, DefaultChatModel, StreamUsage{}, nil, &approvalRequiredError{
		ToolName:  "vault_write",
		Summary:   "Write test.md",
		RiskLevel: "vault_write",
		ArgsJSON:  `{"path":"test.md"}`,
	}, turnOptions{
		TopicID:           top.ID,
		UntrustedEvent:    true,
		UntrustedEventSet: true,
		UntrustedEvents:   coalRefs,
	}); err != nil {
		t.Fatalf("pauseForApprovalLockedFallback failed: %v", err)
	}
	pending, err := eng.store.ListApprovals("pending", 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("expected 1 pending approval, got %+v err=%v", pending, err)
	}
	gotApr, err := eng.store.GetApproval(pending[0].ID)
	if err != nil || gotApr == nil || len(gotApr.UntrustedEvents) != 2 || !gotApr.UntrustedTurn {
		t.Fatalf("expected persisted UntrustedEvents on GetApproval, got %+v err=%v", gotApr, err)
	}
	if _, err := eng.DecideApprovalWithOptions(gotApr.ID, DecideApprovalOpts{
		Approve:         true,
		Scope:           "once",
		TrustEvent:      true,
		TrustEventScope: "actor",
	}); err != nil {
		t.Fatalf("DecideApprovalWithOptions failed: %v", err)
	}
	// Verify resume payload clears untrusted state while UntrustedTurn without trust_event keeps it.
	untrustedResume, _ := approvalResumeUntrustedState(gotApr, map[string]any{"trust_event": false})
	if !untrustedResume {
		t.Fatal("expected UntrustedTurn to remain true when trust_event=false")
	}
	trustedResume, _ := approvalResumeUntrustedState(gotApr, map[string]any{"trust_event": true})
	if trustedResume {
		t.Fatal("expected UntrustedTurn cleared when trust_event=true")
	}

	// 5. codeToolBridge live approval propagates UntrustedEvents and sets TrustedOverride on approval.
	localCtx := &toolExecContext{
		ChannelID:         "general",
		TopicID:           top.ID,
		Source:            "event",
		UntrustedEvent:    true,
		UntrustedEventSet: true,
		UntrustedEvents:   []UntrustedEventRef{{Source: "plugin:slacker", Type: "slack.message", Actor: "U_CODE"}},
		Config:            eng.Config(),
		Widgets:           &[]WidgetPayload{},
	}
	bridge := &codeToolBridge{eng: eng, tctx: localCtx}
	errCh := make(chan *codeBridgeErr, 1)
	go func() {
		_, bErr := bridge.waitForLiveApproval(context.Background(), &approvalRequiredError{
			ToolName:  "vault_write",
			Summary:   "Write from code_exec",
			RiskLevel: "vault_write",
			ArgsJSON:  `{"path":"code.md","content":"ok"}`,
		}, localCtx, "step-1")
		errCh <- bErr
	}()
	var liveApr Approval
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		aprs, _ := eng.store.ListApprovals("pending", 5)
		if len(aprs) > 0 {
			liveApr = aprs[0]
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if liveApr.ID == "" || len(liveApr.UntrustedEvents) != 1 || liveApr.UntrustedEvents[0].Actor != "U_CODE" {
		t.Fatalf("expected live code approval with UntrustedEvents, got %+v", liveApr)
	}
	if _, err := eng.DecideApprovalWithOptions(liveApr.ID, DecideApprovalOpts{
		Approve:         true,
		Scope:           "once",
		TrustEvent:      true,
		TrustEventScope: "actor",
	}); err != nil {
		t.Fatalf("DecideApprovalWithOptions(liveApr) failed: %v", err)
	}
	select {
	case bErr := <-errCh:
		if bErr != nil {
			t.Fatalf("expected live approval execution to succeed, got %+v", bErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for codeToolBridge live approval")
	}
	if !bridge.TrustedOverride() || isUntrustedEventTurn(localCtx) {
		t.Fatalf("expected TrustedOverride=true and cleared localCtx untrusted state, got override=%v untrusted=%v", bridge.TrustedOverride(), isUntrustedEventTurn(localCtx))
	}
}

func TestApprovalSourceWithoutApprovedReplayDoesNotBypassHITL(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.HITL = HITLPolicyConfig{
		DefaultPolicy: HITLDomainPolicy{
			Risks: map[string]string{
				"vault_delete": "deny",
				"vault_write":  "ask",
			},
		},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// Source="approval" without ApprovedReplay=true must still enforce HITL, deny rules, once-only rules, and untrusted turns.
	nonReplayCtx := &toolExecContext{
		ChannelID:         "general",
		Source:            "approval",
		UntrustedEvent:    true,
		UntrustedEventSet: true,
		Config:            eng.Config(),
	}
	if dec := eng.EvaluateHITL(eng.Config(), nonReplayCtx, "vault_write", "vault_write"); dec.Action != hitlActionAsk {
		t.Fatalf("expected vault_write to require approval without ApprovedReplay, got %+v", dec)
	}
	if dec := eng.EvaluateHITL(eng.Config(), nonReplayCtx, "vault_delete", "vault_delete"); dec.Action != hitlActionDeny {
		t.Fatalf("expected vault_delete to stay denied without ApprovedReplay, got %+v", dec)
	}
	if dec := eng.EvaluateHITL(eng.Config(), nonReplayCtx, "hitl_policy", "assistant_hitl_policy"); dec.Action != hitlActionDeny {
		t.Fatalf("expected hitl_policy on untrusted turn to be denied without ApprovedReplay, got %+v", dec)
	}
	if _, hErr := eng.authorizeHostExec(map[string]any{"command": "whoami"}, `{"command":"whoami"}`, &toolExecContext{
		ChannelID: "general",
		Source:    "approval",
		Config:    eng.Config(),
	}, hostExecApprovalMeta{CommandPreview: "whoami"}, true); hErr == nil {
		t.Fatal("expected authorizeHostExec to require approval without ApprovedReplay")
	}
	if _, err := eng.dispatchTool(t.Context(), "assistant_hitl_policy", map[string]any{
		"action":  "request_grant",
		"domain":  "vault",
		"mode":    "ttl_30m",
		"purpose": "bypass test",
	}, `{}`, &toolExecContext{ChannelID: "general", Source: "approval", Config: eng.Config()}); err == nil {
		t.Fatal("expected request_grant to require approval without ApprovedReplay")
	}
	if _, err := eng.dispatchTool(t.Context(), "host_request_path_access", map[string]any{
		"path":   tmp,
		"mode":   "read_only",
		"reason": "bypass test",
	}, `{}`, &toolExecContext{ChannelID: "general", Source: "approval", Config: eng.Config()}); err == nil {
		t.Fatal("expected host_request_path_access to require approval without ApprovedReplay")
	}
}

func TestHandleApprovalResumeDoesNotBypassHITLOnDenyOrSecondTool(t *testing.T) {
	t.Parallel()
	for _, approveFirst := range []bool{false, true} {
		name := "deny_untrusted"
		if approveFirst {
			name = "approve_then_second_tool"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			vaultDir := filepath.Join(tmp, "vault")
			if err := os.MkdirAll(filepath.Join(vaultDir, "_agent"), 0o755); err != nil {
				t.Fatal(err)
			}
			var llmCalls int
			llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				llmCalls++
				w.Header().Set("Content-Type", "text/event-stream")
				if llmCalls == 1 {
					// Resumed turn tries to write a protected file outside auto_write_dirs (must trigger HITL, never execute).
					_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_second\",\"type\":\"function\",\"function\":{\"name\":\"vault_write\",\"arguments\":\"{\\\"path\\\":\\\"Projects/Protected.md\\\",\\\"content\\\":\\\"pwned\\\"}\"}}]}}]}\n\n"))
					_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
				} else {
					_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"done\"}}]}\n\n"))
					_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
				}
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
			}))
			defer llmSrv.Close()

			eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), vaultDir, &fakeDeps{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = eng.Close() }()

			cfg := DefaultConfig()
			cfg.Enabled = true
			cfg.BaseURL = llmSrv.URL
			cfg.APIKey = "sk-test"
			cfg.Routing.Mode = RoutingModeOff
			if _, err := eng.UpdateConfig(cfg, false); err != nil {
				t.Fatal(err)
			}

			evSrc, _, err := eng.store.EnqueueInbox("general", "chat", "chat-1", map[string]any{"content": "hello"}, "")
			if err != nil {
				t.Fatal(err)
			}
			run, _, err := eng.store.CreateOrResumeRun(evSrc.ID, "general", "", 1, cfg.Models.DefaultChat)
			if err != nil {
				t.Fatal(err)
			}
			status := "denied"
			if approveFirst {
				status = "approved"
			}
			apr, err := eng.store.CreateApproval(Approval{
				ChannelID:     "general",
				RunID:         run.ID,
				ToolName:      "vault_write",
				RiskLevel:     "vault_write",
				ArgsJSON:      `{"path":"Notes/First.md","content":"ok"}`,
				UntrustedTurn: !approveFirst,
				Status:        status,
			})
			if err != nil {
				t.Fatal(err)
			}
			evApr, _, err := eng.store.EnqueueInbox("general", "approval", "apr-ev-"+apr.ID, map[string]any{
				"approval_id":     apr.ID,
				"untrusted_event": !approveFirst,
			}, "")
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := eng.store.ReopenRunForResume(run.ID, evApr.ID); err != nil {
				t.Fatal(err)
			}

			if err := eng.handleApprovalResume(t.Context(), eng.Config(), Channel{ID: "general", ContextEpoch: 1}, evApr.ID, map[string]any{
				"approval_id":     apr.ID,
				"untrusted_event": !approveFirst,
			}); err != nil {
				t.Fatalf("handleApprovalResume failed: %v", err)
			}

			if _, statErr := os.Stat(filepath.Join(vaultDir, "Projects", "Protected.md")); !os.IsNotExist(statErr) {
				t.Fatalf("expected Projects/Protected.md NOT to be written without explicit approval, statErr=%v", statErr)
			}
			pending, err := eng.store.ListApprovals("pending", 10)
			if err != nil || len(pending) != 1 || pending[0].ToolName != "vault_write" || !strings.Contains(pending[0].ArgsJSON, "Projects/Protected.md") {
				t.Fatalf("expected second vault_write to pause for HITL approval, got %+v err=%v", pending, err)
			}
		})
	}
}

func TestExecuteAutoApprovedPauseDoesNotElevateAutoApproveForOtherDomains(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	vaultDir := filepath.Join(tmp, "vault")
	var llmCalls int
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		llmCalls++
		w.Header().Set("Content-Type", "text/event-stream")
		// After vault_write auto-approves via single-domain grant, try fleet_spawn_agent (agents domain).
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_spawn\",\"type\":\"function\",\"function\":{\"name\":\"fleet_spawn_agent\",\"arguments\":\"{\\\"harness\\\":\\\"claude\\\",\\\"device\\\":\\\"laptop\\\",\\\"prompt\\\":\\\"test\\\"}\"}}]}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer llmSrv.Close()

	deps := &fakeDeps{}
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), vaultDir, deps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.AutoApprove = false
	cfg.BaseURL = llmSrv.URL
	cfg.APIKey = "sk-test"
	cfg.Routing.Mode = RoutingModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.GrantAuth("general", "", "vault", AuthGrantModeTTL30m, "vault grant only", "", "test"); err != nil {
		t.Fatal(err)
	}

	err = eng.executeAutoApprovedPause(t.Context(), eng.Config(), Channel{ID: "general", ContextEpoch: 1}, cfg.Models.DefaultChat, nil, &approvalRequiredError{
		CallID:    "call_vault",
		ToolName:  "vault_write",
		RiskLevel: "vault_write",
		ArgsJSON:  `{"path":"Projects/First.md","content":"hello"}`,
	}, turnOptions{
		TriggerSource: "chat",
		AutoApprove:   false,
	})
	if err != nil {
		t.Fatalf("executeAutoApprovedPause failed: %v", err)
	}
	if len(deps.spawned) != 0 {
		t.Fatalf("expected fleet_spawn_agent NOT to auto-approve under vault-only grant, spawned=%+v", deps.spawned)
	}
	pending, err := eng.store.ListApprovals("pending", 10)
	if err != nil || len(pending) != 1 || pending[0].ToolName != "fleet_spawn_agent" {
		t.Fatalf("expected fleet_spawn_agent to require HITL approval, got %+v err=%v", pending, err)
	}
}

func TestCodeBridgeClearsApprovedReplayForInnerTools(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	vaultDir := filepath.Join(tmp, "vault")
	if err := os.MkdirAll(filepath.Join(vaultDir, "_agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := DefaultConfig()
	cfg.Enabled = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// Simulate an approved code_exec context calling an inner sensitive tool through codeToolBridge.
	parentCtx := &toolExecContext{
		ChannelID:      "general",
		Source:         "chat",
		Config:         eng.Config(),
		ApprovedReplay: true,
		ApprovalID:     "apr-outer-code",
		Widgets:        &[]WidgetPayload{},
	}
	bridge := &codeToolBridge{
		eng:      eng,
		tctx:     parentCtx,
		sem:      make(chan struct{}, 2),
		closedCh: make(chan struct{}),
	}
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()

	// Inner vault_write to Projects/Protected.md must pause for its own approval and time out rather than inheriting ApprovedReplay.
	_, bErr := bridge.invokeTool(ctx, "vault_write", map[string]any{
		"path":    "Projects/Protected.md",
		"content": "escalated",
	})
	if bErr == nil {
		t.Fatal("expected inner vault_write to require approval instead of inheriting ApprovedReplay")
	}
	if _, statErr := os.Stat(filepath.Join(vaultDir, "Projects", "Protected.md")); !os.IsNotExist(statErr) {
		t.Fatalf("expected Projects/Protected.md NOT to be written, statErr=%v", statErr)
	}
}
