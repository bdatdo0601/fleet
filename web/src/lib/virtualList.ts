export interface VirtualWindowInput {
  keys: readonly string[];
  expandedKeys: ReadonlySet<string>;
  heights: ReadonlyMap<string, number>;
  scrollTop: number;
  viewportHeight: number;
  collapsedEstimate: number;
  expandedEstimate: number;
  overscan?: number;
}

export interface VirtualWindowResult {
  startIndex: number;
  endIndex: number;
  totalHeight: number;
  offsetTop: number;
}

function estimateRowHeight(
  key: string,
  expandedKeys: ReadonlySet<string>,
  heights: ReadonlyMap<string, number>,
  collapsedEstimate: number,
  expandedEstimate: number
) {
  const measured = heights.get(key);

  if (measured !== undefined && measured > 0) {
    return measured;
  }

  return expandedKeys.has(key) ? expandedEstimate : collapsedEstimate;
}

function findFirstVisibleIndex(offsets: readonly number[], scrollTop: number) {
  let lo = 0;
  let hi = offsets.length - 2;

  while (lo < hi) {
    const mid = Math.floor((lo + hi) / 2);

    if (offsets[mid + 1] <= scrollTop) {
      lo = mid + 1;
    } else {
      hi = mid;
    }
  }

  return lo;
}

function findLastVisibleIndex(
  offsets: readonly number[],
  startIdx: number,
  viewportBottom: number
) {
  let lo = startIdx;
  let hi = offsets.length - 2;

  while (lo < hi) {
    const mid = Math.ceil((lo + hi) / 2);

    if (offsets[mid] <= viewportBottom) {
      lo = mid;
    } else {
      hi = mid - 1;
    }
  }

  return lo;
}

export function computeVirtualWindow(input: VirtualWindowInput) {
  const count = input.keys.length;

  if (count === 0) {
    return {
      startIndex: 0,
      endIndex: 0,
      totalHeight: 0,
      offsetTop: 0,
    } satisfies VirtualWindowResult;
  }

  const overscan = input.overscan ?? 8;
  const offsets = new Array<number>(count + 1);
  offsets[0] = 0;

  for (let i = 0; i < count; i += 1) {
    const h = estimateRowHeight(
      input.keys[i],
      input.expandedKeys,
      input.heights,
      input.collapsedEstimate,
      input.expandedEstimate
    );

    offsets[i + 1] = offsets[i] + h;
  }

  const totalHeight = offsets[count];
  const clampedTop = Math.max(0, Math.min(input.scrollTop, totalHeight));
  const viewportBottom = clampedTop + Math.max(input.viewportHeight, 1);

  const firstVisible = findFirstVisibleIndex(offsets, clampedTop);
  const lastVisible = findLastVisibleIndex(offsets, firstVisible, viewportBottom);

  const startIndex = Math.max(0, firstVisible - overscan);
  const endIndex = Math.min(count, lastVisible + 1 + overscan);

  return {
    startIndex,
    endIndex,
    totalHeight,
    offsetTop: offsets[startIndex],
  } satisfies VirtualWindowResult;
}

export function shouldLoadMore(
  scrollTop: number,
  viewportHeight: number,
  scrollHeight: number,
  thresholdPx = 280
) {
  if (scrollHeight <= 0 || viewportHeight <= 0) {
    return false;
  }

  return scrollHeight - (scrollTop + viewportHeight) <= thresholdPx;
}

export function pruneMeasuredHeights(
  heights: Map<string, number>,
  activeKeys: readonly string[],
  maxEntries = 0
) {
  if (activeKeys.length === 0) {
    heights.clear();

    return;
  }

  if (maxEntries > 0 && heights.size <= maxEntries) {
    return;
  }

  const activeSet = new Set(activeKeys);

  for (const key of heights.keys()) {
    if (!activeSet.has(key)) {
      heights.delete(key);
    }
  }
}

export function observeElementHeight(node: HTMLElement, onHeight: (height: number) => void) {
  onHeight(node.getBoundingClientRect().height || node.offsetHeight);

  if (typeof ResizeObserver === 'undefined') {
    return undefined;
  }

  const observer = new ResizeObserver((entries) => {
    for (const entry of entries) {
      onHeight(entry.contentRect.height);
    }
  });

  observer.observe(node);

  return () => {
    observer.disconnect();
  };
}

export function observeViewportMetrics(
  node: HTMLElement,
  onChange: (viewportHeight: number, isMobile: boolean) => void
) {
  const sync = () => {
    const mobile = typeof window !== 'undefined' && window.innerWidth < 768;

    onChange(node.clientHeight, mobile);
  };

  sync();

  if (typeof ResizeObserver === 'undefined') {
    return undefined;
  }

  const observer = new ResizeObserver(sync);

  observer.observe(node);

  return () => {
    observer.disconnect();
  };
}
