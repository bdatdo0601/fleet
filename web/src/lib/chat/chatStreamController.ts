import { api } from '../api';
import type { JsonObject } from '../decode';
import { reconcileKeyedArray, reconcileValue } from '../reconcile';
import type { ChatViewState } from './chatActions';
import { type ChatRuntimeMaps, decodeChannelList } from './chatHelpers';
import { createChannelEventSyncCallbacks } from './messageSync';
import { createChatStreamController, type SSEEventPayload } from './stream';
import type { TopicRecord } from './topics';

export function buildChannelStreamController(
  s: ChatViewState,
  maps: ChatRuntimeMaps,
  deps: {
    signal: AbortSignal;
    channel: string;
    initialStreamStatus: string;
    getTopicByID: () => ReadonlyMap<string, TopicRecord>;
    shouldFollow: () => boolean;
    followIfSticky: () => void;
    onTick: () => Promise<void>;
    loadChannelData: () => Promise<void>;
    loadAllTopics: () => Promise<void>;
    syncSelectedModel: () => void;
    onToast: (msg: string, level?: 'ok' | 'info' | 'warn' | 'error') => void;
    onSessionsSSE: (type: string, payload: SSEEventPayload) => void;
    onSchedulesSSE: (type: string) => void;
    onBriefingSSE?: (type: string) => void;
    onDismissPendingApproval: (id: string) => boolean;
  }
) {
  const syncCb = createChannelEventSyncCallbacks(
    s,
    maps,
    deps.syncSelectedModel,
    deps.loadChannelData,
    deps.loadAllTopics
  );

  const ctrl = createChatStreamController({
    signal: deps.signal,
    activeChannel: deps.channel,
    isEventsFeed: deps.channel === 'events',
    initialStreamStatus: deps.initialStreamStatus,
    api: (m, p, b, o) => api<JsonObject | null>(m, p, b, { signal: o?.signal ?? undefined }),
    listenWindow: true,
    getFocusedTopicID: () => s.focusedTopicID,
    getTopicByID: deps.getTopicByID,
    isNearBottom: () => deps.shouldFollow(),
    scrollMessagesToBottom: () => {
      void deps.onTick().then(() => deps.followIfSticky());
    },
    loadChannelData: deps.loadChannelData,
    refreshAllTopics: deps.loadAllTopics,
    onChannelsUpdated: (list) => {
      s.channels = reconcileKeyedArray(s.channels, decodeChannelList(list), (c) => c.id);
    },
    onAutoApproveUpdated: (enabled) => {
      if (s.cfgView.auto_approve !== enabled) {
        s.cfgView.auto_approve = enabled;
      }
    },
    onStatusChange: (_s, cls) => {
      s.streamStatus = reconcileValue(s.streamStatus, cls);
    },
    onStreamsChange: (nextStreams, nextQueued) => {
      s.streams = reconcileKeyedArray(s.streams, nextStreams, (st) => st.key);
      s.queuedCount = nextQueued;
    },
    onToast: (msg, level) => deps.onToast(msg, level || 'info'),
    onSessionsSSE: deps.onSessionsSSE,
    onSchedulesSSE: deps.onSchedulesSSE,
    onBriefingSSE: deps.onBriefingSSE,
    onDismissPendingApproval: deps.onDismissPendingApproval,
    onApprovalCreated: syncCb.onApprovalCreated,
    onMessageCreated: syncCb.onMessageCreated,
    onMessageUpdated: syncCb.onMessageUpdated,
    onTopicsUpdated: syncCb.onTopicsUpdated,
    onGrantUpdated: syncCb.onGrantUpdated,
    onChannelReset: syncCb.onChannelReset,
  });

  const origDestroy = ctrl.destroy;

  return {
    ...ctrl,
    destroy: () => {
      syncCb.cleanup();
      origDestroy();
    },
  };
}
