import { api } from '../api';
import {
  getArrayProp,
  getBooleanProp,
  getStringProp,
  isJsonArray,
  isJsonObject,
  isNumber,
  type JsonObject,
} from '../decode';
import { reconcileKeyedArray, reconcileValue } from '../reconcile';
import type { ApprovalRecord, ChatMessage, UntrustedEventRef } from '../types';
import { applyPendingModelPatches, type ChatViewState } from './chatActions';
import {
  type ChannelMessagesPayload,
  type ChatRuntimeMaps,
  extractAuthGrants,
  filterLoadedApprovals,
  trimApprovalSet,
} from './chatHelpers';
import { type MessagePatchPayload, optimisticMatchesServerMessage } from './stream';
import type { ChatStreamControllerDeps, SSEEventPayload } from './streamTypes';
import { mergeChannelTopicsSnapshot, type TopicRecord } from './topics';
import { decodeChatWidgets } from './widgetActionState';

export interface MessageSyncTarget {
  activeChannel: string;
  focusedTopicID: string;
  lastLoadedMsgs: ChatMessage[];
  optimisticMsgs: ChatMessage[];
}

const optStr = (o: JsonObject, k: string) => getStringProp(o, k) || undefined;

const msgKey = (m: ChatMessage) => m.id ?? m.local_id ?? m._clientID ?? '';

const authGrantKey = (g: { domain?: string; mode?: string; expires_at?: string }) =>
  `${g.domain || ''}:${g.mode || ''}:${g.expires_at || ''}`;

export function applyGrantsToState(s: ChatViewState, msgRes: ChannelMessagesPayload) {
  s.frontierGrant = reconcileValue(s.frontierGrant, msgRes.grant || null);
  s.activeAuthGrants = reconcileKeyedArray(
    s.activeAuthGrants,
    extractAuthGrants(msgRes),
    authGrantKey
  );
}

export function syncChannelTopicsState(
  s: ChatViewState,
  maps: ChatRuntimeMaps,
  channel: string,
  rawTopics: readonly TopicRecord[] | undefined
) {
  const nextTopics = applyPendingModelPatches(
    Array.isArray(rawTopics) ? rawTopics : [],
    maps.pendingTopicModelPatch
  );

  s.channelTopics = reconcileKeyedArray(s.channelTopics, nextTopics, (t) => t.id);

  if (s.allTopicsLoaded) {
    const merged = mergeChannelTopicsSnapshot(s.allTopics, channel, nextTopics);
    s.allTopics = reconcileKeyedArray(s.allTopics, merged, (t) => t.id);
  }

  return nextTopics;
}

function shouldSkipMessageForView(msg: ChatMessage, activeChannel: string, focus: string) {
  if (msg.channel_id && msg.channel_id !== activeChannel) {
    return true;
  }

  return focus ? msg.topic_id !== focus : msg.source === 'split';
}

export function upsertLoadedMessage(
  s: MessageSyncTarget,
  maps: ChatRuntimeMaps,
  msg: ChatMessage,
  seq: number = 0
) {
  if (!isNumber(msg.id) || msg.id <= 0) {
    return;
  }

  if (shouldSkipMessageForView(msg, s.activeChannel, s.focusedTopicID.trim())) {
    return;
  }

  const msgID = msg.id;
  maps.recentMessageUpserts.set(msgID, { msg, seq });

  const idx = s.lastLoadedMsgs.findIndex((m) => m.id === msgID);

  const nextMsgs =
    idx >= 0
      ? s.lastLoadedMsgs.map((m, i) => (i === idx ? msg : m))
      : [...s.lastLoadedMsgs, msg].sort((a, b) => (a.id || 0) - (b.id || 0));

  s.lastLoadedMsgs = reconcileKeyedArray(s.lastLoadedMsgs, nextMsgs, msgKey);

  const nextOptimistic = s.optimisticMsgs.filter(
    (opt) => !(opt._serverID === msgID || optimisticMatchesServerMessage(opt, msg))
  );

  if (nextOptimistic.length !== s.optimisticMsgs.length) {
    const remaining = new Set(nextOptimistic.flatMap((n) => (n._clientID ? [n._clientID] : [])));

    for (const opt of s.optimisticMsgs) {
      if (opt._clientID && !remaining.has(opt._clientID)) {
        maps.retryInfoByClientID.delete(opt._clientID);
      }
    }

    s.optimisticMsgs = nextOptimistic;
  }
}

export function patchLoadedMessage(
  s: MessageSyncTarget,
  maps: ChatRuntimeMaps,
  patch: MessagePatchPayload
) {
  const focus = s.focusedTopicID.trim();
  const idx = s.lastLoadedMsgs.findIndex((m) => m.id === patch.id);

  if (idx < 0) {
    return !focus || (patch.topic_id !== undefined && patch.topic_id !== focus);
  }

  if (focus && patch.topic_id !== undefined && patch.topic_id !== focus) {
    maps.recentMessageUpserts.delete(patch.id);
    s.lastLoadedMsgs = s.lastLoadedMsgs.filter((m) => m.id !== patch.id);

    return true;
  }

  const updated: ChatMessage = { ...s.lastLoadedMsgs[idx] };

  if (patch.topic_id !== undefined) {
    updated.topic_id = patch.topic_id;
  }

  if (patch.content !== undefined) {
    updated.content = patch.content;
  }

  if (patch.widgets !== undefined) {
    updated.widgets = patch.widgets;
  }

  s.lastLoadedMsgs = s.lastLoadedMsgs.map((m, i) => (i === idx ? updated : m));

  const rec = maps.recentMessageUpserts.get(patch.id);

  if (rec) {
    maps.recentMessageUpserts.set(patch.id, { msg: updated, seq: rec.seq });
  }

  return true;
}

function isRecentUpsertStale(
  rec: { msg: ChatMessage; seq: number },
  snapshotSeq: number,
  loadSeq: number
) {
  return snapshotSeq > 0 && rec.seq > 0
    ? rec.seq <= snapshotSeq
    : snapshotSeq === 0 && loadSeq > 0 && rec.seq === 0;
}

export function mergeLoadedMessagesWithUpserts(
  s: ChatViewState,
  maps: ChatRuntimeMaps,
  loaded: ChatMessage[],
  snapshotSeq: number,
  loadSeq: number
) {
  const loadedIDs = new Set<number>();

  for (const m of loaded) {
    if (isNumber(m.id)) {
      loadedIDs.add(m.id);
      maps.recentMessageUpserts.delete(m.id);
    }
  }

  const mergedLoaded = loaded.slice();
  const focus = s.focusedTopicID.trim();

  for (const [mid, rec] of maps.recentMessageUpserts) {
    if (isRecentUpsertStale(rec, snapshotSeq, loadSeq)) {
      maps.recentMessageUpserts.delete(mid);

      continue;
    }

    if (loadedIDs.has(mid) || shouldSkipMessageForView(rec.msg, s.activeChannel, focus)) {
      continue;
    }

    loadedIDs.add(mid);
    mergedLoaded.push(rec.msg);
  }

  if (mergedLoaded.length > loaded.length) {
    mergedLoaded.sort((a, b) => (a.id || 0) - (b.id || 0));
  }

  return { mergedLoaded, loadedIDs };
}

export function dispatchStreamMetadataSSE(
  type: string,
  d: SSEEventPayload,
  deps: Pick<
    ChatStreamControllerDeps,
    | 'fetchLocationStatus'
    | 'onLocationUpdated'
    | 'onAutoApproveUpdated'
    | 'onSessionsSSE'
    | 'onSchedulesSSE'
    | 'onBriefingSSE'
  >,
  refreshChannelsNow: () => Promise<void>,
  scheduleAllTopicsRefresh: () => void
) {
  if (type === 'config_updated') {
    deps.onAutoApproveUpdated?.(getBooleanProp(d.data, 'auto_approve'));
    void deps.fetchLocationStatus?.();
    deps.onSchedulesSSE?.('config_updated', d);
  } else if (type === 'timers_updated' || type === 'watch_created' || type === 'watch_deleted') {
    deps.onSchedulesSSE?.(type, d);
  } else if (type === 'location_updated') {
    deps.onLocationUpdated?.(d.data || null);
  } else if (type === 'channels_updated') {
    void refreshChannelsNow();
    scheduleAllTopicsRefresh();
  } else if (type === 'digest_updated' || type === 'briefing_updated') {
    deps.onBriefingSSE?.(type, d);
    deps.onSessionsSSE?.(type, d);
  } else if (
    type === 'session_progress' ||
    type === 'session_owners_updated' ||
    type === 'attention_updated'
  ) {
    deps.onSessionsSSE?.(type, d);

    if (type !== 'session_progress') {
      deps.onBriefingSSE?.(type, d);
      scheduleAllTopicsRefresh();
    }
  }
}

export function buildMessagePatchFromData(msgID: number, data: JsonObject) {
  const patch: MessagePatchPayload = { id: msgID };

  if ('topic_id' in data) {
    patch.topic_id = getStringProp(data, 'topic_id');
  }

  if ('content' in data) {
    patch.content = getStringProp(data, 'content');
  }

  if (isJsonArray(data.widgets)) {
    patch.widgets = decodeChatWidgets(data.widgets);
  }

  return patch;
}

function decodeUntrustedEventRefs(raw: JsonObject) {
  const out: UntrustedEventRef[] = [];

  for (const item of getArrayProp(raw, 'untrusted_events')) {
    if (!isJsonObject(item)) {
      continue;
    }

    const source = getStringProp(item, 'source').trim();
    const type = getStringProp(item, 'type').trim();
    const actor = getStringProp(item, 'actor').trim();

    if (source && type) {
      out.push(actor ? { source, type, actor } : { source, type });
    }
  }

  return out.length > 0 ? out : undefined;
}

function decodeApprovalFromSSE(raw: JsonObject) {
  const id = getStringProp(raw, 'id');

  if (!id) {
    return null;
  }

  return {
    id,
    channel_id: optStr(raw, 'channel_id'),
    topic_id: optStr(raw, 'topic_id'),
    tool_name: optStr(raw, 'tool_name'),
    summary: optStr(raw, 'summary'),
    args_json: optStr(raw, 'args_json'),
    risk_level: optStr(raw, 'risk_level'),
    domain: optStr(raw, 'domain'),
    web_only: Boolean(raw.web_only),
    untrusted_turn: Boolean(raw.untrusted_turn),
    untrusted_events: decodeUntrustedEventRefs(raw),
    created_at: optStr(raw, 'created_at'),
    mcp_server: optStr(raw, 'mcp_server'),
    command: optStr(raw, 'command'),
    device: optStr(raw, 'device'),
    cwd: optStr(raw, 'cwd'),
    source_tool: optStr(raw, 'source_tool'),
    status: getStringProp(raw, 'status') || 'pending',
  } satisfies ApprovalRecord;
}

export function createChannelEventSyncCallbacks(
  s: ChatViewState,
  maps: ChatRuntimeMaps,
  syncSelectedModel: () => void,
  loadChannelData: () => Promise<void>,
  loadAllTopics: () => Promise<void>
) {
  let topicsRefreshTimer: ReturnType<typeof setTimeout> | null = null;
  let topicsRefreshSeq = 0;

  const refreshChannelTopicsOnly = async () => {
    const seq = ++topicsRefreshSeq;
    const ch = s.activeChannel;
    const sig = maps.routeAbort?.signal;

    try {
      const res = await api<{ topics?: TopicRecord[] }>(
        'GET',
        `/v1/assistant/topics?channel=${encodeURIComponent(ch)}&include_archived=1`,
        undefined,
        { signal: sig }
      );

      if (seq !== topicsRefreshSeq || sig?.aborted || s.activeChannel !== ch) {
        return;
      }

      syncChannelTopicsState(s, maps, ch, res.topics);
      syncSelectedModel();
    } catch {
      return;
    }
  };

  const pruneClosedTopicMessages = (topic: TopicRecord) => {
    const isClosed = topic.status === 'done' || topic.status === 'archived';

    if (!isClosed || s.focusedTopicID.trim() || s.activeChannel === 'events') {
      return;
    }

    s.lastLoadedMsgs = s.lastLoadedMsgs.filter((m) => m.topic_id !== topic.id);

    for (const [id, entry] of maps.recentMessageUpserts) {
      if (entry.msg.topic_id === topic.id) {
        maps.recentMessageUpserts.delete(id);
      }
    }
  };

  const scheduleTopicsRefresh = (topicObj?: TopicRecord | null) => {
    if (topicObj?.id) {
      const next = applyPendingModelPatches([topicObj], maps.pendingTopicModelPatch)[0];
      const existingIdx = s.channelTopics.findIndex((t) => t.id === next.id);

      const patchedList =
        existingIdx >= 0
          ? s.channelTopics.map((t, i) => (i === existingIdx ? { ...t, ...next } : t))
          : [next, ...s.channelTopics];

      s.channelTopics = reconcileKeyedArray(s.channelTopics, patchedList, (t) => t.id);

      if (s.allTopicsLoaded) {
        const merged = mergeChannelTopicsSnapshot(s.allTopics, s.activeChannel, s.channelTopics);
        s.allTopics = reconcileKeyedArray(s.allTopics, merged, (t) => t.id);
      }

      pruneClosedTopicMessages(next);
    }

    if (topicsRefreshTimer) {
      return;
    }

    topicsRefreshTimer = setTimeout(() => {
      topicsRefreshTimer = null;
      void refreshChannelTopicsOnly();
      void loadAllTopics();
    }, 120);
  };

  const refreshGrantsOnly = async () => {
    const ch = s.activeChannel;
    const qTopic = s.focusedTopicID ? `&topic_id=${encodeURIComponent(s.focusedTopicID)}` : '';
    const sig = maps.routeAbort?.signal;

    try {
      const msgRes = await api<ChannelMessagesPayload>(
        'GET',
        `/v1/assistant/messages?channel=${encodeURIComponent(ch)}&limit=1${qTopic}`,
        undefined,
        { signal: sig }
      );

      if (sig?.aborted || s.activeChannel !== ch) {
        return;
      }

      applyGrantsToState(s, msgRes);
    } catch {
      return;
    }
  };

  const onApprovalCreated = (raw: JsonObject) => {
    const apr = isJsonObject(raw) ? decodeApprovalFromSSE(raw) : null;

    if (!apr) {
      void loadChannelData();

      return;
    }

    const filtered = filterLoadedApprovals(
      [apr],
      s.activeChannel,
      s.focusedTopicID,
      maps.decidedApprovalIDs
    );

    if (filtered.length === 0) {
      return;
    }

    const idx = s.pendingApprovals.findIndex((a) => a.id === apr.id);

    const nextList =
      idx >= 0
        ? s.pendingApprovals.map((a, i) => (i === idx ? filtered[0] : a))
        : [...s.pendingApprovals, filtered[0]];

    s.pendingApprovals = reconcileKeyedArray(s.pendingApprovals, nextList, (a) => a.id);
  };

  return {
    onMessageCreated: (msg: ChatMessage, seq: number) => upsertLoadedMessage(s, maps, msg, seq),
    onMessageUpdated: (patch: MessagePatchPayload) => patchLoadedMessage(s, maps, patch),
    onTopicsUpdated: scheduleTopicsRefresh,
    onApprovalCreated,
    onGrantUpdated: () => {
      void refreshGrantsOnly();
    },
    onChannelReset: () => {
      for (const apr of s.pendingApprovals) {
        if (apr.id) {
          maps.decidedApprovalIDs.add(apr.id);
        }
      }

      trimApprovalSet(maps.decidedApprovalIDs);
      maps.inFlightApprovalIDs.clear();
      s.pendingApprovals = [];
      s.optimisticMsgs = [];
      maps.recentMessageUpserts.clear();
      maps.retryInfoByClientID.clear();
    },
    cleanup: () => {
      if (topicsRefreshTimer) {
        clearTimeout(topicsRefreshTimer);
        topicsRefreshTimer = null;
      }
    },
  };
}

export function maxRecentServerID(
  lastLoadedMsgs: readonly ChatMessage[],
  recentUpserts: ReadonlyMap<number, { msg: ChatMessage; seq: number }>
) {
  let maxID = lastLoadedMsgs.reduce((max, m) => (isNumber(m.id) && m.id > max ? m.id : max), 0);

  for (const cid of recentUpserts.keys()) {
    if (cid > maxID) {
      maxID = cid;
    }
  }

  return maxID;
}
