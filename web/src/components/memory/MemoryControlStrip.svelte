<script lang="ts">
  import { api } from "../../lib/api";
  import { isNumber } from "../../lib/decode";
  import { type MemoryPolicy, runMemoryExtractor, updateMemoryPolicy } from "../../lib/memoryV2";
  import { appStore } from "../../lib/stores/app.svelte";
  import Badge from "../Badge.svelte";
  import Card from "../ui/Card.svelte";

  interface Props {
    policy: MemoryPolicy;
    activeCount: number;
    suppressedCount: number;
    pendingExtractions: number;
    pendingProposals: number;
    embeddedCount?: number;
    onPolicyChange: (next: MemoryPolicy) => void;
    onNewMemory: () => void;
    onRefresh: () => Promise<void>;
  }

  let {
    policy,
    activeCount,
    suppressedCount,
    pendingExtractions,
    pendingProposals,
    embeddedCount,
    onPolicyChange,
    onNewMemory,
    onRefresh,
  }: Props = $props();

  let savingPolicy = $state(false);
  let runningExtractor = $state(false);
  let runningCurator = $state(false);

  async function togglePolicy(field: "enabled" | "agent_read_enabled") {
    if (savingPolicy) {
      return;
    }

    savingPolicy = true;
    const next: MemoryPolicy = { ...policy, [field]: !policy[field] };

    try {
      const saved = await updateMemoryPolicy(next);
      onPolicyChange(saved);
      appStore.toast("Updated memory policy", "ok");
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to update policy", "error");
    } finally {
      savingPolicy = false;
    }
  }

  async function handleRunExtractor() {
    if (runningExtractor) {
      return;
    }

    runningExtractor = true;

    try {
      const res = await runMemoryExtractor(20);
      appStore.toast(`Extracted ${res.processed} job(s) (${res.pending} pending)`, "ok");
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Extractor failed", "error");
    } finally {
      runningExtractor = false;
    }
  }

  async function handleRunCurator() {
    if (runningCurator) {
      return;
    }

    runningCurator = true;

    try {
      await api("POST", "/v1/memory/curator/run", {});
      appStore.toast("Curator run complete", "ok");
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Curator failed", "error");
    } finally {
      runningCurator = false;
    }
  }

  const vectorPct = $derived(
    activeCount > 0 && isNumber(embeddedCount)
      ? `${Math.round((embeddedCount / activeCount) * 100)}%`
      : "—"
  );
</script>

<Card className="mb-4 flex flex-wrap items-center justify-between gap-3">
  <div class="flex flex-wrap items-center gap-3">
    <label class="inline-flex items-center gap-2 text-[13px] font-medium cursor-pointer">
      <input
        type="checkbox"
        class="w-[16px] h-[16px] accent-accent cursor-pointer"
        checked={policy.enabled}
        disabled={savingPolicy}
        onchange={() => void togglePolicy("enabled")}
      />
      <span>Memory Enabled</span>
    </label>
    <label class="inline-flex items-center gap-2 text-[13px] font-medium cursor-pointer">
      <input
        type="checkbox"
        class="w-[16px] h-[16px] accent-accent cursor-pointer"
        checked={policy.agent_read_enabled}
        disabled={savingPolicy}
        onchange={() => void togglePolicy("agent_read_enabled")}
      />
      <span>Agent Read Enabled</span>
    </label>
    <div class="flex flex-wrap items-center gap-1.5">
      <Badge text={`Active ${activeCount}`} variant="ok" />
      <Badge text={`Suppressed ${suppressedCount}`} variant={suppressedCount > 0 ? "warn" : "neutral"} />
      <Badge text={`Extractions ${pendingExtractions}`} variant={pendingExtractions > 0 ? "info" : "neutral"} />
      <Badge text={`Proposals ${pendingProposals}`} variant={pendingProposals > 0 ? "warn" : "neutral"} />
      <Badge text={`Vectors ${vectorPct}`} variant="neutral" />
    </div>
  </div>
  <div class="flex flex-wrap items-center gap-1.5">
    <button type="button" class="btn btn-sm" disabled={runningExtractor} onclick={() => void handleRunExtractor()}>
      {runningExtractor ? "Extracting…" : "Run Extractor"}
    </button>
    <button type="button" class="btn btn-sm" disabled={runningCurator} onclick={() => void handleRunCurator()}>
      {runningCurator ? "Curating…" : "Run Curator"}
    </button>
    <button type="button" class="btn btn-sm btn-primary" onclick={onNewMemory}>
      + New Memory
    </button>
  </div>
</Card>
