import { getStringProp, type JsonObject } from '../decode';
import type { LiveBriefingCounts, LiveBriefingItem } from '../triageTypes';
import type { BadgeVariant } from '../types';

export interface BriefingItem {
  digest_id: string;
  category: string;
  severity: string;
  subject: string;
  title: string;
  brief_line: string;
  summary: string;
  suggested_action: string;
  briefing_state: string;
  next_check_at: string;
  check_count: number;
  status: string;
  channel_id: string;
  topic_id: string;
  topic_slug: string;
  group_key: string;
  group_label: string;
  urgency: string;
  ignore_item_target: string;
  ignore_source_target: string;
  hold_until: string;
}

export interface BriefingGroup {
  key: string;
  label: string;
  items: BriefingItem[];
  openCount: number;
  actionCount: number;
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

  if (isInboxReviewItem(titleLower, category.toLowerCase(), groupKey.toLowerCase())) {
    category = 'inbox_review';
    groupKey = isGenericGroupValue(groupKey) ? 'inbox_review' : groupKey;
    groupLabel = isGenericGroupValue(groupLabel) ? 'Inbox Review' : groupLabel;

    return { category, groupKey, groupLabel };
  }

  if (isSlackItem(raw.title, subjectLower, groupKey.toLowerCase())) {
    category = 'slack';
    groupKey = isGenericGroupValue(groupKey) ? 'slack' : groupKey;
    groupLabel = isGenericGroupValue(groupLabel) ? 'Slack' : groupLabel;
  }

  return { category, groupKey, groupLabel };
}

export function briefLineForItem(item: Pick<BriefingItem, 'brief_line' | 'title'>) {
  return (item.brief_line || item.title).trim() || item.title;
}

export function decodeBriefingItem(
  raw: JsonObject,
  overrides: Record<string, Partial<BriefingItem> | undefined>
) {
  const digestId = getStringProp(raw, 'digest_id');

  if (!digestId) {
    return null;
  }

  const override = overrides[digestId];
  const rawTitle = getStringProp(raw, 'title') || digestId;
  const rawSubject = getStringProp(raw, 'subject');

  const norm = normalizeGroupFields({
    category: getStringProp(raw, 'category') || 'digest',
    title: rawTitle,
    subject: rawSubject,
    groupKey: getStringProp(raw, 'group_key'),
    groupLabel: getStringProp(raw, 'group_label'),
  });

  const checkRaw = Number(raw.check_count ?? 0);

  return {
    digest_id: digestId,
    category: norm.category,
    severity: getStringProp(raw, 'severity'),
    subject: rawSubject,
    title: rawTitle,
    brief_line: getStringProp(raw, 'brief_line'),
    summary: getStringProp(raw, 'summary'),
    suggested_action: getStringProp(raw, 'suggested_action'),
    briefing_state: getStringProp(raw, 'briefing_state'),
    next_check_at: getStringProp(raw, 'next_check_at'),
    check_count: Number.isFinite(checkRaw) ? checkRaw : 0,
    status: override?.status ?? (getStringProp(raw, 'status') || 'open'),
    channel_id: override?.channel_id ?? (getStringProp(raw, 'channel_id') || 'general'),
    topic_id: override?.topic_id ?? getStringProp(raw, 'topic_id'),
    topic_slug: override?.topic_slug ?? getStringProp(raw, 'topic_slug'),
    group_key: norm.groupKey,
    group_label: norm.groupLabel,
    urgency: getStringProp(raw, 'urgency'),
    ignore_item_target: getStringProp(raw, 'ignore_item_target'),
    ignore_source_target: getStringProp(raw, 'ignore_source_target'),
    hold_until: override?.hold_until ?? getStringProp(raw, 'hold_until'),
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

export function partitionBriefingItems(items: BriefingItem[]) {
  const counts = new Map<string, number>();

  for (const item of items) {
    const key = fallbackGroupKey(item);
    counts.set(key, (counts.get(key) || 0) + 1);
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

    const key = fallbackGroupKey(item);
    let group = groupMap.get(key);

    if (!group) {
      group = {
        key,
        label: fallbackGroupLabel(item),
        items: [],
        openCount: 0,
        actionCount: 0,
      };
      groupMap.set(key, group);
    }

    group.items.push(item);

    if (!isBriefingItemActed(item)) {
      group.openCount += 1;
    }

    if (isActionOrNeedsInput(item)) {
      group.actionCount += 1;
    }
  }

  const groups = [...groupMap.values()].sort((a, b) => {
    if (b.actionCount !== a.actionCount) {
      return b.actionCount - a.actionCount;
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
    flatItems: items,
    actionItems,
    groups,
  } satisfies PartitionedBriefing;
}

function textOrEmpty(val: string | undefined) {
  return val ?? '';
}

export function liveItemToBriefingItem(item: LiveBriefingItem) {
  const norm = normalizeGroupFields({
    category: item.category || 'other',
    title: item.title || item.digest_id,
    subject: textOrEmpty(item.subject),
    groupKey: item.group_key || item.category || 'other',
    groupLabel: item.group_label || item.category || 'Updates',
  });

  return {
    digest_id: item.digest_id,
    category: norm.category,
    severity: item.severity || 'info',
    subject: textOrEmpty(item.subject),
    title: item.title || item.digest_id,
    brief_line: textOrEmpty(item.brief_line),
    summary: textOrEmpty(item.summary),
    suggested_action: textOrEmpty(item.suggested_action),
    briefing_state: textOrEmpty(item.briefing_state),
    next_check_at: textOrEmpty(item.next_check_at),
    check_count: item.check_count ?? 0,
    status: 'open',
    channel_id: item.channel_id || 'general',
    topic_id: '',
    topic_slug: '',
    group_key: norm.groupKey || 'other',
    group_label: norm.groupLabel || 'Updates',
    urgency: item.urgency || 'fyi',
    ignore_item_target: textOrEmpty(item.ignore_item_target),
    ignore_source_target: textOrEmpty(item.ignore_source_target),
    hold_until: '',
  } satisfies BriefingItem;
}

export function computeLiveBriefingCounts(
  items: LiveBriefingItem[],
  prevCounts?: Partial<LiveBriefingCounts>
) {
  let action = 0;
  let fyi = 0;

  for (const it of items) {
    const urg = (it.urgency || '').trim().toLowerCase();
    const sev = (it.severity || '').trim().toLowerCase();

    if (urg === 'action' || sev === 'critical' || sev === 'error' || sev === 'warn') {
      action += 1;
    } else {
      fyi += 1;
    }
  }

  return {
    deferred: prevCounts?.deferred || 0,
    total: items.length,
    action,
    fyi,
  } satisfies LiveBriefingCounts;
}

export function briefingSeverityVariant(sev: string) {
  const clean = sev.trim().toLowerCase();

  if (clean === 'critical' || clean === 'error' || clean === 'high') {
    return 'danger' satisfies BadgeVariant;
  }

  if (clean === 'warn' || clean === 'warning' || clean === 'medium') {
    return 'warn' satisfies BadgeVariant;
  }

  return 'neutral' satisfies BadgeVariant;
}

export function formatBriefingExpiryHint(iso: string | undefined, now: number) {
  if (!iso) {
    return '';
  }

  const ms = Date.parse(iso);

  if (!Number.isFinite(ms)) {
    return '';
  }

  const mins = Math.max(0, Math.ceil((ms - now) / 60_000));

  if (mins <= 1) {
    return 'exp <1m';
  }

  if (mins < 60) {
    return `exp ${mins}m`;
  }

  return `exp ${Math.ceil(mins / 60)}h`;
}

export function formatBriefingNextCheckHint(iso: string | undefined, now: number) {
  if (!iso) {
    return '';
  }

  const ms = Date.parse(iso);

  if (!Number.isFinite(ms)) {
    return '';
  }

  const mins = Math.max(0, Math.ceil((ms - now) / 60_000));

  if (mins <= 1) {
    return 'check due';
  }

  if (mins < 60) {
    return `recheck ${mins}m`;
  }

  return `recheck ${Math.ceil(mins / 60)}h`;
}

export function formatBriefingSummaryText(counts: LiveBriefingCounts) {
  if (counts.total === 0) {
    return counts.deferred > 0 ? `All clear · ${counts.deferred} deferred` : 'All clear';
  }

  const parts: string[] = [];

  if (counts.action > 0) {
    parts.push(`${counts.action} action`);
  }

  if (counts.fyi > 0) {
    parts.push(`${counts.fyi} FYI`);
  }

  if (counts.deferred > 0) {
    parts.push(`${counts.deferred} deferred`);
  }

  return `Live · ${parts.join(' · ')}`;
}
