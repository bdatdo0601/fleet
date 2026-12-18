package assistant

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestSessionExclusiveOwnerInvariantAndBriefingResolveCleanup(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	ch, err := eng.store.GetChannel("general")
	if err != nil {
		t.Fatal(err)
	}
	nowISO := formatTimerUTC(time.Now().UTC())

	t1, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Topic One", Status: TopicStatusOngoing})
	t2, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Topic Two", Status: TopicStatusOngoing})
	closedTop, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Closed Top", Status: TopicStatusDone})
	b1, _ := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-own-1", Category: "agent", ChannelID: ch.ID, Subject: "mac:claude:s1",
		Headline: "Watching s1", Severity: "info", State: BriefingStateWatching, Urgency: "fyi",
		CreatedAt: nowISO, UpdatedAt: nowISO,
	}, "", "")
	bClosed, _ := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-closed-1", Category: "agent", ChannelID: ch.ID, Subject: "mac:claude:s2",
		Headline: "Closed card", Severity: "info", State: BriefingStateResolved, Urgency: "fyi",
		CreatedAt: nowISO, UpdatedAt: nowISO,
	}, "", "")

	sid := "mac:claude:s1"
	if got, _ := eng.store.GetSessionOwner(sid); got != nil {
		t.Fatalf("expected standalone session to have nil owner, got %+v", got)
	}

	assertHTTPConflict(t, eng.AttachSessionToTopic(sid, closedTop.ID, "test", false), "attach to closed topic")
	assertHTTPConflict(t, eng.AttachSessionToBriefing(sid, bClosed.ID, "test", false), "attach to resolved briefing")

	// Standalone -> Topic 1 -> Topic 2 (exclusive move).
	if err := eng.AttachSessionToTopic(sid, t1.ID, "user", false); err != nil {
		t.Fatal(err)
	}
	gotT1, _ := eng.store.GetTopic(t1.ID)
	if !slices.Contains(gotT1.ActiveSessions, sid) {
		t.Fatalf("expected %s in t1.ActiveSessions, got %+v", sid, gotT1.ActiveSessions)
	}

	if err := eng.AttachSessionToTopic(sid, t2.ID, "user", true); err != nil {
		t.Fatal(err)
	}
	gotT1, _ = eng.store.GetTopic(t1.ID)
	gotT2, _ := eng.store.GetTopic(t2.ID)
	if slices.Contains(gotT1.ActiveSessions, sid) {
		t.Fatalf("expected %s removed from t1 on exclusive transfer, got %+v", sid, gotT1.ActiveSessions)
	}
	if !slices.Contains(gotT2.ActiveSessions, sid) {
		t.Fatalf("expected %s attached to t2, got %+v", sid, gotT2.ActiveSessions)
	}

	// Move to Briefing 1 -> detached from Topic 2; ResolveBriefingItem detaches automatically.
	if err := eng.AttachSessionToBriefing(sid, b1.ID, "user", true); err != nil {
		t.Fatal(err)
	}
	gotT2, _ = eng.store.GetTopic(t2.ID)
	if slices.Contains(gotT2.ActiveSessions, sid) {
		t.Fatalf("expected %s removed from t2 when owned by b1, got %+v", sid, gotT2.ActiveSessions)
	}
	owner, _ := eng.store.GetSessionOwner(sid)
	if owner == nil || owner.OwnerKind != SessionOwnerKindBriefing || owner.OwnerID != b1.ID || !owner.ExplicitWatch {
		t.Fatalf("expected exclusive briefing owner %s, got %+v", b1.ID, owner)
	}

	if _, err := eng.store.ResolveBriefingItem(b1.ID, BriefingStateResolved, "user", "done", ""); err != nil {
		t.Fatal(err)
	}
	if afterResolve, _ := eng.store.GetSessionOwner(sid); afterResolve != nil {
		t.Fatalf("expected resolved briefing to detach direct session owner, got %+v", afterResolve)
	}

	// Re-attach then explicitly detach returns to standalone.
	if err := eng.AttachSessionToTopic(sid, t2.ID, "user", false); err != nil {
		t.Fatal(err)
	}
	if err := eng.DetachSessionOwner(sid); err != nil {
		t.Fatal(err)
	}
	if afterDetach, _ := eng.store.GetSessionOwner(sid); afterDetach != nil {
		t.Fatalf("expected standalone after DetachSessionOwner, got %+v", afterDetach)
	}
}

func TestPolicy1DemoteTopicSessionsOnClose(t *testing.T) {
	t.Parallel()
	deps := &opsReconcileDeps{
		fakeDeps: &fakeDeps{},
		listAgentsFn: func(_, _, _, _ string, _ bool) (any, error) {
			return []opsAgentSnapshot{
				{SessionID: "mac:claude:live-1", Device: "mac", Name: "live-1", State: "working"},
				{SessionID: "mac:claude:idle-explicit", Device: "mac", Name: "idle-explicit", State: "idle"},
				{SessionID: "mac:claude:idle-drop", Device: "mac", Name: "idle-drop", State: "idle"},
			}, nil
		},
	}
	eng := openInboxTestEngine(t, deps)
	ch, _ := eng.store.GetChannel("general")
	nowISO := formatTimerUTC(time.Now().UTC())
	doneStatus := TopicStatusDone

	// 1. Existing active linked Briefing absorbs live/watched sessions; idle non-explicit detaches and deletes default spawn watches.
	topWithBrief, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Demote To Linked", Status: TopicStatusOngoing})
	linkedBrief, _ := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-demote-target", Category: "agent", ChannelID: ch.ID, Subject: "mac:claude:live-1",
		Headline: "Active Card", Severity: "info", State: BriefingStateInvestigating, Urgency: "action",
		CreatedAt: nowISO, UpdatedAt: nowISO,
	}, "", "")
	_ = eng.store.LinkBriefingTopic(linkedBrief.ID, topWithBrief.ID)

	_ = eng.AttachSessionToTopic("mac:claude:live-1", topWithBrief.ID, "spawn", false)
	_ = eng.AttachSessionToTopic("mac:claude:idle-explicit", topWithBrief.ID, "watch", true)
	_ = eng.AttachSessionToTopic("mac:claude:idle-drop", topWithBrief.ID, "spawn", false)
	_, _ = deps.WatchAgent(AgentWatchRequest{ChannelID: ch.ID, TopicID: topWithBrief.ID, Target: "mac:claude:idle-drop", ExplicitEvents: new(false)})
	_, _ = deps.WatchAgent(AgentWatchRequest{ChannelID: ch.ID, TopicID: topWithBrief.ID, Target: "mac:claude:idle-explicit", ExplicitEvents: new(true)})

	if _, err := eng.UpdateChannelTopic(t.Context(), topWithBrief.ID, TopicPatch{Status: &doneStatus}); err != nil {
		t.Fatal(err)
	}
	if o, _ := eng.store.GetSessionOwner("mac:claude:live-1"); o == nil || o.OwnerKind != SessionOwnerKindBriefing || o.OwnerID != linkedBrief.ID {
		t.Fatalf("expected live session demoted to %s, got %+v", linkedBrief.ID, o)
	}
	if o, _ := eng.store.GetSessionOwner("mac:claude:idle-explicit"); o == nil || o.OwnerKind != SessionOwnerKindBriefing || o.OwnerID != linkedBrief.ID {
		t.Fatalf("expected explicit_watch session demoted to %s, got %+v", linkedBrief.ID, o)
	}
	if o, _ := eng.store.GetSessionOwner("mac:claude:idle-drop"); o != nil {
		t.Fatalf("expected idle non-explicit session detached, got %+v", o)
	}
	remWatches, _ := deps.ListWatches(ch.ID)
	for _, w := range remWatches {
		if w.TargetSession == "mac:claude:idle-drop" {
			t.Fatalf("expected default spawn watch deleted for idle-drop, got %+v", w)
		}
	}
	if !slices.ContainsFunc(remWatches, func(w AgentWatchInfo) bool { return w.TargetSession == "mac:claude:idle-explicit" }) {
		t.Fatalf("expected explicit watch kept for idle-explicit, got %+v", remWatches)
	}

	// 2. Closing a standalone Topic with a live session creates a watching Briefing when no linked Briefing exists.
	topNoBrief, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Standalone Live Topic", Status: TopicStatusOngoing})
	_ = eng.AttachSessionToTopic("mac:claude:live-1", topNoBrief.ID, "spawn", false)
	if _, err := eng.UpdateChannelTopic(t.Context(), topNoBrief.ID, TopicPatch{Status: &doneStatus}); err != nil {
		t.Fatal(err)
	}
	o2, _ := eng.store.GetSessionOwner("mac:claude:live-1")
	if o2 == nil || o2.OwnerKind != SessionOwnerKindBriefing {
		t.Fatalf("expected new watching briefing owner after closing standalone topic, got %+v", o2)
	}
	createdBrief, _ := eng.store.GetBriefingItem(o2.OwnerID)
	if createdBrief == nil || createdBrief.State != BriefingStateWatching {
		t.Fatalf("expected newly created briefing in watching state, got %+v", createdBrief)
	}

	// 3. Closing linked Topics from Briefing Done (allowCreateBriefing=false) never creates a new watching Briefing.
	topFromDone, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Briefing Linked Close", Status: TopicStatusOngoing})
	bClose, _ := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-close-no-create", Category: "agent", ChannelID: ch.ID, Subject: "mac:claude:live-2",
		Headline: "Close test", Severity: "info", State: BriefingStateInvestigating, Urgency: "action",
		CreatedAt: nowISO, UpdatedAt: nowISO,
	}, "", "")
	_ = eng.store.LinkBriefingTopic(bClose.ID, topFromDone.ID)
	_ = eng.AttachSessionToTopic("mac:claude:live-2", topFromDone.ID, "spawn", false)
	if _, err := eng.ExecuteDigestAction(t.Context(), bClose.ID, "done", ch.ID, "finished", 0, 0); err != nil {
		t.Fatal(err)
	}
	if o3, _ := eng.store.GetSessionOwner("mac:claude:live-2"); o3 != nil {
		t.Fatalf("expected no watching briefing created when closing from Briefing done, got %+v", o3)
	}
}

func TestBriefing1ToNTopicsAndSessionPromotion(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	ch, _ := eng.store.GetChannel("general")
	nowISO := formatTimerUTC(time.Now().UTC())

	brief, _ := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-1n-1", Category: "agent", ChannelID: ch.ID, Subject: "mac:claude:direct-1",
		Headline: "Multi-topic investigation", Severity: "warn", State: BriefingStateInvestigating, Urgency: "action",
		CreatedAt: nowISO, UpdatedAt: nowISO,
	}, "", "")
	t1, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Thread Alpha", Slug: "thread-alpha", Status: TopicStatusOngoing, NeedsUser: true})
	t2, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Thread Beta", Slug: "thread-beta", Status: TopicStatusOngoing})
	_ = eng.store.LinkBriefingTopic(brief.ID, t1.ID)
	_ = eng.store.LinkBriefingTopic(brief.ID, t2.ID)
	_ = eng.AttachSessionToBriefing("mac:claude:direct-1", brief.ID, "triage", true)
	_ = eng.AttachSessionToTopic("mac:claude:topic-1", t1.ID, "spawn", true)

	board, err := eng.GetLiveBriefingBoard(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	var gotBrief *BriefingItem
	for i := range board.Items {
		if board.Items[i].ID == brief.ID {
			gotBrief = &board.Items[i]
			break
		}
	}
	if gotBrief == nil || len(gotBrief.LinkedTopics) != 2 {
		t.Fatalf("expected Briefing with 2 linked topics, got %+v", gotBrief)
	}
	if len(gotBrief.AttachedSessions) != 2 {
		t.Fatalf("expected Briefing with direct + transitive topic sessions, got %+v", gotBrief.AttachedSessions)
	}
	var sawDirect, sawTopic bool
	for _, s := range gotBrief.AttachedSessions {
		if s.SessionID == "mac:claude:direct-1" && s.Source == "direct" {
			sawDirect = true
		}
		if s.SessionID == "mac:claude:topic-1" && s.Source == "topic" && s.TopicID == t1.ID && s.TopicSlug == t1.Slug {
			sawTopic = true
		}
	}
	if !sawDirect || !sawTopic {
		t.Fatalf("expected direct and transitive topic session metadata, got %+v", gotBrief.AttachedSessions)
	}

	// Closing both linked Topics never auto-resolves the Briefing and preserves closed Topic statuses on the Briefing.
	doneStatus := TopicStatusDone
	if _, err := eng.UpdateChannelTopic(t.Context(), t1.ID, TopicPatch{Status: &doneStatus}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.UpdateChannelTopic(t.Context(), t2.ID, TopicPatch{Status: &doneStatus}); err != nil {
		t.Fatal(err)
	}
	afterClose, _ := eng.store.GetBriefingItem(brief.ID)
	if afterClose == nil || !isLiveBriefingState(afterClose.State) || len(afterClose.LinkedTopics) != 2 {
		t.Fatalf("expected Briefing to stay live with both closed topics shown, got %+v", afterClose)
	}

	// Opening a new thread from the Briefing promotes direct Briefing sessions onto the opened Topic.
	res, err := eng.ExecuteDigestActionWithOptions(t.Context(), brief.ID, DigestActionOptions{
		Action: "open_thread", ChannelID: ch.ID, ForceNewTopic: true, Note: "Resume investigation",
	})
	if err != nil {
		t.Fatal(err)
	}
	openedTID, _ := res["topic_id"].(string)
	if openedTID == "" {
		t.Fatalf("expected opened topic_id, got %+v", res)
	}
	promotedOwner, _ := eng.store.GetSessionOwner("mac:claude:direct-1")
	if promotedOwner == nil || promotedOwner.OwnerKind != SessionOwnerKindTopic || promotedOwner.OwnerID != openedTID {
		t.Fatalf("expected direct Briefing session promoted to topic %s, got %+v", openedTID, promotedOwner)
	}
}

func TestPolicy2SessionEventRoutingAndRegressions(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	ch, _ := eng.store.GetChannel("general")
	nowISO := formatTimerUTC(time.Now().UTC())

	// 1. Unowned session events (agent.handoff, agent.watch, agent.waiting_dwell) route to Briefing & attach unowned session.
	for i, evType := range []string{"agent.handoff", "agent.watch", "agent.waiting_dwell"} {
		sid := "mac:claude:unowned-" + string(rune('a'+i))
		payload := map[string]any{"origin_trusted": true, "session_id": sid, "new_state": "waiting_permission", "status": "ready", "message": "need input"}
		if evType == "agent.waiting_dwell" {
			payload["state"] = "waiting_permission"
		}
		eng.HandleBusEvent(t.Context(), events.Event{
			ID: int64(2100 + i), Type: evType, Severity: "warn", Source: "agents", Subject: sid, ChannelHint: ch.ID,
			Title: evType + " for " + sid, Summary: "Needs attention", Payload: payload,
		})
		eng.RunTriageSweep(t.Context(), time.Now().UTC(), TriageSweepOptions{Mode: "sweep", Force: true})
		owner, _ := eng.store.GetSessionOwner(sid)
		if owner == nil || owner.OwnerKind != SessionOwnerKindBriefing {
			t.Fatalf("%s on unowned session expected briefing owner, got %+v", evType, owner)
		}
		if inbox, _ := eng.store.ListInbox("queued", 10); len(inbox) != 0 {
			t.Fatalf("%s without active topic must not escalate to Topic/inbox, got %+v", evType, inbox)
		}
	}

	// 2. Briefing-owned session cannot bypass into an unrelated ongoing Topic (Policy #2), while topic-owned routes into topic:<T>.
	unrelatedTop, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Unrelated Topic", Status: TopicStatusOngoing})
	_ = eng.store.UpsertTopicKey(unrelatedTop.ID, "agent:mac:claude:unowned-a")
	routeRes := eng.RouteDigestPacketToOngoingTopic(DigestPacket{SessionID: "mac:claude:unowned-a"}, "")
	if routeRes.Topic != nil || routeRes.Reason != "session_owned_by_briefing" {
		t.Fatalf("expected briefing-owned session blocked from unrelated topic, got %+v", routeRes)
	}

	ownedTop, _ := eng.store.CreateTopic(Topic{ChannelID: ch.ID, ContextEpoch: ch.ContextEpoch, Title: "Owned Agent Work", Status: TopicStatusOngoing})
	_ = eng.AttachSessionToTopic("mac:claude:owned-1", ownedTop.ID, "test", true)
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 2201, Type: "agent.handoff", Severity: "info", Source: "agents", Subject: "mac:claude:owned-1", ChannelHint: ch.ID,
		Payload: map[string]any{"origin_trusted": true, "session_id": "mac:claude:owned-1", "status": "ready", "message": "PR ready"},
	})
	eng.RunTriageSweep(t.Context(), time.Now().UTC(), TriageSweepOptions{Mode: "sweep", Force: true})
	if inbox, _ := eng.store.ListInbox("queued", 10); len(inbox) != 1 || inbox[0].TopicID != ownedTop.ID {
		t.Fatalf("expected active-topic handoff routed to %s, got %+v", ownedTop.ID, inbox)
	}

	// 3. Silent agent.handoff progress updates owned Topic or live Briefing (or explicit briefing_id) and drops unowned as noise.
	briefProg, _ := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-prog-1", Category: "agent", ChannelID: ch.ID, Subject: "mac:claude:prog-brief",
		Headline: "Prog Card", Severity: "info", State: BriefingStateWatching, Urgency: "fyi",
		CreatedAt: nowISO, UpdatedAt: nowISO,
	}, "", "")
	_ = eng.AttachSessionToBriefing("mac:claude:prog-brief", briefProg.ID, "test", false)
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 2301, Type: "agent.handoff", Severity: "info", Source: "agents", Subject: "mac:claude:owned-1",
		Payload: map[string]any{"origin_trusted": true, "session_id": "mac:claude:owned-1", "name": "worker", "status": "progress", "message": "Running integration tests"},
	})
	topMsgs, _ := eng.store.ListMessagesByTopic(ch.ID, ownedTop.ID, 10)
	if !slices.ContainsFunc(topMsgs, func(m Message) bool {
		return m.Source == "agent_progress" && strings.Contains(m.Content, "Running integration tests")
	}) {
		t.Fatalf("expected silent agent_progress message on owned topic, got %+v", topMsgs)
	}
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 2302, Type: "agent.handoff", Severity: "info", Source: "agents", Subject: "mac:claude:prog-brief",
		Payload: map[string]any{"origin_trusted": true, "session_id": "mac:claude:prog-brief", "status": "progress", "message": "Lint clean, deploying"},
	})
	if bAfter, _ := eng.store.GetBriefingItem(briefProg.ID); bAfter == nil || bAfter.LiveStatus != "Lint clean, deploying" {
		t.Fatalf("expected briefing live_status updated silently, got %+v", bAfter)
	}
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 2303, Type: "agent.handoff", Severity: "info", Source: "agents", Subject: "mac:claude:standalone-prog",
		Payload: map[string]any{"origin_trusted": true, "session_id": "mac:claude:standalone-prog", "status": "progress", "message": "Background build"},
	})
	allDigests, _ := eng.store.ListDigestPacketsPage(DigestListOptions{Limit: 20})
	if slices.ContainsFunc(allDigests.Items, func(d DigestPacket) bool { return d.Subject == "mac:claude:standalone-prog" }) {
		t.Fatalf("expected unowned progress handoff dropped without digest/wake, got %+v", allDigests.Items)
	}

	// 4. Regression #257 & #258: working <-> waiting_process never resolves agent Briefings; direct fast-path stays topicless.
	needInputBrief, _ := eng.store.CreateBriefingItem(BriefingItem{
		ID: "br-257", Category: "agent", ChannelID: ch.ID, Subject: "mac:claude:w-257", TraceKey: "agent:mac:claude:w-257",
		Headline: "Approval needed", Severity: "warn", State: BriefingStateNeedsInput, Urgency: "action",
		CreatedAt: nowISO, UpdatedAt: nowISO,
	}, "", "")
	eng.HandleBusEvent(t.Context(), agentTransition(2401, "mac:claude:w-257", "working", "waiting_process", ""))
	eng.HandleBusEvent(t.Context(), agentTransition(2402, "mac:claude:w-257", "waiting_process", "working", ""))
	if b257, _ := eng.store.GetBriefingItem(needInputBrief.ID); b257 == nil || b257.State != BriefingStateNeedsInput {
		t.Fatalf("#257: working <-> waiting_process must not resolve needs_input briefing, got %+v", b257)
	}
	eng.HandleBusEvent(t.Context(), agentTransition(2403, "mac:claude:w-257", "waiting_question", "working", ""))
	if b257, _ := eng.store.GetBriefingItem(needInputBrief.ID); b257 == nil || b257.State != BriefingStateResolved {
		t.Fatalf("#257: waiting_question -> working should resolve needs_input briefing, got %+v", b257)
	}

	fpRes, fpErr := eng.ExecuteComposerFastPath(t.Context(), ComposerFastPathRequest{
		Channel: ch.ID, Kind: "follow_up_peer", PeerSessionID: "mac:claude:direct-peer", Content: "check status",
	})
	if fpErr != nil || !fpRes.Handled || fpRes.TopicID != "" {
		t.Fatalf("#258: direct follow_up_peer without TopicID must stay topicless, got res=%+v err=%v", fpRes, fpErr)
	}
}
