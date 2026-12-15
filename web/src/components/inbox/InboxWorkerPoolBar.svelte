<script lang="ts">
  import type { WorkerActiveRun, WorkerPoolSnapshot } from "../../lib/triageTypes";
  import Badge from "../Badge.svelte";

  interface Props {
    pool: WorkerPoolSnapshot;
    busyIds: number[];
    onStopWorker: (eventId: number) => Promise<void> | void;
    onOpenChat: (worker: WorkerActiveRun) => void;
  }

  let { pool, busyIds, onStopWorker, onOpenChat }: Props = $props();

  let expanded = $state(false);
</script>

<div class="rounded-[10px] border border-border-subtle bg-surface-alt/60 px-3 py-2 flex flex-col gap-2 min-w-0">
  <div class="flex flex-wrap items-center justify-between gap-2 min-w-0">
    <div class="flex flex-wrap items-center gap-2 min-w-0 text-xs">
      <strong class="text-text">
        Workers {pool.active_total}/{pool.max_workers}
      </strong>
      <Badge text={`Interactive ${pool.active_interactive}`} variant="info" />
      <Badge
        text={`Background ${pool.active_background}/${pool.max_background_workers}`}
        variant={pool.active_background >= pool.max_background_workers ? "warn" : "neutral"}
      />
    </div>
    {#if pool.workers.length > 0}
      <button
        type="button"
        class="btn btn-sm"
        aria-expanded={expanded}
        onclick={() => {
          expanded = !expanded;
        }}
      >
        {expanded ? "Hide workers" : `Active (${pool.workers.length})`}
      </button>
    {/if}
  </div>

  {#if expanded && pool.workers.length > 0}
    <div class="flex flex-col gap-1.5 pt-1 border-t border-border-subtle min-w-0">
      {#each pool.workers as worker (worker.run_id)}
        {@const busy = busyIds.includes(worker.event_id)}
        <div class="flex flex-wrap items-center justify-between gap-2 text-xs bg-surface px-2.5 py-1.5 rounded-[8px] border border-border-subtle min-w-0">
          <div class="flex flex-wrap items-center gap-1.5 min-w-0 flex-1">
            <span class="font-mono text-text-soft">#{worker.event_id}</span>
            <Badge text={worker.source} variant="neutral" />
            {#if worker.lane}
              <Badge
                text={worker.lane === "background" ? "bg" : "fg"}
                variant={worker.lane === "background" ? "neutral" : "info"}
              />
            {/if}
            {#if worker.visibility === "silent"}
              <Badge text="silent" variant="neutral" />
            {/if}
            {#if worker.approval_policy}
              <Badge
                text={worker.approval_policy}
                variant={worker.approval_policy === "require_approval" ? "warn" : "neutral"}
              />
            {/if}
            <Badge text={worker.phase || "running"} variant="info" />
            <span class="font-medium text-text">#{worker.channel_id || "general"}</span>
            {#if worker.topic_title || worker.topic_id}
              <span class="text-text-muted truncate">{worker.topic_title || worker.topic_id}</span>
            {/if}
          </div>
          <div class="flex items-center gap-1.5 shrink-0">
            {#if worker.topic_id || worker.visibility !== "silent"}
              <button
                type="button"
                class="btn btn-sm"
                onclick={() => onOpenChat(worker)}
              >
                Chat
              </button>
            {/if}
            <button
              type="button"
              class="btn btn-sm btn-danger"
              disabled={busy}
              onclick={() => void onStopWorker(worker.event_id)}
            >
              {busy ? "Stopping…" : "Stop"}
            </button>
          </div>
        </div>
      {/each}
    </div>
  {/if}
</div>
