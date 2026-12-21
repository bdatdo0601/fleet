<script lang="ts">
  import { untrack } from 'svelte';
  import { EVENT_TABLE_GRID_CLS } from '../../lib/eventsStream';
  import type { FleetEvent } from '../../lib/types';
  import { shouldLoadMore } from '../../lib/virtualList';
  import SvgIcon from '../SvgIcon.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import VirtualList from '../ui/VirtualList.svelte';
  import EventRowCard, { type EventEscalationResult } from './EventRowCard.svelte';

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

  let listRef = $state<VirtualList<FleetEvent> | null>(null);
  let unseenNewCount = $state(0);

  let prevNewestId = 0;
  let prevTotalCount = 0;

  const expandedKeys = $derived.by(() => {
    const keys = new Set<string>();

    for (const id of expandedIds) {
      keys.add(`ev:${id}`);
    }

    return keys;
  });

  const pruneThreshold = $derived(events.length !== totalCount ? 2500 : 0);

  function getEventKey(ev: FleetEvent) {
    return `ev:${ev.id}`;
  }

  export function resetToTop() {
    unseenNewCount = 0;
    listRef?.resetToTop();
  }

  export function invalidateRowHeight(id?: number) {
    listRef?.invalidateRowHeight(id !== undefined ? `ev:${id}` : undefined);
  }

  function handleScroll(scrollTop: number, viewportHeight: number, scrollHeight: number) {
    if (scrollTop <= 16 && unseenNewCount > 0) {
      unseenNewCount = 0;
    }

    if (hasMore && !loadingMore && !loading && shouldLoadMore(scrollTop, viewportHeight, scrollHeight)) {
      void onLoadOlder();
    }
  }

  $effect(() => {
    const newestId = events.length > 0 ? events[0].id : 0;

    if (totalCount === 0) {
      unseenNewCount = 0;
    } else if (prevNewestId > 0 && newestId > prevNewestId && totalCount > prevTotalCount) {
      const added = Math.max(1, totalCount - prevTotalCount);
      const currentScroll = listRef ? listRef.getScrollTop() : 0;

      if (currentScroll > 16) {
        unseenNewCount = untrack(() => unseenNewCount) + added;
        listRef?.shiftScrollTop(added * listRef.getCollapsedEstimate());
      }
    }

    prevNewestId = newestId;
    prevTotalCount = totalCount;
  });
</script>

<section
  aria-label="Fleet event stream"
  class="relative flex flex-1 min-h-0 flex-col overflow-hidden rounded-[12px] border border-border-subtle bg-surface shadow-card"
>
  <VirtualList
    bind:this={listRef}
    items={events}
    getKey={getEventKey}
    {expandedKeys}
    collapsedEstimateDesktop={36}
    collapsedEstimateMobile={58}
    expandedEstimateDesktop={176}
    expandedEstimateMobile={210}
    initialViewportHeight={600}
    {pruneThreshold}
    scrollContainerClass="flex-1 min-h-0"
    dataContainer="events"
    onScroll={handleScroll}
  >
    {#snippet header()}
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
    {/snippet}

    {#snippet empty()}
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
                {loadingMore ? 'Loading older…' : 'Load older events'}
              </button>
            {/if}
          {/snippet}
        </EmptyState>
      </div>
    {/snippet}

    {#snippet row(ev, _key, measureRowHeight)}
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
    {/snippet}

    {#snippet footer()}
      <div class="flex items-center justify-center gap-2 border-t border-border-subtle/60 bg-surface-alt/35 px-3 py-2.5 text-xs text-text-soft">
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
    {/snippet}
  </VirtualList>

  {#if unseenNewCount > 0}
    <button
      type="button"
      class="absolute top-10 left-1/2 -translate-x-1/2 z-[var(--z-floating)] inline-flex min-h-[32px] cursor-pointer items-center gap-1.5 rounded-full border border-accent/40 bg-surface/95 px-3 py-1 text-xs font-semibold text-accent-text shadow-overlay backdrop-blur-[8px] transition-colors duration-150 hover:bg-accent-soft"
      aria-label="Jump to newest events"
      onclick={resetToTop}
    >
      <SvgIcon paths={['M12 19V5', 'M5 12l7-7 7 7']} className="w-[13px] h-[13px] flex-none" />
      <span>{unseenNewCount} new {unseenNewCount === 1 ? 'event' : 'events'}</span>
    </button>
  {/if}
</section>
