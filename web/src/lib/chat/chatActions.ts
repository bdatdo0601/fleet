import MoveTopicModal from '../../components/chat/MoveTopicModal.svelte';
import NewChannelModal from '../../components/chat/NewChannelModal.svelte';
import NewTopicModal from '../../components/chat/NewTopicModal.svelte';
import { api, syncWebPresence } from '../api';
import { isNumber, isString, type JsonObject, type JsonValue, readErrorMessage } from '../decode';
import { reconcileKeyedArray } from '../reconcile';
import { appStore } from '../stores/app.svelte';
import type { ApprovalRecord, ChatMessage } from '../types';
import {
  type AuthGrantInfo,
  type ChannelInfo,
  type ChatConfigView,
  type ChatRuntimeMaps,
  channelModelStorageKey,
  type FrontierGrantInfo,
  trimApprovalSet,
} from './chatHelpers';
import { openSandboxWorkspaceModal } from './modals';
import { classifyStreamStatusDot, type StreamEntrySnapshot } from './stream';
import { type ChatDrawerTab, sortTopicsForDrawer, type TopicRecord } from './topics';
import { loadDetailVisibility } from './work';

export interface ChatViewState {
  loading: boolean;
  loadError: string;
  channelLoadError: string;
  channels: ChannelInfo[];
  cfgView: ChatConfigView;
  activeChannel: string;
  focusedTopicID: string;
  channelTopics: TopicRecord[];
  allTopics: TopicRecord[];
  allTopicsLoaded: boolean;
  lastLoadedMsgs: ChatMessage[];
  optimisticMsgs: ChatMessage[];
  pendingApprovals: ApprovalRecord[];
  frontierGrant: FrontierGrantInfo | null;
  activeAuthGrants: AuthGrantInfo[];
  streams: StreamEntrySnapshot[];
  queuedCount: number;
  streamStatus: ReturnType<typeof classifyStreamStatusDot>;
  detailVisibility: ReturnType<typeof loadDetailVisibility>;
  selectedModel: string;
  toneRevision: number;
  moreMenuOpen: boolean;
  workCount: number;
  drawerOpen: boolean;
  drawerTab: ChatDrawerTab;
  drawerKbActive: boolean;
  showJumpToLatest: boolean;
  highlightedMsgId: string;
}

export function createInitialChatViewState() {
  const initial: ChatViewState = {
    loading: true,
    loadError: '',
    channelLoadError: '',
    channels: [],
    cfgView: {},
    activeChannel: 'general',
    focusedTopicID: '',
    channelTopics: [],
    allTopics: [],
    allTopicsLoaded: false,
    lastLoadedMsgs: [],
    optimisticMsgs: [],
    pendingApprovals: [],
    frontierGrant: null,
    activeAuthGrants: [],
    streams: [],
    queuedCount: 0,
    streamStatus: classifyStreamStatusDot('connecting'),
    detailVisibility: loadDetailVisibility(),
    selectedModel: '',
    toneRevision: 0,
    moreMenuOpen: false,
    workCount: 0,
    drawerOpen: false,
    drawerTab: 'topics',
    drawerKbActive: false,
    showJumpToLatest: false,
    highlightedMsgId: '',
  };

  return initial;
}

export interface ChatActionCallbacks {
  getSignal: () => AbortSignal | undefined;
  getDrawerChannelFilter: () => string;
  onFocusTopic: (tid: string) => Promise<void>;
  onLoadChannelData: (opts?: {
    skipScroll?: boolean;
    forceScrollBottom?: boolean;
  }) => Promise<void>;
  onLoadAllTopics: () => Promise<void>;
  onNavigate: (hash: string) => void;
  onRefreshChannels: () => void;
  onClearLocalChannelState: () => void;
  syncSelectedModel: () => void;
}

async function withToastError<T>(fn: () => Promise<T>, fallbackMsg: string) {
  try {
    return await fn();
  } catch (err) {
    appStore.toast(readErrorMessage(err, fallbackMsg), 'error');

    return undefined;
  }
}

export function saveTopicStorage(activeChannel: string, topicID: string) {
  if (!('localStorage' in globalThis)) {
    return;
  }

  if (topicID) {
    localStorage.setItem(`fleet_chat_topic:${activeChannel}`, topicID);
  } else {
    localStorage.removeItem(`fleet_chat_topic:${activeChannel}`);
  }
}

export function resetChannelScopedState(s: ChatViewState, maps: ChatRuntimeMaps) {
  s.loadError = '';
  s.channelLoadError = '';
  s.allTopicsLoaded = false;
  s.lastLoadedMsgs = [];
  s.optimisticMsgs = [];
  s.channelTopics = [];
  s.pendingApprovals = [];
  s.frontierGrant = null;
  s.activeAuthGrants = [];
  s.streams = [];
  s.queuedCount = 0;
  s.workCount = 0;
  s.focusedTopicID = '';
  s.highlightedMsgId = '';
  maps.recentMessageUpserts.clear();
  maps.retryInfoByClientID.clear();
}

export function handleChannelLoadError(
  s: ChatViewState,
  maps: ChatRuntimeMaps,
  msg: string,
  aborted: boolean,
  seq: number
) {
  if (aborted || seq !== maps.channelLoadSeq) {
    return;
  }

  if (s.lastLoadedMsgs.length === 0) {
    s.channelLoadError = msg;
    s.loading = false;
  }

  appStore.toast(`Failed loading channel messages: ${msg}`, 'error');
}

export function applyPendingModelPatches(
  topics: readonly TopicRecord[],
  pending: ReadonlyMap<string, { seq: number; model: string }>
) {
  if (pending.size === 0) {
    return topics.slice();
  }

  return topics.map((t) => {
    const hit = pending.get(t.id);

    return hit ? { ...t, model: hit.model } : t;
  });
}

export function dismissApprovalInState(
  s: ChatViewState,
  maps: ChatRuntimeMaps,
  approvalID: string,
  emitReceipts: () => void
) {
  const cleanID = approvalID.trim();

  if (!cleanID) {
    return false;
  }

  maps.decidedApprovalIDs.add(cleanID);
  maps.inFlightApprovalIDs.delete(cleanID);
  trimApprovalSet(maps.decidedApprovalIDs);
  const prevLen = s.pendingApprovals.length;
  s.pendingApprovals = s.pendingApprovals.filter((a) => a.id !== cleanID);

  if (s.pendingApprovals.length !== prevLen) {
    emitReceipts();

    return true;
  }

  return false;
}

export async function refreshWorkspaceCountAction(
  s: ChatViewState,
  signal: AbortSignal | undefined
) {
  if (!s.cfgView.sandbox?.enabled || s.activeChannel === 'events') {
    return;
  }

  try {
    const res = await api<{ in?: JsonValue[]; out?: JsonValue[] }>(
      'GET',
      `/v1/assistant/sandbox/files?channel=${encodeURIComponent(s.activeChannel)}`,
      undefined,
      { signal }
    );

    s.workCount =
      (Array.isArray(res.in) ? res.in.length : 0) + (Array.isArray(res.out) ? res.out.length : 0);
  } catch {
    return;
  }
}

export async function loadAllTopicsAction(s: ChatViewState, maps: ChatRuntimeMaps) {
  const seq = ++maps.allTopicsLoadSeq;

  try {
    const res = await api<{ topics?: TopicRecord[] }>(
      'GET',
      '/v1/assistant/topics?channel=all',
      undefined,
      { signal: maps.routeAbort?.signal }
    );

    if (seq === maps.allTopicsLoadSeq && !maps.routeAbort?.signal.aborted) {
      const nextTopics = applyPendingModelPatches(
        Array.isArray(res.topics) ? res.topics : [],
        maps.pendingTopicModelPatch
      );

      s.allTopics = reconcileKeyedArray(s.allTopics, nextTopics, (t) => t.id);
      s.allTopicsLoaded = true;
    }
  } catch {
    return;
  }
}

export async function applyModelSelectionAction(
  s: ChatViewState,
  maps: ChatRuntimeMaps,
  nextRaw: string,
  syncSelectedModel: () => void,
  onReload: () => Promise<void>
) {
  const nextModel = nextRaw.trim();
  s.selectedModel = nextModel;

  if (!s.focusedTopicID) {
    if ('localStorage' in globalThis) {
      if (nextModel) {
        localStorage.setItem(channelModelStorageKey(s.activeChannel), nextModel);
      } else {
        localStorage.removeItem(channelModelStorageKey(s.activeChannel));
      }
    }

    return;
  }

  const tid = s.focusedTopicID;
  const seq = ++maps.topicModelPatchSeq;
  maps.pendingTopicModelPatch.set(tid, { seq, model: nextModel });
  s.channelTopics = s.channelTopics.map((t) => (t.id === tid ? { ...t, model: nextModel } : t));

  try {
    const res = await api<{ topic?: TopicRecord }>(
      'PATCH',
      `/v1/assistant/topics/${encodeURIComponent(tid)}`,
      { model: nextModel }
    );

    if (maps.pendingTopicModelPatch.get(tid)?.seq !== seq) {
      return;
    }

    maps.pendingTopicModelPatch.delete(tid);
    const serverModel = res.topic?.model || '';
    s.channelTopics = s.channelTopics.map((t) => (t.id === tid ? { ...t, model: serverModel } : t));

    if (s.allTopicsLoaded) {
      s.allTopics = s.allTopics.map((t) => (t.id === tid ? { ...t, model: serverModel } : t));
    }

    if (s.focusedTopicID === tid) {
      syncSelectedModel();
    }
  } catch (err) {
    if (maps.pendingTopicModelPatch.get(tid)?.seq === seq) {
      maps.pendingTopicModelPatch.delete(tid);
      appStore.toast(readErrorMessage(err, 'Failed to save topic model'), 'error');
      void onReload();
    }
  }
}

export async function patchTopicAction(
  s: ChatViewState,
  cb: ChatActionCallbacks,
  topicID: string,
  patch: JsonObject,
  topicChannel = s.activeChannel
) {
  await withToastError(async () => {
    const keys = Object.keys(patch);

    if (patch.status === 'ongoing' && keys.length === 1) {
      await api('POST', `/v1/assistant/topics/${encodeURIComponent(topicID)}/reopen`, {});
    } else {
      await api('PATCH', `/v1/assistant/topics/${encodeURIComponent(topicID)}`, patch);
    }

    if (topicChannel && topicChannel !== s.activeChannel) {
      await cb.onLoadAllTopics();
      cb.onRefreshChannels();

      return;
    }

    if (isString(patch.status) && patch.status !== 'ongoing' && s.focusedTopicID === topicID) {
      s.focusedTopicID = '';
      saveTopicStorage(s.activeChannel, '');
      appStore.activeChatTopic = '';
      syncWebPresence();
    }

    await cb.onLoadChannelData();
    void cb.onLoadAllTopics();
  }, 'Failed to update topic');
}

export async function mergeTopicsAction(
  s: ChatViewState,
  cb: ChatActionCallbacks,
  sourceID: string,
  targetID: string,
  topicChannel = s.activeChannel
) {
  if (!(sourceID && targetID) || sourceID === targetID) {
    return;
  }

  await withToastError(async () => {
    const res = await api<{ topic?: TopicRecord }>(
      'POST',
      `/v1/assistant/topics/${encodeURIComponent(sourceID)}/merge`,
      { target_topic_id: targetID }
    );

    const merged = res.topic;
    const isActiveChannel = !topicChannel || topicChannel === s.activeChannel;

    if (isActiveChannel && s.focusedTopicID === sourceID) {
      s.focusedTopicID = merged?.id || targetID;
      saveTopicStorage(s.activeChannel, s.focusedTopicID);
      appStore.activeChatTopic = s.focusedTopicID;
      syncWebPresence();
    }

    appStore.toast(`Merged into "${merged?.title || targetID}"`, 'ok');

    if (!isActiveChannel) {
      await cb.onLoadAllTopics();

      return;
    }

    await cb.onLoadChannelData();
    void cb.onLoadAllTopics();
  }, 'Failed to merge topics');
}

export async function reassignMessageAction(
  msgID: number,
  topicID: string,
  split: boolean,
  onReload: () => Promise<void>
) {
  await withToastError(async () => {
    const res = await api<{ topic?: TopicRecord }>(
      'POST',
      `/v1/assistant/messages/${encodeURIComponent(String(msgID))}/topic`,
      { topic_id: topicID || '', split }
    );

    appStore.toast(
      split ? `Split into "${res.topic?.title || 'new topic'}"` : 'Moved message to topic',
      'ok'
    );
    await onReload();
  }, 'Failed to move message');
}

export function openMoveTopicModalAction(
  m: ChatMessage,
  channelTopics: readonly TopicRecord[],
  onReload: () => Promise<void>
) {
  if (!isNumber(m.id)) {
    return;
  }

  const msgId = m.id;
  const { ongoing, archived } = sortTopicsForDrawer(channelTopics.slice());
  const choices = [...ongoing, ...archived].filter((t) => t.id !== m.topic_id);

  if (choices.length === 0) {
    appStore.toast('No other topics in this channel yet — splitting into a new topic', 'info');
    void reassignMessageAction(msgId, '', true, onReload);

    return;
  }

  appStore.openModal('Move Message to Topic', MoveTopicModal, {
    choices,
    onMove: async (targetId: string) => reassignMessageAction(msgId, targetId, false, onReload),
  });
}

export function openCreateTopicModalAction(s: ChatViewState, cb: ChatActionCallbacks) {
  const writable = s.channels.filter((c) => c.id && c.id !== 'events');
  const choices = writable.length > 0 ? writable : [{ id: 'general', title: 'General' }];
  const drawerChFilter = cb.getDrawerChannelFilter() || 'all';

  const defaultCh =
    drawerChFilter !== 'all' && choices.some((c) => c.id === drawerChFilter)
      ? drawerChFilter
      : choices.some((c) => c.id === s.activeChannel)
        ? s.activeChannel
        : choices[0].id;

  appStore.openModal('New Topic', NewTopicModal, {
    channelChoices: choices,
    defaultChannel: defaultCh,
    onCreated: async (targetCh: string, newTopicId: string) => {
      if (!newTopicId) {
        await cb.onLoadChannelData();
        void cb.onLoadAllTopics();
      } else if (targetCh !== s.activeChannel) {
        cb.onNavigate(
          `#chat/${encodeURIComponent(targetCh)}?topic=${encodeURIComponent(newTopicId)}`
        );
      } else {
        await cb.onFocusTopic(newTopicId);
        void cb.onLoadAllTopics();
      }
    },
  });
}

export async function resetChannelAction(s: ChatViewState, cb: ChatActionCallbacks) {
  await withToastError(async () => {
    await api('POST', `/v1/assistant/channels/${encodeURIComponent(s.activeChannel)}/reset`, {
      clear_history: true,
    });
    cb.onClearLocalChannelState();
    s.focusedTopicID = '';
    saveTopicStorage(s.activeChannel, '');
    appStore.activeChatTopic = '';
    syncWebPresence();
    await cb.onLoadChannelData({ forceScrollBottom: true });
    appStore.toast('Chat cleared — long-term memory preserved', 'ok');
  }, 'Failed to clear chat');
}

export async function revokeChannelGrantAction(
  s: ChatViewState,
  cb: ChatActionCallbacks,
  kind: 'frontier' | 'auth'
) {
  const ch = encodeURIComponent(s.activeChannel);
  const params = new URLSearchParams();

  if (s.focusedTopicID) {
    params.set('topic_id', s.focusedTopicID);
  }

  if (kind === 'auth' && s.activeAuthGrants.length === 1 && s.activeAuthGrants[0]?.domain) {
    params.set('domain', s.activeAuthGrants[0].domain);
  }

  const qs = params.toString();

  const path =
    kind === 'frontier'
      ? `/v1/assistant/channels/${ch}/grant${qs ? `?${qs}` : ''}`
      : `/v1/assistant/channels/${ch}/auth-grant${qs ? `?${qs}` : ''}`;

  await withToastError(async () => {
    await api('DELETE', path);
    appStore.toast(
      kind === 'frontier' ? 'Frontier topic grant revoked' : 'Domain authorization grant revoked',
      'info'
    );
    await cb.onLoadChannelData();
  }, 'Failed to revoke grant');
}

export function openNewChannelModalAction(onNavigate: (hash: string) => void) {
  appStore.openModal('New Channel', NewChannelModal, {
    onCreated: (newId: string) => onNavigate(`#chat/${encodeURIComponent(newId)}`),
  });
}

export function openWorkspaceModalAction(s: ChatViewState, cb: ChatActionCallbacks) {
  openSandboxWorkspaceModal({
    activeChannel: s.activeChannel,
    focusedTopicID: s.focusedTopicID,
    channelTopics: s.channelTopics.slice(),
    signal: cb.getSignal() ?? null,
    onMutated: () => void refreshWorkspaceCountAction(s, cb.getSignal()),
    onFocusTopic: (tid) => {
      appStore.closeModal();
      void cb.onFocusTopic(tid);
    },
  });
}

async function cancelRemoteTopic(
  targetCh: string,
  tid: string,
  onReloadTopics: () => Promise<void>
) {
  try {
    await api('POST', `/v1/assistant/channels/${encodeURIComponent(targetCh)}/cancel`, {
      topic_id: tid,
      clear_queued: false,
    });
    await onReloadTopics();
  } catch (err) {
    appStore.toast(readErrorMessage(err, 'Failed to stop topic'), 'error');
  }
}

export function stopTopicAction(
  s: ChatViewState,
  maps: ChatRuntimeMaps,
  tid: string,
  topObj: TopicRecord,
  onReloadTopics: () => Promise<void>
) {
  const targetCh = topObj.channel_id || '';

  if (targetCh && targetCh !== s.activeChannel) {
    void cancelRemoteTopic(targetCh, tid, onReloadTopics);

    return;
  }

  void maps.streamCtrl?.cancelStreamRun(tid);
}
