package assistant

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bdatdo0601/fleet/internal/events"
)

func watchCard(id, trace string, at time.Time) DigestItem {
	return DigestItem{
		ID: id, Category: "github", Subject: "org/repo", TraceKey: trace,
		Title: "Waiting for review", BriefingLine: "Review pending", BriefingUrgency: "action",
		Status: DigestStatusNotified, Revision: 1, ReviewedRevision: 1,
		CreatedAt: formatTimerUTC(at), UpdatedAt: formatTimerUTC(at),
		BriefingNextCheckAt: formatTimerUTC(at.Add(2 * time.Hour)),
	}
}

func checkBriefingJobs(t *testing.T, e *Engine, count int, latest ...string) InboxEvent {
	t.Helper()
	jobs, err := e.store.ListInbox("", 20)
	if err != nil || len(jobs) != count {
		t.Fatalf("want %d jobs, got %d (err %v)", count, len(jobs), err)
	}
	if count == 0 {
		return InboxEvent{}
	}
	var payload struct {
		IDs []string `json:"target_digest_ids"`
	}
	if err := json.Unmarshal([]byte(jobs[0].PayloadJSON), &payload); err != nil {
		t.Fatal(err)
	}
	if jobs[0].Source != briefingRecheckSource || !slices.Equal(payload.IDs, latest) {
		t.Fatalf("latest job %s targets %v, want recheck of %v", jobs[0].Source, payload.IDs, latest)
	}
	return jobs[0]
}

func TestBriefingChangedDigestAndRepeatingDeadline(t *testing.T) {
	t.Parallel()
	e := openInboxTestEngine(t, &fakeDeps{})
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	e.SetNowFunc(func() time.Time { return at.Add(time.Second) })
	seedNotifiedDigestItem(t, e, watchCard("pr1", "gh:pr:org/repo#1", at))
	seedNotifiedDigestItem(t, e, watchCard("pr2", "gh:pr:org/repo#2", at))
	activity := func(id int64, now time.Time) DigestItem {
		ev := events.Event{ID: id, Type: "github.pr.review", Subject: "org/repo", Title: "PR #1 review", Payload: map[string]any{"repo": "org/repo", "pr_number": 1}}
		saved, err := e.recordOpenDigestWithPriorityAt(t.Context(), "general", ev.Subject, ev.Title, "", "test", "", []events.Event{ev}, "info", now)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	commit := func(job InboxEvent, rev int) {
		_, err := e.execCommitBriefingUpdates(t.Context(), map[string]any{"updates": []briefingToolUpdateItem{{DigestID: "pr1", ExpectedRevision: rev, Outcome: "keep", NextCheckMinutes: 15}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.store.FinishInbox(job.ID, "done", ""); err != nil {
			t.Fatal(err)
		}
	}

	// The scheduler just ran. A changed revision bypasses the tick throttle.
	e.maybeRunDueBriefingRechecks(t.Context(), at)
	checkBriefingJobs(t, e, 0)
	first := activity(101, at.Add(time.Second))
	if first.ID != "pr1" || first.Revision != 2 {
		t.Fatalf("unexpected coalesce %+v", first)
	}
	job := checkBriefingJobs(t, e, 1, "pr1")
	commit(job, first.Revision)
	replay := activity(101, at.Add(time.Minute))
	if replay.BriefingNextCheckAt != formatTimerUTC(at.Add(15*time.Minute+time.Second)) {
		t.Fatalf("replay moved deadline %s", replay.BriefingNextCheckAt)
	}
	e.maybeRunDueBriefingRechecks(t.Context(), at.Add(14*time.Minute))
	checkBriefingJobs(t, e, 1, "pr1")
	e.maybeRunDueBriefingRechecks(t.Context(), at.Add(15*time.Minute+time.Second))
	timerJob := checkBriefingJobs(t, e, 2, "pr1")
	e.SetNowFunc(func() time.Time { return at.Add(15*time.Minute + time.Second) })
	commit(timerJob, first.Revision)
	e.maybeRunDueBriefingRechecks(t.Context(), at.Add(16*time.Minute))
	checkBriefingJobs(t, e, 2, "pr1")
	activity(102, at.Add(16*time.Minute+time.Second))
	checkBriefingJobs(t, e, 3, "pr1")
}

func TestBriefingFollowupDuringCheck(t *testing.T) {
	t.Parallel()
	e := openInboxTestEngine(t, &fakeDeps{})
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	card := watchCard("thread", "conv:slack:work:c1:100", at)
	card.Category, card.Subject = "slack", card.TraceKey
	card.Bindings = []TopicBinding{{Provider: "slack", Account: "work", ChannelID: "C1", RootTS: "100"}}
	var raw []DigestRawEvent
	for i := int64(1); i <= 6; i++ {
		raw = append(raw, DigestRawEvent{RawEventID: i, Title: "old", Trusted: true})
	}
	if _, err := e.store.UpsertDigestItemWithEvents(card, raw); err != nil {
		t.Fatal(err)
	}
	reply := func(id int64, account, thread, summary string) {
		ev := events.Event{ID: id, Type: "slack.reply", Subject: "slack:work:C1", Summary: summary, Payload: map[string]any{
			"conversation": map[string]any{"provider": "slack", "account": account, "channel_id": "C1", "signal": "reply", "thread_ts": thread},
		}}
		if err := e.processBusEvent(t.Context(), ev, at.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	reply(7, "other", "100", "different account")
	reply(8, "work", "200", "different thread")
	checkBriefingJobs(t, e, 0)
	reply(9, "work", "100", "first reply")
	first := checkBriefingJobs(t, e, 1, "thread")
	if !strings.Contains(first.PayloadJSON, "first reply") {
		t.Fatal("latest raw event missing")
	}
	claimed, err := e.store.ClaimNextInboxWithLimits(nil, true)
	if err != nil || claimed == nil || claimed.ID != first.ID {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	reply(10, "work", "100", "new evidence")
	reply(10, "work", "100", "new evidence")
	e.maybeRunDueBriefingRechecks(t.Context(), at.Add(2*time.Minute))
	checkBriefingJobs(t, e, 1, "thread")
	updated, committed, err := e.store.CommitDigestTriageDecision(card.ID, 2, TriageDigestUpdate{Status: DigestStatusHandled})
	if err != nil || committed || updated.Revision != 3 {
		t.Fatalf("expected stale commit, got %+v %v %v", updated, committed, err)
	}
	if err := e.store.FinishInbox(first.ID, "done", ""); err != nil {
		t.Fatal(err)
	}
	e.maybeRunDueBriefingRechecks(t.Context(), at.Add(3*time.Minute))
	next := checkBriefingJobs(t, e, 2, "thread")
	if !strings.Contains(next.PayloadJSON, "new evidence") {
		t.Fatal("pending revision lost")
	}
}

func TestBriefingSchedulerRecoversMissedWakeWithoutOverlap(t *testing.T) {
	t.Parallel()
	e := openInboxTestEngine(t, &fakeDeps{})
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	card := watchCard("busy", "trace:busy", at)
	card.BriefingNextCheckAt = formatTimerUTC(at)
	seedNotifiedDigestItem(t, e, card)
	if id, err := e.EnqueueBriefingWorkerJob(t.Context(), []DigestItem{card}, briefingSynthesizeSource, "research"); err != nil || id == 0 {
		t.Fatalf("enqueue: %d %v", id, err)
	}
	seedNotifiedDigestItem(t, e, watchCard("missed", "trace:missed", at))
	// Commit the digest change without delivering the in-process wake.
	if _, err := e.store.UpsertDigestItem(DigestItem{TraceKey: "trace:missed", Subject: "org/repo", UpdatedAt: formatTimerUTC(at)}); err != nil {
		t.Fatal(err)
	}
	e.maybeRunDueBriefingRechecks(t.Context(), at)
	checkBriefingJobs(t, e, 2, "missed")
	another := watchCard("another", "trace:another", at)
	another.BriefingNextCheckAt = formatTimerUTC(at)
	seedNotifiedDigestItem(t, e, another)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { e.enqueueDueBriefingRechecks(t.Context(), formatTimerUTC(at)) })
	}
	wg.Wait()
	checkBriefingJobs(t, e, 2, "missed")
}

func TestBriefingFollowupRespectsPendingTriageAndDisabledChecks(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	for _, pending := range []bool{true, false} {
		name := "disabled"
		if pending {
			name = "pending"
		}
		t.Run(name, func(t *testing.T) {
			e := openInboxTestEngine(t, &fakeDeps{})
			card := watchCard("thread", "conv:slack:work:c1:100", at)
			card.Category, card.Subject = "slack", card.TraceKey
			seedNotifiedDigestItem(t, e, card)
			if pending {
				// A separate urgent digest owns the follow-up until triage.
				if _, err := e.store.UpsertDigestItem(DigestItem{
					ID: "urgent", Category: card.Category, TraceKey: card.TraceKey,
					Subject: card.Subject, Severity: "error", UpdatedAt: formatTimerUTC(at),
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				cfg := e.Config()
				cfg.Events.Triage.Enabled = new(false)
				if _, err := e.UpdateConfig(cfg, false); err != nil {
					t.Fatal(err)
				}
			}
			ev := events.Event{ID: 90, Type: "slack.reaction", Payload: map[string]any{
				"conversation": map[string]any{"provider": "slack", "account": "work", "channel_id": "C1", "signal": "reaction", "thread_ts": "100"},
			}}
			if err := e.processBusEvent(t.Context(), ev, at); err != nil {
				t.Fatal(err)
			}
			e.maybeRunDueBriefingRechecks(t.Context(), at.Add(time.Minute))
			checkBriefingJobs(t, e, 0)
			current, err := e.store.GetDigestItem(card.ID)
			if err != nil || current == nil {
				t.Fatalf("load card: %v", err)
			}
			if pending && current.Revision != 1 {
				t.Fatal("follow-up applied to both pending triage and a live card")
			}
			if !pending && current.Revision != 2 {
				t.Fatal("disabled checks should still retain new evidence")
			}
		})
	}
}
