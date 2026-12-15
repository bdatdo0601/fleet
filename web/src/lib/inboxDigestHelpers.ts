import { api } from './api';
import type { DigestStreamFilter } from './digest';
import type { DigestActionResponse } from './triageTypes';
import type { DigestItem, DigestPageResponse } from './types';

export function sortLedgerItems(items: DigestItem[]) {
  return [...items].sort((a, b) => {
    const ta = a.updated_at || a.created_at || '';
    const tb = b.updated_at || b.created_at || '';

    if (ta !== tb) {
      return tb.localeCompare(ta);
    }

    return b.id.localeCompare(a.id);
  });
}

export function mergeReadItems(existing: DigestItem[], incoming: DigestItem[]) {
  const seen = new Set(existing.map((item) => item.id));
  const merged = [...existing];

  for (const item of incoming) {
    if (!seen.has(item.id)) {
      seen.add(item.id);
      merged.push(item);
    }
  }

  return merged;
}

export type DigestActionKind = 'open_thread' | 'investigate' | 'done' | 'ignore_events';

export function digestActionToastMessage(action: DigestActionKind, hours?: number) {
  if (action === 'done') {
    return 'Marked done';
  }

  if (action === 'ignore_events') {
    if (hours && hours > 0) {
      return `Ignoring matching events for ${hours}h`;
    }

    return 'Ignoring matching events';
  }

  if (action === 'investigate') {
    return 'Investigation queued';
  }

  return '';
}

export function digestItemTopicHash(channel: string | undefined, topicId: string | undefined) {
  if (!topicId) {
    return undefined;
  }

  return `#chat/${encodeURIComponent(channel || 'general')}?topic=${encodeURIComponent(topicId)}`;
}

export function postDigestAction(
  digestId: string,
  action: DigestActionKind,
  opts: { channelId?: string; note?: string; messageId?: number; hours?: number } = {}
) {
  return api<DigestActionResponse>(
    'POST',
    `/v1/assistant/digest/${encodeURIComponent(digestId)}/action`,
    {
      action,
      channel_id: opts.channelId,
      note: opts.note,
      message_id: opts.messageId,
      hours: opts.hours,
    }
  );
}

export function retryInboxItem(id: number) {
  return api('POST', `/v1/assistant/inbox/${id}/retry`, {});
}

export function stopInboxItem(id: number) {
  return api('POST', `/v1/assistant/inbox/${id}/stop`, {});
}

export function fetchDigestPage(status: DigestStreamFilter, before = '', limit = 25) {
  const params = new URLSearchParams({ status, limit: String(limit) });

  if (before) {
    params.set('before', before);
  }

  return api<DigestPageResponse>('GET', `/v1/assistant/digest?${params.toString()}`);
}

export function escalateDigestItem(digestId: string, channelId: string, note: string) {
  return api<{ channel_id?: string; topic_id?: string }>(
    'POST',
    `/v1/assistant/digest/${encodeURIComponent(digestId)}/escalate`,
    { channel_id: channelId || 'general', note }
  );
}

export function muteDigestItem(digestId: string) {
  return api('POST', `/v1/assistant/digest/${encodeURIComponent(digestId)}/mute`, {});
}

export function markDigestItemUnread(digestId: string) {
  return api('POST', `/v1/assistant/digest/${encodeURIComponent(digestId)}/unread`, {});
}

export function buildUnreadDigestMap(digest: DigestItem[], extraUnread: DigestItem[]) {
  const map = new Map<string, DigestItem>();

  for (const item of digest) {
    map.set(item.id, item);
  }

  for (const item of extraUnread) {
    if (!map.has(item.id)) {
      map.set(item.id, item);
    }
  }

  return map;
}

export function buildScopedDigestList(
  scope: string,
  unreadItems: DigestItem[],
  historyItems: DigestItem[]
) {
  if (scope === 'attention') {
    return unreadItems;
  }

  if (scope === 'all') {
    const map = new Map<string, DigestItem>();

    for (const item of historyItems) {
      map.set(item.id, item);
    }

    for (const item of unreadItems) {
      if (!map.has(item.id)) {
        map.set(item.id, item);
      }
    }

    return sortLedgerItems([...map.values()]);
  }

  return sortLedgerItems(historyItems);
}

export function markAllDigestItemsRead() {
  return api<{ marked?: number }>('POST', '/v1/assistant/digest/read-all', {});
}
