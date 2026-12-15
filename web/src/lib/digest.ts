import type { BadgeVariant, DigestItem } from './types';

export type DigestStreamFilter =
  | 'all'
  | 'open'
  | 'notified'
  | 'investigating'
  | 'handled'
  | 'noise';

export type DigestIgnoreScope = 'item' | 'source' | 'briefing_only';

export function describeDigestIgnoreTargets(input: {
  category?: string;
  subject?: string;
  itemTarget?: string;
  sourceTarget?: string;
}) {
  const cat = (input.category || '').trim().toLowerCase();
  const subj = (input.subject || '').trim();
  let sourceTarget = (input.sourceTarget || '').trim();

  if (!sourceTarget) {
    const parts = subj.split(':');

    if (parts.length >= 3 && cat && parts[0].toLowerCase() === cat) {
      sourceTarget = `${parts[0]}:${parts[1]}:${parts[2]}*`;
    } else if (subj && subj.toLowerCase() !== cat) {
      sourceTarget = subj;
    } else {
      sourceTarget = `${cat || 'other'}.*`;
    }
  }

  let itemTarget = (input.itemTarget || '').trim();

  if (!itemTarget && subj && subj.toLowerCase() !== sourceTarget.toLowerCase()) {
    itemTarget = subj;
  }

  return { itemTarget, sourceTarget };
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

function describeDefaultDisposition(item: DigestItem, isRead: boolean, st: string) {
  if (!isRead && (!st || st === 'open')) {
    const deferred = describeDeferredDisposition(item);

    if (deferred) {
      return deferred;
    }
  }

  if (
    !isRead &&
    item.settle_until &&
    Number.isFinite(Date.parse(item.settle_until)) &&
    Date.parse(item.settle_until) > Date.now()
  ) {
    return {
      label: 'Settling',
      variant: 'neutral',
      targetHash: undefined,
    } satisfies DigestDispositionBadge;
  }

  if (!isRead && (!st || st === 'open')) {
    return {
      label: 'Ready',
      variant: 'info',
      targetHash: undefined,
    } satisfies DigestDispositionBadge;
  }

  return isRead
    ? ({ label: 'Handled', variant: 'neutral' } satisfies DigestDispositionBadge)
    : null;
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

      return {
        label: reason ? `Noise · ${reason}` : 'Noise',
        variant: 'neutral',
      } satisfies DigestDispositionBadge;
    }

    default:
      return describeDefaultDisposition(item, isRead, st);
  }
}
