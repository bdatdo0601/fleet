<script lang="ts">
  import { onMount } from "svelte";
  import { relTime } from "../../lib/api";
  import {
    discardDeadEvent,
    fetchDeadEvents,
    replayDeadEvent,
  } from "../../lib/eventsTrace";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { BadgeVariant, DeadEvent } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import EmptyState from "../ui/EmptyState.svelte";
  import FilterChips from "../ui/FilterChips.svelte";

  interface Props {
    onDeadCountChange?: (count: number) => void;
  }

  let { onDeadCountChange }: Props = $props();

  let statusFilter = $state<"dead" | "replayed" | "discarded" | "all">("dead");
  let stageFilter = $state<"all" | "ingest" | "consumer" | "digest" | "triage" | "delivery">("all");
  let items = $state<DeadEvent[]>([]);
  let loading = $state(false);
  let loadError = $state("");
  let busyId = $state<number | null>(null);
  let expandedIds = $state<Record<number, boolean>>({});

  function statusVariant(st: DeadEvent["status"]) {
    switch (st) {
      case "replayed":
        return "ok" satisfies BadgeVariant;
      case "discarded":
        return "neutral" satisfies BadgeVariant;
      default:
        return "danger" satisfies BadgeVariant;
    }
  }

  async function loadDead() {
    loading = true;
    loadError = "";

    try {
      const res = await fetchDeadEvents({
        status: statusFilter === "all" ? "" : statusFilter,
        stage: stageFilter === "all" ? "" : stageFilter,
        limit: 50,
      });

      items = res.dead_events ?? [];

      if (statusFilter === "dead" && stageFilter === "all") {
        onDeadCountChange?.(items.length);
      }
    } catch (err) {
      loadError = err instanceof Error ? err.message : "Failed to load dead events";
    } finally {
      loading = false;
    }
  }

  async function handleReplay(ev: DeadEvent) {
    busyId = ev.id;

    try {
      await replayDeadEvent(ev.id, "Replayed via Web UI");
      appStore.toast(`Replayed dead event #${ev.id}`, "ok");
      await loadDead();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to replay dead event", "error");
    } finally {
      busyId = null;
    }
  }

  async function handleDiscard(ev: DeadEvent) {
    busyId = ev.id;

    try {
      await discardDeadEvent(ev.id, "Discarded via Web UI");
      appStore.toast(`Discarded dead event #${ev.id}`, "info");
      await loadDead();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to discard dead event", "error");
    } finally {
      busyId = null;
    }
  }

  function toggleExpand(id: number) {
    expandedIds = { ...expandedIds, [id]: !expandedIds[id] };
  }

  onMount(() => {
    void loadDead();
  });
</script>

<div class="flex flex-col gap-3 min-w-0">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div class="flex flex-wrap items-center gap-2">
      <FilterChips
        items={[
          { id: "dead", label: "Dead" },
          { id: "replayed", label: "Replayed" },
          { id: "discarded", label: "Discarded" },
          { id: "all", label: "All" },
        ]}
        active={statusFilter}
        ariaLabel="Filter dead events by status"
        onSelect={(id) => {
          statusFilter = id;
          void loadDead();
        }}
      />
      <FilterChips
        items={[
          { id: "all", label: "All Stages" },
          { id: "ingest", label: "Ingest" },
          { id: "consumer", label: "Consumer" },
          { id: "digest", label: "Digest" },
          { id: "triage", label: "Triage" },
          { id: "delivery", label: "Delivery" },
        ]}
        active={stageFilter}
        ariaLabel="Filter dead events by stage"
        onSelect={(id) => {
          stageFilter = id;
          void loadDead();
        }}
      />
    </div>
    <button type="button" class="btn btn-sm" disabled={loading} onclick={() => void loadDead()}>
      {loading ? "Loading…" : "Refresh"}
    </button>
  </div>

  {#if loadError}
    <AlertBanner variant="danger" role="alert">{loadError}</AlertBanner>
  {:else if items.length === 0 && !loading}
    <EmptyState
      title="No dead events"
      description="Events that fail schema validation, auth verification, or consumer processing appear here for replay or discard."
    />
  {:else}
    <div class="flex flex-col gap-2">
      {#each items as ev (ev.id)}
        <article class="rounded-[12px] border border-border-subtle bg-surface px-3.5 py-3 flex flex-col gap-2 min-w-0">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="flex flex-wrap items-center gap-1.5 min-w-0">
              <Badge text={ev.status} variant={statusVariant(ev.status)} />
              <Badge text={ev.stage} variant="info" />
              <Badge text={ev.error_code} variant="warn" />
              <span class="font-mono text-xs text-text-muted">#{ev.id}</span>
              {#if ev.event_type}
                <span class="font-semibold text-xs text-text truncate">{ev.event_type}</span>
              {/if}
              {#if ev.source}
                <span class="text-xs text-text-soft">{ev.source}</span>
              {/if}
            </div>
            <span class="text-xs text-text-soft shrink-0">
              Attempts: {ev.attempts} · {relTime(ev.created_at)}
            </span>
          </div>

          <div class="text-xs text-text-muted break-words">{ev.error_message}</div>

          {#if ev.note}
            <div class="text-[11px] text-text-soft">Note: {ev.note}</div>
          {/if}

          <div class="flex flex-wrap items-center gap-2">
            {#if ev.status === "dead"}
              <button
                type="button"
                class="btn btn-sm btn-primary"
                disabled={busyId === ev.id}
                onclick={() => void handleReplay(ev)}
              >
                Replay
              </button>
              <button
                type="button"
                class="btn btn-sm btn-danger"
                disabled={busyId === ev.id}
                onclick={() => void handleDiscard(ev)}
              >
                Discard
              </button>
            {/if}
            {#if ev.raw_payload_json || ev.headers_json}
              <button
                type="button"
                class="btn btn-sm"
                onclick={() => toggleExpand(ev.id)}
              >
                {expandedIds[ev.id] ? "Hide Payload" : "Inspect Payload"}
              </button>
            {/if}
          </div>

          {#if expandedIds[ev.id]}
            <pre class="m-0 p-2 rounded-[8px] bg-bg border border-border-subtle text-[11px] font-mono overflow-x-auto text-text-muted">{ev.raw_payload_json || ev.headers_json}</pre>
          {/if}
        </article>
      {/each}
    </div>
  {/if}
</div>
