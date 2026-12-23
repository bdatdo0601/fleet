import { getStringProp, isJsonObject, type JsonObject, type JsonValue } from '../decode';
import { type ExternalLink, readExternalLinksProp } from '../externalLinks';
import type {
  AttachedSessionSummary,
  BriefingActionTaken,
  BriefingLinkedTopic,
  BriefingLinkSuggestion,
  BriefingSuggestedAction,
  BriefingTrack,
  LiveBriefingItem,
  PacketOpenLoop,
} from '../triageTypes';
import { normalizeGroupFields } from './briefingGroupNormalize';
import {
  compareBriefingPriority,
  decodeOpenLoops,
  decodeStringArray,
  maxGroupPriority,
} from './briefingPriority';
import { decodeBriefingTrackExtras } from './briefingTracks';
import { decodeAttachedSessions } from './sessionOwnerApi';

export {
  briefingSeverityVariant,
  computeLiveBriefingCounts,
  formatBriefingExpiryHint,
  formatBriefingNextCheckHint,
  formatBriefingSummaryText,
} from './briefingPriority';

export { briefLineForItem } from './briefingText';

export interface BriefingItem {
  digest_id: string;
  category: string;
  archetype?: string;
  rolling_key?: string;
  severity: string;
  subject: string;
  title: string;
  brief_line: string;
  summary: string;
  suggested_action: string;
  facts?: string[];
  open_loops?: PacketOpenLoop[];
  digest_count?: number;
  event_count?: number;
  tracks?: BriefingTrack[];
  suggested_links?: BriefingLinkSuggestion[];
  entity_keys?: string[];
  trace_key?: string;
  external_links?: ExternalLink[];
  briefing_state: string;
  priority_score: number;
  priority_reason: string;
  live_status: string;
  watch_condition: string;
  watch_max_checks: number;
  next_check_at: string;
  check_count: number;
  status: string;
  channel_id: string;
  topic_id: string;
  topic_slug: string;
  linked_topics: BriefingLinkedTopic[];
  attached_sessions?: AttachedSessionSummary[];
  group_key: string;
  group_label: string;
  urgency: string;
  ignore_item_target: string;
  ignore_stream_target?: string;
  ignore_source_target: string;
  hold_until: string;
  expires_at: string;
  expiry_condition: string;
  trusted?: boolean;
  worker_status?: string;
  worker_step?: string;
  worker_run_id?: string;
  actions_taken?: BriefingActionTaken[];
  suggested_actions?: BriefingSuggestedAction[];
}

export interface BriefingGroup {
  key: string;
  label: string;
  items: BriefingItem[];
  openCount: number;
  actionCount: number;
  maxPriority: number;
}

export interface PartitionedBriefing {
  mode: 'flat' | 'grouped';
  flatItems: BriefingItem[];
  actionItems: BriefingItem[];
  groups: BriefingGroup[];
  lowPriorityItems: BriefingItem[];
}

export function isBriefingItemActed(item: BriefingItem) {
  return Boolean(item.topic_id) || item.status.toLowerCase() !== 'open';
}

function finiteOrZero(raw: JsonValue | undefined) {
  const num = Number(raw ?? 0);

  return Number.isFinite(num) ? num : 0;
}

function nonEmptyArray<T>(arr: T[] | undefined) {
  return Array.isArray(arr) && arr.length > 0 ? arr : undefined;
}

function decodeLinkedTopics(raw: JsonValue | undefined) {
  if (!Array.isArray(raw)) {
    return [];
  }

  return raw.filter(isJsonObject).map((t) => ({
    topic_id: getStringProp(t, 'topic_id'),
    channel_id: getStringProp(t, 'channel_id'),
    slug: getStringProp(t, 'slug'),
    title: getStringProp(t, 'title'),
    status: getStringProp(t, 'status'),
    needs_user: Boolean(t.needs_user),
  }));
}

interface NormalizeBriefingInput extends Partial<BriefingItem> {
  digest_id: string;
  headline?: string;
  state?: string;
}

function buildBriefingStatus(src: NormalizeBriefingInput, override?: Partial<BriefingItem>) {
  return {
    status: override?.status ?? (src.status || 'open'),
    channel_id: override?.channel_id ?? (src.channel_id || 'general'),
    topic_id: override?.topic_id ?? src.topic_id ?? '',
    topic_slug: override?.topic_slug ?? src.topic_slug ?? '',
    linked_topics: src.linked_topics ?? [],
    attached_sessions: src.attached_sessions,
    hold_until: override?.hold_until ?? src.hold_until ?? '',
    expires_at: src.expires_at ?? '',
    expiry_condition: src.expiry_condition ?? '',
    trusted: src.trusted,
    worker_status: src.worker_status ?? '',
    worker_step: src.worker_step ?? '',
    worker_run_id: src.worker_run_id ?? '',
    actions_taken: nonEmptyArray(src.actions_taken),
    suggested_actions: nonEmptyArray(src.suggested_actions),
  };
}

function buildBriefingWatch(src: NormalizeBriefingInput) {
  return {
    briefing_state: src.briefing_state || src.state || '',
    priority_score: src.priority_score ?? 0,
    priority_reason: src.priority_reason ?? '',
    live_status: src.live_status ?? '',
    watch_condition: src.watch_condition ?? '',
    watch_max_checks: src.watch_max_checks ?? 0,
    next_check_at: src.next_check_at ?? '',
    check_count: src.check_count ?? 0,
  };
}

function buildBriefingContent(src: NormalizeBriefingInput, title: string, subject: string) {
  return {
    archetype: src.archetype || undefined,
    rolling_key: src.rolling_key || undefined,
    subject,
    title,
    brief_line: src.brief_line || title,
    summary: src.summary ?? '',
    suggested_action: src.suggested_action ?? '',
    facts: nonEmptyArray(src.facts),
    open_loops: nonEmptyArray(src.open_loops),
    event_count: src.event_count ?? 0,
    digest_count: src.digest_count ?? 0,
    tracks: nonEmptyArray(src.tracks),
    suggested_links: nonEmptyArray(src.suggested_links),
    entity_keys: nonEmptyArray(src.entity_keys),
    trace_key: src.trace_key ?? '',
    external_links: src.external_links,
    ignore_item_target: src.ignore_item_target ?? '',
    ignore_stream_target: src.ignore_stream_target ?? '',
    ignore_source_target: src.ignore_source_target ?? '',
  };
}

function buildBriefingItem(
  src: NormalizeBriefingInput,
  defaults: {
    category: string;
    severity: string;
    groupKey: string;
    groupLabel: string;
    urgency: string;
  },
  override?: Partial<BriefingItem>
) {
  const title = src.headline || src.title || src.digest_id;
  const subject = src.subject ?? '';

  const norm = normalizeGroupFields({
    category: src.category || defaults.category,
    title,
    subject,
    groupKey: src.group_key || defaults.groupKey,
    groupLabel: src.group_label || defaults.groupLabel,
  });

  return {
    digest_id: src.digest_id,
    category: norm.category,
    severity: src.severity || defaults.severity,
    group_key: norm.groupKey || defaults.groupKey,
    group_label: norm.groupLabel || defaults.groupLabel,
    urgency: src.urgency || defaults.urgency,
    ...buildBriefingContent(src, title, subject),
    ...buildBriefingWatch(src),
    ...buildBriefingStatus(src, override),
  } satisfies BriefingItem;
}

export function decodeBriefingItem(
  raw: JsonObject,
  overrides: Record<string, Partial<BriefingItem> | undefined>
) {
  const digestId = getStringProp(raw, 'digest_id') || getStringProp(raw, 'id');

  if (!digestId) {
    return null;
  }

  return buildBriefingItem(
    {
      digest_id: digestId,
      category: getStringProp(raw, 'category'),
      archetype: getStringProp(raw, 'archetype'),
      rolling_key: getStringProp(raw, 'rolling_key'),
      severity: getStringProp(raw, 'severity'),
      subject: getStringProp(raw, 'subject'),
      headline: getStringProp(raw, 'headline'),
      title: getStringProp(raw, 'title'),
      brief_line: getStringProp(raw, 'brief_line'),
      summary: getStringProp(raw, 'summary'),
      suggested_action: getStringProp(raw, 'suggested_action'),
      facts: decodeStringArray(raw.facts),
      open_loops: decodeOpenLoops(raw.open_loops),
      event_count: finiteOrZero(raw.event_count),
      digest_count: finiteOrZero(raw.digest_count),
      ...decodeBriefingTrackExtras(raw),
      trace_key: getStringProp(raw, 'trace_key'),
      external_links: readExternalLinksProp(raw, 'external_links'),
      briefing_state: getStringProp(raw, 'briefing_state'),
      state: getStringProp(raw, 'state'),
      priority_score: finiteOrZero(raw.priority_score),
      priority_reason: getStringProp(raw, 'priority_reason'),
      live_status: getStringProp(raw, 'live_status'),
      watch_condition: getStringProp(raw, 'watch_condition'),
      watch_max_checks: finiteOrZero(raw.watch_max_checks),
      next_check_at: getStringProp(raw, 'next_check_at'),
      check_count: finiteOrZero(raw.check_count),
      status: getStringProp(raw, 'status'),
      channel_id: getStringProp(raw, 'channel_id'),
      topic_id: getStringProp(raw, 'topic_id'),
      topic_slug: getStringProp(raw, 'topic_slug'),
      linked_topics: decodeLinkedTopics(raw.linked_topics),
      attached_sessions: decodeAttachedSessions(raw.attached_sessions),
      group_key: getStringProp(raw, 'group_key'),
      group_label: getStringProp(raw, 'group_label'),
      urgency: getStringProp(raw, 'urgency'),
      ignore_item_target: getStringProp(raw, 'ignore_item_target'),
      ignore_stream_target: getStringProp(raw, 'ignore_stream_target'),
      ignore_source_target: getStringProp(raw, 'ignore_source_target'),
      hold_until: getStringProp(raw, 'hold_until'),
      expires_at: getStringProp(raw, 'expires_at'),
      expiry_condition: getStringProp(raw, 'expiry_condition'),
    },
    { category: 'digest', severity: '', groupKey: '', groupLabel: '', urgency: '' },
    overrides[digestId]
  );
}

export function liveItemToBriefingItem(item: LiveBriefingItem) {
  return buildBriefingItem(
    {
      ...item,
      digest_id: item.id ?? item.digest_id,
      attached_sessions: item.attached_sessions ?? [],
      hold_until: '',
    },
    {
      category: 'other',
      severity: 'info',
      groupKey: item.category || 'other',
      groupLabel: item.category || 'Updates',
      urgency: 'fyi',
    }
  );
}

function isPinnedUrgent(item: BriefingItem) {
  const sev = item.severity.trim().toLowerCase();

  return sev === 'critical' || sev === 'error';
}

function isActionOrNeedsInput(item: BriefingItem) {
  const urg = item.urgency.trim().toLowerCase();
  const sev = item.severity.trim().toLowerCase();
  const bst = item.briefing_state.trim().toLowerCase();

  return (
    urg === 'action' ||
    sev === 'critical' ||
    sev === 'error' ||
    sev === 'warn' ||
    sev === 'warning' ||
    sev === 'high' ||
    bst === 'needs_input'
  );
}

function fallbackGroupKey(item: BriefingItem) {
  return (item.group_key || item.category || 'general').trim().toLowerCase() || 'general';
}

function fallbackGroupLabel(item: BriefingItem) {
  return (item.group_label || item.category || 'General').trim() || 'General';
}

function mergeableGroupBucketKey(item: BriefingItem) {
  const rawKey = fallbackGroupKey(item);
  const labelLower = fallbackGroupLabel(item).toLowerCase();

  const specificLabel =
    labelLower !== 'general' &&
    labelLower !== 'other' &&
    labelLower !== 'updates' &&
    labelLower !== 'slack';

  if (specificLabel && (rawKey.startsWith('conv:') || rawKey === 'slack' || rawKey === 'other')) {
    return `label:${labelLower}`;
  }

  return `key:${rawKey}`;
}

function isLowPriorityItem(item: BriefingItem) {
  const urg = item.urgency.trim().toLowerCase();

  if (urg === 'low') {
    return true;
  }

  return !isActionOrNeedsInput(item) && item.priority_score > 0 && item.priority_score < 30;
}

function splitLowPriority(items: BriefingItem[]) {
  const lowPriorityItems: BriefingItem[] = [];
  const mainItems: BriefingItem[] = [];

  for (const item of items) {
    if (isLowPriorityItem(item)) {
      lowPriorityItems.push(item);
    } else {
      mainItems.push(item);
    }
  }

  lowPriorityItems.sort(compareBriefingPriority);

  return { lowPriorityItems, mainItems };
}

function hasMultiItemBucket(items: BriefingItem[]) {
  const counts = new Map<string, number>();

  for (const item of items) {
    const bucket = mergeableGroupBucketKey(item);
    const next = (counts.get(bucket) || 0) + 1;

    if (next >= 2) {
      return true;
    }

    counts.set(bucket, next);
  }

  return false;
}

export function partitionBriefingItems(items: BriefingItem[]) {
  const { lowPriorityItems, mainItems } = splitLowPriority(items);

  if (mainItems.length <= 2 && !hasMultiItemBucket(mainItems)) {
    return {
      mode: 'flat',
      flatItems: mainItems,
      actionItems: [],
      groups: [],
      lowPriorityItems,
    } satisfies PartitionedBriefing;
  }

  const actionItems: BriefingItem[] = [];
  const groupMap = new Map<string, BriefingGroup>();

  for (const item of mainItems) {
    if (isPinnedUrgent(item)) {
      actionItems.push(item);
      continue;
    }

    const bucket = mergeableGroupBucketKey(item);
    const clearKey = fallbackGroupKey(item);
    let group = groupMap.get(bucket);

    if (!group) {
      group = {
        key: clearKey,
        label: fallbackGroupLabel(item),
        items: [],
        openCount: 0,
        actionCount: 0,
        maxPriority: 0,
      };
      groupMap.set(bucket, group);
    }

    group.items.push(item);

    if (!isBriefingItemActed(item)) {
      group.openCount += 1;
    }

    if (isActionOrNeedsInput(item)) {
      group.actionCount += 1;
    }
  }

  actionItems.sort(compareBriefingPriority);

  const groups = [...groupMap.values()].map((group) => {
    const sortedItems = [...group.items].sort(compareBriefingPriority);

    return {
      ...group,
      items: sortedItems,
      maxPriority: maxGroupPriority(sortedItems),
    };
  });

  groups.sort((a, b) => {
    if (b.actionCount !== a.actionCount) {
      return b.actionCount - a.actionCount;
    }

    if (b.maxPriority !== a.maxPriority) {
      return b.maxPriority - a.maxPriority;
    }

    if (b.openCount !== a.openCount) {
      return b.openCount - a.openCount;
    }

    if (b.items.length !== a.items.length) {
      return b.items.length - a.items.length;
    }

    return a.label.localeCompare(b.label);
  });

  return {
    mode: 'grouped',
    flatItems: [...mainItems].sort(compareBriefingPriority),
    actionItems,
    groups,
    lowPriorityItems,
  } satisfies PartitionedBriefing;
}
