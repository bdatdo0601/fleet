<script lang="ts">
  import { onMount } from "svelte";
  import { api, relTime } from "../../../lib/api";
  import { appStore } from "../../../lib/stores/app.svelte";
  import Badge from "../../Badge.svelte";
  import Card from "../../ui/Card.svelte";
  import EmptyState from "../../ui/EmptyState.svelte";

  interface GoalRecord {
    id: string;
    channel_id: string;
    title: string;
    objective: string;
    state: string;
    tokens_used: number;
    token_budget: number;
    cost_used_usd: number;
    cost_budget_usd: number;
    run_count: number;
    max_runs: number;
    last_report?: string;
    updated_at: string;
  }

  let goals = $state<GoalRecord[]>([]);
  let loading = $state(true);
  let busyID = $state("");

  async function loadGoals() {
    loading = true;

    try {
      const res = await api<{ goals?: GoalRecord[] }>("GET", "/v1/assistant/goals?limit=100");
      goals = res.goals || [];
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to load goals", "error");
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    void loadGoals();
  });

  async function controlGoal(id: string, action: string) {
    busyID = id;

    try {
      await api("POST", `/v1/assistant/goals/${encodeURIComponent(id)}/control`, { action });
      appStore.toast(`Goal ${action}`, "ok");
      await loadGoals();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Goal action failed", "error");
    } finally {
      busyID = "";
    }
  }
</script>

<div class="flex-1 basis-0 min-h-0 overflow-y-auto px-3 pt-[10px] pb-[18px] flex flex-col gap-2">
  {#if loading && goals.length === 0}
    <EmptyState description="Loading goals…" />
  {:else if goals.length === 0}
    <EmptyState description="No recurring goals configured yet. Ask #chat to call goal_create." />
  {:else}
    {#each goals as g (g.id)}
      <Card className="grid gap-1.5">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <strong class="text-xs">{g.title}</strong>
          <Badge
            text={g.state}
            variant={g.state === "active" ? "ok" : g.state === "budget_limited" || g.state === "blocked" ? "warn" : "neutral"}
          />
        </div>
        <div class="text-xs text-text-soft">{g.objective}</div>
        <div class="font-mono text-[11px] text-text-soft">
          {`#${g.channel_id} · ${g.tokens_used}/${g.token_budget} tok · $${g.cost_used_usd.toFixed(3)}/$${g.cost_budget_usd.toFixed(2)} · run ${g.run_count}/${g.max_runs} · ${relTime(g.updated_at)}`}
        </div>
        {#if g.last_report}
          <div class="text-xs border-t border-border-subtle pt-1">{g.last_report}</div>
        {/if}
        <div class="flex flex-wrap gap-1.5 pt-1">
          {#if g.state === "budget_limited"}
            <button type="button" class="btn btn-sm btn-primary" disabled={busyID === g.id} onclick={() => void controlGoal(g.id, "add_budget")}>
              Add Budget
            </button>
          {/if}
          {#if g.state === "active"}
            <button type="button" class="btn btn-sm" disabled={busyID === g.id} onclick={() => void controlGoal(g.id, "pause")}>
              Pause
            </button>
          {:else if g.state === "paused" || g.state === "armed"}
            <button type="button" class="btn btn-sm" disabled={busyID === g.id} onclick={() => void controlGoal(g.id, "resume")}>
              Resume
            </button>
          {/if}
          {#if g.state !== "cancelled" && g.state !== "achieved"}
            <button type="button" class="btn btn-sm btn-danger" disabled={busyID === g.id} onclick={() => void controlGoal(g.id, "cancel")}>
              Cancel
            </button>
          {/if}
        </div>
      </Card>
    {/each}
  {/if}
</div>
