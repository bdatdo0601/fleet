package assistant

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func seedNotifiedDigestItem(t *testing.T, eng *Engine, it DigestItem) DigestItem {
	t.Helper()
	saved, err := eng.store.UpsertDigestItem(it)
	if err != nil {
		t.Fatalf("UpsertDigestItem(%s) failed: %v", it.ID, err)
	}
	return saved
}

func TestBriefingFYIExpiryCategoryDefaultsLegacyAndRecheckFilter(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	base := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	baseISO := formatTimerUTC(base)

	// 1. Ops category (agent) defaults to 6h; social category (slack) defaults to 24h; explicit overrides default.
	seedNotifiedDigestItem(t, eng, DigestItem{
		ID: "exp-ops", Category: "agent", SuggestedChannel: "general", Subject: "agent:s1",
		Title: "Agent FYI", Severity: "info", Status: DigestStatusNotified,
		BriefingUrgency: "fyi", BriefingNextCheckAt: formatTimerUTC(base.Add(2 * time.Hour)),
		CreatedAt: baseISO, UpdatedAt: baseISO,
	})
	seedNotifiedDigestItem(t, eng, DigestItem{
		ID: "exp-social", Category: "slack", SuggestedChannel: "general", Subject: "slack:T1:C1:m1",
		Title: "Slack FYI", Severity: "info", Status: DigestStatusNotified,
		BriefingUrgency: "fyi", BriefingNextCheckAt: formatTimerUTC(base.Add(2 * time.Hour)),
		CreatedAt: baseISO, UpdatedAt: baseISO,
	})
	seedNotifiedDigestItem(t, eng, DigestItem{
		ID: "exp-explicit", Category: "slack", SuggestedChannel: "general", Subject: "slack:T1:C1:m2",
		Title: "Short FYI", Severity: "info", Status: DigestStatusNotified,
		BriefingUrgency: "fyi", BriefingExpiresAt: formatTimerUTC(base.Add(2 * time.Hour)),
		BriefingExpiryCondition: "Deploy finishes",
		BriefingNextCheckAt:     formatTimerUTC(base.Add(2 * time.Hour)),
		CreatedAt:               baseISO, UpdatedAt: baseISO,
	})
	seedNotifiedDigestItem(t, eng, DigestItem{
		ID: "exp-action", Category: "github", SuggestedChannel: "general", Subject: "github:org/repo#1",
		Title: "Action Required", Severity: "warn", Status: DigestStatusNotified,
		BriefingUrgency: "action", BriefingExpiresAt: formatTimerUTC(base.Add(1 * time.Hour)),
		BriefingNextCheckAt: formatTimerUTC(base.Add(2 * time.Hour)),
		CreatedAt:           baseISO, UpdatedAt: baseISO,
	})
	seedNotifiedDigestItem(t, eng, DigestItem{
		ID: "exp-legacy", Category: "slack", SuggestedChannel: "general", Subject: "slack:T1:C1:legacy",
		Title: "Legacy Empty Expiry FYI", Severity: "info", Status: DigestStatusNotified,
		BriefingUrgency: "fyi", BriefingNextCheckAt: formatTimerUTC(base.Add(2 * time.Hour)),
		CreatedAt: baseISO, UpdatedAt: baseISO,
	})
	if _, err := eng.store.db.Exec(`UPDATE assistant_digest_items SET briefing_expires_at = '' WHERE id = 'exp-legacy'`); err != nil {
		t.Fatal(err)
	}

	actionGot, _ := eng.store.GetDigestItem("exp-action")
	if actionGot.BriefingExpiresAt != "" {
		t.Fatalf("expected action card expiry cleared on upsert, got %q", actionGot.BriefingExpiresAt)
	}

	// ListDueBriefingRecheckItems skips already-expired FYI cards before pruning runs.
	dueAt3h, err := eng.store.ListDueBriefingRecheckItems(formatTimerUTC(base.Add(3*time.Hour)), 20)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(dueAt3h, func(it DigestItem) bool { return it.ID == "exp-explicit" }) {
		t.Fatalf("expected already-expired exp-explicit skipped by ListDueBriefingRecheckItems, got %+v", dueAt3h)
	}
	if !slices.ContainsFunc(dueAt3h, func(it DigestItem) bool { return it.ID == "exp-action" }) {
		t.Fatalf("expected exp-action included in due rechecks")
	}

	// At +3h: exp-explicit (2h) expires; ops (6h), social (24h), legacy (24h), and action stay live.
	board3h, err := eng.GetLiveBriefingBoard(base.Add(3 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if board3h.FYITTLHours != briefingFYIDefaultTTLHours || board3h.Counts.Total != 4 || board3h.Counts.Action != 1 || board3h.Counts.FYI != 3 {
		t.Fatalf("unexpected board at +3h: %+v", board3h)
	}
	for _, it := range board3h.Items {
		if it.DigestID == "exp-action" && it.ExpiresAt != "" {
			t.Fatalf("expected action item to omit expires_at, got %q", it.ExpiresAt)
		}
		if it.DigestID == "exp-legacy" && it.ExpiresAt == "" {
			t.Fatalf("expected legacy empty-expiry FYI item to expose fallback expires_at")
		}
	}

	// At +7h: exp-ops (6h) expires; social, legacy, and action stay live.
	board7h, err := eng.GetLiveBriefingBoard(base.Add(7 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if board7h.Counts.Total != 3 || slices.ContainsFunc(board7h.Items, func(it LiveBriefingItem) bool { return it.DigestID == "exp-ops" }) {
		t.Fatalf("expected exp-ops pruned at +7h, got %+v", board7h)
	}

	// At +25h: social and legacy (24h) expire; action remains forever until resolved.
	board25h, err := eng.GetLiveBriefingBoard(base.Add(25 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if board25h.Counts.Total != 1 || board25h.Items[0].DigestID != "exp-action" {
		t.Fatalf("expected only exp-action left at +25h, got %+v", board25h)
	}
	legAfter, _ := eng.store.GetDigestItem("exp-legacy")
	if legAfter.Status != DigestStatusHandled || legAfter.ReadSource != "briefing_expired" {
		t.Fatalf("expected legacy FYI closed with read_source=briefing_expired, got %+v", legAfter)
	}
}

func TestBriefingPruneExpiryBeforeCapOverflowPreservesActionsAndLinked(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)

	// Seed 2 action cards, 1 topic-linked FYI card, 2 already-expired FYI cards, and 24 fresh FYI cards.
	for i := range 2 {
		ts := formatTimerUTC(base.Add(time.Duration(i) * time.Minute))
		seedNotifiedDigestItem(t, eng, DigestItem{
			ID: fmt.Sprintf("cap-act-%d", i), Category: "github", SuggestedChannel: "general",
			Subject: fmt.Sprintf("github:org/repo#act%d", i), Title: fmt.Sprintf("Action %d", i),
			Severity: "warn", Status: DigestStatusNotified, BriefingUrgency: "action",
			CreatedAt: ts, UpdatedAt: ts,
		})
	}
	top, err := eng.store.CreateTopic(Topic{
		ChannelID: "general", ContextEpoch: 1, Title: "Linked topic", Status: TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	tsLinked := formatTimerUTC(base.Add(-10 * time.Hour))
	seedNotifiedDigestItem(t, eng, DigestItem{
		ID: "cap-linked-fyi", Category: "slack", SuggestedChannel: "general",
		Subject: "slack:T1:C1:linked", Title: "Linked FYI",
		Severity: "info", Status: DigestStatusNotified, BriefingUrgency: "fyi",
		BriefingLine:      "Linked FYI stays alive",
		BriefingExpiresAt: formatTimerUTC(base.Add(-1 * time.Hour)), // past wall-clock, but linked to ongoing topic
		CreatedAt:         tsLinked, UpdatedAt: tsLinked,
	})
	if lErr := eng.store.LinkBriefingTopic("cap-linked-fyi", top.ID); lErr != nil {
		t.Fatal(lErr)
	}
	for i := range 2 {
		ts := formatTimerUTC(base.Add(time.Duration(10+i) * time.Minute))
		seedNotifiedDigestItem(t, eng, DigestItem{
			ID: fmt.Sprintf("cap-exp-%d", i), Category: "slack", SuggestedChannel: "general",
			Subject: fmt.Sprintf("slack:T1:C1:exp%d", i), Title: fmt.Sprintf("Expired %d", i),
			Severity: "info", Status: DigestStatusNotified, BriefingUrgency: "fyi",
			BriefingExpiresAt: formatTimerUTC(base.Add(1 * time.Hour)),
			CreatedAt:         ts, UpdatedAt: ts,
		})
	}
	for i := range 24 {
		ts := formatTimerUTC(base.Add(time.Duration(20+i) * time.Minute))
		seedNotifiedDigestItem(t, eng, DigestItem{
			ID: fmt.Sprintf("cap-fresh-%02d", i), Category: "slack", SuggestedChannel: "general",
			Subject: fmt.Sprintf("slack:T1:C1:f%02d", i), Title: fmt.Sprintf("Fresh %02d", i),
			Severity: "info", Status: DigestStatusNotified, BriefingUrgency: "fyi",
			BriefingExpiresAt: formatTimerUTC(base.Add(24 * time.Hour)),
			CreatedAt:         ts, UpdatedAt: ts,
		})
	}

	// At +2h: 2 expired FYI cards prune first, leaving 27 active (2 action + 1 linked + 24 fresh), so 3 oldest fresh FYI overflow.
	pruned, pErr := eng.store.PruneLiveBriefingBoard(base.Add(2 * time.Hour))
	if pErr != nil {
		t.Fatal(pErr)
	}
	if pruned != 5 {
		t.Fatalf("expected 5 pruned (2 expired + 3 overflow), got %d", pruned)
	}

	board, bErr := eng.GetLiveBriefingBoard(base.Add(2 * time.Hour))
	if bErr != nil {
		t.Fatal(bErr)
	}
	if board.Counts.Total != briefingBoardMaxItems || board.Counts.Action != 2 {
		t.Fatalf("expected 24 total with 2 action cards preserved, got %+v", board.Counts)
	}
	if !slices.ContainsFunc(board.Items, func(it LiveBriefingItem) bool { return it.DigestID == "cap-linked-fyi" }) {
		t.Fatalf("expected topic-linked FYI card preserved across expiry and overflow")
	}
	for _, it := range board.Items {
		if it.DigestID == "cap-linked-fyi" && it.ExpiresAt != "" {
			t.Fatalf("expected topic-linked card to omit expires_at, got %q", it.ExpiresAt)
		}
	}
	exp0, _ := eng.store.GetDigestItem("cap-exp-0")
	ovf0, _ := eng.store.GetDigestItem("cap-fresh-00")
	if exp0.ReadSource != "briefing_expired" || ovf0.ReadSource != "briefing_overflow" {
		t.Fatalf("expected read_source briefing_expired / briefing_overflow, got exp=%q ovf=%q", exp0.ReadSource, ovf0.ReadSource)
	}
}

func TestBriefingEmittersTTLAndUrgencyTransitions(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Date(2026, 12, 16, 14, 0, 0, 0, time.UTC)
	nowISO := formatTimerUTC(now)

	explicitCard := seedNotifiedDigestItem(t, eng, DigestItem{
		ID: "emit-exp", Category: "slack", SuggestedChannel: "general", Subject: "slack:T1:C9:e1",
		Title: "Deploy notice", Severity: "info", Status: DigestStatusOpen, CreatedAt: nowISO, UpdatedAt: nowISO,
	})
	defaultOpsCard := seedNotifiedDigestItem(t, eng, DigestItem{
		ID: "emit-ops", Category: "infra", SuggestedChannel: "general", Subject: "infra:node-1",
		Title: "Node synced", Severity: "info", Status: DigestStatusOpen, CreatedAt: nowISO, UpdatedAt: nowISO,
	})
	st := &TriageStatus{}
	posted, _, _, _, _ := eng.emitDirectTriageBriefing(t.Context(), []resolvedTriageCard{
		{
			Item:    explicitCard,
			Channel: "general",
			Decision: triageDecisionItem{
				ID: explicitCard.ID, Action: "direct_notify", Urgency: "fyi",
				TTLHours: 3, ExpiryCondition: "Rollout verified", Title: "Deploy notice",
			},
		},
		{
			Item:    defaultOpsCard,
			Channel: "general",
			Decision: triageDecisionItem{
				ID: defaultOpsCard.ID, Action: "direct_notify", Urgency: "fyi", Title: "Node synced",
			},
		},
	}, "sweep", now, nowISO, st)
	if posted != 2 {
		t.Fatalf("expected 2 cards posted, got %d", posted)
	}

	gotExp, _ := eng.store.GetDigestItem("emit-exp")
	if gotExp.BriefingExpiresAt != formatTimerUTC(now.Add(3*time.Hour)) || gotExp.BriefingExpiryCondition != "Rollout verified" {
		t.Fatalf("unexpected explicit emitter expiry fields: %+v", gotExp)
	}
	gotOps, _ := eng.store.GetDigestItem("emit-ops")
	if gotOps.BriefingExpiresAt != formatTimerUTC(now.Add(6*time.Hour)) {
		t.Fatalf("expected 6h ops default expiry, got %q", gotOps.BriefingExpiresAt)
	}

	// Worker promotes emit-exp -> action (must clear expiry) and updates emit-ops TTL to 12h.
	if _, err := eng.execCommitBriefingUpdates(t.Context(), map[string]any{
		"updates": []map[string]any{
			{
				"digest_id":         "emit-exp",
				"expected_revision": gotExp.Revision,
				"outcome":           "update",
				"urgency":           "action",
				"brief_line":        "Deploy needs signoff",
			},
			{
				"digest_id":         "emit-ops",
				"expected_revision": gotOps.Revision,
				"outcome":           "update",
				"urgency":           "fyi",
				"ttl_hours":         12,
				"expiry_condition":  "Cluster healthy",
				"brief_line":        "Node synced cleanly",
			},
		},
	}, nil); err != nil {
		t.Fatalf("execCommitBriefingUpdates failed: %v", err)
	}

	promoted, _ := eng.store.GetDigestItem("emit-exp")
	if promoted.BriefingUrgency != "action" || promoted.BriefingExpiresAt != "" || promoted.BriefingExpiryCondition != "" {
		t.Fatalf("expected action promotion to clear expiry metadata, got %+v", promoted)
	}
	updatedOps, _ := eng.store.GetDigestItem("emit-ops")
	if updatedOps.BriefingExpiresAt == "" || updatedOps.BriefingExpiryCondition != "Cluster healthy" {
		t.Fatalf("expected worker update to persist FYI TTL and condition, got %+v", updatedOps)
	}

	// Worker demotes emit-exp action -> fyi; default TTL should be restored.
	if _, err := eng.execCommitBriefingUpdates(t.Context(), map[string]any{
		"updates": []map[string]any{
			{
				"digest_id":         "emit-exp",
				"expected_revision": promoted.Revision,
				"outcome":           "update",
				"urgency":           "fyi",
				"brief_line":        "Deploy complete FYI",
			},
		},
	}, nil); err != nil {
		t.Fatalf("execCommitBriefingUpdates demote failed: %v", err)
	}
	demoted, _ := eng.store.GetDigestItem("emit-exp")
	if demoted.BriefingUrgency != "fyi" || demoted.BriefingExpiresAt == "" {
		t.Fatalf("expected demotion to fyi to assign default expiry, got %+v", demoted)
	}
}

func TestBriefingTopicCloseAndSchedulerPruneWithoutLLM(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	base := time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC)
	baseISO := formatTimerUTC(base)

	// Topic with group_key and session binding.
	top, err := eng.store.CreateTopic(Topic{
		ChannelID:      "work",
		ContextEpoch:   1,
		Title:          "PR 42 Investigation",
		GroupKey:       "repo:bdatdo0601/fleet",
		ActiveSessions: []string{"sess-42"},
		Status:         TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Matching FYI by group_key, matching FYI by session, unrelated FYI, and matching action card.
	seedNotifiedDigestItem(t, eng, DigestItem{
		ID: "tc-fyi-group", Category: "github", SuggestedChannel: "work", Subject: "github:bdatdo0601/fleet#42",
		Repo: "bdatdo0601/fleet", Title: "PR #42 updated", Severity: "info", Status: DigestStatusNotified,
		BriefingUrgency: "fyi", BriefingGroupKey: "repo:bdatdo0601/fleet",
		CreatedAt: baseISO, UpdatedAt: baseISO,
	})
	seedNotifiedDigestItem(t, eng, DigestItem{
		ID: "tc-fyi-sess", Category: "agent", SuggestedChannel: "work", Subject: "agent:sess-42",
		SessionID: "sess-42", Title: "Agent finished step", Severity: "info", Status: DigestStatusNotified,
		BriefingUrgency: "fyi", CreatedAt: baseISO, UpdatedAt: baseISO,
	})
	seedNotifiedDigestItem(t, eng, DigestItem{
		ID: "tc-fyi-other", Category: "slack", SuggestedChannel: "general", Subject: "slack:T1:C99:x1",
		Title: "Unrelated Slack FYI", Severity: "info", Status: DigestStatusNotified,
		BriefingUrgency: "fyi", CreatedAt: baseISO, UpdatedAt: baseISO,
	})
	seedNotifiedDigestItem(t, eng, DigestItem{
		ID: "tc-act-group", Category: "github", SuggestedChannel: "work", Subject: "github:bdatdo0601/fleet#99",
		Repo: "bdatdo0601/fleet", Title: "Critical CI failure", Severity: "error", Status: DigestStatusNotified,
		BriefingUrgency: "action", CreatedAt: baseISO, UpdatedAt: baseISO,
	})

	done := TopicStatusDone
	if _, uErr := eng.UpdateChannelTopic(t.Context(), top.ID, TopicPatch{Status: &done}); uErr != nil {
		t.Fatalf("UpdateChannelTopic failed: %v", uErr)
	}

	g1, _ := eng.store.GetDigestItem("tc-fyi-group")
	g2, _ := eng.store.GetDigestItem("tc-fyi-sess")
	gOther, _ := eng.store.GetDigestItem("tc-fyi-other")
	gAct, _ := eng.store.GetDigestItem("tc-act-group")
	if g1.Status != DigestStatusHandled || g2.Status != DigestStatusHandled {
		t.Fatalf("expected matching FYI cards auto-resolved on topic close, got g1=%s g2=%s", g1.Status, g2.Status)
	}
	if gOther.Status != DigestStatusNotified || gAct.Status != DigestStatusNotified {
		t.Fatalf("expected unrelated FYI and matching action card untouched, got other=%s act=%s", gOther.Status, gAct.Status)
	}

	// Verify runSchedulerTick prunes expired FYI even when LLM API key is empty and engine is disabled.
	cfg := eng.Config()
	cfg.Enabled = false
	cfg.APIKey = ""
	if _, uErr := eng.UpdateConfig(cfg, false); uErr != nil {
		t.Fatal(uErr)
	}
	lastObs := base
	eng.runSchedulerTick(t.Context(), base.Add(25*time.Hour), 1, &lastObs)
	gOtherAfter, _ := eng.store.GetDigestItem("tc-fyi-other")
	gActAfter, _ := eng.store.GetDigestItem("tc-act-group")
	if gOtherAfter.Status != DigestStatusHandled || gOtherAfter.ReadSource != "briefing_expired" {
		t.Fatalf("expected scheduler tick to prune expired FYI without LLM, got %+v", gOtherAfter)
	}
	if gActAfter.Status != DigestStatusNotified {
		t.Fatalf("expected action card preserved by scheduler tick, got %+v", gActAfter)
	}
}
