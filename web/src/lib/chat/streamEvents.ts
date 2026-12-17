import {
  getNumberProp,
  getStringProp,
  isJsonObject,
  isNumber,
  readErrorMessage,
  readJsonObject,
  toJsonValue,
} from '../decode';
import { buildMessagePatchFromData, dispatchStreamMetadataSSE } from './messageSync';
import {
  applyRoundToEntry,
  applyServerRunSnapshotToEntry,
  applySteerToEntry,
  applyToolDoneToEntry,
  applyToolStartToEntry,
  cancelFrame,
  decodeActiveRunFromData,
  decodeStreamChatMessage,
  decodeTopicFromData,
  extractSSEDetail,
  readDataIDString,
  resolvePayloadTopicID,
  resolveRunKey,
  scheduleFrame,
} from './streamRunState';
import type {
  ChatStreamControllerDeps,
  SSEEventDetail,
  SSEEventPayload,
  StreamEntry,
  StreamStatusClassification,
} from './streamTypes';

export interface StreamEventContext {
  deps: ChatStreamControllerDeps;
  activeStreams: Map<string, StreamEntry>;
  endedRunIDs: Set<string>;
  routingRevealTimers: Map<string, ReturnType<typeof setTimeout>>;
  getLastStreamStatus: () => string;
  setLastStreamStatus: (status: string) => void;
  getLastSSESeq: () => number | null;
  setLastSSESeq: (seq: number | null) => void;
  scheduleGapResync: () => void;
  markRunEnded: (runKey: string) => void;
  setStatus: (txt: string) => StreamStatusClassification;
  emitStreams: () => void;
  ensureStreamEntry: (runKey: string) => StreamEntry;
  clearStreamEntry: (runKey: string) => void;
  clearAllStreams: () => void;
  refreshChannelsNow: () => Promise<void>;
  scheduleChannelAttentionRefresh: () => void;
  scheduleAllTopicsRefresh: () => void;
  isNearBottom: () => boolean;
  scrollMessagesToBottom: () => void;
  adjustQueuedCount?: (delta: number) => void;
}

function clearRevealTimer(
  routingRevealTimers: Map<string, ReturnType<typeof setTimeout>>,
  key: string
) {
  const rt = routingRevealTimers.get(key);

  if (rt) {
    clearTimeout(rt);
    routingRevealTimers.delete(key);
  }
}

export function createStreamSSEHandler(ctx: StreamEventContext) {
  const {
    deps,
    activeStreams,
    endedRunIDs,
    routingRevealTimers,
    getLastStreamStatus,
    setLastStreamStatus,
    getLastSSESeq,
    setLastSSESeq,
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
    adjustQueuedCount,
  } = ctx;

  const {
    activeChannel,
    loadChannelData,
    refreshAllTopics = null,
    fetchLocationStatus,
    onLocationUpdated,
    onAutoApproveUpdated,
    onToast,
    onSessionsSSE,
    onSchedulesSSE,
    onBriefingSSE,
    onDismissPendingApproval,
    onApprovalCreated,
    onMessageCreated,
    onMessageUpdated,
    onTopicsUpdated,
    onGrantUpdated,
    onChannelReset,
  } = deps;

  const handleReadyEvent = (d: SSEEventPayload) => {
    const prev = getLastStreamStatus();

    const wasDisconnected =
      Boolean(d.reconnected) ||
      prev === 'reconnecting' ||
      prev === 'disconnected' ||
      prev === 'offline';

    setLastStreamStatus('live');
    setStatus('live');

    if (isNumber(d.seq) && d.seq > 0) {
      setLastSSESeq(d.seq);
    }

    if (wasDisconnected) {
      onSessionsSSE?.('resync', d);
      void loadChannelData();
      void refreshChannelsNow();
      void refreshAllTopics?.();
    }

    onSchedulesSSE?.('ready', d);
    onBriefingSSE?.('ready', d);
  };

  const trackSSESeq = (type: string, d: SSEEventPayload) => {
    const seq = isNumber(d.seq) && d.seq > 0 ? d.seq : 0;

    if (seq <= 0) {
      return 0;
    }

    const prevSeq = getLastSSESeq();

    if (type !== 'ready' && prevSeq !== null && seq > prevSeq + 1) {
      scheduleGapResync();
      onSessionsSSE?.('resync', d);
    }

    if (prevSeq === null || seq > prevSeq) {
      setLastSSESeq(seq);
    }

    return seq;
  };

  const handleRunStartedOrUpdated = (type: string, d: SSEEventPayload, seq: number) => {
    if (d.channel_id !== activeChannel) {
      scheduleAllTopicsRefresh();

      return;
    }

    const runKey = resolveRunKey(d);
    const tid = resolvePayloadTopicID(d);

    if (!runKey) {
      return;
    }

    if (type === 'run.started') {
      endedRunIDs.delete(runKey);
    } else if (endedRunIDs.has(runKey)) {
      return;
    }

    const existing = activeStreams.get(runKey);
    const entry = ensureStreamEntry(runKey);

    if (type === 'run.started' && !existing) {
      cancelFrame(entry.raf);
      entry.raf = null;
      clearRevealTimer(routingRevealTimers, runKey);
    }

    const snapshot = decodeActiveRunFromData(runKey, tid, d.data);

    if (!applyServerRunSnapshotToEntry(entry, snapshot, seq)) {
      return;
    }

    emitStreams();

    if (isNearBottom()) {
      scrollMessagesToBottom();
    }
  };

  const scheduleWorkOrTextFrame = (entry: StreamEntry, isReasoning: boolean) => {
    const curFrame = isReasoning ? entry.workRaf : entry.raf;

    if (curFrame) {
      return;
    }

    const handle = scheduleFrame(() => {
      if (isReasoning) {
        entry.workRaf = null;
      } else {
        entry.raf = null;
      }

      const nearBottom = isNearBottom();
      emitStreams();

      if (nearBottom) {
        scrollMessagesToBottom();
      }
    });

    if (isReasoning) {
      entry.workRaf = handle;
    } else {
      entry.raf = handle;
    }
  };

  const handleRunToolStart = (runKey: string, d: SSEEventPayload, seq: number) => {
    const entry = ensureStreamEntry(runKey);

    if (!entry.run.topic_id) {
      entry.run.topic_id = resolvePayloadTopicID(d);
    }

    entry.routingRevealed = true;
    entry.lastSeq = Math.max(entry.lastSeq, seq);
    applyToolStartToEntry(entry, d.data);
    const nearBottom = isNearBottom();
    emitStreams();

    if (nearBottom) {
      scrollMessagesToBottom();
    }
  };

  const handleRunTool = (d: SSEEventPayload, seq: number) => {
    if (d.channel_id !== activeChannel) {
      return;
    }

    const runKey = resolveRunKey(d);

    if (!runKey || endedRunIDs.has(runKey)) {
      return;
    }

    if (getStringProp(d.data, 'state') === 'start') {
      handleRunToolStart(runKey, d, seq);

      return;
    }

    const entry = activeStreams.get(runKey);

    if (!entry) {
      return;
    }

    entry.lastSeq = Math.max(entry.lastSeq, seq);
    applyToolDoneToEntry(entry, d.data);
    const nearBottom = isNearBottom();
    emitStreams();

    if (nearBottom) {
      scrollMessagesToBottom();
    }
  };

  const applyReasoningDelta = (entry: StreamEntry, delta: string) => {
    entry.reasoning += delta;

    if (!entry.run.has_text) {
      entry.run.phase = 'thinking';
    }

    scheduleWorkOrTextFrame(entry, true);
  };

  const applyTextDelta = (entry: StreamEntry, delta: string) => {
    const hadText = Boolean(entry.run.has_text);
    entry.text += delta;

    if (entry.text.trim().length > 0) {
      entry.run.phase = 'streaming';
      entry.run.has_text = true;
    }

    if (!hadText && entry.run.has_text) {
      emitStreams();
    }

    scheduleWorkOrTextFrame(entry, false);
  };

  const handleRunDelta = (d: SSEEventPayload, seq: number) => {
    if (d.channel_id !== activeChannel) {
      return;
    }

    const runKey = resolveRunKey(d);

    if (!runKey || endedRunIDs.has(runKey)) {
      return;
    }

    const entry = ensureStreamEntry(runKey);
    entry.run.topic_id = entry.run.topic_id || resolvePayloadTopicID(d);
    entry.routingRevealed = true;
    entry.lastSeq = Math.max(entry.lastSeq, seq);

    const delta = getStringProp(d.data, 'delta');

    if (getStringProp(d.data, 'kind', 'text') === 'reasoning') {
      applyReasoningDelta(entry, delta);
    } else {
      applyTextDelta(entry, delta);
    }
  };

  const handleRunRound = (d: SSEEventPayload, seq: number) => {
    const runKey = d.channel_id === activeChannel ? resolveRunKey(d) : '';
    const entry = runKey ? activeStreams.get(runKey) : undefined;

    if (!entry) {
      return;
    }

    applyRoundToEntry(entry, d.data, seq);
    emitStreams();
  };

  const handleRunSteered = (d: SSEEventPayload, seq: number) => {
    if (d.channel_id !== activeChannel) {
      return;
    }

    adjustQueuedCount?.(-(getNumberProp(d.data, 'count', 1) || 1));
    const runKey = resolveRunKey(d);
    const entry = runKey ? activeStreams.get(runKey) : undefined;

    if (entry) {
      applySteerToEntry(entry, d.data, seq);
    }

    emitStreams();
  };

  const handleRunEnded = (d: SSEEventPayload, seq: number) => {
    if (d.channel_id !== activeChannel) {
      scheduleAllTopicsRefresh();

      return;
    }

    const runKey = resolveRunKey(d);

    if (runKey) {
      markRunEnded(runKey);
    }

    const status = getStringProp(d.data, 'status');
    const nearBottom = isNearBottom();
    const msg = decodeStreamChatMessage(d.data?.message);

    if (msg) {
      onMessageCreated?.(msg, seq);
    }

    if (runKey) {
      clearStreamEntry(runKey);
    }

    const errMsg = status === 'error' ? readErrorMessage(d.data?.error, '') : '';

    if (errMsg) {
      onToast?.(errMsg, 'error');
    }

    if (msg && nearBottom) {
      scrollMessagesToBottom();
    }
  };

  const handleMessageCreatedEvent = (d: SSEEventPayload, seq: number) => {
    if (d.channel_id !== activeChannel) {
      return;
    }

    const msg = decodeStreamChatMessage(d.data);

    if (msg && onMessageCreated) {
      const nearBottom = isNearBottom();
      onMessageCreated(msg, seq);

      if (nearBottom) {
        scrollMessagesToBottom();
      }

      return;
    }

    void loadChannelData();
  };

  const handleMessageUpdatedEvent = (d: SSEEventPayload) => {
    if (d.channel_id !== activeChannel || !isJsonObject(d.data)) {
      return;
    }

    const msgID = getNumberProp(d.data, 'id', 0);

    if (msgID > 0 && onMessageUpdated?.(buildMessagePatchFromData(msgID, d.data))) {
      return;
    }

    void loadChannelData();
  };

  const handleTopicsUpdatedEvent = (d: SSEEventPayload) => {
    scheduleChannelAttentionRefresh();

    if (d.channel_id === activeChannel) {
      const topicObj = decodeTopicFromData(d.data);

      if (onTopicsUpdated) {
        onTopicsUpdated(topicObj);
      } else {
        void loadChannelData();
      }
    } else {
      scheduleAllTopicsRefresh();
    }
  };

  const handleApprovalSSE = (type: string, d: SSEEventPayload) => {
    scheduleChannelAttentionRefresh();

    if (type === 'approval_decided') {
      const decidedID = readDataIDString(d.data);
      const dismissedLocally = Boolean(decidedID && onDismissPendingApproval?.(decidedID));

      if (d.channel_id !== activeChannel && !dismissedLocally) {
        scheduleAllTopicsRefresh();
      }

      return;
    }

    if (d.channel_id !== activeChannel) {
      scheduleAllTopicsRefresh();

      return;
    }

    if (isJsonObject(d.data) && onApprovalCreated) {
      onApprovalCreated(readJsonObject(toJsonValue(d.data)) ?? {});
    } else {
      void loadChannelData();
    }
  };

  const dispatchChannelSSE = (type: string, d: SSEEventPayload, seq: number) => {
    switch (type) {
      case 'run.started':
      case 'run.updated':
        handleRunStartedOrUpdated(type, d, seq);

        return true;
      case 'run.tool':
        handleRunTool(d, seq);

        return true;
      case 'run.delta':
        handleRunDelta(d, seq);

        return true;
      case 'run.round':
        handleRunRound(d, seq);

        return true;
      case 'run.steered':
        handleRunSteered(d, seq);

        return true;
      case 'run.ended':
        handleRunEnded(d, seq);

        return true;
      case 'message.created':
        handleMessageCreatedEvent(d, seq);

        return true;
      case 'message.updated':
        handleMessageUpdatedEvent(d);

        return true;
      case 'messages.invalidate':
        if (d.channel_id === activeChannel) {
          void loadChannelData();
        }

        return true;
      default:
        return false;
    }
  };

  const dispatchNonRunChannelSSE = (type: string, d: SSEEventPayload) => {
    switch (type) {
      case 'topics_updated':
        handleTopicsUpdatedEvent(d);
        onBriefingSSE?.(type, d);

        return true;
      case 'approval':
      case 'approval_decided':
        handleApprovalSSE(type, d);

        return true;
      case 'grant_updated':
        if (d.channel_id === activeChannel) {
          if (onGrantUpdated) {
            onGrantUpdated();
          } else {
            void loadChannelData();
          }
        }

        return true;
      case 'channel_reset':
        if (d.channel_id === activeChannel) {
          clearAllStreams();
          onChannelReset?.();
          void loadChannelData();
        } else {
          scheduleAllTopicsRefresh();
        }

        return true;
      default:
        return false;
    }
  };

  return (evOrDetail: CustomEvent<SSEEventDetail> | SSEEventDetail) => {
    const detail = extractSSEDetail(evOrDetail);
    const type = detail.type || '';
    const d: SSEEventPayload = detail.payload || {};
    const seq = trackSSESeq(type, d);

    if (type === 'status') {
      setLastStreamStatus(d.status || 'live');
      setStatus(d.status || 'live');

      return;
    }

    if (type === 'ready') {
      handleReadyEvent(d);

      return;
    }

    if (dispatchChannelSSE(type, d, seq) || dispatchNonRunChannelSSE(type, d)) {
      return;
    }

    dispatchStreamMetadataSSE(
      type,
      d,
      {
        fetchLocationStatus,
        onLocationUpdated,
        onAutoApproveUpdated,
        onSessionsSSE,
        onSchedulesSSE,
        onBriefingSSE,
      },
      refreshChannelsNow,
      scheduleAllTopicsRefresh
    );
  };
}
