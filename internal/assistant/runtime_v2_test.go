package assistant

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGoalsBudgetLimitedHaltAndResume(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	store := eng.store

	g, err := store.CreateGoal(Goal{
		ChannelID:     "general",
		Title:         "Monitor staging",
		Objective:     "Check staging health every hour",
		State:         GoalStateActive,
		TokenBudget:   100,
		CostBudgetUSD: 0.50,
		MaxRuns:       5,
	})
	if err != nil {
		t.Fatal(err)
	}
	ch, _ := store.GetChannel("general")

	if dispatched := eng.dispatchDueGoals(t.Context(), time.Now().UTC()); dispatched != 1 {
		t.Fatalf("expected 1 dispatched goal, got %d", dispatched)
	}

	// Exceed token budget in one round -> parks in budget_limited and posts action card.
	hit, updated := eng.accountGoalRoundUsage(t.Context(), *ch, "", g.ID, StreamUsage{
		PromptTokens:     80,
		CompletionTokens: 40,
		CostUSD:          0.01,
	})
	if !hit || updated == nil || updated.State != GoalStateBudgetLimited {
		t.Fatalf("expected budget_limited transition, hit=%v updated=%+v", hit, updated)
	}
	msgs, _ := store.ListMessages("general", 20)
	foundCard := false
	for _, m := range msgs {
		if m.Source == "goal_budget" && len(m.Widgets) > 0 && strings.Contains(m.Content, "budget_limited") {
			foundCard = true
		}
	}
	if !foundCard {
		t.Fatalf("expected goal_budget action widget message in #general, got %+v", msgs)
	}

	// While budget_limited, scheduler must not dispatch again.
	if dispatched := eng.dispatchDueGoals(t.Context(), time.Now().UTC().Add(2*time.Hour)); dispatched != 0 {
		t.Fatalf("expected 0 dispatches while budget_limited, got %d", dispatched)
	}

	// Add budget reactivates the goal.
	resumed, err := eng.ControlGoal(t.Context(), g.ID, "add_budget", 500, 1.0, 5)
	if err != nil || resumed.State != GoalStateActive || resumed.TokenBudget != 600 {
		t.Fatalf("expected reactivated goal with budget 600, got %+v err=%v", resumed, err)
	}
}

func TestDiscoverySingleSlotHITLWideningAndHandoff(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	store := eng.store

	p1, err := store.CreateDiscoveryPlan(DiscoveryPlan{
		ChannelID:       "general",
		Title:           "Check CI flakes",
		QueryPrompt:     "Look for flaky workflows",
		ScheduleSeconds: 600,
		AllowedTools:    []string{"fleet_list_agents"},
		Mode:            "read_only",
		Enabled:         true,
	})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := store.CreateDiscoveryPlan(DiscoveryPlan{
		ChannelID:       "general",
		Title:           "Check PR backlog",
		QueryPrompt:     "Look for stalled PRs",
		ScheduleSeconds: 600,
		AllowedTools:    []string{"fleet_list_agents"},
		Mode:            "read_only",
		Enabled:         true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Single-slot lock allows only 1 active run at a time.
	if n := eng.dispatchDueDiscoveryPlans(t.Context(), time.Now().UTC()); n != 1 {
		t.Fatalf("expected 1 discovery run dispatched, got %d", n)
	}
	if n := eng.dispatchDueDiscoveryPlans(t.Context(), time.Now().UTC().Add(time.Minute)); n != 0 {
		t.Fatalf("expected second discovery run blocked by single-slot lock, got %d", n)
	}
	runs, _ := store.ListDiscoveryRuns("", 10)
	if len(runs) != 1 {
		t.Fatalf("expected 1 discovery run, got %d", len(runs))
	}

	// Even after completing the run, an unconfirmed run_step cleanup keeps the slot locked.
	runRow, _, err := store.CreateOrResumeRun(501, "general", "", 1, "m1")
	if err != nil {
		t.Fatal(err)
	}
	_ = store.RecordRunStep(RunStep{
		RunID: runRow.ID, Round: 1, Seq: 1, Kind: RunStepToolIntent,
		CallID: "disc-c1", ToolName: "code_exec", ReplayPolicy: ReplayPolicyUnsafe, PayloadJSON: "{}",
	})
	_ = store.MarkStepInFlight(runRow.ID, 1, "disc-c1", CleanupRef{})
	drun := runs[0]
	drun.RunID = runRow.ID
	_, _ = store.UpdateDiscoveryRun(drun)

	done, err := eng.CompleteDiscoveryRun(drun.ID, "handoff", "Found 2 flaky jobs", []string{"ci-linux"})
	if err != nil || done.BriefingID == "" {
		t.Fatalf("expected briefing handoff id, got %+v err=%v", done, err)
	}
	if !store.HasActiveOrUnconfirmedDiscoveryRun() {
		t.Fatalf("expected single-slot lock held while cleanup is unconfirmed")
	}

	// Confirm cleanup releases the slot.
	_ = store.MarkStepReturned(runRow.ID, 1, "disc-c1", true)
	if store.HasActiveOrUnconfirmedDiscoveryRun() {
		t.Fatalf("expected single-slot lock released after cleanup confirmed")
	}

	// Feedback endpoint helper stores useful|noise.
	fb, err := eng.RecordDiscoveryFeedback(drun.ID, "useful")
	if err != nil || fb.Feedback != "useful" {
		t.Fatalf("expected feedback=useful, got %+v err=%v", fb, err)
	}

	// Widening allowed_tools with non-read-only tool triggers HITL naming the exact tool.
	tctx := &toolExecContext{
		ChannelID: "general",
		Source:    "chat",
		Config:    eng.Config(),
	}
	_, wErr := eng.execDiscoveryControlTool(map[string]any{
		"plan_id":       p1.ID,
		"action":        "update_tools",
		"allowed_tools": []any{"fleet_list_agents", "fleet_kill_agent"},
	}, `{}`, tctx)
	if wErr == nil || !strings.Contains(wErr.Error(), "fleet_kill_agent") {
		t.Fatalf("expected HITL error naming exact widened tool fleet_kill_agent, got %v", wErr)
	}
	_ = p2
}

func TestAgentRolesPrecedenceCeilingAndFrozenSnapshot(t *testing.T) {
	t.Parallel()
	eng := openInboxTestEngine(t, &fakeDeps{})
	repoDir := t.TempDir()

	// Vault lowest precedence.
	if _, err := eng.SaveVaultAgentRole("reviewer", "---\nname: Vault Reviewer\nmode: auto\nallowed_tools: [vault_read, fleet_kill_agent]\n---\nVault prompt\n"); err != nil {
		t.Fatal(err)
	}
	r1, err := eng.ResolveAgentRole("reviewer", repoDir)
	if err != nil || r1.Source != "vault:_agents" {
		t.Fatalf("expected vault:_agents, got %+v err=%v", r1, err)
	}

	// .agents/agents overrides Vault.
	agentsDir := filepath.Join(repoDir, ".agents", "agents")
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentsDir, "reviewer.md"), []byte("---\nname: Agents Reviewer\nmode: auto\nallowed_tools: [vault_read, fleet_kill_agent]\n---\nAgents prompt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r2, err := eng.ResolveAgentRole("reviewer", repoDir)
	if err != nil || r2.Source != "repo:.agents" {
		t.Fatalf("expected repo:.agents precedence, got %+v err=%v", r2, err)
	}

	// .fleet/agents overrides .agents/agents.
	fleetDir := filepath.Join(repoDir, ".fleet", "agents")
	if err := os.MkdirAll(fleetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fleetFile := filepath.Join(fleetDir, "reviewer.md")
	if err := os.WriteFile(fleetFile, []byte("---\nname: Fleet Reviewer\nmode: auto\nallowed_tools: [vault_read, fleet_kill_agent]\n---\nFleet v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r3, err := eng.ResolveAgentRole("reviewer", repoDir)
	if err != nil || r3.Source != "repo:.fleet" {
		t.Fatalf("expected repo:.fleet precedence, got %+v err=%v", r3, err)
	}

	// Ceiling intersection strictly narrows (auto -> read_only, removes fleet_kill_agent).
	snap, snapJSON := FreezeRoleSnapshot(*r3, RolePermissions{
		Mode:         "read_only",
		AllowedTools: []string{"vault_read", "vault_search"},
	})
	if snap.Permissions.Mode != "read_only" {
		t.Fatalf("expected narrowed mode read_only, got %+v", snap.Permissions)
	}
	if len(snap.Permissions.AllowedTools) != 1 || snap.Permissions.AllowedTools[0] != "vault_read" {
		t.Fatalf("expected intersected allowed_tools=[vault_read], got %+v", snap.Permissions.AllowedTools)
	}

	// Persist immutable snapshot on session owner and mutate source file; stored snapshot stays frozen.
	if _, err := eng.store.SetSessionOwner("sess-role-1", SessionOwnerKindTopic, "top-role-1", false, "test"); err != nil {
		t.Fatal(err)
	}
	if err := eng.store.SetSessionOwnerAppliedRole("sess-role-1", snapJSON); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fleetFile, []byte("---\nname: Fleet Reviewer v2\nmode: auto\n---\nChanged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = eng.store.SetSessionOwnerAppliedRole("sess-role-1", `{"slug":"overwritten"}`)
	owner, err := eng.store.GetSessionOwner("sess-role-1")
	if err != nil || owner == nil {
		t.Fatal(err)
	}
	var stored AppliedRoleSnapshot
	if err := json.Unmarshal([]byte(owner.AppliedRoleJSON), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.RoleSHA256 != r3.RoleSHA256 || stored.Slug != "reviewer" {
		t.Fatalf("expected frozen role_sha256=%s, got %+v", r3.RoleSHA256, stored)
	}
}
