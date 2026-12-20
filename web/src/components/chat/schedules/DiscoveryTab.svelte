<script lang="ts">
  import { onMount } from "svelte";
  import { api, relTime } from "../../../lib/api";
  import { appStore } from "../../../lib/stores/app.svelte";
  import Badge from "../../Badge.svelte";
  import Card from "../../ui/Card.svelte";
  import EmptyState from "../../ui/EmptyState.svelte";

  interface DiscoveryPlan {
    id: string;
    channel_id: string;
    title: string;
    query_prompt: string;
    mode: string;
    enabled: boolean;
    allowed_tools: string[];
    last_run_at?: string;
  }

  interface DiscoveryRun {
    id: string;
    plan_id: string;
    status: string;
    verdict?: string;
    summary?: string;
    feedback?: string;
    started_at: string;
  }

  let plans = $state<DiscoveryPlan[]>([]);
  let runs = $state<DiscoveryRun[]>([]);
  let loading = $state(true);

  async function loadDiscovery() {
    loading = true;

    try {
      const [pRes, rRes] = await Promise.all([
        api<{ plans?: DiscoveryPlan[] }>("GET", "/v1/assistant/discovery/plans"),
        api<{ runs?: DiscoveryRun[] }>("GET", "/v1/assistant/discovery/runs?limit=20"),
      ]);

      plans = pRes.plans || [];
      runs = rRes.runs || [];
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to load discovery state", "error");
    } finally {
      loading = false;
    }
  }

  onMount(() => {
    void loadDiscovery();
  });

  async function togglePlan(p: DiscoveryPlan) {
    try {
      await api("POST", `/v1/assistant/discovery/plans/${encodeURIComponent(p.id)}/control`, {
        action: p.enabled ? "disable" : "enable",
      });
      await loadDiscovery();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Plan toggle failed", "error");
    }
  }

  async function sendFeedback(runID: string, feedback: "useful" | "noise") {
    try {
      await api("POST", `/v1/assistant/discovery/runs/${encodeURIComponent(runID)}/feedback`, { feedback });
      appStore.toast(`Marked ${feedback}`, "ok");
      await loadDiscovery();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Feedback failed", "error");
    }
  }
</script>

<div class="flex-1 basis-0 min-h-0 overflow-y-auto px-3 pt-[10px] pb-[18px] flex flex-col gap-2">
  {#if loading && plans.length === 0}
    <EmptyState description="Loading discovery plans…" />
  {:else if plans.length === 0}
    <EmptyState description="No proactive discovery plans yet. Ask #chat to call discovery_propose." />
  {:else}
    {#each plans as p (p.id)}
      <Card className="grid gap-1.5">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <strong class="text-xs">{p.title}</strong>
          <div class="flex items-center gap-1.5">
            <Badge text={p.mode} variant="neutral" />
            <Badge text={p.enabled ? "enabled" : "disabled"} variant={p.enabled ? "ok" : "neutral"} />
          </div>
        </div>
        <div class="text-xs text-text-soft">{p.query_prompt}</div>
        <div class="flex items-center justify-between gap-2">
          <span class="font-mono text-[11px] text-text-soft">
            {p.last_run_at ? `Last: ${relTime(p.last_run_at)}` : "Never run"}
          </span>
          <button type="button" class="btn btn-sm" onclick={() => void togglePlan(p)}>
            {p.enabled ? "Disable" : "Enable"}
          </button>
        </div>
      </Card>
    {/each}
  {/if}

  {#if runs.length > 0}
    <div class="text-[11px] font-semibold tracking-[0.04em] mt-2 text-text-soft">RECENT RUNS</div>
    {#each runs as r (r.id)}
      <Card className="grid gap-1">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <span class="font-mono text-[11px] text-text-soft">{`${r.id} · ${relTime(r.started_at)}`}</span>
          <div class="flex gap-1">
            <Badge text={r.verdict || r.status} variant={r.verdict === "handoff" ? "info" : "neutral"} />
            {#if r.feedback}
              <Badge text={r.feedback} variant={r.feedback === "useful" ? "ok" : "warn"} />
            {/if}
          </div>
        </div>
        {#if r.summary}
          <div class="text-xs">{r.summary}</div>
        {/if}
        <div class="flex gap-1.5">
          <button type="button" class="btn btn-sm" onclick={() => void sendFeedback(r.id, "useful")}>Useful</button>
          <button type="button" class="btn btn-sm" onclick={() => void sendFeedback(r.id, "noise")}>Noise</button>
        </div>
      </Card>
    {/each}
  {/if}
</div>
