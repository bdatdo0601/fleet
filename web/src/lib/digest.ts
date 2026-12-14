import type { BadgeVariant, DigestItem } from './types';

export type DigestStreamFilter =
  | 'all'
  | 'open'
  | 'notified'
  | 'investigating'
  | 'handled'
  | 'noise';

export interface DigestDispositionBadge {
  label: string;
  variant: BadgeVariant;
  targetHash?: string;
}

export const DIGEST_STREAM_FILTERS: { id: DigestStreamFilter; label: string }[] = [
  { id: 'all', label: 'All' },
  { id: 'open', label: 'Open' },
  { id: 'notified', label: 'Notified' },
  { id: 'investigating', label: 'Investigating' },
  { id: 'handled', label: 'Handled' },
  { id: 'noise', label: 'Noise' },
];

export interface DigestFilterCounts {
  total: number;
  open: number;
  notified: number;
  investigating: number;
  handled: number;
  noise: number;
}

function chipCount(n: number) {
  return n > 0 ? n : null;
}

export function buildDigestFilterChips(counts: DigestFilterCounts) {
  return [
    { id: 'all', label: 'All', count: chipCount(counts.total) },
    { id: 'open', label: 'Open', count: chipCount(counts.open) },
    { id: 'notified', label: 'Notified', count: chipCount(counts.notified) },
    { id: 'investigating', label: 'Investigating', count: chipCount(counts.investigating) },
    { id: 'handled', label: 'Handled', count: chipCount(counts.handled) },
    { id: 'noise', label: 'Noise', count: chipCount(counts.noise) },
  ];
}

function formatDispositionReason(raw?: string) {
  const clean = (raw || '').trim();

  if (!clean) {
    return '';
  }

  return clean.replace(/^(batch_|notify_job_|slack_)/, '').replaceAll('_', ' ');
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

function formatHeldUntilTime(raw?: string) {
  if (!raw) {
    return '';
  }

  const ts = Date.parse(raw);

  if (Number.isNaN(ts) || ts <= Date.now()) {
    return '';
  }

  const d = new Date(ts);

  return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
}

function describeDefaultDisposition(
  item: DigestItem,
  isRead: boolean,
  st: string,
  heldUntil: string
) {
  const holdCount = item.hold_count ?? 0;

  if (heldUntil) {
    return {
      label: holdCount > 0 ? `Held (x${holdCount}) until ${heldUntil}` : `Held until ${heldUntil}`,
      variant: 'warn',
      targetHash: undefined,
    } satisfies DigestDispositionBadge;
  }

  if (holdCount > 0) {
    return {
      label: `Held (x${holdCount})`,
      variant: 'warn',
      targetHash: undefined,
    } satisfies DigestDispositionBadge;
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
  const heldUntil = formatHeldUntilTime(item.hold_until);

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
      return describeDefaultDisposition(item, isRead, st, heldUntil);
  }
}
