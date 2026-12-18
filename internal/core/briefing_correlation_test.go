package core

import (
	"context"
	"testing"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/registry"
)

func TestAgentTransitionAndHandoffEmitCanonicalEntityAndLinks(t *testing.T) {
	f, tmp, _ := newTestFleet(t)
	_, officePub := makeKeypair(t, tmp, "office")
	if _, err := f.Approve(ApproveOpts{
		Name:       "office",
		Pubkey:     officePub,
		Kind:       "mac",
		Group:      "managed",
		Passphrase: testPassphrase,
	}); err != nil {
		t.Fatal(err)
	}

	sess, err := f.Agents.ApplyNodeEvent("office", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness:      "claude",
			Backend:      agents.BackendRex,
			RawID:        "sess-corr-1",
			Name:         "feature-x",
			ExplicitName: true,
			Repo:         "fleet",
			GitRemoteURL: "git@github.com:bdatdo0601/fleet.git",
			Branch:       "feat/correlation-v5",
			State:        "working",
			ExternalLinks: []events.EventLink{{
				Rel:      "pr",
				Provider: "github",
				Label:    "PR #261",
				URL:      "https://github.com/bdatdo0601/fleet/pull/261",
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// State transition pushes an agent.transition event with canonical repo, branch, PR number, and links.
	_, err = f.Agents.ApplyNodeEvent("office", agents.NodeEventPush{
		Session: agents.SessionSnapshot{
			Harness:      "claude",
			Backend:      agents.BackendRex,
			RawID:        "sess-corr-1",
			Name:         "feature-x",
			ExplicitName: true,
			Repo:         "fleet",
			GitRemoteURL: "git@github.com:bdatdo0601/fleet.git",
			Branch:       "feat/correlation-v5",
			State:        "waiting_permission",
			ExternalLinks: []events.EventLink{{
				Rel:      "pr",
				Provider: "github",
				Label:    "PR #261",
				URL:      "https://github.com/bdatdo0601/fleet/pull/261",
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	transEvts, err := f.Events.List(events.Filter{TypePrefix: "agent.transition", Limit: 5})
	if err != nil || len(transEvts) == 0 {
		t.Fatalf("expected agent.transition event, got %+v err=%v", transEvts, err)
	}
	tev := transEvts[0]
	if tev.Entity == nil || tev.Entity.SessionID != sess.SessionID {
		t.Fatalf("expected Entity.SessionID=%q, got %+v", sess.SessionID, tev.Entity)
	}
	if tev.Entity.Repo != "bdatdo0601/fleet" || tev.Entity.Branch != "feat/correlation-v5" || tev.Entity.PRNumber != "261" {
		t.Fatalf("expected canonical repo/branch/pr_number=261, got %+v", tev.Entity)
	}
	if tev.Payload["git_remote_url"] != "https://github.com/bdatdo0601/fleet" {
		t.Fatalf("expected normalized git_remote_url in payload, got %+v", tev.Payload["git_remote_url"])
	}
	if len(tev.Links) == 0 {
		t.Fatalf("expected external links populated on agent.transition, got empty")
	}

	officeDev := &registry.Device{Name: "office", Grp: "managed"}
	res, err := f.HandoffSession(context.Background(), officeDev, sess.SessionID, HandoffRequest{
		Message:  "PR https://github.com/bdatdo0601/fleet/pull/261 ready for review.",
		NextStep: "Merge once checks finish.",
		Status:   "needs_input",
	})
	if err != nil || !res.OK {
		t.Fatalf("HandoffSession failed: res=%+v err=%v", res, err)
	}
	hoEvts, err := f.Events.List(events.Filter{TypePrefix: "agent.handoff", Limit: 5})
	if err != nil || len(hoEvts) != 1 {
		t.Fatalf("expected 1 agent.handoff event, got %+v err=%v", hoEvts, err)
	}
	hev := hoEvts[0]
	if hev.Entity == nil || hev.Entity.Repo != "bdatdo0601/fleet" || hev.Entity.PRNumber != "261" || hev.Entity.Branch != "feat/correlation-v5" {
		t.Fatalf("unexpected agent.handoff Entity: %+v", hev.Entity)
	}
	if len(hev.Links) == 0 {
		t.Fatalf("expected external links on agent.handoff, got empty")
	}
}
