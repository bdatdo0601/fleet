import { api } from './api';
import type { DigestActionResponse } from './triageTypes';
import type { DigestItem } from './types';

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
      status: src.status === 'escalated' ? 'escalated' : 'read',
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
