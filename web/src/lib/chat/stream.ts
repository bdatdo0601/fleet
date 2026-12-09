import { getArrayProp, getBooleanProp, getNumberProp, readErrorMessage } from '../decode';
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
  reconcileMessageNodes,
} from './streamMerge';
import {
  cancelFrame,
  createEmptyStreamEntry,
  createFetchApi,
  mergeServerRunIntoEntry,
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
  type MessageRenderKeyOptions,
  mergeChatMessages,
  messageDOMKey,
  messageRenderKey,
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
  const routingRevealTimers = new Map<string, ReturnType<typeof setTimeout>>();
  const safetyCancelTimers = new Map<string, ReturnType<typeof setTimeout>>();
  let queuedCount = 0;
  let channelAttentionTimer: ReturnType<typeof setTimeout> | null = null;
  let allTopicsTimer: ReturnType<typeof setTimeout> | null = null;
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

  const syncServerActiveRuns = (runsList: readonly ActiveRunState[] | null | undefined) => {
    const list = isArrayOf(runsList) ? runsList : [];
    const seen = new Set<string>();

    for (const r of list) {
      const k = streamKeyOf(r.topic_id);
      seen.add(k);
      mergeServerRunIntoEntry(ensureStreamEntry(k), r);
    }

    for (const k of Array.from(activeStreams.keys())) {
      if (!(seen.has(k) || activeStreams.get(k)?.completing)) {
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

  const cancelStreamRun = async (topicID: string) => {
    const key = streamKeyOf(topicID);
    markStopping(key, true);

    try {
      const res = await callApi(
        'POST',
        `/v1/assistant/channels/${encodeURIComponent(activeChannel)}/cancel`,
        { topic_id: key, clear_queued: false },
        { signal }
      );

      if (getBooleanProp(res, 'cancelled_run') || getNumberProp(res, 'cancelled_queued', 0) > 0) {
        scheduleSafetyCancelReload(key);

        return;
      }

      if (key) {
        clearStreamEntry(key);
      } else {
        clearAllStreams();
      }

      onToast?.('Run already finished', 'info');
      void loadChannelData();
    } catch (err) {
      markStopping(key, false);
      onToast?.(readErrorMessage(err), 'error');
    }
  };

  const handleSSE = createStreamSSEHandler({
    deps,
    activeStreams,
    routingRevealTimers,
    getLastStreamStatus: () => lastStreamStatus,
    setLastStreamStatus: (s) => {
      lastStreamStatus = s;
    },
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

      clearAllStreams();

      if (listenWindow && typeof window !== 'undefined') {
        window.removeEventListener('fleet-sse', onFleetSSEEvent);
        window.removeEventListener('fleet-online', onFleetOnline);
      }
    },
  } satisfies ChatStreamController;
}
