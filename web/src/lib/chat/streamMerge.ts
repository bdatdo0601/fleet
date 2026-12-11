import { isNumber } from '../decode';
import type {
  ChatMessage,
  ConfirmedMessageEntry,
  ConfirmedMessagesInput,
  MessageRenderKeyOptions,
  ReconcileContainer,
  ReconcileEntry,
  ReconcileNode,
} from './streamTypes';
import type { TopicRecord } from './topics';

function isArrayOf<T>(value: readonly T[] | null | undefined): value is readonly T[] {
  return Array.isArray(value);
}

/**
 * Reconcile message DOM nodes in exact array order while preserving unchanged nodes.
 */
export function reconcileMessageNodes<T, NodeT extends ReconcileNode>(
  container: ReconcileContainer<NoInfer<NodeT>>,
  renderedMap: Map<string, ReconcileEntry<NoInfer<NodeT>>>,
  items: readonly T[],
  getId: (item: T, index: number) => string,
  getKey: (item: T) => string,
  buildNode: (item: T, index: number) => NodeT
) {
  const nextIds = new Set<string>();

  for (let i = 0; i < items.length; i++) {
    nextIds.add(getId(items[i], i));
  }

  for (const [id, entry] of renderedMap) {
    if (!nextIds.has(id)) {
      entry.node.remove();
      renderedMap.delete(id);
    }
  }

  for (let i = 0; i < items.length; i++) {
    const item = items[i];
    const id = getId(item, i);
    const key = getKey(item);
    const existing = renderedMap.get(id);
    let node: NodeT;

    if (existing && existing.key === key) {
      node = existing.node;
    } else {
      node = buildNode(item, i);

      if (existing?.node && existing.node.parentNode === container) {
        container.replaceChild(node, existing.node);
      }

      renderedMap.set(id, { node, key });
    }

    const curAtIndex = container.children[i] ?? null;

    if (curAtIndex !== node) {
      container.insertBefore(node, curAtIndex);
    }
  }
}

/**
 * Compute stable DOM/Svelte keyed-each identifier for a chat message.
 */
export function messageDOMKey(m: ChatMessage | null | undefined, i: number) {
  if (m?._clientID) {
    return `client:${m._clientID}`;
  }

  if (m && m.id !== undefined) {
    return `id:${m.id}`;
  }

  return `idx:${i}`;
}

function formatTopicRenderSignature(top: TopicRecord | null | undefined) {
  if (!top) {
    return '';
  }

  return `${top.title}:${top.attention_state}:${top.status}:${Boolean(top.needs_user)}`;
}

function formatMessageTokenUsage(m: ChatMessage) {
  return [
    m.model || '',
    m.prompt_tokens || 0,
    m.cached_tokens || 0,
    m.completion_tokens || 0,
    m.cost_usd || 0,
  ];
}

/**
 * Compute deterministic render signature for a message bubble given topic/UI state.
 */
export function messageRenderKey(m: ChatMessage, opts: MessageRenderKeyOptions) {
  const { topicByID, isEventsFeed, detailVisibility, resolveTopicTone } = opts;
  const top = m.topic_id ? topicByID.get(m.topic_id) : null;
  const tone = !isEventsFeed && m.topic_id ? resolveTopicTone(m.topic_id) : -1;

  return JSON.stringify([
    m.role || '',
    m.content || '',
    m.topic_id || '',
    m.reply_to_id || 0,
    m.source || '',
    m.created_at || '',
    m._sendState || '',
    m._sendError || '',
    formatTopicRenderSignature(top),
    tone,
    ...formatMessageTokenUsage(m),
    m.widgets || null,
    detailVisibility,
  ]);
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

  if (opt._sendState !== 'pending') {
    return false;
  }

  if (!isNumber(srv.id) || srv.id <= (opt._afterMaxServerID || 0)) {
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

function isConfirmedMessageEntry(
  item: ConfirmedMessageEntry | ChatMessage
): item is ConfirmedMessageEntry {
  return 'msg' in item || 'addedAtLoadSeq' in item;
}

function unwrapConfirmedMessage(item: ConfirmedMessageEntry | ChatMessage) {
  if (isConfirmedMessageEntry(item)) {
    return item.msg ?? null;
  }

  return item;
}

function collectConfirmedEntries(confirmedMsgs: ConfirmedMessagesInput) {
  if (!confirmedMsgs) {
    return [];
  }

  if (confirmedMsgs instanceof Map) {
    return Array.from(confirmedMsgs.values());
  }

  return isArrayOf(confirmedMsgs) ? confirmedMsgs : [];
}

function appendConfirmedMessages(
  base: ChatMessage[],
  serverIDs: Set<number>,
  confirmedMsgs: ConfirmedMessagesInput,
  focus: string,
  channel: string
) {
  const extras: ChatMessage[] = [];

  for (const item of collectConfirmedEntries(confirmedMsgs)) {
    const m = unwrapConfirmedMessage(item);

    if (!(m && isNumber(m.id)) || m.id <= 0 || serverIDs.has(m.id)) {
      continue;
    }

    if (channel && m.channel_id && m.channel_id !== channel) {
      continue;
    }

    if (focus && m.topic_id !== focus) {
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
    if (!isNumber(srv.id) || matchedServerIDs.has(srv.id)) {
      continue;
    }

    if (optimisticMatchesServerMessage(opt, srv)) {
      matchedServerIDs.add(srv.id);

      return true;
    }
  }

  return false;
}

function collectPendingOptimistic(
  optimisticMsgs: readonly ChatMessage[],
  base: readonly ChatMessage[],
  serverIDs: Set<number>,
  focus: string,
  channel: string
) {
  const matchedServerIDs = new Set<number>();
  const pendingOrFailed: ChatMessage[] = [];

  for (const opt of optimisticMsgs) {
    if (channel && opt.channel_id && opt.channel_id !== channel) {
      continue;
    }

    if (focus && opt.topic_id !== focus) {
      continue;
    }

    if (opt._serverID && serverIDs.has(opt._serverID)) {
      continue;
    }

    if (!matchesAnyServerMessage(opt, base, matchedServerIDs)) {
      pendingOrFailed.push(opt);
    }
  }

  return pendingOrFailed;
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
  const base = isArrayOf(serverMsgs) ? serverMsgs.slice() : [];
  const serverIDs = new Set<number>();

  for (const m of base) {
    if (isNumber(m.id) && m.id > 0) {
      serverIDs.add(m.id);
    }
  }

  appendConfirmedMessages(base, serverIDs, confirmedMsgs, focus, channel);

  const pendingOrFailed = collectPendingOptimistic(
    isArrayOf(optimisticMsgs) ? optimisticMsgs : [],
    base,
    serverIDs,
    focus,
    channel
  );

  return [...base, ...pendingOrFailed];
}
