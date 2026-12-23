<script lang="ts">
  import { onDestroy, onMount } from "svelte";
  import { api } from "../../lib/api";
  import { type BriefingActionOptions, runBriefingDigestAction } from "../../lib/chat/briefingActions";
  import { isBriefingDimension } from "../../lib/chat/briefingDimensions";
  import {
    type BriefingItem,
    briefLineForItem,
    computeLiveBriefingCounts,
    formatBriefingSummaryText,
    liveItemToBriefingItem,
    partitionBriefingItems,
  } from "../../lib/chat/briefingGroups";
  import { getStringProp, readErrorMessage, readJsonObject } from "../../lib/decode";
  import { type DigestActionKind, postDigestAction } from "../../lib/inboxDigestHelpers";
  import { appStore } from "../../lib/stores/app.svelte";
  import { forceTriageDigest, promoteDigestToBriefing } from "../../lib/triageRulesApi";
  import type { BriefingDimension, LiveBriefingBoard } from "../../lib/triageTypes";
  import Badge from "../Badge.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import BriefingGroupCard from "./BriefingGroupCard.svelte";
  import BriefingItemRow from "./BriefingItemRow.svelte";
  import BriefingDrawerShelves from "./briefing/BriefingDrawerShelves.svelte";
  import ItemTracePanel from "./ItemTracePanel.svelte";

  interface Props {
    active?: boolean;
    onFocusTopic?: (topicId: string, channelId?: string) => Promise<void> | void;
    onOpenInbox?: () => void;
    onBadgeChange?: (info: { count: number; actionCount: number }) => void;
  }

  let { active = true, onFocusTopic, onOpenInbox, onBadgeChange }: Props = $props();

  const DIM_STORAGE_KEY = "fleet.briefing.dimension";

  const DIMENSIONS: readonly { id: BriefingDimension; label: string }[] = [
    { id: "workstream", label: "Workstream" },
    { id: "attention", label: "Needs you" },
    { id: "source", label: "Source" },
    { id: "time", label: "Time" },
  ];

  function loadInitialDimension() {
    if (typeof window === "undefined") {
      return "workstream" satisfies BriefingDimension;
    }

    try {
      const saved = window.localStorage.getItem(DIM_STORAGE_KEY);

      return isBriefingDimension(saved) ? saved : ("workstream" satisfies BriefingDimension);
    } catch {
      return "workstream" satisfies BriefingDimension;
    }
  }

  let board = $state<LiveBriefingBoard>({
    items: [],
    workstreams: [],
    counts: { total: 0, action: 0, needs_you: 0, active: 0, upcoming: 0, fyi: 0, deferred: 0 },
    max_items: 24,
    recheck_policy: "active",
  });

  let dimension = $state<BriefingDimension>(loadInitialDimension());
  let loadedOnce = $state(false);
  let loading = $state(false);
  let loadError = $state("");
  let busyIds = $state<Record<string, boolean>>({});
  let clearing = $state(false);
  let expandedGroups = $state<Record<string, boolean>>({});
  let showLowPriority = $state(false);
  let nowMs = $state(Date.now());

  let activeCtrl: AbortController | null = null;
  let refreshTimer: ReturnType<typeof setTimeout> | null = null;
  let ticker: ReturnType<typeof setInterval> | null = null;
  let loadSeq = 0;

  let destroyed = false;
  let prevActive = false;

  const timestampsById = $derived(
    Object.fromEntries(board.items.map((i) => [i.id || i.digest_id, i.updated_at || i.created_at])),
  );

  const workstreams = $derived(board.workstreams ?? []);
  const normalizedItems = $derived(board.items.map(liveItemToBriefingItem));

  const mergeTargets = $derived(
    normalizedItems.map((it) => ({
      id: it.digest_id,
      title: it.goal_title || it.title || it.brief_line || it.digest_id,
      groupLabel: it.workstream_label || it.group_label || it.category,
    })),
  );

  const morningItems = $derived(normalizedItems.filter((item) => board.morning?.includes(item.digest_id)));
  const partition = $derived(partitionBriefingItems(normalizedItems, dimension, workstreams, nowMs));
  const summaryText = $derived(formatBriefingSummaryText(board.counts));

  function selectDimension(next: BriefingDimension) {
    dimension = next;

    try {
      window.localStorage.setItem(DIM_STORAGE_KEY, next);
    } catch {
      return;
    }
  }

  function applyBoard(next: LiveBriefingBoard | null | undefined) {
    const items = Array.isArray(next?.items) ? next.items : [];
    const counts = next?.counts || computeLiveBriefingCounts(items, board.counts);

    board = {
      items,
      workstreams: Array.isArray(next?.workstreams) ? next.workstreams : [],
      morning: next?.morning,
      recently_cleared: Array.isArray(next?.recently_cleared) ? next.recently_cleared : [],
      active_workers: Array.isArray(next?.active_workers) ? next.active_workers : [],
      deferred_digests: Array.isArray(next?.deferred_digests) ? next.deferred_digests : [],
      auto_handled: Array.isArray(next?.auto_handled) ? next.auto_handled : [],
      counts,
      max_items: next?.max_items || 24,
      fyi_ttl_hours: next?.fyi_ttl_hours,
      recheck_policy: next?.recheck_policy || "active",
      last_sweep_at: next?.last_sweep_at || "",
    };
    loadedOnce = true;
    nowMs = Date.now();
    onBadgeChange?.({ count: counts.total, actionCount: counts.needs_you ?? counts.action });
  }

  export async function refresh() {
    if (destroyed) {
      return;
    }

    activeCtrl?.abort();
    const ctrl = new AbortController();
    activeCtrl = ctrl;
    const seq = ++loadSeq;
    loading = !loadedOnce;
    loadError = "";

    try {
      const res = await api<LiveBriefingBoard>("GET", "/v1/assistant/briefing", undefined, {
        signal: ctrl.signal,
      });

      if (!destroyed && seq === loadSeq) {
        applyBoard(res);
      }
    } catch (err) {
      if (!destroyed && seq === loadSeq && !ctrl.signal.aborted) {
        loadError = readErrorMessage(err);
      }
    } finally {
      if (seq === loadSeq) {
        loading = false;
      }
    }
  }

  function openTraceModal(targetType: "briefing" | "digest", targetId: string, label: string) {
    appStore.openModal(`Trace · ${label}`, ItemTracePanel, { targetType, targetId }, { wide: true });
  }

  async function withBusy(id: string, fn: () => Promise<void>) {
    busyIds = { ...busyIds, [id]: true };

    try {
      await fn();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      const copy = { ...busyIds };
      delete copy[id];
      busyIds = copy;
    }
  }

  function triageDeferredNow(digestId: string) {
    return withBusy(digestId, async () => {
      await forceTriageDigest(digestId);
      appStore.toast("Digest triaged", "ok");
      await refresh();
    });
  }

  function promoteAutoHandled(digestId: string) {
    return withBusy(digestId, async () => {
      await promoteDigestToBriefing(digestId);
      appStore.toast("Promoted to briefing", "ok");
      await refresh();
    });
  }

  function reopenCleared(briefingId: string) {
    return withBusy(briefingId, async () => {
      await postDigestAction(briefingId, "reopen");
      appStore.toast("Restored to briefing", "ok");
      await refresh();
    });
  }

  export function handleSSE(type: string) {
    if (
      destroyed ||
      (type !== "digest_updated" &&
        type !== "briefing_updated" &&
        type !== "worker_activity" &&
        type !== "session_owners_updated" &&
        type !== "attention_updated" &&
        type !== "topics_updated" &&
        type !== "ready")
    ) {
      return;
    }

    if (refreshTimer) {
      clearTimeout(refreshTimer);
    }

    refreshTimer = setTimeout(() => {
      refreshTimer = null;
      void refresh();
    }, 250);
  }

  const REMOVE_ON_ACTIONS = new Set<DigestActionKind>([
    "ack",
    "done",
    "resolve",
    "mute_thread",
    "defer",
    "ignore_events",
  ]);

  async function runItemAction(
    item: BriefingItem,
    action: DigestActionKind,
    opts: BriefingActionOptions = {},
  ) {
    const id = item.digest_id;

    if (busyIds[id] || clearing) {
      return;
    }

    busyIds = { ...busyIds, [id]: true };

    try {
      const { ok, res } = await runBriefingDigestAction(item, action, opts, {
        onSuccess: () => {
          if (REMOVE_ON_ACTIONS.has(action)) {
            const remaining = board.items.filter((it) => (it.id || it.digest_id) !== id);
            applyBoard({
              ...board,
              items: remaining,
              counts: computeLiveBriefingCounts(remaining, board.counts),
            });
          }
        },
      });

      if (ok) {
        if ((action === "open_thread" || action === "investigate") && res?.topic_id) {
          void onFocusTopic?.(res.topic_id, res.channel_id || item.channel_id);
        }

        void refresh();
      }
    } finally {
      const copy = { ...busyIds };
      delete copy[id];
      busyIds = copy;
    }
  }

  async function clearScope(scope: "fyi" | "low" | "group" | "workstream" | "all", groupKey = "") {
    if (clearing) {
      return;
    }

    clearing = true;

    try {
      const payload =
        scope === "workstream"
          ? { scope, workstream_key: groupKey, group_key: groupKey }
          : { scope, group_key: groupKey };

      const res = await api<{ ok?: boolean; cleared?: number; board?: LiveBriefingBoard }>(
        "POST",
        "/v1/assistant/briefing/clear",
        payload,
      );

      if (res?.board) {
        applyBoard(res.board);
      } else {
        await refresh();
      }

      const cleared = res?.cleared ?? 0;

      if (cleared > 0) {
        appStore.toast(`Caught up on ${cleared} briefing item${cleared === 1 ? "" : "s"}`, "ok");
      }
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      clearing = false;
    }
  }

  function isGroupExpanded(key: string, count: number, needsYouCount: number) {
    return Object.hasOwn(expandedGroups, key) ? expandedGroups[key] : needsYouCount > 0 || count <= 3;
  }

  $effect(() => {
    const isAct = active;

    if (isAct && !prevActive) {
      void refresh();
    }

    prevActive = isAct;
  });

  onMount(() => {
    void refresh();
    ticker = setInterval(() => {
      if (!destroyed && active) {
        nowMs = Date.now();
        void refresh();
      }
    }, 60_000);

    const onSSE = (ev: Event) => {
      if (ev instanceof CustomEvent) {
        const sseType = getStringProp(readJsonObject(ev.detail), "type");

        if (sseType) {
          handleSSE(sseType);
        }
      }
    };

    window.addEventListener("fleet-sse", onSSE);

    return () => window.removeEventListener("fleet-sse", onSSE);
  });

  onDestroy(() => {
    destroyed = true;
    activeCtrl?.abort();

    if (refreshTimer) {
      clearTimeout(refreshTimer);
    }

    if (ticker) {
      clearInterval(ticker);
    }
  });
</script>

{#snippet standaloneRow(item: BriefingItem, urgent: boolean)}
  <BriefingItemRow
    {item}
    timestamp={timestampsById[item.digest_id] || ""}
    {nowMs}
    busy={clearing || Boolean(busyIds[item.digest_id])}
    {urgent}
    standalone={true}
    {workstreams}
    mergeTargets={mergeTargets.filter((target) => target.id !== item.digest_id)}
    {onFocusTopic}
    onRefreshBoard={refresh}
    onAction={runItemAction}
  />
{/snippet}

<div class={active ? "flex-1 basis-0 min-h-0 min-w-0 flex flex-col" : "hidden"}>
  <div class="shrink-0 px-3 py-2 border-b border-border flex flex-col gap-1.5">
    <div class="flex flex-wrap items-center justify-between gap-1.5">
      <span class="text-xs font-medium text-text-muted">{summaryText}</span>
      <div class="flex flex-wrap items-center gap-1">
        <button
          type="button"
          class="grid place-items-center size-7 rounded-lg text-text-muted hover:bg-surface-alt cursor-pointer max-md:size-10"
          title="Refresh live briefing"
          aria-label="Refresh live briefing"
          onclick={() => void refresh()}
        >↻</button>
        {#if board.counts.fyi > 0}
          <button type="button" class="btn px-2 py-[3px] text-[11px]" disabled={clearing} onclick={() => void clearScope("fyi")}>
            Catch up FYI
          </button>
        {/if}
        {#if board.counts.total > 0}
          <button type="button" class="btn px-2 py-[3px] text-[11px]" disabled={clearing} onclick={() => void clearScope("all")}>
            Catch up all
          </button>
        {/if}
        {#if onOpenInbox}
          <button type="button" class="btn px-2 py-[3px] text-[11px]" onclick={onOpenInbox}>Triage ↗</button>
        {/if}
      </div>
    </div>

    <div class="flex flex-wrap items-center gap-1" role="tablist" aria-label="Briefing grouping dimension">
      {#each DIMENSIONS as dim (dim.id)}
        <button
          type="button"
          role="tab"
          aria-selected={dimension === dim.id ? "true" : "false"}
          class={`px-2 py-0.5 rounded-full text-[11px] border cursor-pointer transition-colors ${
            dimension === dim.id
              ? "bg-accent-soft text-accent-text border-accent/40 font-medium"
              : "bg-transparent text-text-soft border-border-subtle hover:text-text hover:bg-surface-alt/50"
          }`}
          onclick={() => selectDimension(dim.id)}
        >
          {dim.label}
        </button>
      {/each}
    </div>
  </div>

  <div class="flex-1 basis-0 min-h-0 min-w-0 overflow-y-auto overflow-x-hidden [-webkit-overflow-scrolling:touch] overscroll-contain px-3 pt-2.5 pb-[max(18px,env(safe-area-inset-bottom))] flex flex-col gap-2.5">
    {#if loadError}
      <AlertBanner variant="danger" className="shrink-0">{loadError}</AlertBanner>
    {/if}

    {#if (board.active_workers?.length ?? 0) > 0}
      {@const workers = board.active_workers ?? []}
      <section class="shrink-0 min-w-0 rounded-[8px] border border-border-subtle bg-surface-alt/60 px-2.5 py-1.5 flex flex-col gap-1 text-[11px]">
        <div class="flex items-center gap-1.5 font-medium text-text">
          <Badge text={`Working (${workers.length})`} variant="info" />
          <span class="text-text-soft">Background enrichment running</span>
        </div>
        {#each workers as wk (`${wk.target_type}:${wk.target_id}`)}
          <div class="flex items-center justify-between gap-2 text-text-muted min-w-0">
            <span class="truncate">{wk.title || wk.target_id}{wk.step ? ` · ${wk.step}` : ""}</span>
            <button
              type="button"
              class="btn px-1.5 py-[1px] text-[10px] shrink-0"
              onclick={() => openTraceModal(wk.target_type === "briefing" ? "briefing" : "digest", wk.target_id, wk.title || wk.target_id)}
            >
              Trace
            </button>
          </div>
        {/each}
      </section>
    {/if}

    {#if morningItems.length > 0}
      <section class="shrink-0 min-w-0 rounded-[10px] border border-border-subtle bg-surface-alt px-3 py-2 text-xs">
        <h3 class="font-semibold text-text">Morning catch-up · {morningItems.length} overnight</h3>
        <ul class="mt-1 list-disc pl-4 space-y-1 text-text-muted wrap-anywhere">
          {#each morningItems.slice(0, 3) as item (item.digest_id)}
            <li>{briefLineForItem(item)}</li>
          {/each}
        </ul>
      </section>
    {/if}

    {#if loading && board.items.length === 0}
      <div class="shrink-0 text-xs text-text-soft py-4 text-center">Loading live briefing…</div>
    {:else if board.items.length === 0}
      <div class="shrink-0 text-xs text-text-soft border border-dashed border-border rounded-[10px] px-3 py-4 text-center">
        All clear — no active briefings.
      </div>
    {:else if partition.mode === "flat"}
      {#each partition.flatItems as item (item.digest_id)}
        {@const sevLower = item.severity.trim().toLowerCase()}
        {@render standaloneRow(item, sevLower === "critical" || sevLower === "error")}
      {/each}
    {:else}
      {#if partition.actionItems.length > 0}
        <section class="flex flex-col gap-1.5 shrink-0 min-w-0">
          <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-danger-text">
            Urgent ({partition.actionItems.length})
          </div>
          {#each partition.actionItems as item (item.digest_id)}
            {@render standaloneRow(item, true)}
          {/each}
        </section>
      {/if}

      {#each partition.groups as group (group.key)}
        {@const open = isGroupExpanded(group.key, group.items.length, group.needsYouCount)}
        <BriefingGroupCard
          {group}
          expanded={open}
          {clearing}
          {busyIds}
          {timestampsById}
          {nowMs}
          {workstreams}
          showWorkstreamMenu={dimension === "workstream"}
          {mergeTargets}
          onToggleGroup={(key) => {
            expandedGroups = { ...expandedGroups, [key]: !open };
          }}
          onClearGroup={(key, scope) => clearScope(scope, key)}
          {onFocusTopic}
          onRefreshBoard={refresh}
          onAction={runItemAction}
        />
      {/each}
    {/if}

    {#if partition.lowPriorityItems.length > 0}
      <section class="pt-1 border-t border-border-subtle/70 shrink-0 min-w-0">
        <div class="flex items-center justify-between gap-2">
          <button
            type="button"
            class="flex items-center gap-1.5 py-1 text-left bg-transparent border-0 text-[11px] font-medium text-text-soft hover:text-text cursor-pointer"
            aria-expanded={showLowPriority ? "true" : "false"}
            onclick={() => {
              showLowPriority = !showLowPriority;
            }}
          >
            <span>{showLowPriority ? "▾" : "▸"} Low priority ({partition.lowPriorityItems.length})</span>
          </button>
          <button
            type="button"
            class="btn px-2 py-[2px] text-[10.5px]"
            disabled={clearing}
            onclick={() => void clearScope("low")}
          >
            Catch up low
          </button>
        </div>
        {#if showLowPriority}
          <div class="mt-1 flex flex-col gap-1.5 min-w-0">
            {#each partition.lowPriorityItems as item (item.digest_id)}
              {@render standaloneRow(item, false)}
            {/each}
          </div>
        {/if}
      </section>
    {/if}

    <BriefingDrawerShelves
      deferredDigests={board.deferred_digests ?? []}
      autoHandled={board.auto_handled ?? []}
      recentlyCleared={board.recently_cleared ?? []}
      {busyIds}
      onTriageNow={triageDeferredNow}
      onPromote={promoteAutoHandled}
      onReopen={reopenCleared}
      onOpenTrace={openTraceModal}
    />
  </div>
</div>
