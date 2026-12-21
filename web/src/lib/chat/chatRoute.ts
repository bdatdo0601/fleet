import { api, syncWebPresence } from '../api';
import { isNumber, readErrorMessage } from '../decode';
import { reconcileKeyedArray, reconcileValue } from '../reconcile';
import { appStore } from '../stores/app.svelte';
import { restoreChatPosition, savedChatPosition } from '../stores/reloadPosition';
import type { ApprovalRecord } from '../types';
import {
  type ChatViewState,
  handleChannelLoadError,
  loadAllTopicsAction,
  refreshWorkspaceCountAction,
  resetChannelScopedState,
  saveTopicStorage,
} from './chatActions';
import {
  applyViewportMetrics,
  type ChannelInfo,
  type ChannelMessagesPayload,
  type ChatConfigView,
  type ChatRuntimeMaps,
  clearDeepLinkHash,
  decodeChannelList,
  extractServerRuns,
  filterLoadedApprovals,
  jumpToDeepLinkedMessage,
} from './chatHelpers';
import {
  applyGrantsToState,
  createChannelEventSyncCallbacks,
  mergeLoadedMessagesWithUpserts,
  syncChannelTopicsState,
} from './messageSync';
import type { createChatScrollFollow } from './scrollFollow';
import { createChatStreamController, type SSEEventPayload } from './stream';
import { loadChatDrawerPrefs, type TopicRecord } from './topics';

type ChatScrollFollow = ReturnType<typeof createChatScrollFollow>;

export interface ParsedChatSub {
  channel: string;
  topicId: string;
  msgId: string;
}

export interface LoadChannelOpts {
  skipScroll?: boolean;
  forceScrollBottom?: boolean;
}

export interface ChatRouteHooks {
  scrollFollow: ChatScrollFollow;
  isListEmpty: () => boolean;
  onTick: () => Promise<void>;
  syncSelectedModel: () => void;
  getTopicByID: () => ReadonlyMap<string, TopicRecord>;
  getDrawerRootEl: () => HTMLElement | null;
  getMsgListEl: () => HTMLDivElement | null;
  closePopover: () => void;
  onSessionsSSE: (type: string, payload: SSEEventPayload) => void;
  onSchedulesSSE?: (type: string) => void;
  onBriefingSSE?: (type: string) => void;
  onDismissPendingApproval: (id: string) => boolean;
}

export interface ChatWindowBindDeps {
  isMoreMenuOpen: () => boolean;
  getMoreWrapEl: () => HTMLDivElement | null;
  getMoreBtnEl: () => HTMLButtonElement | null;
  closeMoreMenu: () => void;
  hasPopover: () => boolean;
  closePopover: () => void;
  onOpenInbox: () => void;
  onToggleDrawer: () => void;
  onToggleDrawerTab: (tab: 'briefing' | 'sessions') => void;
  onResize: () => void;
  onUserActive: () => void;
}

export function parseChatSub(sub: string | null | undefined) {
  const raw = (sub ?? '').trim();

  if (!raw) {
    return { channel: '', topicId: '', msgId: '' } satisfies ParsedChatSub;
  }

  const qIdx = raw.indexOf('?');

  if (qIdx < 0) {
    return { channel: decodeURIComponent(raw), topicId: '', msgId: '' } satisfies ParsedChatSub;
  }

  const chPart = raw.slice(0, qIdx).trim();
  const params = new URLSearchParams(raw.slice(qIdx + 1));

  return {
    channel: chPart ? decodeURIComponent(chPart) : '',
    topicId: (params.get('topic') || '').trim(),
    msgId: (params.get('msg') || '').trim(),
  } satisfies ParsedChatSub;
}

export function resolveInitialChatRouteState(currentSub: string, channels: readonly ChannelInfo[]) {
  const parsedSub = parseChatSub(currentSub);
  const storage = 'localStorage' in globalThis ? globalThis.localStorage : null;
  const chatChannels = channels.filter((c) => c.id && c.id !== 'events');
  const saved = savedChatPosition();

  let nextChannel =
    saved?.channel || parsedSub.channel || storage?.getItem('fleet_chat_channel') || 'general';

  if (nextChannel === 'events') {
    nextChannel = 'general';
  }

  if (!chatChannels.some((c) => c.id === nextChannel) && chatChannels.length > 0) {
    nextChannel = chatChannels[0].id;
  }

  storage?.setItem('fleet_chat_channel', nextChannel);
  appStore.activeChatChannel = nextChannel;
  const savedTopic = saved?.topic ?? storage?.getItem(`fleet_chat_topic:${nextChannel}`) ?? '';
  const initTopic = parsedSub.msgId ? '' : parsedSub.topicId || savedTopic || '';

  if (storage) {
    if (parsedSub.msgId) {
      storage.removeItem(`fleet_chat_topic:${nextChannel}`);
    } else if (parsedSub.topicId) {
      storage.setItem(`fleet_chat_topic:${nextChannel}`, parsedSub.topicId);
    }
  }

  appStore.activeChatTopic = initTopic;
  syncWebPresence();
  const prefs = loadChatDrawerPrefs(storage, 'window' in globalThis ? window.innerWidth : 0);

  return {
    nextChannel,
    parsedSub,
    initTopic,
    drawerTab: prefs.tab,
    drawerOpen: prefs.open,
  };
}

function handleChatShortcutKey(deps: ChatWindowBindDeps, ev: KeyboardEvent) {
  if (!(ev.metaKey || ev.ctrlKey)) {
    return;
  }

  const key = ev.key.toLowerCase();

  const action = ev.shiftKey
    ? key === 'i'
      ? deps.onOpenInbox
      : key === 'b'
        ? () => deps.onToggleDrawerTab('briefing')
        : key === 's'
          ? () => deps.onToggleDrawerTab('sessions')
          : null
    : key === 'j'
      ? deps.onToggleDrawer
      : null;

  if (action) {
    ev.preventDefault();
    action();
  }
}

export function bindChatViewWindowEvents(deps: ChatWindowBindDeps) {
  const onDocClick = (ev: Event) => {
    const target = ev.target instanceof Node ? ev.target : null;

    if (deps.isMoreMenuOpen() && deps.getMoreWrapEl() && !deps.getMoreWrapEl()?.contains(target)) {
      deps.closeMoreMenu();
    }

    if (
      deps.hasPopover() &&
      !(target instanceof Element && target.closest('[data-topic-popover]'))
    ) {
      deps.closePopover();
    }
  };

  const onKeyDown = (ev: Event) => {
    if (!(ev instanceof KeyboardEvent)) {
      return;
    }

    if (ev.key !== 'Escape') {
      handleChatShortcutKey(deps, ev);

      return;
    }

    if (deps.isMoreMenuOpen()) {
      ev.preventDefault();
      deps.closeMoreMenu();
      deps.getMoreBtnEl()?.focus();
    } else if (deps.hasPopover()) {
      deps.closePopover();
    }
  };

  const bindings: [EventTarget | null | undefined, string, EventListener][] = [
    [document, 'click', onDocClick],
    [window, 'keydown', onKeyDown],
    [window, 'resize', deps.onResize],
    [window, 'fleet-user-active', deps.onUserActive],
    [window.visualViewport, 'resize', deps.onResize],
    [window.visualViewport, 'scroll', deps.onResize],
  ];

  for (const [target, event, fn] of bindings) {
    target?.addEventListener(event, fn);
  }

  return () => {
    for (const [target, event, fn] of bindings) {
      target?.removeEventListener(event, fn);
    }
  };
}

async function fetchChatRouteBootstrap(sig: AbortSignal, s: ChatViewState, silent = false) {
  try {
    const [chRes, stRes] = await Promise.all([
      api<{ channels?: ChannelInfo[] }>('GET', '/v1/assistant/channels', undefined, {
        signal: sig,
      }),
      api<{ config?: ChatConfigView }>('GET', '/v1/assistant/status', undefined, { signal: sig }),
    ]);

    if (sig.aborted) {
      return false;
    }

    s.channels = reconcileKeyedArray(s.channels, chRes.channels || [], (c) => c.id);
    s.cfgView = reconcileValue(s.cfgView, stRes.config || {});

    return true;
  } catch (err) {
    if (!(silent || (err instanceof Error && err.name === 'AbortError') || sig.aborted)) {
      s.loading = false;
      s.loadError = readErrorMessage(err, String(err));
    }

    return false;
  }
}

export function createChatRouteController(
  s: ChatViewState,
  maps: ChatRuntimeMaps,
  hooks: ChatRouteHooks
) {
  const syncViewport = (preserveScroll = false) => {
    if (!('window' in globalThis && 'document' in globalThis)) {
      return;
    }

    s.drawerKbActive = applyViewportMetrics(s.drawerOpen, hooks.getDrawerRootEl());

    if (!preserveScroll && hooks.scrollFollow.shouldFollow()) {
      hooks.scrollFollow.followIfSticky();
    }
  };

  const onFocusInput = () => {
    syncViewport(false);

    for (const delay of [80, 260]) {
      const id = setTimeout(() => {
        maps.kbTimers.delete(id);
        syncViewport(false);
        hooks.scrollFollow.followIfSticky();
      }, delay);

      maps.kbTimers.add(id);
    }
  };

  const finishChannelLoad = async (
    msgRes: ChannelMessagesPayload,
    approvals: ApprovalRecord[] | undefined,
    seq: number,
    opts: LoadChannelOpts,
    wasEmpty: boolean,
    emitReceipts?: () => void
  ) => {
    const nextApprovals = filterLoadedApprovals(
      approvals,
      s.activeChannel,
      s.focusedTopicID,
      maps.decidedApprovalIDs
    );

    s.pendingApprovals = reconcileKeyedArray(s.pendingApprovals, nextApprovals, (a) => a.id);
    applyGrantsToState(s, msgRes);
    const loaded = Array.isArray(msgRes.messages) ? msgRes.messages : [];
    const snapshotSeq = isNumber(msgRes.snapshot_seq) ? msgRes.snapshot_seq : 0;

    const { mergedLoaded, loadedIDs } = mergeLoadedMessagesWithUpserts(
      s,
      maps,
      loaded,
      snapshotSeq,
      seq
    );

    s.lastLoadedMsgs = reconcileKeyedArray(
      s.lastLoadedMsgs,
      mergedLoaded,
      (m) => m.id ?? m.local_id ?? m._clientID ?? ''
    );

    const nextOptimistic = s.optimisticMsgs.filter(
      (opt) => !(opt._serverID && loadedIDs.has(opt._serverID))
    );

    if (nextOptimistic.length !== s.optimisticMsgs.length) {
      s.optimisticMsgs = nextOptimistic;
    }

    hooks.syncSelectedModel();
    maps.streamCtrl?.setQueuedCount(msgRes.queued_count || 0);
    maps.streamCtrl?.syncServerActiveRuns(extractServerRuns(msgRes), snapshotSeq);
    void refreshWorkspaceCountAction(s, maps.routeAbort?.signal);
    s.loading = false;
    s.channelLoadError = '';
    await hooks.onTick();

    if (!opts.skipScroll) {
      if (opts.forceScrollBottom || wasEmpty) {
        hooks.scrollFollow.forceScrollToBottom();
      } else {
        hooks.scrollFollow.followIfSticky();
      }
    }

    emitReceipts?.();
  };

  const loadChannelData = async (opts: LoadChannelOpts = {}, emitReceipts?: () => void) => {
    const seq = ++maps.channelLoadSeq;
    const wasEmpty = hooks.isListEmpty();
    const ch = encodeURIComponent(s.activeChannel);
    const qTopic = s.focusedTopicID ? `&topic_id=${encodeURIComponent(s.focusedTopicID)}` : '';
    const sig = maps.routeAbort?.signal;

    try {
      const [msgRes, aprRes] = await Promise.all([
        api<ChannelMessagesPayload>(
          'GET',
          `/v1/assistant/messages?channel=${ch}&limit=100${qTopic}`,
          undefined,
          { signal: sig }
        ),
        api<{ approvals?: ApprovalRecord[] }>(
          'GET',
          `/v1/assistant/approvals?status=pending&channel=${ch}&active_only=1&limit=50`,
          undefined,
          { signal: sig }
        ),
      ]);

      if (seq !== maps.channelLoadSeq || sig?.aborted) {
        return;
      }

      const nextTopics = syncChannelTopicsState(s, maps, s.activeChannel, msgRes.topics);

      if (s.focusedTopicID && !nextTopics.some((t) => t.id === s.focusedTopicID)) {
        s.focusedTopicID = '';
        saveTopicStorage(s.activeChannel, '');
        clearDeepLinkHash(s.activeChannel);
        await loadChannelData(opts, emitReceipts);

        return;
      }

      await finishChannelLoad(msgRes, aprRes.approvals, seq, opts, wasEmpty, emitReceipts);
    } catch (err) {
      const aborted = (err instanceof Error && err.name === 'AbortError') || Boolean(sig?.aborted);
      handleChannelLoadError(s, maps, readErrorMessage(err, 'Unknown error'), aborted, seq);
    }
  };

  const createBoundStreamController = (
    sig: AbortSignal,
    channel: string,
    emitReceipts: () => void
  ) => {
    const reload = () => loadChannelData({}, emitReceipts);
    const loadTopics = () => loadAllTopicsAction(s, maps);

    const { cleanup, ...syncHandlers } = createChannelEventSyncCallbacks(
      s,
      maps,
      hooks.syncSelectedModel,
      reload,
      loadTopics
    );

    const ctrl = createChatStreamController({
      signal: sig,
      activeChannel: channel,
      initialStreamStatus: appStore.sseStatus,
      listenWindow: true,
      getFocusedTopicID: () => s.focusedTopicID,
      getTopicByID: hooks.getTopicByID,
      isNearBottom: () => hooks.scrollFollow.shouldFollow(),
      scrollMessagesToBottom: () => {
        void hooks.onTick().then(() => hooks.scrollFollow.followIfSticky());
      },
      loadChannelData: reload,
      refreshAllTopics: loadTopics,
      onChannelsUpdated: (list) => {
        s.channels = reconcileKeyedArray(s.channels, decodeChannelList(list), (c) => c.id);
      },
      onAutoApproveUpdated: (enabled) => {
        if (s.cfgView.auto_approve !== enabled) {
          s.cfgView.auto_approve = enabled;
        }
      },
      onStatusChange: (_status, cls) => {
        s.streamStatus = reconcileValue(s.streamStatus, cls);
      },
      onStreamsChange: (nextStreams, nextQueued) => {
        s.streams = reconcileKeyedArray(s.streams, nextStreams, (st) => st.key);
        s.queuedCount = nextQueued;
      },
      onToast: (msg, level) => appStore.toast(msg, level || 'info'),
      onSessionsSSE: hooks.onSessionsSSE,
      onSchedulesSSE: hooks.onSchedulesSSE,
      onBriefingSSE: hooks.onBriefingSSE,
      onDismissPendingApproval: hooks.onDismissPendingApproval,
      ...syncHandlers,
    });

    const origDestroy = ctrl.destroy;

    return {
      ...ctrl,
      destroy: () => {
        cleanup();
        origDestroy();
      },
    };
  };

  const prepareSubRoute = (currentSub: string, routeSignal: AbortSignal | undefined) => {
    maps.routeAbort?.abort();
    const nextAbort = new AbortController();
    maps.routeAbort = nextAbort;
    maps.streamCtrl?.destroy();
    maps.streamCtrl = null;
    resetChannelScopedState(s, maps);
    hooks.closePopover();
    s.loading = true;

    const targetCh = parseChatSub(currentSub).channel;
    const isChatTarget = Boolean(targetCh && targetCh !== 'events');
    const hasCachedChannel = isChatTarget && s.channels.some((c) => c.id === targetCh);

    if (isChatTarget) {
      s.activeChannel = targetCh;
    }

    if (routeSignal?.aborted) {
      nextAbort.abort();

      return null;
    }

    routeSignal?.addEventListener('abort', () => nextAbort.abort(), { once: true });

    return { sig: nextAbort.signal, hasCachedChannel };
  };

  const initForSub = async (
    currentSub: string,
    routeSignal: AbortSignal | undefined,
    emitReceipts: () => void
  ) => {
    const prepared = prepareSubRoute(currentSub, routeSignal);

    if (!prepared) {
      return;
    }

    const { sig, hasCachedChannel } = prepared;

    try {
      if (!(hasCachedChannel || (await fetchChatRouteBootstrap(sig, s)))) {
        return;
      }

      const routeState = resolveInitialChatRouteState(currentSub, s.channels);
      s.activeChannel = routeState.nextChannel;
      s.focusedTopicID = routeState.initTopic;
      s.drawerTab = routeState.drawerTab;
      s.drawerOpen = routeState.drawerOpen;
      hooks.scrollFollow.resetForChannel();
      maps.streamCtrl = createBoundStreamController(sig, routeState.nextChannel, emitReceipts);
      s.streamStatus = maps.streamCtrl.getStatus();

      if (hasCachedChannel) {
        void fetchChatRouteBootstrap(sig, s, true);
      }

      void loadAllTopicsAction(s, maps);
      const deepMsgId = routeState.parsedSub.msgId || '';

      await loadChannelData(
        { skipScroll: Boolean(deepMsgId), forceScrollBottom: !deepMsgId },
        emitReceipts
      );

      if (sig.aborted) {
        return;
      }

      const jumped = await jumpToDeepLinkedMessage(
        hooks.getMsgListEl(),
        deepMsgId,
        (id) => {
          s.highlightedMsgId = id;
          setTimeout(() => {
            if (s.highlightedMsgId === id) {
              s.highlightedMsgId = '';
            }
          }, 2000);
        },
        hooks.onTick,
        () => hooks.scrollFollow.forceScrollToBottom()
      );

      if (restoreChatPosition(hooks.getMsgListEl(), s.activeChannel, s.focusedTopicID)) {
        hooks.scrollFollow.disengage();
      }

      clearDeepLinkHash(s.activeChannel);
      syncViewport(jumped);
    } finally {
      if (!sig.aborted) {
        s.loading = false;
      }
    }
  };

  const refreshChannelSilent = async (emitReceipts: () => void) => {
    const sig = maps.routeAbort?.signal;

    if (!sig || sig.aborted || !(await fetchChatRouteBootstrap(sig, s, true))) {
      return;
    }

    await loadChannelData({ skipScroll: true }, emitReceipts);
    void loadAllTopicsAction(s, maps);
  };

  return { syncViewport, onFocusInput, loadChannelData, initForSub, refreshChannelSilent };
}
