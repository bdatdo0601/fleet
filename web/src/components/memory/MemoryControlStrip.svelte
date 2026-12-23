<script lang="ts">
  import {
    triggerDecaySweep,
    triggerObserveSessions,
    triggerReflectNow,
  } from "../../lib/memory";
  import { type MemoryPolicy, updateMemoryPolicy } from "../../lib/memoryV2";
  import { appStore } from "../../lib/stores/app.svelte";
  import Badge from "../Badge.svelte";
  import Card from "../ui/Card.svelte";

  interface Props {
    policy: MemoryPolicy;
    activeCount: number;
    dormantCount: number;
    pinnedCount: number;
    edgeCount: number;
    unreflectedCount: number;
    contradictionCount: number;
    onPolicyChange: (next: MemoryPolicy) => void;
    onNewMemory: () => void;
    onRefresh: () => Promise<void>;
  }

  let {
    policy,
    activeCount,
    dormantCount,
    pinnedCount,
    edgeCount,
    unreflectedCount,
    contradictionCount,
    onPolicyChange,
    onNewMemory,
    onRefresh,
  }: Props = $props();

  let savingPolicy = $state(false);
  let busyOp = $state<"" | "observe" | "reflect" | "decay">("");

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

  async function runAction(kind: "observe" | "reflect" | "decay") {
    if (busyOp) {
      return;
    }

    busyOp = kind;

    try {
      if (kind === "observe") {
        const res = await triggerObserveSessions(20);
        appStore.toast(`Observed ${res.observed} new session note(s)`, "ok");
      } else if (kind === "reflect") {
        const res = await triggerReflectNow("");
        const count = (res.reports || []).reduce((acc, r) => acc + r.nodes_created + r.nodes_updated, 0);
        appStore.toast(`Reflect complete (${count} node change(s))`, "ok");
      } else {
        const rep = await triggerDecaySweep();
        appStore.toast(
          `Decay sweep: ${rep.demoted_dormant} dormant, ${rep.archived} archived`,
          "ok",
        );
      }

      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : `${kind} failed`, "error");
    } finally {
      busyOp = "";
    }
  }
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
      <span>Agent Read</span>
    </label>
    <div class="flex flex-wrap items-center gap-1.5">
      <Badge text={`${activeCount} active`} variant="ok" />
      {#if dormantCount > 0}
        <Badge text={`${dormantCount} dormant`} variant="warn" />
      {/if}
      <Badge text={`${pinnedCount} pinned`} variant="info" />
      <Badge text={`${edgeCount} edges`} variant="neutral" />
      <Badge text={`${unreflectedCount} obs`} variant={unreflectedCount > 0 ? "info" : "neutral"} />
      {#if contradictionCount > 0}
        <Badge text={`${contradictionCount} conflict(s)`} variant="danger" />
      {/if}
    </div>
  </div>

  <div class="flex flex-wrap items-center gap-1.5">
    <button type="button" class="btn btn-sm btn-primary" onclick={onNewMemory}>+ New Memory</button>
    <button type="button" class="btn btn-sm" disabled={busyOp !== ""} onclick={() => void runAction("observe")}>
      {busyOp === "observe" ? "Observing…" : "Observe"}
    </button>
    <button type="button" class="btn btn-sm" disabled={busyOp !== ""} onclick={() => void runAction("reflect")}>
      {busyOp === "reflect" ? "Reflecting…" : "Reflect Now"}
    </button>
    <button type="button" class="btn btn-sm" disabled={busyOp !== ""} onclick={() => void runAction("decay")}>
      {busyOp === "decay" ? "Decaying…" : "Decay Sweep"}
    </button>
  </div>
</Card>
