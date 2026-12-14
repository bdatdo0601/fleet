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

export function buildSessionReadSnapshots(
  existing: Record<string, DigestItem>,
  unreadById: Map<string, DigestItem>,
  streamItems: DigestItem[],
  ids: string[]
) {
  const nowIso = new Date().toISOString();
  const nextSnapshots = { ...existing };
  let changed = false;

  for (const id of ids) {
    const src = unreadById.get(id) ?? streamItems.find((it) => it.id === id);

    if (!src || Object.hasOwn(nextSnapshots, id)) {
      continue;
    }

    nextSnapshots[id] = {
      ...src,
      status: src.status === 'investigating' || src.status === 'notified' ? src.status : 'handled',
      read_at: src.read_at || nowIso,
      read_source: src.read_source || 'web',
    };
    changed = true;
  }

  return { changed, nextSnapshots };
}

export function digestActionToastMessage(
  action: 'open_thread' | 'investigate' | 'done' | 'snooze'
) {
  if (action === 'done') {
    return 'Marked done';
  }

  if (action === 'snooze') {
    return 'Snoozed item';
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
  action: 'open_thread' | 'investigate' | 'done' | 'snooze',
  opts: { channelId?: string; note?: string; messageId?: number; snoozeHours?: number } = {}
) {
  return api<DigestActionResponse>(
    'POST',
    `/v1/assistant/digest/${encodeURIComponent(digestId)}/action`,
    {
      action,
      channel_id: opts.channelId,
      note: opts.note,
      message_id: opts.messageId,
      snooze_hours: opts.snoozeHours,
    }
  );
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

export function buildMergedUnreadDigest(
  unreadById: Map<string, DigestItem>,
  sessionReadItems: Record<string, DigestItem>
) {
  const map = new Map<string, DigestItem>();

  for (const [id, item] of unreadById) {
    map.set(id, sessionReadItems[id] ?? item);
  }

  for (const item of Object.values(sessionReadItems)) {
    if (!map.has(item.id)) {
      map.set(item.id, item);
    }
  }

  return sortLedgerItems([...map.values()]);
}

export function buildScopedDigestList(
  scope: string,
  mergedUnread: DigestItem[],
  historyItems: DigestItem[],
  sessionReadItems: Record<string, DigestItem>
) {
  if (scope === 'attention') {
    return mergedUnread;
  }

  if (scope === 'all') {
    const map = new Map<string, DigestItem>();

    for (const item of historyItems) {
      map.set(item.id, sessionReadItems[item.id] ?? item);
    }

    for (const item of mergedUnread) {
      if (!map.has(item.id)) {
        map.set(item.id, item);
      }
    }

    return sortLedgerItems([...map.values()]);
  }

  return sortLedgerItems(historyItems.map((item) => sessionReadItems[item.id] ?? item));
}

export function markAllDigestItemsRead() {
  return api<{ marked?: number }>('POST', '/v1/assistant/digest/read-all', {});
}
