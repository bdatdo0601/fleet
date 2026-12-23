import { getStringProp, type JsonObject } from '../decode';
import { type ExternalLink, readExternalLinksProp } from '../externalLinks';
import type {
  AttachedSessionSummary,
  BriefingActionTaken,
  BriefingBlock,
  BriefingDimension,
  BriefingLinkedTopic,
  BriefingLinkSuggestion,
  BriefingSuggestedAction,
  BriefingTrack,
  BriefingWorkstream,
  LiveBriefingItem,
  PacketOpenLoop,
} from '../triageTypes';
import {
  attentionBucketMeta,
  bucketForTimeDimension,
  decodeCardBlocks,
  decodeUISurface,
  isNeedsYou,
  resolveAttentionKind,
  workstreamOrderMap,
} from './briefingDimensions';
import { buildBriefingItem, decodeLinkedTopics, finiteOrZero } from './briefingItemBuilder';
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
  card_kind?: string;
  attention_kind?: string;
  workstream_key?: string;
  workstream_label?: string;
  goal_title?: string;
  due_at?: string;
  card_blocks?: BriefingBlock[];
  ui_surface?: JsonObject | null;
  ui_surface_rev?: string;
  pinned_fields?: string[];
  acknowledged_at?: string;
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
  clearScope: 'workstream' | 'group';
  items: BriefingItem[];
  openCount: number;
  actionCount: number;
  needsYouCount: number;
  maxPriority: number;
  order?: number;
  pinned?: boolean;
  workstream?: BriefingWorkstream;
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
      card_kind: getStringProp(raw, 'card_kind'),
      attention_kind: getStringProp(raw, 'attention_kind'),
      workstream_key: getStringProp(raw, 'workstream_key'),
      workstream_label: getStringProp(raw, 'workstream_label'),
      goal_title: getStringProp(raw, 'goal_title'),
      due_at: getStringProp(raw, 'due_at'),
      card_blocks: decodeCardBlocks(raw.card_blocks),
      ui_surface: decodeUISurface(raw.ui_surface),
      ui_surface_rev: getStringProp(raw, 'ui_surface_rev'),
      pinned_fields: decodeStringArray(raw.pinned_fields),
      acknowledged_at: getStringProp(raw, 'acknowledged_at'),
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
  return resolveAttentionKind(item) === 'low';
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

function groupSpecForDimension(
  item: BriefingItem,
  dimension: BriefingDimension,
  wsMap: Map<string, BriefingWorkstream>,
  nowMs: number
) {
  if (dimension === 'attention') {
    const meta = attentionBucketMeta(resolveAttentionKind(item));

    return {
      bucket: meta.key,
      clearKey: meta.key,
      label: meta.label,
      clearScope: 'group' as const,
      order: meta.order,
    };
  }

  if (dimension === 'time') {
    const meta = bucketForTimeDimension(item.due_at, nowMs);

    return {
      bucket: meta.key,
      clearKey: meta.key,
      label: meta.label,
      clearScope: 'group' as const,
      order: meta.order,
    };
  }

  if (dimension === 'workstream') {
    const key = (item.workstream_key || item.group_key || item.category || 'general')
      .trim()
      .toLowerCase();

    const ws = wsMap.get(key);

    return {
      bucket: `ws:${key}`,
      clearKey: key,
      label: ws?.label || item.workstream_label || fallbackGroupLabel(item),
      clearScope: 'workstream' as const,
      order: ws ? ws.position : 999,
      pinned: Boolean(ws?.pinned),
      workstream: ws,
    };
  }

  const bucket = mergeableGroupBucketKey(item);
  const clearKey = fallbackGroupKey(item);

  return {
    bucket,
    clearKey,
    label: fallbackGroupLabel(item),
    clearScope: 'group' as const,
    order: 999,
  };
}

function hasMultiItemBucket(items: BriefingItem[]) {
  const seen = new Set<string>();

  for (const item of items) {
    const key = mergeableGroupBucketKey(item);

    if (seen.has(key)) {
      return true;
    }

    seen.add(key);
  }

  return false;
}

function compareGroupsForDimension(
  a: BriefingGroup,
  b: BriefingGroup,
  dimension: BriefingDimension
) {
  if (dimension === 'attention' || dimension === 'time') {
    return (a.order ?? 99) - (b.order ?? 99);
  }

  if (Boolean(b.pinned) !== Boolean(a.pinned)) {
    return b.pinned ? 1 : -1;
  }

  if (b.needsYouCount !== a.needsYouCount) {
    return b.needsYouCount - a.needsYouCount;
  }

  if (dimension === 'workstream') {
    const orderDiff = (a.order ?? 999) - (b.order ?? 999);

    if (orderDiff !== 0) {
      return orderDiff;
    }
  }

  return b.maxPriority - a.maxPriority || a.label.localeCompare(b.label);
}

export function partitionBriefingItems(
  items: BriefingItem[],
  dimension: BriefingDimension = 'workstream',
  workstreams?: readonly BriefingWorkstream[],
  nowMs = Date.now()
) {
  const { lowPriorityItems, mainItems } = splitLowPriority(items);
  const wsMap = workstreamOrderMap(workstreams);

  if (dimension === 'source' && mainItems.length <= 2 && !hasMultiItemBucket(mainItems)) {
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
    if (dimension === 'source' && isPinnedUrgent(item)) {
      actionItems.push(item);
      continue;
    }

    const spec = groupSpecForDimension(item, dimension, wsMap, nowMs);
    let group = groupMap.get(spec.bucket);

    if (!group) {
      group = {
        key: spec.clearKey,
        label: spec.label,
        clearScope: spec.clearScope,
        items: [],
        openCount: 0,
        actionCount: 0,
        needsYouCount: 0,
        maxPriority: 0,
        order: spec.order,
        pinned: spec.pinned,
        workstream: spec.workstream,
      };
      groupMap.set(spec.bucket, group);
    }

    group.items.push(item);

    if (!isBriefingItemActed(item)) {
      group.openCount += 1;
    }

    if (isNeedsYou(item)) {
      group.actionCount += 1;
      group.needsYouCount += 1;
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

  groups.sort((a, b) => compareGroupsForDimension(a, b, dimension));

  return {
    mode: 'grouped',
    flatItems: [...mainItems].sort(compareBriefingPriority),
    actionItems,
    groups,
    lowPriorityItems,
  } satisfies PartitionedBriefing;
}
