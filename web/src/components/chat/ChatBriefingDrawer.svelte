<script lang="ts">
  import { onDestroy, onMount } from "svelte";
  import { api, relTime } from "../../lib/api";
  import {
    type BriefingItem,
    briefingSeverityVariant,
    computeLiveBriefingCounts,
    formatBriefingExpiryHint,
    formatBriefingSummaryText,
    liveItemToBriefingItem,
    partitionBriefingItems,
  } from "../../lib/chat/briefingGroups";
  import { getStringProp, readErrorMessage, readJsonObject } from "../../lib/decode";
  import type { DigestIgnoreScope } from "../../lib/digest";
  import {
    type DigestActionKind,
    digestActionToastMessage,
    postDigestAction,
  } from "../../lib/inboxDigestHelpers";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { LiveBriefingBoard } from "../../lib/triageTypes";
  import Badge from "../Badge.svelte";
  import IgnoreEventsButton from "../inbox/IgnoreEventsButton.svelte";
  import ActionSplitButton, { type ActionSplitItem } from "../ui/ActionSplitButton.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";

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
    max_items: 12,
    fyi_ttl_hours: 4,
    action_ttl_hours: 24,
  });

  let loadedOnce = $state(false);
  let loading = $state(false);
  let loadError = $state("");
  let busyIds = $state<Record<string, boolean>>({});
  let clearing = $state(false);
  let expandedSummaries = $state<Record<string, boolean>>({});
  let expandedGroups = $state<Record<string, boolean>>({});
  let nowMs = $state(Date.now());

  let activeCtrl: AbortController | null = null;
  let refreshTimer: ReturnType<typeof setTimeout> | null = null;
  let ticker: ReturnType<typeof setInterval> | null = null;
  let loadSeq = 0;

  let destroyed = false;
  let prevActive = false;

  const expiresById = $derived(
    Object.fromEntries(board.items.filter((i) => i.expires_at).map((i) => [i.digest_id, i.expires_at])),
  );

  const timestampsById = $derived(
    Object.fromEntries(board.items.map((i) => [i.digest_id, i.updated_at || i.created_at])),
  );

  const normalizedItems = $derived(board.items.map(liveItemToBriefingItem));
  const partition = $derived(partitionBriefingItems(normalizedItems));

  const summaryText = $derived(formatBriefingSummaryText(board.counts));

  function applyBoard(next: LiveBriefingBoard | null | undefined) {
    const items = Array.isArray(next?.items) ? next.items : [];
    const counts = next?.counts || computeLiveBriefingCounts(items, board.counts);

    board = {
      items,
      counts,
      max_items: next?.max_items || 12,
      fyi_ttl_hours: next?.fyi_ttl_hours || 4,
      action_ttl_hours: next?.action_ttl_hours || 24,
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

  export function handleSSE(type: string) {
    if (destroyed || (type !== "digest_updated" && type !== "attention_updated" && type !== "ready")) {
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
    opts: { hours?: number; scope?: DigestIgnoreScope; onTimeout?: string } = {},
  ) {
    const id = item.digest_id;

    if (busyIds[id] || clearing) {
      return;
    }

    busyIds = { ...busyIds, [id]: true };

    try {
      const res = await postDigestAction(id, action, {
        channelId: item.channel_id,
        hours: opts.hours,
        scope: opts.scope,
        onTimeout: opts.onTimeout,
      });

      const remaining = board.items.filter((it) => it.digest_id !== id);
      applyBoard({
        ...board,
        items: remaining,
        counts: computeLiveBriefingCounts(remaining, board.counts),
      });

      const msg = digestActionToastMessage(action, opts);

      if (msg) {
        appStore.toast(msg, "ok");
      }

      if ((action === "open_thread" || action === "investigate") && res?.topic_id) {
        void onFocusTopic?.(res.topic_id, res.channel_id || item.channel_id);
      }

      void refresh();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      const copy = { ...busyIds };
      delete copy[id];
      busyIds = copy;
    }
  }

  async function clearScope(scope: "fyi" | "group" | "all", groupKey = "") {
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

  function deferMenuItems(item: BriefingItem) {
    return [
      {
        id: "defer-4h",
        label: "Defer 4h",
        description: "Hide for 4h unless matching events arrive",
        onSelect: () => {
          void runItemAction(item, "defer", { hours: 4 });
        },
      },
      {
        id: "defer-briefing",
        label: "Defer to next briefing",
        description: "Hold until the next scheduled briefing",
        onSelect: () => {
          void runItemAction(item, "defer", { onTimeout: "briefing" });
        },
      },
      {
        id: "defer-24h",
        label: "Defer 24h",
        description: "Hide for 24h unless matching events arrive",
        onSelect: () => {
          void runItemAction(item, "defer", { hours: 24 });
        },
      },
    ] satisfies ActionSplitItem[];
  }

  function isGroupExpanded(key: string, count: number) {
    return Object.hasOwn(expandedGroups, key) ? expandedGroups[key] : count <= 2;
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

{#snippet drawerCard(item: BriefingItem)}
  {@const busy = clearing || Boolean(busyIds[item.digest_id])}
  {@const sevLower = item.severity.trim().toLowerCase()}
  {@const expHint = formatBriefingExpiryHint(expiresById[item.digest_id], nowMs)}
  {@const ts = timestampsById[item.digest_id]}
  {@const sumExpanded = Boolean(expandedSummaries[item.digest_id])}
  <article class="border border-border-subtle rounded-[9px] px-2.5 py-2 bg-surface-2/40 flex flex-col gap-1.5 min-w-0">
    <div class="flex flex-wrap items-start justify-between gap-1.5 min-w-0">
      <div class="flex flex-wrap items-center gap-1 min-w-0 flex-1">
        <Badge text={item.category} variant="info" />
        {#if item.severity && sevLower !== "info"}
          <Badge text={item.severity} variant={briefingSeverityVariant(item.severity)} />
        {/if}
        <strong class="text-[12.5px] leading-[1.3] text-text break-words">{item.title}</strong>
      </div>
      <span class="text-[10.5px] text-text-soft shrink-0">
        {[ts ? relTime(ts) : "", expHint].filter(Boolean).join(" · ")}
      </span>
    </div>

    {#if item.summary}
      <button
        type="button"
        class={`text-left bg-transparent border-0 p-0 cursor-pointer text-[11.5px] leading-[1.4] text-text-muted break-words ${
          sumExpanded ? "whitespace-pre-wrap" : "line-clamp-2"
        }`}
        onclick={() => {
          expandedSummaries = { ...expandedSummaries, [item.digest_id]: !sumExpanded };
        }}
      >
        {item.summary}
      </button>
    {/if}

    <div class="flex flex-wrap items-center gap-1 pt-0.5">
      <button type="button" class="btn px-2 py-[3px] text-[11px] btn-primary" disabled={busy} onclick={() => void runItemAction(item, "open_thread")}>
        Open
      </button>
      <button type="button" class="btn px-2 py-[3px] text-[11px]" disabled={busy} onclick={() => void runItemAction(item, "investigate")}>
        Investigate
      </button>
      <button type="button" class="btn px-2 py-[3px] text-[11px]" disabled={busy} onclick={() => void runItemAction(item, "done")}>
        Done
      </button>
      <ActionSplitButton
        label="Defer"
        size="xs"
        disabled={busy}
        menuHeader="Defer briefing item"
        items={deferMenuItems(item)}
        onPrimary={() => {
          void runItemAction(item, "defer", { hours: 4 });
        }}
      />
      <IgnoreEventsButton
        size="xs"
        align="right"
        disabled={busy}
        category={item.category}
        subject={item.subject}
        itemTarget={item.ignore_item_target}
        sourceTarget={item.ignore_source_target}
        onIgnore={(hours, scope) => {
          void runItemAction(item, "ignore_events", { hours, scope });
        }}
      />
    </div>
  </article>
{/snippet}

<div class={active ? "flex-1 basis-0 min-h-0 min-w-0 flex flex-col" : "hidden"}>
  <div class="px-3 py-2 border-b border-border flex flex-wrap items-center justify-between gap-1.5">
    <span class="text-xs font-medium text-text-muted">{summaryText}</span>
    <div class="flex flex-wrap items-center gap-1">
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
        <button type="button" class="btn px-2 py-[3px] text-[11px]" onclick={onOpenInbox}>Inbox ↗</button>
      {/if}
    </div>
  </div>

  <div class="flex-1 min-h-0 overflow-y-auto px-3 py-2.5 flex flex-col gap-2.5">
    {#if loadError}
      <AlertBanner variant="danger">{loadError}</AlertBanner>
    {/if}

    {#if loading && board.items.length === 0}
      <div class="text-xs text-text-soft py-4 text-center">Loading live briefing…</div>
    {:else if board.items.length === 0}
      <div class="text-xs text-text-soft border border-dashed border-border rounded-[10px] px-3 py-4 text-center">
        All clear — no active briefings. FYI auto-expires after {board.fyi_ttl_hours}h (max {board.max_items}).
      </div>
    {:else if partition.mode === "flat"}
      {#each partition.flatItems as item (item.digest_id)}
        {@render drawerCard(item)}
      {/each}
    {:else}
      {#if partition.actionItems.length > 0}
        <section class="flex flex-col gap-1.5 min-w-0">
          <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-danger-text">
            Action needed ({partition.actionItems.length})
          </div>
          {#each partition.actionItems as item (item.digest_id)}
            {@render drawerCard(item)}
          {/each}
        </section>
      {/if}

      {#each partition.groups as group (group.key)}
        {@const open = isGroupExpanded(group.key, group.items.length)}
        <section class="border border-border-subtle rounded-[10px] bg-surface-2/20 p-2 flex flex-col gap-1.5 min-w-0">
          <div class="flex items-center justify-between gap-2 min-w-0">
            <button
              type="button"
              class="flex items-center gap-1.5 min-w-0 flex-1 text-left bg-transparent border-0 p-0 cursor-pointer text-text font-semibold text-xs"
              aria-expanded={open}
              onclick={() => {
                expandedGroups = { ...expandedGroups, [group.key]: !open };
              }}
            >
              <span class="text-[11px] text-text-soft shrink-0">{open ? "▾" : "▸"}</span>
              <span class="truncate">{group.label}</span>
              <Badge text={`${group.items.length}`} variant="info" />
            </button>
            <button
              type="button"
              class="btn px-2 py-[2px] text-[11px] shrink-0"
              disabled={clearing}
              onclick={() => void clearScope("group", group.key)}
            >
              Clear
            </button>
          </div>
          {#if open}
            <div class="flex flex-col gap-1.5 min-w-0">
              {#each group.items as item (item.digest_id)}
                {@render drawerCard(item)}
              {/each}
            </div>
          {/if}
        </section>
      {/each}
    {/if}
  </div>
</div>
