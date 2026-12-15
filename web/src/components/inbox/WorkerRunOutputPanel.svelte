<script lang="ts">
  import { untrack } from "svelte";
  import {
    digestItemTopicHash,
    escalateInboxWorkerRun,
    fetchWorkerRunDetail,
  } from "../../lib/inboxDigestHelpers";
  import { formatInboxDebugJson } from "../../lib/inboxQueueHelpers";
  import { appStore } from "../../lib/stores/app.svelte";
  import type {
    WorkerRunDetailResponse,
    WorkerRunStepView,
    WorkerRunSummary,
  } from "../../lib/triageTypes";
  import type { InboxQueueItem } from "../../lib/types";
  import Badge from "../Badge.svelte";

  interface Props {
    item: InboxQueueItem;
    inspecting?: boolean;
    onNavigate: (hash: string) => void;
    onChanged?: () => void | Promise<void>;
  }

  let { item, inspecting = false, onNavigate, onChanged }: Props = $props();

  let detail = $state<WorkerRunDetailResponse | null>(null);
  let detailLoading = $state(false);
  let detailError = $state("");
  let showResultJson = $state(false);
  let escalating = $state(false);
  let loadSeq = 0;

  function readRunString(
    key: Extract<
      keyof WorkerRunSummary,
      "result_summary" | "result_json" | "model" | "escalated_topic_id"
    >,
  ) {
    return (detail?.run?.[key] ?? item.run?.[key] ?? "").trim();
  }

  const effectiveSpec = $derived(detail?.spec ?? item.spec);
  const resultSummary = $derived(readRunString("result_summary"));
  const resultJson = $derived(readRunString("result_json"));
  const runModel = $derived(readRunString("model") || item.model_override || "");
  const escalatedTopicId = $derived(item.topic_id || readRunString("escalated_topic_id"));
  const steps = $derived<WorkerRunStepView[]>(detail?.steps ?? []);

  async function loadRunDetail(targetId: number) {
    const seq = ++loadSeq;
    detailLoading = true;
    detailError = "";

    try {
      const res = await fetchWorkerRunDetail(targetId);

      if (seq !== loadSeq) {
        return;
      }

      detail = res;
    } catch (err) {
      if (seq !== loadSeq) {
        return;
      }

      detailError = err instanceof Error ? err.message : String(err);
    } finally {
      if (seq === loadSeq) {
        detailLoading = false;
      }
    }
  }

  async function handleEscalate() {
    if (escalating) {
      return;
    }

    if (escalatedTopicId) {
      onNavigate(
        digestItemTopicHash(item.channel_id || "general", escalatedTopicId) ||
          `#chat/${encodeURIComponent(item.channel_id || "general")}`,
      );

      return;
    }

    escalating = true;

    try {
      const res = await escalateInboxWorkerRun(item.id, item.channel_id);
      appStore.toast(`Escalated worker #${item.id} to Chat`, "ok");

      if (onChanged) {
        await onChanged();
      }

      await loadRunDetail(item.id);
      const ch = res.channel_id || item.channel_id || "general";
      onNavigate(digestItemTopicHash(ch, res.topic_id) || `#chat/${encodeURIComponent(ch)}`);
    } catch (err) {
      appStore.toast(
        err instanceof Error ? err.message : "Failed to escalate worker run",
        "error",
      );
    } finally {
      escalating = false;
    }
  }

  function stepVariant(status?: string) {
    const s = (status || "").toLowerCase();

    if (s === "failed" || s === "error") {
      return "danger" as const;
    }

    if (s === "running") {
      return "warn" as const;
    }

    if (s === "done" || s === "completed" || s === "ok") {
      return "ok" as const;
    }

    return "neutral" as const;
  }

  $effect(() => {
    const id = item.id;
    const status = item.status;
    void status;
    untrack(() => {
      void loadRunDetail(id);
    });
  });
</script>

<div class="flex flex-col gap-2 rounded-[8px] border border-border-subtle bg-surface-alt/50 p-2.5 text-xs min-w-0 overflow-hidden">
  {#if effectiveSpec || runModel}
    <div class="flex flex-wrap items-center gap-1.5 min-w-0">
      {#if effectiveSpec?.lane}
        <Badge
          text={effectiveSpec.lane === "background" ? "bg" : "fg"}
          variant={effectiveSpec.lane === "background" ? "neutral" : "info"}
        />
      {/if}
      {#if effectiveSpec?.visibility}
        <Badge
          text={effectiveSpec.visibility}
          variant={effectiveSpec.visibility === "silent" ? "neutral" : "info"}
        />
      {/if}
      {#if effectiveSpec?.approval_policy}
        <Badge
          text={effectiveSpec.approval_policy}
          variant={effectiveSpec.approval_policy === "require_approval" ? "warn" : "neutral"}
        />
      {/if}
      {#if effectiveSpec?.required_tool}
        <Badge text={`tool: ${effectiveSpec.required_tool}`} variant="info" />
      {/if}
      {#if runModel}
        <span class="font-mono text-[11px] text-text-soft truncate max-w-[260px]" title={runModel}>
          {runModel}
        </span>
      {/if}
    </div>
  {/if}

  {#if resultSummary}
    <div class="text-[12.5px] leading-[1.45] text-text whitespace-pre-wrap min-w-0 wrap-anywhere break-words">
      {resultSummary}
    </div>
  {:else if detailLoading}
    <div class="text-[11px] text-text-soft">Loading worker run output…</div>
  {:else if detailError}
    <div class="text-[11px] text-text-soft min-w-0 wrap-anywhere break-words">Run details unavailable ({detailError})</div>
  {/if}

  {#if steps.length > 0}
    <div class="flex flex-col gap-1 border-t border-border-subtle pt-1.5 min-w-0">
      <div class="text-[10.5px] font-semibold uppercase tracking-[0.04em] text-text-soft">
        Steps ({steps.length})
      </div>
      {#each steps as step (step.id)}
        <div class="flex flex-wrap items-start justify-between gap-2 rounded-[6px] border border-border-subtle bg-surface px-2 py-1 min-w-0">
          <div class="flex flex-wrap items-center gap-1.5 min-w-0 flex-1">
            <span class="font-mono text-[10.5px] text-text-soft">R{step.round}</span>
            <Badge text={step.tool_name || step.kind} variant={stepVariant(step.status)} />
            {#if step.summary || step.error}
              <span class="text-[11.5px] text-text-muted min-w-0 wrap-anywhere break-words">
                {step.error || step.summary}
              </span>
            {/if}
          </div>
          {#if (step.duration_ms ?? 0) > 0}
            <span class="font-mono text-[10.5px] text-text-soft shrink-0">
              {step.duration_ms}ms
            </span>
          {/if}
        </div>
      {/each}
    </div>
  {/if}

  <div class="flex flex-wrap items-center gap-2 pt-0.5">
    <button
      type="button"
      class={`btn btn-sm ${escalatedTopicId ? "" : "btn-primary"}`}
      disabled={escalating}
      onclick={() => void handleEscalate()}
    >
      {#if escalating}
        Escalating…
      {:else if escalatedTopicId}
        Open Chat
      {:else}
        Escalate to Chat
      {/if}
    </button>
    {#if resultJson}
      <button
        type="button"
        class="btn btn-sm"
        aria-expanded={showResultJson}
        onclick={() => {
          showResultJson = !showResultJson;
        }}
      >
        {showResultJson ? "Hide Result JSON" : "Result JSON"}
      </button>
    {/if}
  </div>

  {#if showResultJson && resultJson}
    <pre class="m-0 p-2 rounded-[6px] border border-border-subtle bg-bg text-[11px] font-mono max-w-full min-w-0 overflow-x-auto max-h-[220px] text-text-muted">{resultJson}</pre>
  {/if}

  {#if inspecting}
    <pre class="m-0 p-2 rounded-[6px] border border-border-subtle bg-bg text-[11px] font-mono max-w-full min-w-0 overflow-x-auto max-h-[260px] text-text-muted">{formatInboxDebugJson(item)}</pre>
  {/if}
</div>
