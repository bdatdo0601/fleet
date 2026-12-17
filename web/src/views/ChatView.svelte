<script lang="ts">
  import { onDestroy, onMount, tick, untrack } from 'svelte';
  import ChatComposer, { type ReplyTarget } from '../components/chat/ChatComposer.svelte';
  import ChatMessageList from '../components/chat/ChatMessageList.svelte';
  import ChatSessionsDrawer from '../components/chat/ChatSessionsDrawer.svelte';
  import ChatTopbar from '../components/chat/ChatTopbar.svelte';
  import ChatTopicsDrawer, {
    type BriefingBadgeState,
    type SchedulesBadgeState,
    type SessionsBadgeState,
  } from '../components/chat/ChatTopicsDrawer.svelte';
  import SvgIcon from '../components/SvgIcon.svelte';
  import { openSpawnSessionModal } from '../lib/agentsModals';
  import { syncWebPresence } from '../lib/api';
  import * as chatActions from '../lib/chat/chatActions';
  import * as chatHelpers from '../lib/chat/chatHelpers';
  import * as chatRoute from '../lib/chat/chatRoute';
  import {
    callWidgetMCPToolAction,
    createChatSendController,
    retryFrontierAction,
  } from '../lib/chat/chatSend';
  import {
    type EmbedContextPayload,
    embedContextKey,
    formatEmbedContextLabel,
    notifyParentEmbedReady,
    parseEmbedContextMessage,
  } from '../lib/chat/embedContext';
  import { openAssistantPermissionsModal, openAssistantSettingsModal } from '../lib/chat/modals';
  import { openSchedulesModal } from '../lib/chat/openSchedulesModal';
  import type { NormalizedScheduleItem } from '../lib/chat/schedules';
  import { createChatScrollFollow } from '../lib/chat/scrollFollow';
  import { formatAskInChatPrompt, summarizeDrawerBadge } from '../lib/chat/sessions';
  import { formatActivityHeadline } from '../lib/chat/stream';
  import * as topicActions from '../lib/chat/topicActions';
  import {
    type ChatDrawerTab,
    clampChatDrawerWidth,
    loadChatDrawerWidth,
    saveChatDrawerOpen,
    saveChatDrawerTab,
    saveChatDrawerWidth,
    type TopicRecord,
  } from '../lib/chat/topics';
  import { saveDetailVisibility } from '../lib/chat/work';
  import { getNumberProp, isJsonObject, isNumber, toJsonValue } from '../lib/decode';
  import { appStore } from '../lib/stores/app.svelte';
  import type { AgentSession, NavContext } from '../lib/types';
  import { ALERT_DANGER_CLS } from '../lib/uiClasses';

  interface Props {
    ctx?: Partial<NavContext>;
    sub?: string;
  }

  let { ctx, sub = '' }: Props = $props();

  const s = $state(chatActions.createInitialChatViewState());
  const maps = chatHelpers.createChatRuntimeMaps();

  let briefingBadge = $state<BriefingBadgeState | undefined>(undefined);
  let sessionsBadge = $state<SessionsBadgeState>({ count: 0, tone: 'none' });
  let schedulesBadge = $state<SchedulesBadgeState | undefined>(undefined);
  let sessionsListCache = $state<AgentSession[] | null>(null);
  let replyTarget = $state<ReplyTarget | null>(null);
  let drawerWidth = $state(loadChatDrawerWidth());
  let embedCtx = $state<EmbedContextPayload | null>(null);
  let embedDismissedKey = $state('');

  let msgListEl = $state<HTMLDivElement | null>(null);
  let msgListRef = $state<ChatMessageList | null>(null);
  let moreWrapEl = $state<HTMLDivElement | null>(null);
  let moreBtnEl = $state<HTMLButtonElement | null>(null);
  let composerRef = $state<ChatComposer | null>(null);
  let drawerRef = $state<ChatTopicsDrawer | null>(null);
  let sessionsRef = $state<ChatSessionsDrawer | null>(null);
  let drawerRootEl = $state<HTMLElement | null>(null);

  const scrollFollow = createChatScrollFollow((show) => {
    s.showJumpToLatest = show;
  });

  const isEventsFeed = $derived(s.activeChannel === 'events');

  const activeEmbedCtx = $derived(
    embedCtx && embedContextKey(embedCtx) !== embedDismissedKey ? embedCtx : null
  );

  const sandboxEnabled = $derived(Boolean(s.cfgView.sandbox?.enabled));
  const transcribeEnabled = $derived(Boolean(s.cfgView.transcribe?.enabled));

  const topicByID = $derived(new Map(s.channelTopics.filter((t) => t.id).map((t) => [t.id, t])));

  const drawerTopics = $derived(
    chatActions.applyPendingModelPatches(
      s.allTopicsLoaded ? s.allTopics : s.channelTopics,
      maps.pendingTopicModelPatch
    )
  );

  const mergedMessages = $derived(
    chatHelpers.buildMergedMessages(
      s.lastLoadedMsgs,
      s.optimisticMsgs,
      s.focusedTopicID,
      s.activeChannel,
      topicByID
    )
  );

  const visibleStreams = $derived(
    s.streams.filter(
      (st) =>
        st.visible &&
        (!(s.focusedTopicID.trim() && st.run.topic_id) ||
          st.run.topic_id === s.focusedTopicID.trim())
    )
  );

  const hasActiveRun = $derived(visibleStreams.length > 0 || s.queuedCount > 0);

  const canSteerActiveRun = $derived(
    visibleStreams.some((st) => !st.run.stopping && Boolean(st.run.topic_id))
  );

  const cancellingAny = $derived(visibleStreams.some((st) => Boolean(st.run.stopping)));

  const activeRunHeadline = $derived(
    visibleStreams[0]
      ? formatActivityHeadline(visibleStreams[0].run, s.queuedCount)
      : s.queuedCount > 0
        ? `Queued (${s.queuedCount})`
        : ''
  );

  const activeTopicObj = $derived(s.focusedTopicID ? topicByID.get(s.focusedTopicID) ?? null : null);

  const drawerSummary = $derived(
    summarizeDrawerBadge({
      topics: drawerTopics,
      sessions: sessionsListCache,
      overviewAgents: appStore.overview?.agents ?? null,
    })
  );

  const lastTopicsNeeds = $derived(
    drawerTopics.some((t) => (t.status === 'ongoing' || !t.status) && t.attention_state === 'needs_user')
  );

  const effectiveBriefingBadge = $derived<BriefingBadgeState>(
    briefingBadge ?? {
      count: Math.max(0, Number(appStore.overview?.assistant?.briefing_count || 0)),
      actionCount: Math.max(0, Number(appStore.overview?.assistant?.briefing_action_count || 0)),
    }
  );

  const effectiveSchedulesBadge = $derived.by<SchedulesBadgeState>(() => {
    if (schedulesBadge !== undefined) {
      return schedulesBadge;
    }

    const asstVal = toJsonValue(appStore.overview?.assistant);
    const asstObj = isJsonObject(asstVal) ? asstVal : null;

    if (!asstObj) {
      return { count: 0 };
    }

    const fallback = isNumber(asstObj.active_schedules)
      ? asstObj.active_schedules
      : getNumberProp(asstObj, 'enabled_timers');

    return { count: Math.max(0, Number(fallback || 0)) };
  });

  const doNavigate = (hash: string) => (ctx?.navigate ? ctx.navigate(hash) : appStore.navigate(hash));
  const doRefresh = () => void (ctx?.refresh ? ctx.refresh() : appStore.refresh());

  const syncSelectedModel = () => {
    s.selectedModel = chatHelpers.resolveSelectedModelForView({
      focusedTopicID: s.focusedTopicID,
      topicByID,
      channelId: s.activeChannel,
      storage: 'localStorage' in globalThis ? localStorage : null,
    });
  };

  const emitReceipts = () => chatHelpers.emitChatReadReceipts(s, mergedMessages);

  const routeCtrl = chatRoute.createChatRouteController(s, maps, {
    scrollFollow,
    isListEmpty: () => mergedMessages.length === 0,
    onTick: () => tick(),
    syncSelectedModel,
    getTopicByID: () => topicByID,
    getDrawerRootEl: () => drawerRootEl,
    getMsgListEl: () => msgListEl,
    closePopover: () => msgListRef?.closePopover(),
    onSessionsSSE: (type, payload) => sessionsRef?.handleSSE(type, payload),
    onSchedulesSSE: () => undefined,
    onBriefingSSE: (type) => drawerRef?.handleBriefingSSE(type),
    onDismissPendingApproval: (id) => chatActions.dismissApprovalInState(s, maps, id, emitReceipts),
  });

  const loadChannelData = (opts: chatRoute.LoadChannelOpts = {}) =>
    routeCtrl.loadChannelData(opts, emitReceipts);

  const actionCb: chatActions.ChatActionCallbacks = {
    getSignal: () => maps.routeAbort?.signal,
    getDrawerChannelFilter: () => drawerRef?.getChannelFilter() || 'all',
    onFocusTopic: setFocusedTopic,
    onLoadChannelData: loadChannelData,
    onLoadAllTopics: () => chatActions.loadAllTopicsAction(s, maps),
    onNavigate: doNavigate,
    onRefreshChannels: () => void maps.streamCtrl?.refreshChannelsNow(),
    onClearLocalChannelState: () => {
      s.optimisticMsgs = [];
      maps.recentMessageUpserts.clear();
      maps.retryInfoByClientID.clear();
      maps.streamCtrl?.clearAllStreams();
    },
    syncSelectedModel,
  };

  async function setFocusedTopic(topicID: string) {
    s.focusedTopicID = topicID || '';
    chatActions.saveTopicStorage(s.activeChannel, s.focusedTopicID);
    appStore.activeChatTopic = s.focusedTopicID;
    syncWebPresence();
    chatHelpers.clearDeepLinkHash(s.activeChannel);

    if ('window' in globalThis && window.innerWidth <= 900) {
      drawerRef?.setOpen(false);
    }

    syncSelectedModel();
    await loadChannelData({ forceScrollBottom: true });
  }

  const handleRunScheduleNow = async (item: NormalizedScheduleItem) => {
    if (item.id === 'builtin:topic_lifecycle') {
      await topicActions.tidyTopicsAction(actionCb);
    }
  };

  const openJobsModal = () =>
    openSchedulesModal({
      channel: s.activeChannel,
      topics: drawerTopics,
      onNavigate: doNavigate,
      onPrefillChat: handlePrefillChat,
      onOpenSettings: (tab) =>
        openAssistantSettingsModal(doRefresh, doNavigate, {
          initialTab: chatHelpers.parseSettingsTab(tab),
        }),
      onBadgeChange: (info) => {
        schedulesBadge = { count: info.count };
      },
      onRunNow: handleRunScheduleNow,
    });

  const chatSend = createChatSendController(s, maps, {
    getTopicByID: () => topicByID,
    clearComposerAfterSend: (expected) => composerRef?.clearAfterSend(expected),
    clearComposerReplyAndInput: () => composerRef?.clearReplyAndInput(),
    acquireQuickLocation: () =>
      composerRef ? composerRef.acquireQuickLocationForSend() : Promise.resolve(null),
    hasComposer: () => Boolean(composerRef),
    onScrollToBottom: () => scrollFollow.forceScrollToBottom(),
    onTick: () => tick(),
    onLoadChannelData: loadChannelData,
    onMergeTopics: (src, dst) => chatActions.mergeTopicsAction(s, actionCb, src, dst),
    onMergeTopicsBatch: (srcs, dst) => topicActions.mergeTopicsBatchAction(s, actionCb, srcs, dst),
    onMoveTopicChannel: (t, ch) => topicActions.moveTopicChannelAction(s, actionCb, t, ch),
    onPatchTopicStatus: (t, st) => chatActions.patchTopicAction(s, actionCb, t.id, { status: st }, t.channel_id),
    onTidyTopics: () => topicActions.tidyTopicsAction(actionCb).then(() => undefined),
    onCancelRun: () => maps.streamCtrl?.cancelStreamRun(visibleStreams[0]?.key || s.focusedTopicID, s.focusedTopicID),
    onOpenSchedules: openJobsModal,
    onOpenSpawnModal: openSpawnSessionModal,
    onOpenActionPopover: (popover) => composerRef?.openActionPopover(popover),
    onClearTopicFocus: () => setFocusedTopic(''),
    onToast: (msg, level) => appStore.toast(msg, level),
    getEmbedContext: () => activeEmbedCtx,
    getTimezone: () => Intl.DateTimeFormat().resolvedOptions().timeZone || '',
  });

  let prevSub = untrack(() => sub);
  let prevEpoch = untrack(() => appStore.routeEpoch);
  let prevRefreshEpoch = untrack(() => appStore.refreshEpoch);

  $effect(() => {
    const curSub = sub;
    const curEpoch = appStore.routeEpoch;

    if (curSub !== prevSub || curEpoch !== prevEpoch) {
      prevSub = curSub;
      prevEpoch = curEpoch;

      if (chatRoute.parseChatSub(curSub).channel === 'events') {
        doNavigate('#overview/events');

        return;
      }

      void routeCtrl.initForSub(curSub, ctx?.signal, emitReceipts);
    }
  });

  $effect(() => {
    const curRefresh = appStore.refreshEpoch;

    if (curRefresh !== prevRefreshEpoch) {
      prevRefreshEpoch = curRefresh;
      void routeCtrl.refreshChannelSilent(emitReceipts);
    }
  });

  function toggleDrawerTabShortcut(tab: ChatDrawerTab) {
    if (s.drawerOpen && drawerRef?.getActiveTab() === tab) {
      drawerRef?.setOpen(false);
    } else {
      drawerRef?.setActiveTab(tab);
      drawerRef?.setOpen(true);
    }
  }

  const handleToggleDrawer = () => {
    if (!s.drawerOpen && drawerSummary.sessionsTone === 'needs' && !lastTopicsNeeds) {
      drawerRef?.setActiveTab('sessions');
      drawerRef?.setOpen(true);
    } else {
      drawerRef?.toggle();
    }
  };

  const handlePrefillChat = (promptText: string) => {
    if ('window' in globalThis && window.innerWidth <= 900) {
      drawerRef?.setOpen(false);
    }

    composerRef?.prefillText(promptText);
  };

  const handleDrawerFocusTopic = (tid: string, topObj?: TopicRecord | null) => {
    const targetCh = topObj?.channel_id || '';

    if (tid && targetCh && targetCh !== s.activeChannel) {
      if ('window' in globalThis && window.innerWidth <= 900) {
        drawerRef?.setOpen(false);
      }

      doNavigate(`#chat/${encodeURIComponent(targetCh)}?topic=${encodeURIComponent(tid)}`);

      return;
    }

    void setFocusedTopic(tid);
  };

  onMount(() => {
    if (chatRoute.parseChatSub(sub).channel === 'events') {
      doNavigate('#overview/events');
    } else {
      void routeCtrl.initForSub(sub, ctx?.signal, emitReceipts);
    }

    let removeEmbedListener: (() => void) | null = null;

    if ('window' in globalThis && window.parent !== window) {
      const onEmbedMessage = (event: MessageEvent<unknown>) => {
        const parsed = parseEmbedContextMessage(
          {
            origin: event.origin,
            source: event.source,
            data: toJsonValue(event.data),
          },
          window.location.origin
        );

        if (!parsed.handled) {
          return;
        }

        embedCtx = parsed.context;

        if (!parsed.context) {
          embedDismissedKey = '';
        }
      };

      window.addEventListener('message', onEmbedMessage);
      notifyParentEmbedReady();
      removeEmbedListener = () => window.removeEventListener('message', onEmbedMessage);
    }

    const unbindWindow = chatRoute.bindChatViewWindowEvents({
      isMoreMenuOpen: () => s.moreMenuOpen,
      getMoreWrapEl: () => moreWrapEl,
      getMoreBtnEl: () => moreBtnEl,
      closeMoreMenu: () => { s.moreMenuOpen = false; },
      hasPopover: () => msgListRef?.hasPopover() ?? false,
      closePopover: () => msgListRef?.closePopover(),
      onOpenInbox: () => doNavigate('#overview/inbox'),
      onToggleDrawer: () => drawerRef?.toggle(),
      onToggleDrawerTab: toggleDrawerTabShortcut,
      onResize: () => {
        routeCtrl.syncViewport(false);
        drawerWidth = clampChatDrawerWidth(drawerWidth, window.innerWidth);
      },
      onUserActive: emitReceipts,
    });

    return () => {
      unbindWindow();
      removeEmbedListener?.();
    };
  });

  onDestroy(() => chatHelpers.destroyChatRuntime(maps));
</script>

{#if s.loadError}
  <div class={ALERT_DANGER_CLS}>Unable to load assistant: {s.loadError}</div>
{:else}
  <div
    class="relative flex flex-col flex-1 basis-0 min-h-0 w-full h-full bg-bg overflow-clip"
    data-drawer-open={s.drawerOpen ? '' : undefined}
    style={`--chat-drawer-w: ${drawerWidth}px;`}
  >
    <ChatTopbar
      viewState={s} {drawerSummary} briefingBadge={effectiveBriefingBadge} schedulesBadgeCount={effectiveSchedulesBadge.count}
      {sandboxEnabled} {isEventsFeed} {activeTopicObj}
      bind:moreWrapEl bind:moreBtnEl
      onOpenMenu={() => ctx?.openMenu?.()}
      onNavigate={doNavigate}
      onNewChannel={() => chatActions.openNewChannelModalAction(doNavigate)}
      onOpenInbox={() => doNavigate('#overview/inbox')}
      onToggleBriefing={() => toggleDrawerTabShortcut('briefing')}
      onToggleDrawer={handleToggleDrawer}
      onOpenWorkspace={() => chatActions.openWorkspaceModalAction(s, actionCb)}
      onResetChannel={() => void chatActions.resetChannelAction(s, actionCb)}
      onBeforeOpenMoreMenu={() => composerRef?.closeActionsMenu()}
      onApplyModel={(m) => void chatActions.applyModelSelectionAction(s, maps, m, syncSelectedModel, loadChannelData)}
      onChangeDetailVisibility={(v) => { s.detailVisibility = saveDetailVisibility(v); }}
      onOpenPermissions={() => openAssistantPermissionsModal(doRefresh)}
      onOpenJobsTab={openJobsModal}
      onOpenSettings={() => openAssistantSettingsModal(doRefresh, doNavigate)}
      onRevokeFrontierGrant={() => void chatActions.revokeChannelGrantAction(s, actionCb, 'frontier')}
      onRevokeAuthGrant={() => void chatActions.revokeChannelGrantAction(s, actionCb, 'auth')}
      onClearFocusedTopic={() => void setFocusedTopic('')}
      onToggleFocusedTopicDone={(tid, nextStatus) => void chatActions.patchTopicAction(s, actionCb, tid, { status: nextStatus })}
      onToggleTopicApprovalPolicy={(tid, nextPolicy) => void chatActions.patchTopicAction(s, actionCb, tid, { approval_policy: nextPolicy })}
    />

    <ChatMessageList
      bind:this={msgListRef} bind:msgListEl
      viewState={s} {scrollFollow} {isEventsFeed} {mergedMessages} {visibleStreams} {topicByID}
      inFlightApprovalIDs={maps.inFlightApprovalIDs}
      onSetReplyTarget={(msg) => composerRef?.setReplyTarget(msg)}
      onPatchTopic={(tid, patch) => chatActions.patchTopicAction(s, actionCb, tid, patch)}
      onFocusTopic={setFocusedTopic}
      onMergeTopics={(src, dst) => chatActions.mergeTopicsAction(s, actionCb, src, dst)}
      onMoveTopic={(m) =>
        chatActions.openMoveTopicModalAction(
          m,
          drawerTopics.length > 0 ? drawerTopics : s.channelTopics,
          async () => {
            await loadChannelData();
            void chatActions.loadAllTopicsAction(s, maps);
          }
        )
      }
      onSplitTopic={(msgId) => void chatActions.reassignMessageAction(msgId, '', true, loadChannelData)}
      onEscalateMessage={(msgId) => void topicActions.escalateMessageAction(msgId, actionCb)}
      onWidgetAction={(act, meta) => chatSend.sendChatDraft(null, act, meta, { widgetOrigin: true })}
      onRetryFrontier={(id, p, g) => retryFrontierAction(s.activeChannel, id, p, g)}
      onOpenLocationModal={(followUp) => composerRef?.openLocationModal(followUp)}
      onRetryOptimisticMessage={chatSend.retryOptimisticMessage}
      onRemoveOptimisticMessage={chatSend.removeOptimisticMessage}
      onCallMCPTool={(meta, name, args) => callWidgetMCPToolAction(s.activeChannel, meta, name, args)}
      onDismissApproval={(id) => chatActions.dismissApprovalInState(s, maps, id, emitReceipts)}
      onApprovalDecided={loadChannelData}
      onCancelStreamRun={(runKey, tid) => void maps.streamCtrl?.cancelStreamRun(runKey, tid)}
      onToggleWorkOpen={(runKey, isOpen) => maps.streamCtrl?.toggleWorkOpen(runKey, isOpen)}
      onToggleToolOpen={(runKey, stepKey, isOpen) => maps.streamCtrl?.toggleToolOpen(runKey, stepKey, isOpen)}
      onRetryLoad={() => { s.loading = true; s.channelLoadError = ''; void loadChannelData({ forceScrollBottom: true }); }}
    />

    <ChatComposer
      bind:this={composerRef} bind:replyTarget
      activeChannel={s.activeChannel} focusedTopicId={s.focusedTopicID} channelTopics={s.channelTopics} topicById={topicByID}
      {isEventsFeed} {sandboxEnabled} {transcribeEnabled}
      locationPrecision={s.cfgView.location?.precision || 'coarse'}
      {hasActiveRun} {canSteerActiveRun} cancellingRun={cancellingAny}
      selectedModel={s.selectedModel}
      hasVaultGrant={s.activeAuthGrants.some((g) => g.domain === 'vault')}
      {activeRunHeadline}
      onSend={(draft) => chatSend.sendChatDraft(draft)}
      onSendPrompt={(prompt) => chatSend.sendChatDraft(null, prompt)}
      onRunFastPath={(draft, fp) => chatSend.runComposerFastPath(draft, fp)}
      onExecuteActionForm={(popover, data) => chatSend.submitComposerActionForm(popover, data)}
      onSwitchChannel={(targetCh) => doNavigate(`#chat/${encodeURIComponent(targetCh)}`)}
      onQuickGrant={() => void chatSend.sendChatDraft(null, '/grant 30m')}
      onCancelRun={() => maps.streamCtrl?.cancelStreamRun(visibleStreams[0]?.key || s.focusedTopicID, s.focusedTopicID)}
      onBeforeOpenActionsMenu={() => { s.moreMenuOpen = false; }}
      onWorkspaceMutated={() => void chatActions.refreshWorkspaceCountAction(s, maps.routeAbort?.signal)}
      onFocusInput={() => routeCtrl.onFocusInput()}
    >
      {#snippet activityStrip()}
        {#if activeRunHeadline || activeEmbedCtx}
          <div class="flex flex-col gap-[6px]" role="status" aria-live="polite">
            {#if activeEmbedCtx}
              <div class="inline-flex max-w-full items-center gap-2 self-start rounded-full border border-border-strong bg-[color-mix(in_srgb,var(--accent)_10%,var(--surface))] px-2.5 py-1 text-xs text-text">
                <span class="truncate">{formatEmbedContextLabel(activeEmbedCtx)}</span>
                <button
                  type="button"
                  class="flex-none cursor-pointer border-0 bg-transparent p-0 text-xs leading-none text-text-soft hover:text-text"
                  aria-label="Dismiss view context"
                  title="Dismiss view context"
                  onclick={() => { embedDismissedKey = embedContextKey(activeEmbedCtx); }}
                >
                  ×
                </button>
              </div>
            {/if}
            {#if activeRunHeadline}
              <div class="flex items-center gap-2">
                <span class="flex-none w-2 h-2 rounded-full bg-accent animate-activity-pulse motion-reduce:animate-none" aria-hidden="true"></span>
                <span class="text-xs text-text-soft">{activeRunHeadline}</span>
              </div>
            {/if}
          </div>
        {:else}
          <div class="hidden" role="status" aria-live="polite"></div>
        {/if}
      {/snippet}
    </ChatComposer>

    <button
      type="button"
      class={`fixed right-0 bottom-24 max-[768px]:bottom-[84px] max-[768px]:min-h-10 z-[var(--z-floating)] inline-flex items-center gap-[5px] py-2 pr-[10px] pl-[11px] border border-r-0 rounded-l-[10px] backdrop-blur-[8px] text-text shadow-card cursor-pointer transition-[transform,opacity,padding-right,border-color] duration-150 hover:pr-[13px] hover:border-accent ${
        drawerSummary.sessionsTone === 'needs'
          ? 'border-warn bg-[color-mix(in_srgb,var(--warn)_12%,var(--surface))]'
          : drawerSummary.sessionsTone === 'running'
            ? 'border-[color-mix(in_srgb,var(--accent)_48%,var(--border-strong))] bg-[color-mix(in_srgb,var(--surface)_92%,transparent)]'
            : 'border-border-strong bg-[color-mix(in_srgb,var(--surface)_92%,transparent)]'
      }${s.drawerOpen ? ' opacity-0 pointer-events-none translate-x-full' : ''} kb-open:opacity-0 kb-open:pointer-events-none kb-open:translate-x-full`}
      title="Open Fleet Sessions (⌘⇧S / Ctrl+Shift+S)"
      aria-label="Open Sessions drawer"
      aria-expanded={s.drawerOpen && s.drawerTab === 'sessions' ? 'true' : 'false'}
      onclick={() => { drawerRef?.setActiveTab('sessions'); drawerRef?.setOpen(true); }}
    >
      <span class={drawerSummary.sessionsTone === 'needs' ? 'topic-dot topic-dot-needs' : drawerSummary.sessionsTone === 'running' ? 'topic-dot topic-dot-running' : drawerSummary.sessionsTone === 'open' ? 'topic-dot topic-dot-open' : 'hidden'}></span>
      <SvgIcon paths={['M4 17l6-6-6-6', 'M12 19h8']} className="w-[15px] h-[15px] flex-none" />
      <span class={drawerSummary.sessionsCount > 0 ? 'text-[11.5px] font-semibold font-mono' : 'hidden'}>
        {drawerSummary.sessionsCount > 0 ? String(drawerSummary.sessionsCount) : ''}
      </span>
    </button>

    <ChatTopicsDrawer
      bind:this={drawerRef} bind:drawerEl={drawerRootEl} bind:open={s.drawerOpen} bind:activeTab={s.drawerTab} bind:width={drawerWidth}
      channel={s.activeChannel} topics={drawerTopics}
      writableChannels={s.channels.filter((c) => c.id && c.id !== 'events')}
      focusedTopicId={s.focusedTopicID}
      briefingBadge={effectiveBriefingBadge} {sessionsBadge} keyboardActive={s.drawerKbActive}
      onOpenInbox={() => doNavigate('#overview/inbox')}
      onBriefingBadgeChange={(info) => { briefingBadge = info; }}
      onFocusTopic={handleDrawerFocusTopic}
      onCreateTopic={() => chatActions.openCreateTopicModalAction(s, actionCb)}
      onToggleStatus={(t, nextStatus) => void chatActions.patchTopicAction(s, actionCb, t.id, { status: nextStatus }, t.channel_id)}
      onTogglePin={(t) => void chatActions.patchTopicAction(s, actionCb, t.id, { pinned: !t.pinned }, t.channel_id)}
      onStopTopic={(tid, topObj) => chatActions.stopTopicAction(s, maps, tid, topObj, () => chatActions.loadAllTopicsAction(s, maps))}
      onMergeTopic={(src, dst) => void chatActions.mergeTopicsAction(s, actionCb, src.id, dst.id, src.channel_id)}
      onMergeTopicsBatch={(srcs, dst, title) => topicActions.mergeTopicsBatchAction(s, actionCb, srcs, dst, title)}
      onBatchStatus={(ids, status) => topicActions.batchUpdateTopicsAction(s, actionCb, ids, { status })}
      onMoveTopicChannel={(t, ch) => void topicActions.moveTopicChannelAction(s, actionCb, t, ch)}
      onTidyTopics={async () => { await topicActions.tidyTopicsAction(actionCb); }}
      onRenameTopic={(t, title) => void chatActions.patchTopicAction(s, actionCb, t.id, { title }, t.channel_id)}
      onToneChange={() => { s.toneRevision += 1; }}
      onTabChange={(tab) => saveChatDrawerTab(tab)}
      onOpenChange={(isOpen) => saveChatDrawerOpen(isOpen)}
      onWidthCommit={(w) => saveChatDrawerWidth(w)}
      onNavigate={doNavigate}
    >
      {#snippet sessionsPane()}
        <ChatSessionsDrawer
          bind:this={sessionsRef} active={s.drawerOpen && s.drawerTab === 'sessions'}
          onAskInChat={async (ag) => {
            if ('window' in globalThis && window.innerWidth <= 900) { drawerRef?.setOpen(false); }
            await chatSend.sendChatDraft(null, formatAskInChatPrompt(ag));
          }}
          onBadgeChange={(info) => { sessionsListCache = info.sessions; sessionsBadge = { count: info.count, tone: info.tone }; }}
        />
      {/snippet}
    </ChatTopicsDrawer>
  </div>
{/if}
