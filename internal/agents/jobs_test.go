package agents

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestAgentJobsLifecycleDedupeLeaseRetryCancelCleanup(t *testing.T) {
	h := openTestHub(t)
	ctx := context.Background()

	// 1. Enqueue + dedupe_key idempotency + message_key butter-finger dedupe.
	inserted, j1, err := h.EnqueueJobContext(ctx, Job{
		Source:       "slack",
		DedupeKey:    "Ev1",
		MessageKey:   "slack:default:C1:100.1",
		TargetDevice: "laptop",
		RepoPath:     "~/workspace/fleet",
		Harness:      "claude",
		SessionName:  "slack-c1-100-1",
		Prompt:       "fix bug",
	})
	if err != nil || !inserted || j1.ID == "" {
		t.Fatalf("enqueue j1 failed: inserted=%v job=%+v err=%v", inserted, j1, err)
	}
	inserted2, dup, err := h.EnqueueJobContext(ctx, Job{
		Source:       "slack",
		DedupeKey:    "Ev1",
		MessageKey:   "slack:default:C1:100.1",
		TargetDevice: "laptop",
		RepoPath:     "~/workspace/fleet",
		Harness:      "claude",
		SessionName:  "slack-c1-100-1",
		Prompt:       "fix bug",
	})
	if err != nil || inserted2 || dup.ID != j1.ID {
		t.Fatalf("expected dedupe_key hit: inserted=%v dup=%+v err=%v", inserted2, dup, err)
	}
	inserted3, msgDup, err := h.EnqueueJobContext(ctx, Job{
		Source:       "slack",
		DedupeKey:    "Ev2",
		MessageKey:   "slack:default:C1:100.1",
		TargetDevice: "mbpppf2",
		RepoPath:     "~/workspace/fleet",
		Harness:      "agy",
		SessionName:  "slack-c1-100-1",
		Prompt:       "butter finger",
	})
	if err != nil || inserted3 || msgDup.ID != j1.ID {
		t.Fatalf("expected message_key dedupe hit: inserted=%v got=%+v err=%v", inserted3, msgDup, err)
	}

	// 2. Claim with expired lease allows re-claim; valid receipt marks launched.
	claimed, err := h.WaitForJob(ctx, "laptop", 50*time.Millisecond, 10*time.Millisecond)
	if err != nil || claimed == nil || claimed.ID != j1.ID || claimed.AttemptCount != 1 {
		t.Fatalf("expected claim j1 attempt=1, got %+v err=%v", claimed, err)
	}
	time.Sleep(25 * time.Millisecond)
	// Expired lease can be re-claimed by laptop after passing WaitForJob (advance past lease_expires_at).
	_, _ = h.db.Exec(`UPDATE agent_jobs SET lease_expires_at = '2000-01-01T00:00:00+00:00' WHERE id = ?`, j1.ID)
	reclaimed, err := h.WaitForJob(ctx, "laptop", 50*time.Millisecond, time.Minute)
	if err != nil || reclaimed == nil || reclaimed.ID != j1.ID || reclaimed.AttemptCount != 2 {
		t.Fatalf("expected reclaim j1 attempt=2, got %+v err=%v", reclaimed, err)
	}
	launched, err := h.RecordJobReceipt("laptop", JobReceipt{
		JobID: j1.ID, ReceiptID: "r-1", SessionName: j1.SessionName, Backend: "rex", Status: "launched",
	})
	if err != nil || launched.Status != "launched" || launched.Backend != "rex" {
		t.Fatalf("expected launched receipt, got %+v err=%v", launched, err)
	}

	// 3. Failed/cancelled message_key allows replacement; RetryJob returns 409 conflict while replacement active.
	_, failJob, err := h.EnqueueJobContext(ctx, Job{
		Source: "slack", DedupeKey: "EvF1", MessageKey: "slack:default:C2:200.1",
		TargetDevice: "laptop", RepoPath: "/tmp", Harness: "claude", SessionName: "s-fail", Prompt: "try 1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.CancelJob(failJob.ID); err != nil {
		t.Fatal(err)
	}
	insRep, rep, err := h.EnqueueJobContext(ctx, Job{
		Source: "slack", DedupeKey: "EvF2", MessageKey: "slack:default:C2:200.1",
		TargetDevice: "laptop", RepoPath: "/tmp", Harness: "agy", SessionName: "s-rep", Prompt: "try 2",
	})
	if err != nil || !insRep || rep.ID == failJob.ID {
		t.Fatalf("expected replacement after cancel: ins=%v rep=%+v err=%v", insRep, rep, err)
	}
	if _, err := h.RetryJob(failJob.ID); err == nil {
		t.Fatal("expected RetryJob 409 conflict while replacement active")
	} else if ae, ok := errors.AsType[*AgentError](err); !ok || ae.HTTPStatus() != 409 {
		t.Fatalf("expected 409 AgentError, got %T (%v)", err, err)
	}

	// 4. Cleanup terminal jobs preserves queued jobs.
	_, queuedStay, _ := h.EnqueueJobContext(ctx, Job{
		Source: "ui", TargetDevice: "laptop", RepoPath: "/tmp", Harness: "codex", SessionName: "ui-keep", Prompt: "keep",
	})
	pruned, _, err := h.CleanupJobs(0, true)
	if err != nil || pruned != 2 {
		t.Fatalf("expected 2 terminal jobs pruned (j1 + failJob), got %d (err=%v)", pruned, err)
	}
	if got, _ := h.GetJob(queuedStay.ID); got == nil || got.Status != "queued" {
		t.Fatalf("cleanup pruned active ui job: %+v", got)
	}

	// 5. Close wakes blocked WaitForJob.
	h2, err := Open(filepath.Join(t.TempDir(), "agents2.db"))
	if err != nil {
		t.Fatal(err)
	}
	waitErr := make(chan error, 1)
	go func() {
		_, wErr := h2.WaitForJob(ctx, "laptop", 10*time.Second, time.Minute)
		waitErr <- wErr
	}()
	time.Sleep(30 * time.Millisecond)
	_ = h2.Close()
	select {
	case wErr := <-waitErr:
		if wErr == nil {
			t.Fatal("expected WaitForJob error when hub closes")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not wake WaitForJob")
	}
}

func TestRoutingSelectsLeastAgentsRoundRobinOnlineAndTrackedPathAffinity(t *testing.T) {
	h := openTestHub(t)
	active := map[string]bool{"mini": true, "laptop": true, "mbpppf2": true}

	// Error immutability when updating routing config with invalid policy.
	prev := RoutingConfig{
		Devices:         map[string]DeviceWorkspace{"mini": {WorkspaceDir: "~/workspace"}},
		DefaultDevices:  []string{"mini"},
		DefaultStrategy: StrategyLeastAgents,
		DefaultPolicy:   "auto",
	}
	if _, err := ApplyRoutingUpdate(prev, RoutingConfigUpdate{
		DefaultDevices: &[]string{"laptop"},
		DefaultPolicy:  new("invalid"),
	}, active); err == nil {
		t.Fatal("expected error for invalid default_policy")
	}
	if prev.DefaultDevices[0] != "mini" {
		t.Fatalf("prev mutated on error: %+v", prev)
	}

	// Configure multi-device pool (mini, laptop, mbpppf2) where only laptop and mini have ~/workspace/fleet tracked.
	cfg, err := ApplyRoutingUpdate(RoutingConfig{}, RoutingConfigUpdate{
		Devices: map[string]DeviceWorkspace{
			"mini":    {WorkspaceDir: "~/workspace"},
			"laptop":  {WorkspaceDir: "~/workspace"},
			"mbpppf2": {WorkspaceDir: "~/workspace"},
		},
		DefaultDevices:  &[]string{"mini", "laptop", "mbpppf2"},
		DefaultStrategy: new(StrategyLeastAgents),
	}, active)
	if err != nil {
		t.Fatal(err)
	}

	// Online workers: laptop and mbpppf2 are online (mini offline).
	_ = h.UpsertWorker("laptop", 10, true, "")
	_ = h.UpsertWorker("mbpppf2", 20, true, "")

	// Laptop has ~/workspace/fleet tracked, mbpppf2 only has ~/workspace/other -> fleet narrows to laptop even though laptop has 1 live agent!
	if err := h.RecordPath("laptop", "/Users/dat/workspace/fleet", "fleet", "heartbeat", false); err != nil {
		t.Fatal(err)
	}
	if err := h.RecordPath("mbpppf2", "/Users/dat/workspace/other", "other", "heartbeat", false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Heartbeat(HeartbeatParams{Device: "laptop", Harness: "claude", RawID: "l1", State: "working"}); err != nil {
		t.Fatal(err)
	}

	dev, repo, _, err := SelectTargetDevice(cfg, "default", nil, "", "fleet", h, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if dev != "laptop" || repo != "~/workspace/fleet" {
		t.Fatalf("expected tracked-path affinity to pick laptop:~/workspace/fleet, got %s:%s", dev, repo)
	}

	// Without matching repo path filter (repo="shared-new"), online preference skips offline mini and least_agents picks 0-load mbpppf2.
	dev2, repo2, _, err := SelectTargetDevice(cfg, "default", nil, "", "shared-new", h, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if dev2 != "mbpppf2" || repo2 != "~/workspace/shared-new" {
		t.Fatalf("expected least_agents online mbpppf2:~/workspace/shared-new, got %s:%s", dev2, repo2)
	}

	// Round-robin rotates across online candidates.
	_ = h.SetLastDevice("rr-scope", "laptop")
	devRR, _, _, err := SelectTargetDevice(cfg, "rr-scope", []string{"laptop", "mbpppf2"}, StrategyRoundRobin, "shared-new", h, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if devRR != "mbpppf2" {
		t.Fatalf("expected round_robin after laptop to pick mbpppf2, got %s", devRR)
	}
}
