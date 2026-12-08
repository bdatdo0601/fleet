package core

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestHandoffSessionRoutingAndAuth(t *testing.T) {
	f, tmp, _ := newTestFleet(t)

	_, lapPub := makeKeypair(t, tmp, "laptop")
	if _, err := f.Approve(ApproveOpts{
		Name: "laptop", Pubkey: lapPub, Kind: "mac", Group: "managed", Passphrase: testPassphrase,
	}); err != nil {
		t.Fatal(err)
	}
	_, officePub := makeKeypair(t, tmp, "office")
	if _, err := f.Approve(ApproveOpts{
		Name: "office", Pubkey: officePub, Kind: "mac", Group: "managed", Passphrase: testPassphrase,
	}); err != nil {
		t.Fatal(err)
	}

	sess, err := f.Agents.ApplyNodeEvent("office", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness:      "claude",
			Backend:      agents.BackendRex,
			RawID:        "sess-ho-1",
			Name:         "api-refactor",
			ExplicitName: true,
			Repo:         "fleet",
			Branch:       "feat/handoff",
			GitDiffStat:  "2 files changed",
			State:        "working",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Register pending assistant watch on #general topic-42.
	if _, err := f.Agents.CreateWatch(agents.CreateWatchParams{
		WatcherDevice:  agents.AssistantDevice,
		WatcherSession: agents.AssistantSessionID("general"),
		TopicID:        "topic-42",
		Target:         "office/api-refactor",
		AllowPending:   true,
		PendingOnly:    true,
	}); err != nil {
		t.Fatal(err)
	}

	officeDev := &registry.Device{Name: "office", Grp: "managed"}
	laptopDev := &registry.Device{Name: "laptop", Grp: "managed"}

	// Non-admin device cannot hand off another device's session.
	if _, err := f.HandoffSession(context.Background(), laptopDev, sess.SessionID, HandoffRequest{
		Message: "hijack",
	}); err == nil {
		t.Fatal("expected 403 for cross-device handoff")
	} else if fe, ok := errors.AsType[*FleetError](err); !ok || fe.Status != 403 {
		t.Fatalf("expected 403 FleetError, got %v", err)
	}

	// Invalid status rejected with 400.
	if _, err := f.HandoffSession(context.Background(), officeDev, sess.SessionID, HandoffRequest{
		Message: "bad status",
		Status:  "bogus",
	}); err == nil {
		t.Fatal("expected 400 for invalid handoff status")
	} else if fe, ok := errors.AsType[*FleetError](err); !ok || fe.Status != 400 {
		t.Fatalf("expected 400 FleetError, got %v", err)
	}

	// Non-admin device hands off its own session -> routes to watched #general + topic-42.
	res, err := f.HandoffSession(context.Background(), officeDev, sess.SessionID, HandoffRequest{
		Message:  "Tests pass and branch is pushed.",
		NextStep: "Open PR and post link.",
		Status:   "needs_input",
	})
	if err != nil {
		t.Fatalf("HandoffSession failed: %v", err)
	}
	if !res.OK || res.ChannelID != "general" || res.TopicID != "topic-42" || res.Status != "needs_input" || res.WatchID == "" {
		t.Fatalf("unexpected HandoffResult: %+v", res)
	}

	evts, err := f.Events.List(events.Filter{TypePrefix: "agent.handoff", Limit: 5})
	if err != nil || len(evts) != 1 {
		t.Fatalf("expected 1 agent.handoff event, got %+v err=%v", evts, err)
	}
	ev := evts[0]
	if ev.Severity != "warn" || ev.ChannelHint != "general" || ev.Payload["topic_id"] != "topic-42" || ev.Payload["next_step"] != "Open PR and post link." {
		t.Fatalf("unexpected agent.handoff event: %+v", ev)
	}

	// Explicit channel override drops unrelated watch topic_id.
	resOverride, err := f.HandoffSession(context.Background(), officeDev, sess.SessionID, HandoffRequest{
		Message: "Moving ops note to fleet-ops",
		Channel: "#fleet-ops",
	})
	if err != nil {
		t.Fatalf("HandoffSession channel override failed: %v", err)
	}
	if resOverride.ChannelID != "fleet-ops" || resOverride.TopicID != "" {
		t.Fatalf("expected channel=fleet-ops and empty topic_id on override, got %+v", resOverride)
	}
}

func TestFollowUpAssistantTarget(t *testing.T) {
	f, tmp, _ := newTestFleet(t)

	_, officePub := makeKeypair(t, tmp, "office")
	if _, err := f.Approve(ApproveOpts{
		Name: "office", Pubkey: officePub, Kind: "mac", Group: "managed", Passphrase: testPassphrase,
	}); err != nil {
		t.Fatal(err)
	}
	officeDev := &registry.Device{Name: "office", Grp: "managed"}

	sess, err := f.Agents.ApplyNodeEvent("office", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness: "claude",
			Backend: agents.BackendRex,
			RawID:   "sess-fu-asst",
			State:   "working",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Agents.CreateWatch(agents.CreateWatchParams{
		WatcherDevice:  agents.AssistantDevice,
		WatcherSession: agents.AssistantSessionID("general"),
		TopicID:        "topic-fu-1",
		Target:         sess.SessionID,
	}); err != nil {
		t.Fatal(err)
	}

	// Non-admin without session --from is rejected.
	if _, err := f.FollowUpSession(context.Background(), officeDev, "office", "assistant", "hi", ""); err == nil {
		t.Fatal("expected 403 when non-admin calls follow-up assistant without session")
	}

	// Targeting bare "assistant" from watched session routes to watched channel (#general).
	fu, err := f.FollowUpSession(context.Background(), officeDev, sess.SessionID, "assistant", "Build ready for review", "")
	if err != nil {
		t.Fatalf("FollowUpSession assistant failed: %v", err)
	}
	if !fu.Accepted || fu.Device != agents.AssistantDevice || fu.SessionID != "assistant:general" || fu.Via != "event_bus" || fu.Mode != "handoff" {
		t.Fatalf("unexpected FollowUpResult: %+v", fu)
	}

	// Targeting explicit "assistant:fleet-ops" routes to #fleet-ops.
	fu2, err := f.FollowUpSession(context.Background(), InternalAdminCaller(), "", "assistant:fleet-ops", "Check node health", "")
	if err != nil {
		t.Fatalf("FollowUpSession assistant:fleet-ops failed: %v", err)
	}
	if fu2.SessionID != "assistant:fleet-ops" || !fu2.Accepted {
		t.Fatalf("unexpected admin assistant:fleet-ops result: %+v", fu2)
	}

	evts, _ := f.Events.List(events.Filter{TypePrefix: "agent.handoff", Limit: 5})
	if len(evts) != 2 || !strings.Contains(evts[0].Summary, "Check node health") {
		t.Fatalf("expected 2 agent.handoff events, got %+v", evts)
	}
}
