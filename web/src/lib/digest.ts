import type { BadgeVariant, DigestItem } from './types';

export type DigestStreamFilter = 'all' | 'unread' | 'escalated' | 'handled' | 'noise';

export interface DigestDispositionBadge {
  label: string;
  variant: BadgeVariant;
  targetHash?: string;
}

export const DIGEST_STREAM_FILTERS: { id: DigestStreamFilter; label: string }[] = [
  { id: 'all', label: 'All' },
  { id: 'unread', label: 'Unread' },
  { id: 'escalated', label: 'Escalated' },
  { id: 'handled', label: 'Handled' },
  { id: 'noise', label: 'Noise' },
];

export interface DigestFilterCounts {
  total: number;
  unread: number;
  escalated: number;
  handled: number;
  noise: number;
}

function chipCount(n: number) {
  return n > 0 ? n : null;
}

export function buildDigestFilterChips(counts: DigestFilterCounts) {
  return [
    { id: 'all', label: 'All', count: chipCount(counts.total) },
    { id: 'unread', label: 'Unread', count: chipCount(counts.unread) },
    { id: 'escalated', label: 'Escalated', count: chipCount(counts.escalated) },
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

function describeEscalatedDisposition(item: DigestItem, ch: string) {
  if (item.escalated_topic_id) {
    return {
      label: `Escalated → #${ch}`,
      variant: 'info',
      targetHash: `#chat/${encodeURIComponent(ch)}?topic=${encodeURIComponent(item.escalated_topic_id)}`,
    } satisfies DigestDispositionBadge;
  }

  if ((item.escalated_inbox_id || 0) > 0) {
    return {
      label: `Sent to Inbox → #${ch}`,
      variant: 'info',
      targetHash: '#inbox/queue',
    } satisfies DigestDispositionBadge;
  }

  return {
    label: `Escalated → #${ch}`,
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

export function describeDigestDisposition(item: DigestItem, isRead: boolean) {
  const st = (item.status || '').toLowerCase();
  const ch = item.escalated_channel || item.suggested_channel || 'general';
  const heldUntil = formatHeldUntilTime(item.hold_until);

  switch (st) {
    case 'escalated':
      return describeEscalatedDisposition(item, ch);
    case 'handled':
      return describeHandledDisposition(item, ch);
    case 'noise': {
      const reason = formatDispositionReason(item.disposition_reason);

      return {
        label: reason ? `Noise · ${reason}` : 'Noise',
        variant: 'neutral',
      } satisfies DigestDispositionBadge;
    }

    default: {
      if (heldUntil) {
        return {
          label: `Held until ${heldUntil}`,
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

      return isRead
        ? ({ label: 'Read', variant: 'neutral' } satisfies DigestDispositionBadge)
        : null;
    }
  }
}
