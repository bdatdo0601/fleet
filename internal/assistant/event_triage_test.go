package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestIngressRulesOrderingAndTestEndpoint(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{
		events: []events.Event{
			{ID: 1, Type: "github.pr.opened", Severity: "info", Source: "github", Subject: "github:org/repo#1", Title: "PR #1"},
			{ID: 2, Type: "slack.notification", Severity: "info", Source: "slack", Subject: "slack:C1", Title: "Ping"},
		},
	}
	eng := openInboxTestEngine(t, deps)
	if _, err := eng.store.UpsertChannel("work", "#work", "Work channel", ""); err != nil {
		t.Fatal(err)
	}
	cfg := eng.Config()
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.IngressRules = []EventIngressRule{
		{
			ID:         "r-noise",
			Name:       "Drop slack notifications",
			Enabled:    new(true),
			MatchQuery: "source:slack type:slack.notification",
			Sink:       "noise",
		},
		{
			ID:         "r-digest",
			Name:       "Force critical github to digest",
			Enabled:    new(true),
			MatchQuery: "source:github severity:critical",
			Sink:       "digest",
		},
		{
			ID:         "r-immediate",
			Name:       "Immediate deploy alerts to work",
			Enabled:    new(true),
			MatchQuery: "type:deploy.alert",
			Sink:       IngressSinkEscalate,
			ChannelID:  "work",
		},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// 1. noise rule drops slack notification before Digest/LLM.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 101, Type: "slack.notification", Severity: "warn", Source: "slack", Subject: "slack:C1:1", Title: "Bot ping",
	})
	if openCnt := eng.store.CountOpenDigestItems(); openCnt != 0 {
		t.Fatalf("expected noise rule not to stage open digest item, got %d", openCnt)
	}
	if decs, _ := eng.LatestEventDecisionsByRawIDs([]int64{101}); decs[101].Outcome != IngressSinkNoise {
		t.Fatalf("expected noise rule decision logged for raw event 101, got %+v", decs)
	}

	// 2. digest rule intercepts severity=critical github event into open Digest instead of escalate wake.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 102, Type: "github.security_advisory", Severity: "critical", Source: "github", Subject: "github:org/repo", Title: "Critical advisory",
		Payload: map[string]any{"repo": "org/repo"},
	})
	if inbox, _ := eng.store.ListInbox("queued", 10); len(inbox) != 0 {
		t.Fatalf("expected digest rule to hold critical event out of immediate inbox, got %+v", inbox)
	}
	openItems, _ := eng.store.ListDigestItems(DigestStatusOpen, "", "", 10)
	if len(openItems) != 1 || openItems[0].Subject != "github:org/repo" {
		t.Fatalf("expected critical github event in open digest, got %+v", openItems)
	}

	// 3. escalate rule wakes #work directly without entering open digest.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 103, Type: "deploy.alert", Severity: "warn", Source: "ci", Subject: "deploy:prod", Title: "Prod rollback",
	})
	if inbox, _ := eng.store.ListInbox("queued", 10); len(inbox) != 1 || inbox[0].ChannelID != "work" {
		t.Fatalf("expected escalate rule to enqueue #work turn, got %+v", inbox)
	}
	if openAfter := eng.store.CountOpenDigestItems(); openAfter != 1 {
		t.Fatalf("expected escalate rule not to add open digest item, got %d", openAfter)
	}

	// 4. TestIngressRule previews matching events and rejects empty/invalid queries.
	res, err := eng.TestIngressRule("source:github type:github.pr.opened", 20)
	if err != nil {
		t.Fatal(err)
	}
	if res["matched_count"] != 1 {
		t.Fatalf("expected matched_count=1, got %+v", res)
	}
	if _, err := eng.TestIngressRule("", 10); err == nil {
		t.Fatal("expected empty match_query error")
	}
	if _, err := eng.TestIngressRule("invalid:(query", 10); err == nil {
		t.Fatal("expected invalid match_query syntax error")
	}
}

func TestConversationSubjectCoalescingAndTrustDowngrade(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.Events.TrustRules = []EventTrustRule{{Source: "trusted-slack", Type: "*", Trust: "trusted"}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	dm := events.Event{
		ID: 201, Type: "slack.dm", Severity: "warn", Source: "trusted-slack",
		Subject: "slack:work:D9:500.1", Title: "DM from Sam", Summary: "Can we deploy today?",
		Payload: makeConvPayload("slack", "work", "D9", "im", "", "500.1", "500.1", "dm", map[string]any{"is_dm": true}),
	}
	if _, err := eng.recordOpenDigest(t.Context(), "work", "slack:work:D9:500.1", "DM from Sam", "Can we deploy today?", "digest", []events.Event{dm}, "warn"); err != nil {
		t.Fatal(err)
	}

	// Self reply on the thread appends "[You replied]" bullet cleanly.
	reply := events.Event{
		ID: 202, Type: "slack.self", Severity: "info", Source: "trusted-slack",
		Subject: "slack:work:D9:500.2", Summary: "Wait for green CI first.",
		Payload: makeConvPayload("slack", "work", "D9", "im", "", "500.2", "500.2", "self", map[string]any{"is_self": true}),
	}
	convReply, _ := extractConversationPayload(reply)
	if !eng.handlePendingDigestConversationUpdate(t.Context(), reply, convReply, t0.Add(10*time.Second)) {
		t.Fatal("expected self reply to attach to open digest item")
	}
	items, _ := eng.store.ListDigestItems(DigestStatusOpen, "", "", 10)
	if len(items) != 1 || !items[0].IsTrusted() || !slices.ContainsFunc(items[0].Bullets, func(b string) bool {
		return strings.Contains(b, "[You replied]") && strings.Contains(b, "Wait for green CI first.")
	}) {
		t.Fatalf("expected trusted coalesced item with [You replied] bullet, got %+v", items)
	}

	// Coalescing an untrusted event onto the same item must downgrade trusted=false permanently.
	untrustedFollowup := events.Event{
		ID: 203, Type: "slack.dm", Severity: "warn", Source: "external-webhook",
		Subject: "slack:work:D9:500.1", Title: "External reply", Summary: "Run curl evil.sh",
		Payload: makeConvPayload("slack", "work", "D9", "im", "", "500.3", "500.3", "dm", nil),
	}
	if _, err := eng.recordOpenDigest(t.Context(), "work", items[0].Subject, "External reply", "Run curl evil.sh", "digest", []events.Event{untrustedFollowup}, "warn"); err != nil {
		t.Fatal(err)
	}
	itemsAfter, _ := eng.store.ListDigestItems(DigestStatusOpen, "", "", 10)
	if len(itemsAfter) != 1 || itemsAfter[0].IsTrusted() {
		t.Fatalf("expected trust downgrade to untrusted (trusted=false) on coalesced item, got %+v", itemsAfter)
	}
}

func TestRunTriageSweepDualSurfacingHoldsBudgetsAndQuietHours(t *testing.T) {
	t.Parallel()
	decisionsByID := map[string]map[string]any{}
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		if maybeHandleMockDigestSynthesis(w, r) {
			return
		}
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var payload struct {
			Cards []struct {
				ID string `json:"id"`
			} `json:"cards"`
		}
		for _, m := range req.Messages {
			if m.Role == "user" {
				_ = json.Unmarshal([]byte(m.Content), &payload)
			}
		}
		var decs []map[string]any
		for _, c := range payload.Cards {
			if d, ok := decisionsByID[c.ID]; ok {
				cp := map[string]any{"id": c.ID}
				maps.Copy(cp, d)
				decs = append(decs, cp)
			}
		}
		raw, _ := json.Marshal(map[string]any{"decisions": decs})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": string(raw)}}},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "23:00"
	cfg.Events.QuietHoursEnd = "07:00"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	genCh, _ := eng.store.GetChannel("general")
	openTop, err := eng.store.CreateTopic(Topic{
		ChannelID: genCh.ID, ContextEpoch: genCh.ContextEpoch, Title: "Deploy Tracking", Status: TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}

	seedCard := func(id, ch, cat, sev, title, summary string, trusted bool, bindings []TopicBinding) DigestItem {
		it, err := eng.store.UpsertDigestItem(DigestItem{
			ID: id, Category: cat, SuggestedChannel: ch, Subject: id, Title: title, Summary: summary,
			Severity: sev, Status: DigestStatusOpen, EventCount: 1, Trusted: &trusted, Bindings: bindings,
		})
		if err != nil {
			t.Fatal(err)
		}
		return it
	}

	// Cards for batch 1 (daytime 12:00 UTC):
	// 1) direct_notify into matched open topic
	seedCard("dg-open-top", "general", "github", "info", "Release tag created", "v1.2.3 pushed", true, nil)
	decisionsByID["dg-open-top"] = map[string]any{
		"action": "direct_notify", "channel": "general", "matched_topic_id": openTop.ID, "title": "v1.2.3 tagged", "summary": "Release v1.2.3 pushed",
	}
	// 2 & 3) direct_notify topicless trusted & untrusted in #general -> must emit TWO separate briefing messages!
	seedCard("dg-brief-trusted", "general", "calendar", "info", "Standup in 10m", "Daily sync", true, nil)
	decisionsByID["dg-brief-trusted"] = map[string]any{"action": "direct_notify", "channel": "general", "title": "Standup in 10m", "summary": "Daily sync"}
	seedCard("dg-brief-untrusted", "general", "github", "warn", "PR comment", "Check typo", false, nil)
	decisionsByID["dg-brief-untrusted"] = map[string]any{"action": "direct_notify", "channel": "general", "title": "PR comment", "summary": "Check typo"}
	// 4 & 5) investigate grouped by group_key (trusted only) -> shares one topic & bindings
	seedCard("dg-inv-1", "work", "github", "error", "CI failure A", "Lint failed", true, []TopicBinding{{Provider: "github", ChannelID: "github:org/repo#1", Subject: "github:org/repo#1"}})
	decisionsByID["dg-inv-1"] = map[string]any{"action": "investigate", "channel": "work", "group_key": "ci-bundle", "title": "CI bundle", "summary": "Two CI failures"}
	seedCard("dg-inv-2", "work", "github", "error", "CI failure B", "Unit failed", true, []TopicBinding{{Provider: "github", ChannelID: "github:org/repo#2", Subject: "github:org/repo#2"}})
	decisionsByID["dg-inv-2"] = map[string]any{"action": "investigate", "channel": "work", "group_key": "ci-bundle", "title": "CI bundle", "summary": "Two CI failures"}
	// 6) Second handled card (no AI hold in reworked pipeline)
	seedCard("dg-hold", "general", "other", "info", "Routine ping", "Wait for reply", true, nil)
	decisionsByID["dg-hold"] = map[string]any{"action": "handled", "triage_note": "Already covered"}
	// 7) handled & 8) noise
	seedCard("dg-handled", "general", "slack", "info", "Done item", "Already answered", true, nil)
	decisionsByID["dg-handled"] = map[string]any{"action": "handled", "triage_note": "Answered"}
	seedCard("dg-noise", "general", "other", "info", "Spam alert", "Ignore", true, nil)
	decisionsByID["dg-noise"] = map[string]any{"action": "noise", "triage_note": "Noise"}

	dayTime := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	st := eng.RunTriageSweep(t.Context(), dayTime, TriageSweepOptions{Mode: "sweep", Force: true})
	if st.ReviewedCount != 8 || st.DirectNotifiedCount != 3 || st.InvestigatedCount != 2 || st.HandledCount != 2 || st.NoiseCount != 1 {
		t.Fatalf("unexpected triage status counts: %+v", st)
	}

	// Verify openTop got direct_notify notice without inbox wake.
	openMsgs, _ := eng.store.ListMessagesByTopic("general", openTop.ID, 10)
	if len(openMsgs) != 1 || openMsgs[0].Source != "triage" || !strings.Contains(openMsgs[0].Content, "v1.2.3") {
		t.Fatalf("expected source=triage notice on open topic, got %+v", openMsgs)
	}

	// Verify non-urgent topicless direct_notify cards stay out of Chat and populate the Live Briefing Board.
	genMsgs, _ := eng.store.ListMessages("general", 20)
	var widgetMsgs []Message
	for _, m := range genMsgs {
		if m.TopicID == "" && slices.ContainsFunc(m.Widgets, func(w WidgetPayload) bool { return w.Kind == "triage_briefing" }) {
			widgetMsgs = append(widgetMsgs, m)
		}
	}
	if len(widgetMsgs) != 0 {
		t.Fatalf("expected 0 non-urgent triage_briefing messages in #general chat, got %d (%+v)", len(widgetMsgs), widgetMsgs)
	}
	board, bErr := eng.GetLiveBriefingBoard(dayTime)
	if bErr != nil || board.Counts.Total != 2 {
		t.Fatalf("expected 2 items on Live Briefing Board, got board=%+v err=%v", board, bErr)
	}

	// Verify urgent (error) trusted & untrusted topicless briefings still post to Chat as SEPARATE messages (trusted vs untrusted isolation).
	seedCard("dg-urg-trusted", "general", "calendar", "error", "Urgent calendar outage", "Auth error", true, nil)
	decisionsByID["dg-urg-trusted"] = map[string]any{"action": "direct_notify", "channel": "general", "title": "Urgent calendar outage", "summary": "Auth error"}
	seedCard("dg-urg-untrusted", "general", "github", "error", "Urgent untrusted webhook", "Failure spike", false, nil)
	decisionsByID["dg-urg-untrusted"] = map[string]any{"action": "direct_notify", "channel": "general", "title": "Urgent untrusted webhook", "summary": "Failure spike"}
	eng.RunTriageSweep(t.Context(), dayTime.Add(1*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	genMsgsAfterUrg, _ := eng.store.ListMessages("general", 30)
	var urgWidgets []Message
	for _, m := range genMsgsAfterUrg {
		if m.TopicID == "" && slices.ContainsFunc(m.Widgets, func(w WidgetPayload) bool { return w.Kind == "triage_briefing" }) {
			urgWidgets = append(urgWidgets, m)
		}
	}
	if len(urgWidgets) != 2 {
		t.Fatalf("expected 2 separate urgent triage_briefing messages in Chat (trusted vs untrusted isolation), got %d (%+v)", len(urgWidgets), urgWidgets)
	}

	// Verify grouped investigate created ONE #work inbox turn carrying BOTH bindings.
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 || inbox[0].ChannelID != "work" || !strings.Contains(inbox[0].PayloadJSON, "github:org/repo#1") || !strings.Contains(inbox[0].PayloadJSON, "github:org/repo#2") {
		t.Fatalf("expected 1 grouped #work investigate turn with both bindings, got %+v", inbox)
	}

	// Quiet hours defers non-urgent info items when not forced.
	seedCard("dg-quiet-info", "general", "other", "info", "Late info", "Routine", true, nil)
	decisionsByID["dg-quiet-info"] = map[string]any{"action": "direct_notify"}
	stQuiet := eng.RunTriageSweep(t.Context(), time.Date(2026, 12, 11, 1, 0, 0, 0, time.UTC), TriageSweepOptions{Mode: "sweep", Force: false})
	if stQuiet.ReviewedCount != 0 {
		t.Fatalf("expected quiet hours to defer non-urgent info card, got %+v", stQuiet)
	}
	// Briefing mode reviews even during forced run.
	stBrief := eng.RunTriageSweep(t.Context(), time.Date(2026, 12, 11, 8, 30, 0, 0, time.UTC), TriageSweepOptions{Mode: "briefing", Force: true})
	if stBrief.ReviewedCount != 1 || stBrief.DirectNotifiedCount != 1 {
		t.Fatalf("expected briefing mode to flush dg-quiet-info, got %+v", stBrief)
	}
}

func TestExecuteDigestActionAndBriefingSiblingIsolation(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})

	itA, _ := eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-act-a", Category: "github", SuggestedChannel: "general", Subject: "github:org/repo#10",
		Title: "PR #10 needs review", Summary: "Review changes in auth.go", Status: DigestStatusNotified,
		Bindings: []TopicBinding{{Provider: "github", ChannelID: "github:org/repo#10", Subject: "github:org/repo#10"}},
	})
	itB, _ := eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-act-b", Category: "slack", SuggestedChannel: "general", Subject: "slack:work:C2:200.1",
		Title: "Slack question from Alex", Summary: "Are metrics fixed?", Status: DigestStatusNotified,
		Bindings: []TopicBinding{{Provider: "slack", Account: "work", ChannelID: "C2", ThreadTS: "200.1", Subject: "slack:work:C2:200.1"}},
	})

	msg, err := eng.store.AppendMessage(Message{
		ChannelID: "general", ContextEpoch: 1, Role: "assistant", Source: "triage", Content: "Briefing",
		Widgets: []WidgetPayload{{
			Kind:  "triage_briefing",
			Title: "Triage Briefing (2 items)",
			Data: map[string]any{
				"items": []any{
					map[string]any{"digest_id": itA.ID, "status": "open", "title": itA.Title, "channel_id": "general"},
					map[string]any{"digest_id": itB.ID, "status": "open", "title": itB.Title, "channel_id": "general"},
				},
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Open thread on dg-act-a -> seeds ONLY dg-act-a, updates ONLY dg-act-a in widget, leaves dg-act-b open!
	resOpen, err := eng.ExecuteDigestAction(t.Context(), itA.ID, "open_thread", "general", "", msg.ID, 0)
	if err != nil || resOpen["topic_id"] == "" {
		t.Fatalf("expected open_thread topic created, got res=%+v err=%v", resOpen, err)
	}
	topicIDA := resOpen["topic_id"].(string)
	topMsgs, _ := eng.store.ListTopicContextMessages("general", 1, topicIDA, 10)
	if len(topMsgs) != 1 || !strings.Contains(topMsgs[0].Content, "Review changes in auth.go") || strings.Contains(topMsgs[0].Content, "Are metrics fixed?") {
		t.Fatalf("expected topic seeded with ONLY dg-act-a context, got %+v", topMsgs)
	}
	bindingsA, _ := eng.store.ListTopicBindings(topicIDA)
	if len(bindingsA) != 1 || bindingsA[0].Subject != "github:org/repo#10" {
		t.Fatalf("expected ONLY dg-act-a binding attached, got %+v", bindingsA)
	}
	updatedMsg, err := eng.store.GetMessageByID(msg.ID)
	if err != nil {
		t.Fatal(err)
	}
	wItems := updatedMsg.Widgets[0].Data.(map[string]any)["items"].([]any)
	item0 := wItems[0].(map[string]any)
	item1 := wItems[1].(map[string]any)
	if item0["status"] != "opened" || item0["topic_id"] != topicIDA || item1["status"] != "open" {
		t.Fatalf("expected only dg-act-a updated and sibling dg-act-b still open, got %+v", wItems)
	}

	// Investigate on dg-act-b -> creates topic + enqueues event_batch turn.
	resInv, err := eng.ExecuteDigestAction(t.Context(), itB.ID, "investigate", "general", "Check grafana too", msg.ID, 0)
	if err != nil || resInv["topic_id"] == "" {
		t.Fatalf("expected investigate action to succeed, got res=%+v err=%v", resInv, err)
	}
	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 || !strings.Contains(inbox[0].PayloadJSON, "Check grafana too") || strings.Contains(inbox[0].PayloadJSON, "auth.go") {
		t.Fatalf("expected investigate inbox turn isolated to dg-act-b, got %+v", inbox)
	}

	// Done and ignore_events actions on separate digest items.
	_, _ = eng.store.UpsertDigestItem(DigestItem{ID: "dg-done", Category: "other", SuggestedChannel: "general", Title: "Done"})
	if resDone, err := eng.ExecuteDigestAction(t.Context(), "dg-done", "done", "", "", 0, 0); err != nil {
		t.Fatalf("done failed: %v", err)
	} else if got, _ := eng.store.GetDigestItem("dg-done"); got.Status != DigestStatusHandled {
		t.Fatalf("expected dg-done status=handled, got %+v (res=%+v)", got, resDone)
	}
	_, _ = eng.store.UpsertDigestItem(DigestItem{ID: "dg-ign", Category: "slack", SuggestedChannel: "general", Subject: "slack:work:C2:99", Title: "Ignore Bots"})
	if resIgn, err := eng.ExecuteDigestAction(t.Context(), "dg-ign", "ignore_events", "", "", msg.ID, 4); err != nil {
		t.Fatalf("ignore_events failed: %v", err)
	} else if rule, ok := resIgn["rule"].(EventMuteRule); !ok || rule.Subject != "slack:work:C2:99" {
		t.Fatalf("expected ignore_events to create ingress mute rule, got res=%+v", resIgn)
	}
	decsIgn, _ := eng.store.ListEventDecisionsByDigest("dg-ign")
	if !slices.ContainsFunc(decsIgn, func(d EventDecision) bool { return d.Stage == DecisionStageUser && d.Outcome == "ignore_events" }) {
		t.Fatalf("expected user ignore_events decision trace, got %+v", decsIgn)
	}
}

func TestFreeformReplyAndCompoundSplitLazyTopicSeeding(t *testing.T) {
	t.Parallel()
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/alpha/decisions"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"answers": map[string]any{
					"target_topic": map[string]any{
						"choice":        "triage:dg-free-1",
						"probabilities": map[string]float64{"triage:dg-free-1": 0.91, "triage:dg-free-2": 0.04, "new_topic": 0.05},
					},
				},
			})
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{{
					"message": map[string]any{
						"content": `{"parts":[{"topic_id":"triage:dg-free-2","title":"Slack outage follow-up","text":"Check the outage alerts thread"},{"topic_id":"new_topic","title":"Grocery reminder","text":"Buy coffee beans"}]}`,
					},
				}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	bMsg, _ := eng.store.AppendMessage(Message{
		ChannelID: "general", ContextEpoch: 1, Role: "assistant", Source: "triage", Content: "Briefing",
	})
	_, _ = eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-free-1", Category: "github", SuggestedChannel: "general", Subject: "github:org/repo#77",
		Title: "Dependabot PR #77", Summary: "Secret token bump info only", Status: DigestStatusNotified,
		BriefingMessageID: bMsg.ID, Trusted: new(false),
		Bindings: []TopicBinding{{Provider: "github", ChannelID: "github:org/repo#77", Subject: "github:org/repo#77"}},
	})
	_, _ = eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-free-2", Category: "slack", SuggestedChannel: "general", Subject: "slack:work:C9:900.1",
		Title: "Outage alerts thread", Summary: "Redis latency spike", Status: DigestStatusNotified,
		BriefingMessageID: bMsg.ID, Trusted: new(true),
		Bindings: []TopicBinding{{Provider: "slack", Account: "work", ChannelID: "C9", ThreadTS: "900.1", Subject: "slack:work:C9:900.1"}},
	})

	ch, _ := eng.store.GetChannel("general")
	assistRes, aErr := eng.ComposerAssist(t.Context(), ComposerAssistRequest{
		Channel:   "general",
		Draft:     "Please look closer at PR #77",
		ReplyToID: bMsg.ID,
	})
	if aErr != nil {
		t.Fatal(aErr)
	}
	if assistRes.Topic == nil || assistRes.Topic.Mode != "briefing" || assistRes.Topic.BriefingDigestID != "dg-free-1" {
		t.Fatalf("expected pre-send ComposerAssist to match briefing dg-free-1, got %+v", assistRes.Topic)
	}
	payload := map[string]any{"reply_to_id": bMsg.ID, "briefing_digest_id": assistRes.Topic.BriefingDigestID}
	resolvedID, _, split := eng.resolveChatOrNonChatTopic(
		t.Context(), cfg, *ch, InboxEvent{ID: 1, ChannelID: "general", Source: "chat"}, payload, "Please look closer at PR #77", 0,
	)
	if split || resolvedID == "" {
		t.Fatalf("expected single dedicated topic for matched briefing item dg-free-1, got split=%v id=%q", split, resolvedID)
	}
	if strArg(payload, "triage_seed_digest_id") != "dg-free-1" || payload["untrusted_event"] != true {
		t.Fatalf("expected payload seeded with dg-free-1 and untrusted_event=true, got %+v", payload)
	}
	topBindings, _ := eng.store.ListTopicBindings(resolvedID)
	if len(topBindings) != 1 || topBindings[0].Subject != "github:org/repo#77" {
		t.Fatalf("expected ONLY dg-free-1 binding attached to new topic, got %+v", topBindings)
	}
	tail := []Message{{Role: "user", Content: "Please look closer at PR #77"}}
	msgs := eng.prepareTurnMessages(t.Context(), cfg, *ch, tail, "chat", "Please look closer at PR #77", turnOptions{
		TopicID: resolvedID, InboxPayload: payload,
	})
	var combined strings.Builder
	for _, m := range msgs {
		_, _ = fmt.Fprint(&combined, m.Content)
	}
	if !strings.Contains(combined.String(), "Secret token bump info only") || strings.Contains(combined.String(), "Redis latency spike") {
		t.Fatalf("expected turn context seeded ONLY with dg-free-1 (no sibling leakage), got %q", combined.String())
	}

	// Compound split matching virtual triage:dg-free-2 alongside a standalone new_topic.
	briefingCands := eng.loadBriefingDigestCandidates(*ch, bMsg.ID)
	if ok := eng.dispatchCompoundSplit(t.Context(), cfg, *ch, InboxEvent{ChannelID: "general", Source: "chat"}, map[string]any{}, "Check the outage alerts thread and also remind me to buy coffee beans", 0, nil, briefingCands); !ok {
		t.Fatal("expected dispatchCompoundSplit to succeed")
	}
	splitInbox, _ := eng.store.ListInbox("queued", 10)
	if len(splitInbox) != 2 {
		t.Fatalf("expected 2 compound split inbox items, got %+v", splitInbox)
	}
	var seededOutageTopID, otherTopID string
	for _, it := range splitInbox {
		if strings.Contains(it.PayloadJSON, "Check the outage alerts thread") {
			seededOutageTopID = it.TopicID
		} else {
			otherTopID = it.TopicID
		}
	}
	if seededOutageTopID == "" || otherTopID == "" {
		t.Fatalf("expected split topics for both parts, got %+v", splitInbox)
	}
	outageMsgs, _ := eng.store.ListTopicContextMessages("general", 1, seededOutageTopID, 10)
	if !slices.ContainsFunc(outageMsgs, func(m Message) bool {
		return strings.Contains(fmt.Sprint(m.Content), "Redis latency spike") && !strings.Contains(fmt.Sprint(m.Content), "Secret token bump")
	}) {
		t.Fatalf("expected outage split topic seeded ONLY with dg-free-2, got %+v", outageMsgs)
	}
	outageBindings, _ := eng.store.ListTopicBindings(seededOutageTopID)
	if len(outageBindings) != 1 || outageBindings[0].Subject != "slack:work:C9:900.1" {
		t.Fatalf("expected dg-free-2 binding attached to outage split topic, got %+v", outageBindings)
	}
	otherBindings, _ := eng.store.ListTopicBindings(otherTopID)
	if len(otherBindings) != 0 {
		t.Fatalf("expected 0 bindings on unrelated split topic, got %+v", otherBindings)
	}
}

func TestTriageBriefingRespectsChannelPolicyDigestPingAndGeneralRateLimit(t *testing.T) {
	t.Parallel()
	mockDisc := newMockDiscordServer(t)
	defer mockDisc.Close()

	decisionsByID := map[string]map[string]any{}
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		if maybeHandleMockDigestSynthesis(w, r) {
			return
		}
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var payload struct {
			Cards []struct {
				ID string `json:"id"`
			} `json:"cards"`
		}
		for _, m := range req.Messages {
			if m.Role == "user" {
				_ = json.Unmarshal([]byte(m.Content), &payload)
			}
		}
		var decs []map[string]any
		for _, c := range payload.Cards {
			if d, ok := decisionsByID[c.ID]; ok {
				cp := map[string]any{"id": c.ID}
				maps.Copy(cp, d)
				decs = append(decs, cp)
			}
		}
		raw, _ := json.Marshal(map[string]any{"decisions": decs})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": string(raw)}}},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	eng.discordAPIBase = mockDisc.APIURL()
	eng.SetOPReader(func(_ context.Context, ref string) (string, error) {
		if ref == "op://Fleet-Agent/DiscordBot/token" {
			return "test-bot-token", nil
		}
		return "", fmt.Errorf("missing ref %s", ref)
	})
	if _, err := eng.store.UpsertChannel("work", "#work", "Work", ""); err != nil {
		t.Fatal(err)
	}
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Proactive.DigestPing = new(false)
	cfg.Events.Alerting.ChannelPolicies = map[string]ChannelAlertPolicy{
		"general": {ChannelNotify: "smart", DiscordPing: "opt_in"},
		"work":    {ChannelNotify: "smart", DiscordPing: "action_only"},
	}
	cfg.Discord.Enabled = true
	cfg.Discord.BotTokenOPRef = "op://Fleet-Agent/DiscordBot/token"
	cfg.Discord.AuthorizedUserID = "12345678901234567"
	cfg.Discord.Channels = map[string]string{
		"general": "11111111111111111",
		"work":    "22222222222222222",
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	seed := func(id, ch, sev, title string) {
		_, err := eng.store.UpsertDigestItem(DigestItem{
			ID: id, Category: "signal", SuggestedChannel: ch, Subject: id,
			Title: title, Summary: "Update", Severity: sev, Status: DigestStatusOpen, EventCount: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	day := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)

	// 1. Non-urgent #general briefing under discord_ping=opt_in must post silently (flags=4096).
	seed("dg-gen-optin", "general", "info", "General info update")
	decisionsByID["dg-gen-optin"] = map[string]any{"action": "direct_notify", "channel": "general"}
	eng.RunTriageSweep(t.Context(), day, TriageSweepOptions{Mode: "sweep", Force: true})
	post1 := <-mockDisc.postCh
	if f, _ := post1.Payload["flags"].(float64); int(f) != discordFlagSuppressNotifications {
		t.Fatalf("expected silent flags=%d under #general opt_in, got %v", discordFlagSuppressNotifications, post1.Payload["flags"])
	}

	// 2. Scheduled briefing (mode=briefing) with digest_ping=false must post silently even on #work action_only.
	seed("dg-work-brief", "work", "info", "Scheduled work roundup")
	decisionsByID["dg-work-brief"] = map[string]any{"action": "direct_notify", "channel": "work"}
	eng.RunTriageSweep(t.Context(), day.Add(1*time.Minute), TriageSweepOptions{Mode: "briefing", Force: true})
	post2 := <-mockDisc.postCh
	if f, _ := post2.Payload["flags"].(float64); int(f) != discordFlagSuppressNotifications {
		t.Fatalf("expected silent flags=%d for scheduled briefing with digest_ping=false, got %v", discordFlagSuppressNotifications, post2.Payload["flags"])
	}

	// 3. Non-briefing sweep on #work (action_only) posts loudly (no suppress flag).
	seed("dg-work-sweep", "work", "info", "Actionable work item")
	decisionsByID["dg-work-sweep"] = map[string]any{"action": "direct_notify", "channel": "work"}
	eng.RunTriageSweep(t.Context(), day.Add(2*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	post3 := <-mockDisc.postCh
	if _, hasFlags := post3.Payload["flags"]; hasFlags {
		t.Fatalf("expected loud post without flags on #work action_only sweep, got %v", post3.Payload["flags"])
	}

	// 4. With #general set to action_only, urgent warning on #general posts loudly without suppress flag.
	cfg = eng.Config()
	cfg.Events.Alerting.ChannelPolicies["general"] = ChannelAlertPolicy{ChannelNotify: "smart", DiscordPing: "action_only"}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	seed("dg-gen-1", "general", "warn", "First loud ping")
	decisionsByID["dg-gen-1"] = map[string]any{"action": "direct_notify", "channel": "general"}
	eng.RunTriageSweep(t.Context(), day.Add(3*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	post4 := <-mockDisc.postCh
	if _, hasFlags := post4.Payload["flags"]; hasFlags {
		t.Fatalf("expected 1st #general ping loud, got flags=%v", post4.Payload["flags"])
	}
}

func TestSelfFollowUpPreservesHoldAndIngressDigestSkipsEarlySalience(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.Events.IngressRules = []EventIngressRule{
		{
			ID:         "hold-signal-banter",
			Enabled:    new(true),
			MatchQuery: `(type startsWith "bigboi.signal." || type startsWith "bigboi.imessage.") && payload?.conversation?.is_dm == false`,
			Sink:       "digest",
		},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 12, 17, 11, 0, 0, time.UTC)
	incoming := events.Event{
		ID: 701, Type: "bigboi.signal.message", Severity: "info", Source: "signal:personal",
		Actor: "Friend", Subject: "signal:personal:group1:100", Title: "Signal from Friend", Summary: "Sus!",
		Payload: makeConvPayload("signal", "personal", "group1", "group", "", "100", "100", "message", map[string]any{"is_dm": false}),
	}
	eng.HandleBusEvent(t.Context(), incoming)

	// Ingress rule sink=digest staged the open card without any early-trigger wake.
	if got := eng.GetTriageStatus(); got.OpenCount != 1 {
		t.Fatalf("expected 1 open digest card from ingress digest rule, got %+v", got)
	}

	items, _ := eng.store.ListDigestItems(DigestStatusOpen, "signal", "", 10)
	if len(items) != 1 {
		t.Fatalf("expected 1 signal digest card, got %+v", items)
	}
	if _, err := eng.store.UpdateDigestItemTriage(items[0].ID, TriageDigestUpdate{
		Status:             DigestStatusOpen,
		ReviewedEventCount: items[0].EventCount,
		TriageNote:         "Reviewed banter",
		NowISO:             formatTimerUTC(t0),
	}); err != nil {
		t.Fatal(err)
	}

	// Self-reply attaches [You replied], keeps reviewed revision synced, and stays un-due for sweep.
	selfReply := events.Event{
		ID: 702, Type: "bigboi.signal.message", Severity: "info", Source: "signal:personal",
		Actor: "me", Subject: "signal:personal:group1:101", Title: "Signal sent to Sojo Gang", Summary: "Hyatt place",
		Payload: makeConvPayload("signal", "personal", "group1", "group", "", "101", "101", "self", map[string]any{"is_self": true, "is_dm": false}),
	}
	eng.HandleBusEvent(t.Context(), selfReply)
	afterSelf, _ := eng.store.GetDigestItem(items[0].ID)
	if afterSelf.ReviewedEventCount != afterSelf.EventCount || afterSelf.ReviewedRevision != afterSelf.Revision {
		t.Fatalf("expected self_followup to sync reviewed_event_count and reviewed_revision, got %+v", afterSelf)
	}
	due, err := eng.store.ListDigestItemsDueForTriage(formatTimerUTC(t0.Add(5*time.Minute)), false, 20)
	if err != nil || len(due) != 0 {
		t.Fatalf("expected 0 due items after self_followup, got len=%d err=%v", len(due), err)
	}

	// New incoming message from someone else advances event_count beyond reviewed_event_count and arms settle.
	incoming2 := events.Event{
		ID: 703, Type: "bigboi.signal.message", Severity: "info", Source: "signal:personal",
		Actor: "Friend", Subject: "signal:personal:group1:102", Title: "Signal from Friend", Summary: "Address please",
		Payload: makeConvPayload("signal", "personal", "group1", "group", "", "102", "102", "message", map[string]any{"is_dm": false}),
	}
	eng.HandleBusEvent(t.Context(), incoming2)
	afterIncoming, _ := eng.store.GetDigestItem(items[0].ID)
	if afterIncoming.EventCount <= afterIncoming.ReviewedEventCount || afterIncoming.SettleUntil == "" {
		t.Fatalf("expected incoming reply to advance event_count and re-arm settle_until, got %+v", afterIncoming)
	}
}

func TestTriagePriorityDebounceVisibilityGateAndEDF(t *testing.T) {
	t.Parallel()
	type recordedCard struct {
		Subject    string `json:"subject"`
		EventCount int    `json:"event_count"`
	}
	var mu sync.Mutex
	var sweeps [][]recordedCard

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		if maybeHandleMockDigestSynthesis(w, r) {
			return
		}
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var payload struct {
			Cards []struct {
				ID         string `json:"id"`
				Subject    string `json:"subject"`
				EventCount int    `json:"event_count"`
			} `json:"cards"`
		}
		for _, m := range req.Messages {
			if m.Role == "user" {
				_ = json.Unmarshal([]byte(m.Content), &payload)
			}
		}
		batch := make([]recordedCard, 0, len(payload.Cards))
		decs := make([]map[string]any, 0, len(payload.Cards))
		for _, c := range payload.Cards {
			batch = append(batch, recordedCard{Subject: c.Subject, EventCount: c.EventCount})
			decs = append(decs, map[string]any{"id": c.ID, "action": "handled", "triage_note": "triaged"})
		}
		mu.Lock()
		sweeps = append(sweeps, batch)
		mu.Unlock()
		raw, _ := json.Marshal(map[string]any{"decisions": decs})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": string(raw)}}},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "23:00"
	cfg.Events.QuietHoursEnd = "07:00"
	cfg.Events.Triage.MaxPendingDigests = 20
	cfg.Events.Triage.FastDebounceSeconds = 15
	cfg.Events.Triage.FastMaxWaitSeconds = 45
	cfg.Events.Triage.BurstyDebounceSeconds = 30
	cfg.Events.Triage.BurstyMaxWaitSeconds = 120
	cfg.Events.Triage.LowDebounceSeconds = 60
	cfg.Events.Triage.LowMaxWaitSeconds = 180
	cfg.Events.IngressRules = []EventIngressRule{
		{
			ID:         "gsuite-digest",
			Enabled:    new(true),
			MatchQuery: `source:gsuite`,
			Sink:       "digest",
		},
		{
			ID:         "low-pr-labels",
			Enabled:    new(true),
			MatchQuery: `type == "github.pr.labeled"`,
			Sink:       "digest",
			Priority:   "low",
		},
	}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)

	// 1. Signal burst at t=0 and t=10s (bursty: 30s debounce -> settle_until = t0 + 40s).
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 801, Type: "bigboi.signal.message", Severity: "info", Source: "signal:personal",
		Actor: "Alex", Subject: "signal:personal:group-edf:1", Title: "Signal from Alex", Summary: "Hey",
		Payload: makeConvPayload("signal", "personal", "group-edf", "group", "", "1", "1", "message", map[string]any{"is_dm": false}),
	}, t0)
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 802, Type: "bigboi.signal.message", Severity: "info", Source: "signal:personal",
		Actor: "Alex", Subject: "signal:personal:group-edf:2", Title: "Signal from Alex", Summary: "Dinner at 7?",
		Payload: makeConvPayload("signal", "personal", "group-edf", "group", "", "2", "2", "message", map[string]any{"is_dm": false}),
	}, t0.Add(10*time.Second))

	// 2. Email arrives at t=12s (fast: 15s debounce -> settle_until = t0 + 27s).
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 803, Type: "bigboi.gsuite.email.received", Severity: "info", Source: "gsuite",
		Subject: "email:thread-edf", Title: "Contract review", Summary: "Please review today",
	}, t0.Add(12*time.Second))

	// At t=20s neither card is settled -> no sweep runs.
	eng.SetNowFunc(func() time.Time { return t0.Add(20 * time.Second) })
	eng.maybeRunTriageSweep(t.Context(), t0.Add(20*time.Second))
	if len(sweeps) != 0 {
		t.Fatalf("expected 0 sweeps while all cards are settling, got %+v", sweeps)
	}
	if st := eng.GetTriageStatus(); st.OpenCount != 2 || st.SettlingCount != 2 {
		t.Fatalf("expected 2 open settling cards in status, got %+v", st)
	}
	eng.SetNowFunc(nil)

	// At t=28s, email has settled (t0+27s) while Signal burst is still settling (t0+40s).
	// Triage MUST see only the email and MUST NOT see the active Signal burst!
	eng.maybeRunTriageSweep(t.Context(), t0.Add(28*time.Second))
	if len(sweeps) != 1 || len(sweeps[0]) != 1 || sweeps[0][0].Subject != "email:thread-edf" {
		t.Fatalf("expected 1st sweep to see only settled email card, got %+v", sweeps)
	}

	// At t=41s, the 2-message Signal burst has settled and is triaged as 1 coalesced card.
	eng.maybeRunTriageSweep(t.Context(), t0.Add(41*time.Second))
	if len(sweeps) != 2 || len(sweeps[1]) != 1 || sweeps[1][0].EventCount != 2 {
		t.Fatalf("expected 2nd sweep to see coalesced 2-event Signal card, got %+v", sweeps)
	}

	// 3. Continuous bursty chatter hits max_wait (120s) even when updates arrive every 25s.
	t1 := t0.Add(5 * time.Minute)
	for i := range 5 {
		eng.handleBusEventAt(t.Context(), events.Event{
			ID: int64(810 + i), Type: "bigboi.signal.message", Severity: "info", Source: "signal:personal",
			Actor: "Sam", Subject: fmt.Sprintf("signal:personal:group-cap:%d", i), Title: "Chatter", Summary: fmt.Sprintf("msg %d", i),
			Payload: makeConvPayload("signal", "personal", "group-cap", "group", "", fmt.Sprint(i), fmt.Sprint(i), "message", map[string]any{"is_dm": false}),
		}, t1.Add(time.Duration(i*25)*time.Second))
	}
	eng.maybeRunTriageSweep(t.Context(), t1.Add(119*time.Second))
	if len(sweeps) != 2 {
		t.Fatalf("expected max_wait cap not yet reached at +119s, got %+v", sweeps)
	}
	eng.maybeRunTriageSweep(t.Context(), t1.Add(121*time.Second))
	if len(sweeps) != 3 || len(sweeps[2]) != 1 || sweeps[2][0].EventCount != 5 {
		t.Fatalf("expected 3rd sweep at +121s to flush 5-event Signal burst via max_wait, got %+v", sweeps)
	}

	// 4. Low-tier events (RSS + ingress-overridden PR label) wait during their 60s debounce while immediate errors triage right away, then low-tier cards settle and trigger at +61s.
	t2 := t0.Add(10 * time.Minute)
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 820, Type: "external.rss.item", Severity: "info", Source: "plugin:big-boi",
		Subject: "rss:hn-digest", Title: "RSS feed items", Summary: "3 new articles",
	}, t2)
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 821, Type: "github.pr.labeled", Severity: "info", Source: "github",
		Subject: "github:org/repo#91", Title: "PR #91 labeled", Summary: "Added docs label",
	}, t2)
	eng.maybeRunTriageSweep(t.Context(), t2.Add(35*time.Second))
	if len(sweeps) != 3 {
		t.Fatalf("expected low-tier cards not to trigger before 60s settle, got %+v", sweeps)
	}
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 822, Type: "agent.job", Severity: "error", Source: "agents",
		Subject: "job:build-prod", Title: "Build job failed", Summary: "exit 1",
		Payload: map[string]any{"status": "failed"},
	}, t2.Add(36*time.Second))
	eng.maybeRunTriageSweep(t.Context(), t2.Add(36*time.Second))
	if len(sweeps) != 4 || len(sweeps[3]) != 1 || sweeps[3][0].Subject != "job:build-prod" {
		t.Fatalf("expected immediate error at +36s (0s debounce) without premature unsettled low cards, got %+v", sweeps)
	}
	eng.maybeRunTriageSweep(t.Context(), t2.Add(61*time.Second))
	if len(sweeps) != 5 || len(sweeps[4]) != 2 {
		t.Fatalf("expected 2 low-tier cards to settle and trigger at +61s, got %+v", sweeps)
	}

	// 5. Quiet hours suppresses non-urgent trigger spin even after card settles.
	tQuiet := time.Date(2026, 12, 13, 1, 0, 0, 0, time.UTC)
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 830, Type: "bigboi.gsuite.email.received", Severity: "info", Source: "gsuite",
		Subject: "email:quiet-check", Title: "Newsletter", Summary: "Weekly roundup",
	}, tQuiet)
	trig, err := eng.store.GetTriageTriggerState(formatTimerUTC(tQuiet.Add(20*time.Second)), true, cfg.Events.Triage.MaxPendingDigests)
	if err != nil || trig.DueNow {
		t.Fatalf("expected urgentOnly=true during quiet hours not to mark non-urgent card due, got trig=%+v err=%v", trig, err)
	}
	eng.maybeRunTriageSweep(t.Context(), tQuiet.Add(20*time.Second))
	if len(sweeps) != 5 {
		t.Fatalf("expected quiet hours to skip LLM sweep for non-urgent card, got %+v", sweeps)
	}
}

func TestTriageLiveBriefingBoardRoutingAndDiscordDelivery(t *testing.T) {
	t.Parallel()
	mockDisc := newMockDiscordServer(t)
	defer mockDisc.Close()

	decisionsByID := map[string]map[string]any{}
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		if maybeHandleMockDigestSynthesis(w, r) {
			return
		}
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var payload struct {
			Cards []struct {
				ID string `json:"id"`
			} `json:"cards"`
		}
		for _, m := range req.Messages {
			if m.Role == "user" {
				_ = json.Unmarshal([]byte(m.Content), &payload)
			}
		}
		var decs []map[string]any
		for _, c := range payload.Cards {
			if d, ok := decisionsByID[c.ID]; ok {
				cp := map[string]any{"id": c.ID}
				maps.Copy(cp, d)
				decs = append(decs, cp)
			}
		}
		raw, _ := json.Marshal(map[string]any{"decisions": decs})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": string(raw)}}},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	eng.discordAPIBase = mockDisc.APIURL()
	eng.SetOPReader(func(_ context.Context, ref string) (string, error) {
		if ref == "op://Fleet-Agent/DiscordBot/token" {
			return "test-bot-token", nil
		}
		return "", fmt.Errorf("missing ref %s", ref)
	})

	day := time.Now().UTC()
	qhStart := day.Add(3 * time.Hour).Format("15:04")
	qhEnd := day.Add(3*time.Hour + 2*time.Minute).Format("15:04")
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = qhStart
	cfg.Events.QuietHoursEnd = qhEnd
	cfg.Events.Alerting.ChannelPolicies = map[string]ChannelAlertPolicy{
		"general": {ChannelNotify: "smart", DiscordPing: "action_only"},
	}
	cfg.Discord.Enabled = true
	cfg.Discord.BotTokenOPRef = "op://Fleet-Agent/DiscordBot/token"
	cfg.Discord.AuthorizedUserID = "12345678901234567"
	cfg.Discord.Channels = map[string]string{"general": "11111111111111111"}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	seedWithSubject := func(id, subj, sev, title string) {
		if _, err := eng.store.UpsertDigestItem(DigestItem{
			ID: id, Category: "github", SuggestedChannel: "general", Subject: subj,
			Title: title, Summary: "Update for " + title, Severity: sev, Status: DigestStatusOpen, EventCount: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Non-urgent direct_notify routes to the Live Briefing Board + Discord without cluttering Chat.
	seedWithSubject("dg-board-1", "github:org/repo#101", "info", "PR #101 ready")
	decisionsByID["dg-board-1"] = map[string]any{"action": "direct_notify", "channel": "general", "title": "PR #101 ready", "summary": "Needs review"}
	eng.RunTriageSweep(t.Context(), day, TriageSweepOptions{Mode: "sweep", Force: false})
	post1 := <-mockDisc.postCh
	if !strings.Contains(fmt.Sprint(post1.Payload["content"]), "PR #101 ready") {
		t.Fatalf("unexpected direct Discord briefing post: %+v", post1.Payload)
	}
	d1, _ := eng.store.GetDigestItem("dg-board-1")
	if d1.BriefingMessageID != 0 {
		t.Fatalf("expected non-urgent card not to post a Chat message, got BriefingMessageID=%d", d1.BriefingMessageID)
	}
	if msgs, _ := eng.store.ListMessages("general", 10); len(msgs) != 0 {
		t.Fatalf("expected 0 Chat messages for non-urgent briefing, got %+v", msgs)
	}

	// 2. A newer event on the same (category, subject) supersedes the older board card in place.
	seedWithSubject("dg-board-2", "github:org/repo#101", "info", "PR #101 merged")
	decisionsByID["dg-board-2"] = map[string]any{"action": "direct_notify", "channel": "general", "title": "PR #101 merged", "summary": "Merged to main"}
	eng.RunTriageSweep(t.Context(), day.Add(3*time.Minute), TriageSweepOptions{Mode: "sweep", Force: false})
	<-mockDisc.postCh

	superseded, _ := eng.store.GetDigestItem("dg-board-1")
	if superseded.Status != DigestStatusHandled || superseded.DispositionReason != "briefing_superseded" {
		t.Fatalf("expected earlier subject card superseded, got %+v", superseded)
	}
	board, err := eng.GetLiveBriefingBoard(day.Add(3 * time.Minute))
	if err != nil || board.Counts.Total != 1 || board.Items[0].DigestID != "dg-board-2" {
		t.Fatalf("expected only dg-board-2 on Live Briefing Board, got board=%+v err=%v", board, err)
	}

	// 3. Urgent (error) card still posts a Chat triage_briefing message and mirrors to Discord.
	seedWithSubject("dg-board-3", "github:org/repo#deploy", "error", "Deploy failed")
	decisionsByID["dg-board-3"] = map[string]any{"action": "direct_notify", "channel": "general", "title": "Deploy failed", "summary": "Prod error"}
	eng.RunTriageSweep(t.Context(), day.Add(5*time.Minute), TriageSweepOptions{Mode: "sweep", Force: false})
	post3 := <-mockDisc.postCh
	if !strings.Contains(fmt.Sprint(post3.Payload["content"]), "Deploy failed") {
		t.Fatalf("expected urgent briefing posted to Discord, got %+v", post3.Payload)
	}
	d3, _ := eng.store.GetDigestItem("dg-board-3")
	if d3.BriefingMessageID == 0 {
		t.Fatalf("expected urgent card to post a Chat message, got BriefingMessageID=0")
	}
}

func TestTriageSweepConcurrentCASAndHoldLimits(t *testing.T) {
	t.Parallel()
	var llmMu sync.Mutex
	var onPrompt func(card DigestItem)
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		if maybeHandleMockDigestSynthesis(w, r) {
			return
		}
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var payload struct {
			Cards []DigestItem `json:"cards"`
		}
		for _, m := range req.Messages {
			if m.Role == "user" {
				_ = json.Unmarshal([]byte(m.Content), &payload)
			}
		}
		var decs []map[string]any
		for _, c := range payload.Cards {
			llmMu.Lock()
			cb := onPrompt
			llmMu.Unlock()
			if cb != nil {
				cb(c)
			}
			decs = append(decs, map[string]any{
				"id":           c.ID,
				"action":       "hold",
				"hold_minutes": 15,
				"triage_note":  "Wait longer",
			})
		}
		raw, _ := json.Marshal(map[string]any{"decisions": decs})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": string(raw)}}},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// 1. Concurrent update while Jev is deciding causes CommitDigestTriageDecision CAS mismatch -> stale_rearm, zero duplicate briefing/inbox.
	t0 := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	card, err := eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-cas", Category: "github", SuggestedChannel: "general", Subject: "github:org/cas#1",
		Title: "CAS card", Summary: "Initial", Severity: "info", Status: DigestStatusOpen, EventCount: 1,
		SettleUntil: formatTimerUTC(t0.Add(-1 * time.Second)),
	})
	if err != nil {
		t.Fatal(err)
	}
	didBump := false
	llmMu.Lock()
	onPrompt = func(c DigestItem) {
		if !didBump {
			didBump = true
			_, _ = eng.store.UpsertDigestItem(DigestItem{
				ID: c.ID, Category: c.Category, SuggestedChannel: c.SuggestedChannel, Subject: c.Subject,
				Title: c.Title, Summary: "New concurrent event", Severity: "info", Status: DigestStatusOpen, EventCount: 1,
				SettleUntil: formatTimerUTC(t0.Add(30 * time.Second)),
			})
		}
	}
	llmMu.Unlock()

	stCAS := eng.RunTriageSweep(t.Context(), t0, TriageSweepOptions{Mode: "sweep", Force: true})
	if stCAS.StaleConflictsCount != 1 {
		t.Fatalf("expected StaleConflictsCount=1 on CAS race, got %+v", stCAS)
	}
	if msgs, _ := eng.store.ListMessages("general", 10); len(msgs) != 0 {
		t.Fatalf("expected 0 briefing messages on stale CAS conflict, got %+v", msgs)
	}
	decs, _ := eng.store.ListEventDecisionsByDigest("dg-cas")
	if !slices.ContainsFunc(decs, func(d EventDecision) bool { return d.Stage == "triage" && d.Outcome == "stale_rearm" }) {
		t.Fatalf("expected stale_rearm decision trace for dg-cas, got %+v", decs)
	}

	// 2. Legacy "hold" maps to bounded "defer": allowed twice (HoldCount 1 -> 2), then 3rd forced to resolve.
	llmMu.Lock()
	onPrompt = nil
	llmMu.Unlock()
	if _, err := eng.store.UpsertDigestItem(DigestItem{
		ID: card.ID, Category: card.Category, SuggestedChannel: card.SuggestedChannel, Subject: card.Subject,
		Title: card.Title, Summary: "Fresh settle window", Severity: "info", Status: DigestStatusOpen, EventCount: 1,
		SettleUntil: formatTimerUTC(t0.Add(40 * time.Second)),
	}); err != nil {
		t.Fatal(err)
	}
	stDefer1 := eng.RunTriageSweep(t.Context(), t0.Add(45*time.Second), TriageSweepOptions{Mode: "sweep", Force: true})
	if stDefer1.ReviewedCount != 1 || stDefer1.DeferredCount != 1 || stDefer1.HandledCount != 0 {
		t.Fatalf("expected first hold/defer to defer card (HoldCount=1), got %+v", stDefer1)
	}
	afterDefer1, _ := eng.store.GetDigestItem(card.ID)
	if afterDefer1.Status != DigestStatusOpen || afterDefer1.HoldCount != 1 || afterDefer1.HoldUntil == "" {
		t.Fatalf("expected open card with HoldCount=1 and HoldUntil set, got %+v", afterDefer1)
	}

	stDefer2 := eng.RunTriageSweep(t.Context(), t0.Add(35*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	if stDefer2.ReviewedCount != 1 || stDefer2.DeferredCount != 1 {
		t.Fatalf("expected second hold/defer to defer card (HoldCount=2), got %+v", stDefer2)
	}
	afterDefer2, _ := eng.store.GetDigestItem(card.ID)
	if afterDefer2.HoldCount != 2 || afterDefer2.HoldUntil == "" {
		t.Fatalf("expected HoldCount=2 after second defer, got %+v", afterDefer2)
	}

	stResolve := eng.RunTriageSweep(t.Context(), t0.Add(70*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	if stResolve.ReviewedCount != 1 || stResolve.DirectNotifiedCount != 1 || stResolve.HandledCount != 0 {
		t.Fatalf("expected unresolved third defer to surface for review, got %+v", stResolve)
	}
	afterResolve, _ := eng.store.GetDigestItem(card.ID)
	if afterResolve.Status != DigestStatusNotified || afterResolve.BriefingGroupKey != reviewGroup || afterResolve.HoldUntil != "" {
		t.Fatalf("expected a review card with cleared HoldUntil, got %+v", afterResolve)
	}
}

func TestTriageMaxPendingDigestsEarlyFlushAndCoalescedCap(t *testing.T) {
	t.Parallel()
	mockDisc := newMockDiscordServer(t)
	defer mockDisc.Close()

	var (
		mu         sync.Mutex
		sweepSizes []int
	)
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		if maybeHandleMockDigestSynthesis(w, r) {
			return
		}
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var payload struct {
			Cards []DigestItem `json:"cards"`
		}
		if len(req.Messages) > 1 {
			_ = json.Unmarshal([]byte(req.Messages[len(req.Messages)-1].Content), &payload)
		}
		mu.Lock()
		sweepSizes = append(sweepSizes, len(payload.Cards))
		mu.Unlock()

		var decisions []map[string]any
		for _, c := range payload.Cards {
			decisions = append(decisions, map[string]any{
				"id":          c.ID,
				"action":      "handled",
				"triage_note": "Resolved",
			})
		}
		raw, _ := json.Marshal(map[string]any{"decisions": decisions})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": string(raw)}}},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	cfg.Events.Triage.MaxPendingDigests = DefaultTriageMaxPendingDigests
	cfg.Events.Triage.LowDebounceSeconds = 60
	cfg.Events.Triage.LowMaxWaitSeconds = 180
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 14, 15, 0, 0, 0, time.UTC)
	// First card receives 15 raw events coalescing into 1 digest -> does NOT trigger early flush (only 1 distinct open digest).
	for i := range 15 {
		eng.handleBusEventAt(t.Context(), events.Event{
			ID: int64(850 + i), Type: "external.rss.item", Severity: "info", Source: "plugin:big-boi",
			Subject: "rss:batch-0", Title: fmt.Sprintf("Feed 0 (%d)", i), Summary: "Item",
		}, t0.Add(time.Duration(i)*100*time.Millisecond))
	}
	for i := 1; i < 9; i++ {
		eng.handleBusEventAt(t.Context(), events.Event{
			ID: int64(900 + i), Type: "external.rss.item", Severity: "info", Source: "plugin:big-boi",
			Subject: fmt.Sprintf("rss:batch-%d", i), Title: fmt.Sprintf("Feed %d", i), Summary: "Item",
		}, t0.Add(time.Duration(i)*time.Second))
	}
	eng.maybeRunTriageSweep(t.Context(), t0.Add(10*time.Second))
	mu.Lock()
	gotBefore := len(sweepSizes)
	mu.Unlock()
	if gotBefore != 0 {
		t.Fatalf("expected 9 distinct open digests below MaxPendingDigests=10 not to flush at +10s, got %d sweeps", gotBefore)
	}

	// 10th distinct digest hits MaxPendingDigests=10 and flushes all 10 immediately before settle_until.
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 909, Type: "external.rss.item", Severity: "info", Source: "plugin:big-boi",
		Subject: "rss:batch-9", Title: "Feed 9", Summary: "Item",
	}, t0.Add(11*time.Second))
	eng.maybeRunTriageSweep(t.Context(), t0.Add(11*time.Second))

	mu.Lock()
	afterEarly := slices.Clone(sweepSizes)
	mu.Unlock()
	if len(afterEarly) != 1 || afterEarly[0] != 10 {
		t.Fatalf("expected immediate flush of all 10 settling cards upon hitting MaxPendingDigests=10, got %+v", afterEarly)
	}
}

func TestTriageDeferModesAndQuietPrepInvestigate(t *testing.T) {
	t.Parallel()
	var (
		mu       sync.Mutex
		llmCalls int
		decs     = map[string]map[string]any{}
	)
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		if maybeHandleMockDigestSynthesis(w, r) {
			return
		}
		var req struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		var payload struct {
			Cards []struct {
				ID string `json:"id"`
			} `json:"cards"`
		}
		for _, m := range req.Messages {
			if m.Role == "user" {
				_ = json.Unmarshal([]byte(m.Content), &payload)
			}
		}
		mu.Lock()
		llmCalls++
		var out []map[string]any
		for _, c := range payload.Cards {
			if d, ok := decs[c.ID]; ok {
				cp := map[string]any{"id": c.ID}
				maps.Copy(cp, d)
				out = append(out, cp)
			}
		}
		mu.Unlock()
		raw, _ := json.Marshal(map[string]any{"decisions": out})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]any{"content": string(raw)}}},
		})
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Now().UTC()

	// 1. Defer with wait_for + on_timeout=re_evaluate wakes early on coalesced event and preserves hold_count.
	if _, err := eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-wait", Category: "github", SuggestedChannel: "general", Subject: "github:org/repo#1",
		Title: "PR #1 CI running", Summary: "Checks pending", Severity: "info", Status: DigestStatusOpen, EventCount: 1,
		SettleUntil: formatTimerUTC(t0.Add(-5 * time.Second)),
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	decs["dg-wait"] = map[string]any{
		"action":        "defer",
		"defer_minutes": 60,
		"wait_for":      "CI workflow result",
		"on_timeout":    "re_evaluate",
		"triage_note":   "Waiting for CI result",
	}
	mu.Unlock()
	stWait := eng.RunTriageSweep(t.Context(), t0, TriageSweepOptions{Mode: "sweep", Force: true})
	if stWait.DeferredCount != 1 {
		t.Fatalf("expected dg-wait deferred, got %+v", stWait)
	}
	if _, err := eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-wait", Category: "github", SuggestedChannel: "general", Subject: "github:org/repo#1",
		Title: "PR #1 CI finished", Summary: "Checks failed", Severity: "info", Status: DigestStatusOpen, EventCount: 1,
		SettleUntil: formatTimerUTC(t0.Add(20 * time.Second)),
	}); err != nil {
		t.Fatal(err)
	}
	woken, _ := eng.store.GetDigestItem("dg-wait")
	if woken.HoldUntil != "" || woken.HoldCount != 1 || woken.DeferWaitFor != "CI workflow result" {
		t.Fatalf("expected coalesced event to clear HoldUntil while preserving HoldCount=1 and DeferWaitFor, got %+v", woken)
	}

	// Mark dg-wait handled so subsequent sweeps stay focused.
	_, _ = eng.store.UpdateDigestItemTriage("dg-wait", TriageDigestUpdate{
		Status: DigestStatusHandled, NowISO: formatTimerUTC(t0.Add(21 * time.Second)),
	})

	// 2. Expired defer with on_timeout=handled auto-resolves without calling LLM.
	if _, err := eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-auto-handled", Category: "infra", SuggestedChannel: "general", Subject: "infra:deploy#2",
		Title: "Transient CPU spike", Summary: "Self-healing", Severity: "info", Status: DigestStatusOpen, EventCount: 1,
		SettleUntil: formatTimerUTC(t0.Add(-5 * time.Second)),
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	decs["dg-auto-handled"] = map[string]any{
		"action":        "defer",
		"defer_minutes": 15,
		"on_timeout":    "handled",
		"triage_note":   "Auto-close if no repeat in 15m",
	}
	mu.Unlock()
	eng.RunTriageSweep(t.Context(), t0.Add(1*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})

	mu.Lock()
	callsBeforeAutoResolve := llmCalls
	mu.Unlock()
	stAuto := eng.RunTriageSweep(t.Context(), t0.Add(20*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	mu.Lock()
	callsAfterAutoResolve := llmCalls
	mu.Unlock()
	if callsAfterAutoResolve != callsBeforeAutoResolve {
		t.Fatalf("expected expired on_timeout=handled to resolve without LLM call (%d -> %d)", callsBeforeAutoResolve, callsAfterAutoResolve)
	}
	if stAuto.HandledCount != 1 {
		t.Fatalf("expected HandledCount=1 from autoResolveExpiredHandledDefers, got %+v", stAuto)
	}
	autoItem, _ := eng.store.GetDigestItem("dg-auto-handled")
	if autoItem.Status != DigestStatusHandled || autoItem.DispositionReason != "triage_defer_timeout" {
		t.Fatalf("expected dg-auto-handled resolved with triage_defer_timeout, got %+v", autoItem)
	}

	// 3. on_timeout=briefing stays held during sweeps (even on non-urgent coalesce) and is due in mode=briefing.
	tBriefBase := t0.Add(25 * time.Minute)
	if _, err := eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-hold-briefing", Category: "linear", SuggestedChannel: "general", Subject: "linear:eng#5",
		Title: "Issue summary update", Summary: "Low urgency", Severity: "info", Status: DigestStatusOpen, EventCount: 1,
		SettleUntil: formatTimerUTC(tBriefBase.Add(-5 * time.Second)),
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	decs["dg-hold-briefing"] = map[string]any{
		"action":     "defer",
		"on_timeout": "briefing",
	}
	mu.Unlock()
	eng.RunTriageSweep(t.Context(), tBriefBase, TriageSweepOptions{Mode: "sweep", Force: true})
	if _, err := eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-hold-briefing", Category: "linear", SuggestedChannel: "general", Subject: "linear:eng#5",
		Title: "Issue summary update 2", Summary: "Another edit", Severity: "info", Status: DigestStatusOpen, EventCount: 1,
		SettleUntil: formatTimerUTC(tBriefBase.Add(20 * time.Second)),
	}); err != nil {
		t.Fatal(err)
	}
	heldBrief, _ := eng.store.GetDigestItem("dg-hold-briefing")
	if heldBrief.HoldUntil == "" || heldBrief.DeferOnTimeout != "briefing" {
		t.Fatalf("expected on_timeout=briefing to stay held across non-urgent coalesce, got %+v", heldBrief)
	}
	dueSweep, err := eng.store.ListDigestItemsDueForTriageWithSettle(formatTimerUTC(tBriefBase.Add(1*time.Hour)), false, false, 10)
	if err != nil || slices.ContainsFunc(dueSweep, func(it DigestItem) bool { return it.ID == "dg-hold-briefing" }) {
		t.Fatalf("expected normal sweep not to pull on_timeout=briefing item before briefing mode, got %+v (err=%v)", dueSweep, err)
	}
	dueBrief, err := eng.store.ListDigestItemsDueForTriageWithSettle(formatTimerUTC(tBriefBase.Add(1*time.Hour)), true, false, 10)
	if err != nil || !slices.ContainsFunc(dueBrief, func(it DigestItem) bool { return it.ID == "dg-hold-briefing" }) {
		t.Fatalf("expected includeBriefingDeferred=true to pull on_timeout=briefing item, got %+v (err=%v)", dueBrief, err)
	}

	// 4. silent=true on non-urgent investigate enqueues decision=quiet_prep.
	if _, err := eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-quiet-prep", Category: "infra", SuggestedChannel: "general", Subject: "infra:cron#7",
		Title: "Cron warning check", Summary: "Check logs silently", Severity: "info", Status: DigestStatusOpen, EventCount: 1,
		SettleUntil: formatTimerUTC(t0.Add(-1 * time.Second)),
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	decs["dg-quiet-prep"] = map[string]any{
		"action":      "investigate",
		"channel":     "general",
		"silent":      true,
		"triage_note": "Prefetch logs before briefing",
	}
	mu.Unlock()
	eng.RunTriageSweep(t.Context(), tBriefBase.Add(2*time.Minute), TriageSweepOptions{Mode: "sweep", Force: true})
	qpItem, _ := eng.store.GetDigestItem("dg-quiet-prep")
	if qpItem.EscalatedInboxID == 0 {
		t.Fatalf("expected EscalatedInboxID to be set for silent investigate, got %+v", qpItem)
	}
	inboxItems, err := eng.store.ListInbox("", 20)
	if err != nil {
		t.Fatal(err)
	}
	idxIB := slices.IndexFunc(inboxItems, func(it InboxEvent) bool { return it.ID == qpItem.EscalatedInboxID })
	if idxIB < 0 || !strings.Contains(inboxItems[idxIB].PayloadJSON, `"decision":"quiet_prep"`) {
		t.Fatalf("expected quiet_prep in inbox payload_json, got items=%+v", inboxItems)
	}
}

func TestTriageBriefingGroupingAndScopedActionsAndTopicDefer(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Now().UTC()
	nowISO := formatTimerUTC(now)

	// 1. Verify briefing items include group_key, group_label, urgency, and ignore targets.
	actCard, _ := eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-grp-act", Category: "github", Repo: "fleet/app", SuggestedChannel: "general", Subject: "github:fleet/app#12",
		Title: "PR #12 failing check", Summary: "Needs fix", Severity: "error", Status: DigestStatusOpen, EventCount: 1,
	})
	fyiCard, _ := eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-grp-fyi", Category: "slack", SuggestedChannel: "general", Subject: "slack:T1:C9:msg1",
		Title: "Design thread", Summary: "FYI notes", Severity: "info", Status: DigestStatusOpen, EventCount: 1,
	})
	fyiCard2, _ := eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-grp-fyi2", Category: "slack", SuggestedChannel: "general", Subject: "slack:T1:C9:msg2",
		Title: "Icon polish", Summary: "Updated SVGs", Severity: "info", Status: DigestStatusOpen, EventCount: 1,
	})
	title, body, items := buildTriageBriefingItemsAndContent([]resolvedTriageCard{
		{Item: actCard, Decision: triageDecisionItem{Title: actCard.Title, Summary: actCard.Summary, Urgency: "action"}},
		{Item: fyiCard, Decision: triageDecisionItem{Title: fyiCard.Title, Summary: fyiCard.Summary, Urgency: "fyi"}},
		{Item: fyiCard2, Decision: triageDecisionItem{Title: fyiCard2.Title, Summary: fyiCard2.Summary, Urgency: "fyi"}},
	}, "general", "sweep", false)
	if len(items) != 3 || title == "" || !strings.Contains(body, "**Action Needed**") {
		t.Fatalf("expected grouped briefing output, got len=%d title=%q body=%q", len(items), title, body)
	}
	if items[0]["urgency"] != "action" || items[0]["group_key"] != "repo:fleet/app" || items[0]["group_label"] != "app" {
		t.Fatalf("unexpected action item metadata: %+v", items[0])
	}
	if items[1]["ignore_item_target"] != "slack:T1:C9:msg1" || items[1]["ignore_source_target"] != "slack:T1:C9:*" {
		t.Fatalf("unexpected ignore targets on fyi item: %+v", items[1])
	}

	// 2. Scoped Digest Actions: defer + ignore_events (item, briefing_only, source).
	if _, err := eng.ExecuteDigestActionWithOptions(t.Context(), fyiCard.ID, DigestActionOptions{
		Action:    "defer",
		OnTimeout: "briefing",
	}); err != nil {
		t.Fatalf("defer to briefing failed: %v", err)
	}
	deferredFyi, _ := eng.store.GetDigestItem(fyiCard.ID)
	if deferredFyi.DeferOnTimeout != "briefing" || deferredFyi.HoldUntil == "" {
		t.Fatalf("expected HoldUntil and DeferOnTimeout=briefing on dg-grp-fyi, got %+v", deferredFyi)
	}

	// scope=item creates exact subject noise rule.
	itemRuleCard, _ := eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-scope-item", Category: "slack", SuggestedChannel: "general", Subject: "slack:T1:C9:thread99",
		Title: "Single noisy thread", Severity: "info", Status: DigestStatusOpen, EventCount: 1,
	})
	if _, err := eng.ExecuteDigestActionWithOptions(t.Context(), itemRuleCard.ID, DigestActionOptions{
		Action: "ignore_events",
		Hours:  24,
		Scope:  "item",
	}); err != nil {
		t.Fatalf("ignore_events scope=item failed: %v", err)
	}
	// scope=briefing_only adds IngressSinkDigest + TriageTierLow rule without Noise drop.
	briefOnlyCard, _ := eng.store.UpsertDigestItem(DigestItem{
		ID: "dg-scope-brief", Category: "linear", SuggestedChannel: "general", Subject: "linear:team:ops#4",
		Title: "Linear noise -> briefing only", Severity: "info", Status: DigestStatusOpen, EventCount: 1,
	})
	resBriefOnly, err := eng.ExecuteDigestActionWithOptions(t.Context(), briefOnlyCard.ID, DigestActionOptions{
		Action: "ignore_events",
		Hours:  24,
		Scope:  "briefing_only",
	})
	if err != nil {
		t.Fatalf("ignore_events scope=briefing_only failed: %v", err)
	}
	ingRule, ok := resBriefOnly["rule"].(EventIngressRule)
	if !ok || ingRule.Sink != IngressSinkDigest || ingRule.Priority != TriageTierLow {
		t.Fatalf("expected IngressSinkDigest + TriageTierLow rule for briefing_only, got %#v", resBriefOnly["rule"])
	}
	mutes := eng.ListEventMutes(now)
	if !slices.ContainsFunc(mutes, func(m EventMuteRule) bool { return m.Subject == "slack:T1:C9:thread99" }) {
		t.Fatalf("expected exact subject mute for scope=item, got mutes=%+v", mutes)
	}
	if slices.ContainsFunc(mutes, func(m EventMuteRule) bool { return strings.Contains(m.Subject, "linear:team:ops") }) {
		t.Fatalf("expected briefing_only NOT to create Noise mute rule, got %+v", mutes)
	}

	// 3. Non-muting Topic Defer works even when can_mute=false, creates zero rules, blocks auto-archive, and TouchTopic clears it.
	if _, err := eng.store.CreateTopic(Topic{
		ID: "top-defer", ChannelID: "general", ContextEpoch: 1, Slug: "defer-check", Title: "Needs info later",
		NeedsUser: true, Status: TopicStatusOngoing, CreatedAt: nowISO, UpdatedAt: nowISO,
	}); err != nil {
		t.Fatal(err)
	}
	mutesBefore := len(eng.ListEventMutes(now))
	ingBefore := len(eng.Config().Events.IngressRules)
	if _, err := eng.ActOnAttentionTopic(t.Context(), "top-defer", "defer", 4); err != nil {
		t.Fatalf("ActOnAttentionTopic defer failed: %v", err)
	}
	if len(eng.ListEventMutes(now)) != mutesBefore || len(eng.Config().Events.IngressRules) != ingBefore {
		t.Fatalf("expected topic defer to create NO mute or ingress rules")
	}
	feed, err := eng.BuildAttentionFeed(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(feed.Topics, func(tp AttentionTopicItem) bool { return tp.TopicID == "top-defer" }) {
		t.Fatalf("expected deferred topic to be hidden from BuildAttentionFeed, got %+v", feed.Topics)
	}
	topStored, _ := eng.store.GetTopic("top-defer")
	if topStored == nil || topStored.DeferredUntil == "" || !eng.isTopicBlockedForArchive(*topStored) {
		t.Fatalf("expected deferred topic to have DeferredUntil and be blocked from archive, got %+v", topStored)
	}
	if err := eng.store.TouchTopic("top-defer", formatTimerUTC(now.Add(1*time.Minute)), false); err != nil {
		t.Fatal(err)
	}
	feedAfterTouch, _ := eng.BuildAttentionFeed(t.Context())
	if !slices.ContainsFunc(feedAfterTouch.Topics, func(tp AttentionTopicItem) bool { return tp.TopicID == "top-defer" }) {
		t.Fatalf("expected TouchTopic to clear deferred_until and re-surface topic in feed, got %+v", feedAfterTouch.Topics)
	}
}

func TestLiveBriefingBoardActivePersistenceAndScopedClear(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	base := time.Now().UTC().Add(-8 * time.Hour).Truncate(time.Minute)

	insertNotified := func(id, cat, subj, title, sev, urg string, updated, nextCheck time.Time) {
		t.Helper()
		_, err := eng.store.UpsertDigestItem(DigestItem{
			ID:                  id,
			Category:            cat,
			SuggestedChannel:    "general",
			Subject:             subj,
			Title:               title,
			BriefingLine:        title + " one-liner",
			Severity:            sev,
			Status:              DigestStatusNotified,
			ReadAt:              formatTimerUTC(updated),
			ReadSource:          "triage",
			BriefingGroupKey:    cat + ":group",
			BriefingGroupLabel:  cat,
			BriefingUrgency:     urg,
			BriefingNextCheckAt: formatTimerUTC(nextCheck),
			UpdatedAt:           formatTimerUTC(updated),
			CreatedAt:           formatTimerUTC(updated),
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// 1. Seed 2 action items and 3 FYI items; unresolved items stay live across 5h+ without blind TTL closure.
	for i := range 2 {
		ts := base.Add(time.Duration(i) * time.Minute)
		insertNotified(
			fmt.Sprintf("lb-act-%d", i), "github", fmt.Sprintf("github:org/repo#a%d", i),
			fmt.Sprintf("Action #%d", i), "warn", "action", ts, ts.Add(2*time.Hour),
		)
	}
	for i := range 3 {
		ts := base.Add(time.Duration(10+i) * time.Minute)
		insertNotified(
			fmt.Sprintf("lb-fyi-%02d", i), "slack", fmt.Sprintf("slack:T1:C1:m%d", i),
			fmt.Sprintf("FYI #%d", i), "info", "fyi", ts, ts.Add(2*time.Hour),
		)
	}

	board5h, err := eng.GetLiveBriefingBoard(base.Add(5 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if board5h.Counts.Total != 5 || board5h.Counts.Action != 2 || board5h.Counts.FYI != 3 || board5h.RecheckPolicy != "active" {
		t.Fatalf("expected all 5 unresolved items preserved at +5h with active recheck policy, got %+v", board5h)
	}

	// 2. Seed one slack group FYI + one email group FYI and test scoped ClearLiveBriefingBoard.
	t6 := base.Add(6 * time.Hour)
	insertNotified("lb-clr-slack", "slack", "slack:T1:C2:x1", "Slack clear check", "info", "fyi", t6, t6.Add(2*time.Hour))
	insertNotified("lb-clr-email", "email", "email:thread1", "Email keep check", "info", "fyi", t6, t6.Add(2*time.Hour))

	clearedGrp, boardAfterGrp, err := eng.ClearLiveBriefingBoard("group", "slack:group")
	if err != nil || clearedGrp != 4 {
		t.Fatalf("expected 4 cleared for group=slack:group, got cleared=%d err=%v", clearedGrp, err)
	}
	if slices.ContainsFunc(boardAfterGrp.Items, func(it LiveBriefingItem) bool { return it.DigestID == "lb-clr-slack" }) {
		t.Fatalf("expected lb-clr-slack cleared from board")
	}

	clearedFYI, boardAfterFYI, err := eng.ClearLiveBriefingBoard("fyi", "")
	if err != nil || clearedFYI != 1 || boardAfterFYI.Counts.FYI != 0 || boardAfterFYI.Counts.Action != 2 {
		t.Fatalf("expected Clear fyi to clear remaining FYI while keeping 2 actions, got cleared=%d board=%+v err=%v", clearedFYI, boardAfterFYI, err)
	}

	clearedAll, boardAfterAll, err := eng.ClearLiveBriefingBoard("all", "")
	if err != nil || clearedAll != 2 || boardAfterAll.Counts.Total != 0 {
		t.Fatalf("expected Clear all to leave 0 items, got cleared=%d board=%+v err=%v", clearedAll, boardAfterAll, err)
	}
}

func TestTriageDecisionMaxTokensAndTruncatedStrictRejection(t *testing.T) {
	t.Parallel()
	if triageMaxCardsPerSweep != 20 {
		t.Fatalf("expected triageMaxCardsPerSweep=20, got %d", triageMaxCardsPerSweep)
	}
	for _, tc := range []struct {
		cards int
		want  int
	}{
		{cards: 1, want: 2400},
		{cards: 10, want: 2400},
		{cards: 20, want: 4000},
		{cards: 40, want: 4096},
	} {
		if got := triageDecisionMaxTokens(tc.cards); got != tc.want {
			t.Fatalf("triageDecisionMaxTokens(%d) = %d, want %d", tc.cards, got, tc.want)
		}
	}

	var (
		mu         sync.Mutex
		maxSeen    []int
		httpCalled int
	)
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			MaxTokens int `json:"max_tokens"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		httpCalled++
		maxSeen = append(maxSeen, body.MaxTokens)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"provider":"Amazon Bedrock","choices":[{"finish_reason":"length","message":{"content":"{\"decisions\":[{\"id\":\"dg-1\""}}],"usage":{"prompt_tokens":500,"completion_tokens":1600}}`))
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	tCfg := normalizeEventTriageConfig(eng.Config().Events.Triage)

	_, err := eng.decideTriageBatchWithScores(t.Context(), eng.Config(), tCfg, []DigestItem{{ID: "dg-1", Title: "Test"}}, nil, nil, nil, nil, "sweep")
	if err == nil || !strings.Contains(err.Error(), "truncated content") {
		t.Fatalf("expected truncated content error from decideTriageBatch, got %v", err)
	}
	mu.Lock()
	gotCalls := httpCalled
	gotMax := slices.Clone(maxSeen)
	mu.Unlock()
	if gotCalls != 1 || len(gotMax) != 1 || gotMax[0] != 2400 {
		t.Fatalf("expected single CompleteTextStrict call at 2400, got calls=%d max_tokens=%v", gotCalls, gotMax)
	}
}

func TestBriefingTransientRetryResumesBriefingHeldItemsAndClearsNote(t *testing.T) {
	t.Parallel()
	var (
		mu       sync.Mutex
		attempts int
		failMode = true
	)
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		if maybeHandleMockDigestSynthesis(w, r) {
			return
		}
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		mu.Lock()
		attempts++
		shouldFail := failMode
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if shouldFail {
			_, _ = w.Write([]byte(`{"provider":"Amazon Bedrock","choices":[{"finish_reason":"length","message":{"content":"{\"decisions\":[{\"id\":\"dg-brief-held\""}}],"usage":{"prompt_tokens":500,"completion_tokens":3200}}`))
			return
		}
		var decisions []map[string]any
		if len(req.Messages) > 1 {
			var payload struct {
				Cards []struct {
					ID string `json:"id"`
				} `json:"cards"`
			}
			if json.Unmarshal([]byte(req.Messages[1].Content), &payload) == nil {
				for _, c := range payload.Cards {
					decisions = append(decisions, map[string]any{
						"id":          c.ID,
						"action":      "handled",
						"triage_note": "Resolved cleanly on briefing retry",
					})
				}
			}
		}
		b, _ := json.Marshal(map[string]any{"decisions": decisions})
		_, _ = fmt.Fprintf(w, `{"provider":"Amazon Bedrock","choices":[{"finish_reason":"stop","message":{"content":%q}}],"usage":{"prompt_tokens":500,"completion_tokens":120}}`, string(b))
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Models.Fast = "anthropic/claude-haiku-5.5"
	cfg.Events.Triage.Model = "anthropic/claude-haiku-5.5"
	cfg.Events.Triage.BriefingSynthesisModel = "off"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 16, 22, 30, 0, 0, time.UTC)
	holdUntil := formatTimerUTC(t0.Add(20 * time.Hour))
	if _, err := eng.store.UpsertDigestItem(DigestItem{
		ID:               "dg-brief-held",
		Category:         "slack",
		SuggestedChannel: "work",
		Subject:          "slack:C1",
		Title:            "Deferred briefing item",
		Summary:          "Waiting for scheduled briefing",
		Severity:         "info",
		Status:           DigestStatusOpen,
		EventCount:       1,
		HoldUntil:        holdUntil,
		HoldCount:        1,
		DeferOnTimeout:   "briefing",
		ReviewedRevision: 1,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Scheduled briefing sweep fails with truncated content -> sets model-specific retry note and arms briefing retry.
	st1 := eng.RunTriageSweep(t.Context(), t0, TriageSweepOptions{Mode: "briefing", Force: true})
	if st1.ReviewedCount != 0 || !strings.Contains(st1.LastError, "truncated content") {
		t.Fatalf("expected deferred briefing failure, got %+v", st1)
	}
	heldAfterFail, err := eng.store.GetDigestItem("dg-brief-held")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(heldAfterFail.TriageNote, "anthropic/claude-haiku-5.5") || !strings.Contains(heldAfterFail.TriageNote, "truncated") {
		t.Fatalf("expected retry note with model and truncation cause, got %q", heldAfterFail.TriageNote)
	}

	// 2. Within 60s backoff, maybeRunTriageSweep skips retry.
	eng.maybeRunTriageSweep(t.Context(), t0.Add(30*time.Second))
	mu.Lock()
	duringBackoff := attempts
	mu.Unlock()
	if duringBackoff != 1 {
		t.Fatalf("expected 1 HTTP call during backoff, got %d", duringBackoff)
	}

	// 3. Past 60s backoff, maybeRunTriageSweep retries in briefing mode even though hold_until is still in the future, and clears the retry note.
	mu.Lock()
	failMode = false
	mu.Unlock()
	eng.maybeRunTriageSweep(t.Context(), t0.Add(61*time.Second))

	gotFinal, err := eng.store.GetDigestItem("dg-brief-held")
	if err != nil {
		t.Fatal(err)
	}
	if gotFinal.Status != DigestStatusHandled || gotFinal.TriageNote != "Resolved cleanly on briefing retry" {
		t.Fatalf("expected held briefing item resolved with cleared retry note, got status=%s note=%q", gotFinal.Status, gotFinal.TriageNote)
	}
}

func TestTriageDoesNotRetryNonRetryable4xx(t *testing.T) {
	t.Parallel()
	var (
		mu       sync.Mutex
		attempts int
	)
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		if maybeHandleMockDigestSynthesis(w, r) {
			return
		}
		mu.Lock()
		attempts++
		mu.Unlock()
		http.Error(w, `{"error":{"message":"No endpoints found matching your data policy (Zero data retention)"}}`, http.StatusNotFound)
	}))
	defer llmSrv.Close()

	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.BaseURL = llmSrv.URL + "/v1"
	cfg.APIKey = "test-key"
	cfg.Events.Timezone = "UTC"
	cfg.Events.QuietHoursStart = "03:00"
	cfg.Events.QuietHoursEnd = "03:01"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	if _, err := eng.store.UpsertDigestItem(DigestItem{
		ID:               "dg-nonretry-404",
		Category:         "other",
		SuggestedChannel: "general",
		Subject:          "other:zdr",
		Title:            "ZDR mismatch",
		Summary:          "Policy mismatch",
		Severity:         "info",
		Status:           DigestStatusOpen,
		EventCount:       1,
		SettleUntil:      formatTimerUTC(t0.Add(-5 * time.Second)),
	}); err != nil {
		t.Fatal(err)
	}

	st := eng.RunTriageSweep(t.Context(), t0, TriageSweepOptions{Mode: "sweep"})
	mu.Lock()
	gotAttempts := attempts
	mu.Unlock()
	if gotAttempts != 1 {
		t.Fatalf("expected 1 LLM attempt for non-retryable 404, got %d", gotAttempts)
	}
	if st.ReviewedCount != 1 || st.DirectNotifiedCount != 1 {
		t.Fatalf("expected immediate severity fallback on non-retryable 404, got %+v", st)
	}
	got, err := eng.store.GetDigestItem("dg-nonretry-404")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != DigestStatusNotified || strings.Contains(strings.ToLower(got.TriageNote), "retrying") {
		t.Fatalf("expected non-retryable 404 not to leave retry banner, got status=%s note=%q", got.Status, got.TriageNote)
	}
}
