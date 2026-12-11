import {
  getArrayProp,
  getBooleanProp,
  getNumberProp,
  type JsonObject,
  readErrorMessage,
} from '../decode';
import { createStreamSSEHandler } from './streamEvents';
import {
  classifyStreamStatusDot,
  formatActivityHeadline,
  formatStreamHeadPhase,
  isPureRoutingRun,
  shortModelName,
} from './streamHeadline';
import {
  mergeChatMessages,
  messageDOMKey,
  messageRenderKey,
  optimisticMatchesServerMessage,
  reconcileMessageNodes,
} from './streamMerge';
import {
  applyServerRunSnapshotToEntry,
  cancelFrame,
  createEmptyStreamEntry,
  createFetchApi,
  resolveActiveRunKey,
  snapshotEntry,
  streamKeyOf,
} from './streamRunState';
import type {
  ActiveRunState,
  ActiveToolCall,
  ChatMessage,
  ChatStreamController,
  ChatStreamControllerDeps,
  ConfirmedMessageEntry,
  ConfirmedMessagesInput,
  MessagePatchPayload,
  MessageRenderKeyOptions,
  ReconcileContainer,
  ReconcileEntry,
  ReconcileNode,
  SSEEventDetail,
  SSEEventPayload,
  StreamApiFn,
  StreamEntry,
  StreamEntrySnapshot,
  StreamFrameHandle,
  StreamStatusClassification,
  StreamStep,
  ToastLevel,
} from './streamTypes';

export {
  type ActiveRunState,
  type ActiveToolCall,
  type ChatMessage,
  type ChatStreamController,
  type ChatStreamControllerDeps,
  type ConfirmedMessageEntry,
  type ConfirmedMessagesInput,
  classifyStreamStatusDot,
  formatActivityHeadline,
  formatStreamHeadPhase,
  isPureRoutingRun,
  type MessagePatchPayload,
  type MessageRenderKeyOptions,
  mergeChatMessages,
  messageDOMKey,
  messageRenderKey,
  optimisticMatchesServerMessage,
  type ReconcileContainer,
  type ReconcileEntry,
  type ReconcileNode,
  reconcileMessageNodes,
  type SSEEventDetail,
  type SSEEventPayload,
  type StreamApiFn,
  type StreamEntry,
  type StreamEntrySnapshot,
  type StreamFrameHandle,
  type StreamStatusClassification,
  type StreamStep,
  shortModelName,
  type ToastLevel,
};

function isArrayOf<T>(value: readonly T[] | null | undefined): value is readonly T[] {
  return Array.isArray(value);
}

function noop() {
  return undefined;
}

/**
 * Pure callback-driven controller managing SSE subscription, reconnection reloads,
 * live active streams, routing reveal timers, and cancel safety timeouts.
 */
export function createChatStreamController(deps: ChatStreamControllerDeps) {
  const {
    signal = null,
    activeChannel,
    initialStreamStatus = 'connecting',
    api: injectedApi,
    fetchFn = typeof fetch !== 'undefined' ? fetch.bind(globalThis) : undefined,
    listenWindow = true,
    getFocusedTopicID,
    isNearBottom = () => false,
    scrollMessagesToBottom = noop,
    loadChannelData,
    refreshAllTopics = null,
    onChannelsUpdated,
    onStatusChange,
    onStreamsChange,
    onToast,
  } = deps;

  const callApi: StreamApiFn =
    injectedApi ||
    (fetchFn
      ? createFetchApi(fetchFn)
      : () => Promise.reject(new Error('No fetch or api implementation provided')));

  const activeStreams = new Map<string, StreamEntry>();
  const endedRunIDs = new Set<string>();
  const routingRevealTimers = new Map<string, ReturnType<typeof setTimeout>>();
  const safetyCancelTimers = new Map<string, ReturnType<typeof setTimeout>>();
  let queuedCount = 0;
  let channelAttentionTimer: ReturnType<typeof setTimeout> | null = null;
  let allTopicsTimer: ReturnType<typeof setTimeout> | null = null;
  let gapResyncTimer: ReturnType<typeof setTimeout> | null = null;
  let lastSSESeq: number | null = null;
  let lastStreamStatus = initialStreamStatus || 'connecting';
  let currentStatusInfo = classifyStreamStatusDot(lastStreamStatus);

  const getStreams = () => {
    const focus = getFocusedTopicID();

    return Array.from(activeStreams.values()).map((entry) => snapshotEntry(entry, focus));
  };

  const getVisibleStreams = (focusedTopicID?: string) => {
    const focus = focusedTopicID !== undefined ? focusedTopicID : getFocusedTopicID();

    return Array.from(activeStreams.values())
      .map((entry) => snapshotEntry(entry, focus))
      .filter((snap) => snap.visible);
  };

  const scheduleRoutingRevealIfNeeded = (entry: StreamEntry) => {
    if (!isPureRoutingRun(entry) || routingRevealTimers.has(entry.key)) {
      return;
    }

    const timer = setTimeout(() => {
      routingRevealTimers.delete(entry.key);
      const cur = activeStreams.get(entry.key);

      if (cur) {
        cur.routingRevealed = true;
        emitStreams();
      }
    }, 350);

    routingRevealTimers.set(entry.key, timer);
  };

  const emitStreams = () => {
    for (const entry of activeStreams.values()) {
      scheduleRoutingRevealIfNeeded(entry);
    }

    onStreamsChange?.(getStreams(), queuedCount);
  };

  const clearTopicTimers = (key: string) => {
    const rt = routingRevealTimers.get(key);

    if (rt) {
      clearTimeout(rt);
      routingRevealTimers.delete(key);
    }

    const st = safetyCancelTimers.get(key);

    if (st) {
      clearTimeout(st);
      safetyCancelTimers.delete(key);
    }
  };

  const clearStreamEntry = (topicID: string) => {
    const key = streamKeyOf(topicID);
    clearTopicTimers(key);

    const entry = activeStreams.get(key);

    if (!entry) {
      emitStreams();

      return;
    }

    cancelFrame(entry.raf);
    entry.raf = null;
    cancelFrame(entry.workRaf);
    entry.workRaf = null;
    activeStreams.delete(key);
    emitStreams();
  };

  const clearAllStreams = () => {
    for (const t of routingRevealTimers.values()) {
      clearTimeout(t);
    }

    routingRevealTimers.clear();

    for (const t of safetyCancelTimers.values()) {
      clearTimeout(t);
    }

    safetyCancelTimers.clear();

    for (const entry of activeStreams.values()) {
      cancelFrame(entry.raf);
      cancelFrame(entry.workRaf);
    }

    activeStreams.clear();
    emitStreams();
  };

  const ensureStreamEntry = (topicID: string) => {
    const key = streamKeyOf(topicID);
    const existing = activeStreams.get(key);

    if (existing) {
      return existing;
    }

    const entry = createEmptyStreamEntry(key);
    activeStreams.set(key, entry);

    return entry;
  };

  const setStatus = (txt: string) => {
    currentStatusInfo = classifyStreamStatusDot(txt);
    onStatusChange?.(txt || 'connecting', currentStatusInfo);

    return currentStatusInfo;
  };

  setStatus(lastStreamStatus);

  const refreshChannelsNow = async () => {
    try {
      const res = await callApi('GET', '/v1/assistant/channels', undefined, { signal });

      if (signal?.aborted) {
        return;
      }

      onChannelsUpdated?.(getArrayProp(res, 'channels'));
    } catch {
      return;
    }
  };

  const scheduleChannelAttentionRefresh = () => {
    if (channelAttentionTimer) {
      return;
    }

    channelAttentionTimer = setTimeout(() => {
      channelAttentionTimer = null;
      void refreshChannelsNow();
    }, 400);
  };

  const scheduleAllTopicsRefresh = () => {
    if (!refreshAllTopics || allTopicsTimer) {
      return;
    }

    allTopicsTimer = setTimeout(() => {
      allTopicsTimer = null;
      void refreshAllTopics();
    }, 300);
  };

  const scheduleGapResync = () => {
    if (gapResyncTimer) {
      return;
    }

    gapResyncTimer = setTimeout(() => {
      gapResyncTimer = null;
      void loadChannelData();
    }, 150);
  };

  const markRunEnded = (runKey: string) => {
    if (!runKey) {
      return;
    }

    endedRunIDs.add(runKey);

    while (endedRunIDs.size > 200) {
      const oldest = endedRunIDs.values().next().value;

      if (oldest === undefined) {
        break;
      }

      endedRunIDs.delete(oldest);
    }
  };

  const syncSingleServerRun = (r: ActiveRunState, snapshotSeq: number, seen: Set<string>) => {
    const k = resolveActiveRunKey(r);

    if (!k || endedRunIDs.has(k)) {
      return;
    }

    seen.add(k);
    const existing = activeStreams.get(k);

    if (existing && snapshotSeq > 0 && existing.lastSeq > snapshotSeq) {
      return;
    }

    applyServerRunSnapshotToEntry(ensureStreamEntry(k), r, snapshotSeq);
  };

  const syncServerActiveRuns = (
    runsList: readonly ActiveRunState[] | null | undefined,
    snapshotSeq: number = 0
  ) => {
    const list = isArrayOf(runsList) ? runsList : [];
    const seen = new Set<string>();

    for (const r of list) {
      syncSingleServerRun(r, snapshotSeq, seen);
    }

    for (const [k, entry] of Array.from(activeStreams.entries())) {
      const keepNewer = snapshotSeq > 0 && entry.lastSeq > snapshotSeq;

      if (!(seen.has(k) || keepNewer)) {
        clearStreamEntry(k);
      }
    }

    emitStreams();
  };

  const markStopping = (key: string, val: boolean) => {
    if (key) {
      const cur = activeStreams.get(key);

      if (cur) {
        cur.run.stopping = val;
      }
    } else {
      for (const cur of activeStreams.values()) {
        cur.run.stopping = val;
      }
    }

    emitStreams();
  };

  const scheduleSafetyCancelReload = (key: string) => {
    onToast?.('Stopping run…', 'info');
    const prevTimer = safetyCancelTimers.get(key);

    if (prevTimer) {
      clearTimeout(prevTimer);
    }

    const safety = setTimeout(() => {
      safetyCancelTimers.delete(key);

      if ((key && activeStreams.has(key)) || (!key && activeStreams.size > 0)) {
        void loadChannelData();
      }
    }, 2500);

    safetyCancelTimers.set(key, safety);
  };

  const finishCancelResponse = (
    res: JsonObject | null,
    entryKey: string | null,
    cancelTopicID: string
  ) => {
    if (getBooleanProp(res, 'cancelled_run') || getNumberProp(res, 'cancelled_queued', 0) > 0) {
      scheduleSafetyCancelReload(entryKey ?? cancelTopicID);

      return;
    }

    if (entryKey) {
      clearStreamEntry(entryKey);
    } else if (!cancelTopicID) {
      clearAllStreams();
    }

    onToast?.('Run already finished', 'info');
    void loadChannelData();
  };

  const cancelStreamRun = async (runKeyOrTopicID: string, explicitTopicID?: string) => {
    const key = streamKeyOf(runKeyOrTopicID);
    const entry = key ? activeStreams.get(key) : undefined;

    const cancelTopicID =
      explicitTopicID !== undefined
        ? streamKeyOf(explicitTopicID)
        : streamKeyOf(entry?.run.topic_id) || key;

    const targetKey = entry ? key : '';

    markStopping(targetKey, true);

    try {
      const res = await callApi(
        'POST',
        `/v1/assistant/channels/${encodeURIComponent(activeChannel)}/cancel`,
        { topic_id: cancelTopicID, clear_queued: false },
        { signal }
      );

      finishCancelResponse(res, entry ? key : null, cancelTopicID);
    } catch (err) {
      markStopping(targetKey, false);
      onToast?.(readErrorMessage(err), 'error');
    }
  };

  const handleSSE = createStreamSSEHandler({
    deps,
    activeStreams,
    endedRunIDs,
    routingRevealTimers,
    getLastStreamStatus: () => lastStreamStatus,
    setLastStreamStatus: (s) => {
      lastStreamStatus = s;
    },
    getLastSSESeq: () => lastSSESeq,
    setLastSSESeq: (seq) => {
      lastSSESeq = seq;
    },
    scheduleGapResync,
    markRunEnded,
    setStatus,
    emitStreams,
    ensureStreamEntry,
    clearStreamEntry,
    clearAllStreams,
    refreshChannelsNow,
    scheduleChannelAttentionRefresh,
    scheduleAllTopicsRefresh,
    isNearBottom,
    scrollMessagesToBottom,
    adjustQueuedCount: (delta: number) => {
      queuedCount = Math.max(0, queuedCount + delta);
    },
  });

  const onFleetSSEEvent = (ev: Event) => {
    handleSSE(ev);
  };

  const onFleetOnline = () => {
    void loadChannelData();
    void refreshChannelsNow();
    void refreshAllTopics?.();
  };

  if (listenWindow && typeof window !== 'undefined') {
    window.addEventListener('fleet-sse', onFleetSSEEvent);
    window.addEventListener('fleet-online', onFleetOnline);
  }

  return {
    handleSSE,
    syncServerActiveRuns,
    getStreams,
    getVisibleStreams,
    getQueuedCount: () => queuedCount,
    setQueuedCount: (n: number) => {
      queuedCount = n || 0;
      emitStreams();
    },
    getStatus: () => currentStatusInfo,
    setStatus,
    toggleWorkOpen: (topicID: string, open: boolean) => {
      const entry = activeStreams.get(streamKeyOf(topicID));

      if (entry) {
        entry.userToggledWork = open;
        emitStreams();
      }
    },
    toggleToolOpen: (topicID: string, stepKey: string, open: boolean) => {
      const entry = activeStreams.get(streamKeyOf(topicID));

      if (entry) {
        if (open) {
          entry.openToolIDs.add(stepKey);
        } else {
          entry.openToolIDs.delete(stepKey);
        }

        emitStreams();
      }
    },
    clearAllStreams,
    clearStreamEntry,
    cancelStreamRun,
    refreshChannelsNow,
    destroy: () => {
      if (channelAttentionTimer) {
        clearTimeout(channelAttentionTimer);
        channelAttentionTimer = null;
      }

      if (allTopicsTimer) {
        clearTimeout(allTopicsTimer);
        allTopicsTimer = null;
      }

      if (gapResyncTimer) {
        clearTimeout(gapResyncTimer);
        gapResyncTimer = null;
      }

      clearAllStreams();

      if (listenWindow && typeof window !== 'undefined') {
        window.removeEventListener('fleet-sse', onFleetSSEEvent);
        window.removeEventListener('fleet-online', onFleetOnline);
      }
    },
  } satisfies ChatStreamController;
}
