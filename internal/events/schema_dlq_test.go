package events

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEventV1SchemaNormalizationAndValidation(t *testing.T) {
	bus, err := Open(filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bus.Close() }()

	if len(EventSchemaJSON()) == 0 {
		t.Fatal("expected non-empty embedded schema JSON")
	}

	ev, created, err := bus.Publish(Event{
		Type:   "github.pr.opened",
		Source: "github:webhook",
		Actor:  "alice",
		Payload: map[string]any{
			"repo":         "owner/repo",
			"branch":       "feat/test",
			"pr_number":    "42",
			"html_url":     "https://github.com/owner/repo/pull/42",
			"repo_private": true,
			"tags":         []string{"ci", "pr"},
			"extra_custom": map[string]any{"nested": 123},
		},
	})
	if err != nil || !created {
		t.Fatalf("Publish failed: created=%v err=%v", created, err)
	}
	if ev.SchemaVersion != SchemaVersionV1 {
		t.Fatalf("expected schema_version %s, got %q", SchemaVersionV1, ev.SchemaVersion)
	}
	if ev.Kind != EventKindVCS {
		t.Fatalf("expected kind vcs, got %q", ev.Kind)
	}
	if ev.Title == "" || ev.OccurredAt == "" {
		t.Fatalf("expected defaulted title & occurred_at, got %+v", ev)
	}
	if ev.URL != "https://github.com/owner/repo/pull/42" || ev.Visibility != "private" {
		t.Fatalf("expected normalized url/visibility, got url=%q vis=%q", ev.URL, ev.Visibility)
	}
	if ev.Entity == nil || ev.Entity.Repo != "owner/repo" || ev.Entity.Branch != "feat/test" || ev.Entity.PRNumber != "42" {
		t.Fatalf("expected normalized entity, got %+v", ev.Entity)
	}

	listed, err := bus.List(Filter{ID: ev.ID, Limit: 1})
	if err != nil || len(listed) != 1 {
		t.Fatalf("List failed: %v", err)
	}
	if listed[0].Entity == nil || listed[0].Entity.Repo != "owner/repo" || listed[0].Visibility != "private" {
		t.Fatalf("expected persisted normalized envelope fields, got %+v", listed[0])
	}

	oversized := strings.Repeat("x", MaxPayloadBytes+10)
	if _, _, err := bus.Publish(Event{Type: "custom.big", Payload: map[string]any{"blob": oversized}}); err == nil {
		t.Fatal("expected error for oversized payload")
	}
}

func TestConsumerDLQIsolatesPoisonPillAndAdvancesCursor(t *testing.T) {
	bus, err := Open(filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bus.Close() }()

	ev1, _, err := bus.Publish(Event{Type: "github.pr.opened", Source: "github", Title: "Poison"})
	if err != nil {
		t.Fatal(err)
	}
	ev2, _, err := bus.Publish(Event{Type: "github.pr.merged", Source: "github", Title: "Healthy"})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var processed []int64
	doneCh := make(chan struct{})
	consumerDone := make(chan struct{})
	go func() {
		defer close(consumerDone)
		_ = RunConsumer(ctx, bus, ConsumerConfig{
			Name:        "test_consumer",
			MaxAttempts: 2,
			Backoff:     time.Millisecond,
			BatchSize:   10,
		}, func(_ context.Context, ev Event) error {
			if ev.ID == ev1.ID {
				return errors.New("boom poison")
			}
			if ev.ID == ev2.ID {
				processed = append(processed, ev.ID)
				close(doneCh)
			}
			return nil
		})
	}()

	select {
	case <-doneCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for healthy event after poison pill")
	}

	var cur int64
	var ok bool
	var curErr error
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		cur, ok, curErr = bus.GetConsumerCursor("test_consumer")
		if curErr == nil && ok && cur >= ev2.ID {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-consumerDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for consumer shutdown")
	}

	if len(processed) != 1 || processed[0] != ev2.ID {
		t.Fatalf("expected ev2 processed after poison pill, got %v", processed)
	}
	dead, err := bus.ListDeadEvents(DeadEventFilter{Consumer: "test_consumer", Status: DeadEventStatusDead})
	if err != nil || len(dead) != 1 {
		t.Fatalf("expected 1 dead event, got %+v err=%v", dead, err)
	}
	if dead[0].RawEventID != ev1.ID || dead[0].Attempts != 2 || dead[0].ErrorCode != DeadEventErrHandlerError {
		t.Fatalf("unexpected dead event record: %+v", dead[0])
	}
	if curErr != nil || !ok || cur < ev2.ID {
		t.Fatalf("expected cursor >= %d, got cur=%d ok=%v err=%v", ev2.ID, cur, ok, curErr)
	}

	updated, err := bus.MarkDeadEventStatus(dead[0].ID, DeadEventStatusReplayed, "replayed in test")
	if err != nil || updated.Status != DeadEventStatusReplayed || updated.ReplayedAt == "" {
		t.Fatalf("MarkDeadEventStatus failed: %+v err=%v", updated, err)
	}
}

func TestNormalizeEventKindBigBoiMessagingAndListFilters(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		evType string
		want   string
	}{
		{"bigboi.imessage.message", EventKindConversation},
		{"bigboi.signal.message", EventKindConversation},
		{"bigboi.gmessages.message", EventKindConversation},
		{"gmessages.message", EventKindConversation},
	} {
		if got := NormalizeEventKind("", tc.evType, nil); got != tc.want {
			t.Fatalf("NormalizeEventKind(%q) = %q, want %q", tc.evType, got, tc.want)
		}
	}

	bus, err := Open(t.TempDir() + "/events.db")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bus.Close() }()

	if _, _, err := bus.Publish(Event{
		Type:       "bigboi.signal.message",
		Kind:       EventKindConversation,
		Visibility: "private",
		Source:     "plugin:big-boi:signal",
		Title:      "Private signal ping",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := bus.Publish(Event{
		Type:       "bigboi.public.published",
		Kind:       EventKindCustom,
		Visibility: "public",
		Source:     "plugin:big-boi",
		Title:      "Site published",
	}); err != nil {
		t.Fatal(err)
	}

	convPrivate, err := bus.List(Filter{Kind: EventKindConversation, Visibility: "private"})
	if err != nil || len(convPrivate) != 1 || convPrivate[0].Type != "bigboi.signal.message" {
		t.Fatalf("expected 1 private conversation event, got %+v err=%v", convPrivate, err)
	}
}
