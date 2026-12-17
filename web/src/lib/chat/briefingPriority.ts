import { getNumberProp, getStringProp, isJsonObject, type JsonValue } from '../decode';
import type { DigestBrief, LiveBriefingCounts } from '../triageTypes';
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

export function decodeDigestBrief(raw: JsonValue | undefined) {
  if (!isJsonObject(raw)) {
    return undefined;
  }

  const situation = getStringProp(raw, 'situation').trim();
  const task = getStringProp(raw, 'task').trim();
  const action = getStringProp(raw, 'action').trim();
  const result = getStringProp(raw, 'result').trim();
  const currentState = getStringProp(raw, 'current_state').trim();
  const stateDetail = getStringProp(raw, 'state_detail').trim();

  if (!(situation || task || action || result || currentState || stateDetail)) {
    return undefined;
  }

  const revision = getNumberProp(raw, 'revision', 0);

  return {
    addressed_to: getStringProp(raw, 'addressed_to').trim() || undefined,
    open_question: getStringProp(raw, 'open_question').trim() || undefined,
    situation: situation || undefined,
    task: task || undefined,
    action: action || undefined,
    result: result || undefined,
    current_state: currentState || undefined,
    state_detail: stateDetail || undefined,
    model: getStringProp(raw, 'model').trim() || undefined,
    revision: revision > 0 ? revision : undefined,
    synthesized_at: getStringProp(raw, 'synthesized_at').trim() || undefined,
  } satisfies DigestBrief;
}
