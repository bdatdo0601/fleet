import type { TopicRecord } from './topics';
import {
  type ClassifiedWorkspaceFile,
  type CollectWorkspaceTopicsResult,
  classifyWorkspaceFile,
  EXT_LABELS,
  formatWorkspaceSourceLabel,
  isTextPreviewableFile,
  SOURCE_LABELS,
  TEXT_PREVIEW_EXTS,
  type WorkspaceDirection,
  type WorkspaceFileItem,
  type WorkspaceFileKind,
  type WorkspaceListing,
  type WorkspaceTopicGroup,
  type WorkspaceTopicSummary,
} from './workspaceFormat';

export {
  type ClassifiedWorkspaceFile,
  type CollectWorkspaceTopicsResult,
  classifyWorkspaceFile,
  EXT_LABELS,
  formatWorkspaceSourceLabel,
  isTextPreviewableFile,
  SOURCE_LABELS,
  TEXT_PREVIEW_EXTS,
  type WorkspaceDirection,
  type WorkspaceFileItem,
  type WorkspaceFileKind,
  type WorkspaceListing,
  type WorkspaceTopicGroup,
  type WorkspaceTopicSummary,
};

function isArrayOf<T>(value: readonly T[] | null | undefined): value is readonly T[] {
  return Array.isArray(value);
}

function buildTopicMetaMap(channelTopics: readonly TopicRecord[]) {
  const map = new Map<string, TopicRecord>();

  for (const t of isArrayOf(channelTopics) ? channelTopics : []) {
    if (t.id) {
      map.set(t.id, t);
    }
  }

  return map;
}

function applyKnownTopicMeta(existing: WorkspaceTopicSummary, known: TopicRecord | undefined) {
  if (!known) {
    return;
  }

  existing.slug = existing.slug || known.slug || '';
  existing.title = existing.title || known.title || '';
  existing.status = existing.status || known.status || '';
  existing.attention_state = known.attention_state || '';
}

function recordWorkspaceTopicItem(
  byID: Map<string, WorkspaceTopicSummary>,
  item: WorkspaceFileItem,
  topicMetaMap: Map<string, TopicRecord>
) {
  const topicID = item.topic_id || '';
  const cls = classifyWorkspaceFile(item);

  const existing: WorkspaceTopicSummary = byID.get(topicID) || {
    id: topicID,
    slug: item.topic_slug || '',
    title: item.topic_title || '',
    status: item.topic_status || '',
    attention_state: '',
    count: 0,
    outCount: 0,
    inCount: 0,
    totalBytes: 0,
    latestAt: '',
  };

  applyKnownTopicMeta(existing, topicMetaMap.get(topicID));
  existing.count++;

  if (cls.direction === 'out') {
    existing.outCount++;
  } else if (cls.direction === 'in') {
    existing.inCount++;
  }

  existing.totalBytes += item.size_bytes ?? 0;

  if (item.modified_at && (!existing.latestAt || item.modified_at > existing.latestAt)) {
    existing.latestAt = item.modified_at;
  }

  byID.set(topicID, existing);
}

/**
 * Summarize workspace files grouped by topic along with unassigned file count.
 */
export function collectWorkspaceTopics(
  listing: WorkspaceListing | null | undefined,
  channelTopics: readonly TopicRecord[] = []
) {
  const topicMetaMap = buildTopicMetaMap(channelTopics);

  const all: WorkspaceFileItem[] = [
    ...(isArrayOf(listing?.out) ? listing.out : []),
    ...(isArrayOf(listing?.in) ? listing.in : []),
    ...(isArrayOf(listing?.root) ? listing.root : []),
  ];

  const byID = new Map<string, WorkspaceTopicSummary>();
  let unassignedCount = 0;

  for (const item of all) {
    if (!item.topic_id) {
      unassignedCount++;
      continue;
    }

    recordWorkspaceTopicItem(byID, item, topicMetaMap);
  }

  const topics = Array.from(byID.values()).sort((a, b) => {
    if (a.latestAt !== b.latestAt) {
      return b.latestAt.localeCompare(a.latestAt);
    }

    return (a.title || a.slug || a.id).localeCompare(b.title || b.slug || b.id);
  });

  return { topics, unassignedCount } satisfies CollectWorkspaceTopicsResult;
}

function matchesTopicFilter(item: WorkspaceFileItem, topicFilter: string) {
  if (topicFilter === '__unassigned__') {
    return !item.topic_id;
  }

  if (topicFilter) {
    return item.topic_id === topicFilter;
  }

  return true;
}

function matchesWorkspaceFilter(
  item: WorkspaceFileItem,
  topicFilter: string,
  q: string,
  includeSpills: boolean
) {
  const cls = classifyWorkspaceFile(item);

  if (!includeSpills && cls.isSpill) {
    return false;
  }

  if (!matchesTopicFilter(item, topicFilter)) {
    return false;
  }

  if (!q) {
    return true;
  }

  const hay = [
    item.path,
    item.label,
    item.source,
    formatWorkspaceSourceLabel(item.source),
    item.topic_slug,
    item.topic_title,
    item.mime_type,
    cls.kindLabel,
  ]
    .filter(Boolean)
    .join(' ')
    .toLowerCase();

  return hay.includes(q);
}

/**
 * Filter workspace items by topic, search query, and spill visibility.
 */
export function filterWorkspaceItems(
  items: readonly WorkspaceFileItem[] | null | undefined,
  {
    topicFilter = '',
    query = '',
    includeSpills = false,
  }: { topicFilter?: string; query?: string; includeSpills?: boolean } = {}
) {
  const list = isArrayOf(items) ? items : [];
  const q = query.trim().toLowerCase();

  return list.filter((item) => matchesWorkspaceFilter(item, topicFilter, q, includeSpills));
}

function createTopicGroup(
  item: WorkspaceFileItem,
  key: string,
  topicMetaMap: Map<string, TopicRecord>
) {
  const known = item.topic_id ? topicMetaMap.get(item.topic_id) : null;

  return {
    id: item.topic_id || '',
    key,
    slug: item.topic_slug || known?.slug || '',
    title:
      item.topic_title ||
      known?.title ||
      (item.topic_id ? item.topic_id : 'Unassigned / Channel-wide'),
    status: item.topic_status || known?.status || '',
    attention_state: known?.attention_state || '',
    outputs: [],
    inputs: [],
    other: [],
    totalBytes: 0,
    latestAt: '',
  } satisfies WorkspaceTopicGroup;
}

function addItemToTopicGroup(
  groups: Map<string, WorkspaceTopicGroup>,
  item: WorkspaceFileItem,
  topicMetaMap: Map<string, TopicRecord>
) {
  const key = item.topic_id || '__unassigned__';
  let g = groups.get(key);

  if (!g) {
    g = createTopicGroup(item, key, topicMetaMap);
    groups.set(key, g);
  }

  const cls = classifyWorkspaceFile(item);

  if (cls.direction === 'out') {
    g.outputs.push(item);
  } else if (cls.direction === 'in') {
    g.inputs.push(item);
  } else {
    g.other.push(item);
  }

  g.totalBytes += item.size_bytes ?? 0;

  if (item.modified_at && (!g.latestAt || item.modified_at > g.latestAt)) {
    g.latestAt = item.modified_at;
  }
}

function compareWorkspaceTopicGroups(
  a: WorkspaceTopicGroup,
  b: WorkspaceTopicGroup,
  focusedTopicID: string
) {
  const aUnassigned = a.key === '__unassigned__';
  const bUnassigned = b.key === '__unassigned__';

  if (aUnassigned !== bUnassigned) {
    return aUnassigned ? 1 : -1;
  }

  if (focusedTopicID) {
    const aFocused = a.id === focusedTopicID;
    const bFocused = b.id === focusedTopicID;

    if (aFocused !== bFocused) {
      return aFocused ? -1 : 1;
    }
  }

  if (a.latestAt !== b.latestAt) {
    return b.latestAt.localeCompare(a.latestAt);
  }

  return a.title.localeCompare(b.title);
}

/**
 * Group workspace files by topic, placing focused topics first and unassigned last.
 */
export function groupWorkspaceByTopic(
  items: readonly WorkspaceFileItem[] | null | undefined,
  {
    focusedTopicID = '',
    channelTopics = [],
  }: { focusedTopicID?: string; channelTopics?: readonly TopicRecord[] } = {}
) {
  const topicMetaMap = buildTopicMetaMap(channelTopics);
  const groups = new Map<string, WorkspaceTopicGroup>();

  for (const item of isArrayOf(items) ? items : []) {
    addItemToTopicGroup(groups, item, topicMetaMap);
  }

  return Array.from(groups.values()).sort((a, b) =>
    compareWorkspaceTopicGroups(a, b, focusedTopicID)
  );
}
