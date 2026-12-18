import { getStringProp, isJsonObject, type JsonObject, type JsonValue } from '../decode';
import { type ExternalLink, readExternalLinksProp } from '../externalLinks';
import type {
  AttachedSessionSummary,
  BriefingLinkedTopic,
  BriefingLinkSuggestion,
  BriefingTrack,
  LiveBriefingItem,
  PacketOpenLoop,
} from '../triageTypes';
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

export interface BriefingItem {
  digest_id: string;
  category: string;
  severity: string;
  subject: string;
  title: string;
  brief_line: string;
  summary: string;
  suggested_action: string;
  facts?: string[];
  open_loops?: PacketOpenLoop[];
  digest_count?: number;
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
}

export function isBriefingItemActed(item: BriefingItem) {
  const st = item.status.toLowerCase();

  return Boolean(item.topic_id) || st !== 'open';
}

function isGenericGroupValue(val: string) {
  const lower = val.toLowerCase();

  return !val || lower === 'other' || lower === 'general';
}

function isInboxReviewItem(titleLower: string, categoryLower: string, groupKeyLower: string) {
  return (
    titleLower.startsWith('inbox item needs review') ||
    categoryLower === 'inbox_review' ||
    groupKeyLower === 'inbox_review'
  );
}

function isSlackItem(title: string, subjectLower: string, groupKeyLower: string) {
  return (
    subjectLower.startsWith('slack:') ||
    groupKeyLower.startsWith('conv:slack') ||
    /^slack\s+(mention|dm|message|reaction)\b/i.test(title)
  );
}

function extractSlackChannelFromTitle(title: string) {
  const clean = title.trim();
  const hashIdx = clean.toLowerCase().indexOf(' in #');

  if (hashIdx >= 0) {
    const rest = clean.slice(hashIdx + 5).split(/[\s(),:]+/, 1)[0] || '';
    const token = rest.replace(/^#+|[.,:]+$/g, '').trim();

    if (token) {
      return { key: `conv:slack:name:${token.toLowerCase()}`, label: `Slack · #${token}` };
    }
  }

  return null;
}

function canonicalConvGroupKey(rawKey: string) {
  const low = rawKey.trim().toLowerCase();

  if (!low.startsWith('conv:')) {
    return '';
  }

  const parts = low.split(':');

  return parts.length >= 4 ? parts.slice(0, 4).join(':') : low;
}

function canonicalSlackGroupFromSubject(subjectLower: string) {
  if (!subjectLower.startsWith('slack:')) {
    return '';
  }

  const parts = subjectLower.split(':');

  if (parts.length < 3 || !parts[2]) {
    return '';
  }

  return `conv:slack:${parts[1] || 'default'}:${parts[2]}`;
}

function normalizeSlackGroupFields(
  title: string,
  subjectLower: string,
  rawGroupKey: string,
  rawGroupLabel: string
) {
  const convCanon = canonicalConvGroupKey(rawGroupKey);
  const subjCanon = canonicalSlackGroupFromSubject(subjectLower);
  const titleChannel = extractSlackChannelFromTitle(title);

  let groupKey = rawGroupKey;

  if (convCanon) {
    groupKey = convCanon;
  } else if (subjCanon) {
    groupKey = subjCanon;
  } else if (titleChannel) {
    groupKey = titleChannel.key;
  } else if (isGenericGroupValue(rawGroupKey)) {
    groupKey = 'slack';
  }

  let groupLabel = rawGroupLabel;

  if (
    titleChannel &&
    (isGenericGroupValue(rawGroupLabel) || rawGroupLabel.toLowerCase() === 'slack')
  ) {
    groupLabel = titleChannel.label;
  } else if (isGenericGroupValue(rawGroupLabel)) {
    groupLabel = 'Slack';
  }

  return { groupKey, groupLabel };
}

function normalizeGroupFields(raw: {
  category: string;
  title: string;
  subject: string;
  groupKey: string;
  groupLabel: string;
}) {
  const titleLower = raw.title.trim().toLowerCase();
  const subjectLower = raw.subject.trim().toLowerCase();
  let category = raw.category.trim() || 'other';
  let groupKey = raw.groupKey.trim();
  let groupLabel = raw.groupLabel.trim();

  if (groupKey === 'triage-review') {
    return { category, groupKey, groupLabel: 'Needs review' };
  }

  if (isInboxReviewItem(titleLower, category.toLowerCase(), groupKey.toLowerCase())) {
    return {
      category: 'inbox_review',
      groupKey: 'inbox_review',
      groupLabel: 'Inbox Review',
    };
  }

  if (isSlackItem(raw.title, subjectLower, groupKey.toLowerCase())) {
    category = 'slack';
    const slackFields = normalizeSlackGroupFields(raw.title, subjectLower, groupKey, groupLabel);
    groupKey = slackFields.groupKey;
    groupLabel = slackFields.groupLabel;
  }

  return { category, groupKey, groupLabel };
}

function isGenericSlackTitle(text: string) {
  return /^(Slack (message|mention|DM) in |Unmapped Slack reaction )/i.test(text.trim());
}

function cleanFirstSentence(text: string) {
  const normalized = text.replace(/\s+/g, ' ').trim();

  if (!normalized) {
    return '';
  }

  const match = normalized.match(/^(.{12,120}?[.!?])(?:\s|$)/);

  return match ? match[1].trim() : normalized.slice(0, 120);
}

export function briefLineForItem(
  item: Pick<BriefingItem, 'brief_line' | 'title' | 'summary' | 'group_label'>
) {
  const rawBrief = item.brief_line.trim();
  const title = item.title.trim();
  const summary = item.summary.replace(/\s+/g, ' ').trim();
  const isInboxTitle = /^inbox item needs review:/i.test(title);
  const effectiveRaw = rawBrief || title;

  if (rawBrief && !isGenericSlackTitle(rawBrief) && !/^inbox item needs review:/i.test(rawBrief)) {
    return rawBrief;
  }

  if (isInboxTitle) {
    const fileName = title.replace(/^inbox item needs review:\s*/i, '').trim();
    const hint = summary.replace(/^Reason:\s*/i, '').trim();

    return hint ? `${fileName} — ${hint}` : fileName;
  }

  if (isGenericSlackTitle(effectiveRaw) && summary) {
    return cleanFirstSentence(summary);
  }

  if (item.group_label.toLowerCase().startsWith('slack') && /^slack:\s*/i.test(effectiveRaw)) {
    const stripped = effectiveRaw.replace(/^slack:\s*/i, '').trim();

    if (stripped) {
      return stripped;
    }
  }

  return effectiveRaw || cleanFirstSentence(summary) || title;
}

function finiteOrZero(raw: JsonValue | undefined) {
  const num = Number(raw ?? 0);

  return Number.isFinite(num) ? num : 0;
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

export function decodeBriefingItem(
  raw: JsonObject,
  overrides: Record<string, Partial<BriefingItem> | undefined>
) {
  const digestId = getStringProp(raw, 'digest_id') || getStringProp(raw, 'id');

  if (!digestId) {
    return null;
  }

  const override = overrides[digestId];
  const rawTitle = getStringProp(raw, 'headline') || getStringProp(raw, 'title') || digestId;
  const rawSubject = getStringProp(raw, 'subject');

  const norm = normalizeGroupFields({
    category: getStringProp(raw, 'category') || 'digest',
    title: rawTitle,
    subject: rawSubject,
    groupKey: getStringProp(raw, 'group_key'),
    groupLabel: getStringProp(raw, 'group_label'),
  });

  const facts = decodeStringArray(raw.facts);
  const openLoops = decodeOpenLoops(raw.open_loops);

  return {
    digest_id: digestId,
    category: norm.category,
    severity: getStringProp(raw, 'severity'),
    subject: rawSubject,
    title: rawTitle,
    brief_line: getStringProp(raw, 'brief_line') || rawTitle,
    summary: getStringProp(raw, 'summary'),
    suggested_action: getStringProp(raw, 'suggested_action'),
    facts: facts.length > 0 ? facts : undefined,
    open_loops: openLoops.length > 0 ? openLoops : undefined,
    digest_count: finiteOrZero(raw.digest_count),
    ...decodeBriefingTrackExtras(raw),
    trace_key: getStringProp(raw, 'trace_key'),
    external_links: readExternalLinksProp(raw, 'external_links'),
    briefing_state: getStringProp(raw, 'briefing_state') || getStringProp(raw, 'state'),
    priority_score: finiteOrZero(raw.priority_score),
    priority_reason: getStringProp(raw, 'priority_reason'),
    live_status: getStringProp(raw, 'live_status'),
    watch_condition: getStringProp(raw, 'watch_condition'),
    watch_max_checks: finiteOrZero(raw.watch_max_checks),
    next_check_at: getStringProp(raw, 'next_check_at'),
    check_count: finiteOrZero(raw.check_count),
    status: override?.status ?? (getStringProp(raw, 'status') || 'open'),
    channel_id: override?.channel_id ?? (getStringProp(raw, 'channel_id') || 'general'),
    topic_id: override?.topic_id ?? getStringProp(raw, 'topic_id'),
    topic_slug: override?.topic_slug ?? getStringProp(raw, 'topic_slug'),
    linked_topics: decodeLinkedTopics(raw.linked_topics),
    attached_sessions: decodeAttachedSessions(raw.attached_sessions),
    group_key: norm.groupKey,
    group_label: norm.groupLabel,
    urgency: getStringProp(raw, 'urgency'),
    ignore_item_target: getStringProp(raw, 'ignore_item_target'),
    ignore_stream_target: getStringProp(raw, 'ignore_stream_target'),
    ignore_source_target: getStringProp(raw, 'ignore_source_target'),
    hold_until: override?.hold_until ?? getStringProp(raw, 'hold_until'),
    expires_at: getStringProp(raw, 'expires_at'),
    expiry_condition: getStringProp(raw, 'expiry_condition'),
  } satisfies BriefingItem;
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

export function partitionBriefingItems(items: BriefingItem[]) {
  const counts = new Map<string, number>();

  for (const item of items) {
    const bucket = mergeableGroupBucketKey(item);
    counts.set(bucket, (counts.get(bucket) || 0) + 1);
  }

  const hasMultiItemGroup = [...counts.values()].some((count) => count >= 2);

  if (items.length <= 2 && !hasMultiItemGroup) {
    return {
      mode: 'flat',
      flatItems: items,
      actionItems: [],
      groups: [],
    };
  }

  const actionItems: BriefingItem[] = [];
  const groupMap = new Map<string, BriefingGroup>();

  for (const item of items) {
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
    flatItems: [...items].sort(compareBriefingPriority),
    actionItems,
    groups,
  } satisfies PartitionedBriefing;
}

function textOrEmpty(val: string | undefined) {
  return val ?? '';
}

function resolveLiveOptionalArrays(item: LiveBriefingItem) {
  return {
    facts: Array.isArray(item.facts) && item.facts.length > 0 ? item.facts : undefined,
    open_loops:
      Array.isArray(item.open_loops) && item.open_loops.length > 0 ? item.open_loops : undefined,
    digest_count: item.digest_count ?? 0,
    tracks: Array.isArray(item.tracks) && item.tracks.length > 0 ? item.tracks : undefined,
    suggested_links:
      Array.isArray(item.suggested_links) && item.suggested_links.length > 0
        ? item.suggested_links
        : undefined,
    entity_keys:
      Array.isArray(item.entity_keys) && item.entity_keys.length > 0 ? item.entity_keys : undefined,
    trace_key: textOrEmpty(item.trace_key),
    briefing_state: textOrEmpty(item.briefing_state ?? item.state),
    linked_topics: item.linked_topics ?? [],
    attached_sessions: item.attached_sessions ?? [],
  };
}

function resolveLiveItemTitle(item: LiveBriefingItem) {
  const resolvedId = item.id ?? item.digest_id;
  const resolvedTitle = item.headline ?? item.title;

  return resolvedTitle || resolvedId;
}

function normalizeLiveItemGroup(item: LiveBriefingItem, resolvedTitle: string) {
  return normalizeGroupFields({
    category: item.category || 'other',
    title: resolvedTitle,
    subject: textOrEmpty(item.subject),
    groupKey: item.group_key || item.category || 'other',
    groupLabel: item.group_label || item.category || 'Updates',
  });
}

export function liveItemToBriefingItem(item: LiveBriefingItem) {
  const resolvedId = item.id ?? item.digest_id;
  const resolvedTitle = resolveLiveItemTitle(item);
  const norm = normalizeLiveItemGroup(item, resolvedTitle);

  return {
    digest_id: resolvedId,
    category: norm.category,
    severity: item.severity || 'info',
    subject: textOrEmpty(item.subject),
    title: resolvedTitle,
    brief_line: textOrEmpty(item.brief_line) || resolvedTitle,
    summary: textOrEmpty(item.summary),
    suggested_action: textOrEmpty(item.suggested_action),
    external_links: item.external_links,
    priority_score: item.priority_score ?? 0,
    priority_reason: textOrEmpty(item.priority_reason),
    live_status: textOrEmpty(item.live_status),
    watch_condition: textOrEmpty(item.watch_condition),
    watch_max_checks: item.watch_max_checks ?? 0,
    next_check_at: textOrEmpty(item.next_check_at),
    check_count: item.check_count ?? 0,
    status: item.status || 'open',
    channel_id: item.channel_id || 'general',
    topic_id: textOrEmpty(item.topic_id),
    topic_slug: textOrEmpty(item.topic_slug),
    group_key: norm.groupKey || 'other',
    group_label: norm.groupLabel || 'Updates',
    urgency: item.urgency || 'fyi',
    ignore_item_target: textOrEmpty(item.ignore_item_target),
    ignore_stream_target: textOrEmpty(item.ignore_stream_target),
    ignore_source_target: textOrEmpty(item.ignore_source_target),
    hold_until: '',
    expires_at: textOrEmpty(item.expires_at),
    expiry_condition: textOrEmpty(item.expiry_condition),
    ...resolveLiveOptionalArrays(item),
  } satisfies BriefingItem;
}
