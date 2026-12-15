package assistant

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestHITLScorecardConfigDefaultsAndValidation(t *testing.T) {
	t.Parallel()
	def := DefaultHITLPolicyConfig()
	norm := NormalizeHITLScorecardConfig(def.Scorecard)
	if norm.AutoMin != DefaultHITLScoreAutoMin || effectiveScorecardAskBelow(norm) != DefaultHITLScoreAskBelow {
		t.Fatalf("expected default 80/20 thresholds, got %+v", norm)
	}
	if norm.AllowScoredHostAuto {
		t.Fatalf("expected AllowScoredHostAuto default false")
	}

	tooHighAuto := HITLScorecardConfig{AutoMin: 105}
	if err := ValidateHITLScorecardConfig(tooHighAuto); err == nil {
		t.Fatal("expected error for auto_min > 100")
	}
	inverted := 90
	if err := ValidateHITLScorecardConfig(HITLScorecardConfig{AutoMin: 80, AskBelow: &inverted}); err == nil {
		t.Fatal("expected error when ask_below > auto_min")
	}
	zeroAsk := 0
	if err := ValidateHITLScorecardConfig(HITLScorecardConfig{AutoMin: 80, AskBelow: &zeroAsk}); err != nil {
		t.Fatalf("expected ask_below=0 to be valid, got %v", err)
	}
}

func TestHITLScorecardEvaluationAndHostToggle(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	topWithOwner, err := eng.Store().CreateTopic(Topic{ChannelID: "general", ContextEpoch: 1, Title: "Owner Thread", Status: TopicStatusOngoing})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Store().AppendMessage(Message{
		ChannelID:    "general",
		ContextEpoch: 1,
		TopicID:      topWithOwner.ID,
		Role:         "user",
		Content:      "Check Slack #eng updates",
	}); err != nil {
		t.Fatal(err)
	}

	cfg := eng.Config()
	cfg.AutoApprove = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	cfg = eng.Config()

	// 1. Direct owner chat scores 100 (auto).
	ownerCtx := &toolExecContext{
		ChannelID:  "general",
		TopicID:    topWithOwner.ID,
		Source:     "chat",
		BypassHITL: true,
		Config:     cfg,
	}
	decOwner := eng.EvaluateHITL(cfg, ownerCtx, "vault_write", "vault_write")
	if decOwner.Action != hitlActionAllow || decOwner.Scorecard == nil || decOwner.Scorecard.Score != 100 || decOwner.Scorecard.Band != HITLBandAuto {
		t.Fatalf("expected direct chat score=100/auto, got %+v", decOwner)
	}

	// 2. Detached unverified external event scores <20 (ask).
	detachedCtx := &toolExecContext{
		ChannelID:         "general",
		Source:            "event",
		UntrustedEvent:    true,
		UntrustedEventSet: true,
		Config:            cfg,
	}
	decDetached := eng.EvaluateHITL(cfg, detachedCtx, "external", "mcp__slacker__read_messages")
	if decDetached.Action != hitlActionAsk || decDetached.Scorecard == nil || decDetached.Scorecard.Score >= DefaultHITLScoreAskBelow || decDetached.Scorecard.Band != HITLBandAsk {
		t.Fatalf("expected detached external read <20 / ask, got %+v", decDetached)
	}

	// 3. Structured plugin event in owner topic: 75 (read_only) allows read-only MCP tool, while external write scores 20 (read_only) -> ask.
	topicSlackCtx := &toolExecContext{
		ChannelID:         "general",
		TopicID:           topWithOwner.ID,
		Source:            "event",
		TriggerSource:     "plugin:slacker",
		UntrustedEvent:    true,
		UntrustedEventSet: true,
		Config:            cfg,
	}
	decReadOnly := eng.EvaluateHITL(cfg, topicSlackCtx, "external", "mcp__slacker__read_messages")
	if decReadOnly.Action != hitlActionAllow || decReadOnly.Reason != "scorecard_read_only" || decReadOnly.Scorecard == nil || decReadOnly.Scorecard.Score != 75 {
		t.Fatalf("expected structured plugin read_only=75 allow, got %+v", decReadOnly)
	}
	decExtWrite := eng.EvaluateHITL(cfg, topicSlackCtx, "external_write", "mcp__slacker__send_message")
	if decExtWrite.Action != hitlActionAsk || decExtWrite.Scorecard == nil || decExtWrite.Scorecard.Score != 20 || decExtWrite.Scorecard.Band != HITLBandReadOnly {
		t.Fatalf("expected external write score=20/read_only to ask, got %+v", decExtWrite)
	}

	// 4. Verified owner-actor event in owner topic calling internal write scores 100 (auto) -> allow,
	//    and an untrusted plugin read scoring >= tuned auto_min hits scorecard_auto.
	ownerTriggerCtx := &toolExecContext{
		ChannelID:         "general",
		TopicID:           topWithOwner.ID,
		Source:            "event",
		TriggerSource:     "plugin:slacker",
		TriggerActor:      "owner",
		UntrustedEvent:    false,
		UntrustedEventSet: true,
		Config:            cfg,
	}
	decSelfWrite := eng.EvaluateHITL(cfg, ownerTriggerCtx, "vault_write", "vault_write")
	if decSelfWrite.Action != hitlActionAllow || decSelfWrite.Scorecard == nil || decSelfWrite.Scorecard.Score != 100 || decSelfWrite.Scorecard.Band != HITLBandAuto {
		t.Fatalf("expected owner-self internal write 100/auto, got %+v", decSelfWrite)
	}
	tunedCfg := cfg
	tunedCfg.HITL.Scorecard.AutoMin = 75
	decTunedAuto := eng.EvaluateHITL(tunedCfg, topicSlackCtx, "external", "mcp__slacker__read_messages")
	if decTunedAuto.Action != hitlActionAllow || decTunedAuto.Reason != "scorecard_auto" || decTunedAuto.Scorecard == nil || decTunedAuto.Scorecard.Score != 75 {
		t.Fatalf("expected score=75 with auto_min=75 to trigger scorecard_auto, got %+v", decTunedAuto)
	}

	// 5. allow_scored_host_auto opt-in: false keeps host_exec/host_write/lighthouse_spawn once-only; true unlocks them at >=80 while keeping host_acl_grant/hitl_policy ask.
	for _, risk := range []string{"host_write", "host_exec", "lighthouse_spawn"} {
		d := eng.EvaluateHITL(cfg, ownerCtx, risk, risk)
		if d.Action != hitlActionAsk || d.Reason != "once_only_host" {
			t.Fatalf("expected %s to remain once_only_host when disabled, got %+v", risk, d)
		}
	}
	hostAutoCfg := cfg
	hostAutoCfg.HITL.Scorecard.AllowScoredHostAuto = true
	for _, risk := range []string{"host_write", "host_exec", "lighthouse_spawn"} {
		d := eng.EvaluateHITL(hostAutoCfg, ownerCtx, risk, risk)
		if d.Action != hitlActionAllow || d.Reason != "scorecard_host_auto" {
			t.Fatalf("expected %s unlocked when AllowScoredHostAuto=true at score>=80, got %+v", risk, d)
		}
	}
	for _, risk := range []string{"host_acl_grant", "hitl_policy"} {
		d := eng.EvaluateHITL(hostAutoCfg, ownerCtx, risk, risk)
		if d.Action != hitlActionAsk {
			t.Fatalf("expected %s to always require confirmation even with AllowScoredHostAuto=true, got %+v", risk, d)
		}
	}
}

func TestHITLScorecardToolPreviewRelaxationAndApprovalPersistence(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	tctx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config()}

	// 1. score_preview works read-only and returns scorecard breakdown + decision.
	previewRaw, err := eng.execAssistantHITLPolicyTool(t.Context(), map[string]any{
		"action":          "score_preview",
		"tool_name":       "host_write_file",
		"risk_level":      "host_write",
		"source":          "chat",
		"untrusted_event": false,
	}, "{}", tctx)
	if err != nil {
		t.Fatalf("score_preview failed: %v", err)
	}
	previewMap, ok := previewRaw.(map[string]any)
	if !ok || previewMap["scorecard"] == nil || previewMap["decision"] == nil {
		t.Fatalf("expected scorecard and decision in score_preview output, got %#v", previewRaw)
	}

	// 2. Tightening scorecard auto_min (80 -> 90) applies immediately in direct chat.
	if _, err := eng.execAssistantHITLPolicyTool(t.Context(), map[string]any{
		"action":    "set_policy",
		"scorecard": map[string]any{"auto_min": 90},
	}, `{"action":"set_policy","scorecard":{"auto_min":90}}`, tctx); err != nil {
		t.Fatalf("expected tightening auto_min to apply immediately, got %v", err)
	}
	if got := NormalizeHITLScorecardConfig(eng.Config().HITL.Scorecard).AutoMin; got != 90 {
		t.Fatalf("expected saved auto_min=90, got %d", got)
	}

	// 3. Relaxing auto_min (90 -> 70) or enabling allow_scored_host_auto requires hitl_policy confirmation.
	_, err = eng.execAssistantHITLPolicyTool(t.Context(), map[string]any{
		"action":    "set_policy",
		"scorecard": map[string]any{"allow_scored_host_auto": true},
	}, `{"action":"set_policy","scorecard":{"allow_scored_host_auto":true}}`, tctx)
	if err == nil || !strings.Contains(err.Error(), "Relax HITL approval policy") {
		t.Fatalf("expected mandatory confirmation for relaxing scorecard, got %v", err)
	}

	// 4. Approval persistence round-trip preserves hitl_scorecard.
	sc := eng.ComputeHITLScorecard(eng.Config(), &toolExecContext{
		ChannelID:         "general",
		Source:            "event",
		TriggerSource:     "plugin:slacker",
		UntrustedEvent:    true,
		UntrustedEventSet: true,
		Config:            eng.Config(),
	}, "external_write", "mcp__slacker__send_message", HITLClassExternalEffect)
	created, err := eng.Store().CreateApproval(Approval{
		ChannelID:       "general",
		ToolName:        "mcp__slacker__send_message",
		ArgsJSON:        `{}`,
		Summary:         "Send Slack message",
		RiskLevel:       "external_write",
		HITLEffectClass: HITLClassExternalEffect,
		Scorecard:       &sc,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := eng.Store().GetApproval(created.ID)
	if err != nil || got == nil || got.Scorecard == nil {
		t.Fatalf("expected persisted scorecard on approval, got %+v err=%v", got, err)
	}
	if got.Scorecard.Score != sc.Score || len(got.Scorecard.Factors) != len(sc.Factors) {
		t.Fatalf("scorecard mismatch after round-trip: want %+v got %+v", sc, got.Scorecard)
	}
}
