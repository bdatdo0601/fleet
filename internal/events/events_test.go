package events

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestPublishDedupeListAndSubscribe(t *testing.T) {
	bus, err := Open(filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bus.Close() }()

	sub := bus.Subscribe()
	defer bus.Unsubscribe(sub)

	ev1, ins, err := bus.Publish(Event{
		Type:      "agent.transition",
		Severity:  "warning",
		Source:    "agents",
		Actor:     "laptop",
		Subject:   "laptop:claude:1234",
		DedupeKey: "tr-1",
		Title:     "Agent waiting",
		Summary:   "Needs Bash permission",
		Payload:   map[string]any{"state": "waiting_permission"},
	})
	if err != nil || !ins || ev1.ID == 0 || ev1.Severity != "warn" {
		t.Fatalf("unexpected publish result: ev=%+v ins=%v err=%v", ev1, ins, err)
	}

	// Duplicate dedupe_key must be ignored without notifying subscribers.
	_, insDup, err := bus.Publish(Event{
		Type:      "agent.transition",
		Source:    "agents",
		DedupeKey: "tr-1",
	})
	if err != nil || insDup {
		t.Fatalf("expected dedupe ignore, got ins=%v err=%v", insDup, err)
	}

	ev2, ins2, err := bus.Publish(Event{
		Type:        "slacker.job",
		Severity:    "error",
		Source:      "slacker",
		Actor:       "office",
		Subject:     "job-1",
		ChannelHint: "fleet-ops",
		DedupeKey:   "slk-1",
		Title:       "Spawn failed",
	})
	if err != nil || !ins2 {
		t.Fatalf("publish ev2 failed: ins=%v err=%v", ins2, err)
	}

	select {
	case got := <-sub:
		if got.ID != ev1.ID {
			t.Fatalf("expected ev1 first on sub, got %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for ev1 on subscriber")
	}
	select {
	case got := <-sub:
		if got.ID != ev2.ID {
			t.Fatalf("expected ev2 second on sub, got %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for ev2 on subscriber")
	}
	select {
	case extra := <-sub:
		t.Fatalf("unexpected duplicate event on subscriber: %+v", extra)
	default:
	}

	// Filter by type prefix & severity.
	list, err := bus.List(Filter{TypePrefix: "agent.", Severity: "warn"})
	if err != nil || len(list) != 1 || list[0].ID != ev1.ID || list[0].Payload["state"] != "waiting_permission" {
		t.Fatalf("unexpected filtered list: %+v err=%v", list, err)
	}

	// SinceID returns newer events in ascending order.
	since, err := bus.List(Filter{SinceID: ev1.ID})
	if err != nil || len(since) != 1 || since[0].ID != ev2.ID {
		t.Fatalf("unexpected since list: %+v err=%v", since, err)
	}

	// Hierarchical colon-prefix source filtering: "slack" matches "slack:socket:work" and "slack:webhook",
	// while "agents" must not match "agents2".
	for _, item := range []Event{
		{Type: "slack.dm", Severity: "warn", Source: "slack:socket:work", DedupeKey: "s1", Title: "DM"},
		{Type: "slack.webhook", Severity: "info", Source: "slack:webhook", DedupeKey: "s2", Title: "Webhook"},
		{Type: "external.event", Severity: "info", Source: "agents2", DedupeKey: "a2", Title: "Other"},
	} {
		if _, _, err := bus.Publish(item); err != nil {
			t.Fatal(err)
		}
	}
	slackList, err := bus.List(Filter{Source: "slack"})
	if err != nil || len(slackList) != 2 {
		t.Fatalf("expected 2 slack events for prefix source filter, got %+v err=%v", slackList, err)
	}
	socketOnly, err := bus.List(Filter{Source: "slack:socket"})
	if err != nil || len(socketOnly) != 1 || socketOnly[0].Source != "slack:socket:work" {
		t.Fatalf("expected 1 slack:socket event, got %+v err=%v", socketOnly, err)
	}
	agentsOnly, err := bus.List(Filter{Source: "agents"})
	if err != nil || len(agentsOnly) != 1 || agentsOnly[0].Source != "agents" {
		t.Fatalf("expected agents filter not to match agents2, got %+v err=%v", agentsOnly, err)
	}
}

func TestPruneAndCloseSafety(t *testing.T) {
	bus, err := Open(filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}

	oldTS := time.Now().UTC().Add(-(RetentionDays + 2) * 24 * time.Hour).Format("2006-01-02T15:04:05+00:00")
	if _, ins, err := bus.Publish(Event{
		Type:      "infra.old",
		Source:    "infra",
		DedupeKey: "old-1",
		CreatedAt: oldTS,
	}); err != nil || !ins {
		t.Fatalf("insert old event failed: ins=%v err=%v", ins, err)
	}
	bus.mu.Lock()
	bus.lastPrune = time.Time{}
	bus.mu.Unlock()
	if _, _, err := bus.Publish(Event{Type: "infra.new", Source: "infra", DedupeKey: "new-1"}); err != nil {
		t.Fatal(err)
	}
	all, err := bus.List(Filter{})
	if err != nil || len(all) != 1 || all[0].DedupeKey != "new-1" {
		t.Fatalf("expected old event pruned, got %+v err=%v", all, err)
	}

	if err := bus.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := bus.Publish(Event{Type: "x"}); !errors.Is(err, errBusClosed) {
		t.Fatalf("expected errBusClosed on Publish, got %v", err)
	}
	if _, err := bus.List(Filter{}); !errors.Is(err, errBusClosed) {
		t.Fatalf("expected errBusClosed on List, got %v", err)
	}
}

func TestBusListByID(t *testing.T) {
	t.Parallel()
	bus, err := Open(filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bus.Close() }()

	first, created, err := bus.Publish(Event{Type: "infra.info", Source: "fleet", Title: "First"})
	if err != nil || !created {
		t.Fatalf("publish first failed: created=%v err=%v", created, err)
	}
	second, created, err := bus.Publish(Event{Type: "agent.transition", Source: "fleet", Title: "Second"})
	if err != nil || !created {
		t.Fatalf("publish second failed: created=%v err=%v", created, err)
	}

	got, err := bus.List(Filter{ID: first.ID, Limit: 1})
	if err != nil {
		t.Fatalf("List by ID failed: %v", err)
	}
	if len(got) != 1 || got[0].ID != first.ID || got[0].Title != "First" {
		t.Fatalf("expected only first event %d, got %+v", first.ID, got)
	}
	if second.ID == first.ID {
		t.Fatal("expected distinct event IDs")
	}
}

func TestListPageCursorPagination(t *testing.T) {
	t.Parallel()
	bus, err := Open(filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bus.Close() }()

	var ids []int64
	for i := 1; i <= 5; i++ {
		evType := "agent.transition"
		sev := "info"
		if i%2 == 0 {
			evType = "infra.alert"
			sev = "warn"
		}
		ev, ins, pErr := bus.Publish(Event{
			Type:      evType,
			Severity:  sev,
			Source:    "fleet",
			DedupeKey: fmt.Sprintf("page-%d", i),
			Title:     fmt.Sprintf("Event %d", i),
		})
		if pErr != nil || !ins {
			t.Fatalf("publish %d failed: ins=%v err=%v", i, ins, pErr)
		}
		ids = append(ids, ev.ID)
	}

	p1, more1, err := bus.ListPage(Filter{Limit: 2})
	if err != nil || !more1 || len(p1) != 2 || p1[0].ID != ids[4] || p1[1].ID != ids[3] {
		t.Fatalf("unexpected page 1: more=%v list=%+v err=%v", more1, p1, err)
	}

	p2, more2, err := bus.ListPage(Filter{BeforeID: p1[len(p1)-1].ID, Limit: 2})
	if err != nil || !more2 || len(p2) != 2 || p2[0].ID != ids[2] || p2[1].ID != ids[1] {
		t.Fatalf("unexpected page 2: more=%v list=%+v err=%v", more2, p2, err)
	}

	p3, more3, err := bus.ListPage(Filter{BeforeID: p2[len(p2)-1].ID, Limit: 2})
	if err != nil || more3 || len(p3) != 1 || p3[0].ID != ids[0] {
		t.Fatalf("unexpected page 3: more=%v list=%+v err=%v", more3, p3, err)
	}

	exact, moreExact, err := bus.ListPage(Filter{Limit: 5})
	if err != nil || moreExact || len(exact) != 5 {
		t.Fatalf("expected exact boundary hasMore=false len=5, got more=%v len=%d err=%v", moreExact, len(exact), err)
	}

	filtered1, fMore1, err := bus.ListPage(Filter{TypePrefix: "infra.", Severity: "warn", Limit: 1})
	if err != nil || !fMore1 || len(filtered1) != 1 || filtered1[0].ID != ids[3] {
		t.Fatalf("unexpected filtered page 1: more=%v list=%+v err=%v", fMore1, filtered1, err)
	}
	filtered2, fMore2, err := bus.ListPage(Filter{TypePrefix: "infra.", Severity: "warn", BeforeID: filtered1[0].ID, Limit: 1})
	if err != nil || fMore2 || len(filtered2) != 1 || filtered2[0].ID != ids[1] {
		t.Fatalf("unexpected filtered page 2: more=%v list=%+v err=%v", fMore2, filtered2, err)
	}
}

func TestListPageEscapesLikeWildcards(t *testing.T) {
	bus, err := Open(filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bus.Close() }()

	_, _, err = bus.Publish(Event{Type: "ops_real.ok", Source: "svc_a:w1", DedupeKey: "w-1", Title: "literal"})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = bus.Publish(Event{Type: "opsXreal.bad", Source: "svcXa:w2", DedupeKey: "w-2", Title: "wildcard-trap"})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = bus.Publish(Event{Type: "100%done", Source: "pct%src", DedupeKey: "w-3", Title: "percent"})
	if err != nil {
		t.Fatal(err)
	}

	gotType, _, err := bus.ListPage(Filter{TypePrefix: "ops_"})
	if err != nil || len(gotType) != 1 || gotType[0].Type != "ops_real.ok" {
		t.Fatalf("expected literal underscore TypePrefix match only, got %+v err=%v", gotType, err)
	}
	gotSrc, _, err := bus.ListPage(Filter{Source: "svc_a"})
	if err != nil || len(gotSrc) != 1 || gotSrc[0].Source != "svc_a:w1" {
		t.Fatalf("expected literal underscore Source match only, got %+v err=%v", gotSrc, err)
	}
	gotPct, _, err := bus.ListPage(Filter{TypePrefix: "100%"})
	if err != nil || len(gotPct) != 1 || gotPct[0].Type != "100%done" {
		t.Fatalf("expected literal percent TypePrefix match only, got %+v err=%v", gotPct, err)
	}
}

func TestObservedEventCategoriesExcludesLegacyGitHubSources(t *testing.T) {
	bus, err := Open(filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bus.Close() }()

	for _, ev := range []Event{
		{Type: "github.pr.opened", Source: "github:webhook", DedupeKey: "legacy-wh", Title: "Legacy PR"},
		{Type: "github.notification.mention", Source: "github:notifications", DedupeKey: "legacy-notif", Title: "Legacy notif"},
		{Type: "bigboi.github.pr.merged", Source: "github", DedupeKey: "bb-gh", Title: "Big Boi PR"},
		{Type: "bigboi.post.published", Source: "plugin:big-boi", DedupeKey: "bb-post", Title: "Blog post"},
	} {
		if _, _, err := bus.Publish(ev); err != nil {
			t.Fatal(err)
		}
	}

	cats, err := bus.ObservedEventCategories(50)
	if err != nil {
		t.Fatal(err)
	}
	if len(cats) != 2 {
		t.Fatalf("expected 2 non-legacy categories, got %+v", cats)
	}
	for _, cat := range cats {
		if cat.Source == "github:webhook" || cat.Source == "github:notifications" {
			t.Fatalf("expected legacy github source excluded from ObservedEventCategories, got %+v", cat)
		}
	}
}
