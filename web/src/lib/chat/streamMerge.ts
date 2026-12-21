import { isNumber } from '../decode';
import type { ChatMessage } from '../types';
import type { ConfirmedMessageEntry, ConfirmedMessagesInput } from './streamTypes';

/**
 * Compute stable DOM/Svelte keyed-each identifier for a chat message.
 */
export function messageDOMKey(m: ChatMessage | null | undefined, i: number) {
  if (m?._clientID) {
    return `client:${m._clientID}`;
  }

  return m && m.id !== undefined ? `id:${m.id}` : `idx:${i}`;
}

function normalizeOptimisticMatchContent(raw: string | null | undefined) {
  return (raw || '')
    .trim()
    .replace(
      /^(?:\/(?:new|auto-approve|autoapprove|yolo|ping|notify|[a-z0-9._-]+)|\$[a-z0-9._-]+)\s+/gi,
      ''
    )
    .trim();
}

export function optimisticMatchesServerMessage(opt: ChatMessage, srv: ChatMessage) {
  if (srv.role !== 'user') {
    return false;
  }

  if (opt._serverID && srv.id === opt._serverID) {
    return true;
  }

  if (opt._sendState !== 'pending' || !isNumber(srv.id) || srv.id <= (opt._afterMaxServerID || 0)) {
    return false;
  }

  if (opt.channel_id && srv.channel_id && opt.channel_id !== srv.channel_id) {
    return false;
  }

  if (opt.topic_id && srv.topic_id && opt.topic_id !== srv.topic_id) {
    return false;
  }

  const optText = (opt.content || '').trim();
  const srvText = (srv.content || '').trim();

  if (optText === srvText) {
    return true;
  }

  const optNorm = normalizeOptimisticMatchContent(optText);

  return Boolean(optNorm && optNorm === srvText);
}

function unwrapConfirmedMessage(item: ConfirmedMessageEntry | ChatMessage) {
  return 'role' in item ? item : (item.msg ?? null);
}

function appendConfirmedMessages(
  base: ChatMessage[],
  serverIDs: Set<number>,
  confirmedMsgs: ConfirmedMessagesInput,
  focus: string,
  channel: string
) {
  const entries = !confirmedMsgs
    ? []
    : confirmedMsgs instanceof Map
      ? Array.from(confirmedMsgs.values())
      : confirmedMsgs;

  const extras: ChatMessage[] = [];

  for (const item of entries) {
    const m = unwrapConfirmedMessage(item);

    if (!(m && isNumber(m.id)) || m.id <= 0) {
      continue;
    }

    if (
      serverIDs.has(m.id) ||
      (channel && m.channel_id && m.channel_id !== channel) ||
      (focus && m.topic_id !== focus)
    ) {
      continue;
    }

    serverIDs.add(m.id);
    extras.push(m);
  }

  extras.sort((a, b) => Number(a.id) - Number(b.id));
  base.push(...extras);
}

function matchesAnyServerMessage(
  opt: ChatMessage,
  base: readonly ChatMessage[],
  matchedServerIDs: Set<number>
) {
  for (const srv of base) {
    if (
      isNumber(srv.id) &&
      !matchedServerIDs.has(srv.id) &&
      optimisticMatchesServerMessage(opt, srv)
    ) {
      matchedServerIDs.add(srv.id);

      return true;
    }
  }

  return false;
}

/**
 * Merge authoritative server messages with locally confirmed and in-flight/failed optimistic messages without duplicates.
 */
export function mergeChatMessages(
  serverMsgs: readonly ChatMessage[] = [],
  optimisticMsgs: readonly ChatMessage[] = [],
  confirmedMsgs: ConfirmedMessagesInput = null,
  focusedTopicID: string = '',
  activeChannel: string = ''
) {
  const focus = focusedTopicID.trim();
  const channel = activeChannel.trim();
  const base = serverMsgs.slice();
  const serverIDs = new Set<number>();

  for (const m of base) {
    if (isNumber(m.id) && m.id > 0) {
      serverIDs.add(m.id);
    }
  }

  appendConfirmedMessages(base, serverIDs, confirmedMsgs, focus, channel);

  const matchedServerIDs = new Set<number>();
  const pendingOrFailed: ChatMessage[] = [];

  for (const opt of optimisticMsgs) {
    if (
      (channel && opt.channel_id && opt.channel_id !== channel) ||
      (focus && opt.topic_id !== focus) ||
      (opt._serverID && serverIDs.has(opt._serverID)) ||
      matchesAnyServerMessage(opt, base, matchedServerIDs)
    ) {
      continue;
    }

    pendingOrFailed.push(opt);
  }

  return [...base, ...pendingOrFailed];
}
