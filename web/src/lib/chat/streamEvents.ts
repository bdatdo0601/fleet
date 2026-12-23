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
  isSilentRunVisibility,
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
  StreamRuntimeState,
  StreamStatusClassification,
} from './streamTypes';

export interface StreamEventContext {
  deps: ChatStreamControllerDeps;
  state: StreamRuntimeState;
  activeStreams: Map<string, StreamEntry>;
  endedRunIDs: Set<string>;
  silentRunIDs: Set<string>;
  clearRevealTimer: (runKey: string) => void;
  scheduleGapResync: () => void;
  markRunEnded: (runKey: string) => void;
  markRunSilent: (runKey: string) => void;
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
}

export function createStreamSSEHandler(ctx: StreamEventContext) {
  const { deps, state, activeStreams, endedRunIDs, silentRunIDs } = ctx;
  const { activeChannel, loadChannelData } = deps;

  const emitAndFollow = () => {
    const nearBottom = ctx.isNearBottom();
    ctx.emitStreams();

    if (nearBottom) {
      ctx.scrollMessagesToBottom();
    }
  };

  const handleReadyEvent = (d: SSEEventPayload) => {
    const prev = state.lastStreamStatus;

    const wasDisconnected =
      Boolean(d.reconnected) ||
      prev === 'reconnecting' ||
      prev === 'disconnected' ||
      prev === 'offline';

    state.lastStreamStatus = 'live';
    ctx.setStatus('live');

    if (isNumber(d.seq) && d.seq > 0) {
      state.lastSSESeq = d.seq;
    }

    if (wasDisconnected) {
      void loadChannelData();
      void ctx.refreshChannelsNow();
      void deps.refreshAllTopics?.();
    }

    deps.onSchedulesSSE?.('ready', d);
    deps.onBriefingSSE?.('ready', d);
  };

  const trackSSESeq = (type: string, d: SSEEventPayload) => {
    const seq = isNumber(d.seq) && d.seq > 0 ? d.seq : 0;

    if (seq <= 0) {
      return 0;
    }

    if (type !== 'ready' && state.lastSSESeq !== null && seq > state.lastSSESeq + 1) {
      ctx.scheduleGapResync();
    }

    if (state.lastSSESeq === null || seq > state.lastSSESeq) {
      state.lastSSESeq = seq;
    }

    return seq;
  };

  const rejectSilentOrEndedRun = (type: string, runKey: string, d: SSEEventPayload) => {
    if (isSilentRunVisibility(getStringProp(d.data, 'visibility'))) {
      ctx.markRunSilent(runKey);

      if (activeStreams.has(runKey)) {
        ctx.clearStreamEntry(runKey);
      }

      return true;
    }

    if (type === 'run.started') {
      endedRunIDs.delete(runKey);
      silentRunIDs.delete(runKey);

      return false;
    }

    return endedRunIDs.has(runKey) || silentRunIDs.has(runKey);
  };

  const handleRunStartedOrUpdated = (type: string, d: SSEEventPayload, seq: number) => {
    if (d.channel_id !== activeChannel) {
      ctx.scheduleAllTopicsRefresh();

      return;
    }

    const runKey = resolveRunKey(d);

    if (!runKey || rejectSilentOrEndedRun(type, runKey, d)) {
      return;
    }

    const existing = activeStreams.get(runKey);
    const entry = ctx.ensureStreamEntry(runKey);

    if (type === 'run.started' && !existing) {
      cancelFrame(entry.raf);
      entry.raf = null;
      ctx.clearRevealTimer(runKey);
    }

    const snapshot = decodeActiveRunFromData(runKey, resolvePayloadTopicID(d), d.data);

    if (applyServerRunSnapshotToEntry(entry, snapshot, seq)) {
      emitAndFollow();
    }
  };

  const scheduleWorkOrTextFrame = (entry: StreamEntry, isReasoning: boolean) => {
    if (isReasoning ? entry.workRaf : entry.raf) {
      return;
    }

    const handle = scheduleFrame(() => {
      if (isReasoning) {
        entry.workRaf = null;
      } else {
        entry.raf = null;
      }

      emitAndFollow();
    });

    if (isReasoning) {
      entry.workRaf = handle;
    } else {
      entry.raf = handle;
    }
  };

  const liveRunKey = (d: SSEEventPayload) => {
    const key = d.channel_id === activeChannel ? resolveRunKey(d) : '';

    return key && !endedRunIDs.has(key) && !silentRunIDs.has(key) ? key : '';
  };

  const handleRunTool = (d: SSEEventPayload, seq: number) => {
    const runKey = liveRunKey(d);

    if (!runKey) {
      return;
    }

    if (getStringProp(d.data, 'state') === 'start') {
      const entry = ctx.ensureStreamEntry(runKey);
      entry.run.topic_id = entry.run.topic_id || resolvePayloadTopicID(d);
      entry.routingRevealed = true;
      entry.lastSeq = Math.max(entry.lastSeq, seq);
      applyToolStartToEntry(entry, d.data);
      emitAndFollow();

      return;
    }

    const entry = activeStreams.get(runKey);

    if (entry) {
      entry.lastSeq = Math.max(entry.lastSeq, seq);
      applyToolDoneToEntry(entry, d.data);
      emitAndFollow();
    }
  };

  const applyTextDelta = (entry: StreamEntry, delta: string) => {
    const hadText = Boolean(entry.run.has_text);
    entry.text += delta;

    if (entry.text.trim()) {
      entry.run.phase = 'streaming';
      entry.run.has_text = true;
    }

    if (!hadText && entry.run.has_text) {
      ctx.emitStreams();
    }

    scheduleWorkOrTextFrame(entry, false);
  };

  const handleRunDelta = (d: SSEEventPayload, seq: number) => {
    const runKey = liveRunKey(d);

    if (!runKey) {
      return;
    }

    const entry = ctx.ensureStreamEntry(runKey);
    entry.run.topic_id = entry.run.topic_id || resolvePayloadTopicID(d);
    entry.routingRevealed = true;
    entry.lastSeq = Math.max(entry.lastSeq, seq);
    const delta = getStringProp(d.data, 'delta');

    if (getStringProp(d.data, 'kind', 'text') === 'reasoning') {
      entry.reasoning += delta;
      entry.run.phase = entry.run.has_text ? entry.run.phase : 'thinking';
      scheduleWorkOrTextFrame(entry, true);

      return;
    }

    applyTextDelta(entry, delta);
  };

  const maybeToastRunError = (d: SSEEventPayload, isSilent: boolean) => {
    if (isSilent || getStringProp(d.data, 'status') !== 'error') {
      return;
    }

    const errMsg = readErrorMessage(d.data?.error, '');

    if (errMsg) {
      deps.onToast?.(errMsg, 'error');
    }
  };

  const handleRunEnded = (d: SSEEventPayload, seq: number) => {
    if (d.channel_id !== activeChannel) {
      ctx.scheduleAllTopicsRefresh();

      return;
    }

    const runKey = resolveRunKey(d);

    const isSilent =
      Boolean(runKey && silentRunIDs.has(runKey)) ||
      isSilentRunVisibility(getStringProp(d.data, 'visibility'));

    const nearBottom = ctx.isNearBottom();
    const msg = decodeStreamChatMessage(d.data?.message);

    if (runKey) {
      silentRunIDs.delete(runKey);
      ctx.markRunEnded(runKey);
    }

    if (msg) {
      deps.onMessageCreated?.(msg, seq);
    }

    if (runKey) {
      ctx.clearStreamEntry(runKey);
    }

    maybeToastRunError(d, isSilent);

    if (msg && nearBottom) {
      ctx.scrollMessagesToBottom();
    }
  };

  const handleApprovalSSE = (type: string, d: SSEEventPayload) => {
    ctx.scheduleChannelAttentionRefresh();

    if (type === 'approval_decided') {
      const decidedID = readDataIDString(d.data);
      const dismissedLocally = Boolean(decidedID && deps.onDismissPendingApproval?.(decidedID));

      if (d.channel_id !== activeChannel && !dismissedLocally) {
        ctx.scheduleAllTopicsRefresh();
      }

      return;
    }

    if (d.channel_id !== activeChannel) {
      ctx.scheduleAllTopicsRefresh();

      return;
    }

    if (isJsonObject(d.data) && deps.onApprovalCreated) {
      deps.onApprovalCreated(readJsonObject(toJsonValue(d.data)) ?? {});
    } else {
      void loadChannelData();
    }
  };

  const handleMessageCreated = (d: SSEEventPayload, seq: number) => {
    if (d.channel_id !== activeChannel) {
      return;
    }

    const msg = decodeStreamChatMessage(d.data);

    if (msg && deps.onMessageCreated) {
      const nearBottom = ctx.isNearBottom();
      deps.onMessageCreated(msg, seq);

      if (nearBottom) {
        ctx.scrollMessagesToBottom();
      }

      return;
    }

    void loadChannelData();
  };

  const handleMessageUpdated = (d: SSEEventPayload) => {
    if (d.channel_id !== activeChannel || !isJsonObject(d.data)) {
      return;
    }

    const msgID = getNumberProp(d.data, 'id', 0);

    if (!(msgID > 0 && deps.onMessageUpdated?.(buildMessagePatchFromData(msgID, d.data)))) {
      void loadChannelData();
    }
  };

  const handleTopicsUpdated = (d: SSEEventPayload) => {
    ctx.scheduleChannelAttentionRefresh();

    if (d.channel_id !== activeChannel) {
      ctx.scheduleAllTopicsRefresh();
    } else if (deps.onTopicsUpdated) {
      deps.onTopicsUpdated(decodeTopicFromData(d.data));
    } else {
      void loadChannelData();
    }

    deps.onBriefingSSE?.('topics_updated', d);
  };

  const eventHandlers = new Map<string, (d: SSEEventPayload, seq: number) => void>([
    ['run.started', (d, seq) => handleRunStartedOrUpdated('run.started', d, seq)],
    ['run.updated', (d, seq) => handleRunStartedOrUpdated('run.updated', d, seq)],
    ['run.tool', handleRunTool],
    ['run.delta', handleRunDelta],
    [
      'run.round',
      (d, seq) => {
        const entry =
          d.channel_id === activeChannel ? activeStreams.get(resolveRunKey(d)) : undefined;

        if (entry) {
          applyRoundToEntry(entry, d.data, seq);
          ctx.emitStreams();
        }
      },
    ],
    [
      'run.steered',
      (d, seq) => {
        if (d.channel_id !== activeChannel) {
          return;
        }

        state.queuedCount = Math.max(
          0,
          state.queuedCount - (getNumberProp(d.data, 'count', 1) || 1)
        );
        const entry = activeStreams.get(resolveRunKey(d));

        if (entry) {
          applySteerToEntry(entry, d.data, seq);
        }

        ctx.emitStreams();
      },
    ],
    ['run.ended', handleRunEnded],
    ['message.created', handleMessageCreated],
    ['message.updated', handleMessageUpdated],
    [
      'messages.invalidate',
      (d) => {
        if (d.channel_id === activeChannel) {
          void loadChannelData();
        }
      },
    ],
    ['topics_updated', handleTopicsUpdated],
    ['approval', (d) => handleApprovalSSE('approval', d)],
    ['approval_decided', (d) => handleApprovalSSE('approval_decided', d)],
    [
      'grant_updated',
      (d) => {
        if (d.channel_id === activeChannel) {
          void (deps.onGrantUpdated ? deps.onGrantUpdated() : loadChannelData());
        }
      },
    ],
    [
      'channel_reset',
      (d) => {
        if (d.channel_id !== activeChannel) {
          ctx.scheduleAllTopicsRefresh();

          return;
        }

        ctx.clearAllStreams();
        deps.onChannelReset?.();
        void loadChannelData();
      },
    ],
  ]);

  return (evOrDetail: CustomEvent<SSEEventDetail> | SSEEventDetail) => {
    const detail = extractSSEDetail(evOrDetail);
    const type = detail.type || '';
    const d: SSEEventPayload = detail.payload || {};
    const seq = trackSSESeq(type, d);

    if (type === 'status') {
      state.lastStreamStatus = d.status || 'live';
      ctx.setStatus(state.lastStreamStatus);

      return;
    }

    if (type === 'ready') {
      handleReadyEvent(d);

      return;
    }

    const handler = eventHandlers.get(type);

    if (handler) {
      handler(d, seq);

      return;
    }

    dispatchStreamMetadataSSE(type, d, deps, ctx.refreshChannelsNow, ctx.scheduleAllTopicsRefresh);
  };
}
