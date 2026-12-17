import {
  clampChatDrawerWidth,
  collectDrawerChannelChips,
  DEFAULT_CHAT_DRAWER_WIDTH,
  sortTopicsForDrawer,
  type TopicRecord,
} from '../../../lib/chat/topics';

export type TopicPanel =
  | { kind: 'tools' }
  | { kind: 'actions' | 'rename' | 'move' | 'merge' | 'color'; topicId: string }
  | null;

export interface DrawerResizeControllerOptions {
  getWidth: () => number;
  onWidthChange: (width: number) => void;
  onWidthCommit: (width: number) => void;
  onDraggingChange?: (dragging: boolean) => void;
}

export function createDrawerResizeController(opts: DrawerResizeControllerOptions) {
  let activeCleanup: (() => void) | null = null;

  const startPointerResize = (ev: PointerEvent) => {
    if (ev.button !== 0) {
      return;
    }

    ev.preventDefault();
    activeCleanup?.();

    const startX = ev.clientX;
    const startWidth = opts.getWidth();
    const initialVw = 'window' in globalThis ? window.innerWidth : 0;
    let latestWidth = clampChatDrawerWidth(startWidth, initialVw);

    const prevCursor = document.body.style.cursor;
    const prevSelect = document.body.style.userSelect;
    document.body.style.cursor = 'col-resize';
    document.body.style.userSelect = 'none';
    opts.onDraggingChange?.(true);

    const onMove = (moveEv: PointerEvent) => {
      const vw = 'window' in globalThis ? window.innerWidth : 0;
      latestWidth = clampChatDrawerWidth(startWidth + (startX - moveEv.clientX), vw);
      opts.onWidthChange(latestWidth);
    };

    const cleanup = () => {
      window.removeEventListener('pointermove', onMove);
      window.removeEventListener('pointerup', finish);
      window.removeEventListener('pointercancel', finish);
      document.body.style.cursor = prevCursor;
      document.body.style.userSelect = prevSelect;
      opts.onDraggingChange?.(false);

      if (activeCleanup === cleanup) {
        activeCleanup = null;
      }
    };

    const finish = () => {
      cleanup();
      opts.onWidthCommit(latestWidth);
    };

    activeCleanup = cleanup;
    window.addEventListener('pointermove', onMove);
    window.addEventListener('pointerup', finish);
    window.addEventListener('pointercancel', finish);
  };

  const resetWidth = () => {
    const vw = 'window' in globalThis ? window.innerWidth : 0;
    const next = clampChatDrawerWidth(DEFAULT_CHAT_DRAWER_WIDTH, vw);
    opts.onWidthChange(next);
    opts.onWidthCommit(next);
  };

  const handleResizeKeydown = (ev: KeyboardEvent) => {
    if (ev.key === 'Home') {
      ev.preventDefault();
      resetWidth();

      return;
    }

    if (ev.key !== 'ArrowLeft' && ev.key !== 'ArrowRight') {
      return;
    }

    ev.preventDefault();
    const vw = 'window' in globalThis ? window.innerWidth : 0;
    const delta = ev.key === 'ArrowLeft' ? 20 : -20;
    const next = clampChatDrawerWidth(opts.getWidth() + delta, vw);
    opts.onWidthChange(next);
    opts.onWidthCommit(next);
  };

  const destroy = () => {
    activeCleanup?.();
  };

  return {
    startPointerResize,
    handleResizeKeydown,
    resetWidth,
    destroy,
  };
}

export function filterDrawerTopics(
  topics: readonly TopicRecord[],
  effectiveChannelFilter: string,
  filterText: string
) {
  const q = filterText.trim().toLowerCase();

  const byChannel =
    effectiveChannelFilter !== 'all'
      ? topics.filter((t) => (t.channel_id || '').trim() === effectiveChannelFilter)
      : topics;

  if (!q) {
    return byChannel;
  }

  return byChannel.filter(
    (t) =>
      (t.title || '').toLowerCase().includes(q) ||
      (t.slug || '').toLowerCase().includes(q) ||
      (t.last_preview || '').toLowerCase().includes(q) ||
      (t.channel_id || '').toLowerCase().includes(q) ||
      `#${(t.channel_id || '').toLowerCase()}`.includes(q)
  );
}

export function computeTopicsTabDotClass(ongoingTopics: readonly TopicRecord[]) {
  const hasNeeds = ongoingTopics.some((t) => t.attention_state === 'needs_user');

  const hasRunning = ongoingTopics.some(
    (t) => t.attention_state === 'running' || t.attention_state === 'queued'
  );

  if (hasNeeds) {
    return 'topic-dot topic-dot-needs';
  }

  if (hasRunning) {
    return 'topic-dot topic-dot-running';
  }

  return ongoingTopics.length > 0 ? 'topic-dot topic-dot-open' : 'hidden';
}

export function computeBriefingTabDotClass(count: number, actionCount: number) {
  if (actionCount > 0) {
    return 'topic-dot topic-dot-needs';
  }

  return count > 0 ? 'topic-dot topic-dot-open' : 'hidden';
}

export function computeSessionsTabDotClass(tone: 'none' | 'open' | 'running' | 'needs') {
  if (tone === 'needs') {
    return 'topic-dot topic-dot-needs';
  }

  if (tone === 'running') {
    return 'topic-dot topic-dot-running';
  }

  return tone === 'open' ? 'topic-dot topic-dot-open' : 'hidden';
}

export function computeTopicsDrawerState(
  topics: readonly TopicRecord[],
  channel: string,
  channelFilter: string,
  filterText: string
) {
  const channelChips = collectDrawerChannelChips(topics, channel);
  const hasMultipleChannels = channelChips.length > 1;

  const effectiveChannelFilter =
    channelFilter !== 'all' && !channelChips.some((c) => c.channel === channelFilter)
      ? 'all'
      : channelFilter;

  const totalChipOngoing = channelChips.reduce((sum, c) => sum + c.ongoingCount, 0);

  const headerTitle =
    effectiveChannelFilter !== 'all'
      ? `Topics · #${effectiveChannelFilter}`
      : hasMultipleChannels
        ? 'Topics · All channels'
        : `Topics · #${channel}`;

  const filteredTopics = filterDrawerTopics(topics, effectiveChannelFilter, filterText);
  const sortedAllTopics = sortTopicsForDrawer(topics);
  const sortedFilteredTopics = sortTopicsForDrawer(filteredTopics);
  const ongoingTopicsCount = sortedAllTopics.ongoing.length;
  const topicsTabDotClass = computeTopicsTabDotClass(sortedAllTopics.ongoing);

  return {
    channelChips,
    hasMultipleChannels,
    effectiveChannelFilter,
    totalChipOngoing,
    headerTitle,
    sortedFilteredTopics,
    ongoingTopicsCount,
    topicsTabDotClass,
  };
}

function pickHiddenTopicsTab(hasBriefing: boolean, hasSessions: boolean) {
  if (hasBriefing) {
    return 'briefing' as const;
  }

  return hasSessions ? ('sessions' as const) : ('topics' as const);
}

export function resolveDrawerEffectiveTab(
  activeTab: string,
  hasTabs: boolean,
  hasBriefing: boolean,
  hasSessions: boolean,
  hideTopicsTab: boolean
) {
  if (!hasTabs) {
    return 'topics' as const;
  }

  const norm = activeTab.trim().toLowerCase();

  if (norm === 'briefing' && hasBriefing) {
    return 'briefing' as const;
  }

  if (norm === 'sessions' && hasSessions) {
    return 'sessions' as const;
  }

  if (norm === 'topics' && !hideTopicsTab) {
    return 'topics' as const;
  }

  return hideTopicsTab
    ? pickHiddenTopicsTab(hasBriefing, hasSessions)
    : hasBriefing
      ? ('briefing' as const)
      : ('topics' as const);
}
