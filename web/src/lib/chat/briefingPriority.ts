import { getStringProp, isJsonArray, isJsonObject, isString, type JsonValue } from '../decode';
import type { LiveBriefingCounts, LiveBriefingItem, PacketOpenLoop } from '../triageTypes';
import type { BadgeVariant } from '../types';

export interface PriorityBadgeInfo {
  label: string;
  variant: BadgeVariant;
  title: string;
}

export function priorityBadgeForScore(score?: number, reason?: string) {
  const num = score ?? 0;

  if (!Number.isFinite(num) || num < 55) {
    return null;
  }

  const label = num >= 80 ? 'P1' : 'P2';
  const variant: BadgeVariant = num >= 80 ? 'danger' : 'warn';

  const title = reason
    ? `${label} (${Math.round(num)}): ${reason}`
    : `${label} (${Math.round(num)})`;

  return { label, variant, title } satisfies PriorityBadgeInfo;
}

export function compareBriefingPriority(
  a: { priority_score?: number },
  b: { priority_score?: number }
) {
  return (b.priority_score ?? 0) - (a.priority_score ?? 0);
}

export function maxGroupPriority(items: ReadonlyArray<{ priority_score?: number }>) {
  let maxScore = 0;

  for (const item of items) {
    const score = item.priority_score ?? 0;

    if (score > maxScore) {
      maxScore = score;
    }
  }

  return maxScore;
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

  if ((counts.low ?? 0) > 0) {
    parts.push(`${counts.low} low`);
  }

  if (counts.deferred > 0) {
    parts.push(`${counts.deferred} deferred`);
  }

  return `Live · ${parts.join(' · ')}`;
}

export function decodeStringArray(raw: JsonValue | undefined) {
  if (!isJsonArray(raw)) {
    return [];
  }

  return raw.map((v) => (isString(v) ? v.trim() : '')).filter(Boolean);
}

export function decodeOpenLoops(raw: JsonValue | undefined) {
  if (!isJsonArray(raw)) {
    return [];
  }

  const out: PacketOpenLoop[] = [];

  for (const item of raw) {
    if (!isJsonObject(item)) {
      continue;
    }

    const ask = getStringProp(item, 'ask').trim();

    if (!ask) {
      continue;
    }

    out.push({
      ask,
      owner: getStringProp(item, 'owner').trim() || 'unclear',
      by: getStringProp(item, 'by').trim() || undefined,
    });
  }

  return out;
}

export function computeLiveBriefingCounts(
  items: LiveBriefingItem[],
  prevCounts?: Partial<LiveBriefingCounts>
) {
  let action = 0;
  let fyi = 0;
  let low = 0;

  for (const it of items) {
    const urg = (it.urgency || '').trim().toLowerCase();
    const sev = (it.severity || '').trim().toLowerCase();

    if (urg === 'action' || sev === 'critical' || sev === 'error' || sev === 'warn') {
      action += 1;
    } else if (urg === 'low' || ((it.priority_score ?? 0) > 0 && (it.priority_score ?? 0) < 30)) {
      low += 1;
    } else {
      fyi += 1;
    }
  }

  return {
    deferred: prevCounts?.deferred || 0,
    total: items.length,
    action,
    fyi,
    low,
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
