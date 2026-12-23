<script lang="ts">
  import { onDestroy, onMount } from "svelte";
  import { api, relTime } from "../../lib/api";
  import { type BriefingActionOptions, runBriefingDigestAction } from "../../lib/chat/briefingActions";
  import {
    type BriefingItem,
    briefLineForItem,
    computeLiveBriefingCounts,
    formatBriefingSummaryText,
    liveItemToBriefingItem,
    partitionBriefingItems,
  } from "../../lib/chat/briefingGroups";
  import { getStringProp, readErrorMessage, readJsonObject } from "../../lib/decode";
  import type { DigestActionKind } from "../../lib/inboxDigestHelpers";
  import { appStore } from "../../lib/stores/app.svelte";
  import { forceTriageDigest, promoteDigestToBriefing } from "../../lib/triageRulesApi";
  import type { LiveBriefingBoard } from "../../lib/triageTypes";
  import Badge from "../Badge.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import BriefingGroupCard from "./BriefingGroupCard.svelte";
  import BriefingItemRow from "./BriefingItemRow.svelte";
  import ItemTracePanel from "./ItemTracePanel.svelte";

  interface Props {
    active?: boolean;
    onFocusTopic?: (topicId: string, channelId?: string) => Promise<void> | void;
    onOpenInbox?: () => void;
    onBadgeChange?: (info: { count: number; actionCount: number }) => void;
  }

  let { active = true, onFocusTopic, onOpenInbox, onBadgeChange }: Props = $props();

  let board = $state<LiveBriefingBoard>({
    items: [],
    counts: { total: 0, action: 0, fyi: 0, deferred: 0 },
    max_items: 24,
    recheck_policy: "active",
  });

  let loadedOnce = $state(false);
  let loading = $state(false);
  let loadError = $state("");
  let busyIds = $state<Record<string, boolean>>({});
  let clearing = $state(false);
  let expandedGroups = $state<Record<string, boolean>>({});
  let showLowPriority = $state(false);
  let showCleared = $state(false);
  let showDeferred = $state(false);
  let showAutoHandled = $state(false);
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

  const normalizedItems = $derived(board.items.map(liveItemToBriefingItem));

  const mergeTargets = $derived(
    normalizedItems.map((it) => ({
      id: it.digest_id,
      title: it.title || it.brief_line || it.digest_id,
      groupLabel: it.group_label || it.category,
    })),
  );

  const morningItems = $derived(normalizedItems.filter((item) => board.morning?.includes(item.digest_id)));
  const partition = $derived(partitionBriefingItems(normalizedItems));

  const summaryText = $derived(formatBriefingSummaryText(board.counts));

  function applyBoard(next: LiveBriefingBoard | null | undefined) {
    const items = Array.isArray(next?.items) ? next.items : [];
    const counts = next?.counts || computeLiveBriefingCounts(items, board.counts);

    board = {
      items,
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
    onBadgeChange?.({ count: counts.total, actionCount: counts.action });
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

  async function triageDeferredNow(digestId: string) {
    busyIds = { ...busyIds, [digestId]: true };

    try {
      await forceTriageDigest(digestId);
      appStore.toast("Digest triaged", "ok");
      await refresh();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      const copy = { ...busyIds };
      delete copy[digestId];
      busyIds = copy;
    }
  }

  async function promoteAutoHandled(digestId: string) {
    busyIds = { ...busyIds, [digestId]: true };

    try {
      await promoteDigestToBriefing(digestId);
      appStore.toast("Promoted to briefing", "ok");
      await refresh();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      const copy = { ...busyIds };
      delete copy[digestId];
      busyIds = copy;
    }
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
          if (action === "done" || action === "defer" || action === "ignore_events") {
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

  async function clearScope(scope: "fyi" | "low" | "group" | "all", groupKey = "") {
    if (clearing) {
      return;
    }

    clearing = true;

    try {
      const res = await api<{ ok?: boolean; cleared?: number; board?: LiveBriefingBoard }>(
        "POST",
        "/v1/assistant/briefing/clear",
        { scope, group_key: groupKey },
      );

      if (res?.board) {
        applyBoard(res.board);
      } else {
        await refresh();
      }

      const cleared = res?.cleared ?? 0;

      if (cleared > 0) {
        appStore.toast(`Cleared ${cleared} briefing item${cleared === 1 ? "" : "s"}`, "ok");
      }
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      clearing = false;
    }
  }

  function isGroupExpanded(key: string, count: number, actionCount: number) {
    return Object.hasOwn(expandedGroups, key) ? expandedGroups[key] : actionCount > 0 || count <= 2;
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
    mergeTargets={mergeTargets.filter((target) => target.id !== item.digest_id)}
    {onFocusTopic}
    onRefreshBoard={refresh}
    onAction={runItemAction}
  />
{/snippet}

<div class={active ? "flex-1 basis-0 min-h-0 min-w-0 flex flex-col" : "hidden"}>
  <div class="shrink-0 px-3 py-2 border-b border-border flex flex-wrap items-center justify-between gap-1.5">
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
          Clear FYI
        </button>
      {/if}
      {#if board.counts.total > 0}
        <button type="button" class="btn px-2 py-[3px] text-[11px]" disabled={clearing} onclick={() => void clearScope("all")}>
          Clear all
        </button>
      {/if}
      {#if onOpenInbox}
        <button type="button" class="btn px-2 py-[3px] text-[11px]" onclick={onOpenInbox}>Triage ↗</button>
      {/if}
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
        {#if morningItems.length > 3}
          <p class="mt-1 text-text-soft">{morningItems.length - 3} more below</p>
        {/if}
      </section>
    {/if}

    {#if loading && board.items.length === 0}
      <div class="shrink-0 text-xs text-text-soft py-4 text-center">Loading live briefing…</div>
    {:else if board.items.length === 0}
      <div class="shrink-0 text-xs text-text-soft border border-dashed border-border rounded-[10px] px-3 py-4 text-center">
        All clear — no active briefings. Action items stay live until resolved · FYI items clear automatically.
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

      {#if partition.groups.length > 0 || partition.actionItems.length > 0}
        {#each partition.groups as group (group.key)}
          {@const open = isGroupExpanded(group.key, group.items.length, group.actionCount)}
          <BriefingGroupCard
            {group}
            expanded={open}
            {clearing}
            {busyIds}
            {timestampsById}
            {nowMs}
            {mergeTargets}
            onToggleGroup={(key) => {
              expandedGroups = { ...expandedGroups, [key]: !open };
            }}
            onClearGroup={(key) => clearScope("group", key)}
            {onFocusTopic}
            onRefreshBoard={refresh}
            onAction={runItemAction}
          />
        {/each}
      {/if}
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
            Clear low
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

    {#if (board.deferred_digests?.length ?? 0) > 0}
      {@const defList = board.deferred_digests ?? []}
      <section class="pt-1 border-t border-border-subtle/70 shrink-0 min-w-0">
        <button
          type="button"
          class="w-full flex items-center justify-between gap-2 py-1 text-left bg-transparent border-0 text-[11px] font-medium text-text-soft hover:text-text cursor-pointer"
          aria-expanded={showDeferred ? "true" : "false"}
          onclick={() => {
            showDeferred = !showDeferred;
          }}
        >
          <span>{showDeferred ? "▾" : "▸"} Deferred ({defList.length})</span>
        </button>
        {#if showDeferred}
          <ul class="mt-1 flex flex-col gap-1 text-[11px] text-text-soft min-w-0">
            {#each defList as def (def.id)}
              <li class="rounded-[6px] bg-surface-alt/40 px-2 py-1 flex items-start justify-between gap-2 min-w-0">
                <div class="min-w-0 flex-1">
                  <div class="text-text-muted truncate" title={def.title}>{def.title || def.id}</div>
                  <div class="text-[10.5px] text-text-soft truncate">
                    {def.wait_for || def.reason || "waiting"}{def.defer_until ? ` · ${relTime(def.defer_until)}` : ""}
                  </div>
                </div>
                <div class="flex items-center gap-1 shrink-0">
                  <button type="button" class="btn px-1.5 py-[1px] text-[10px]" disabled={busyIds[def.id]} onclick={() => void triageDeferredNow(def.id)}>Now</button>
                  <button type="button" class="btn px-1.5 py-[1px] text-[10px]" onclick={() => openTraceModal("digest", def.id, def.title || def.id)}>Trace</button>
                </div>
              </li>
            {/each}
          </ul>
        {/if}
      </section>
    {/if}

    {#if (board.auto_handled?.length ?? 0) > 0}
      {@const autoList = board.auto_handled ?? []}
      <section class="pt-1 border-t border-border-subtle/70 shrink-0 min-w-0">
        <button
          type="button"
          class="w-full flex items-center justify-between gap-2 py-1 text-left bg-transparent border-0 text-[11px] font-medium text-text-soft hover:text-text cursor-pointer"
          aria-expanded={showAutoHandled ? "true" : "false"}
          onclick={() => {
            showAutoHandled = !showAutoHandled;
          }}
        >
          <span>{showAutoHandled ? "▾" : "▸"} Auto-handled ({autoList.length})</span>
        </button>
        {#if showAutoHandled}
          <ul class="mt-1 flex flex-col gap-1 text-[11px] text-text-soft min-w-0">
            {#each autoList as ah (ah.id)}
              <li class="rounded-[6px] bg-surface-alt/40 px-2 py-1 flex items-start justify-between gap-2 min-w-0">
                <div class="min-w-0 flex-1">
                  <div class="flex items-center gap-1 min-w-0">
                    <Badge text={ah.outcome} variant="neutral" />
                    <span class="text-text-muted truncate" title={ah.title}>{ah.title || ah.id}</span>
                  </div>
                  {#if ah.reason}
                    <div class="text-[10.5px] text-text-soft truncate" title={ah.reason}>{ah.reason}</div>
                  {/if}
                </div>
                <div class="flex items-center gap-1 shrink-0">
                  <button type="button" class="btn px-1.5 py-[1px] text-[10px]" disabled={busyIds[ah.id]} onclick={() => void promoteAutoHandled(ah.id)}>Promote</button>
                  <button type="button" class="btn px-1.5 py-[1px] text-[10px]" onclick={() => openTraceModal("digest", ah.id, ah.title || ah.id)}>Trace</button>
                </div>
              </li>
            {/each}
          </ul>
        {/if}
      </section>
    {/if}

    {#if (board.recently_cleared?.length ?? 0) > 0}
      {@const clearedList = board.recently_cleared ?? []}
      <section class="pt-1 border-t border-border-subtle/70 shrink-0 min-w-0">
        <button
          type="button"
          class="w-full flex items-center justify-between gap-2 py-1 text-left bg-transparent border-0 text-[11px] font-medium text-text-soft hover:text-text cursor-pointer"
          aria-expanded={showCleared ? "true" : "false"}
          onclick={() => {
            showCleared = !showCleared;
          }}
        >
          <span>{showCleared ? "▾" : "▸"} Recently auto-cleared ({clearedList.length})</span>
        </button>
        {#if showCleared}
          <ul class="mt-1 flex flex-col gap-1 text-[11px] text-text-soft min-w-0">
            {#each clearedList as cleared, idx (cleared.id || cleared.digest_id || idx)}
              {@const clearedLabel =
                cleared.brief_line || cleared.headline || cleared.title || cleared.id || cleared.digest_id || ""}
              <li class="rounded-[6px] bg-surface-alt/40 px-2 py-1 flex items-start justify-between gap-2 min-w-0">
                <div class="min-w-0 flex-1">
                  <div class="text-text-muted truncate" title={clearedLabel}>
                    {clearedLabel}
                  </div>
                  {#if cleared.resolution_reason}
                    <div class="text-[10.5px] text-text-soft truncate" title={cleared.resolution_reason}>
                      {cleared.resolution_reason}
                    </div>
                  {/if}
                </div>
                {#if cleared.resolved_at}
                  <span class="text-[10px] font-mono tabular-nums shrink-0">{relTime(cleared.resolved_at)}</span>
                {/if}
              </li>
            {/each}
          </ul>
        {/if}
      </section>
    {/if}
  </div>
</div>
