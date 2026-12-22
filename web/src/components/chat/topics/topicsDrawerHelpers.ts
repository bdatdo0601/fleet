import { getContext, setContext } from 'svelte';
import {
  clampChatDrawerWidth,
  collectDrawerChannelChips,
  DEFAULT_CHAT_DRAWER_WIDTH,
  type DrawerChannelChip,
  sortTopicsForDrawer,
  type TopicRecord,
} from '../../../lib/chat/topics';

export type TopicPanel =
  | { kind: 'tools' }
  | { kind: 'actions' | 'rename' | 'move' | 'merge' | 'color'; topicId: string }
  | null;

export interface TopicsDrawerContext {
  readonly channel: string;
  readonly topics: readonly TopicRecord[];
  readonly writableChannels: readonly { id: string; title?: string }[];
  readonly focusedTopicId: string;
  readonly hasMultipleChannels: boolean;
  readonly toneRevision: number;
  readonly selectMode: boolean;
  readonly selectedSet: ReadonlySet<string>;
  readonly selectedTopics: readonly TopicRecord[];
  readonly tidying: boolean;
  readonly channelChips: readonly DrawerChannelChip[];
  readonly effectiveChannelFilter: string;
  readonly totalChipOngoing: number;
  panel: TopicPanel;
  draggingTopicId: string;
  dropTargetTopicId: string;
  filterText: string;
  toggleSelect: (topicId: string) => void;
  clearSelection: () => void;
  toggleSelectMode: () => void;
  selectChannel: (ch: string) => void;
  readonly runTidyTopics: (() => Promise<void>) | undefined;
  notifyToneChanged: (topicId: string, toneIndex: number | null) => void;
  readonly onCreateTopic: (() => void) | undefined;
  readonly onFocusTopic: ((topicId: string, topic: TopicRecord | null) => void) | undefined;
  readonly onToggleStatus: ((topic: TopicRecord, nextStatus: string) => void) | undefined;
  readonly onTogglePin: ((topic: TopicRecord) => void) | undefined;
  readonly onStopTopic: ((topicId: string, topic: TopicRecord) => void) | undefined;
  readonly onMergeTopic: ((source: TopicRecord, target: TopicRecord) => void) | undefined;
  readonly onMergeTopicsBatch:
    | ((sourceIDs: string[], targetID: string, title: string) => Promise<void> | void)
    | undefined;
  readonly onBatchStatus:
    | ((topicIDs: string[], status: 'done' | 'archived') => Promise<void> | void)
    | undefined;
  readonly onMoveTopicChannel: ((topic: TopicRecord, targetChannel: string) => void) | undefined;
  readonly onRenameTopic: ((topic: TopicRecord, nextTitle: string) => void) | undefined;
}

const TOPICS_DRAWER_CTX = Symbol('TopicsDrawerContext');

export function setTopicsDrawerContext(ctx: TopicsDrawerContext) {
  setContext(TOPICS_DRAWER_CTX, ctx);
}

export function getTopicsDrawerContext() {
  return getContext<TopicsDrawerContext>(TOPICS_DRAWER_CTX);
}

export interface DrawerResizeControllerOptions {
  getWidth: () => number;
  onWidthChange: (width: number) => void;
  onWidthCommit: (width: number) => void;
  onDraggingChange?: (dragging: boolean) => void;
}

export function createDrawerResizeController(opts: DrawerResizeControllerOptions) {
  let activeCleanup: (() => void) | null = null;
  const currentVw = () => ('window' in globalThis ? window.innerWidth : 0);

  const commitWidth = (target: number) => {
    const next = clampChatDrawerWidth(target, currentVw());
    opts.onWidthChange(next);
    opts.onWidthCommit(next);
  };

  const startPointerResize = (ev: PointerEvent) => {
    if (ev.button !== 0) {
      return;
    }

    ev.preventDefault();
    activeCleanup?.();

    const startX = ev.clientX;
    const startWidth = opts.getWidth();
    let latestWidth = clampChatDrawerWidth(startWidth, currentVw());
    const prevCursor = document.body.style.cursor;
    const prevSelect = document.body.style.userSelect;
    document.body.style.cursor = 'col-resize';
    document.body.style.userSelect = 'none';
    opts.onDraggingChange?.(true);

    const onMove = (moveEv: PointerEvent) => {
      latestWidth = clampChatDrawerWidth(startWidth + (startX - moveEv.clientX), currentVw());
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

  const resetWidth = () => commitWidth(DEFAULT_CHAT_DRAWER_WIDTH);

  const handleResizeKeydown = (ev: KeyboardEvent) => {
    if (ev.key === 'Home') {
      ev.preventDefault();
      resetWidth();
    } else if (ev.key === 'ArrowLeft' || ev.key === 'ArrowRight') {
      ev.preventDefault();
      commitWidth(opts.getWidth() + (ev.key === 'ArrowLeft' ? 20 : -20));
    }
  };

  return {
    startPointerResize,
    handleResizeKeydown,
    resetWidth,
    destroy: () => activeCleanup?.(),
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
  if (ongoingTopics.some((t) => t.attention_state === 'needs_user')) {
    return 'topic-dot topic-dot-needs';
  }

  if (
    ongoingTopics.some((t) => t.attention_state === 'running' || t.attention_state === 'queued')
  ) {
    return 'topic-dot topic-dot-running';
  }

  return ongoingTopics.length > 0 ? 'topic-dot topic-dot-open' : 'hidden';
}

export function computeBriefingTabDotClass(count: number, actionCount: number) {
  return actionCount > 0
    ? 'topic-dot topic-dot-needs'
    : count > 0
      ? 'topic-dot topic-dot-open'
      : 'hidden';
}

export function computeSessionsTabDotClass(tone: 'none' | 'open' | 'running' | 'needs') {
  return tone === 'needs'
    ? 'topic-dot topic-dot-needs'
    : tone === 'running'
      ? 'topic-dot topic-dot-running'
      : tone === 'open'
        ? 'topic-dot topic-dot-open'
        : 'hidden';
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

  const sortedAllTopics = sortTopicsForDrawer(topics);

  const sortedFilteredTopics = sortTopicsForDrawer(
    filterDrawerTopics(topics, effectiveChannelFilter, filterText)
  );

  return {
    channelChips,
    hasMultipleChannels,
    effectiveChannelFilter,
    totalChipOngoing,
    headerTitle,
    sortedFilteredTopics,
    ongoingTopicsCount: sortedAllTopics.ongoing.length,
    topicsTabDotClass: computeTopicsTabDotClass(sortedAllTopics.ongoing),
  };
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

  if (hasBriefing) {
    return 'briefing' as const;
  }

  return hideTopicsTab && hasSessions ? ('sessions' as const) : ('topics' as const);
}
