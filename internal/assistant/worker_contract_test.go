package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestWorkerContractLaneSchedulingAndSilentExecution(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "assistant.db")
	cfgPath := filepath.Join(dir, "assistant.json")
	vaultDir := filepath.Join(dir, "vault")

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string           `json:"model"`
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if isTopicRefineRequest(req.Messages) {
			writeTopicRefineSSE(w)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Silent check finished cleanly for trip note.\"}}]}\n\n")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	eng, err := Open(dbPath, cfgPath, vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM.URL
	cfg.APIKey = "sk-test"
	cfg.Routing.Mode = RoutingModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// 1. Request-driven lane scheduling overrides source defaults.
	bgEv, ins, err := eng.store.EnqueueInbox("general", "briefing_recheck", "lane-bg-1", map[string]any{
		"prompt":          "check Taiwan trip",
		"lane":            WorkerLaneBackground,
		"visibility":      WorkerVisibilitySilent,
		"approval_policy": ApprovalPolicyAuto,
		"title":           "Check Taiwan trip planning",
	}, DefaultTriageBriefingModel)
	if err != nil || !ins {
		t.Fatalf("EnqueueInbox bg failed: ins=%v err=%v", ins, err)
	}
	fgEv, ins, err := eng.store.EnqueueInbox("general", "briefing_recheck", "lane-fg-1", map[string]any{
		"prompt": "urgent foreground worker",
		"lane":   WorkerLaneForeground,
	}, "")
	if err != nil || !ins {
		t.Fatalf("EnqueueInbox fg failed: ins=%v err=%v", ins, err)
	}
	if ParseInboxWorkerSpec(bgEv, nil).Lane == WorkerLaneForeground {
		t.Fatal("expected background lane event not to be classified interactive")
	}
	if ParseInboxWorkerSpec(fgEv, nil).Lane != WorkerLaneForeground {
		t.Fatal("expected foreground lane event to bypass background cap even with non-chat source")
	}

	// When allowBackground=false, foreground non-chat event must be claimed ahead of older background event.
	claimedFG, err := eng.store.ClaimNextInboxWithLimits(nil, false)
	if err != nil || claimedFG == nil || claimedFG.ID != fgEv.ID {
		t.Fatalf("expected foreground event #%d claimed with allowBackground=false, got %+v err=%v", fgEv.ID, claimedFG, err)
	}
	_ = eng.store.FinishInbox(fgEv.ID, "done", "")

	// Claim and execute the silent background event.
	claimedBG, err := eng.store.ClaimNextInboxWithLimits(nil, true)
	if err != nil || claimedBG == nil || claimedBG.ID != bgEv.ID {
		t.Fatalf("expected silent event #%d claimed, got %+v err=%v", bgEv.ID, claimedBG, err)
	}
	if err := eng.processInboxEvent(t.Context(), *claimedBG); err != nil {
		t.Fatalf("processInboxEvent silent failed: %v", err)
	}
	_ = eng.store.FinishInbox(claimedBG.ID, "done", "")

	// 2. Verify zero Chat messages and zero Chat topics created, while run output is stored.
	msgs, _ := eng.store.ListMessages("general", 20)
	if len(msgs) != 0 {
		t.Fatalf("expected 0 Chat messages for silent worker, got %+v", msgs)
	}
	topics, _ := eng.store.ListTopics("general", 1, true)
	if len(topics) != 0 {
		t.Fatalf("expected 0 Chat topics created for silent worker, got %+v", topics)
	}
	detail, err := eng.InspectInboxWorkerRun(claimedBG.ID)
	if err != nil || detail.Run == nil {
		t.Fatalf("InspectInboxWorkerRun failed: detail=%+v err=%v", detail, err)
	}
	if detail.Run.Visibility != WorkerVisibilitySilent || detail.Run.Lane != WorkerLaneBackground ||
		detail.Run.ApprovalPolicy != ApprovalPolicyAuto || !strings.Contains(detail.Run.ResultSummary, "Silent check finished cleanly") {
		t.Fatalf("unexpected silent run record: %+v", detail.Run)
	}

	// 3. EscalateInboxRunToChat promotes the silent run into a Chat topic with its summary.
	esc, err := eng.EscalateInboxRunToChat(t.Context(), claimedBG.ID, "general")
	if err != nil || !esc.OK || esc.TopicID == "" {
		t.Fatalf("EscalateInboxRunToChat failed: esc=%+v err=%v", esc, err)
	}
	escMsgs, _ := eng.store.ListMessagesByTopic("general", esc.TopicID, 20)
	if len(escMsgs) != 1 || !strings.Contains(escMsgs[0].Content, "Silent check finished cleanly") {
		t.Fatalf("expected seeded escalation message in topic %s, got %+v", esc.TopicID, escMsgs)
	}
}

func TestWorkerContractApprovalPolicyOverrides(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.AutoApprove = true
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	// 1. Auto approval policy allows trusted write tool unless overridden.
	decAuto := eng.EvaluateHITL(cfg, &toolExecContext{
		ChannelID:      "general",
		Source:         "briefing_recheck",
		BypassHITL:     true,
		ApprovalPolicy: ApprovalPolicyAuto,
		Config:         cfg,
	}, "vault", "vault_write")
	if decAuto.Action != hitlActionAllow {
		t.Fatalf("expected auto approval policy to allow trusted vault_write, got %+v", decAuto)
	}

	// 2. Per-thread or request require_approval overrides global AutoApprove.
	decReq := eng.EvaluateHITL(cfg, &toolExecContext{
		ChannelID:      "general",
		TopicID:        "top-strict",
		Source:         "briefing_recheck",
		BypassHITL:     true,
		ApprovalPolicy: ApprovalPolicyRequireApproval,
		Config:         cfg,
	}, "vault", "vault_write")
	if decReq.Action != hitlActionAsk {
		t.Fatalf("expected require_approval policy to enforce hitlActionAsk, got %+v", decReq)
	}

	// 3. Untrusted event guardrail still wins even when auto policy is requested.
	decUntrusted := eng.EvaluateHITL(cfg, &toolExecContext{
		ChannelID:         "general",
		Source:            "briefing_recheck",
		BypassHITL:        true,
		ApprovalPolicy:    ApprovalPolicyAuto,
		UntrustedEvent:    true,
		UntrustedEventSet: true,
		Config:            cfg,
	}, "vault", "vault_write")
	if decUntrusted.Action != hitlActionAsk {
		t.Fatalf("expected untrusted event guardrail to force hitlActionAsk, got %+v", decUntrusted)
	}
}

func TestWorkerContractRepairNudgePartialRetryAndCommitCAS(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "assistant.db")
	cfgPath := filepath.Join(dir, "assistant.json")
	vaultDir := filepath.Join(dir, "vault")

	var step atomic.Int32
	mockLLM2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		n := step.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")

		writeToolCall := func(id, args string) {
			chunk := map[string]any{
				"choices": []map[string]any{{
					"delta": map[string]any{
						"tool_calls": []map[string]any{{
							"index": 0,
							"id":    id,
							"type":  "function",
							"function": map[string]any{
								"name":      commitBriefingUpdatesToolName,
								"arguments": args,
							},
						}},
					},
				}},
			}
			b, _ := json.Marshal(chunk)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"tool_calls\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
		writeStop := func(txt string) {
			chunk := map[string]any{
				"choices": []map[string]any{{"delta": map[string]any{"content": txt}}},
			}
			b, _ := json.Marshal(chunk)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"finish_reason\":\"stop\",\"delta\":{}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}

		switch n {
		case 1:
			writeToolCall("c1", `{"updates":[{"digest_id":"dg-w1","expected_revision":1,"outcome":"resolved","resolution_reason":"Owner replied"}]}`)
		case 2:
			writeStop("Stopped prematurely before updating dg-w2")
		case 3:
			// Verify repair nudge was injected!
			last := fmt.Sprint(body.Messages[len(body.Messages)-1]["content"])
			if !strings.Contains(last, "dg-w2") {
				t.Errorf("expected repair nudge naming missing digest dg-w2, got %q", last)
			}
			writeToolCall("c2", `{"updates":[{"digest_id":"dg-w2","expected_revision":1,"outcome":"needs_input","brief_line":"Confirm Taiwan trip destination folder","suggested_action":"Choose Trips or Todos"}]}`)
		default:
			writeStop("Completed repair round cleanly")
		}
	}))
	defer mockLLM2.Close()

	eng, err := Open(dbPath, cfgPath, vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = mockLLM2.URL
	cfg.APIKey = "sk-test"
	cfg.Routing.Mode = RoutingModeOff
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	base := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	for _, id := range []string{"dg-w1", "dg-w2"} {
		_, err := eng.store.UpsertDigestItem(DigestItem{
			ID:               id,
			Category:         "slack",
			SuggestedChannel: "general",
			Subject:          "subj-" + id,
			Title:            "Title " + id,
			Severity:         "warn",
			Status:           DigestStatusNotified,
			ReadAt:           formatTimerUTC(base),
			ReadSource:       "triage",
			UpdatedAt:        formatTimerUTC(base),
			CreatedAt:        formatTimerUTC(base),
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	items, err := eng.store.ListLiveBriefingItems(10)
	if err != nil || len(items) != 2 {
		t.Fatalf("expected 2 live items, got %+v err=%v", items, err)
	}
	id, err := eng.EnqueueBriefingWorkerJob(t.Context(), items, briefingRecheckSource, "test repair nudge")
	if err != nil || id == 0 {
		t.Fatalf("EnqueueBriefingWorkerJob failed: id=%d err=%v", id, err)
	}
	claimed, err := eng.store.ClaimNextInboxWithLimits(nil, true)
	if err != nil || claimed == nil {
		t.Fatalf("ClaimNextInboxWithLimits failed: %v", err)
	}
	if err := eng.processInboxEvent(t.Context(), *claimed); err != nil {
		t.Fatalf("expected 1-round repair nudge to commit dg-w2 and succeed, got %v", err)
	}

	got1, _ := eng.store.GetDigestItem("dg-w1")
	got2, _ := eng.store.GetDigestItem("dg-w2")
	if got1.Status != DigestStatusHandled || got1.ReadSource != "briefing_worker_resolved" {
		t.Fatalf("expected dg-w1 resolved by worker tool, got %+v", got1)
	}
	if got2.Status != DigestStatusNotified || got2.BriefingState != "needs_input" || got2.BriefingLine != "Confirm Taiwan trip destination folder" {
		t.Fatalf("expected dg-w2 updated to needs_input via repair round, got %+v", got2)
	}
}

func TestBriefingSlackNameFormattingAndDeterministicAutoResolve(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	base := time.Date(2026, 12, 15, 11, 0, 0, 0, time.UTC)

	// 1. Persist ChannelName on TopicBinding and check group labels for Slack + Inbox Review.
	ev := events.Event{
		ID: 501, Type: "slack.mention", Severity: "warn", Source: "plugin:slacker",
		Subject: "slack:purplefish:C0AMXGAV47L:100.1",
		Payload: makeConvPayload("slack", "purplefish", "C0AMXGAV47L", "channel", "", "100.1", "100.1", "mention", map[string]any{
			"channel_name": "eng",
		}),
	}
	b, ok := extractConversationBindingFromEvent(ev)
	if !ok || b.ChannelName != "eng" {
		t.Fatalf("expected TopicBinding ChannelName='eng', got %+v (ok=%v)", b, ok)
	}

	_, err := eng.store.UpsertDigestItem(DigestItem{
		ID:               "dg-slack-named",
		Category:         "slack",
		SuggestedChannel: "general",
		Subject:          "slack:purplefish:C0AMXGAV47L:100.1",
		Title:            "Slack mention in #eng",
		Severity:         "warn",
		Status:           DigestStatusNotified,
		ReadAt:           formatTimerUTC(base),
		ReadSource:       "triage",
		Bindings:         []TopicBinding{b},
		UpdatedAt:        formatTimerUTC(base),
		CreatedAt:        formatTimerUTC(base),
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.store.UpsertDigestItem(DigestItem{
		ID:               "dg-inbox-rev",
		Category:         "other",
		SuggestedChannel: "general",
		Subject:          "vault:Inbox/Taiwan trip planning.md",
		Title:            "Inbox item needs review: Taiwan trip planning.md",
		Severity:         "warn",
		Status:           DigestStatusNotified,
		ReadAt:           formatTimerUTC(base),
		ReadSource:       "triage",
		UpdatedAt:        formatTimerUTC(base),
		CreatedAt:        formatTimerUTC(base),
	})
	if err != nil {
		t.Fatal(err)
	}

	board, err := eng.GetLiveBriefingBoard(base.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if len(board.Items) != 2 {
		t.Fatalf("expected 2 board items, got %+v", board.Items)
	}
	var gotSlackLabel, gotInboxLabel string
	for _, it := range board.Items {
		if it.DigestID == "dg-slack-named" {
			gotSlackLabel = it.GroupLabel
		}
		if it.DigestID == "dg-inbox-rev" {
			gotInboxLabel = it.GroupLabel
		}
	}
	if gotSlackLabel != "Slack · #eng" {
		t.Fatalf("expected readable group label 'Slack · #eng', got %q", gotSlackLabel)
	}
	if gotInboxLabel != "Inbox Review" {
		t.Fatalf("expected normalized group label 'Inbox Review', got %q", gotInboxLabel)
	}

	// 2. Owner reply in same Slack thread deterministically auto-resolves active briefing item at 0 LLM cost.
	reply := events.Event{
		ID: 502, Type: "slack.self", Severity: "info", Source: "plugin:slacker",
		Subject: "slack:purplefish:C0AMXGAV47L:100.2",
		Payload: makeConvPayload("slack", "purplefish", "C0AMXGAV47L", "channel", "100.1", "100.1", "100.2", "self", map[string]any{"is_self": true}),
	}
	convReply, _ := extractConversationPayload(reply)
	eng.handlePendingDigestConversationUpdate(reply, convReply, base.Add(2*time.Minute))

	resolvedSlack, _ := eng.store.GetDigestItem("dg-slack-named")
	if resolvedSlack.Status != DigestStatusHandled || resolvedSlack.ReadSource != "briefing_auto_resolved" {
		t.Fatalf("expected dg-slack-named auto-resolved on owner reply, got %+v", resolvedSlack)
	}

	// Verify narrowed retry payload helper drops completed IDs and keeps missing IDs.
	missPayload := narrowedRetryPayloadJSON(map[string]any{
		"target_digest_ids": []string{"dg-1", "dg-2"},
		"required_tool":     commitBriefingUpdatesToolName,
	}, &missingCommitError{MissingIDs: []string{"dg-2"}})
	if !strings.Contains(missPayload, `"dg-2"`) || strings.Contains(missPayload, `"dg-1"`) {
		t.Fatalf("expected narrowed payload to contain only dg-2, got %s", missPayload)
	}
	if !slices.Contains([]string{WorkerLaneForeground, WorkerLaneBackground}, WorkerLaneForeground) {
		t.Fatal("sanity check")
	}
}

func TestBriefingChannelGroupingFallbackAndLegacyRecheck(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.BaseURL = "http://127.0.0.1:1"
	cfg.APIKey = "sk-test"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Add(-5 * time.Hour)
	baseISO := formatTimerUTC(base)

	// Insert two Slack thread items in the same channel and one legacy generic-key Inbox Review item.
	_, err := eng.store.UpsertDigestItem(DigestItem{
		ID:               "dg-fpr-1",
		Category:         "slack",
		SuggestedChannel: "general",
		Severity:         "warn",
		Subject:          "slack:purplefish:C0FPR1:100.1",
		Title:            "Slack message in #fillet-packet-review (purplefish)",
		Summary:          "Completed 10% desc audit and split schedule values into Schedule 1 and Schedule 2.",
		Status:           DigestStatusNotified,
		ReadAt:           baseISO,
		ReadSource:       "triage",
		BriefingGroupKey: "conv:slack:purplefish:c0fpr1:100.1",
		BriefingUrgency:  "action",
		Bindings:         []TopicBinding{{Provider: "slack", Account: "purplefish", ChannelID: "C0FPR1", ChannelName: "fillet-packet-review"}},
		CreatedAt:        baseISO,
		UpdatedAt:        baseISO,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.store.UpsertDigestItem(DigestItem{
		ID:               "dg-fpr-2",
		Category:         "slack",
		SuggestedChannel: "general",
		Severity:         "warn",
		Subject:          "slack:purplefish:C0FPR1:200.1",
		Title:            "Slack mention in #fillet-packet-review (purplefish)",
		Summary:          "Need sign-off on updated packet mapping before release.",
		Status:           DigestStatusNotified,
		ReadAt:           baseISO,
		ReadSource:       "triage",
		BriefingGroupKey: "conv:slack:purplefish:c0fpr1:200.1",
		BriefingUrgency:  "action",
		Bindings:         []TopicBinding{{Provider: "slack", Account: "purplefish", ChannelID: "C0FPR1"}},
		CreatedAt:        baseISO,
		UpdatedAt:        baseISO,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = eng.store.UpsertDigestItem(DigestItem{
		ID:               "dg-inb-1",
		Category:         "other",
		SuggestedChannel: "general",
		Severity:         "warn",
		Subject:          "inbox:taiwan",
		Title:            "Inbox item needs review: Taiwan trip planning.md",
		Summary:          "Reason: assistant_requested (route=todo, confidence=42%)",
		Status:           DigestStatusNotified,
		ReadAt:           baseISO,
		ReadSource:       "triage",
		BriefingGroupKey: "other",
		BriefingUrgency:  "action",
		CreatedAt:        baseISO,
		UpdatedAt:        baseISO,
	})
	if err != nil {
		t.Fatal(err)
	}

	board, err := eng.GetLiveBriefingBoard(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]LiveBriefingItem, len(board.Items))
	for _, it := range board.Items {
		byID[it.DigestID] = it
	}
	if byID["dg-fpr-1"].GroupKey != "conv:slack:purplefish:c0fpr1" || byID["dg-fpr-2"].GroupKey != "conv:slack:purplefish:c0fpr1" {
		t.Fatalf("expected thread keys normalized to channel key, got %q and %q", byID["dg-fpr-1"].GroupKey, byID["dg-fpr-2"].GroupKey)
	}
	if byID["dg-fpr-2"].GroupLabel != "Slack · #fillet-packet-review" {
		t.Fatalf("expected readable Slack channel label parsed from title fallback, got %q", byID["dg-fpr-2"].GroupLabel)
	}
	if strings.HasPrefix(byID["dg-fpr-1"].BriefLine, "Slack message in ") || !strings.Contains(byID["dg-fpr-1"].BriefLine, "10% desc audit") {
		t.Fatalf("expected generic Slack title replaced with concise summary, got %q", byID["dg-fpr-1"].BriefLine)
	}
	if strings.HasPrefix(strings.ToLower(byID["dg-inb-1"].BriefLine), "inbox item needs review") {
		t.Fatalf("expected Inbox Review prefix stripped in brief_line, got %q", byID["dg-inb-1"].BriefLine)
	}

	// Verify due legacy rechecks (empty BriefingNextCheckAt, >2h old) enqueue a briefing_recheck inbox job.
	eng.enqueueDueBriefingRechecks(context.Background(), formatTimerUTC(time.Now().UTC()))
	queued, qErr := eng.store.ListInbox("", 5)
	if qErr != nil || len(queued) == 0 {
		t.Fatalf("expected legacy >2h items with empty next_check_at to enqueue briefing_recheck, got len=%d err=%v", len(queued), qErr)
	}
	if queued[0].Source != briefingRecheckSource {
		t.Fatalf("expected source %q, got %q", briefingRecheckSource, queued[0].Source)
	}

	// Clearing by normalized channel group key clears both thread items at once.
	cleared, afterClear, err := eng.ClearLiveBriefingBoard("group", "conv:slack:purplefish:c0fpr1")
	if err != nil {
		t.Fatal(err)
	}
	if cleared != 2 || afterClear.Counts.Total != 1 {
		t.Fatalf("expected 2 channel items cleared leaving 1 item, cleared=%d counts=%+v", cleared, afterClear.Counts)
	}
}
