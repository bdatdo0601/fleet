import {
  type ChatDrawerTab,
  collectDrawerChannelChips,
  sortTopicsForDrawer,
  type TopicRecord,
} from '../../../lib/chat/topics';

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

export function resolveDrawerEffectiveTab(
  activeTab: ChatDrawerTab,
  hasTabs: boolean,
  hasSessions: boolean,
  hasJobs: boolean,
  hideTopicsTab: boolean
) {
  if (!hasTabs) {
    return 'topics' as const;
  }

  if (activeTab === 'sessions' && hasSessions) {
    return 'sessions' as const;
  }

  if (activeTab === 'jobs' && hasJobs) {
    return 'jobs' as const;
  }

  if (hideTopicsTab) {
    return hasSessions ? ('sessions' as const) : hasJobs ? ('jobs' as const) : ('topics' as const);
  }

  return 'topics' as const;
}
