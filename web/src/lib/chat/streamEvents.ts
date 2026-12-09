import { getBooleanProp, getStringProp, isJsonArray, readErrorMessage } from '../decode';
import {
  applyToolDoneToEntry,
  applyToolStartToEntry,
  buildRunStartState,
  cancelFrame,
  extractSSEDetail,
  readDataIDString,
  resolvePayloadTopicID,
  scheduleFrame,
  streamKeyOf,
} from './streamRunState';
import type {
  ChatStreamControllerDeps,
  SSEEventDetail,
  SSEEventPayload,
  StreamEntry,
  StreamStatusClassification,
} from './streamTypes';
import { decodeChatWidgets, extractUpdatedWidgetMessageID } from './widgetActionState';

export interface StreamEventContext {
  deps: ChatStreamControllerDeps;
  activeStreams: Map<string, StreamEntry>;
  routingRevealTimers: Map<string, ReturnType<typeof setTimeout>>;
  getLastStreamStatus: () => string;
  setLastStreamStatus: (status: string) => void;
  setStatus: (txt: string) => StreamStatusClassification;
  emitStreams: () => void;
  ensureStreamEntry: (topicID: string) => StreamEntry;
  clearStreamEntry: (topicID: string) => void;
  clearAllStreams: () => void;
  refreshChannelsNow: () => Promise<void>;
  scheduleChannelAttentionRefresh: () => void;
  scheduleAllTopicsRefresh: () => void;
  isNearBottom: () => boolean;
  scrollMessagesToBottom: () => void;
}

export function createStreamSSEHandler(ctx: StreamEventContext) {
  const {
    deps,
    activeStreams,
    routingRevealTimers,
    getLastStreamStatus,
    setLastStreamStatus,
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
    onDismissPendingApproval,
    onMessageUpdated,
    onChannelReset,
  } = deps;

  const handleReadyEvent = (d: SSEEventPayload) => {
    const prev = getLastStreamStatus();

    const wasDisconnected =
      prev === 'reconnecting' || prev === 'disconnected' || prev === 'offline';

    setLastStreamStatus('live');
    setStatus('live');

    if (wasDisconnected) {
      void loadChannelData();
      void refreshChannelsNow();
      void refreshAllTopics?.();
    }

    onSchedulesSSE?.('ready', d);
  };

  const handleRunStart = (d: SSEEventPayload) => {
    if (d.channel_id !== activeChannel) {
      scheduleAllTopicsRefresh();

      return;
    }

    const tid = resolvePayloadTopicID(d);
    const entry = ensureStreamEntry(tid);
    cancelFrame(entry.raf);
    entry.raf = null;

    const rt = routingRevealTimers.get(tid);

    if (rt) {
      clearTimeout(rt);
      routingRevealTimers.delete(tid);
    }

    entry.runSeq += 1;
    entry.completing = false;
    entry.text = '';
    entry.reasoning = '';
    entry.notes = [];
    entry.userToggledWork = null;
    entry.openToolIDs.clear();
    entry.routingRevealed = true;
    entry.run = buildRunStartState(tid, d.data, entry.run);
    emitStreams();

    if (isNearBottom()) {
      scrollMessagesToBottom();
    }
  };

  const handleToolStart = (d: SSEEventPayload) => {
    if (d.channel_id !== activeChannel) {
      return;
    }

    const tid = resolvePayloadTopicID(d);
    const entry = ensureStreamEntry(tid);
    entry.routingRevealed = true;
    applyToolStartToEntry(entry, d.data);

    const nearBottom = isNearBottom();
    emitStreams();

    if (nearBottom) {
      scrollMessagesToBottom();
    }
  };

  const handleToolDone = (d: SSEEventPayload) => {
    if (d.channel_id !== activeChannel) {
      return;
    }

    const entry = activeStreams.get(resolvePayloadTopicID(d));

    if (!entry) {
      return;
    }

    applyToolDoneToEntry(entry, d.data);
    const nearBottom = isNearBottom();
    emitStreams();

    if (nearBottom) {
      scrollMessagesToBottom();
    }
  };

  const handleCodeApprovalWait = (d: SSEEventPayload) => {
    if (d.channel_id !== activeChannel) {
      return;
    }

    const entry = activeStreams.get(resolvePayloadTopicID(d));

    if (!entry) {
      return;
    }

    entry.run = {
      ...entry.run,
      phase: 'approval',
      tool_name: getStringProp(d.data, 'tool_name') || entry.run.tool_name || 'action',
    };
    emitStreams();
  };

  const handleReasoningDelta = (d: SSEEventPayload) => {
    if (d.channel_id !== activeChannel) {
      return;
    }

    const entry = ensureStreamEntry(resolvePayloadTopicID(d));
    entry.routingRevealed = true;
    entry.reasoning += getStringProp(d.data, 'delta');

    if (!entry.run.has_text) {
      entry.run.phase = 'thinking';
    }

    if (!entry.workRaf) {
      entry.workRaf = scheduleFrame(() => {
        entry.workRaf = null;
        const nearBottom = isNearBottom();
        emitStreams();

        if (nearBottom) {
          scrollMessagesToBottom();
        }
      });
    }
  };

  const handleTurnRound = (d: SSEEventPayload) => {
    if (d.channel_id !== activeChannel) {
      return;
    }

    const entry = activeStreams.get(resolvePayloadTopicID(d));

    if (!entry) {
      return;
    }

    const note = (getStringProp(d.data, 'note') || entry.text || '').trim();

    if (note && entry.notes[entry.notes.length - 1] !== note) {
      entry.notes.push(note);
    }

    entry.text = '';
    entry.run.has_text = false;
    emitStreams();
  };

  const handleTextDelta = (d: SSEEventPayload) => {
    if (d.channel_id !== activeChannel) {
      return;
    }

    const entry = ensureStreamEntry(resolvePayloadTopicID(d));
    entry.routingRevealed = true;
    const hadText = Boolean(entry.run.has_text);
    entry.text += getStringProp(d.data, 'delta');

    if (entry.text.trim().length > 0) {
      entry.run.phase = 'streaming';
      entry.run.has_text = true;
    }

    if (!hadText && entry.run.has_text) {
      emitStreams();
    }

    if (!entry.raf) {
      entry.raf = scheduleFrame(() => {
        entry.raf = null;
        const nearBottom = isNearBottom();
        emitStreams();

        if (nearBottom) {
          scrollMessagesToBottom();
        }
      });
    }
  };

  const completeMessageRun = (tid: string) => {
    const curEntry = tid
      ? activeStreams.get(tid)
      : activeStreams.size === 1
        ? Array.from(activeStreams.values())[0]
        : null;

    const targetKey = curEntry ? curEntry.key : tid;
    const expectedSeq = curEntry ? curEntry.runSeq : 0;

    if (curEntry) {
      curEntry.completing = true;
    }

    void Promise.resolve(loadChannelData()).then(() => {
      if (curEntry) {
        const after = activeStreams.get(targetKey);

        if (after && after.runSeq === expectedSeq) {
          clearStreamEntry(targetKey);
        }
      }
    });
  };

  const applyNonMessageReset = (type: string, tid: string) => {
    if (type === 'channel_reset' || (!tid && activeStreams.size === 1)) {
      clearAllStreams();
    } else if (tid) {
      clearStreamEntry(tid);
    }

    void loadChannelData();
  };

  const notifyChannelLifecycleHooks = (
    type: string,
    d: SSEEventPayload,
    isActiveChannel: boolean
  ) => {
    if (type === 'approval' || type === 'approval_decided') {
      scheduleChannelAttentionRefresh();
    }

    if (type === 'channel_reset' && isActiveChannel) {
      onChannelReset?.();
    }

    if (!isActiveChannel && type !== 'grant_updated') {
      scheduleAllTopicsRefresh();
    }

    const decidedID = type === 'approval_decided' ? readDataIDString(d.data) : '';

    return Boolean(decidedID && onDismissPendingApproval?.(decidedID));
  };

  const handleChannelLifecycleEvent = (type: string, d: SSEEventPayload) => {
    const isActiveChannel = d.channel_id === activeChannel;
    const dismissedLocally = notifyChannelLifecycleHooks(type, d, isActiveChannel);

    if (!(isActiveChannel || dismissedLocally)) {
      return;
    }

    const tid = resolvePayloadTopicID(d);

    if (type === 'message' || type === 'message_done') {
      completeMessageRun(tid);

      return;
    }

    applyNonMessageReset(type, tid);
  };

  const handleErrorEvent = (d: SSEEventPayload) => {
    if (d.channel_id !== activeChannel) {
      return;
    }

    const errMsg = readErrorMessage(d.data?.error, '');

    if (!errMsg) {
      return;
    }

    const tid = streamKeyOf(d.topic_id);

    if (tid) {
      clearStreamEntry(tid);
    } else {
      clearAllStreams();
    }

    onToast?.(errMsg, 'error');
  };

  const handleSessionOrAttentionSSE = (type: string, d: SSEEventPayload) => {
    onSessionsSSE?.(type, d);

    if (type === 'attention_updated') {
      scheduleAllTopicsRefresh();
    }
  };

  const handleMetadataSSE = (type: string, d: SSEEventPayload) => {
    switch (type) {
      case 'config_updated':
        onAutoApproveUpdated?.(getBooleanProp(d.data, 'auto_approve'));
        void fetchLocationStatus?.();
        onSchedulesSSE?.('config_updated', d);

        return;
      case 'timers_updated':
      case 'notify_jobs_updated':
        onSchedulesSSE?.(type, d);

        return;
      case 'location_updated':
        onLocationUpdated?.(d.data || null);

        return;
      case 'channels_updated':
        void refreshChannelsNow();
        scheduleAllTopicsRefresh();

        return;
      case 'session_progress':
      case 'attention_updated':
        handleSessionOrAttentionSSE(type, d);

        return;
      default:
        return;
    }
  };

  const handleMessageUpdatedEvent = (d: SSEEventPayload) => {
    if (d.channel_id !== activeChannel) {
      return;
    }

    const msgID = extractUpdatedWidgetMessageID(d.data);

    if (msgID > 0 && d.data && isJsonArray(d.data.widgets)) {
      const widgets = decodeChatWidgets(d.data.widgets);

      if (onMessageUpdated?.(msgID, widgets)) {
        return;
      }
    }

    void loadChannelData();
  };

  return (evOrDetail: CustomEvent<SSEEventDetail> | SSEEventDetail) => {
    const detail = extractSSEDetail(evOrDetail);
    const type = detail.type || '';
    const d: SSEEventPayload = detail.payload || {};

    switch (type) {
      case 'status':
        setLastStreamStatus(d.status || 'live');
        setStatus(d.status || 'live');

        return;
      case 'ready':
        handleReadyEvent(d);

        return;
      case 'run_start':
        handleRunStart(d);

        return;
      case 'tool_start':
        handleToolStart(d);

        return;
      case 'tool_done':
        handleToolDone(d);

        return;
      case 'code_approval_wait':
        handleCodeApprovalWait(d);

        return;
      case 'reasoning_delta':
        handleReasoningDelta(d);

        return;
      case 'turn_round':
        handleTurnRound(d);

        return;
      case 'delta':
        handleTextDelta(d);

        return;
      case 'topics_updated':
        scheduleChannelAttentionRefresh();

        if (d.channel_id === activeChannel) {
          void loadChannelData();
        } else {
          scheduleAllTopicsRefresh();
        }

        return;
      case 'message_updated':
        handleMessageUpdatedEvent(d);

        return;
      case 'message_created':
      case 'messages_updated':
        if (d.channel_id === activeChannel) {
          void loadChannelData();
        }

        return;
      case 'message':
      case 'message_done':
      case 'approval':
      case 'approval_decided':
      case 'channel_reset':
      case 'grant_updated':
      case 'run_cancelled':
      case 'run_silent':
        handleChannelLifecycleEvent(type, d);

        return;
      case 'error':
        handleErrorEvent(d);

        return;
      default:
        handleMetadataSSE(type, d);
    }
  };
}
