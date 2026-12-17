import type { LiveBriefingCounts } from '../triageTypes';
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

  if (counts.deferred > 0) {
    parts.push(`${counts.deferred} deferred`);
  }

  return `Live · ${parts.join(' · ')}`;
}
