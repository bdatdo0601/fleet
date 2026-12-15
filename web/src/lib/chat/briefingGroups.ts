import { getStringProp, type JsonObject } from '../decode';
import type { LiveBriefingCounts, LiveBriefingItem } from '../triageTypes';
import type { BadgeVariant } from '../types';

export interface BriefingItem {
  digest_id: string;
  category: string;
  severity: string;
  subject: string;
  title: string;
  summary: string;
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

export function decodeBriefingItem(
  raw: JsonObject,
  overrides: Record<string, Partial<BriefingItem> | undefined>
) {
  const digestId = getStringProp(raw, 'digest_id');

  if (!digestId) {
    return null;
  }

  const override = overrides[digestId];

  return {
    digest_id: digestId,
    category: getStringProp(raw, 'category') || 'digest',
    severity: getStringProp(raw, 'severity'),
    subject: getStringProp(raw, 'subject'),
    title: getStringProp(raw, 'title') || digestId,
    summary: getStringProp(raw, 'summary'),
    status: override?.status ?? (getStringProp(raw, 'status') || 'open'),
    channel_id: override?.channel_id ?? (getStringProp(raw, 'channel_id') || 'general'),
    topic_id: override?.topic_id ?? getStringProp(raw, 'topic_id'),
    topic_slug: override?.topic_slug ?? getStringProp(raw, 'topic_slug'),
    group_key: getStringProp(raw, 'group_key'),
    group_label: getStringProp(raw, 'group_label'),
    urgency: getStringProp(raw, 'urgency'),
    ignore_item_target: getStringProp(raw, 'ignore_item_target'),
    ignore_source_target: getStringProp(raw, 'ignore_source_target'),
    hold_until: override?.hold_until ?? getStringProp(raw, 'hold_until'),
  } satisfies BriefingItem;
}

function isActionUrgent(item: BriefingItem) {
  if (item.urgency.trim().toLowerCase() === 'action') {
    return true;
  }

  const sev = item.severity.trim().toLowerCase();

  return sev === 'critical' || sev === 'error' || sev === 'high';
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
    if (isActionUrgent(item)) {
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
      };
      groupMap.set(key, group);
    }

    group.items.push(item);

    if (!isBriefingItemActed(item)) {
      group.openCount += 1;
    }
  }

  const groups = [...groupMap.values()].sort((a, b) => {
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

export function liveItemToBriefingItem(item: LiveBriefingItem) {
  return {
    digest_id: item.digest_id,
    category: item.category || 'other',
    severity: item.severity || 'info',
    subject: item.subject || '',
    title: item.title || item.digest_id,
    summary: item.summary || '',
    status: 'open',
    channel_id: item.channel_id || 'general',
    topic_id: '',
    topic_slug: '',
    group_key: item.group_key || item.category || 'other',
    group_label: item.group_label || item.category || 'Updates',
    urgency: item.urgency || 'fyi',
    ignore_item_target: item.ignore_item_target || '',
    ignore_source_target: item.ignore_source_target || '',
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
