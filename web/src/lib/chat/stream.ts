import { api } from '../api';
import {
  getArrayProp,
  getBooleanProp,
  getNumberProp,
  getObjectProp,
  getStringProp,
  type JsonObject,
  readErrorMessage,
} from '../decode';
import { subscribeFleetSSE } from '../stores/appSse';
import { SSE_EVENT_TYPES } from '../stores/appTypes';
import { createStreamSSEHandler } from './streamEvents';
import { classifyStreamStatusDot, isPureRoutingRun } from './streamHeadline';
import {
  applyServerRunSnapshotToEntry,
  cancelFrame,
  createEmptyStreamEntry,
  decodeSSEPayload,
  isSilentRunVisibility,
  resolveActiveRunKey,
  snapshotEntry,
  streamKeyOf,
} from './streamRunState';
import type {
  ActiveRunState,
  ChatStreamController,
  ChatStreamControllerDeps,
  StreamApiFn,
  StreamEntry,
  StreamRuntimeState,
} from './streamTypes';

export {
  classifyStreamStatusDot,
  formatActivityHeadline,
  formatStreamTriggerInfo,
  isPureRoutingRun,
  shortModelName,
} from './streamHeadline';

export { mergeChatMessages, messageDOMKey, optimisticMatchesServerMessage } from './streamMerge';

export type {
  ActiveRunState,
  ActiveToolCall,
  ChatMessage,
  ChatStreamController,
  ChatStreamControllerDeps,
  ConfirmedMessageEntry,
  ConfirmedMessagesInput,
  MessagePatchPayload,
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

const STREAM_SSE_TYPES = ['status', ...SSE_EVENT_TYPES];

const defaultApi: StreamApiFn = (method, path, body, opts) =>
  api<JsonObject | null>(method, path, body, { signal: opts?.signal ?? undefined });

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
    listenWindow = true,
    getFocusedTopicID,
    isNearBottom = () => false,
    scrollMessagesToBottom = () => undefined,
    loadChannelData,
    refreshAllTopics = null,
    onChannelsUpdated,
    onStatusChange,
    onStreamsChange,
    onToast,
  } = deps;

  const callApi = injectedApi ?? defaultApi;
  const activeStreams = new Map<string, StreamEntry>();
  const endedRunIDs = new Set<string>();
  const silentRunIDs = new Set<string>();
  const timers = new Map<string, ReturnType<typeof setTimeout>>();

  const state: StreamRuntimeState = {
    lastStreamStatus: initialStreamStatus || 'connecting',
    lastSSESeq: null,
    queuedCount: 0,
  };

  let currentStatusInfo = classifyStreamStatusDot(state.lastStreamStatus);

  const clearTimer = (id: string) => {
    const t = timers.get(id);

    if (t) {
      clearTimeout(t);
      timers.delete(id);
    }
  };

  const setTimer = (id: string, delayMs: number, fn: () => void, replace = false) => {
    if (!replace && timers.has(id)) {
      return;
    }

    clearTimer(id);
    timers.set(
      id,
      setTimeout(() => {
        timers.delete(id);
        fn();
      }, delayMs)
    );
  };

  const clearTimersByPrefix = (prefix: string) => {
    for (const [id, t] of timers) {
      if (!prefix || id.startsWith(prefix)) {
        clearTimeout(t);
        timers.delete(id);
      }
    }
  };

  const getStreams = () =>
    Array.from(activeStreams.values(), (entry) => snapshotEntry(entry, getFocusedTopicID()));

  const getVisibleStreams = (focusedTopicID?: string) => {
    const focus = focusedTopicID ?? getFocusedTopicID();

    return Array.from(activeStreams.values(), (entry) => snapshotEntry(entry, focus)).filter(
      (snap) => snap.visible
    );
  };

  const emitStreams = () => {
    for (const entry of activeStreams.values()) {
      if (isPureRoutingRun(entry)) {
        setTimer(`r:${entry.key}`, 350, () => {
          const cur = activeStreams.get(entry.key);

          if (cur) {
            cur.routingRevealed = true;
            emitStreams();
          }
        });
      }
    }

    onStreamsChange?.(getStreams(), state.queuedCount);
  };

  const clearStreamEntry = (topicID: string) => {
    const key = streamKeyOf(topicID);
    clearTimer(`r:${key}`);
    clearTimer(`s:${key}`);

    const entry = activeStreams.get(key);

    if (entry) {
      cancelFrame(entry.raf);
      cancelFrame(entry.workRaf);
      entry.raf = null;
      entry.workRaf = null;
      activeStreams.delete(key);
    }

    emitStreams();
  };

  const clearAllStreams = () => {
    clearTimersByPrefix('r:');
    clearTimersByPrefix('s:');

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

  setStatus(state.lastStreamStatus);

  const refreshChannelsNow = async () => {
    try {
      const res = await callApi('GET', '/v1/assistant/channels', undefined, { signal });

      if (!signal?.aborted) {
        onChannelsUpdated?.(getArrayProp(res, 'channels'));
      }
    } catch {
      return;
    }
  };

  const addBoundedID = (set: Set<string>, id: string) => {
    if (!id) {
      return;
    }

    set.add(id);

    if (set.size > 200) {
      const oldest = set.values().next().value;

      if (oldest !== undefined) {
        set.delete(oldest);
      }
    }
  };

  const markRunEnded = (runKey: string) => addBoundedID(endedRunIDs, runKey);
  const markRunSilent = (runKey: string) => addBoundedID(silentRunIDs, runKey);

  const syncOneRun = (r: ActiveRunState, snapshotSeq: number, seen: Set<string>) => {
    const k = resolveActiveRunKey(r);

    if (!k || endedRunIDs.has(k) || isSilentRunVisibility(r.visibility)) {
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
    const seen = new Set<string>();

    for (const r of runsList ?? []) {
      syncOneRun(r, snapshotSeq, seen);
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
    setTimer(
      `s:${key}`,
      2500,
      () => {
        if ((key && activeStreams.has(key)) || (!key && activeStreams.size > 0)) {
          void loadChannelData();
        }
      },
      true
    );
  };

  const finishCancel = (res: JsonObject | null, entryKey: string | null, cancelTopicID: string) => {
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

      finishCancel(res, entry ? key : null, cancelTopicID);
    } catch (err) {
      markStopping(targetKey, false);
      onToast?.(readErrorMessage(err), 'error');
    }
  };

  const handleSSE = createStreamSSEHandler({
    deps,
    state,
    activeStreams,
    endedRunIDs,
    silentRunIDs,
    clearRevealTimer: (key) => clearTimer(`r:${key}`),
    scheduleGapResync: () => setTimer('d:gap', 150, () => void loadChannelData()),
    markRunEnded,
    markRunSilent,
    setStatus,
    emitStreams,
    ensureStreamEntry,
    clearStreamEntry,
    clearAllStreams,
    refreshChannelsNow,
    scheduleChannelAttentionRefresh: () =>
      setTimer('d:channels', 400, () => void refreshChannelsNow()),
    scheduleAllTopicsRefresh: () => {
      if (refreshAllTopics) {
        setTimer('d:topics', 300, () => void refreshAllTopics());
      }
    },
    isNearBottom,
    scrollMessagesToBottom,
  });

  const onFleetOnline = () => {
    void loadChannelData();
    void refreshChannelsNow();
    void refreshAllTopics?.();
  };

  let unbindSSE: (() => void) | null = null;

  if (listenWindow && typeof window !== 'undefined') {
    unbindSSE = subscribeFleetSSE(STREAM_SSE_TYPES, (detail) => {
      handleSSE({
        type: getStringProp(detail, 'type'),
        payload: decodeSSEPayload(getObjectProp(detail, 'payload')),
      });
    });
    window.addEventListener('fleet-online', onFleetOnline);
  }

  return {
    handleSSE,
    syncServerActiveRuns,
    getStreams,
    getVisibleStreams,
    getQueuedCount: () => state.queuedCount,
    setQueuedCount: (n: number) => {
      state.queuedCount = n || 0;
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
      clearTimersByPrefix('');
      clearAllStreams();
      unbindSSE?.();

      if (listenWindow && typeof window !== 'undefined') {
        window.removeEventListener('fleet-online', onFleetOnline);
      }
    },
  } satisfies ChatStreamController;
}
