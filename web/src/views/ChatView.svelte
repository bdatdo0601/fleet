<script lang="ts">
  import { onDestroy, onMount, tick, untrack } from "svelte";
  import ChatApprovalCard from "../components/chat/ChatApprovalCard.svelte";
  import ChatComposer, { type ComposerDraftState, type ReplyTarget } from "../components/chat/ChatComposer.svelte";
  import ChatMarkdown from "../components/chat/ChatMarkdown.svelte";
  import ChatMessageBubble from "../components/chat/ChatMessageBubble.svelte";
  import ChatSchedulesDrawer from "../components/chat/ChatSchedulesDrawer.svelte";
  import ChatSessionsDrawer from "../components/chat/ChatSessionsDrawer.svelte";
  import ChatTopicsDrawer, { type SchedulesBadgeState, type SessionsBadgeState } from "../components/chat/ChatTopicsDrawer.svelte";
  import ChatWorkTimeline from "../components/chat/ChatWorkTimeline.svelte";
  import MoveTopicModal from "../components/chat/MoveTopicModal.svelte";
  import NewChannelModal from "../components/chat/NewChannelModal.svelte";
  import NewTopicModal from "../components/chat/NewTopicModal.svelte";
  import SvgIcon from "../components/SvgIcon.svelte";
  import { api, isUserActivelyViewing, syncWebPresence } from "../lib/api";
  import {
    channelModelStorageKey,
    MODEL_CHOICES,
    parseChatSub,
    resolveInitialFocusedTopic,
    resolveSelectedModelForView,
    scrollMessageIntoContainer,
  } from "../lib/chat/chatHelpers";
  import { isSlashRevoke, parseSlashGrant } from "../lib/chat/composer";
  import { buildClientContextPayload, loadLocationOptIn } from "../lib/chat/location";
  import { formatChannelOptionLabel } from "../lib/chat/messages";
  import {
    openAssistantPermissionsModal,
    openAssistantSettingsModal,
    openSandboxWorkspaceModal,
  } from "../lib/chat/modals";
  import { formatAskInChatPrompt, summarizeDrawerBadge } from "../lib/chat/sessions";
  import {
    type ActiveRunState,
    type ChatStreamController,
    type ConfirmedMessageEntry,
    classifyStreamStatusDot,
    createChatStreamController,
    formatActivityHeadline,
    mergeChatMessages,
    messageDOMKey,
    type ChatMessage as StreamChatMessage,
    type StreamEntrySnapshot,
    type StreamStatusClassification,
    shortModelName,
  } from "../lib/chat/stream";
  import {
    type ChatDrawerTab,
    loadChatDrawerPrefs,
    loadTopicToneOverride,
    mergeChannelTopicsSnapshot,
    parseSlashMerge,
    resolveTopicTone,
    saveChatDrawerOpen,
    saveChatDrawerTab,
    saveTopicToneOverride,
    sortTopicsForDrawer,
    TOPIC_COLOR_PALETTE,
    type TopicRecord,
    topicDotClass,
  } from "../lib/chat/topics";
  import {
    DETAIL_VISIBILITY_OPTIONS,
    type DetailVisibility,
    loadDetailVisibility,
    saveDetailVisibility,
  } from '../lib/chat/work';
  import {
    getNumberProp,
    getStringProp,
    isJsonArray,
    isJsonObject,
    isNumber,
    isString,
    type JsonObject,
    type JsonValue,
    readErrorMessage,
    readJsonObject,
    toJsonValue,
  } from '../lib/decode';
  import { openInboxModal } from '../lib/openInboxModal';
  import { appStore, sendReadReceipt } from '../lib/stores/app.svelte';
  import type {
    AgentSession,
    ApprovalRecord,
    ChatMessage,
    ChatWidget,
    NavContext,
  } from '../lib/types';

  interface ChannelInfo {
    id: string;
    title?: string;
    model?: string;
    attention_count?: number;
  }

  interface AuthGrantInfo {
    domain?: string;
    mode?: string;
    purpose?: string;
    expires_at?: string;
  }

  interface FrontierGrantInfo {
    turns_used?: number;
    max_turns?: number;
    cost_usd?: number;
  }

  interface OptimisticRetryInfo {
    payload?: JsonObject;
    model: string;
    fileIDs: string[];
  }

  interface Props {
    ctx?: Partial<NavContext>;
    sub?: string;
  }

  let { ctx, sub = "" }: Props = $props();

  let loading = $state(true);
  let loadError = $state("");
  let channels = $state<ChannelInfo[]>([]);

  let cfgView = $state<{
    configured?: boolean;
    auto_approve?: boolean;
    routing?: { mode?: string };
    sandbox?: { enabled?: boolean };
    transcribe?: { enabled?: boolean };
    location?: { precision?: string };
  }>({});

  let activeChannel = $state("general");
  let focusedTopicID = $state("");
  let channelTopics = $state<TopicRecord[]>([]);
  let allTopics = $state<TopicRecord[]>([]);
  let allTopicsLoaded = $state(false);
  let lastLoadedMsgs = $state<ChatMessage[]>([]);
  let optimisticMsgs = $state<ChatMessage[]>([]);
  let pendingApprovals = $state<ApprovalRecord[]>([]);
  let frontierGrant = $state<FrontierGrantInfo | null>(null);
  let activeAuthGrants = $state<AuthGrantInfo[]>([]);
  let streams = $state<StreamEntrySnapshot[]>([]);
  let queuedCount = $state(0);
  let streamStatus = $state<StreamStatusClassification>(classifyStreamStatusDot("connecting"));
  let detailVisibility = $state<DetailVisibility>(loadDetailVisibility());
  let selectedModel = $state("");
  let toneRevision = $state(0);
  let highlightedMsgId = $state("");
  let moreMenuOpen = $state(false);
  let workCount = $state(0);
  let sessionsBadge = $state<SessionsBadgeState>({ count: 0, tone: "none" });
  let schedulesBadge = $state<SchedulesBadgeState | undefined>(undefined);
  let sessionsListCache = $state<AgentSession[] | null>(null);
  let drawerOpen = $state(false);
  let drawerTab = $state<ChatDrawerTab>("topics");
  let drawerKbActive = $state(false);
  let sessionsSpawnOpen = $state(false);
  let replyTarget = $state<ReplyTarget | null>(null);
  let popoverTarget = $state<{ key: string; message: ChatMessage; topic: TopicRecord } | null>(null);

  let msgListEl = $state<HTMLDivElement | null>(null);
  let moreWrapEl = $state<HTMLDivElement | null>(null);
  let moreBtnEl = $state<HTMLButtonElement | null>(null);
  let composerRef = $state<ChatComposer | null>(null);
  let drawerRef = $state<ChatTopicsDrawer | null>(null);
  let sessionsRef = $state<ChatSessionsDrawer | null>(null);
  let schedulesRef = $state<ChatSchedulesDrawer | null>(null);
  let drawerRootEl = $state<HTMLElement | null>(null);

  let streamCtrl: ChatStreamController | null = null;
  let routeAbort: AbortController | null = null;
  let channelLoadSeq = 0;
  let allTopicsLoadSeq = 0;
  let optimisticSeq = 0;
  let topicModelPatchSeq = 0;
  const pendingTopicModelPatch = new Map<string, { seq: number; model: string }>();
  const confirmedSentMsgs = new Map<number, ConfirmedMessageEntry>();
  const confirmedChatMsgs = new Map<number, ChatMessage>();
  const retryInfoByClientID = new Map<string, OptimisticRetryInfo>();
  const decidedApprovalIDs = new Set<string>();
  const inFlightApprovalIDs = new Set<string>();
  const kbTimers = new Set<ReturnType<typeof setTimeout>>();

  const isEventsFeed = $derived(activeChannel === "events");
  const sandboxEnabled = $derived(Boolean(cfgView.sandbox?.enabled));
  const transcribeEnabled = $derived(Boolean(cfgView.transcribe?.enabled));

  const topicByID = $derived.by(() => {
    const map = new Map<string, TopicRecord>();

    for (const t of channelTopics) {
      if (t?.id) {
        map.set(t.id, t);
      }
    }

    return map;
  });

  const drawerTopics = $derived.by(() => {
    const base = allTopicsLoaded ? allTopics : channelTopics;

    if (pendingTopicModelPatch.size === 0) {
      return base;
    }

    return base.map((t) => {
      const pending = t ? pendingTopicModelPatch.get(t.id) : undefined;

      return pending ? { ...t, model: pending.model } : t;
    });
  });

  function toFallbackChatMessage(m: StreamChatMessage) {
    const out: ChatMessage = {
      role: m.role || 'assistant',
      content: m.content,
      topic_id: m.topic_id,
      reply_to_id: m.reply_to_id,
      source: m.source,
      created_at: m.created_at,
      model: m.model,
      prompt_tokens: m.prompt_tokens,
      cached_tokens: m.cached_tokens,
      completion_tokens: m.completion_tokens,
      cost_usd: m.cost_usd,
      _clientID: m._clientID,
      _serverID: m._serverID,
      _sendError: m._sendError,
      _afterMaxServerID: m._afterMaxServerID,
    };

    if (isNumber(m.id)) {
      out.id = m.id;
    }

    if (m._sendState === 'pending' || m._sendState === 'failed' || m._sendState === 'sent') {
      out._sendState = m._sendState;
    }

    if (isJsonArray(m.widgets)) {
      const widgets: ChatWidget[] = [];

      for (const w of m.widgets) {
        if (isJsonObject(w)) {
          widgets.push({
            kind: getStringProp(w, 'kind') || undefined,
            title: getStringProp(w, 'title') || undefined,
            html: getStringProp(w, 'html') || undefined,
            data: w.data,
          });
        }
      }

      out.widgets = widgets;
    }

    return out;
  }

  const mergedMessages = $derived.by(() => {
    const rawMerged = mergeChatMessages(
      lastLoadedMsgs,
      optimisticMsgs,
      confirmedSentMsgs,
      focusedTopicID
    );

    const byClient = new Map<string, ChatMessage>();
    const byServer = new Map<number, ChatMessage>();

    for (const m of lastLoadedMsgs) {
      if (isNumber(m.id)) {
        byServer.set(m.id, m);
      }
    }

    for (const m of optimisticMsgs) {
      if (m._clientID) {
        byClient.set(m._clientID, m);
      }
    }

    for (const [id, m] of confirmedChatMsgs) {
      if (!byServer.has(id)) {
        byServer.set(id, m);
      }
    }

    return rawMerged.map((m) => {
      if (m._clientID) {
        const hit = byClient.get(m._clientID);

        if (hit) {
          return hit;
        }
      }

      if (isNumber(m.id)) {
        const hit = byServer.get(m.id);

        if (hit) {
          return hit;
        }
      }

      return toFallbackChatMessage(m);
    });
  });

  const msgByID = $derived.by(() => {
    const map = new Map<number, ChatMessage>();

    for (const m of mergedMessages) {
      if (isNumber(m.id) && m.id > 0) {
        map.set(m.id, m);
      }
    }

    return map;
  });

  const visibleStreams = $derived.by(() => {
    const f = focusedTopicID.trim();

    return streams.filter((s) => s.visible && (!(f && s.run.topic_id ) || s.run.topic_id === f));
  });

  const hasActiveRun = $derived(visibleStreams.length > 0 || queuedCount > 0);
  const cancellingAny = $derived(visibleStreams.some((s) => Boolean(s.run.stopping)));

  const activeRunHeadline = $derived.by(() => {
    const primary = visibleStreams[0];

    if (primary) {
      return formatActivityHeadline(primary.run, queuedCount);
    }

    if (queuedCount > 0) {
      return `Queued (${queuedCount})`;
    }

    return "";
  });

  const activeTopicObj = $derived(focusedTopicID ? topicByID.get(focusedTopicID) ?? null : null);
  const activeChannelObj = $derived(channels.find((c) => c.id === activeChannel) ?? null);

  const defaultModelLabel = $derived.by(() => {
    if (activeChannelObj?.model) {
      return `Channel Default (${shortModelName(activeChannelObj.model)})`;
    }

    const mode = cfgView.routing?.mode || 'hybrid';

    if (mode === 'hybrid') {
      return 'Auto (Hybrid)';
    }

    if (mode === 'gate') {
      return 'Auto (HITL Gate)';
    }

    if (mode === 'auto') {
      return 'Auto (Unattended)';
    }

    return 'Channel / Default';
  });

  const modelOverrideLabel = $derived.by(() => {
    if (isEventsFeed) {
      return '';
    }

    const v = selectedModel.trim();

    if (!v) {
      return '';
    }

    return v === 'auto' ? 'Auto (Router)' : shortModelName(v);
  });

  const attentionChannels = $derived(
    channels.filter((ch) => ch.id !== activeChannel && Number(ch.attention_count || 0) > 0)
  );

  const showStatusBar = $derived(
    Boolean(streamStatus.bannerText) ||
      attentionChannels.length > 0 ||
      Boolean(cfgView.auto_approve) ||
      Boolean(frontierGrant) ||
      activeAuthGrants.length > 0 ||
      Boolean(modelOverrideLabel)
  );

  const drawerSummary = $derived.by(() =>
    summarizeDrawerBadge({
      topics: drawerTopics,
      sessions: sessionsListCache,
      overviewAgents: appStore.overview?.agents ?? null,
    })
  );

  const lastTopicsNeeds = $derived(
    drawerTopics.some((t) => (t.status === 'ongoing' || !t.status) && t.attention_state === 'needs_user')
  );

  const overviewInboxCount = $derived.by(() => {
    const asst = appStore.overview?.assistant;

    if (!asst) {
      return 0;
    }

    return Math.max(0, Number(asst.attention_count || 0) + Number(asst.unread_digest || 0));
  });

  const effectiveJobsCount = $derived.by(() => {
    if (schedulesBadge !== undefined) {
      return schedulesBadge.count;
    }

    const asstObj = readJsonObject(toJsonValue(appStore.overview?.assistant));

    if (!asstObj) {
      return 0;
    }

    const fallback = isNumber(asstObj.active_schedules)
      ? asstObj.active_schedules
      : getNumberProp(asstObj, 'enabled_timers');

    return Math.max(0, Number(fallback || 0));
  });

  const hostGrantLabel = $derived.by(() => {
    if (activeAuthGrants.length === 0) {
      return '';
    }

    const primary = activeAuthGrants[0];
    let scopeLabel = primary.mode || 'session';

    if (scopeLabel === 'session') {
      scopeLabel = 'Session';
    } else if (scopeLabel === 'topic') {
      scopeLabel = 'Topic';
    } else if (primary.expires_at) {
      const remMin = Math.max(1, Math.ceil((Date.parse(primary.expires_at) - Date.now()) / 60_000));
      scopeLabel = Number.isFinite(remMin) ? `${remMin}m left` : scopeLabel.replace('ttl_', '');
    } else {
      scopeLabel = scopeLabel.replace('ttl_', '');
    }

    const domainTag = activeAuthGrants.length > 1 ? `${activeAuthGrants.length} domains` : primary.domain || 'auth';

    return `Auth (${domainTag}) · ${scopeLabel} ×`;
  });

  function doNavigate(hash: string) {
    if (ctx?.navigate) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  function doRefresh() {
    if (ctx?.refresh) {
      void ctx.refresh();
    } else {
      void appStore.refresh();
    }
  }

  function trimApprovalSet(set: Set<string>) {
    while (set.size > 200) {
      const oldest = set.values().next().value;

      if (oldest === undefined) {
        break;
      }

      set.delete(oldest);
    }
  }

  function isNearBottom(threshold = 96) {
    if (!msgListEl) {
      return true;
    }

    return msgListEl.scrollHeight - msgListEl.scrollTop - msgListEl.clientHeight < threshold;
  }

  function scrollMessagesToBottom() {
    if (msgListEl) {
      msgListEl.scrollTop = msgListEl.scrollHeight;
    }
  }

  function clearDeepLinkHash() {
    if (
      globalThis.window !== undefined &&
      window.location?.hash?.includes('?') &&
      'history' in globalThis &&
      'replaceState' in history
    ) {
      history.replaceState(null, '', `#chat/${encodeURIComponent(activeChannel)}`);
    }
  }

  function syncSelectedModel() {
    selectedModel = resolveSelectedModelForView({
      focusedTopicID,
      topicByID,
      channelId: activeChannel,
      storage: 'localStorage' in globalThis ? localStorage : null,
    });
  }

  function emitVisibleChatReceipts() {
    if (!isUserActivelyViewing() || isEventsFeed) {
      return;
    }

    const approvalIDs = pendingApprovals.map((a) => a.id).filter(Boolean);

    if (focusedTopicID) {
      const messageIDs = mergedMessages
        .filter((m): m is ChatMessage & { id: number } => isNumber(m.id) && m.id > 0)
        .map((m) => m.id);

      if (messageIDs.length === 0 && approvalIDs.length === 0) {
        return;
      }

      void sendReadReceipt({ channelID: activeChannel, topicID: focusedTopicID, messageIDs, approvalIDs });

      return;
    }

    let upToMessageID = 0;

    for (const m of lastLoadedMsgs) {
      if (isNumber(m.id) && m.id > upToMessageID) {
        upToMessageID = m.id;
      }
    }

    if (upToMessageID <= 0 && approvalIDs.length === 0) {
      return;
    }

    void sendReadReceipt({ channelID: activeChannel, upToMessageID, approvalIDs });
  }

  function dismissPendingApproval(approvalID: string) {
    const cleanID = String(approvalID || '').trim();

    if (!cleanID) {
      return false;
    }

    decidedApprovalIDs.add(cleanID);
    inFlightApprovalIDs.delete(cleanID);
    trimApprovalSet(decidedApprovalIDs);
    const prevLen = pendingApprovals.length;
    pendingApprovals = pendingApprovals.filter((a) => a.id !== cleanID);

    if (pendingApprovals.length !== prevLen) {
      emitVisibleChatReceipts();

      return true;
    }

    return false;
  }

  async function refreshWorkspaceCount() {
    if (!sandboxEnabled || isEventsFeed) {
      return;
    }

    try {
      const res = await api<{ in?: unknown[]; out?: unknown[] }>(
        'GET',
        `/v1/assistant/sandbox/files?channel=${encodeURIComponent(activeChannel)}`,
        undefined,
        { signal: routeAbort?.signal }
      );

      workCount = (Array.isArray(res.in) ? res.in.length : 0) + (Array.isArray(res.out) ? res.out.length : 0);
    } catch {
      return;
    }
  }

  async function loadAllTopics() {
    const seq = ++allTopicsLoadSeq;

    try {
      const res = await api<{ topics?: TopicRecord[] }>('GET', '/v1/assistant/topics?channel=all', undefined, {
        signal: routeAbort?.signal,
      });

      if (seq !== allTopicsLoadSeq || routeAbort?.signal.aborted) {
        return;
      }

      let list = Array.isArray(res?.topics) ? res.topics : [];

      for (const [tid, pending] of pendingTopicModelPatch) {
        list = list.map((t) => (t.id === tid ? { ...t, model: pending.model } : t));
      }

      allTopics = list;
      allTopicsLoaded = true;
    } catch {
      return;
    }
  }

  interface ChannelMessagesPayload {
    topics?: TopicRecord[];
    messages?: ChatMessage[];
    grant?: FrontierGrantInfo | null;
    auth_grant?: AuthGrantInfo | null;
    host_exec_grant?: AuthGrantInfo | null;
    auth_grants?: AuthGrantInfo[] | null;
    queued_count?: number;
    active_runs?: ActiveRunState[];
    active_run?: ActiveRunState;
  }

  function applyLoadedTopics(rawTopics: TopicRecord[] | undefined) {
    const nextTopics = (Array.isArray(rawTopics) ? rawTopics : []).map((t) => {
      const pending = pendingTopicModelPatch.get(t.id);

      return pending ? { ...t, model: pending.model } : t;
    });

    channelTopics = nextTopics;

    if (allTopicsLoaded) {
      allTopics = mergeChannelTopicsSnapshot(allTopics, activeChannel, nextTopics);
    }

    return nextTopics;
  }

  function applyLoadedApprovals(rawApprovals: ApprovalRecord[] | undefined) {
    const allPending = (rawApprovals || []).filter(
      (a) => a && a.channel_id === activeChannel && !decidedApprovalIDs.has(a.id)
    );

    pendingApprovals = focusedTopicID
      ? allPending.filter((a) => a.topic_id === focusedTopicID || !a.topic_id)
      : allPending;
  }

  function extractAuthGrants(msgRes: ChannelMessagesPayload) {
    if (Array.isArray(msgRes.auth_grants) && msgRes.auth_grants.length > 0) {
      return msgRes.auth_grants;
    }

    if (msgRes.auth_grant) {
      return [msgRes.auth_grant];
    }

    if (msgRes.host_exec_grant) {
      return [msgRes.host_exec_grant];
    }

    return [];
  }

  function reconcileLoadedMessages(rawMessages: ChatMessage[] | undefined, seq: number) {
    const loaded = Array.isArray(rawMessages) ? rawMessages : [];

    for (const m of loaded) {
      if (isNumber(m.id)) {
        confirmedSentMsgs.delete(m.id);
        confirmedChatMsgs.delete(m.id);
      }
    }

    for (const [cid, rec] of confirmedSentMsgs) {
      if (rec && (rec.addedAtLoadSeq ?? 0) < seq) {
        confirmedSentMsgs.delete(cid);
        confirmedChatMsgs.delete(cid);
      }
    }

    lastLoadedMsgs = loaded;
    optimisticMsgs = optimisticMsgs.filter(
      (opt) => !(opt._serverID && loaded.some((m) => m.id === opt._serverID))
    );
  }

  function applyChannelMessagesPayload(
    msgRes: ChannelMessagesPayload,
    approvals: ApprovalRecord[] | undefined,
    seq: number,
  ) {
    applyLoadedApprovals(approvals);
    frontierGrant = msgRes.grant || null;
    activeAuthGrants = extractAuthGrants(msgRes);
    reconcileLoadedMessages(msgRes.messages, seq);

    syncSelectedModel();
    streamCtrl?.setQueuedCount(Number(msgRes.queued_count || 0));

    let serverRuns: ActiveRunState[] = [];

    if (Array.isArray(msgRes.active_runs)) {
      serverRuns = msgRes.active_runs;
    } else if (msgRes.active_run) {
      serverRuns = [msgRes.active_run];
    }

    streamCtrl?.syncServerActiveRuns(serverRuns);
    void refreshWorkspaceCount();
  }

  async function resetMissingFocusedTopic(
    nextTopics: TopicRecord[],
    opts: { skipScroll?: boolean; forceScrollBottom?: boolean },
  ) {
    if (!focusedTopicID || nextTopics.some((t) => t.id === focusedTopicID)) {
      return false;
    }

    focusedTopicID = '';

    if ('localStorage' in globalThis) {
      localStorage.removeItem(`fleet_chat_topic:${activeChannel}`);
    }

    clearDeepLinkHash();
    await loadChannelData(opts);

    return true;
  }

  function reportChannelLoadError(errMsg: string, seq: number) {
    if (seq === channelLoadSeq) {
      appStore.toast(`Failed loading channel messages: ${errMsg}`, 'error');
    }
  }

  async function loadChannelData(opts: { skipScroll?: boolean; forceScrollBottom?: boolean } = {}) {
    const seq = ++channelLoadSeq;
    const wasEmpty = mergedMessages.length === 0;
    const shouldScroll = !opts.skipScroll && (Boolean(opts.forceScrollBottom) || wasEmpty || isNearBottom());

    try {
      const qTopic = focusedTopicID ? `&topic_id=${encodeURIComponent(focusedTopicID)}` : '';

      const [msgRes, aprRes] = await Promise.all([
        api<ChannelMessagesPayload>(
          'GET',
          `/v1/assistant/messages?channel=${encodeURIComponent(activeChannel)}&limit=100${qTopic}`,
          undefined,
          { signal: routeAbort?.signal }
        ),
        api<{ approvals?: ApprovalRecord[] }>(
          'GET',
          `/v1/assistant/approvals?status=pending&channel=${encodeURIComponent(activeChannel)}&active_only=1&limit=50`,
          undefined,
          { signal: routeAbort?.signal }
        ),
      ]);

      if (seq !== channelLoadSeq || routeAbort?.signal.aborted) {
        return;
      }

      const nextTopics = applyLoadedTopics(msgRes.topics);

      if (await resetMissingFocusedTopic(nextTopics, opts)) {
        return;
      }

      applyChannelMessagesPayload(msgRes, aprRes.approvals, seq);
      await tick();

      if (shouldScroll) {
        scrollMessagesToBottom();
      }

      emitVisibleChatReceipts();
    } catch (err) {
      if ((err instanceof Error && err.name === 'AbortError') || routeAbort?.signal.aborted) {
        return;
      }

      reportChannelLoadError(readErrorMessage(err, 'Unknown error'), seq);
    }
  }

  async function setFocusedTopic(topicID: string) {
    focusedTopicID = topicID || "";

    if ("localStorage" in globalThis) {
      if (focusedTopicID) {
        localStorage.setItem(`fleet_chat_topic:${activeChannel}`, focusedTopicID);
      } else {
        localStorage.removeItem(`fleet_chat_topic:${activeChannel}`);
      }
    }

    appStore.activeChatTopic = focusedTopicID;
    syncWebPresence();
    clearDeepLinkHash();

    if (globalThis.window !== undefined && window.innerWidth <= 900) {
      drawerRef?.setOpen(false);
    }

    syncSelectedModel();
    await loadChannelData({ forceScrollBottom: true });
  }

  async function patchTopic(topicID: string, patch: JsonObject, topicChannel = activeChannel) {
    try {
      await api("PATCH", `/v1/assistant/topics/${encodeURIComponent(topicID)}`, patch);
      const isActiveChannel = !topicChannel || topicChannel === activeChannel;

      if (!isActiveChannel) {
        await loadAllTopics();
        void streamCtrl?.refreshChannelsNow();

        return;
      }

      if (isString(patch.status) && patch.status !== "ongoing" && focusedTopicID === topicID) {
        focusedTopicID = "";

        if ("localStorage" in globalThis) {
          localStorage.removeItem(`fleet_chat_topic:${activeChannel}`);
        }

        appStore.activeChatTopic = "";
        syncWebPresence();
      }

      await loadChannelData();
      void loadAllTopics();
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to update topic"), "error");
    }
  }

  async function mergeTopics(sourceID: string, targetID: string, topicChannel = activeChannel) {
    if (!(sourceID && targetID) || sourceID === targetID) {
      return;
    }

    try {
      const res = await api<{ topic?: TopicRecord }>(
        "POST",
        `/v1/assistant/topics/${encodeURIComponent(sourceID)}/merge`,
        { target_topic_id: targetID },
      );

      const merged = res?.topic;
      const isActiveChannel = !topicChannel || topicChannel === activeChannel;

      if (isActiveChannel && focusedTopicID === sourceID) {
        focusedTopicID = merged?.id || targetID;

        if ("localStorage" in globalThis) {
          localStorage.setItem(`fleet_chat_topic:${activeChannel}`, focusedTopicID);
        }

        appStore.activeChatTopic = focusedTopicID;
        syncWebPresence();
      }

      appStore.toast(`Merged into "${merged?.title || targetID}"`, "ok");

      if (!isActiveChannel) {
        await loadAllTopics();

        return;
      }

      await loadChannelData();
      void loadAllTopics();
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to merge topics"), "error");
    }
  }

  async function reassignMessage(msgID: number, topicID: string, split: boolean) {
    try {
      const res = await api<{ topic?: TopicRecord }>(
        "POST",
        `/v1/assistant/messages/${encodeURIComponent(String(msgID))}/topic`,
        { topic_id: topicID || "", split: Boolean(split) },
      );

      appStore.toast(
        split ? `Split into "${res?.topic?.title || "new topic"}"` : "Moved message to topic",
        "ok",
      );
      await loadChannelData();
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to move message"), "error");
    }
  }

  function openMoveTopicModal(m: ChatMessage) {
    if (!isNumber(m.id)) {
      return;
    }

    const msgId = m.id;
    const { ongoing, archived } = sortTopicsForDrawer(channelTopics);
    const choices = [...ongoing, ...archived].filter((t) => t.id !== m.topic_id);

    if (choices.length === 0) {
      appStore.toast("No other topics in this channel yet — splitting into a new topic", "info");
      void reassignMessage(msgId, "", true);

      return;
    }

    appStore.openModal("Move Message to Topic", MoveTopicModal, {
      choices,
      onMove: async (targetId: string) => {
        await reassignMessage(msgId, targetId, false);
      },
    });
  }

  function openNewChannelModal() {
    appStore.openModal("New Channel", NewChannelModal, {
      onCreated: (newId: string) => doNavigate(`#chat/${encodeURIComponent(newId)}`),
    });
  }

  function openCreateTopicModal() {
    const writable = channels.filter((c) => c.id && c.id !== "events");
    const choices = writable.length > 0 ? writable : [{ id: "general", title: "General" }];
    const drawerChFilter = drawerRef?.getChannelFilter() || "all";

    let defaultCh = choices[0].id;

    if (drawerChFilter !== "all" && choices.some((c) => c.id === drawerChFilter)) {
      defaultCh = drawerChFilter;
    } else if (choices.some((c) => c.id === activeChannel)) {
      defaultCh = activeChannel;
    }

    appStore.openModal("New Topic", NewTopicModal, {
      channelChoices: choices,
      defaultChannel: defaultCh,
      onCreated: async (targetCh: string, newTopicId: string) => {
        if (!newTopicId) {
          await loadChannelData();
          void loadAllTopics();

          return;
        }

        if (targetCh !== activeChannel) {
          doNavigate(`#chat/${encodeURIComponent(targetCh)}?topic=${encodeURIComponent(newTopicId)}`);

          return;
        }

        await setFocusedTopic(newTopicId);
        void loadAllTopics();
      },
    });
  }

  function maxLoadedServerID() {
    let maxID = 0;

    for (const m of lastLoadedMsgs) {
      if (isNumber(m.id) && m.id > maxID) {
        maxID = m.id;
      }
    }

    for (const cid of confirmedSentMsgs.keys()) {
      if (cid > maxID) {
        maxID = cid;
      }
    }

    return maxID;
  }

  async function resolveClientContextForSend(baseContext: JsonValue | undefined, needsLocation: boolean) {
    if (!(needsLocation && composerRef)) {
      return baseContext ?? null;
    }

    const tz = globalThis.Intl ? globalThis.Intl.DateTimeFormat().resolvedOptions().timeZone || "" : "";

    try {
      const locFix = await composerRef.acquireQuickLocationForSend();

      return buildClientContextPayload({
        optIn: loadLocationOptIn(),
        cached: locFix,
        precision: cfgView.location?.precision || "coarse",
        timezone: tz,
      });
    } catch {
      return buildClientContextPayload({ optIn: false, timezone: tz });
    }
  }

  async function dispatchOptimisticSend(
    optMsg: ChatMessage,
    msgPayloadBase: JsonObject,
    needsLocation: boolean,
  ) {
    const clientContext = await resolveClientContextForSend(msgPayloadBase.client_context, needsLocation);
    const msgPayload: JsonObject = { ...msgPayloadBase };

    if (clientContext) {
      msgPayload.client_context = toJsonValue(clientContext);
    }

    try {
      const res = await api<{ message?: ChatMessage }>("POST", "/v1/assistant/messages", msgPayload);
      const serverMsg = res?.message;

      if (serverMsg && isNumber(serverMsg.id) && serverMsg.id > 0) {
        confirmedChatMsgs.set(serverMsg.id, serverMsg);
        confirmedSentMsgs.set(serverMsg.id, {
          msg: serverMsg,
          addedAtLoadSeq: channelLoadSeq,
        });
        retryInfoByClientID.delete(optMsg._clientID || "");
        optimisticMsgs = optimisticMsgs.filter((m) => m._clientID !== optMsg._clientID);
        await tick();
        scrollMessagesToBottom();

        return;
      }

      retryInfoByClientID.delete(optMsg._clientID || "");
      optimisticMsgs = optimisticMsgs.filter((m) => m._clientID !== optMsg._clientID);
      await loadChannelData({ forceScrollBottom: true });
    } catch (err) {
      const errMsg = readErrorMessage(err, "Failed to send");

      if (optMsg._clientID) {
        const prevRetry = retryInfoByClientID.get(optMsg._clientID);
        retryInfoByClientID.set(optMsg._clientID, {
          payload: msgPayload,
          model: prevRetry?.model || selectedModel,
          fileIDs: prevRetry?.fileIDs || [],
        });
      }

      optimisticMsgs = optimisticMsgs.map((m) =>
        m._clientID === optMsg._clientID
          ? { ...m, _sendState: "failed", _sendError: errMsg }
          : m,
      );
      appStore.toast(errMsg, "error");
    }
  }

  function resolveTopicBySlug(tok: string) {
    const clean = String(tok || "").replace(/^\$/, "").trim().toLowerCase();

    if (!clean) {
      return null;
    }

    const exact = channelTopics.find((t) => String(t.slug || "").toLowerCase() === clean);

    if (exact) {
      return exact;
    }

    if (clean.length >= 3) {
      const matches = channelTopics.filter((t) => String(t.slug || "").toLowerCase().startsWith(clean));

      if (matches.length === 1) {
        return matches[0];
      }
    }

    return null;
  }

  async function tryHandleMergeCommand(text: string, isComposer: boolean, prevReply: ReplyTarget | null) {
    const mergeCmd = parseSlashMerge(text);

    if (!mergeCmd) {
      return false;
    }

    const srcTop = mergeCmd.sourceSlug
      ? resolveTopicBySlug(mergeCmd.sourceSlug)
      : topicByID.get(focusedTopicID || prevReply?.topicId || "") || null;

    const dstTop = resolveTopicBySlug(mergeCmd.targetSlug);

    if (!(srcTop && dstTop)) {
      appStore.toast("Usage: /merge $source $target (or focus/reply to source and use /merge $target)", "warn");

      return true;
    }

    if (isComposer) {
      composerRef?.clearReplyAndInput();
    }

    await mergeTopics(srcTop.id, dstTop.id);

    return true;
  }

  async function tryHandleGrantCommand(text: string, isComposer: boolean, prevReply: ReplyTarget | null) {
    const grantCmd = parseSlashGrant(text);

    if (!grantCmd) {
      return false;
    }

    const grantTopicID = focusedTopicID || prevReply?.topicId || "";

    if (isComposer) {
      composerRef?.clearReplyAndInput();
    }

    try {
      await api("POST", `/v1/assistant/channels/${encodeURIComponent(activeChannel)}/auth-grant`, {
        topic_id: grantTopicID,
        domain: "vault",
        mode: grantCmd.mode,
        purpose: grantCmd.purpose || "manual slash grant",
      });
      appStore.toast(`Domain authorization granted (vault · ${grantCmd.mode})`, "ok");
      await loadChannelData();
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to activate grant"), "error");
    }

    return true;
  }

  async function tryHandleRevokeCommand(text: string, isComposer: boolean, prevReply: ReplyTarget | null) {
    if (!isSlashRevoke(text)) {
      return false;
    }

    const revokeTopicID = focusedTopicID || prevReply?.topicId || "";

    if (isComposer) {
      composerRef?.clearReplyAndInput();
    }

    try {
      const q = revokeTopicID ? `?topic_id=${encodeURIComponent(revokeTopicID)}` : "";
      await api("DELETE", `/v1/assistant/channels/${encodeURIComponent(activeChannel)}/auth-grant${q}`);
      appStore.toast("Domain authorization grant revoked", "info");
      await loadChannelData();
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to revoke grant"), "error");
    }

    return true;
  }

  async function tryHandleSlashCommand(text: string, isComposer: boolean, prevReply: ReplyTarget | null) {
    if (await tryHandleMergeCommand(text, isComposer, prevReply)) {
      return true;
    }

    if (await tryHandleGrantCommand(text, isComposer, prevReply)) {
      return true;
    }

    return tryHandleRevokeCommand(text, isComposer, prevReply);
  }

  async function sendChatDraft(draft: ComposerDraftState | null, overrideText?: string) {
    const isComposer = draft !== null && overrideText === undefined;
    const prevFiles = isComposer ? draft.pendingFiles : [];
    const prevReply = isComposer ? draft.replyTarget : null;
    const text = (isComposer ? draft.rawText : String(overrideText || "")).trim();
    const fileIDs = isComposer ? prevFiles.map((f) => f.id) : [];

    if (!text && fileIDs.length === 0) {
      return;
    }

    if (await tryHandleSlashCommand(text, isComposer, prevReply)) {
      return;
    }

    if (isComposer) {
      composerRef?.clearAfterSend();
    }

    const targetTopicID = focusedTopicID || prevReply?.topicId || "";
    const targetReplyToID = prevReply?.msgId || 0;
    const clientID = `opt-${++optimisticSeq}-${Date.now()}`;
    const optFiles = prevFiles.map((f) => ({ ...f, url: f.url || `/v1/assistant/files/${f.id}` }));

    retryInfoByClientID.set(clientID, {
      model: selectedModel,
      fileIDs,
    });

    const optMsg: ChatMessage = {
      _clientID: clientID,
      _sendState: "pending",
      _sendError: "",
      _afterMaxServerID: maxLoadedServerID(),
      role: "user",
      channel_id: activeChannel,
      topic_id: targetTopicID,
      reply_to_id: targetReplyToID,
      content: text,
      source: "web",
      created_at: new Date().toISOString(),
      widgets: optFiles.length > 0 ? [{ kind: "files", data: { files: optFiles } }] : undefined,
    };

    optimisticMsgs = [...optimisticMsgs, optMsg];
    await tick();
    scrollMessagesToBottom();

    const payload: JsonObject = {
      channel: activeChannel,
      content: text,
      model: selectedModel,
      file_ids: fileIDs,
      topic_id: targetTopicID,
      reply_to_id: targetReplyToID,
    };

    if (isComposer && draft.sandboxMode !== "auto") {
      payload.sandbox_mode = draft.sandboxMode;
    }

    await dispatchOptimisticSend(optMsg, payload, true);
  }

  async function retryOptimisticMessage(optMsg: ChatMessage) {
    if (!optMsg || optMsg._sendState === "pending") {
      return;
    }

    const updated: ChatMessage = {
      ...optMsg,
      _sendState: "pending",
      _sendError: "",
      _afterMaxServerID: maxLoadedServerID(),
    };

    optimisticMsgs = optimisticMsgs.map((m) => (m._clientID === optMsg._clientID ? updated : m));

    const retryInfo = optMsg._clientID ? retryInfoByClientID.get(optMsg._clientID) : undefined;

    const payload: JsonObject = retryInfo?.payload || {
      channel: optMsg.channel_id || activeChannel,
      content: optMsg.content || "",
      model: retryInfo?.model || selectedModel,
      file_ids: retryInfo?.fileIDs || [],
      topic_id: optMsg.topic_id || "",
      reply_to_id: optMsg.reply_to_id || 0,
    };

    await dispatchOptimisticSend(updated, payload, !retryInfo?.payload);
  }

  function removeOptimisticMessage(clientId: string) {
    retryInfoByClientID.delete(clientId);
    optimisticMsgs = optimisticMsgs.filter((m) => m._clientID !== clientId);
  }

  async function saveTopicModelOverride(tid: string, nextModel: string) {
    const seq = ++topicModelPatchSeq;
    pendingTopicModelPatch.set(tid, { seq, model: nextModel });
    channelTopics = channelTopics.map((t) => (t.id === tid ? { ...t, model: nextModel } : t));

    try {
      const res = await api<{ topic?: TopicRecord }>(
        "PATCH",
        `/v1/assistant/topics/${encodeURIComponent(tid)}`,
        { model: nextModel },
      );

      const curPending = pendingTopicModelPatch.get(tid);

      if (curPending?.seq !== seq) {
        return;
      }

      pendingTopicModelPatch.delete(tid);
      const serverModel = res?.topic?.model || "";
      channelTopics = channelTopics.map((t) => (t.id === tid ? { ...t, model: serverModel } : t));

      if (allTopicsLoaded) {
        allTopics = allTopics.map((t) => (t.id === tid ? { ...t, model: serverModel } : t));
      }

      if (focusedTopicID === tid) {
        syncSelectedModel();
      }
    } catch (err) {
      const curPending = pendingTopicModelPatch.get(tid);

      if (curPending?.seq !== seq) {
        return;
      }

      pendingTopicModelPatch.delete(tid);
      appStore.toast(readErrorMessage(err, "Failed to save topic model"), "error");
      void loadChannelData();
    }
  }

  async function applyModelSelection(nextRaw: string) {
    const nextModel = String(nextRaw || "").trim();
    selectedModel = nextModel;

    if (focusedTopicID) {
      await saveTopicModelOverride(focusedTopicID, nextModel);

      return;
    }

    if ("localStorage" in globalThis) {
      if (nextModel) {
        localStorage.setItem(channelModelStorageKey(activeChannel), nextModel);
      } else {
        localStorage.removeItem(channelModelStorageKey(activeChannel));
      }
    }
  }

  async function revokeFrontierGrant() {
    try {
      const q = focusedTopicID ? `?topic_id=${encodeURIComponent(focusedTopicID)}` : "";
      await api("DELETE", `/v1/assistant/channels/${encodeURIComponent(activeChannel)}/grant${q}`);
      appStore.toast("Frontier topic grant revoked", "info");
      await loadChannelData();
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to revoke grant"), "error");
    }
  }

  async function revokeAuthGrant() {
    try {
      const params = new URLSearchParams();

      if (focusedTopicID) {
        params.set("topic_id", focusedTopicID);
      }

      if (activeAuthGrants.length === 1 && activeAuthGrants[0]?.domain) {
        params.set("domain", activeAuthGrants[0].domain);
      }

      const qs = params.toString();
      await api("DELETE", `/v1/assistant/channels/${encodeURIComponent(activeChannel)}/auth-grant${qs ? `?${qs}` : ""}`);
      appStore.toast("Domain authorization grant revoked", "info");
      await loadChannelData();
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to revoke grant"), "error");
    }
  }

  async function resetChannel() {
    try {
      await api("POST", `/v1/assistant/channels/${encodeURIComponent(activeChannel)}/reset`, { clear_history: true });
      optimisticMsgs = [];
      confirmedSentMsgs.clear();
      confirmedChatMsgs.clear();
      retryInfoByClientID.clear();
      streamCtrl?.clearAllStreams();
      focusedTopicID = "";

      if ("localStorage" in globalThis) {
        localStorage.removeItem(`fleet_chat_topic:${activeChannel}`);
      }

      appStore.activeChatTopic = "";
      syncWebPresence();
      await loadChannelData();
      appStore.toast("Chat cleared — long-term memory preserved", "ok");
    } catch (err) {
      appStore.toast(readErrorMessage(err, "Failed to clear chat"), "error");
    }
  }

  function openWorkspaceModal() {
    openSandboxWorkspaceModal({
      activeChannel,
      focusedTopicID,
      channelTopics,
      signal: routeAbort?.signal ?? null,
      onMutated: () => void refreshWorkspaceCount(),
      onFocusTopic: (tid) => {
        appStore.closeModal();
        void setFocusedTopic(tid);
      },
    });
  }

  function escapeDomID(rawId: string) {
    const cssEscape = globalThis.CSS?.escape;

    return cssEscape ? cssEscape(rawId) : rawId;
  }

  function scrollToMessage(msgId: number) {
    if (!msgListEl) {
      return;
    }

    const safeID = escapeDomID(String(msgId));
    const targetEl = msgListEl.querySelector<HTMLElement>(`[data-msg-id="${safeID}"]`);

    if (targetEl) {
      scrollMessageIntoContainer(msgListEl, targetEl, { behavior: "smooth" });
      highlightedMsgId = String(msgId);
      setTimeout(() => {
        if (highlightedMsgId === String(msgId)) {
          highlightedMsgId = "";
        }
      }, 1400);
    }
  }

  function syncViewport(preserveScroll = false) {
    if (globalThis.window === undefined || globalThis.document === undefined) {
      return;
    }

    const vv = window.visualViewport;
    const vh = vv ? vv.height : window.innerHeight;
    const vt = vv ? vv.offsetTop : 0;
    const kbOpen = vv ? window.innerHeight - vv.height > 110 : false;
    const nearBottom = isNearBottom();
    document.documentElement.style.setProperty("--vvh", `${Math.round(vh)}px`);
    document.documentElement.style.setProperty("--vvt", `${Math.round(vt)}px`);
    document.documentElement.classList.toggle("kb-open", kbOpen);
    const ae = document.activeElement;
    drawerKbActive = Boolean(kbOpen && drawerOpen && drawerRootEl && ae && drawerRootEl.contains(ae));

    if (kbOpen) {
      window.scrollTo(0, 0);
    }

    if (!preserveScroll && (kbOpen || nearBottom)) {
      scrollMessagesToBottom();
    }
  }

  function onFocusInput() {
    syncViewport(false);

    for (const delay of [80, 260]) {
      const id = setTimeout(() => {
        kbTimers.delete(id);
        syncViewport(false);
        scrollMessagesToBottom();
      }, delay);

      kbTimers.add(id);
    }
  }

  function decodeChannelList(list: JsonValue[]) {
    const out: ChannelInfo[] = [];

    for (const item of list) {
      if (!isJsonObject(item)) {
        continue;
      }

      const id = getStringProp(item, "id");

      if (!id) {
        continue;
      }

      out.push({
        id,
        title: getStringProp(item, "title"),
        model: getStringProp(item, "model"),
        attention_count: getNumberProp(item, "attention_count"),
      });
    }

    return out;
  }

  function attachExternalAbortSignal(ctrl: AbortController) {
    const externalSig = ctx?.signal;

    if (!externalSig) {
      return false;
    }

    if (externalSig.aborted) {
      ctrl.abort();

      return true;
    }

    externalSig.addEventListener("abort", () => ctrl.abort(), { once: true });

    return false;
  }

  function initRouteStateFromSub(currentSub: string) {
    const parsedSub = parseChatSub(currentSub);
    const storage = "localStorage" in globalThis ? globalThis.localStorage : null;
    let nextChannel = parsedSub.channel || storage?.getItem("fleet_chat_channel") || "general";

    if (!channels.some((c) => c.id === nextChannel) && channels.length > 0) {
      nextChannel = channels[0].id;
    }

    activeChannel = nextChannel;
    storage?.setItem("fleet_chat_channel", nextChannel);
    appStore.activeChatChannel = nextChannel;

    const savedTopic = storage?.getItem(`fleet_chat_topic:${nextChannel}`) || "";

    const initTopic = resolveInitialFocusedTopic({
      isEventsFeed: nextChannel === "events",
      parsedSub,
      savedTopicID: savedTopic,
    });

    focusedTopicID = initTopic;

    if (storage && nextChannel !== "events") {
      if (parsedSub.msgId) {
        storage.removeItem(`fleet_chat_topic:${nextChannel}`);
      } else if (parsedSub.topicId) {
        storage.setItem(`fleet_chat_topic:${nextChannel}`, parsedSub.topicId);
      }
    }

    appStore.activeChatTopic = initTopic;
    syncWebPresence();

    const winWidth = globalThis.window !== undefined ? window.innerWidth : 0;
    const prefs = loadChatDrawerPrefs(storage, winWidth);
    drawerTab = prefs.tab;
    drawerOpen = prefs.open;

    return { nextChannel, parsedSub };
  }

  function createChannelStream(sig: AbortSignal, nextChannel: string) {
    return createChatStreamController({
      signal: sig,
      activeChannel: nextChannel,
      isEventsFeed: nextChannel === "events",
      initialStreamStatus: appStore.sseStatus,
      api: (m, p, b, o) => api(m, p, b, { signal: o?.signal ?? undefined }),
      listenWindow: true,
      getFocusedTopicID: () => focusedTopicID,
      getTopicByID: () => topicByID,
      isNearBottom: () => isNearBottom(),
      scrollMessagesToBottom: () => {
        void tick().then(scrollMessagesToBottom);
      },
      loadChannelData: () => loadChannelData(),
      refreshAllTopics: () => loadAllTopics(),
      onChannelsUpdated: (list) => {
        channels = decodeChannelList(list);
      },
      onAutoApproveUpdated: (enabled) => {
        cfgView = { ...cfgView, auto_approve: enabled };
      },
      onStatusChange: (_s, cls) => {
        streamStatus = cls;
      },
      onStreamsChange: (nextStreams, nextQueued) => {
        streams = nextStreams;
        queuedCount = nextQueued;
      },
      onToast: (msg, level) => appStore.toast(msg, level || "info"),
      onSessionsSSE: (type, payload) => {
        sessionsRef?.handleSSE(type, payload);
      },
      onSchedulesSSE: (type) => {
        schedulesRef?.handleSSE(type);
      },
      onDismissPendingApproval: dismissPendingApproval,
      onChannelReset: () => {
        for (const apr of pendingApprovals) {
          if (apr.id) {
            decidedApprovalIDs.add(apr.id);
          }
        }

        trimApprovalSet(decidedApprovalIDs);
        inFlightApprovalIDs.clear();
        pendingApprovals = [];
        optimisticMsgs = [];
        confirmedSentMsgs.clear();
        confirmedChatMsgs.clear();
        retryInfoByClientID.clear();
      },
    });
  }

  async function jumpToDeepLinkedMessage(msgId: string) {
    if (!(msgId && msgListEl)) {
      return false;
    }

    await tick();

    const safeID = escapeDomID(msgId);
    const targetEl = msgListEl.querySelector<HTMLElement>(`[data-msg-id="${safeID}"]`);
    let jumped = false;

    if (targetEl) {
      jumped = true;
      scrollMessageIntoContainer(msgListEl, targetEl, { behavior: "auto" });
      highlightedMsgId = msgId;
      setTimeout(() => {
        if (highlightedMsgId === msgId) {
          highlightedMsgId = "";
        }
      }, 2000);
    } else {
      scrollMessagesToBottom();
    }

    clearDeepLinkHash();

    return jumped;
  }

  async function initForSub(currentSub: string) {
    routeAbort?.abort();
    const nextAbort = new AbortController();
    routeAbort = nextAbort;
    streamCtrl?.destroy();
    streamCtrl = null;
    loading = true;
    loadError = "";
    allTopicsLoaded = false;
    confirmedSentMsgs.clear();
    confirmedChatMsgs.clear();
    retryInfoByClientID.clear();
    optimisticMsgs = [];
    popoverTarget = null;

    if (attachExternalAbortSignal(nextAbort)) {
      return;
    }

    const sig = nextAbort.signal;

    try {
      const [chRes, stRes] = await Promise.all([
        api<{ channels?: ChannelInfo[] }>("GET", "/v1/assistant/channels", undefined, { signal: sig }),
        api<{ config?: typeof cfgView }>("GET", "/v1/assistant/status", undefined, { signal: sig }),
      ]);

      if (sig.aborted) {
        return;
      }

      channels = chRes.channels || [];
      cfgView = stRes?.config || {};
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || sig.aborted) {
        return;
      }

      loading = false;
      loadError = readErrorMessage(err, String(err));

      return;
    }

    const { nextChannel, parsedSub } = initRouteStateFromSub(currentSub);
    streamCtrl = createChannelStream(sig, nextChannel);
    streamStatus = streamCtrl.getStatus();

    loading = false;
    void loadAllTopics();
    await loadChannelData({ skipScroll: Boolean(parsedSub.msgId) });

    if (sig.aborted) {
      return;
    }

    const jumped = await jumpToDeepLinkedMessage(parsedSub.msgId || "");
    syncViewport(jumped);
  }

  let prevSub = untrack(() => sub);
  let prevEpoch = untrack(() => appStore.routeEpoch);

  $effect(() => {
    const curSub = sub;
    const curEpoch = appStore.routeEpoch;

    if (curSub !== prevSub || curEpoch !== prevEpoch) {
      prevSub = curSub;
      prevEpoch = curEpoch;
      void initForSub(curSub);
    }
  });

  function toggleDrawerTabShortcut(tab: ChatDrawerTab) {
    if (drawerOpen && drawerRef?.getActiveTab() === tab) {
      drawerRef?.setOpen(false);
    } else {
      drawerRef?.setActiveTab(tab);
      drawerRef?.setOpen(true);
    }
  }

  function handleEscapeShortcut(ev: KeyboardEvent) {
    if (moreMenuOpen) {
      ev.preventDefault();
      moreMenuOpen = false;
      moreBtnEl?.focus();

      return;
    }

    if (popoverTarget) {
      popoverTarget = null;
    }
  }

  function handleGlobalKeyDown(ev: KeyboardEvent) {
    if (ev.key === "Escape") {
      handleEscapeShortcut(ev);

      return;
    }

    if (!(ev.metaKey || ev.ctrlKey)) {
      return;
    }

    const key = ev.key.toLowerCase();

    if (ev.shiftKey && key === "i") {
      ev.preventDefault();
      openInboxModal(ctx);

      return;
    }

    if (ev.shiftKey && (key === "s" || key === "j")) {
      ev.preventDefault();
      toggleDrawerTabShortcut(key === "s" ? "sessions" : "jobs");

      return;
    }

    if (!ev.shiftKey && key === "j") {
      ev.preventDefault();
      drawerRef?.toggle();
    }
  }

  onMount(() => {
    void initForSub(sub);

    const onDocClick = (ev: MouseEvent) => {
      const target = ev.target instanceof Node ? ev.target : null;

      if (moreMenuOpen && moreWrapEl && !moreWrapEl.contains(target)) {
        moreMenuOpen = false;
      }

      if (popoverTarget) {
        const inPopover = target instanceof Element && Boolean(target.closest(".topic-popover"));

        if (!inPopover) {
          popoverTarget = null;
        }
      }
    };

    const onResize = () => syncViewport(false);
    const onUserActive = () => emitVisibleChatReceipts();
    document.addEventListener("click", onDocClick);
    window.addEventListener("keydown", handleGlobalKeyDown);
    window.addEventListener("resize", onResize);
    window.addEventListener("fleet-user-active", onUserActive);
    window.visualViewport?.addEventListener("resize", onResize);
    window.visualViewport?.addEventListener("scroll", onResize);

    return () => {
      document.removeEventListener("click", onDocClick);
      window.removeEventListener("keydown", handleGlobalKeyDown);
      window.removeEventListener("resize", onResize);
      window.removeEventListener("fleet-user-active", onUserActive);
      window.visualViewport?.removeEventListener("resize", onResize);
      window.visualViewport?.removeEventListener("scroll", onResize);
    };
  });

  onDestroy(() => {
    routeAbort?.abort();
    streamCtrl?.destroy();

    for (const id of kbTimers) {
      clearTimeout(id);
    }

    kbTimers.clear();
    appStore.activeChatChannel = "";
    appStore.activeChatTopic = "";
    syncWebPresence();

    if (globalThis.document !== undefined) {
      document.documentElement.classList.remove("kb-open");
    }
  });
</script>

{#if loadError}
  <div class="alert-banner alert-danger">Unable to load assistant: {loadError}</div>
{:else}
  <div class="chat-shell" class:topics-drawer-open={drawerOpen}>
    <header class="chat-topbar">
      <div class="chat-topbar-left">
        <button
          type="button"
          class="btn btn-sm btn-ghost chat-menu-btn"
          aria-label="Open Fleet menu"
          title="Open Fleet menu"
          onclick={() => ctx?.openMenu?.()}
        >
          <SvgIcon paths={["M4 6h16", "M4 12h16", "M4 18h16"]} className="chat-topbar-icon" />
        </button>

        <select
          class="chat-channel-select"
          aria-label="Channel"
          value={activeChannel}
          onchange={(ev) => {
            const val = ev.currentTarget.value;
            if (val === "__new__") {
              ev.currentTarget.value = activeChannel;
              openNewChannelModal();
              return;
            }
            doNavigate(`#chat/${encodeURIComponent(val)}`);
          }}
        >
          {#each channels as ch (ch.id)}
            <option value={ch.id}>{formatChannelOptionLabel(ch)}</option>
          {/each}
          <option value="__new__">+ New Channel…</option>
        </select>

        <span
          class={streamStatus.dotClass}
          role="status"
          title={streamStatus.title}
          aria-label={streamStatus.ariaLabel}
        ></span>
      </div>

      <div class="chat-topbar-right">
        <button
          type="button"
          class="btn btn-sm btn-ghost chat-topbar-btn inbox-toggle-btn"
          title="Attention Inbox & Digest (⌘⇧I / Ctrl+Shift+I)"
          aria-label="Inbox & Digest"
          onclick={() => openInboxModal(ctx)}
        >
          <SvgIcon paths={["M4 4h16v12H5.17L4 17.17V4z", "M8 10h8", "M8 14h5"]} className="chat-topbar-icon" />
          <span class="chat-btn-label">Inbox</span>
          <span class={`jobs-btn-count${overviewInboxCount > 0 ? "" : " hidden"}`}>
            {overviewInboxCount > 0 ? String(overviewInboxCount) : ""}
          </span>
        </button>

        <button
          type="button"
          class="btn btn-sm btn-ghost chat-topbar-btn topics-toggle-btn"
          class:active={drawerOpen}
          title="Toggle Topics, Sessions & Scheduled Jobs drawer (⌘J / Ctrl+J)"
          aria-label="Topics and Sessions drawer"
          aria-expanded={drawerOpen ? "true" : "false"}
          onclick={() => {
            if (!drawerOpen && drawerSummary.sessionsTone === "needs" && !lastTopicsNeeds) {
              drawerRef?.setActiveTab("sessions");
              drawerRef?.setOpen(true);
            } else {
              drawerRef?.toggle();
            }
          }}
        >
          <span
            class={`topic-dot ${
              drawerSummary.tone === "needs"
                ? "topic-dot-needs"
                : drawerSummary.tone === "running"
                  ? "topic-dot-running"
                  : drawerSummary.tone === "open"
                    ? "topic-dot-open"
                    : "hidden"
            }`}
          ></span>
          <SvgIcon
            paths={["M8 6h13", "M8 12h13", "M8 18h13", "M3 6h.01", "M3 12h.01", "M3 18h.01"]}
            className="chat-topbar-icon"
          />
          <span class="chat-btn-label">Drawer</span>
          <span class={`topics-btn-count${drawerSummary.count > 0 ? "" : " hidden"}`}>
            {drawerSummary.count > 0 ? String(drawerSummary.count) : ""}
          </span>
        </button>

        <button
          type="button"
          class="btn btn-sm btn-ghost chat-topbar-btn jobs-toggle-btn"
          class:active={drawerOpen && drawerTab === "jobs"}
          title="Scheduled & recurring jobs (⌘⇧J / Ctrl+Shift+J)"
          aria-label="Scheduled Jobs"
          aria-expanded={drawerOpen && drawerTab === "jobs" ? "true" : "false"}
          onclick={() => {
            if (drawerOpen && drawerRef?.getActiveTab() === "jobs") {
              drawerRef?.setOpen(false);
            } else {
              drawerRef?.setActiveTab("jobs");
              drawerRef?.setOpen(true);
            }
          }}
        >
          <SvgIcon
            paths={["M12 22c5.5 0 10-4.5 10-10S17.5 2 12 2 2 6.5 2 12s4.5 10 10 10z", "M12 6v6l4 2"]}
            className="chat-topbar-icon"
          />
          <span class="chat-btn-label">Jobs</span>
          <span class={`jobs-btn-count${effectiveJobsCount > 0 ? "" : " hidden"}`}>
            {effectiveJobsCount > 0 ? String(effectiveJobsCount) : ""}
          </span>
        </button>

        <button
          type="button"
          class={`btn btn-sm btn-ghost chat-topbar-btn work-toggle-btn${sandboxEnabled && !isEventsFeed ? "" : " hidden"}`}
          title="Inspect /work sandbox files"
          aria-label="Sandbox Work Files"
          onclick={openWorkspaceModal}
        >
          <SvgIcon
            paths={["M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"]}
            className="chat-topbar-icon"
          />
          <span class="chat-btn-label">Work</span>
          <span class={`work-btn-count${workCount > 0 ? "" : " hidden"}`}>
            {workCount > 0 ? String(workCount) : ""}
          </span>
        </button>

        <button
          type="button"
          class="btn btn-sm btn-ghost chat-topbar-btn chat-new-btn"
          title="Clear this chat thread & start fresh context (long-term memory stays intact)"
          aria-label="New Chat"
          onclick={resetChannel}
        >
          <SvgIcon paths={["M12 5v14", "M5 12h14"]} className="chat-topbar-icon" />
          <span class="chat-btn-label">New Chat</span>
        </button>

        <div bind:this={moreWrapEl} class="chat-more-wrap">
          <button
            bind:this={moreBtnEl}
            type="button"
            class="btn btn-sm btn-ghost chat-topbar-btn chat-more-btn"
            class:active={moreMenuOpen}
            title="Model & settings"
            aria-label="More chat options"
            aria-haspopup="menu"
            aria-expanded={moreMenuOpen ? "true" : "false"}
            onclick={(ev) => {
              ev.stopPropagation();
              composerRef?.closeActionsMenu();
              moreMenuOpen = !moreMenuOpen;
            }}
          >
            <SvgIcon paths={["M5 12h.01", "M12 12h.01", "M19 12h.01"]} className="chat-topbar-icon chat-more-icon" />
            <span class={`chat-more-dot${modelOverrideLabel ? "" : " hidden"}`}></span>
          </button>

          <div class={`chat-more-menu${moreMenuOpen ? "" : " hidden"}`} role="menu" aria-label="Chat options">
            <div class={`chat-more-section${isEventsFeed ? " hidden" : ""}`}>
              <div class="chat-more-label">{focusedTopicID ? "Topic Model" : "Model"}</div>
              <select
                class="chat-model-select"
                aria-label="Model override"
                value={selectedModel}
                onchange={(ev) => {
                  moreMenuOpen = false;
                  void applyModelSelection(ev.currentTarget.value);
                }}
              >
                {#each MODEL_CHOICES as m, idx (m.value)}
                  <option value={m.value}>{idx === 0 ? defaultModelLabel : m.label}</option>
                {/each}
                {#if selectedModel && !MODEL_CHOICES.some((m) => m.value === selectedModel)}
                  <option value={selectedModel}>{shortModelName(selectedModel)}</option>
                {/if}
              </select>
            </div>

            <div class={`chat-more-section${isEventsFeed ? " hidden" : ""}`}>
              <div class="chat-more-label">Details</div>
              <select
                class="chat-model-select chat-detail-select"
                aria-label="Assistant details visibility"
                value={detailVisibility}
                onchange={(ev) => {
                  detailVisibility = saveDetailVisibility(ev.currentTarget.value);
                  moreMenuOpen = false;
                }}
              >
                {#each DETAIL_VISIBILITY_OPTIONS as opt (opt.value)}
                  <option value={opt.value}>{opt.label}</option>
                {/each}
              </select>
            </div>

            <div class={`chat-more-divider${isEventsFeed ? " hidden" : ""}`}></div>

            <button
              type="button"
              class={`chat-more-item chat-more-mobile-only${sandboxEnabled && !isEventsFeed ? "" : " hidden"}`}
              role="menuitem"
              onclick={() => {
                moreMenuOpen = false;
                openWorkspaceModal();
              }}
            >
              <SvgIcon
                paths={["M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"]}
                className="chat-topbar-icon"
              />
              <span>Work Files</span>
              <span class={`work-btn-count${workCount > 0 ? "" : " hidden"}`}>
                {workCount > 0 ? String(workCount) : ""}
              </span>
            </button>

            <button
              type="button"
              class="chat-more-item"
              role="menuitem"
              onclick={() => {
                moreMenuOpen = false;
                openAssistantPermissionsModal(doRefresh);
              }}
            >
              <SvgIcon paths={["M12 2l7 4v6c0 5-3.5 9.7-7 11-3.5-1.3-7-6-7-11V6l7-4z"]} className="chat-topbar-icon" />
              <span>Permissions &amp; Trust</span>
            </button>

            <button
              type="button"
              class="chat-more-item"
              role="menuitem"
              onclick={() => {
                moreMenuOpen = false;
                openInboxModal(ctx);
              }}
            >
              <SvgIcon paths={["M4 4h16v12H5.17L4 17.17V4z", "M8 10h8", "M8 14h5"]} className="chat-topbar-icon" />
              <span>Inbox &amp; Digest</span>
            </button>

            <button
              type="button"
              class="chat-more-item"
              role="menuitem"
              onclick={() => {
                moreMenuOpen = false;
                drawerRef?.setActiveTab("jobs");
                drawerRef?.setOpen(true);
              }}
            >
              <SvgIcon
                paths={["M12 22c5.5 0 10-4.5 10-10S17.5 2 12 2 2 6.5 2 12s4.5 10 10 10z", "M12 6v6l4 2"]}
                className="chat-topbar-icon"
              />
              <span>Scheduled Jobs</span>
            </button>

            <button
              type="button"
              class="chat-more-item"
              role="menuitem"
              onclick={() => {
                moreMenuOpen = false;
                openAssistantSettingsModal(doRefresh, doNavigate);
              }}
            >
              <SvgIcon
                paths={[
                  "M12 3v3M12 18v3M4.9 4.9l2.1 2.1M17 17l2.1 2.1M3 12h3M18 12h3M4.9 19.1L7 17M17 7l2.1-2.1",
                  "M12 8.5a3.5 3.5 0 1 0 0 7 3.5 3.5 0 0 0 0-7z",
                ]}
                className="chat-topbar-icon"
              />
              <span>Assistant Settings</span>
            </button>
          </div>
        </div>
      </div>
    </header>

    <section class={`chat-status-bar${showStatusBar ? "" : " hidden"}`} aria-label="Chat status">
      <span
        class={`badge${streamStatus.bannerVariant ? ` badge-${streamStatus.bannerVariant}` : ""}${streamStatus.bannerText ? "" : " hidden"}`}
      >
        {streamStatus.bannerText}
      </span>

      <section class={`chat-attention-strip${attentionChannels.length > 0 ? "" : " hidden"}`} aria-label="Channels awaiting action">
        {#each attentionChannels as ch (ch.id)}
          <button
            type="button"
            class="badge badge-warn chat-attention-pill"
            title={`Open #${ch.id} (${ch.attention_count} awaiting action)`}
            onclick={() => doNavigate(`#chat/${encodeURIComponent(ch.id)}`)}
          >
            #{ch.id} · {ch.attention_count}
          </button>
        {/each}
      </section>

      <button
        type="button"
        class={`badge badge-warn auto-approve-pill${cfgView.auto_approve ? "" : " hidden"}`}
        title="HITL approvals are bypassed — click to configure"
        onclick={() => openAssistantSettingsModal(doRefresh, doNavigate)}
      >
        Auto-Approve
      </button>

      <button
        type="button"
        class={`badge badge-info grant-pill${frontierGrant ? "" : " hidden"}`}
        title="Active frontier topic grant — click to revoke"
        onclick={revokeFrontierGrant}
      >
        {frontierGrant
          ? `Frontier topic (${frontierGrant.turns_used || 0}/${frontierGrant.max_turns || 5} · $${Number(frontierGrant.cost_usd || 0).toFixed(2)}) ×`
          : ""}
      </button>

      <button
        type="button"
        class={`badge badge-warn grant-pill${hostGrantLabel ? "" : " hidden"}`}
        title="Active authorization grant — click to revoke"
        onclick={revokeAuthGrant}
      >
        {hostGrantLabel}
      </button>

      <button
        type="button"
        class={`badge badge-info model-override-pill${modelOverrideLabel ? "" : " hidden"}`}
        title={focusedTopicID ? "Saved model for this topic — click to reset to default" : "Active model override — click to reset to default"}
        onclick={() => void applyModelSelection("")}
      >
        {modelOverrideLabel ? `Model: ${modelOverrideLabel} ×` : ""}
      </button>
    </section>

    {#if activeTopicObj}
      {@const isArchived = activeTopicObj.status === "archived" || activeTopicObj.status === "done"}
      <div class="topic-focus-bar" data-topic-tone={String(resolveTopicTone(activeTopicObj.id))}>
        <div class="actions-row topic-focus-left">
          <span class={topicDotClass(activeTopicObj.attention_state)}></span>
          <strong class="small topic-focus-title" title={activeTopicObj.title}>{activeTopicObj.title}</strong>
          <code class="inline-code small topic-focus-slug">${activeTopicObj.slug}</code>
        </div>
        <div class="actions-row">
          <button type="button" class="btn btn-sm" onclick={() => void setFocusedTopic("")}>All messages</button>
          <button
            type="button"
            class="btn btn-sm"
            onclick={() => void patchTopic(activeTopicObj.id, { status: isArchived ? "ongoing" : "done" })}
          >
            {isArchived ? "Reopen" : "✓ Done"}
          </button>
        </div>
      </div>
    {:else}
      <div class="topic-focus-bar hidden"></div>
    {/if}

    <div bind:this={msgListEl} class="chat-messages">
      <div class="chat-messages-inner">
        {#if loading}
          <div class="loading-box">Loading #{activeChannel}…</div>
        {:else if mergedMessages.length === 0 && pendingApprovals.length === 0}
          <div class="chat-empty muted small">
            {cfgView.configured
              ? `Short-term thread in #${activeChannel} is empty. New Chat clears this thread while keeping long-term Observations, Reflections, and Fleet Memory.`
              : "Configure your OpenRouter API key in Settings to start chatting."}
          </div>
        {/if}

        <div class={`chat-msg-group${mergedMessages.length === 0 ? " hidden" : ""}`}>
          {#each mergedMessages as m, i (messageDOMKey(m, i))}
            {@const domKey = messageDOMKey(m, i)}
            {@const prev = i > 0 ? mergedMessages[i - 1] : null}
            {@const next = i + 1 < mergedMessages.length ? mergedMessages[i + 1] : null}
            {@const samePrev = Boolean(prev && prev.role === m.role)}
            {@const sameNext = Boolean(next && next.role === m.role)}
            {@const isHighlighted = Boolean(highlightedMsgId && String(m.id || "") === highlightedMsgId)}
            <div class:chat-msg-highlight={isHighlighted}>
              <ChatMessageBubble
                message={m}
                isFirst={!samePrev}
                isCont={samePrev}
                isTail={!sameNext}
                {activeChannel}
                {isEventsFeed}
                {topicByID}
                {msgByID}
                {detailVisibility}
                {toneRevision}
                resolveTopicToneFn={resolveTopicTone}
                onOpenTopicPopover={(_anchor, msg, top) => {
                  const tid = String(top.id || ("topic_id" in top ? top.topic_id : "") || "").trim();
                  const existingTopic = tid ? topicByID.get(tid) : undefined;
                  const topRecord: TopicRecord = existingTopic ?? {
                    id: tid,
                    title: top.title || tid,
                    slug: top.slug || tid,
                    status: top.status,
                  };
                  popoverTarget = popoverTarget?.key === domKey ? null : { key: domKey, message: msg, topic: topRecord };
                }}
                onSetReplyTarget={(msg) => composerRef?.setReplyTarget(msg)}
                onScrollToMessage={scrollToMessage}
                onPatchTopic={(tid, patch) => patchTopic(tid, patch)}
                onFocusTopic={(tid) => setFocusedTopic(tid)}
                onMergeTopics={(src, dst) => mergeTopics(src, dst)}
                onWidgetAction={(act) => sendChatDraft(null, act)}
                onRetryFrontier={async (replaceMsgID, prompt, grantTopic) => {
                  if (!prompt) {
                    return;
                  }
                  try {
                    await api("POST", `/v1/assistant/channels/${encodeURIComponent(activeChannel)}/retry-frontier`, {
                      replace_message_id: isNumber(replaceMsgID) ? replaceMsgID : 0,
                      prompt,
                      grant_topic: Boolean(grantTopic),
                    });
                  } catch (err) {
                    appStore.toast(readErrorMessage(err, "Failed retry"), "error");
                  }
                }}
                onOpenLocationModal={(followUp) => composerRef?.openLocationModal(followUp)}
                onRetryOptimisticMessage={retryOptimisticMessage}
                onRemoveOptimisticMessage={removeOptimisticMessage}
                onCallMCPTool={async (meta, toolName, toolArgs) => {
                  const resp = await api<{ result?: JsonValue }>("POST", "/v1/assistant/widget/mcp-call", {
                    channel_id: meta.channelID || activeChannel,
                    message_id: meta.msgID || 0,
                    widget_index: meta.widgetIndex || 0,
                    tool_name: toolName,
                    arguments: toJsonValue(toolArgs) ?? {},
                  });
                  return resp.result;
                }}
              >
                {#snippet topicPopover()}
                  {#if popoverTarget?.key === domKey}
                    {@const popTop = popoverTarget.topic}
                    {@const overrideTone = loadTopicToneOverride(popTop.id)}
                    {@const activeTone = resolveTopicTone(popTop.id)}
                    <div class="topic-popover">
                      <button
                        type="button"
                        class="topic-popover-item"
                        onclick={() => {
                          popoverTarget = null;
                          void setFocusedTopic(focusedTopicID === popTop.id ? "" : popTop.id);
                        }}
                      >
                        {focusedTopicID === popTop.id ? "Show all messages" : "Focus this topic"}
                      </button>
                      <button
                        type="button"
                        class="topic-popover-item"
                        onclick={() => {
                          popoverTarget = null;
                          composerRef?.setReplyTarget(m);
                        }}
                      >
                        ↩ Reply to message
                      </button>
                      <button
                        type="button"
                        class="topic-popover-item"
                        onclick={() => {
                          popoverTarget = null;
                          openMoveTopicModal(m);
                        }}
                      >
                        Move to another topic…
                      </button>
                      <button
                        type="button"
                        class="topic-popover-item"
                        onclick={() => {
                          popoverTarget = null;
                          if (isNumber(m.id)) {
                            void reassignMessage(m.id, "", true);
                          }
                        }}
                      >
                        Split into new topic
                      </button>
                      <div class="topic-popover-colors">
                        <div class="topic-popover-colors-head">
                          <span class="small muted">Topic color</span>
                          <button
                            type="button"
                            class="btn btn-sm topic-popover-auto"
                            class:is-selected={overrideTone < 0}
                            aria-pressed={overrideTone < 0 ? "true" : "false"}
                            title="Use deterministic automatic color"
                            onclick={(ev) => {
                              ev.stopPropagation();
                              saveTopicToneOverride(popTop.id, null);
                              toneRevision += 1;
                              popoverTarget = null;
                            }}
                          >
                            Auto
                          </button>
                        </div>
                        <fieldset
                          class="topic-popover-swatches"
                          aria-label="Topic color swatches"
                          style="border: 0; margin: 0; padding: 0;"
                        >
                          {#each TOPIC_COLOR_PALETTE as tone (tone.id)}
                            <button
                              type="button"
                              class="topic-color-swatch"
                              class:is-selected={activeTone === tone.id}
                              data-topic-tone={String(tone.id)}
                              title={tone.label}
                              aria-label={`Topic color: ${tone.label}`}
                              aria-pressed={overrideTone === tone.id ? "true" : "false"}
                              onclick={(ev) => {
                                ev.stopPropagation();
                                saveTopicToneOverride(popTop.id, tone.id);
                                toneRevision += 1;
                                popoverTarget = null;
                              }}
                            ></button>
                          {/each}
                        </fieldset>
                      </div>
                    </div>
                  {/if}
                {/snippet}
              </ChatMessageBubble>
            </div>
          {/each}
        </div>

        <div class={`chat-msg-group${pendingApprovals.length === 0 ? " hidden" : ""}`}>
          {#each pendingApprovals as apr (apr.id)}
            <ChatApprovalCard
              approval={apr}
              isDeciding={inFlightApprovalIDs.has(apr.id)}
              onDecideStart={(id) => inFlightApprovalIDs.add(id)}
              onDecideCancel={(id) => inFlightApprovalIDs.delete(id)}
              onDismiss={(id) => dismissPendingApproval(id)}
              onDecided={loadChannelData}
            />
          {/each}
        </div>

        <div class={`chat-msg-group chat-streams${visibleStreams.length === 0 ? " hidden" : ""}`}>
          {#each visibleStreams as s (s.key)}
            {@const top = s.run.topic_id ? topicByID.get(s.run.topic_id) : null}
            {@const tone = !isEventsFeed && s.run.topic_id ? resolveTopicTone(s.run.topic_id) : -1}
            <div
              class="chat-msg chat-msg-assistant chat-msg-streaming"
              data-topic-tone={tone >= 0 ? String(tone) : undefined}
            >
              <div class="chat-stream-head">
                <span class="chat-doc-model mono">{s.run.model ? shortModelName(s.run.model) : "Assistant"}</span>
                {#if top}
                  <span class="topic-pill" data-topic-tone={tone >= 0 ? String(tone) : undefined}>
                    <span class={topicDotClass(top.attention_state)}></span>
                    <span class="topic-pill-title">{top.title || top.slug}</span>
                  </span>
                {/if}
                <span class="small muted">{formatActivityHeadline(s.run, 0)}</span>
                <button
                  type="button"
                  class="btn btn-sm btn-ghost chat-stream-stop"
                  disabled={Boolean(s.run.stopping)}
                  onclick={() => void streamCtrl?.cancelStreamRun(s.run.topic_id || "")}
                >
                  {s.run.stopping ? "Stopping…" : "Stop"}
                </button>
              </div>
              {#if (s.run.steps && s.run.steps.length > 0) || (s.run.active_tools && s.run.active_tools.length > 0) || s.reasoning || s.notes.length > 0}
                <ChatWorkTimeline
                  steps={s.run.steps || []}
                  activeTools={s.run.active_tools || []}
                  toolCalls={s.run.tool_calls ?? null}
                  innerToolCalls={s.run.inner_tool_calls ?? null}
                  reasoning={s.reasoning}
                  notes={s.notes}
                  isLive={true}
                  headline={formatActivityHeadline(s.run, 0)}
                  visibility={detailVisibility}
                  open={s.userToggledWork ?? true}
                  openToolIDs={new Set(s.openToolIDs)}
                  onToggle={(isOpen) => streamCtrl?.toggleWorkOpen(s.run.topic_id || "", isOpen)}
                  onToolToggle={(stepKey, isOpen) => streamCtrl?.toggleToolOpen(s.run.topic_id || "", stepKey, isOpen)}
                />
              {/if}
              {#if s.text}
                <ChatMarkdown content={s.text} streaming={true} />
              {/if}
            </div>
          {/each}
        </div>
      </div>
    </div>

    <ChatComposer
      bind:this={composerRef}
      bind:replyTarget
      {activeChannel}
      focusedTopicId={focusedTopicID}
      {channelTopics}
      topicById={topicByID}
      {isEventsFeed}
      {sandboxEnabled}
      {transcribeEnabled}
      locationPrecision={cfgView.location?.precision || "coarse"}
      {hasActiveRun}
      cancellingRun={cancellingAny}
      onSend={(draft) => sendChatDraft(draft)}
      onSendPrompt={(prompt) => sendChatDraft(null, prompt)}
      onCancelRun={() => streamCtrl?.cancelStreamRun(focusedTopicID)}
      onBeforeOpenActionsMenu={() => {
        moreMenuOpen = false;
      }}
      onWorkspaceMutated={() => void refreshWorkspaceCount()}
      {onFocusInput}
    >
      {#snippet activityStrip()}
        {#if activeRunHeadline}
          <div class="chat-activity-strip" role="status" aria-live="polite">
            <span class="chat-activity-dot" aria-hidden="true"></span>
            <span class="small muted">{activeRunHeadline}</span>
          </div>
        {:else}
          <div class="chat-activity-strip hidden" role="status" aria-live="polite"></div>
        {/if}
      {/snippet}
    </ChatComposer>

    <button
      type="button"
      class={`drawer-edge-handle${
        drawerSummary.sessionsTone === "needs"
          ? " tone-needs"
          : drawerSummary.sessionsTone === "running"
            ? " tone-running"
            : ""
      }`}
      title="Open Fleet Sessions (⌘⇧S / Ctrl+Shift+S)"
      aria-label="Open Sessions drawer"
      aria-expanded={drawerOpen && drawerTab === "sessions" ? "true" : "false"}
      onclick={() => {
        drawerRef?.setActiveTab("sessions");
        drawerRef?.setOpen(true);
      }}
    >
      <span
        class={`topic-dot ${
          drawerSummary.sessionsTone === "needs"
            ? "topic-dot-needs"
            : drawerSummary.sessionsTone === "running"
              ? "topic-dot-running"
              : drawerSummary.sessionsTone === "open"
                ? "topic-dot-open"
                : "hidden"
        }`}
      ></span>
      <SvgIcon paths={["M4 17l6-6-6-6", "M12 19h8"]} className="chat-topbar-icon" />
      <span class={`drawer-edge-count${drawerSummary.sessionsCount > 0 ? "" : " hidden"}`}>
        {drawerSummary.sessionsCount > 0 ? String(drawerSummary.sessionsCount) : ""}
      </span>
    </button>

    <ChatTopicsDrawer
      bind:this={drawerRef}
      bind:open={drawerOpen}
      bind:activeTab={drawerTab}
      channel={activeChannel}
      topics={drawerTopics}
      focusedTopicId={focusedTopicID}
      {sessionsBadge}
      {schedulesBadge}
      sessionsSpawnOpen={sessionsSpawnOpen}
      keyboardActive={drawerKbActive}
      onFocusTopic={(tid, topObj) => {
        const targetCh = topObj?.channel_id || "";
        if (tid && targetCh && targetCh !== activeChannel) {
          if (globalThis.window !== undefined && window.innerWidth <= 900) {
            drawerRef?.setOpen(false);
          }
          doNavigate(`#chat/${encodeURIComponent(targetCh)}?topic=${encodeURIComponent(tid)}`);
          return;
        }
        void setFocusedTopic(tid);
      }}
      onCreateTopic={openCreateTopicModal}
      onToggleStatus={(t, nextStatus) => void patchTopic(t.id, { status: nextStatus }, t.channel_id)}
      onTogglePin={(t) => void patchTopic(t.id, { pinned: !t.pinned }, t.channel_id)}
      onStopTopic={(tid, topObj) => {
        const targetCh = topObj.channel_id || "";
        if (targetCh && targetCh !== activeChannel) {
          void api("POST", `/v1/assistant/channels/${encodeURIComponent(targetCh)}/cancel`, {
            topic_id: tid,
            clear_queued: false,
          }).then(() => void loadAllTopics());
          return;
        }
        void streamCtrl?.cancelStreamRun(tid);
      }}
      onMergeTopic={(src, dst) => void mergeTopics(src.id, dst.id, src.channel_id)}
      onRenameTopic={(t, title) => void patchTopic(t.id, { title }, t.channel_id)}
      onToneChange={() => {
        toneRevision += 1;
      }}
      onTabChange={(tab) => saveChatDrawerTab(tab)}
      onOpenChange={(isOpen) => saveChatDrawerOpen(isOpen)}
      onToggleSpawnSession={() => sessionsRef?.onToggleSpawn()}
      onRefreshSessions={() => sessionsRef?.onRefresh()}
      onOpenCreateSchedule={() => schedulesRef?.onOpenCreate()}
      onRefreshSchedules={() => schedulesRef?.onRefresh()}
      onNavigate={doNavigate}
      onPrefillChat={(promptText) => {
        if (globalThis.window !== undefined && window.innerWidth <= 900) {
          drawerRef?.setOpen(false);
        }
        composerRef?.prefillText(promptText);
      }}
      onOpenSettings={(tab) => {
        const validTab =
          tab === "models" ||
          tab === "integrations" ||
          tab === "sandbox" ||
          tab === "alerts" ||
          tab === "timers"
            ? tab
            : "general";
        openAssistantSettingsModal(doRefresh, doNavigate, { initialTab: validTab });
      }}
      onSchedulesBadgeChange={(info) => {
        schedulesBadge = { count: info.count };
      }}
    >
      {#snippet sessionsPane()}
        <ChatSessionsDrawer
          bind:this={sessionsRef}
          active={drawerOpen && drawerTab === "sessions"}
          bind:spawnOpen={sessionsSpawnOpen}
          onAskInChat={async (ag) => {
            if (globalThis.window !== undefined && window.innerWidth <= 900) {
              drawerRef?.setOpen(false);
            }
            await sendChatDraft(null, formatAskInChatPrompt(ag));
          }}
          onBadgeChange={(info) => {
            sessionsListCache = info.sessions;
            sessionsBadge = { count: info.count, tone: info.tone };
          }}
        />
      {/snippet}
      {#snippet schedulesPane()}
        <ChatSchedulesDrawer
          bind:this={schedulesRef}
          active={drawerOpen && drawerTab === "jobs"}
          activeChannel={activeChannel}
          topics={drawerTopics}
          onNavigate={doNavigate}
          onPrefillChat={(promptText) => {
            if (globalThis.window !== undefined && window.innerWidth <= 900) {
              drawerRef?.setOpen(false);
            }
            composerRef?.prefillText(promptText);
          }}
          onOpenSettings={(tab) => {
            const validTab =
              tab === "models" ||
              tab === "integrations" ||
              tab === "sandbox" ||
              tab === "alerts" ||
              tab === "timers"
                ? tab
                : "general";
            openAssistantSettingsModal(doRefresh, doNavigate, { initialTab: validTab });
          }}
          onBadgeChange={(info) => {
            schedulesBadge = { count: info.count };
          }}
        />
      {/snippet}
    </ChatTopicsDrawer>
  </div>
{/if}
