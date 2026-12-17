import { appStore } from './stores/app.svelte';
import type { BadgeVariant, DigestItem } from './types';

export type DigestStreamFilter =
  | 'all'
  | 'open'
  | 'notified'
  | 'investigating'
  | 'handled'
  | 'noise';

export type DigestIgnoreScope = 'item' | 'source' | 'briefing_only' | `stream:${string}`;

export async function confirmStreamMute(
  target: string,
  hours: number,
  apply: (scope: DigestIgnoreScope) => void | Promise<void>
) {
  const duration = hours ? `for ${hours} hours` : 'until you unmute it';

  const confirmed = await appStore.confirmDialog(
    'Mute entire event stream?',
    `Fleet will hide every ${target} event across all accounts, senders and conversations ${duration}. This includes urgent alerts and new requests. Other event types stay active.`,
    hours ? `Mute stream for ${hours}h` : 'Mute stream forever',
    true
  );

  if (confirmed) {
    await apply(`stream:${target}`);
  }
}

export interface DigestDispositionBadge {
  label: string;
  variant: BadgeVariant;
  targetHash?: string;
}

function formatDispositionReason(raw?: string) {
  const clean = (raw || '').trim();

  if (!clean) {
    return '';
  }

  return clean.replace(/^(batch_|slack_)/, '').replaceAll('_', ' ');
}

function describeInvestigatingDisposition(item: DigestItem, ch: string) {
  if (item.escalated_topic_id) {
    return {
      label: `Investigating → #${ch}`,
      variant: 'info',
      targetHash: `#chat/${encodeURIComponent(ch)}?topic=${encodeURIComponent(item.escalated_topic_id)}`,
    } satisfies DigestDispositionBadge;
  }

  if ((item.escalated_inbox_id || 0) > 0) {
    return {
      label: `Queued → #${ch}`,
      variant: 'info',
      targetHash: '#inbox/queue',
    } satisfies DigestDispositionBadge;
  }

  return {
    label: `Investigating → #${ch}`,
    variant: 'info',
    targetHash: `#chat/${encodeURIComponent(ch)}`,
  } satisfies DigestDispositionBadge;
}

function describeNotifiedDisposition(item: DigestItem, ch: string) {
  const reason = formatDispositionReason(item.disposition_reason);

  return {
    label: reason ? `Notified → #${ch} · ${reason}` : `Notified → #${ch}`,
    variant: 'info',
    targetHash: `#chat/${encodeURIComponent(ch)}`,
  } satisfies DigestDispositionBadge;
}

function describeHandledDisposition(item: DigestItem, ch: string) {
  if (item.escalated_topic_id) {
    return {
      label: `Handled → #${ch}`,
      variant: 'neutral',
      targetHash: `#chat/${encodeURIComponent(ch)}?topic=${encodeURIComponent(item.escalated_topic_id)}`,
    } satisfies DigestDispositionBadge;
  }

  const reason = formatDispositionReason(item.disposition_reason);

  return {
    label: reason ? `Handled · ${reason}` : 'Handled',
    variant: 'neutral',
    targetHash: undefined,
  } satisfies DigestDispositionBadge;
}

function formatShortTime(iso?: string) {
  if (!iso) {
    return '';
  }

  const ms = Date.parse(iso);

  if (!Number.isFinite(ms)) {
    return '';
  }

  try {
    return new Date(ms).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  } catch {
    return '';
  }
}

function describeDeferredDisposition(item: DigestItem) {
  const holdMs = item.hold_until ? Date.parse(item.hold_until) : Number.NaN;
  const holdFuture = Number.isFinite(holdMs) && holdMs > Date.now();

  if (item.defer_on_timeout === 'briefing' && (!item.hold_until || holdFuture)) {
    return {
      label: 'Deferred · next briefing',
      variant: 'neutral',
      targetHash: undefined,
    } satisfies DigestDispositionBadge;
  }

  if (holdFuture) {
    const untilLabel = formatShortTime(item.hold_until);

    return {
      label: untilLabel ? `Deferred until ${untilLabel}` : 'Deferred',
      variant: 'neutral',
      targetHash: undefined,
    } satisfies DigestDispositionBadge;
  }

  return null;
}

export function isDigestSettling(item: DigestItem, isRead: boolean, nowMs = Date.now()) {
  if (isRead) {
    return false;
  }

  const st = (item.status || '').toLowerCase();

  if (st && st !== 'open') {
    return false;
  }

  if (!item.settle_until) {
    return false;
  }

  const ms = Date.parse(item.settle_until);

  return Number.isFinite(ms) && ms > nowMs;
}

export function isDigestBurstSettling(item: DigestItem, isRead: boolean, nowMs = Date.now()) {
  if (!isDigestSettling(item, isRead, nowMs)) {
    return false;
  }

  const tier = (item.triage_tier || '').toLowerCase();

  return tier === 'bursty' || (item.event_count || 0) > 1;
}

export function formatSettleRemaining(settleUntil?: string, nowMs = Date.now()) {
  if (!settleUntil) {
    return '';
  }

  const ms = Date.parse(settleUntil);

  if (!Number.isFinite(ms) || ms <= nowMs) {
    return '';
  }

  const diffSec = Math.ceil((ms - nowMs) / 1000);

  if (diffSec < 10) {
    return '<10s';
  }

  if (diffSec < 60) {
    return `~${diffSec}s`;
  }

  return `~${Math.ceil(diffSec / 60)}m`;
}

function makeBriefStateBadge(label: string, variant: BadgeVariant) {
  return { label, variant };
}

export function describeBriefState(state?: string) {
  switch ((state || '').toLowerCase()) {
    case 'needs_reply':
      return makeBriefStateBadge('Needs reply', 'warn');
    case 'action_needed':
      return makeBriefStateBadge('Action needed', 'warn');
    case 'blocked':
      return makeBriefStateBadge('Blocked', 'danger');
    case 'waiting':
      return makeBriefStateBadge('Waiting', 'info');
    case 'resolved':
      return makeBriefStateBadge('Resolved', 'ok');
    case 'fyi':
      return makeBriefStateBadge('FYI', 'neutral');
    default:
      return null;
  }
}

function makeDispositionBadge(label: string, variant: BadgeVariant, targetHash?: string) {
  return { label, variant, targetHash } satisfies DigestDispositionBadge;
}

function describeSettlingDisposition(item: DigestItem) {
  const tier = (item.triage_tier || '').toLowerCase();

  if (tier === 'bursty' || (item.event_count || 0) > 1) {
    return makeDispositionBadge('Settling · burst', 'info');
  }

  if (tier === 'low') {
    return makeDispositionBadge('Settling · low', 'neutral');
  }

  return makeDispositionBadge('Settling', 'neutral');
}

function describeDefaultDisposition(item: DigestItem, isRead: boolean, st: string) {
  if (!isRead && (!st || st === 'open')) {
    const deferred = describeDeferredDisposition(item);

    if (deferred) {
      return deferred;
    }
  }

  if (isDigestSettling(item, isRead)) {
    return describeSettlingDisposition(item);
  }

  if (!isRead && (!st || st === 'open')) {
    return makeDispositionBadge('Ready', 'info');
  }

  return isRead ? makeDispositionBadge('Handled', 'neutral') : null;
}

export function describeDigestDisposition(item: DigestItem, isRead: boolean) {
  const st = (item.status || '').toLowerCase();
  const ch = item.escalated_channel || item.suggested_channel || 'general';

  switch (st) {
    case 'investigating':
      return describeInvestigatingDisposition(item, ch);
    case 'notified':
      return describeNotifiedDisposition(item, ch);
    case 'handled':
      return describeHandledDisposition(item, ch);
    case 'noise': {
      const reason = formatDispositionReason(item.disposition_reason);

      return makeDispositionBadge(reason ? `Noise · ${reason}` : 'Noise', 'neutral');
    }

    default:
      return describeDefaultDisposition(item, isRead, st);
  }
}
