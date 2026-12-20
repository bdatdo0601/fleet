package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func TestStreamQueryDSL(t *testing.T) {
	t.Parallel()
	ev := events.Event{
		Type:     "github.ci.failed",
		Source:   "github:webhook",
		Severity: "error",
		Subject:  "github:org/repo#42",
		Title:    "CI check failed on main",
		Summary:  "Unit test suite failed on Go 1.27",
		Payload: map[string]any{
			"repo":       "org/repo",
			"state":      "failed",
			"old_state":  "running",
			"session_id": "laptop:codex:s1",
		},
	}

	matchCases := []struct {
		query string
		want  bool
	}{
		{query: `source:github* type:github.ci.* severity>=warn`, want: true},
		{query: `repo:org/repo state:failed`, want: true},
		{query: `text:"Go 1.27" -state:idle`, want: true},
		{query: `severity<warn`, want: false},
		{query: `source:slack`, want: false},
		{query: `old_state!=running`, want: false},
	}
	for _, tc := range matchCases {
		if _, err := CompileTriageRuleExpr(tc.query); err != nil {
			t.Fatalf("CompileTriageRuleExpr(%q) unexpected error: %v", tc.query, err)
		}
		if got := matchStreamQueryForTest(tc.query, ev); got != tc.want {
			t.Fatalf("matchStreamQueryForTest(%q) = %v, want %v", tc.query, got, tc.want)
		}
	}

	invalidCases := []string{
		`unknown:foo`,
		`bareword`,
		`title>=foo`,
		`text:"unterminated`,
		`type == "broken`,
		`unknown_ident == "x"`,
	}
	for _, q := range invalidCases {
		if _, err := CompileTriageRuleExpr(q); err == nil {
			t.Fatalf("expected CompileTriageRuleExpr(%q) error", q)
		}
	}

	exprCases := []struct {
		query string
		want  bool
	}{
		{query: `type startsWith "github.ci." && severity == "error" && repo == "org/repo"`, want: true},
		{query: `!repo_private && (title contains "failed" || state == "running")`, want: true},
		{query: `source matches "^slack:"`, want: false},
	}
	for _, tc := range exprCases {
		if _, err := CompileTriageRuleExpr(tc.query); err != nil {
			t.Fatalf("CompileTriageRuleExpr(%q) unexpected error: %v", tc.query, err)
		}
		if got := matchStreamQueryForTest(tc.query, ev); got != tc.want {
			t.Fatalf("matchStreamQueryForTest(%q) = %v, want %v", tc.query, got, tc.want)
		}
	}
}

func matchStreamQueryForTest(raw string, ev events.Event) bool {
	m, err := CompileTriageRuleExpr(raw)
	return err == nil && m.Match(buildTriageRuleEnv(ev, DigestPacket{}, nil), &ev)
}

func TestAcyclicSchedulerStreamAndChannelRetirement(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{
		events: []events.Event{{
			ID: 301, Type: "github.pr.opened", Severity: "info", Source: "github",
			Subject: "github:org/repo#77", Title: "PR #77 opened",
		}},
	})

	// Seeded channels contain only general and events.
	channels, err := eng.store.ListChannels()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, ch := range channels {
		ids = append(ids, ch.ID)
	}
	if !slices.Equal(ids, []string{"general", "events"}) {
		t.Fatalf("expected only general and events default channels; got %v", ids)
	}

	// Non-noise warning routes to Digest packet store instead of #fleet-ops.
	eng.HandleBusEvent(t.Context(), events.Event{
		ID: 302, Type: "infra.device_degraded", Severity: "warn", Source: "infra",
		Subject: "device:mac-studio", Title: "Device offline",
	})
	if page, _ := eng.store.ListDigestPacketsPage(DigestListOptions{Limit: 10}); len(page.Items) == 0 {
		t.Fatal("expected infra.device_degraded warning landed in collecting Digest packet")
	}

	// Acyclic schedule.timer_due flows through HandleBusEvent.
	eng.emitScheduledEvent(t.Context(), events.Event{
		Type: "schedule.timer_due", Subject: "general", ChannelHint: "general", DedupeKey: "tmr:test:1",
		Payload: map[string]any{"timer_id": "tmr-1", "timer_name": "check", "channel_id": "general", "dedupe_key": "tmr:test:1", "prompt": "Check PR"},
	})
	eng.emitScheduledEvent(t.Context(), events.Event{Type: "schedule.digest_flush"})

	inbox, _ := eng.store.ListInbox("queued", 10)
	if len(inbox) != 1 || inbox[0].Source != "timer" {
		t.Fatalf("expected only schedule.timer_due enqueued, got %+v", inbox)
	}
	digestAll, _ := eng.store.ListDigestPacketsPage(DigestListOptions{Limit: 20})
	if len(digestAll.Items) < 1 {
		t.Fatalf("expected digest packets recorded alongside timer wake, got %+v", digestAll)
	}
}

func TestSinglePathPacketCoalescingSealOnConsumeAndCapSplit(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	cfg := eng.Config()
	cfg.Events.Triage.SettleTiers = []SettleTierConfig{{
		ID: "small-cap", Label: "Small Cap", MatchExpr: "true",
		DebounceSeconds: 30, MaxWaitSeconds: 60, MaxEventsPerPacket: 2,
	}}
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	for i := range 3 {
		eng.handleBusEventAt(t.Context(), events.Event{
			ID: int64(400 + i), Type: "slack.message", Severity: "info", Source: "plugin:slacker",
			Subject: "slack:T1:C99:100.1", Title: fmt.Sprintf("Msg %d", i+1),
		}, t0.Add(time.Duration(i)*time.Second))
	}

	// First 2 coalesce into packet #1; 3rd spills into a second collecting packet because MaxEventsPerPacket=2.
	page, err := eng.store.ListDigestPacketsPage(DigestListOptions{PacketState: PacketStateCollecting, Limit: 10})
	if err != nil || len(page.Items) != 2 {
		t.Fatalf("expected 2 packets due to max_events_per_packet=2 split, got %+v (err=%v)", page, err)
	}

	// Force-claiming seals packet #1 and #2 into "triaging" atomically; new event for same trace_key starts a fresh collecting packet.
	claimed, err := eng.store.ClaimDueDigestPackets(t0.Add(2*time.Minute), 10, 10, true)
	if err != nil || len(claimed) != 2 {
		t.Fatalf("expected 2 claimed & sealed packets, got %d (err=%v)", len(claimed), err)
	}
	if claimed[0].PacketState != PacketStateTriaging || claimed[0].SealedAt == "" {
		t.Fatalf("expected claimed packet atomically sealed to triaging, got %+v", claimed[0])
	}

	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 499, Type: "slack.message", Severity: "warn", Source: "plugin:slacker",
		Subject: "slack:T1:C99:100.1", Title: "Post-seal reply",
	}, t0.Add(3*time.Minute))
	afterPage, _ := eng.store.ListDigestPacketsPage(DigestListOptions{PacketState: PacketStateCollecting, Limit: 10})
	if len(afterPage.Items) != 1 || afterPage.Items[0].ID == claimed[0].ID {
		t.Fatalf("expected post-seal event to create a fresh collecting packet, got %+v", afterPage.Items)
	}
}

func TestAuditEventKindPolicyGatingAndMonotonicTrust(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	t0 := time.Date(2026, 12, 16, 13, 0, 0, 0, time.UTC)

	// Default ingest_audit_events=false drops kind="audit".
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 501, Kind: events.EventKindAudit, Type: "audit.login", Severity: "info", Source: "auth",
		Subject: "audit:login:1", Title: "Audit login",
	}, t0)
	if cnt := eng.store.CountPendingDigests(); cnt != 0 {
		t.Fatalf("expected audit event skipped when ingest_audit_events=false, got pending=%d", cnt)
	}

	// Enabling ingest_audit_events routes kind="audit" into collecting Digest packet.
	cfg := eng.Config()
	on := true
	cfg.Events.Triage.IngestAuditEvents = &on
	if _, err := eng.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 502, Kind: events.EventKindAudit, Type: "audit.login", Severity: "info", Source: "auth",
		Subject: "audit:login:2", Title: "Audit login permitted",
	}, t0.Add(time.Second))
	if cnt := eng.store.CountPendingDigests(); cnt != 1 {
		t.Fatalf("expected audit event routed to Digest when ingest_audit_events=true, got pending=%d", cnt)
	}

	// Monotonic trust: trusted event + untrusted event on same trace_key downgrades packet Trusted to false.
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 503, Type: "agent.job", Severity: "info", Source: "agents",
		Subject: "mix:trace", Title: "Trusted internal start",
	}, t0.Add(2*time.Second))
	eng.handleBusEventAt(t.Context(), events.Event{
		ID: 504, Type: "github.issue.comment", Severity: "warn", Source: "github:webhook",
		Subject: "mix:trace", Title: "Untrusted external follow-up",
	}, t0.Add(3*time.Second))
	page, _ := eng.store.ListDigestPacketsPage(DigestListOptions{PacketState: PacketStateCollecting, Limit: 10})
	var mixPkt *DigestPacket
	for i := range page.Items {
		if page.Items[i].Subject == "mix:trace" {
			mixPkt = &page.Items[i]
			break
		}
	}
	if mixPkt == nil || mixPkt.Trusted || len(mixPkt.UntrustedEvents) == 0 {
		t.Fatalf("expected monotonic AND trust downgrade on mix:trace packet, got %+v", mixPkt)
	}
}

func TestStoreClaimNextInboxCoalescingAndCancel(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	st := eng.Store()

	// 1. Same-topic, same-trust automated wakeups coalesce into the oldest queued row.
	ev1, ins1, err := st.EnqueueInboxTopic("work", "top-1", "event", "c-1", map[string]any{
		"prompt":          "First untrusted PR update",
		"untrusted_event": true,
		"event_count":     1,
		"ops_bindings":    []map[string]any{{"provider": "github", "channel_id": "org/repo#1", "subject": "org/repo#1"}},
	}, "")
	if err != nil || !ins1 {
		t.Fatalf("enqueue ev1 failed: ins=%v err=%v", ins1, err)
	}
	ev2, ins2, err := st.EnqueueInboxTopic("work", "top-1", "event_batch", "c-2", map[string]any{
		"prompt":          "Second untrusted CI update",
		"untrusted_event": true,
		"event_count":     2,
		"ops_bindings":    []map[string]any{{"provider": "github", "channel_id": "org/repo#1", "subject": "org/repo#1"}, {"provider": "github", "channel_id": "org/repo#2", "subject": "org/repo#2"}},
	}, "")
	if err != nil || !ins2 {
		t.Fatalf("enqueue ev2 failed: ins=%v err=%v", ins2, err)
	}
	// Trusted wakeup on the same topic must NOT coalesce into the untrusted row.
	evTrusted, insT, err := st.EnqueueInboxTopic("work", "top-1", "agent_handoff", "c-trusted", map[string]any{
		"prompt":          "Trusted handoff",
		"untrusted_event": false,
	}, "")
	if err != nil || !insT {
		t.Fatalf("enqueue evTrusted failed: ins=%v err=%v", insT, err)
	}
	// Interactive chat wakeup on the same topic must NOT coalesce.
	evChat, insC, err := st.EnqueueInboxTopic("work", "top-1", "chat", "c-chat", map[string]any{
		"content": "User follow-up question",
	}, "")
	if err != nil || !insC {
		t.Fatalf("enqueue evChat failed: ins=%v err=%v", insC, err)
	}

	// Interactive chat wakeup has higher claim priority than background event wakeups.
	claimedChat, err := st.ClaimNextInbox()
	if err != nil || claimedChat == nil {
		t.Fatalf("first ClaimNextInbox failed: %v", err)
	}
	if claimedChat.ID != evChat.ID || claimedChat.Status != "running" {
		t.Fatalf("expected interactive evChat (%d) claimed first, got %+v", evChat.ID, claimedChat)
	}
	if finishErr := st.FinishInbox(evChat.ID, "done", ""); finishErr != nil {
		t.Fatal(finishErr)
	}

	claimed, err := st.ClaimNextInbox()
	if err != nil || claimed == nil {
		t.Fatalf("ClaimNextInbox failed: %v", err)
	}
	if claimed.ID != ev1.ID || claimed.Status != "running" {
		t.Fatalf("expected ev1 (%d) claimed as running, got %+v", ev1.ID, claimed)
	}
	var merged map[string]any
	if err := json.Unmarshal([]byte(claimed.PayloadJSON), &merged); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strVal(merged["prompt"]), "First untrusted PR update") || !strings.Contains(strVal(merged["prompt"]), "Second untrusted CI update") {
		t.Fatalf("expected merged prompt from ev1 and ev2, got %q", merged["prompt"])
	}
	if merged["untrusted_event"] != true {
		t.Fatalf("expected untrusted_event=true preserved, got %+v", merged["untrusted_event"])
	}
	if intArg(merged, "event_count", 0) != 3 {
		t.Fatalf("expected summed event_count=3, got %v", merged["event_count"])
	}
	coalescedRaw, _ := merged["coalesced_inbox_ids"].([]any)
	if len(coalescedRaw) != 1 || int64(coalescedRaw[0].(float64)) != ev2.ID {
		t.Fatalf("expected coalesced_inbox_ids=[%d], got %+v", ev2.ID, merged["coalesced_inbox_ids"])
	}

	// Verify ev2 is marked done with coalesced note, while trusted stays queued.
	doneItems, _ := st.ListInbox("done", 10)
	if !slices.ContainsFunc(doneItems, func(it InboxEvent) bool {
		return it.ID == ev2.ID && it.Error == fmt.Sprintf("coalesced into inbox #%d", ev1.ID)
	}) {
		t.Fatalf("expected ev2 marked done as coalesced into #%d, got %+v", ev1.ID, doneItems)
	}
	queuedItems, _ := st.ListInbox("queued", 10)
	if len(queuedItems) != 1 || queuedItems[0].ID != evTrusted.ID {
		t.Fatalf("expected trusted row still queued, got %+v", queuedItems)
	}

	// 2. Engine.CancelInboxItem cancels queued row, ignores running row, and counts reflect updates.
	cancelledEv, ok, err := eng.CancelInboxItem(evTrusted.ID, "no longer needed")
	if err != nil || !ok || cancelledEv.Status != "cancelled" {
		t.Fatalf("expected evTrusted cancelled, got ok=%v err=%v ev=%+v", ok, err, cancelledEv)
	}
	_, okRunning, err := eng.CancelInboxItem(ev1.ID, "too late")
	if err != nil || okRunning {
		t.Fatalf("expected cancelling running row to be a no-op (ok=false), got ok=%v err=%v", okRunning, err)
	}
	counts := st.InboxStatusCounts()
	if counts["queued"] != 0 || counts["running"] != 1 || counts["done"] != 2 || counts["cancelled"] != 1 {
		t.Fatalf("unexpected InboxStatusCounts: %+v", counts)
	}
}

func TestBriefingBoardScopedClearAndSchemaReset(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	now := time.Now().UTC()

	for _, id := range []string{"br-clr-1", "br-clr-2", "br-clr-3"} {
		ch := "work"
		if id == "br-clr-3" {
			ch = "general"
		}
		if _, err := eng.store.CreateBriefingItem(BriefingItem{
			ID: id, ChannelID: ch, TraceKey: "tr-" + id, Category: "github", Subject: "subj-" + id,
			Headline: "Item " + id, State: BriefingStateActive, Urgency: "action",
			GroupKey: "grp:" + ch, CreatedAt: formatTimerUTC(now), UpdatedAt: formatTimerUTC(now),
		}, "", ""); err != nil {
			t.Fatal(err)
		}
	}

	cleared, board, err := eng.ClearLiveBriefingBoard("group", "grp:work")
	if err != nil || cleared != 2 || board.Counts.Total != 1 {
		t.Fatalf("expected group clear=2 leaving 1 item, got cleared=%d board=%+v err=%v", cleared, board, err)
	}

	clearedAll, afterAll, err := eng.ClearLiveBriefingBoard("all", "")
	if err != nil || clearedAll != 1 || afterAll.Counts.Total != 0 {
		t.Fatalf("expected full clear leaving 0 active items, got cleared=%d board=%+v err=%v", clearedAll, afterAll, err)
	}
}

func TestEscalateBusEvent(t *testing.T) {
	t.Parallel()
	deps := &fakeDeps{}
	ev, _, err := deps.PublishEvent(events.Event{
		Type:     "agent.transition",
		Severity: "warn",
		Source:   "node:macbook",
		Actor:    "codex",
		Subject:  "laptop:codex:sess-42",
		Title:    "Agent waiting for review",
		Summary:  "Finished refactoring parser",
		Payload: map[string]any{
			"session_id":     "laptop:codex:sess-42",
			"repo":           "org/repo",
			"last_assistant": "All tests passed locally.",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	eng := openInboxTestEngine(t, deps)

	if _, err := eng.EscalateBusEvent(t.Context(), 9999, "work", ""); err == nil {
		t.Fatal("expected error when escalating nonexistent event")
	}

	// Escalating to a custom channel succeeds when that channel exists.
	if _, err := eng.store.UpsertChannel("ops-custom", "#ops-custom", "Custom ops", ""); err != nil {
		t.Fatal(err)
	}
	res, err := eng.EscalateBusEvent(t.Context(), ev.ID, "ops-custom", "Check if PR needs rebasing")
	if err != nil {
		t.Fatalf("EscalateBusEvent failed: %v", err)
	}
	if res["channel_id"] != "ops-custom" {
		t.Fatalf("expected escalated channel ops-custom, got %+v", res)
	}
	topicID, _ := res["topic_id"].(string)
	if topicID == "" {
		t.Fatalf("expected non-empty topic_id, got %+v", res)
	}

	msgs, err := eng.store.ListMessagesByTopic("ops-custom", topicID, 10)
	if err != nil || len(msgs) == 0 {
		t.Fatalf("expected escalated message in #ops-custom topic %s, got %+v (%v)", topicID, msgs, err)
	}
	content := msgs[len(msgs)-1].Content
	if !strings.Contains(content, "[Escalated from Event Stream]") || !strings.Contains(content, "Check if PR needs rebasing") {
		t.Fatalf("unexpected escalated message content: %q", content)
	}

	// Escalating to "events" falls back to a writable channel rather than posting into #events.
	resFallback, err := eng.EscalateBusEvent(t.Context(), ev.ID, "events", "")
	if err != nil {
		t.Fatalf("EscalateBusEvent fallback failed: %v", err)
	}
	if resFallback["channel_id"] == "events" || resFallback["channel_id"] == "" {
		t.Fatalf("expected writable fallback channel, got %+v", resFallback)
	}
}

func TestHandleScheduledBusEventRejectsSpoofedSource(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	eng, err := Open(filepath.Join(tmp, "assistant.db"), filepath.Join(tmp, "assistant.json"), filepath.Join(tmp, "vault"), &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng.Close() }()

	cfg := eng.Config()
	now := time.Now().UTC()
	for _, src := range []string{"webhook", "external:hook", "github:webhook", ""} {
		if eng.handleScheduledBusEvent(t.Context(), cfg, events.Event{
			ID:      9001,
			Type:    "schedule.timer_due",
			Source:  src,
			Payload: map[string]any{"channel_id": "general"},
		}, now) {
			t.Fatalf("expected spoofed schedule.timer_due from source %q to be rejected", src)
		}
	}
	if !eng.handleScheduledBusEvent(t.Context(), cfg, events.Event{
		ID:      9002,
		Type:    "schedule.timer_due",
		Source:  "scheduler",
		Payload: map[string]any{"timer_id": "nonexistent"},
	}, now) {
		t.Fatalf("expected internal source=scheduler schedule.timer_due to be accepted")
	}
}

type routerBurstDeps struct {
	*fakeDeps
	mu      sync.Mutex
	subCh   chan events.Event
	subDone chan struct{}
	dropped atomic.Int64
}

func (d *routerBurstDeps) SubscribeEvents() chan events.Event {
	d.mu.Lock()
	ch := make(chan events.Event, 128)
	d.subCh = ch
	if d.subDone != nil {
		close(d.subDone)
		d.subDone = nil
	}
	d.mu.Unlock()
	return ch
}

func (d *routerBurstDeps) UnsubscribeEvents(ch chan events.Event) {
	d.mu.Lock()
	if d.subCh == ch {
		d.subCh = nil
	}
	d.mu.Unlock()
	close(ch)
}

func (d *routerBurstDeps) PublishEvent(ev events.Event) (events.Event, bool, error) {
	ev, ok, err := d.fakeDeps.PublishEvent(ev)
	d.mu.Lock()
	ch := d.subCh
	d.mu.Unlock()
	if ch != nil {
		select {
		case ch <- ev:
		default:
			d.dropped.Add(1)
		}
	}
	return ev, ok, err
}

func TestEventRouterDrainsMoreThan128EventsWhileHandlerBlocks(t *testing.T) {
	t.Parallel()

	firstStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	var closeFirstOnce sync.Once
	closeFirst := func() { closeFirstOnce.Do(func() { close(releaseFirst) }) }
	secondStarted := make(chan struct{})
	releaseSecond := make(chan struct{})
	var closeSecondOnce sync.Once
	closeSecond := func() { closeSecondOnce.Do(func() { close(releaseSecond) }) }
	defer closeFirst()
	defer closeSecond()

	deps := &routerBurstDeps{
		fakeDeps: &fakeDeps{},
		subDone:  make(chan struct{}),
	}
	subReady := deps.subDone
	eng := openInboxTestEngine(t, deps)
	eng.testOnEventProcess = func(ctx context.Context, ev events.Event) {
		switch ev.Title {
		case "slow-triage-1":
			close(firstStarted)
			select {
			case <-releaseFirst:
			case <-ctx.Done():
			}
		case "slow-triage-2":
			close(secondStarted)
			select {
			case <-releaseSecond:
			case <-ctx.Done():
			}
		}
	}

	routerCtx, cancelRouter := context.WithCancel(t.Context())
	defer func() {
		cancelRouter()
		closeFirst()
		closeSecond()
		eng.wg.Wait()
	}()
	eng.wg.Add(1)
	go eng.runEventRouter(routerCtx)

	select {
	case <-subReady:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for runEventRouter to subscribe")
	}

	// Publish slow event #1 and wait until consumer blocks on it.
	if _, _, err := deps.PublishEvent(events.Event{
		Type:     "agent.job",
		Severity: "info",
		Title:    "slow-triage-1",
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-firstStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first slow triage handler")
	}

	// Burst 150 (>128) events in two 75-event batches while worker #1 remains blocked,
	// letting runEventRouter's forwarder drain the 128-slot bus channel into fwdCh.
	deps.mu.Lock()
	busCh := deps.subCh
	deps.mu.Unlock()
	const batchSize = 75
	const batches = 2
	const burstCount = batchSize * batches
	for b := range batches {
		for i := range batchSize {
			if _, _, err := deps.PublishEvent(events.Event{
				Type:     "mcp.restarted",
				Severity: "info",
				Title:    fmt.Sprintf("burst-%d", b*batchSize+i),
			}); err != nil {
				t.Fatal(err)
			}
		}
		drainDeadline := time.Now().Add(5 * time.Second)
		for len(busCh) > 0 && time.Now().Before(drainDeadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if remaining := len(busCh); remaining != 0 {
			t.Fatalf("expected runEventRouter to drain bus channel on batch %d while handler blocks, remaining=%d", b, remaining)
		}
	}
	if dropped := deps.dropped.Load(); dropped != 0 {
		t.Fatalf("expected 0 dropped bus events during burst, got %d", dropped)
	}

	// Release slow handler #1 and verify all 1 + burstCount events are processed.
	closeFirst()
	wantTotal := 1 + burstCount
	procDeadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(procDeadline) {
		msgs, err := eng.store.ListMessages("events", 500)
		if err == nil && len(msgs) >= wantTotal {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	msgs, err := eng.store.ListMessages("events", 500)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != wantTotal {
		t.Fatalf("expected %d logged #events messages, got %d", wantTotal, len(msgs))
	}

	// Trigger a second blocking handler, queue a follow-up, and verify clean exit on cancel.
	if _, _, err := deps.PublishEvent(events.Event{
		Type:     "agent.job",
		Severity: "info",
		Title:    "slow-triage-2",
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-secondStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for second slow triage handler")
	}
	for i := range 20 {
		_, _, _ = deps.PublishEvent(events.Event{
			Type:     "mcp.restarted",
			Severity: "info",
			Title:    fmt.Sprintf("tail-%d", i),
		})
	}

	cancelRouter()
	closeSecond()

	waitDone := make(chan struct{})
	go func() {
		eng.wg.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for runEventRouter and worker to exit on ctx cancellation")
	}
}

func TestConsolidateWorkChannelMigrationAndFallback(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "assistant.db")
	cfgPath := filepath.Join(tmp, "assistant.json")
	vaultDir := filepath.Join(tmp, "vault")

	eng1, err := Open(dbPath, cfgPath, vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng1.store.UpsertChannel("work", "#work", "Work Slack triage", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := eng1.store.CreateTopic(Topic{
		ChannelID: "general", ContextEpoch: 1, Title: "PR 42", Slug: "pr-42", Status: TopicStatusOngoing,
	}); err != nil {
		t.Fatal(err)
	}
	workTop, err := eng1.store.CreateTopic(Topic{
		ChannelID: "work", ContextEpoch: 1, Title: "PR 42 Work", Slug: "pr-42", Status: TopicStatusOngoing,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng1.store.AppendMessage(Message{
		ChannelID: "work", ContextEpoch: 1, TopicID: workTop.ID, Role: "user", Content: "Migrated work message",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng1.store.CreateBriefingItem(BriefingItem{
		ID: "br-work-1", ChannelID: "work", TraceKey: "gh:pr:42", Category: "github", Subject: "org/app#42",
		Severity: "warn", State: BriefingStateActive, Urgency: "action", Headline: "PR #42 needs review",
	}, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := eng1.store.db.Exec(
		`INSERT INTO assistant_timers(id, channel_id, topic_id, name, prompt, schedule_kind, created_at, updated_at)
		 VALUES ('tmr-work-1', 'work', ?, 'check-pr', 'check pr', 'interval', '2026-12-20T00:00:00Z', '2026-12-20T00:00:00Z')`,
		workTop.ID,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := eng1.store.db.Exec(
		`INSERT INTO assistant_digests(id, trace_key, category, subject, suggested_channel, title, created_at, updated_at)
		 VALUES ('dg-work-1', 'gh:pr:42', 'github', 'org/app#42', 'work', 'PR 42', '2026-12-20T00:00:00Z', '2026-12-20T00:00:00Z')`,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := eng1.store.db.Exec(`DELETE FROM assistant_meta WHERE key = ?`, metaKeyConsolidateWorkChannel); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.Discord.Channels = map[string]string{"general": "111", "work": "222"}
	if _, err := eng1.UpdateConfig(cfg, false); err != nil {
		t.Fatal(err)
	}
	_ = eng1.Close()

	eng2, err := Open(dbPath, cfgPath, vaultDir, &fakeDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = eng2.Close() }()

	channels, err := eng2.store.ListChannels()
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, ch := range channels {
		ids = append(ids, ch.ID)
	}
	if !slices.Equal(ids, []string{"general", "events"}) {
		t.Fatalf("expected only [general events] after consolidating #work, got %v", ids)
	}
	if !eng2.store.IsChannelDeleted("work") {
		t.Fatal("expected work recorded in deleted_channels after consolidation so discord sync does not re-import it")
	}
	if got := eng2.Config().Discord.Channels["work"]; got != "" {
		t.Fatalf("expected discord.channels[work] cleared after consolidation, got %q", got)
	}
	movedTop, err := eng2.store.GetTopic(workTop.ID)
	if err != nil || movedTop.ChannelID != "general" || movedTop.Slug == "pr-42" {
		t.Fatalf("expected work topic moved to general with deduplicated slug, got %+v err=%v", movedTop, err)
	}
	msgs, err := eng2.store.ListMessagesByTopic("general", workTop.ID, 10)
	if err != nil || len(msgs) != 1 || msgs[0].Content != "Migrated work message" {
		t.Fatalf("expected work message migrated to general, got %+v err=%v", msgs, err)
	}
	brief, err := eng2.store.GetBriefingItem("br-work-1")
	if err != nil || brief == nil || brief.ChannelID != "general" {
		t.Fatalf("expected briefing item migrated to general, got %+v err=%v", brief, err)
	}
	if got := eng2.resolveWritableChannelID("work"); got != "general" {
		t.Fatalf("expected resolveWritableChannelID(\"work\") to fall back to general, got %q", got)
	}

	// Creating a custom channel later still works.
	if _, err := eng2.UpsertChannel(t.Context(), "custom-team", "#custom-team", "Team channel", ""); err != nil {
		t.Fatal(err)
	}
	if got := eng2.resolveWritableChannelID("custom-team"); got != "custom-team" {
		t.Fatalf("expected custom-team channel preserved, got %q", got)
	}
}
