import { api, syncWebPresence } from '../api';
import { isNumber, readErrorMessage } from '../decode';
import { reconcileKeyedArray, reconcileValue } from '../reconcile';
import { appStore } from '../stores/app.svelte';
import type { ApprovalRecord } from '../types';
import {
  applyPendingModelPatches,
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
  extractAuthGrants,
  extractServerRuns,
  filterLoadedApprovals,
  scrollToMessageElement,
} from './chatHelpers';
import { buildChannelStreamController } from './chatSend';
import { mergeLoadedMessagesWithUpserts } from './messageSync';
import type { createChatScrollFollow } from './scrollFollow';
import type { SSEEventPayload } from './stream';
import { loadChatDrawerPrefs, mergeChannelTopicsSnapshot, type TopicRecord } from './topics';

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
  onSchedulesSSE: (type: string) => void;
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
  onToggleDrawerTab: (tab: 'briefing' | 'sessions' | 'jobs') => void;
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

export function resolveInitialFocusedTopic(
  isEventsFeed: boolean,
  parsedSub: ParsedChatSub | null,
  savedTopicID: string
) {
  if (isEventsFeed || parsedSub?.msgId) {
    return '';
  }

  return parsedSub?.topicId || savedTopicID || '';
}

export function resolveInitialChatRouteState(currentSub: string, channels: readonly ChannelInfo[]) {
  const parsedSub = parseChatSub(currentSub);
  const storage = 'localStorage' in globalThis ? globalThis.localStorage : null;
  const chatChannels = channels.filter((c) => c.id && c.id !== 'events');
  let nextChannel = parsedSub.channel || storage?.getItem('fleet_chat_channel') || 'general';

  if (nextChannel === 'events') {
    nextChannel = 'general';
  }

  if (!chatChannels.some((c) => c.id === nextChannel) && chatChannels.length > 0) {
    nextChannel = chatChannels[0].id;
  }

  storage?.setItem('fleet_chat_channel', nextChannel);
  appStore.activeChatChannel = nextChannel;
  const savedTopic = storage?.getItem(`fleet_chat_topic:${nextChannel}`) || '';
  const initTopic = resolveInitialFocusedTopic(nextChannel === 'events', parsedSub, savedTopic);

  if (storage && nextChannel !== 'events') {
    if (parsedSub.msgId) {
      storage.removeItem(`fleet_chat_topic:${nextChannel}`);
    } else if (parsedSub.topicId) {
      storage.setItem(`fleet_chat_topic:${nextChannel}`, parsedSub.topicId);
    }
  }

  appStore.activeChatTopic = initTopic;
  syncWebPresence();
  const winWidth = 'window' in globalThis ? window.innerWidth : 0;
  const prefs = loadChatDrawerPrefs(storage, winWidth);

  return {
    nextChannel,
    parsedSub,
    initTopic,
    drawerTab: prefs.tab,
    drawerOpen: prefs.open,
  };
}

function handleChatEscapeKey(deps: ChatWindowBindDeps, ev: KeyboardEvent) {
  if (deps.isMoreMenuOpen()) {
    ev.preventDefault();
    deps.closeMoreMenu();
    deps.getMoreBtnEl()?.focus();
  } else if (deps.hasPopover()) {
    deps.closePopover();
  }
}

function handleChatShortcutKey(deps: ChatWindowBindDeps, ev: KeyboardEvent) {
  if (!(ev.metaKey || ev.ctrlKey)) {
    return;
  }

  const key = ev.key.toLowerCase();

  if (ev.shiftKey && key === 'i') {
    ev.preventDefault();
    deps.onOpenInbox();
  } else if (ev.shiftKey && key === 'b') {
    ev.preventDefault();
    deps.onToggleDrawerTab('briefing');
  } else if (ev.shiftKey && (key === 's' || key === 'j')) {
    ev.preventDefault();
    deps.onToggleDrawerTab(key === 's' ? 'sessions' : 'jobs');
  } else if (!ev.shiftKey && key === 'j') {
    ev.preventDefault();
    deps.onToggleDrawer();
  }
}

export function bindChatViewWindowEvents(deps: ChatWindowBindDeps) {
  const onDocClick = (ev: MouseEvent) => {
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

  const onKeyDown = (ev: KeyboardEvent) => {
    if (ev.key === 'Escape') {
      handleChatEscapeKey(deps, ev);

      return;
    }

    handleChatShortcutKey(deps, ev);
  };

  document.addEventListener('click', onDocClick);
  window.addEventListener('keydown', onKeyDown);
  window.addEventListener('resize', deps.onResize);
  window.addEventListener('fleet-user-active', deps.onUserActive);
  window.visualViewport?.addEventListener('resize', deps.onResize);
  window.visualViewport?.addEventListener('scroll', deps.onResize);

  return () => {
    document.removeEventListener('click', onDocClick);
    window.removeEventListener('keydown', onKeyDown);
    window.removeEventListener('resize', deps.onResize);
    window.removeEventListener('fleet-user-active', deps.onUserActive);
    window.visualViewport?.removeEventListener('resize', deps.onResize);
    window.visualViewport?.removeEventListener('scroll', deps.onResize);
  };
}

export function fetchChannelDataRequests(
  activeChannel: string,
  focusedTopicID: string,
  signal: AbortSignal | undefined
) {
  const qTopic = focusedTopicID ? `&topic_id=${encodeURIComponent(focusedTopicID)}` : '';

  return Promise.all([
    api<ChannelMessagesPayload>(
      'GET',
      `/v1/assistant/messages?channel=${encodeURIComponent(activeChannel)}&limit=100${qTopic}`,
      undefined,
      { signal }
    ),
    api<{ approvals?: ApprovalRecord[] }>(
      'GET',
      `/v1/assistant/approvals?status=pending&channel=${encodeURIComponent(activeChannel)}&active_only=1&limit=50`,
      undefined,
      { signal }
    ),
  ]);
}

export function applyChannelPayloadToState(
  s: ChatViewState,
  maps: ChatRuntimeMaps,
  msgRes: ChannelMessagesPayload,
  approvals: ApprovalRecord[] | undefined,
  seq: number,
  syncSelectedModel: () => void
) {
  const nextApprovals = filterLoadedApprovals(
    approvals,
    s.activeChannel,
    s.focusedTopicID,
    maps.decidedApprovalIDs
  );

  s.pendingApprovals = reconcileKeyedArray(s.pendingApprovals, nextApprovals, (a) => a.id);
  s.frontierGrant = reconcileValue(s.frontierGrant, msgRes.grant || null);
  s.activeAuthGrants = reconcileKeyedArray(
    s.activeAuthGrants,
    extractAuthGrants(msgRes),
    (g) => `${g.domain || ''}:${g.mode || ''}:${g.expires_at || ''}`
  );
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

  syncSelectedModel();

  maps.streamCtrl?.setQueuedCount(msgRes.queued_count || 0);
  maps.streamCtrl?.syncServerActiveRuns(extractServerRuns(msgRes), snapshotSeq);
  void refreshWorkspaceCountAction(s, maps.routeAbort?.signal);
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

async function jumpToDeepLinkedMessage(
  msgListEl: HTMLElement | null,
  deepMsgId: string,
  onHighlight: (id: string) => void,
  onTick: () => Promise<void>,
  onForceScrollBottom: () => void
) {
  if (!(deepMsgId && msgListEl)) {
    return false;
  }

  await onTick();
  let jumped = false;

  if (scrollToMessageElement(msgListEl, deepMsgId, 'auto')) {
    jumped = true;
    onHighlight(deepMsgId);
  } else {
    onForceScrollBottom();
  }

  return jumped;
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

  const commitLoadedChannelPayload = async (
    msgRes: ChannelMessagesPayload,
    approvals: ApprovalRecord[] | undefined,
    seq: number,
    opts: LoadChannelOpts,
    wasEmpty: boolean,
    emitReceipts?: () => void
  ) => {
    applyChannelPayloadToState(s, maps, msgRes, approvals, seq, hooks.syncSelectedModel);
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

  const syncTopicsAndCheckMissing = (rawTopics: TopicRecord[] | undefined) => {
    const nextTopics = applyPendingModelPatches(
      Array.isArray(rawTopics) ? rawTopics : [],
      maps.pendingTopicModelPatch
    );

    s.channelTopics = reconcileKeyedArray(s.channelTopics, nextTopics, (t) => t.id);

    if (s.allTopicsLoaded) {
      const merged = mergeChannelTopicsSnapshot(s.allTopics, s.activeChannel, nextTopics);
      s.allTopics = reconcileKeyedArray(s.allTopics, merged, (t) => t.id);
    }

    if (s.focusedTopicID && !nextTopics.some((t) => t.id === s.focusedTopicID)) {
      s.focusedTopicID = '';
      saveTopicStorage(s.activeChannel, '');
      clearDeepLinkHash(s.activeChannel);

      return true;
    }

    return false;
  };

  const loadChannelData = async (opts: LoadChannelOpts = {}, emitReceipts?: () => void) => {
    const seq = ++maps.channelLoadSeq;
    const wasEmpty = hooks.isListEmpty();

    try {
      const [msgRes, aprRes] = await fetchChannelDataRequests(
        s.activeChannel,
        s.focusedTopicID,
        maps.routeAbort?.signal
      );

      if (seq !== maps.channelLoadSeq || maps.routeAbort?.signal.aborted) {
        return;
      }

      if (syncTopicsAndCheckMissing(msgRes.topics)) {
        await loadChannelData(opts, emitReceipts);

        return;
      }

      await commitLoadedChannelPayload(msgRes, aprRes.approvals, seq, opts, wasEmpty, emitReceipts);
    } catch (err) {
      const aborted =
        (err instanceof Error && err.name === 'AbortError') ||
        Boolean(maps.routeAbort?.signal.aborted);

      handleChannelLoadError(s, maps, readErrorMessage(err, 'Unknown error'), aborted, seq);
    }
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

    const parsedSub = parseChatSub(currentSub);
    const targetCh = parsedSub.channel;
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

  const applySubRouteState = (sig: AbortSignal, currentSub: string, emitReceipts: () => void) => {
    const routeState = resolveInitialChatRouteState(currentSub, s.channels);
    s.activeChannel = routeState.nextChannel;
    s.focusedTopicID = routeState.initTopic;
    s.drawerTab = routeState.drawerTab;
    s.drawerOpen = routeState.drawerOpen;
    hooks.scrollFollow.resetForChannel();
    maps.streamCtrl = buildChannelStreamController(s, maps, {
      signal: sig,
      channel: routeState.nextChannel,
      initialStreamStatus: appStore.sseStatus,
      getTopicByID: hooks.getTopicByID,
      shouldFollow: () => hooks.scrollFollow.shouldFollow(),
      followIfSticky: () => hooks.scrollFollow.followIfSticky(),
      onTick: hooks.onTick,
      loadChannelData: () => loadChannelData({}, emitReceipts),
      loadAllTopics: () => loadAllTopicsAction(s, maps),
      syncSelectedModel: hooks.syncSelectedModel,
      onToast: (msg, level) => appStore.toast(msg, level || 'info'),
      onSessionsSSE: hooks.onSessionsSSE,
      onSchedulesSSE: hooks.onSchedulesSSE,
      onBriefingSSE: hooks.onBriefingSSE,
      onDismissPendingApproval: hooks.onDismissPendingApproval,
    });
    s.streamStatus = maps.streamCtrl.getStatus();

    return routeState.parsedSub.msgId || '';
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

      const deepMsgId = applySubRouteState(sig, currentSub, emitReceipts);

      if (hasCachedChannel) {
        void fetchChatRouteBootstrap(sig, s, true);
      }

      void loadAllTopicsAction(s, maps);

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

    if (!sig || sig.aborted) {
      return;
    }

    if (!(await fetchChatRouteBootstrap(sig, s, true))) {
      return;
    }

    await loadChannelData({ skipScroll: true }, emitReceipts);
    void loadAllTopicsAction(s, maps);
  };

  return { syncViewport, onFocusInput, loadChannelData, initForSub, refreshChannelSilent };
}
