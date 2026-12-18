package assistant

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestTriageRulesBuiltinSeedResetAndPassToLLMConstraints(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

	rules, err := eng.store.ListTriageRules()
	if err != nil || len(rules) < 5 {
		t.Fatalf("expected built-in triage rules seeded by migration, got %+v (err=%v)", rules, err)
	}

	// Customizing/deleting built-ins works, and ResetBuiltinTriageRules restores them while keeping user rules.
	if _, err := eng.store.UpsertTriageRule(TriageRule{
		ID: "user-keep-rule", Name: "Keep me", Enabled: true, Origin: TriageRuleOriginUser,
		MatchExpr: `source == "custom-app"`, Action: TriageRuleActionSurfaceBriefing,
	}); err != nil {
		t.Fatal(err)
	}
	_ = eng.store.DeleteTriageRule("builtin-github-routine-noise")
	if _, err := eng.store.ResetBuiltinTriageRules(); err != nil {
		t.Fatal(err)
	}
	afterReset, _ := eng.store.ListTriageRules()
	if !slices.ContainsFunc(afterReset, func(r TriageRule) bool { return r.ID == "builtin-github-routine-noise" }) {
		t.Fatalf("expected ResetBuiltinTriageRules to restore deleted built-in rule")
	}
	if !slices.ContainsFunc(afterReset, func(r TriageRule) bool { return r.ID == "user-keep-rule" }) {
		t.Fatalf("expected ResetBuiltinTriageRules to preserve user rules")
	}

	// Stage 0: Security mail matches protected pass_to_llm rule -> sets CannotMarkNoise + MinUrgency=action.
	pkt := DigestPacket{
		ID: "dg-sec-mail", TraceKey: "mail:sec:1", Category: "mail", Subject: "mail:sec:1",
		SuggestedChannel: "general", Title: "Security alert: New sign-in detected",
		Summary: "A new sign-in occurred", Severity: "info", EventCount: 1, Trusted: false,
	}
	dec, constraints := EvaluateTriageRulesForPacketWithContext(afterReset, pkt, nil, nil, nil, TriageRuleEvalContext{}, now)
	if dec != nil {
		t.Fatalf("expected pass_to_llm rule to defer terminal decision to Stage 2 LLM, got %+v", dec)
	}
	if !constraints.CannotMarkNoise || constraints.MinUrgency != "action" || !slices.Contains(constraints.MatchedRuleIDs, "builtin-protected-security-mail") {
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
