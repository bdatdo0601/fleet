package assistant

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestTriageRulesOptInEmptyStartClearBuiltinsAndPassToLLMConstraints(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

	rules, err := eng.store.ListTriageRules()
	if err != nil || len(rules) != 0 {
		t.Fatalf("expected fresh DB to start with 0 triage rules (opt-in), got %+v (err=%v)", rules, err)
	}

	// Simulate an existing DB that still holds legacy builtin-* rules alongside a user rule,
	// then reset the one-time cleanup marker and reopen the store.
	if _, err := eng.store.db.Exec(
		`INSERT INTO assistant_triage_rules(id, position, name, enabled, origin, match_expr, action, action_params_json, reason, expires_at, hit_count, last_hit_at, created_at, updated_at)
		 VALUES ('builtin-github-routine-noise', 40, 'Legacy Builtin', 1, 'builtin', 'type == "github.push"', 'noise', '{}', 'legacy', '', 0, '', '2026-12-16T00:00:00Z', '2026-12-16T00:00:00Z')`,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.UpsertTriageRule(TriageRule{
		ID: "user-keep-rule", Name: "Keep me", Enabled: true, Origin: TriageRuleOriginUser,
		MatchExpr: `source == "custom-app"`, Action: TriageRuleActionSurfaceBriefing,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.db.Exec(`DELETE FROM assistant_meta WHERE key = ?`, metaKeyClearBuiltinTriageRules); err != nil {
		t.Fatal(err)
	}
	if err := eng.store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(eng.store.Path)
	if err != nil {
		t.Fatal(err)
	}
	eng.store = reopened

	afterMigration, err := eng.store.ListTriageRules()
	if err != nil {
		t.Fatal(err)
	}
	if len(afterMigration) != 1 || afterMigration[0].ID != "user-keep-rule" {
		t.Fatalf("expected cleanup migration to delete legacy builtins while keeping user rules, got %+v", afterMigration)
	}

	// Opt-in pass_to_llm rule enforces CannotMarkNoise + MinUrgency=action in Stage 0 -> Stage 2 constraints.
	protRule, err := eng.store.UpsertTriageRule(TriageRule{
		ID: "user-protected-security-mail", Name: "Protect Security Mail", Enabled: true, Origin: TriageRuleOriginUser,
		MatchExpr: `category == "mail" && (title_lower contains "security alert" || title_lower contains "sign-in")`,
		Action:    TriageRuleActionPassToLLM,
		ActionParams: TriageRuleActionParams{
			CannotMarkNoise: true,
			MinUrgency:      "action",
			Note:            "Never drop security alerts.",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	allRules, _ := eng.store.ListTriageRules()
	pkt := DigestPacket{
		ID: "dg-sec-mail", TraceKey: "mail:sec:1", Category: "mail", Subject: "mail:sec:1",
		SuggestedChannel: "general", Title: "Security alert: New sign-in detected",
		Summary: "A new sign-in occurred", Severity: "info", EventCount: 1, Trusted: false,
	}
	dec, constraints := EvaluateTriageRulesForPacketWithContext(allRules, pkt, nil, nil, nil, TriageRuleEvalContext{}, now)
	if dec != nil {
		t.Fatalf("expected pass_to_llm rule to defer terminal decision to Stage 2 LLM, got %+v", dec)
	}
	if !constraints.CannotMarkNoise || constraints.MinUrgency != "action" || !slices.Contains(constraints.MatchedRuleIDs, protRule.ID) {
		t.Fatalf("expected protected mail constraints (CannotMarkNoise + action urgency), got %+v", constraints)
	}
}

func TestBriefingFollowUpSurvivesClosureAndLinksMultipleDigests(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)

	// Packet 1 creates a Briefing item linked via assistant_briefing_digests.
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 9101, Type: "slack.dm", Severity: "warn", Source: "plugin:slacker",
		Subject: "slack:work:D10:100.1", Title: "DM from Alice", Summary: "Need Q4 budget numbers",
	}, now)
	eng.RunTriageSweep(t.Context(), now.Add(time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})

	items, err := eng.store.ListLiveBriefingItems("")
	if err != nil || len(items) != 1 {
		t.Fatalf("expected 1 active briefing created from Digest #1, got %+v (err=%v)", items, err)
	}
	br := items[0]

	// User marks Briefing Done -> Triage action closes it cleanly.
	if _, err := eng.ExecuteDigestActionWithOptions(t.Context(), br.ID, DigestActionOptions{
		Action: "done", Note: "Sent Q4 draft",
	}); err != nil {
		t.Fatal(err)
	}
	closedBr, _ := eng.store.GetBriefingItem(br.ID)
	if closedBr.State != BriefingStateResolved {
		t.Fatalf("expected Briefing resolved, got %s", closedBr.State)
	}

	// Prior closed Briefing is recalled within prior_context_days window for subsequent Digests on the same trace_key.
	prior, err := eng.store.FindRecentClosedBriefing(br.TraceKey, 7, now.Add(24*time.Hour))
	if err != nil || prior == nil || prior.ID != br.ID || prior.ResolutionReason != "Sent Q4 draft" {
		t.Fatalf("expected closed Briefing recalled within prior_context_days, got %+v (err=%v)", prior, err)
	}

	// Second Digest folds update into the Briefing and timeline tracks created -> updated Digests.
	pkt2, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey: br.TraceKey, Category: "slack", Subject: br.Subject, SuggestedChannel: "general",
		Title: "DM follow-up from Alice", Summary: "Actually also include capex", Severity: "warn", Trusted: false,
		SettleTier: SettleTierConfig{ID: "immediate", MaxEventsPerPacket: 10},
		RawEvent:   DigestRawEvent{RawEventID: 9102, EventType: "slack.dm", Title: "Follow-up"},
		Now:        now.Add(25 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.UpdateBriefingFromTriage(br.ID, BriefingUpdatePatch{
		State:    BriefingStateActive,
		Headline: "DM from Alice (reopened)",
		Summary:  "Actually also include capex",
		Facts:    []string{"Added capex ask"},
	}, pkt2.ID, BriefingDigestRoleUpdated); err != nil {
		t.Fatal(err)
	}
	links, err := eng.store.ListBriefingDigests(br.ID)
	if err != nil || len(links) < 2 {
		t.Fatalf("expected >=2 linked Digests in Briefing timeline, got %+v (err=%v)", links, err)
	}
	if !strings.EqualFold(links[0].Role, BriefingDigestRoleCreated) || !strings.EqualFold(links[1].Role, BriefingDigestRoleUpdated) {
		t.Fatalf("expected created -> updated digest roles in timeline, got %+v", links)
	}
}

func TestAgentConfigAlertsTriageRulesAndSimulate(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Now().UTC()

	// Seed one Digest packet so simulate_triage_rule exercises matching counts.
	if _, _, err := eng.store.AppendEventToDigestPacket(AppendDigestEventInput{
		TraceKey: "github:org/repo#7", Category: "github", Subject: "github:org/repo#7", SuggestedChannel: "work",
		Title: "Push to main", Summary: "Routine push", Severity: "info", Trusted: true,
		SettleTier: SettleTierConfig{ID: "default", MaxEventsPerPacket: 10},
		RawEvent:   DigestRawEvent{RawEventID: 7001, EventType: "github.push", Source: "github", Title: "Push to main"},
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}

	// Untrusted event turn must be rejected with 403 for writes, while simulate remains read-only.
	untrustedCtx := &toolExecContext{ChannelID: "general", Source: "event"}
	_, err := eng.execAssistantConfigAlertsTool(t.Context(), map[string]any{
		"action":      "add_triage_rule",
		"rule_name":   "Untrusted rule",
		"match_expr":  `type == "github.push"`,
		"action_type": "noise",
	}, untrustedCtx)
	if statusCodeFromError(err) != http.StatusForbidden {
		t.Fatalf("expected 403 for untrusted add_triage_rule, got %v", err)
	}

	simOut, err := eng.execAssistantConfigAlertsTool(t.Context(), map[string]any{
		"action":     "simulate_triage_rule",
		"match_expr": `category == "github"`,
		"limit":      20,
	}, untrustedCtx)
	if err != nil {
		t.Fatalf("expected read-only simulate_triage_rule to succeed, got %v", err)
	}
	simMap := simOut.(map[string]any)
	if simMap["matched_count"] != 1 || simMap["total_checked"] != 1 {
		t.Fatalf("expected matched_count=1 total_checked=1, got %+v", simMap)
	}

	chatCtx := &toolExecContext{ChannelID: "general", Source: "chat"}
	res1, err := eng.execAssistantConfigAlertsTool(t.Context(), map[string]any{
		"action":            "add_triage_rule",
		"rule_id":           "agent-protect-billing",
		"rule_name":         "Protect Billing",
		"position":          15,
		"match_expr":        `category == "mail" && title_lower contains "invoice"`,
		"action_type":       "pass_to_llm",
		"channel_id":        "work",
		"priority":          88,
		"notify_mode":       "notify",
		"urgency":           "action",
		"cannot_mark_noise": true,
		"min_urgency":       "action",
		"note":              "Never mark invoice notices as noise.",
		"headline":          "Billing Notice",
		"reason":            "User requested invoice protection",
	}, chatCtx)
	if err != nil {
		t.Fatalf("trusted add_triage_rule failed: %v", err)
	}
	saved1 := res1.(map[string]any)["rule"].(TriageRule)
	if saved1.Origin != TriageRuleOriginAgent || saved1.Position != 15 ||
		saved1.ActionParams.Channel != "work" || saved1.ActionParams.Priority != 88 ||
		saved1.ActionParams.NotifyMode != "notify" || saved1.ActionParams.Urgency != "action" ||
		!saved1.ActionParams.CannotMarkNoise || saved1.ActionParams.MinUrgency != "action" ||
		saved1.ActionParams.Note != "Never mark invoice notices as noise." || saved1.ActionParams.Headline != "Billing Notice" {
		t.Fatalf("unexpected agent rule fields: %+v", saved1)
	}

	res2, err := eng.execAssistantConfigAlertsTool(t.Context(), map[string]any{
		"action":            "add_triage_rule",
		"rule_id":           "agent-resolve-ci",
		"rule_name":         "Resolve CI",
		"match_expr":        `has_active_briefing && type == "github.ci.succeeded"`,
		"action_type":       "resolve_briefing",
		"resolution_reason": "CI green again",
		"hours":             24,
	}, chatCtx)
	if err != nil {
		t.Fatalf("second add_triage_rule failed: %v", err)
	}
	saved2 := res2.(map[string]any)["rule"].(TriageRule)
	if saved2.Origin != TriageRuleOriginAgent || saved2.ActionParams.ResolutionReason != "CI green again" || saved2.ExpiresAt == "" {
		t.Fatalf("unexpected second agent rule: %+v", saved2)
	}

	if _, err := eng.execAssistantConfigAlertsTool(t.Context(), map[string]any{
		"action":   "reorder_triage_rules",
		"rule_ids": []any{"agent-resolve-ci", "agent-protect-billing"},
	}, chatCtx); err != nil {
		t.Fatalf("reorder_triage_rules failed: %v", err)
	}
	listed, err := eng.store.ListTriageRules()
	if err != nil || len(listed) != 2 || listed[0].ID != "agent-resolve-ci" || listed[1].ID != "agent-protect-billing" {
		t.Fatalf("expected reordered rules [agent-resolve-ci, agent-protect-billing], got %+v (err=%v)", listed, err)
	}
}
