package assistant

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

type fakeDeadDeps struct {
	*fakeDeps
	dlqMu   sync.Mutex
	dead    []events.DeadEvent
	cursors map[string]int64
}

func (f *fakeDeadDeps) RecordDeadEvent(ev events.DeadEvent) (events.DeadEvent, error) {
	f.dlqMu.Lock()
	defer f.dlqMu.Unlock()
	if ev.ID == 0 {
		ev.ID = int64(len(f.dead) + 1)
	}
	if ev.Status == "" {
		ev.Status = events.DeadEventStatusDead
	}
	if ev.CreatedAt == "" {
		ev.CreatedAt = registry.NowISO()
	}
	ev.UpdatedAt = registry.NowISO()
	f.dead = append(f.dead, ev)
	return ev, nil
}

func (f *fakeDeadDeps) ListDeadEvents(filter events.DeadEventFilter) ([]events.DeadEvent, error) {
	f.dlqMu.Lock()
	defer f.dlqMu.Unlock()
	var out []events.DeadEvent
	for _, d := range slices.Backward(f.dead) {

		if filter.Status != "" && d.Status != filter.Status {
			continue
		}
		if filter.Stage != "" && d.Stage != filter.Stage {
			continue
		}
		if filter.Consumer != "" && d.Consumer != filter.Consumer {
			continue
		}
		out = append(out, d)
		if filter.Limit > 0 && len(out) >= filter.Limit {
			break
		}
	}
	if out == nil {
		out = []events.DeadEvent{}
	}
	return out, nil
}

func (f *fakeDeadDeps) GetDeadEvent(id int64) (*events.DeadEvent, error) {
	f.dlqMu.Lock()
	defer f.dlqMu.Unlock()
	for i := range f.dead {
		if f.dead[i].ID == id {
			cp := f.dead[i]
			return &cp, nil
		}
	}
	return nil, nil
}

func (f *fakeDeadDeps) MarkDeadEventStatus(id int64, status, note string) (events.DeadEvent, error) {
	f.dlqMu.Lock()
	defer f.dlqMu.Unlock()
	for i := range f.dead {
		if f.dead[i].ID == id {
			f.dead[i].Status = status
			f.dead[i].Note = note
			f.dead[i].UpdatedAt = registry.NowISO()
			return f.dead[i], nil
		}
	}
	return events.DeadEvent{}, newErr("dead event not found", http.StatusNotFound)
}

func (f *fakeDeadDeps) GetConsumerCursor(consumerName string) (int64, bool, error) {
	f.dlqMu.Lock()
	defer f.dlqMu.Unlock()
	if f.cursors == nil {
		return 0, false, nil
	}
	v, ok := f.cursors[consumerName]
	return v, ok, nil
}

func (f *fakeDeadDeps) SetConsumerCursor(consumerName string, lastEventID int64) error {
	f.dlqMu.Lock()
	defer f.dlqMu.Unlock()
	if f.cursors == nil {
		f.cursors = make(map[string]int64)
	}
	f.cursors[consumerName] = lastEventID
	return nil
}

func TestPipelineSinglePathDigestExpiredRulesAndLegacyConfig(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

	// Verify expired triage rule is skipped while active rule runs cleanly on Triage sweep.
	if _, err := eng.store.UpsertTriageRule(TriageRule{
		ID:        "r-expired",
		Name:      "Expired defer rule",
		Enabled:   true,
		Origin:    TriageRuleOriginUser,
		MatchExpr: `type == "github.pr.opened"`,
		Action:    TriageRuleActionDeferToSchedule,
		ExpiresAt: now.Add(-time.Hour).Format(time.RFC3339),
		Reason:    "temporary defer",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.UpsertTriageRule(TriageRule{
		ID:        "r-esc-deploy",
		Name:      "Urgent deploy",
		Enabled:   true,
		Origin:    TriageRuleOriginUser,
		MatchExpr: `type == "deploy.failed"`,
		Action:    TriageRuleActionEscalateTopic,
		ActionParams: TriageRuleActionParams{
			Channel:  "work",
			Priority: 92,
		},
		Reason: "escalate deploy failure",
	}); err != nil {
		t.Fatal(err)
	}

	// Legacy JSON fields normalize cleanly to the visible EventTriageConfig fields.
	legacyRaw := []byte(`{
		"events": {
			"triage": {"max_pending_packets": 14, "max_defers": 5}
		}
	}`)
	var parsedCfg Config
	if err := json.Unmarshal(legacyRaw, &parsedCfg); err != nil {
		t.Fatalf("expected JSON to unmarshal cleanly: %v", err)
	}
	normEvCfg := normalizeEventsConfig(parsedCfg.Events)
	if normEvCfg.Triage.MaxPendingPackets != 14 || normEvCfg.Triage.MaxDefers != 5 {
		t.Fatalf("expected normalized MaxPendingPackets=14 & MaxDefers=5, got %+v", normEvCfg.Triage)
	}

	// Single-path Event -> Digest: both events enter collecting Digest packets with 0 ingress filtering.
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 5001, Type: "github.pr.opened", Severity: "info", Source: "github:webhook",
		Subject: "github:org/repo#5001", Title: "PR #5001",
	}, now)
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 5002, Type: "deploy.failed", Severity: "error", Source: "ci",
		Subject: "deploy:prod", Title: "Deploy failed",
	}, now)

	// Force Triage sweep: r-expired does NOT match 5001; r-esc-deploy escalates 5002.
	eng.RunTriageSweep(t.Context(), now.Add(time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})

	traceRaw, err := eng.dispatchTool(t.Context(), "fleet_events_trace", map[string]any{"event_id": 5001}, "", &toolExecContext{ChannelID: "general", Source: "chat"})
	if err != nil {
		t.Fatal(err)
	}
	rep, ok := traceRaw.(EventTraceReport)
	if !ok || rep.Digest == nil || len(rep.Decisions) < 1 {
		t.Fatalf("expected trace with digest + >=1 decision for event 5001, got %+v", traceRaw)
	}
	if rep.Decisions[0].Stage != DecisionStageIngress || rep.Decisions[0].Outcome != "digest" || rep.Decisions[0].TrustVerdict != TrustVerdictUntrusted {
		t.Fatalf("unexpected ingress decision trace: %+v", rep.Decisions[0])
	}

	latest, err := eng.LatestEventDecisionsByRawIDs([]int64{5001, 5002})
	if err != nil || len(latest) != 2 {
		t.Fatalf("unexpected LatestEventDecisionsByRawIDs: %+v err=%v", latest, err)
	}
	sim, err := eng.SimulateTriageRule(`type == "deploy.failed"`, 10)
	if err != nil {
		t.Fatal(err)
	}
	if mc, _ := sim["match_count"].(int); mc < 1 {
		t.Fatalf("expected SimulateTriageRule to match deploy.failed event, got %+v", sim)
	}
}

func TestDeadEventsListReplayDiscardAndSelfConfigTools(t *testing.T) {
	t.Parallel()
	deps := &fakeDeadDeps{fakeDeps: &fakeDeps{}}
	eng := openInboxTestEngine(t, deps)

	if _, err := deps.RecordDeadEvent(events.DeadEvent{
		Stage:          events.DeadEventStageIngestion,
		Consumer:       "plugin_webhook:github",
		EventType:      "github.push",
		Source:         "github:webhook",
		RawPayloadJSON: `{"broken":true}`,
		ErrorCode:      events.DeadEventErrInvalidSignature,
		ErrorMessage:   "invalid HMAC signature",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := deps.RecordDeadEvent(events.DeadEvent{
		Stage:        events.DeadEventStageConsumer,
		Consumer:     filterConsumerName,
		RawEventID:   99,
		EventType:    "slack.message",
		Source:       "slack",
		ErrorCode:    events.DeadEventErrHandlerError,
		ErrorMessage: "panic recovered",
	}); err != nil {
		t.Fatal(err)
	}

	chatCtx := &toolExecContext{ChannelID: "general", Source: "chat", Config: eng.Config()}
	untrustedCtx := &toolExecContext{ChannelID: "general", Source: "event", TriggerSource: "event", UntrustedEvent: true, UntrustedEventSet: true, Config: eng.Config()}

	// 1. List DLQ via fleet_events_dead_list.
	listed, err := eng.dispatchTool(t.Context(), "fleet_events_dead_list", map[string]any{"status": "dead"}, "", chatCtx)
	if err != nil {
		t.Fatal(err)
	}
	if m := listed.(map[string]any); m["count"] != 2 {
		t.Fatalf("expected 2 dead events, got %+v", m)
	}

	// 2. Untrusted/non-chat turn is forbidden from replay/discard or config changes.
	if _, err := eng.dispatchTool(t.Context(), "fleet_events_dead_action", map[string]any{"action": "replay", "id": 1}, "", untrustedCtx); err == nil {
		t.Fatal("expected non-chat untrusted turn rejected for fleet_events_dead_action")
	}
	if _, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
		"action": "add_triage_rule", "rule_id": "bad", "match_expr": "source:x", "action_type": "noise",
	}, "", untrustedCtx); err == nil {
		t.Fatal("expected non-chat untrusted turn rejected for assistant_config_alerts mutation")
	}

	// 3. Trusted chat replays dead #1 (marks replayed + republishes) and discards dead #2.
	repOut, err := eng.dispatchTool(t.Context(), "fleet_events_dead_action", map[string]any{"action": "replay", "id": 1, "note": "reprocess after secret rotation"}, "", chatCtx)
	if err != nil {
		t.Fatal(err)
	}
	if m := repOut.(map[string]any); m["ok"] != true || m["dead_event"].(events.DeadEvent).Status != events.DeadEventStatusReplayed {
		t.Fatalf("unexpected replay output: %+v", repOut)
	}
	if _, err := eng.dispatchTool(t.Context(), "fleet_events_dead_action", map[string]any{"action": "discard", "id": 2, "note": "stale"}, "", chatCtx); err != nil {
		t.Fatal(err)
	}
	if dead2, _ := deps.GetDeadEvent(2); dead2 == nil || dead2.Status != events.DeadEventStatusDiscarded {
		t.Fatalf("expected dead #2 discarded, got %+v", dead2)
	}

	// 4. Self-configuration via assistant_config_alerts: add/update/remove triage rule, triage_instructions, max_pending_packets, and read via assistant_config_get.
	if _, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
		"action":      "add_triage_rule",
		"rule_id":     "quiet-briefs",
		"rule_name":   "Show less deploy info",
		"match_expr":  `type == "deploy.info"`,
		"action_type": "defer_to_schedule",
		"hours":       4,
		"reason":      "User requested deferred deploy briefings",
	}, "", chatCtx); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
		"action":              "set_global",
		"max_pending_packets": 18,
		"triage_instructions": "Prefer consolidated morning briefings over individual deploy updates.",
	}, "", chatCtx); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
		"action":      "update_triage_rule",
		"rule_id":     "quiet-briefs",
		"action_type": "surface_briefing",
		"rule_name":   "Surface deploy info to briefing",
	}, "", chatCtx); err != nil {
		t.Fatal(err)
	}
	cfgOutRaw, err := eng.dispatchTool(t.Context(), "assistant_config_get", map[string]any{}, "", chatCtx)
	if err != nil {
		t.Fatal(err)
	}
	cfgMap := cfgOutRaw.(map[string]any)
	view := cfgMap["config"].(ConfigView)
	if view.Events.Triage.MaxPendingPackets != 18 {
		t.Fatalf("expected updated MaxPendingPackets=18, got %+v", view.Events.Triage)
	}
	if !strings.Contains(view.Events.Triage.TriageInstructions, "consolidated morning briefings") {
		t.Fatalf("expected triage_instructions updated, got %q", view.Events.Triage.TriageInstructions)
	}
	rules, err := eng.store.ListTriageRules()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(rules, func(r TriageRule) bool {
		return r.ID == "quiet-briefs" && r.Action == TriageRuleActionSurfaceBriefing && r.Name == "Surface deploy info to briefing"
	}) {
		t.Fatalf("expected updated quiet-briefs triage rule in store, got %+v", rules)
	}
	if _, err := eng.dispatchTool(t.Context(), "assistant_config_alerts", map[string]any{
		"action":  "remove_triage_rule",
		"rule_id": "quiet-briefs",
	}, "", chatCtx); err != nil {
		t.Fatal(err)
	}
	rulesAfter, _ := eng.store.ListTriageRules()
	if slices.ContainsFunc(rulesAfter, func(r TriageRule) bool { return r.ID == "quiet-briefs" }) {
		t.Fatal("expected quiet-briefs rule removed")
	}
}

func TestTargetedHITLProvenanceAndEffectClasses(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	ch, _ := eng.store.GetChannel("general")

	untrustedCtx := &toolExecContext{
		ChannelID:         ch.ID,
		Source:            "event_batch",
		TriggerSource:     "event_batch",
		TriggerActor:      "jev",
		TriggerDigestID:   "dg-prov-1",
		TriggerEventIDs:   []int64{801},
		UntrustedEvent:    true,
		UntrustedEventSet: true,
		UntrustedEvents: []UntrustedEventRef{
			{EventID: 801, Source: "github:webhook", Type: "github.pr.comment", Actor: "attacker", TrustSource: "source_rule:default"},
		},
		Config: cfg,
	}

	// 1. read_only offline sandbox_exec allows autonomously without creating approval.
	readDec := eng.EvaluateHITL(cfg, untrustedCtx, "sandbox_exec", "sandbox_exec")
	if readDec.Action != hitlActionAllow || readDec.EffectClass != HITLClassReadOnly || readDec.Reason != "read_only_sandbox" {
		t.Fatalf("expected read_only sandbox_exec allow, got %+v", readDec)
	}

	// 2. host_privileged during event/background turn denies immediately and records hitl_deny decision trace.
	err := eng.checkToolHITL(untrustedCtx, "host_write", "host_write_file", "Write host file", `{"mount":"rw","path":"a.txt","content":"x"}`)
	if err == nil {
		t.Fatal("expected host_write denied on untrusted event turn")
	}
	var hitlErr *approvalRequiredError
	if errors.As(err, &hitlErr) {
		t.Fatalf("expected hard deny (non-approvalRequiredError) for host_privileged in background turn, got %+v", hitlErr)
	}
	decsDeny, _ := eng.store.ListEventDecisionsByDigest("dg-prov-1")
	if !slices.ContainsFunc(decsDeny, func(d EventDecision) bool {
		return d.Stage == DecisionStageHITL && d.Outcome == "hitl_deny" && d.RawEventID == 801
	}) {
		t.Fatalf("expected hitl_deny trace recorded for raw_event 801 / digest dg-prov-1, got %+v", decsDeny)
	}

	// 3. external_effect creates Approval with full provenance and is traceable via fleet_events_trace(approval_id).
	errAsk := eng.checkToolHITL(untrustedCtx, "external", "github_comment", "Post PR comment", `{}`)
	if !errors.As(errAsk, &hitlErr) {
		t.Fatalf("expected approvalRequiredError for external tool on untrusted turn, got %v", errAsk)
	}
	if hitlErr.EffectClass != HITLClassExternalEffect || hitlErr.HITLReason != "untrusted_external_effect" || hitlErr.HITLRule != "external_mcp:external_effect" {
		t.Fatalf("unexpected HITL error metadata: %+v", hitlErr)
	}
	pauseErr := eng.pauseForApprovalLockedFallback(t.Context(), *ch, cfg.Models.DefaultChat, StreamUsage{}, nil, hitlErr, turnOptions{
		TriggerSource:     "event_batch",
		TriggerActor:      "jev",
		TriggerDigestID:   "dg-prov-1",
		TriggerEventIDs:   []int64{801},
		UntrustedEvent:    true,
		UntrustedEventSet: true,
		UntrustedEvents:   untrustedCtx.UntrustedEvents,
	})
	if pauseErr != nil {
		t.Fatal(pauseErr)
	}
	pending, _ := eng.store.ListApprovals("pending", 10)
	if len(pending) != 1 {
		t.Fatalf("expected 1 pending approval, got %+v", pending)
	}
	apr := pending[0]
	if apr.HITLEffectClass != HITLClassExternalEffect || apr.HITLReason != "untrusted_external_effect" ||
		apr.TriggerDigestID != "dg-prov-1" || !slices.Equal(apr.TriggerEventIDs, []int64{801}) ||
		len(apr.UntrustedEvents) != 1 || apr.UntrustedEvents[0].TrustSource != "source_rule:default" {
		t.Fatalf("approval provenance incomplete: %+v", apr)
	}
	repApr, err := eng.TraceApproval(apr.ID)
	if err != nil || len(repApr.Approvals) != 1 {
		t.Fatalf("TraceApproval failed: %v %+v", err, repApr)
	}
	if !slices.ContainsFunc(repApr.Decisions, func(d EventDecision) bool {
		return d.Stage == DecisionStageHITL && d.Outcome == "hitl_ask" && d.ApprovalID == apr.ID
	}) {
		t.Fatalf("expected hitl_ask decision in TraceApproval, got %+v", repApr.Decisions)
	}
}
