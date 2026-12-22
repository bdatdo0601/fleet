package assistant

import (
	"database/sql"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func assertHTTPConflict(t *testing.T, err error, context string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected 409 conflict error, got nil", context)
	}
	ae, ok := errors.AsType[*AssistantError](err)
	if !ok || ae.Status != http.StatusConflict {
		t.Fatalf("%s: expected HTTP 409 AssistantError, got %T (%v)", context, err, err)
	}
}

func TestSchemaV4TopicRearchResetMigration(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "assistant.db")
	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	nowISO := formatTimerUTC(time.Now().UTC())

	ch, err := st.UpsertChannel("work", "#work", "Work", "")
	if err != nil {
		t.Fatal(err)
	}
	legacyTop, err := st.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Legacy Topic", Status: TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AppendMessage(Message{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, TopicID: legacyTop.ID, Role: "user", Content: "old topic message",
	}); err != nil {
		t.Fatal(err)
	}
	eventsCh, err := st.GetChannel("events")
	if err != nil {
		t.Fatal(err)
	}
	evMsg, err := st.AppendMessage(Message{
		ChannelID: eventsCh.ID, ContextEpoch: eventsCh.ContextEpoch, TopicID: "", Role: "assistant", Content: "[INFO] kept #events log",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertTopicKey(legacyTop.ID, "github:org/repo#1"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetSessionOwner("mac:claude:old-1", SessionOwnerKindTopic, legacyTop.ID, false, "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(
		`INSERT INTO assistant_runs(id, inbox_event_id, channel_id, topic_id, context_epoch, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"run-legacy-1", 9001, ch.ID, legacyTop.ID, ch.ContextEpoch, nowISO, nowISO,
	); err != nil {
		t.Fatal(err)
	}
	if err := st.RecordRunStep(RunStep{RunID: "run-legacy-1", Round: 1, Seq: 1, Kind: "tool", CreatedAt: nowISO}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertSandboxFileMeta(ch.ID, "report.txt", legacyTop.ID, "assistant", "file-1", "report.txt"); err != nil {
		t.Fatal(err)
	}

	brief, err := st.CreateBriefingItem(BriefingItem{
		ID: "br-keep-1", Category: "github", ChannelID: ch.ID, Subject: "org/repo#2",
		Headline: "Keep this briefing", Severity: "warn", State: BriefingStateActive, Urgency: "action",
		CreatedAt: nowISO, UpdatedAt: nowISO,
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	_ = st.LinkBriefingTopic(brief.ID, legacyTop.ID)

	if _, err := st.db.Exec(
		`INSERT INTO assistant_digests(id, category, subject, suggested_channel, title, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"dg-keep-1", "github", "org/repo#2", ch.ID, "Keep this digest", nowISO, nowISO,
	); err != nil {
		t.Fatal(err)
	}
	userRule, err := st.UpsertTriageRule(TriageRule{
		ID: "user-keep-rule", Name: "Keep My Rule", Enabled: true, Origin: TriageRuleOriginUser,
		MatchExpr: `subject == "org/repo#2"`, Action: TriageRuleActionSurfaceBriefing,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed a legacy builtin rule & delete v4 meta marker to simulate pre-cutover DB upgrade.
	if _, err := st.db.Exec(
		`INSERT INTO assistant_triage_rules(id, position, name, enabled, origin, match_expr, action, action_params_json, reason, expires_at, hit_count, last_hit_at, created_at, updated_at)
		 VALUES ('builtin-agent-unowned-briefing', 25, 'Legacy Builtin', 1, 'builtin', 'type == "agent.watch"', 'surface_briefing', '{}', 'legacy', '', 0, '', '2026-12-16T00:00:00Z', '2026-12-16T00:00:00Z')`,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`DELETE FROM assistant_meta WHERE key = ?`, metaKeySchemaV4TopicRearch); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`DELETE FROM assistant_meta WHERE key = ?`, metaKeyClearBuiltinTriageRules); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore after v4 reset failed: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	if _, err := reopened.GetTopic(legacyTop.ID); err == nil {
		t.Fatalf("expected legacy topic %s dropped on v4 cutover", legacyTop.ID)
	}
	for _, check := range []struct {
		name  string
		query string
	}{
		{"topic messages", `SELECT COUNT(*) FROM assistant_messages WHERE topic_id != ''`},
		{"topic keys", `SELECT COUNT(*) FROM assistant_topic_keys`},
		{"session owners", `SELECT COUNT(*) FROM assistant_session_owners`},
		{"briefing topics", `SELECT COUNT(*) FROM assistant_briefing_topics`},
		{"topic runs", `SELECT COUNT(*) FROM assistant_runs WHERE topic_id != ''`},
		{"topic run steps", `SELECT COUNT(*) FROM assistant_run_steps WHERE run_id = 'run-legacy-1'`},
		{"topic sandbox files", `SELECT COUNT(*) FROM assistant_sandbox_files WHERE topic_id != ''`},
	} {
		var cnt int
		if err := reopened.db.QueryRow(check.query).Scan(&cnt); err != nil || cnt != 0 {
			t.Fatalf("expected 0 %s after v4 cutover, got cnt=%d err=%v", check.name, cnt, err)
		}
	}

	// Non-topic tables & #events logs survive intact.
	if gotCh, err := reopened.GetChannel("work"); err != nil || gotCh == nil {
		t.Fatalf("expected #work channel preserved, got %+v err=%v", gotCh, err)
	}
	if gotBrief, err := reopened.GetBriefingItem(brief.ID); err != nil || gotBrief == nil {
		t.Fatalf("expected briefing preserved, got %+v err=%v", gotBrief, err)
	}
	var dgCount int
	if err := reopened.db.QueryRow(`SELECT COUNT(*) FROM assistant_digests WHERE id = 'dg-keep-1'`).Scan(&dgCount); err != nil || dgCount != 1 {
		t.Fatalf("expected digest preserved, got cnt=%d err=%v", dgCount, err)
	}
	if gotEv, err := reopened.GetMessageByID(evMsg.ID); err != nil || gotEv == nil {
		t.Fatalf("expected #events log preserved, got %+v err=%v", gotEv, err)
	}
	rules, err := reopened.ListTriageRules()
	if err != nil {
		t.Fatal(err)
	}
	var sawUser, sawBuiltin bool
	for _, r := range rules {
		if r.ID == userRule.ID {
			sawUser = true
		}
		if r.ID == "builtin-agent-unowned-briefing" {
			sawBuiltin = true
		}
	}
	if !sawUser || sawBuiltin {
		t.Fatalf("expected user rule (%v) preserved and zero builtin rules (%v)", sawUser, sawBuiltin)
	}
}

func TestNormalizeNarrowTopicKey(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw      string
		wantKey  string
		wantKind string
		wantOK   bool
	}{
		{raw: "github:org/repo#123", wantKey: "github:org/repo#123", wantKind: "github", wantOK: true},
		{raw: "github:org/repo@main", wantKey: "github:org/repo@main", wantKind: "github", wantOK: true},
		{raw: "agent:Mac:Claude:abc", wantKey: "agent:mac:claude:abc", wantKind: "agent", wantOK: true},
		{raw: "slack:work:C123:1700.1", wantKey: "slack:work:c123:1700.1", wantKind: "slack", wantOK: true},
		{raw: "dm:slack:work:D1", wantKey: "dm:slack:work:d1", wantKind: "dm", wantOK: true},
		{raw: "gmail:work:thr1", wantKey: "gmail:work:thr1", wantKind: "gmail", wantOK: true},
		{raw: "calendar:work:ev1", wantKey: "calendar:work:ev1", wantKind: "calendar", wantOK: true},
		{raw: "infra:default:node-1", wantKey: "infra:default:node-1", wantKind: "infra", wantOK: true},
		{raw: "infra:node-1", wantOK: false},
		{raw: "github:org/repo", wantOK: false},
		{raw: "slack:work:C123", wantOK: false},
		{raw: "slack", wantOK: false},
		{raw: "general", wantOK: false},
		{raw: "agent", wantOK: false},
		{raw: "   ", wantOK: false},
	}
	for _, tc := range cases {
		gotKey, gotKind, gotOK := normalizeNarrowTopicKey(tc.raw)
		if gotOK != tc.wantOK || gotKey != tc.wantKey || gotKind != tc.wantKind {
			t.Fatalf("normalizeNarrowTopicKey(%q) = (%q, %q, %v), want (%q, %q, %v)",
				tc.raw, gotKey, gotKind, gotOK, tc.wantKey, tc.wantKind, tc.wantOK)
		}
	}
}

func TestZeroDeadTopicRevivalAndContinuationTopics(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	ch, err := eng.store.GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	nowISO := formatTimerUTC(time.Now().UTC())

	closedDone, err := eng.store.CreateTopic(Topic{
		ChannelID:      ch.ID,
		ContextEpoch:   ch.ContextEpoch,
		Title:          "Fix Auth PR",
		Slug:           "fix-auth-pr",
		Status:         TopicStatusDone,
		Summary:        "Initial fix",
		ClosingSummary: "PR #123 merged safely",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.store.UpsertTopicKey(closedDone.ID, "github:org/repo#123"); err != nil {
		t.Fatal(err)
	}
	closedArchived, err := eng.store.CreateTopic(Topic{
		ChannelID:    ch.ID,
		ContextEpoch: ch.ContextEpoch,
		Title:        "Old Thread",
		Slug:         "old-thread",
		Status:       TopicStatusArchived,
		Summary:      "Archived context",
	})
	if err != nil {
		t.Fatal(err)
	}
	oldMsg, err := eng.store.AppendMessage(Message{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, TopicID: closedArchived.ID, Role: "assistant", Content: "Final archived answer",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-cont", Category: "github", ChannelID: ch.ID, Subject: "org/repo#123",
		Headline: "PR #123 follow-up", Severity: "info", State: BriefingStateActive, Urgency: "fyi",
		CreatedAt: nowISO, UpdatedAt: nowISO,
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	_ = eng.store.LinkBriefingTopic("br-cont", closedDone.ID)

	// 1. Router never selects closed topics as Topic, but exposes read-only Predecessor within 7 days.
	evRes := eng.RouteEventToOngoingTopic(events.Event{
		Type: "github.pr.comment", Subject: "github:org/repo#123",
	})
	if evRes.Topic != nil || evRes.Predecessor == nil || evRes.Predecessor.ID != closedDone.ID {
		t.Fatalf("expected nil Topic and Predecessor=%s from RouteEventToOngoingTopic, got %+v", closedDone.ID, evRes)
	}
	pktRes := eng.RouteDigestPacketToOngoingTopic(DigestPacket{
		Subject: "github:org/repo#123", TraceKey: "github:org/repo#123",
	}, "")
	if pktRes.Topic != nil || pktRes.Predecessor == nil || pktRes.Predecessor.ID != closedDone.ID {
		t.Fatalf("expected nil Topic and Predecessor=%s from RouteDigestPacketToOngoingTopic, got %+v", closedDone.ID, pktRes)
	}

	// 2. TouchTopic never reopens closed topics.
	if err := eng.store.TouchTopic(closedDone.ID, "ignored touch"); err != nil {
		t.Fatal(err)
	}
	if got, _ := eng.store.GetTopic(closedDone.ID); got.Status != TopicStatusDone {
		t.Fatalf("expected TouchTopic not to reopen done topic, got %+v", got)
	}

	// 3. UpdateTopic, ReassignMessageTopic, and MergeTopics return 409 on closed targets.
	ongoingStatus := TopicStatusOngoing
	_, updErr := eng.store.UpdateTopic(closedDone.ID, TopicPatch{Status: &ongoingStatus})
	assertHTTPConflict(t, updErr, "UpdateTopic closed->ongoing")

	openSrc, err := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Open Src", Status: TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	srcMsg, err := eng.store.AppendMessage(Message{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, TopicID: openSrc.ID, Role: "user", Content: "move me",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, reasErr := eng.ReassignMessageTopic(srcMsg.ID, closedDone.ID, false)
	assertHTTPConflict(t, reasErr, "ReassignMessageTopic onto closed topic")

	_, mergeErr := eng.store.MergeTopics(openSrc.ID, closedDone.ID)
	assertHTTPConflict(t, mergeErr, "MergeTopics into closed dst")

	// 4. Follow-ups targeting closed TopicID, $slug, or ReplyToID create continuation topics cleanly.
	_, evByID, err := eng.EnqueueUserMessageWithTopic(ch.ID, "recheck edge case", UserMessageOptions{TopicID: closedDone.ID})
	if err != nil {
		t.Fatal(err)
	}
	if evByID.TopicID == "" || evByID.TopicID == closedDone.ID {
		t.Fatalf("expected new continuation topic instead of closed %s, got %q", closedDone.ID, evByID.TopicID)
	}
	cont1, err := eng.store.GetTopic(evByID.TopicID)
	if err != nil || cont1.Status != TopicStatusOngoing || cont1.ContinuedFromTopicID != closedDone.ID {
		t.Fatalf("expected ongoing continuation topic from %s, got %+v err=%v", closedDone.ID, cont1, err)
	}
	if stillDone, _ := eng.store.GetTopic(closedDone.ID); stillDone.Status != TopicStatusDone {
		t.Fatalf("expected predecessor %s to remain done, got %+v", closedDone.ID, stillDone)
	}
	activeBriefs, _ := eng.store.ListActiveBriefingIDsForTopic(cont1.ID)
	if len(activeBriefs) != 1 || activeBriefs[0] != "br-cont" {
		t.Fatalf("expected continuation topic to inherit active briefing br-cont, got %+v", activeBriefs)
	}
	ctxBlock := eng.buildTurnContextBlock(*ch, "chat", turnOptions{TopicID: cont1.ID})
	if !strings.Contains(ctxBlock, `[Continued from closed topic "Fix Auth PR" ($fix-auth-pr`) || !strings.Contains(ctxBlock, "PR #123 merged safely") {
		t.Fatalf("expected read-only predecessor context injected, got %q", ctxBlock)
	}

	_, evBySlug, err := eng.EnqueueUserMessage(ch.ID, "$old-thread follow up via slug", "")
	if err != nil {
		t.Fatal(err)
	}
	cont2, _ := eng.store.GetTopic(evBySlug.TopicID)
	if cont2 == nil || cont2.ID == closedArchived.ID || cont2.ContinuedFromTopicID != closedArchived.ID {
		t.Fatalf("expected $old-thread follow-up to create continuation topic, got %+v", cont2)
	}
	_, evByReply, err := eng.EnqueueUserMessageWithTopic(ch.ID, "reply follow up", UserMessageOptions{ReplyToID: oldMsg.ID})
	if err != nil {
		t.Fatal(err)
	}
	cont3, _ := eng.store.GetTopic(evByReply.TopicID)
	if cont3 == nil || cont3.ID == closedArchived.ID || cont3.ContinuedFromTopicID != closedArchived.ID {
		t.Fatalf("expected reply_to_id follow-up to create continuation topic, got %+v", cont3)
	}
	if stillArch, _ := eng.store.GetTopic(closedArchived.ID); stillArch.Status != TopicStatusArchived {
		t.Fatalf("expected %s to remain archived, got %+v", closedArchived.ID, stillArch)
	}
}

func TestExplicitReopenChannelTopic(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	ch, err := eng.store.GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	nowISO := formatTimerUTC(time.Now().UTC())

	doneTop, err := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Done Work", Slug: "done-work", Status: TopicStatusDone, ClosedAt: nowISO,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-reopen", Category: "github", ChannelID: ch.ID, Subject: "org/repo#9",
		Headline: "Linked item", Severity: "info", State: BriefingStateActive, Urgency: "fyi",
		CreatedAt: nowISO, UpdatedAt: nowISO,
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	_ = eng.store.LinkBriefingTopic("br-reopen", doneTop.ID)

	reopened, err := eng.ReopenChannelTopic(t.Context(), doneTop.ID)
	if err != nil {
		t.Fatalf("ReopenChannelTopic failed: %v", err)
	}
	if reopened.Status != TopicStatusOngoing || reopened.ClosedAt != "" {
		t.Fatalf("expected ongoing topic with empty closed_at, got %+v", reopened)
	}
	brief, err := eng.store.GetBriefingItem("br-reopen")
	if err != nil || brief.State != BriefingStateInvestigating {
		t.Fatalf("expected linked active briefing moved to investigating, got %+v err=%v", brief, err)
	}

	evMsgs, err := eng.store.ListMessagesByTopic("events", "", 20)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	var sawNotice bool
	for _, m := range evMsgs {
		if strings.Contains(m.Content, "topic.reopened") && strings.Contains(m.Content, "$done-work") {
			sawNotice = true
			break
		}
	}
	if !sawNotice {
		t.Fatalf("expected topic.reopened notice in #events, got %+v", evMsgs)
	}

	archTop, err := eng.store.CreateTopic(Topic{
		ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Archived Work", Slug: "archived-work", Status: TopicStatusArchived, ClosedAt: nowISO,
	})
	if err != nil {
		t.Fatal(err)
	}
	reopenedArch, err := eng.ReopenChannelTopic(t.Context(), archTop.ID)
	if err != nil || reopenedArch.Status != TopicStatusOngoing {
		t.Fatalf("expected archived topic explicitly reopened to ongoing, got %+v err=%v", reopenedArch, err)
	}
}
