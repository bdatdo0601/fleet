package assistant

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestBriefingReworkWorkstreamsCRUDMergeAndMatching(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})

	wsRec, err := eng.store.UpsertWorkstream(BriefingWorkstream{
		Key:         "recruiting",
		Label:       "Recruiting",
		Description: "Interviews and candidate emails",
		MatchRules: WorkstreamMatchRules{
			Senders:  []string{"sava"},
			Keywords: []string{"founding engineer", "recruiter"},
		},
		Pinned: true,
	})
	if err != nil {
		t.Fatalf("upsert recruiting workstream: %v", err)
	}
	if !wsRec.Pinned || wsRec.Key != "recruiting" {
		t.Fatalf("unexpected workstream: %+v", wsRec)
	}

	wsHiring, err := eng.store.UpsertWorkstream(BriefingWorkstream{
		Key:        "hiring",
		Label:      "Hiring",
		MatchRules: WorkstreamMatchRules{Keywords: []string{"interview"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	br, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:              "br-hiring-1",
		Category:        "mail",
		WorkstreamKey:   wsHiring.Key,
		WorkstreamLabel: wsHiring.Label,
		Headline:        "Candidate intro",
		State:           BriefingStateActive,
		Urgency:         "fyi",
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	merged, moved, err := eng.store.MergeWorkstreams("hiring", "recruiting")
	if err != nil {
		t.Fatalf("merge workstreams: %v", err)
	}
	if moved != 1 || merged.Key != "recruiting" {
		t.Fatalf("expected 1 moved into recruiting, got moved=%d ws=%+v", moved, merged)
	}
	reloaded, _ := eng.store.GetBriefingItem(br.ID)
	if reloaded.WorkstreamKey != "recruiting" || reloaded.WorkstreamLabel != "Recruiting" {
		t.Fatalf("expected briefing moved to recruiting, got %+v", reloaded)
	}

	list, _ := eng.store.ListWorkstreams(false)
	k, l, ok := MatchWorkstreamForPacket(DigestPacket{
		Category: "mail",
		Title:    "Alba Basholli sent Sava Founding Engineer JD",
	}, list)
	if !ok || k != "recruiting" || l != "Recruiting" {
		t.Fatalf("expected deterministic match to recruiting, got ok=%v k=%q l=%q", ok, k, l)
	}

	// Pinning workstream via AssignBriefingWorkstream protects against automated overwrite.
	assigned, _, err := eng.AssignBriefingWorkstream(br.ID, "iron-fillet", "iron-fillet", true, false)
	if err != nil {
		t.Fatal(err)
	}
	if !briefingHasPinnedField(assigned.PinnedFields, "workstream") || assigned.WorkstreamKey != "iron-fillet" {
		t.Fatalf("expected pinned iron-fillet workstream, got %+v", assigned)
	}
	afterAuto, err := eng.store.UpdateBriefingFromTriage(br.ID, BriefingUpdatePatch{
		WorkstreamKey:   "inbox",
		WorkstreamLabel: "Inbox",
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if afterAuto.WorkstreamKey != "iron-fillet" {
		t.Fatalf("expected pinned workstream preserved, got %q", afterAuto.WorkstreamKey)
	}
}

func TestBriefingReworkSignalSelfReplyInstantReconcile(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Now().UTC()

	// Seed an active Signal briefing needing user reply.
	br, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:            "br-sig-1",
		ChannelID:     "general",
		TraceKey:      "conv:signal:default:group-fortlee:group-fortlee",
		Category:      "signal",
		CardKind:      "message_thread",
		AttentionKind: AttentionNeedsYou,
		Urgency:       "action",
		State:         BriefingStateNeedsInput,
		Headline:      "Fort Lee Crash meetup",
		OpenLoops:     []PacketOpenLoop{{Ask: "Reply about JFK25 meetup", Owner: "user"}},
		Bindings: []TopicBinding{{
			Provider:  "signal",
			Account:   "default",
			ChannelID: "group-fortlee",
		}},
		CreatedAt: formatTimerUTC(now),
		UpdatedAt: formatTimerUTC(now),
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}

	// Inbound user self-reply reconciles synchronously (no LLM, no bursty wait).
	ec := &EventContext{
		Event: events.Event{
			Type:    "signal.message",
			Source:  "signal",
			Actor:   "me",
			Summary: "I'm down for next Tuesday!",
			Payload: map[string]any{
				"conversation": map[string]any{
					"provider":   "signal",
					"account":    "default",
					"channel_id": "group-fortlee",
					"is_self":    true,
				},
			},
		},
		Now:     now.Add(2 * time.Minute),
		Config:  eng.Config(),
		Trusted: true,
	}
	if err := eng.handleFilterStreamIngress(t.Context(), ec); err != nil {
		t.Fatalf("handleFilterStreamIngress: %v", err)
	}
	if ec.Sink != "reconciled" {
		t.Fatalf("expected sink=reconciled, got %q (reason=%q)", ec.Sink, ec.Reason)
	}
	updated, err := eng.store.GetBriefingItem(br.ID)
	if err != nil {
		t.Fatal(err)
	}
	if updated.AttentionKind != AttentionWaitingOther || updated.Urgency != "fyi" || updated.State != BriefingStateWatching {
		t.Fatalf("expected waiting_other/fyi/watching after self-reply, got att=%q urg=%q state=%q", updated.AttentionKind, updated.Urgency, updated.State)
	}
	if len(updated.OpenLoops) != 0 {
		t.Fatalf("expected user-owned open loops cleared, got %+v", updated.OpenLoops)
	}
	if len(updated.CardBlocks) == 0 || updated.CardBlocks[0].Kind != BlockKindConversation {
		t.Fatalf("expected conversation card block updated, got %+v", updated.CardBlocks)
	}
	if got := strVal(updated.CardBlocks[0].Data["awaiting_from"]); got != "other" {
		t.Fatalf("expected awaiting_from=other, got %q", got)
	}
}

func TestBriefingReworkCalendarVaultPrepNotes(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	v, err := eng.vault()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.WriteFile("meetings/parker-dodson-prep.md", "# Parker Dodson Prep\n\nDiscuss founding engineer role, architecture, and timeline."); err != nil {
		t.Fatal(err)
	}
	eng.SyncAllVaultIndexes(t.Context())

	pkt := DigestPacket{
		ID:       "dg-cal-1",
		Category: "calendar",
		CardKind: "meeting",
		Title:    "Calendar: Dat Do and Parker Dodson at 1:30 PM ET today",
		Summary:  "Intro call with Parker Dodson",
		RawEvents: []DigestRawEvent{{
			RawEventID:     999,
			EventType:      "gcal.event",
			Title:          "Dat Do and Parker Dodson",
			PayloadExcerpt: `{"start_at":"2026-12-23T18:30:00Z","attendees":["Parker Dodson"]}`,
		}},
	}
	blocks := eng.attachCalendarVaultPrepNotes(t.Context(), pkt)
	var hasSched, hasNotes bool
	for _, b := range blocks {
		if b.Kind == BlockKindSchedule {
			hasSched = true
		}
		if b.Kind == BlockKindVaultNotes {
			hasNotes = true
			notes, _ := b.Data["notes"].([]map[string]any)
			if len(notes) == 0 || !strings.Contains(strVal(notes[0]["path"]), "parker-dodson-prep.md") {
				t.Fatalf("expected parker-dodson-prep.md surfaced, got %+v", b.Data)
			}
		}
	}
	if !hasSched || !hasNotes {
		t.Fatalf("expected both schedule and vault_notes blocks, got %+v", blocks)
	}
}

func TestBriefingReworkFourIntentsAndAgentGoalLock(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Now().UTC()

	// Agent work locks goal_title on create and stays in_progress on non-blocked updates.
	agentBr, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:            "br-ag-1",
		TraceKey:      "agent:sess-lto-1",
		Category:      "agent",
		CardKind:      "agent_work",
		GoalTitle:     "LTO Loading Indicator",
		Headline:      "Hit typecheck error",
		AttentionKind: AttentionInProgress,
		State:         BriefingStateActive,
		Urgency:       "fyi",
		CreatedAt:     formatTimerUTC(now),
		UpdatedAt:     formatTimerUTC(now),
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if agentBr.Headline != "LTO Loading Indicator" || agentBr.AttentionKind != AttentionInProgress {
		t.Fatalf("expected locked goal_title and in_progress, got %+v", agentBr)
	}
	afterErr, err := eng.store.UpdateBriefingFromTriage(agentBr.ID, BriefingUpdatePatch{
		Headline:   "Fixing project-lock-sheet bug",
		LiveStatus: "Fixing issues",
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if afterErr.Headline != "LTO Loading Indicator" {
		t.Fatalf("expected goal_title preserved as Headline, got %q", afterErr.Headline)
	}

	// Ack -> Reopen -> Mute Thread lifecycle.
	ackRes, err := eng.ExecuteDigestActionWithOptions(t.Context(), agentBr.ID, DigestActionOptions{Action: "ack"})
	if err != nil || ackRes["action"] != "ack" {
		t.Fatalf("ack failed: %v %+v", err, ackRes)
	}
	acked, _ := eng.store.GetBriefingItem(agentBr.ID)
	if acked.State != BriefingStateAcknowledged || acked.AcknowledgedAt == "" {
		t.Fatalf("expected acknowledged state, got %+v", acked)
	}
	if _, err := eng.ExecuteDigestActionWithOptions(t.Context(), agentBr.ID, DigestActionOptions{Action: "reopen"}); err != nil {
		t.Fatalf("reopen failed: %v", err)
	}
	reopened, _ := eng.store.GetBriefingItem(agentBr.ID)
	if reopened.State != BriefingStateActive {
		t.Fatalf("expected active after reopen, got %q", reopened.State)
	}

	muteRes, err := eng.ExecuteDigestActionWithOptions(t.Context(), agentBr.ID, DigestActionOptions{Action: "mute_thread"})
	if err != nil || muteRes["rule"] == nil {
		t.Fatalf("mute_thread expected narrow Stage 0 rule, got err=%v res=%+v", err, muteRes)
	}
	muted, _ := eng.store.GetBriefingItem(agentBr.ID)
	if muted.State != BriefingStateDismissed || muted.ResolvedBy != "user_mute_thread" {
		t.Fatalf("expected dismissed/user_mute_thread, got %+v", muted)
	}
	fb, _ := eng.store.ListRecentBriefingUserFeedback(20)
	if strings.Contains(strings.Join(fb, "\n"), "LTO Loading Indicator") {
		t.Fatalf("expected mute_thread excluded from global negative feedback, got %v", fb)
	}
}

func TestBriefingReworkAssistantToolsAndUntrustedGuard(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})

	// Untrusted turns MUST reject mutating briefing/workstream tools with 403.
	untrustedCtx := &toolExecContext{ChannelID: "general", UntrustedEvent: true, UntrustedEventSet: true}
	if _, err := eng.execFleetBriefingUpsertTool(t.Context(), map[string]any{"headline": "pwn"}, untrustedCtx); err == nil {
		t.Fatalf("expected untrusted fleet_briefing_upsert rejected")
	} else if !strings.Contains(strings.ToLower(err.Error()), "forbidden") {
		t.Fatalf("expected 403 forbidden error, got %v", err)
	}
	if _, err := eng.execFleetWorkstreamUpsertTool(map[string]any{"key": "evil", "label": "Evil"}, untrustedCtx); err == nil {
		t.Fatalf("expected untrusted fleet_workstream_upsert rejected")
	}

	// Trusted upsert with composable card_blocks + OpenUI DSL compiles and caches A2UI surface.
	trustedCtx := &toolExecContext{ChannelID: "general"}
	res, err := eng.execFleetBriefingUpsertTool(t.Context(), map[string]any{
		"card_kind":        "billing",
		"attention_kind":   "fyi",
		"workstream_key":   "home",
		"workstream_label": "Home & Bills",
		"headline":         "PSE&G Day-20 Alert",
		"summary":          "Usage is 19% below prior cycle.",
		"card_blocks": []map[string]any{{
			"kind": "metrics",
			"data": map[string]any{
				"items": []map[string]any{
					{"label": "Usage", "value": "172.33 kWh", "delta": "-19%", "tone": "ok"},
					{"label": "Est. Bill", "value": "$43.66"},
				},
			},
		}},
		"ui_dsl": `root = Column([Text("Usage down 19% vs prior cycle"), Metric("Est. Bill", "$43.66")])`,
	}, trustedCtx)
	if err != nil {
		t.Fatalf("fleet_briefing_upsert failed: %v", err)
	}
	resMap := res.(map[string]any)
	item := resMap["item"].(BriefingItem)
	if item.WorkstreamKey != "home" || len(item.CardBlocks) != 1 || len(item.UISurface) == 0 || item.UISurfaceRev == "" {
		t.Fatalf("expected structured blocks and cached A2UI surface, got %+v", item)
	}

	// On-demand list sees the item + workstream.
	listRes, err := eng.execFleetBriefingListTool(t.Context(), map[string]any{"workstream": "home"})
	if err != nil {
		t.Fatal(err)
	}
	listMap := listRes.(map[string]any)
	items := listMap["items"].([]map[string]any)
	if len(items) != 1 || items[0]["id"] != item.ID {
		t.Fatalf("expected 1 home briefing item, got %+v", items)
	}

	// Verify HTTP status helper constant unused warning isn't hit.
	_ = http.StatusForbidden

	// PR rollup eligibility & entry upsert.
	repo := "purplefish-ai/iron-fillet"
	if !isPRBatchEligibleEvent(events.Event{Type: "github.pull_request", Severity: "info", Payload: map[string]any{"action": "closed", "merged": true}}, repo) {
		t.Fatalf("expected merged PR eligible for pr_rollup")
	}
	if isPRBatchEligibleEvent(events.Event{Type: "github.pull_request", Severity: "info", Payload: map[string]any{"action": "review_requested"}}, repo) {
		t.Fatalf("expected review_requested PR to stay standalone")
	}
}

func TestBriefingReworkDefaultVisualSurfaceAndHealing(t *testing.T) {
	t.Parallel()

	var (
		mu          sync.Mutex
		authHeaders []string
	)
	eng := openTriageTestEngineWithLLM(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		writeOpenRouterCompletionJSON(w, `<a2ui>root = Column([Badge("Needs reply", tone="warn"), Text("Peter asked to chat after 4pm EST."), Button("Draft reply", variant="primary")])</a2ui>`, "stop")
	})

	eng.SetOPReader(func(_ context.Context, ref string) (string, error) {
		if ref == "op://FleetAgent/OpenRouterAPI/credential" {
			return "sk-or-surface-op", nil
		}
		return "", context.DeadlineExceeded
	})

	cfg := eng.Config()
	cfg.APIKey = ""
	cfg.APIKeyOPRef = "op://FleetAgent/OpenRouterAPI/credential"
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	built := buildDefaultBriefingA2UISurfaceWithContext(briefingSurfaceContext{
		Brief: BriefingItem{
			ID:              "br-mail-1",
			Category:        "mail",
			CardKind:        "message_thread",
			AttentionKind:   AttentionNeedsYou,
			Headline:        "Peter O'Neill asks to chat after 4pm EST",
			Summary:         "Can we chat after 4pm EST today?",
			SuggestedAction: "Reply with your availability.",
			LiveStatus:      "Opened thread",
			CardBlocks: []BriefingBlock{{
				Kind: BlockKindConversation,
				Data: map[string]any{
					"room":          "gsuite:email:dat@example.com:12345",
					"sender":        "Peter O'Neill",
					"awaiting_from": "user",
					"preview":       "Can we chat after 4pm EST today?",
				},
			}},
			SuggestedActions: []BriefingSuggestedAction{{
				ID:       "act-spawn",
				Kind:     "action",
				Label:    "Spawn session",
				ActionID: "spawn_session",
				Args:     map[string]any{"name": "peter-followup"},
			}},
			ExternalLinks: []events.EventLink{{
				Label: "Open in Gmail",
				URL:   "https://mail.google.com/mail/u/0/#inbox/123",
			}},
		},
		ExtractedMeta: []map[string]any{
			{"key": "Attachments", "value": "jd.pdf"},
		},
		VaultNotes: []map[string]any{
			{"vault": "primary", "path": "meetings/peter.md", "title": "peter-prep", "snippet": "Confirm comp range."},
		},
	})
	if !isValidBriefingA2UISurface(built) {
		t.Fatalf("expected valid canonical A2UI v0.9 surface, got %+v", built)
	}
	builtJSON := marshalDigestJSON(built, "{}")
	if strings.Contains(builtJSON, "gsuite:email:") {
		t.Fatalf("expected opaque gsuite room ID stripped from surface, got %s", builtJSON)
	}
	if strings.Contains(builtJSON, `"text":"Needs you"`) || strings.Contains(builtJSON, `"text":"Opened thread"`) {
		t.Fatalf("expected header badges NOT duplicated inside surface, got %s", builtJSON)
	}
	if strings.Contains(builtJSON, `"Draft reply"`) || strings.Contains(builtJSON, `"Suggest action"`) {
		t.Fatalf("expected no fake assistant-proxy buttons, got %s", builtJSON)
	}
	for _, want := range []string{`"action:spawn_session"`, `"briefing.open_url"`, `"briefing.open_vault"`, `"jd.pdf"`, `Confirm comp range.`} {
		if !strings.Contains(builtJSON, want) {
			t.Fatalf("expected %s in rich direct-action surface, got %s", want, builtJSON)
		}
	}

	legacyBroken := map[string]any{
		"root": "root",
		"components": []any{
			map[string]any{"id": "root", "type": "Column", "items": []any{}},
		},
		"dataModel": map[string]any{},
	}
	if isValidBriefingA2UISurface(legacyBroken) {
		t.Fatalf("expected legacy type/items empty surface rejected")
	}

	br, err := eng.store.CreateBriefingItem(BriefingItem{
		ID:            "br-heal-1",
		ChannelID:     "general",
		Category:      "mail",
		CardKind:      "message_thread",
		AttentionKind: AttentionNeedsYou,
		Headline:      "Peter O'Neill asks to chat",
		Summary:       "Can we chat after 4pm EST today?",
		State:         BriefingStateActive,
		Urgency:       "action",
		UISurface:     legacyBroken,
		UISurfaceRev:  "broken-old",
	}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.store.SetBriefingUISurface(br.ID, legacyBroken, "auto:old123", false); err != nil {
		t.Fatal(err)
	}

	board, err := eng.GetLiveBriefingBoard(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	var healed *BriefingItem
	for i := range board.Items {
		if board.Items[i].ID == br.ID {
			healed = &board.Items[i]
			break
		}
	}
	if healed == nil || !isValidBriefingA2UISurface(healed.UISurface) || !strings.HasPrefix(healed.UISurfaceRev, "auto2:") {
		t.Fatalf("expected GetLiveBriefingBoard to upgrade stale surface to auto2:, got %+v", healed)
	}

	generated, err := eng.GenerateBriefingUISurface(t.Context(), br.ID, "Summarize recruiter request")
	if err != nil {
		t.Fatalf("GenerateBriefingUISurface: %v", err)
	}
	if !strings.HasPrefix(generated.UISurfaceRev, "llm2:") || !isValidBriefingA2UISurface(generated.UISurface) {
		t.Fatalf("expected llm2:-prefixed valid A2UI surface after OP key resolution, got rev=%q surf=%+v", generated.UISurfaceRev, generated.UISurface)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(authHeaders) == 0 || !strings.Contains(authHeaders[0], "sk-or-surface-op") {
		t.Fatalf("expected resolved 1Password key used for LLM call, got headers=%v", authHeaders)
	}
}
