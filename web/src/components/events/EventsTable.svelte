<script lang="ts">
  import { untrack } from "svelte";
  import { EVENT_TABLE_GRID_CLS } from "../../lib/eventsStream";
  import type { FleetEvent } from "../../lib/types";
  import { computeVirtualWindow, shouldLoadMore } from "../../lib/virtualList";
  import SvgIcon from "../SvgIcon.svelte";
  import EmptyState from "../ui/EmptyState.svelte";
  import EventRowCard, { type EventEscalationResult } from "./EventRowCard.svelte";

  interface Props {
    events: readonly FleetEvent[];
    totalCount: number;
    channels: readonly { id: string; title?: string }[];
    expandedIds: ReadonlySet<number>;
    busyIds: ReadonlySet<number>;
    canManageTrust?: boolean;
    escalatedById: Record<number, EventEscalationResult>;
    hasMore: boolean;
    loading: boolean;
    loadingMore: boolean;
    onToggleRow: (id: number) => void;
    onClearFilters: () => void;
    onLoadOlder: () => Promise<void> | void;
    onEscalate: (event: FleetEvent, channel: string, note: string) => Promise<void>;
    onSetTrust?: (
      event: FleetEvent,
      trust: 'trusted' | 'untrusted',
      scope: 'actor' | 'category'
    ) => Promise<void>;
    onInspectSession: (sessionId: string) => void;
    onNavigate: (hash: string) => void;
  }

  let {
    events,
    totalCount,
    channels,
    expandedIds,
    busyIds,
    canManageTrust = false,
    escalatedById,
    hasMore,
    loading,
    loadingMore,
    onToggleRow,
    onClearFilters,
    onLoadOlder,
    onEscalate,
    onSetTrust,
    onInspectSession,
    onNavigate,
  }: Props = $props();

  let scrollEl = $state<HTMLDivElement | null>(null);
  let scrollTop = $state(0);
  let viewportHeight = $state(600);
  let isMobile = $state(false);
  let heightVersion = $state(0);
  let unseenNewCount = $state(0);

  const rowHeights = new Map<string, number>();
  let prevNewestId = 0;
  let prevTotalCount = 0;

  const collapsedEstimate = $derived(isMobile ? 58 : 36);
  const expandedEstimate = $derived(isMobile ? 210 : 176);

  const expandedKeys = $derived.by(() => {
    const keys = new Set<string>();

    for (const id of expandedIds) {
      keys.add(`ev:${id}`);
    }

    return keys;
  });

  const rowKeys = $derived.by(() => {
    const keys = new Array<string>(events.length);

    for (let i = 0; i < events.length; i += 1) {
      keys[i] = `ev:${events[i].id}`;
    }

    return keys;
  });

  const virtualWindow = $derived.by(() => {
    void heightVersion;

    return computeVirtualWindow({
      keys: rowKeys,
      expandedKeys,
      heights: rowHeights,
      scrollTop,
      viewportHeight,
      collapsedEstimate,
      expandedEstimate,
      overscan: 8,
    });
  });

  const visibleEvents = $derived(
    events.slice(virtualWindow.startIndex, virtualWindow.endIndex)
  );

  export function resetToTop() {
    unseenNewCount = 0;
    scrollTop = 0;

    if (scrollEl) {
      scrollEl.scrollTop = 0;
    }
  }

  export function invalidateRowHeight(id?: number) {
    if (id !== undefined) {
      rowHeights.delete(`ev:${id}`);
    } else {
      rowHeights.clear();
    }

    heightVersion += 1;
  }

  function measureRowHeight(key: string, node: HTMLElement) {
    const recordHeight = (height: number) => {
      const rounded = Math.ceil(height);

      if (rounded > 0 && rowHeights.get(key) !== rounded) {
        rowHeights.set(key, rounded);
        heightVersion += 1;
      }
    };

    recordHeight(node.getBoundingClientRect().height || node.offsetHeight);

    if (typeof ResizeObserver === "undefined") {
      return undefined;
    }

    const observer = new ResizeObserver((entries) => {
      for (const entry of entries) {
        recordHeight(entry.contentRect.height);
      }
    });

    observer.observe(node);

    return () => {
      observer.disconnect();
    };
  }

  function handleScroll() {
    if (!scrollEl) {
      return;
    }

    const top = scrollEl.scrollTop;
    const height = scrollEl.clientHeight || viewportHeight;
    scrollTop = top;

    if (scrollEl.clientHeight > 0 && scrollEl.clientHeight !== viewportHeight) {
      viewportHeight = scrollEl.clientHeight;
    }

    if (top <= 16 && unseenNewCount > 0) {
      unseenNewCount = 0;
    }

    if (hasMore && !loadingMore && !loading && shouldLoadMore(top, height, scrollEl.scrollHeight)) {
      void onLoadOlder();
    }
  }

  function pruneRowHeights() {
    if (totalCount === 0) {
      unseenNewCount = 0;
      rowHeights.clear();

      return;
    }

    if (events.length !== totalCount && rowHeights.size <= 2500) {
      return;
    }

    const activeKeys = new Set(rowKeys);

    for (const k of rowHeights.keys()) {
      if (!activeKeys.has(k)) {
        rowHeights.delete(k);
      }
    }
  }

  $effect(() => {
    const newestId = events.length > 0 ? events[0].id : 0;

    if (prevNewestId > 0 && newestId > prevNewestId && totalCount > prevTotalCount) {
      const added = Math.max(1, totalCount - prevTotalCount);
      const currentScroll = scrollEl ? scrollEl.scrollTop : untrack(() => scrollTop);

      if (currentScroll > 16) {
        unseenNewCount = untrack(() => unseenNewCount) + added;

        if (scrollEl) {
          const nextTop = currentScroll + added * untrack(() => collapsedEstimate);
          scrollEl.scrollTop = nextTop;
          scrollTop = nextTop;
        }
      }
    }

    pruneRowHeights();
    prevNewestId = newestId;
    prevTotalCount = totalCount;
  });

  $effect(() => {
    if (!scrollEl) {
      return;
    }

    const syncMetrics = () => {
      if (!scrollEl) {
        return;
      }

      if (scrollEl.clientHeight > 0) {
        viewportHeight = scrollEl.clientHeight;
      }

      isMobile = typeof window !== "undefined" && window.innerWidth < 768;
    };

    syncMetrics();

    if (typeof ResizeObserver === "undefined") {
      return;
    }

    const observer = new ResizeObserver(syncMetrics);
    observer.observe(scrollEl);

    return () => {
      observer.disconnect();
    };
  });
</script>

<section
  aria-label="Fleet event stream"
  class="relative flex-1 min-h-0 flex flex-col rounded-[12px] border border-border-subtle bg-surface overflow-hidden shadow-card"
>
  <div
    bind:this={scrollEl}
    data-events-scroll-container
    class="relative flex-1 min-h-0 overflow-y-auto [overflow-anchor:none] [-webkit-overflow-scrolling:touch] overscroll-contain"
    onscroll={handleScroll}
  >
    <div
      class={`${EVENT_TABLE_GRID_CLS} max-md:hidden sticky top-0 z-10 h-8 border-b border-border bg-surface-alt/95 backdrop-blur-[6px] text-[10.5px] font-semibold uppercase tracking-[0.05em] text-text-soft`}
    >
      <span aria-hidden="true"></span>
      <span>Time</span>
      <span>Level</span>
      <span>Type</span>
      <span>Source</span>
      <span>Event</span>
    </div>

    {#if events.length === 0}
      <div class="p-4">
        <EmptyState description="No events match the current filters.">
          {#snippet actions()}
            <button type="button" class="btn btn-sm" onclick={onClearFilters}>
              Clear filters
            </button>
            {#if hasMore}
              <button
                type="button"
                class="btn btn-sm"
                disabled={loadingMore}
                onclick={() => void onLoadOlder()}
              >
                {loadingMore ? "Loading older…" : "Load older events"}
              </button>
            {/if}
          {/snippet}
        </EmptyState>
      </div>
    {:else}
      <div class="relative w-full min-w-0" style={`height: ${virtualWindow.totalHeight}px`}>
        <ul
          class="list-none m-0 p-0 w-full min-w-0 will-change-transform"
          style={`transform: translateY(${virtualWindow.offsetTop}px)`}
        >
          {#each visibleEvents as ev (ev.id)}
            <EventRowCard
              event={ev}
              expanded={expandedIds.has(ev.id)}
              {channels}
              busy={busyIds.has(ev.id)}
              {canManageTrust}
              escalated={escalatedById[ev.id] || null}
              onToggle={onToggleRow}
              onMeasure={measureRowHeight}
              {onEscalate}
              {onSetTrust}
              {onInspectSession}
              {onNavigate}
            />
          {/each}
        </ul>
      </div>
    {/if}

    <div class="flex items-center justify-center gap-2 py-2.5 px-3 text-xs text-text-soft border-t border-border-subtle/60 bg-surface-alt/35">
      {#if loadingMore}
        <span class="font-mono text-[11.5px]">Loading older events…</span>
      {:else if hasMore}
        <button type="button" class="btn btn-sm" onclick={() => void onLoadOlder()}>
          Load older events
        </button>
      {:else}
        <span class="font-mono text-[11px]">
          End of event stream · {totalCount} events
        </span>
      {/if}
    </div>
  </div>

  {#if unseenNewCount > 0}
    <button
      type="button"
      class="absolute top-10 left-1/2 -translate-x-1/2 z-[var(--z-floating)] inline-flex items-center gap-1.5 min-h-[32px] px-3 py-1 rounded-full border border-accent/40 bg-surface/95 backdrop-blur-[8px] text-accent-text text-xs font-semibold shadow-overlay cursor-pointer hover:bg-accent-soft transition-colors duration-150"
      aria-label="Jump to newest events"
      onclick={resetToTop}
    >
      <SvgIcon paths={["M12 19V5", "M5 12l7-7 7 7"]} className="w-[13px] h-[13px] flex-none" />
      <span>{unseenNewCount} new {unseenNewCount === 1 ? "event" : "events"}</span>
    </button>
  {/if}
</section>
