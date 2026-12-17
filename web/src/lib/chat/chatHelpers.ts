import { isUserActivelyViewing, syncWebPresence } from '../api';
import {
  getNumberProp,
  getStringProp,
  isJsonObject,
  isNumber,
  type JsonValue,
  toJsonValue,
} from '../decode';
import { appStore, sendReadReceipt } from '../stores/app.svelte';
import type { ApprovalRecord, ChatMessage } from '../types';
import {
  type ActiveRunState,
  type ChatStreamController,
  mergeChatMessages,
  type ChatMessage as StreamChatMessage,
} from './stream';
import type { TopicRecord } from './topics';
import { decodeChatWidgets } from './widgetActionState';

export interface ChannelInfo {
  id: string;
  title?: string;
  model?: string;
  attention_count?: number;
}

export interface AuthGrantInfo {
  domain?: string;
  mode?: string;
  purpose?: string;
  expires_at?: string;
}

export interface FrontierGrantInfo {
  turns_used?: number;
  max_turns?: number;
  cost_usd?: number;
}

export interface ChatConfigView {
  configured?: boolean;
  auto_approve?: boolean;
  routing?: { mode?: string };
  sandbox?: { enabled?: boolean };
  transcribe?: { enabled?: boolean };
  location?: { precision?: string };
}

export interface ChannelMessagesPayload {
  snapshot_seq?: number;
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

export interface OptimisticRetryInfo {
  payload?: import('../decode').JsonObject;
  model: string;
  fileIDs: string[];
}

function hasBoundingClientRect(el: HTMLElement): el is HTMLElement {
  return typeof el.getBoundingClientRect === 'function';
}

export function hasScrollTo(el: HTMLElement): el is HTMLElement {
  return typeof el.scrollTo === 'function';
}

function hasStorageGetItem(storage: Pick<Storage, 'getItem'>): storage is Pick<Storage, 'getItem'> {
  return typeof storage.getItem === 'function';
}

export function computeCenteredScrollTop(
  container: HTMLElement | null,
  targetEl: HTMLElement | null
) {
  if (!(container && targetEl)) {
    return null;
  }

  let targetTop: number;
  let targetHeight: number;

  if (hasBoundingClientRect(container) && hasBoundingClientRect(targetEl)) {
    const cRect = container.getBoundingClientRect();
    const tRect = targetEl.getBoundingClientRect();
    targetTop = (container.scrollTop || 0) + (tRect.top - cRect.top);
    targetHeight = tRect.height || targetEl.offsetHeight || 0;
  } else {
    targetTop = targetEl.offsetTop || 0;
    targetHeight = targetEl.offsetHeight || 0;
  }

  const viewHeight = container.clientHeight || 0;
  const maxScroll = Math.max(0, (container.scrollHeight || 0) - viewHeight);
  const desired = targetTop - Math.max(0, (viewHeight - targetHeight) / 2);

  return Math.max(0, Math.min(maxScroll, Math.round(desired)));
}

export function scrollMessageIntoContainer(
  container: HTMLElement | null,
  targetEl: HTMLElement | null,
  { behavior = 'auto' }: { behavior?: ScrollBehavior } = {}
) {
  const top = computeCenteredScrollTop(container, targetEl);

  if (top === null || !container) {
    return;
  }

  if (behavior === 'smooth' && hasScrollTo(container)) {
    container.scrollTo({ top, behavior: 'smooth' });

    return;
  }

  container.scrollTop = top;
}

export function channelModelStorageKey(channelId: string) {
  return `fleet_chat_model:${channelId}`;
}

export function resolveSelectedModelForView({
  focusedTopicID = '',
  topicByID = null,
  channelId = '',
  storage = null,
}: {
  focusedTopicID?: string;
  topicByID?: ReadonlyMap<string, TopicRecord> | null;
  channelId?: string;
  storage?: Pick<Storage, 'getItem'> | null;
} = {}) {
  if (focusedTopicID) {
    return (topicByID?.get(focusedTopicID)?.model ?? '').trim();
  }

  if (storage && hasStorageGetItem(storage) && channelId) {
    return (storage.getItem(channelModelStorageKey(channelId)) ?? '').trim();
  }

  return '';
}

export function trimApprovalSet(set: Set<string>) {
  while (set.size > 200) {
    const oldest = set.values().next().value;

    if (oldest === undefined) {
      break;
    }

    set.delete(oldest);
  }
}

export function decodeChannelList(list: JsonValue[]) {
  const out: ChannelInfo[] = [];

  for (const item of list) {
    if (!isJsonObject(item)) {
      continue;
    }

    const id = getStringProp(item, 'id');

    if (id) {
      out.push({
        id,
        title: getStringProp(item, 'title'),
        model: getStringProp(item, 'model'),
        attention_count: getNumberProp(item, 'attention_count'),
      });
    }
  }

  return out;
}

export function extractAuthGrants(msgRes: ChannelMessagesPayload) {
  if (Array.isArray(msgRes.auth_grants) && msgRes.auth_grants.length > 0) {
    return msgRes.auth_grants;
  }

  if (msgRes.auth_grant) {
    return [msgRes.auth_grant];
  }

  return msgRes.host_exec_grant ? [msgRes.host_exec_grant] : [];
}

export function extractServerRuns(msgRes: ChannelMessagesPayload) {
  if (Array.isArray(msgRes.active_runs)) {
    return msgRes.active_runs;
  }

  return msgRes.active_run ? [msgRes.active_run] : [];
}

function toFallbackChatMessage(m: StreamChatMessage) {
  const widgets = decodeChatWidgets(toJsonValue(m.widgets));

  const state =
    m._sendState === 'pending' || m._sendState === 'failed' || m._sendState === 'sent'
      ? m._sendState
      : undefined;

  return {
    role: m.role || 'assistant',
    content: m.content,
    channel_id: m.channel_id,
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
    id: isNumber(m.id) ? m.id : undefined,
    _sendState: state,
    widgets: Array.isArray(m.widgets) ? widgets : undefined,
  } satisfies ChatMessage;
}

function isTopicVisibleInAllView(
  topicID: string | undefined,
  topicByID: ReadonlyMap<string, TopicRecord>
) {
  if (!topicID) {
    return true;
  }

  const status = topicByID.get(topicID)?.status;

  return status !== 'done' && status !== 'archived';
}

export function buildMergedMessages(
  lastLoadedMsgs: readonly ChatMessage[],
  optimisticMsgs: readonly ChatMessage[],
  focusedTopicID: string,
  activeChannel: string = '',
  topicByID?: ReadonlyMap<string, TopicRecord>
) {
  const closedTopics = !focusedTopicID.trim() && activeChannel !== 'events' ? topicByID : undefined;

  const visibleLoaded = closedTopics
    ? lastLoadedMsgs.filter((m) => isTopicVisibleInAllView(m.topic_id, closedTopics))
    : lastLoadedMsgs.slice();

  const visibleOptimistic = closedTopics
    ? optimisticMsgs.filter((m) => isTopicVisibleInAllView(m.topic_id, closedTopics))
    : optimisticMsgs.slice();

  const rawMerged = mergeChatMessages(
    visibleLoaded,
    visibleOptimistic,
    null,
    focusedTopicID,
    activeChannel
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

  return rawMerged.map((m) => {
    const clientHit = m._clientID ? byClient.get(m._clientID) : undefined;

    if (clientHit) {
      return clientHit;
    }

    const serverHit = isNumber(m.id) ? byServer.get(m.id) : undefined;

    return serverHit ?? toFallbackChatMessage(m);
  });
}

export function filterLoadedApprovals(
  rawApprovals: ApprovalRecord[] | undefined,
  activeChannel: string,
  focusedTopicID: string,
  decidedApprovalIDs: ReadonlySet<string>
) {
  const allPending = (rawApprovals || []).filter(
    (a) => a.channel_id === activeChannel && !decidedApprovalIDs.has(a.id)
  );

  return focusedTopicID
    ? allPending.filter((a) => a.topic_id === focusedTopicID || !a.topic_id)
    : allPending;
}

export function scrollToMessageElement(
  msgListEl: HTMLElement | null,
  msgId: string | number,
  behavior: ScrollBehavior
) {
  if (!msgListEl) {
    return false;
  }

  const rawId = String(msgId);
  const safeId = 'CSS' in globalThis ? globalThis.CSS.escape(rawId) : rawId;
  const targetEl = msgListEl.querySelector<HTMLElement>(`[data-msg-id="${safeId}"]`);

  if (!targetEl) {
    return false;
  }

  scrollMessageIntoContainer(msgListEl, targetEl, { behavior });

  return true;
}

export interface ChatRuntimeMaps {
  streamCtrl: ChatStreamController | null;
  routeAbort: AbortController | null;
  channelLoadSeq: number;
  allTopicsLoadSeq: number;
  topicModelPatchSeq: number;
  pendingTopicModelPatch: Map<string, { seq: number; model: string }>;
  recentMessageUpserts: Map<number, { msg: ChatMessage; seq: number }>;
  retryInfoByClientID: Map<string, OptimisticRetryInfo>;
  decidedApprovalIDs: Set<string>;
  inFlightApprovalIDs: Set<string>;
  kbTimers: Set<ReturnType<typeof setTimeout>>;
}

export function createChatRuntimeMaps() {
  const maps: ChatRuntimeMaps = {
    streamCtrl: null,
    routeAbort: null,
    channelLoadSeq: 0,
    allTopicsLoadSeq: 0,
    topicModelPatchSeq: 0,
    pendingTopicModelPatch: new Map<string, { seq: number; model: string }>(),
    recentMessageUpserts: new Map<number, { msg: ChatMessage; seq: number }>(),
    retryInfoByClientID: new Map<string, OptimisticRetryInfo>(),
    decidedApprovalIDs: new Set<string>(),
    inFlightApprovalIDs: new Set<string>(),
    kbTimers: new Set<ReturnType<typeof setTimeout>>(),
  };

  return maps;
}

export function clearDeepLinkHash(activeChannel: string) {
  if ('window' in globalThis && window.location.hash.includes('?') && 'history' in globalThis) {
    history.replaceState(null, '', `#chat/${encodeURIComponent(activeChannel)}`);
  }
}

export function applyViewportMetrics(drawerOpen: boolean, drawerRootEl: HTMLElement | null) {
  const vv = window.visualViewport;
  const vh = vv ? vv.height : window.innerHeight;
  const vt = vv ? vv.offsetTop : 0;
  const kbOpen = vv ? window.innerHeight - vv.height > 110 : false;
  document.documentElement.style.setProperty('--vvh', `${Math.round(vh)}px`);
  document.documentElement.style.setProperty('--vvt', `${Math.round(vt)}px`);
  document.documentElement.classList.toggle('kb-open', kbOpen);
  const ae = document.activeElement;

  if (kbOpen) {
    window.scrollTo(0, 0);
  }

  return Boolean(kbOpen && drawerOpen && drawerRootEl && ae && drawerRootEl.contains(ae));
}

export function parseSettingsTab(tab: string) {
  if (
    tab === 'models' ||
    tab === 'integrations' ||
    tab === 'sandbox' ||
    tab === 'alerts' ||
    tab === 'timers'
  ) {
    return tab;
  }

  return 'general';
}

function collectReceiptApprovalIDs(approvals: readonly ApprovalRecord[]) {
  const approvalIDs: string[] = [];

  for (const a of approvals) {
    if (a.id) {
      approvalIDs.push(a.id);
    }
  }

  return approvalIDs;
}

function collectReceiptMessageIDs(messages: readonly ChatMessage[]) {
  const messageIDs: number[] = [];

  for (const m of messages) {
    if (isNumber(m.id) && m.id > 0) {
      messageIDs.push(m.id);
    }
  }

  return messageIDs;
}

function maxReceiptMessageID(messages: readonly ChatMessage[]) {
  let maxID = 0;

  for (const m of messages) {
    if (isNumber(m.id) && m.id > maxID) {
      maxID = m.id;
    }
  }

  return maxID;
}

export interface ChatReceiptTarget {
  activeChannel: string;
  focusedTopicID: string;
  pendingApprovals: readonly ApprovalRecord[];
  lastLoadedMsgs: readonly ChatMessage[];
}

export function emitChatReadReceipts(s: ChatReceiptTarget, mergedMessages: readonly ChatMessage[]) {
  if (!isUserActivelyViewing() || s.activeChannel === 'events') {
    return;
  }

  const approvalIDs = collectReceiptApprovalIDs(s.pendingApprovals);

  if (s.focusedTopicID) {
    const messageIDs = collectReceiptMessageIDs(mergedMessages);

    if (messageIDs.length > 0 || approvalIDs.length > 0) {
      void sendReadReceipt({
        channelID: s.activeChannel,
        topicID: s.focusedTopicID,
        messageIDs,
        approvalIDs,
      });
    }

    return;
  }

  const upToMessageID = maxReceiptMessageID(s.lastLoadedMsgs);

  if (upToMessageID > 0 || approvalIDs.length > 0) {
    void sendReadReceipt({
      channelID: s.activeChannel,
      upToMessageID,
      approvalIDs,
    });
  }
}

export function destroyChatRuntime(maps: ChatRuntimeMaps) {
  maps.routeAbort?.abort();
  maps.streamCtrl?.destroy();

  for (const id of maps.kbTimers) {
    clearTimeout(id);
  }

  maps.kbTimers.clear();
  appStore.activeChatChannel = '';
  appStore.activeChatTopic = '';
  syncWebPresence();

  if ('document' in globalThis) {
    document.documentElement.classList.remove('kb-open');
  }
}

export async function jumpToDeepLinkedMessage(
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
