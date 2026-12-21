<script lang="ts" generics="T">
  import { type Snippet, untrack } from 'svelte';
  import {
    computeVirtualWindow,
    observeElementHeight,
    observeViewportMetrics,
    pruneMeasuredHeights,
  } from '../../lib/virtualList';

  type MeasureRowFn = (key: string, node: HTMLElement) => (() => void) | undefined;

  interface Props {
    items: readonly T[];
    getKey: (item: T, index: number) => string;
    expandedKeys: ReadonlySet<string>;
    collapsedEstimateDesktop: number;
    collapsedEstimateMobile: number;
    expandedEstimateDesktop: number;
    expandedEstimateMobile: number;
    initialViewportHeight?: number;
    overscan?: number;
    pruneThreshold?: number;
    scrollContainerClass?: string;
    dataContainer?: 'events' | 'logs';
    header?: Snippet;
    empty: Snippet;
    row: Snippet<[T, string, MeasureRowFn]>;
    footer?: Snippet;
    onScroll?: (scrollTop: number, viewportHeight: number, scrollHeight: number) => void;
  }

  let {
    items,
    getKey,
    expandedKeys,
    collapsedEstimateDesktop,
    collapsedEstimateMobile,
    expandedEstimateDesktop,
    expandedEstimateMobile,
    initialViewportHeight = 560,
    overscan = 8,
    pruneThreshold = 0,
    scrollContainerClass = '',
    dataContainer,
    header,
    empty,
    row,
    footer,
    onScroll,
  }: Props = $props();

  let scrollEl = $state<HTMLDivElement | null>(null);
  let scrollTop = $state(0);
  let viewportHeight = $state(untrack(() => initialViewportHeight));
  let isMobile = $state(false);
  let heightVersion = $state(0);

  const rowHeights = new Map<string, number>();

  const collapsedEstimate = $derived(isMobile ? collapsedEstimateMobile : collapsedEstimateDesktop);
  const expandedEstimate = $derived(isMobile ? expandedEstimateMobile : expandedEstimateDesktop);

  const rowKeys = $derived.by(() => {
    const keys = new Array<string>(items.length);

    for (let i = 0; i < items.length; i += 1) {
      keys[i] = getKey(items[i], i);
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
      overscan,
    });
  });

  const visibleEntries = $derived.by(() => {
    const slice = items.slice(virtualWindow.startIndex, virtualWindow.endIndex);

    return slice.map((item, offset) => {
      const idx = virtualWindow.startIndex + offset;

      return {
        item,
        key: rowKeys[idx] || getKey(item, idx),
      };
    });
  });

  export function resetToTop() {
    scrollTop = 0;

    if (scrollEl) {
      scrollEl.scrollTop = 0;
    }
  }

  export function invalidateRowHeight(key?: string) {
    if (key !== undefined) {
      rowHeights.delete(key);
    } else {
      rowHeights.clear();
    }

    heightVersion += 1;
  }

  export function getScrollTop() {
    return scrollEl ? scrollEl.scrollTop : untrack(() => scrollTop);
  }

  export function shiftScrollTop(deltaPx: number) {
    if (!scrollEl) {
      return;
    }

    const nextTop = scrollEl.scrollTop + deltaPx;

    scrollEl.scrollTop = nextTop;
    scrollTop = nextTop;
  }

  export function getCollapsedEstimate() {
    return untrack(() => collapsedEstimate);
  }

  function measureRowHeight(key: string, node: HTMLElement) {
    return observeElementHeight(node, (height) => {
      const rounded = Math.ceil(height);

      if (rounded > 0 && rowHeights.get(key) !== rounded) {
        rowHeights.set(key, rounded);
        heightVersion += 1;
      }
    });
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

    onScroll?.(top, height, scrollEl.scrollHeight);
  }

  $effect(() => {
    const keys = rowKeys;
    const maxEntries = pruneThreshold;

    untrack(() => {
      pruneMeasuredHeights(rowHeights, keys, maxEntries);
    });
  });

  $effect(() => {
    if (!scrollEl) {
      return;
    }

    return observeViewportMetrics(scrollEl, (clientHeight, mobile) => {
      if (clientHeight > 0) {
        viewportHeight = clientHeight;
      }

      isMobile = mobile;
    });
  });
</script>

<div
  bind:this={scrollEl}
  data-events-scroll-container={dataContainer === 'events' ? '' : undefined}
  data-logs-scroll-container={dataContainer === 'logs' ? '' : undefined}
  class={`relative overflow-y-auto [overflow-anchor:none] [-webkit-overflow-scrolling:touch] overscroll-contain${scrollContainerClass ? ` ${scrollContainerClass}` : ''}`}
  onscroll={handleScroll}
>
  {#if header}
    {@render header()}
  {/if}

  {#if items.length === 0}
    {@render empty()}
  {:else}
    <div class="relative w-full min-w-0" style={`height: ${virtualWindow.totalHeight}px`}>
      <ul
        class="m-0 w-full min-w-0 list-none p-0 will-change-transform"
        style={`transform: translateY(${virtualWindow.offsetTop}px)`}
      >
        {#each visibleEntries as entry (entry.key)}
          {@render row(entry.item, entry.key, measureRowHeight)}
        {/each}
      </ul>
    </div>
  {/if}

  {#if footer}
    {@render footer()}
  {/if}
</div>
