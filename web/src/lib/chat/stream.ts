import {
  getArrayProp,
  getBooleanProp,
  getNumberProp,
  getStringProp,
  isNumber,
  isString,
  type JsonObject,
  type JsonValue,
  parseJsonValue,
  readErrorMessage,
  readJsonObject,
} from '../decode';
import type { ChatWidget } from '../types';
import { formatElapsedSince } from './format';
import type { TopicRecord } from './topics';

export interface ActiveToolCall {
  call_id?: string;
  name?: string;
  summary?: string;
  args_preview?: string;
  started_at?: string;
  inner?: boolean;
}

export interface StreamStep {
  call_id?: string;
  name?: string;
  summary?: string;
  args_preview?: string;
  output_preview?: string;
  status?: string;
  duration_ms?: number;
  error?: string;
  round?: number;
  inner?: boolean;
}

export interface ActiveRunState {
  topic_id?: string;
  model?: string;
  phase?: string;
  trigger_preview?: string;
  started_at?: string;
  grant_turn?: number;
  grant_max_turns?: number;
  round?: number;
  max_rounds?: number;
  tool_calls?: number;
  inner_tool_calls?: number;
  tool_name?: string;
  active_tools?: ActiveToolCall[];
  steps?: StreamStep[];
  stopping?: boolean;
  has_text?: boolean;
  topic_title?: string;
  reasoning?: string;
  notes?: string[];
}

export interface ChatMessage {
  id?: number | string;
  _clientID?: string;
  _serverID?: number;
  _sendState?: string;
  _sendError?: string;
  _afterMaxServerID?: number;
  role?: string;
  content?: string;
  topic_id?: string;
  reply_to_id?: number;
  source?: string;
  created_at?: string;
  model?: string;
  prompt_tokens?: number;
  cached_tokens?: number;
  completion_tokens?: number;
  cost_usd?: number;
  widgets?: ChatWidget[] | JsonValue;
}

export interface ConfirmedMessageEntry {
  msg?: ChatMessage;
  addedAtLoadSeq?: number;
}

export type ConfirmedMessagesInput =
  | Map<number | string, ConfirmedMessageEntry | ChatMessage>
  | readonly (ConfirmedMessageEntry | ChatMessage)[]
  | null
  | undefined;

export interface StreamStatusClassification {
  dotClass: string;
  title: string;
  ariaLabel: string;
  bannerText: string;
  bannerVariant: '' | 'warn' | 'danger';
}

export type StreamFrameHandle =
  | { kind: 'raf'; id: number }
  | { kind: 'timer'; id: ReturnType<typeof setTimeout> }
  | null;

export interface StreamEntry {
  key: string;
  runSeq: number;
  completing: boolean;
  run: ActiveRunState;
  text: string;
  reasoning: string;
  notes: string[];
  userToggledWork: boolean | null;
  openToolIDs: Set<string>;
  raf: StreamFrameHandle;
  workRaf: StreamFrameHandle;
  routingRevealed: boolean;
}

export interface StreamEntrySnapshot {
  key: string;
  runSeq: number;
  completing: boolean;
  run: ActiveRunState;
  text: string;
  reasoning: string;
  notes: string[];
  userToggledWork: boolean | null;
  openToolIDs: string[];
  routingRevealed: boolean;
  pureRouting: boolean;
  visible: boolean;
}

export interface ReconcileNode {
  parentNode: object | null;
  remove(): void;
}

export interface ReconcileContainer<NodeT extends ReconcileNode> {
  children: ArrayLike<ReconcileNode | null | undefined>;
  replaceChild(newNode: NodeT, oldNode: ReconcileNode): void;
  insertBefore(newNode: NodeT, refNode: ReconcileNode | null): void;
}

export interface ReconcileEntry<NodeT> {
  node: NodeT;
  key: string;
}

export interface MessageRenderKeyOptions {
  topicByID: ReadonlyMap<string, TopicRecord>;
  isEventsFeed: boolean;
  detailVisibility: string;
  resolveTopicTone: (topicID: string) => number;
}

export type ToastLevel = 'info' | 'ok' | 'warn' | 'error';

export type StreamApiFn = (
  method: string,
  path: string,
  body?: JsonValue | Record<never, never>,
  opts?: { signal?: AbortSignal | null }
) => Promise<JsonObject | null>;

export interface SSEEventPayload {
  status?: string;
  channel_id?: string;
  topic_id?: string;
  data?: JsonObject;
}

export interface SSEEventDetail {
  type: string;
  payload?: SSEEventPayload;
}

export interface ChatStreamControllerDeps {
  signal?: AbortSignal | null;
  activeChannel: string;
  isEventsFeed?: boolean;
  initialStreamStatus?: string;
  api?: StreamApiFn;
  fetchFn?: typeof fetch;
  listenWindow?: boolean;
  getFocusedTopicID: () => string;
  getTopicByID?: () => ReadonlyMap<string, TopicRecord>;
  isNearBottom?: () => boolean;
  scrollMessagesToBottom?: () => void;
  loadChannelData: () => Promise<void> | undefined;
  refreshAllTopics?: (() => Promise<void> | undefined) | null;
  onChannelsUpdated?: (channels: JsonValue[]) => void;
  fetchLocationStatus?: () => Promise<void> | undefined;
  onLocationUpdated?: (data: JsonObject | null) => void;
  onAutoApproveUpdated?: (enabled: boolean) => void;
  onStatusChange?: (status: string, info: StreamStatusClassification) => void;
  onStreamsChange?: (streams: StreamEntrySnapshot[], queuedCount: number) => void;
  onToast?: (message: string, level?: ToastLevel) => void;
  onSessionsSSE?: (type: string, payload: SSEEventPayload) => void;
  onSchedulesSSE?: (type: string, payload: SSEEventPayload) => void;
  onDismissPendingApproval?: (approvalID: string) => boolean;
  onChannelReset?: () => void;
}

export interface ChatStreamController {
  handleSSE: (evOrDetail: CustomEvent<SSEEventDetail> | SSEEventDetail) => void;
  syncServerActiveRuns: (runsList: readonly ActiveRunState[] | null | undefined) => void;
  getStreams: () => StreamEntrySnapshot[];
  getVisibleStreams: (focusedTopicID?: string) => StreamEntrySnapshot[];
  getQueuedCount: () => number;
  setQueuedCount: (n: number) => void;
  getStatus: () => StreamStatusClassification;
  setStatus: (txt: string) => StreamStatusClassification;
  toggleWorkOpen: (topicID: string, open: boolean) => void;
  toggleToolOpen: (topicID: string, stepKey: string, open: boolean) => void;
  clearAllStreams: () => void;
  clearStreamEntry: (topicID: string) => void;
  cancelStreamRun: (topicID: string) => Promise<void>;
  refreshChannelsNow: () => Promise<void>;
  destroy: () => void;
}

function isArrayOf<T>(value: readonly T[] | null | undefined): value is readonly T[] {
  return Array.isArray(value);
}

/**
 * Strip provider prefix from a model slug (e.g. "anthropic/claude-haiku-5.5" -> "claude-haiku-5.5").
 */
export function shortModelName(slug: string | null | undefined) {
  const s = (slug || '').trim();
  const idx = s.indexOf('/');

  return idx >= 0 ? s.slice(idx + 1) : s;
}

/**
 * Reconcile message DOM nodes in exact array order while preserving unchanged nodes.
 */
export function reconcileMessageNodes<T, NodeT extends ReconcileNode>(
  container: ReconcileContainer<NoInfer<NodeT>>,
  renderedMap: Map<string, ReconcileEntry<NoInfer<NodeT>>>,
  items: readonly T[],
  getId: (item: T, index: number) => string,
  getKey: (item: T) => string,
  buildNode: (item: T, index: number) => NodeT
) {
  const nextIds = new Set<string>();

  for (let i = 0; i < items.length; i++) {
    nextIds.add(getId(items[i], i));
  }

  for (const [id, entry] of renderedMap) {
    if (!nextIds.has(id)) {
      entry.node.remove();
      renderedMap.delete(id);
    }
  }

  for (let i = 0; i < items.length; i++) {
    const item = items[i];
    const id = getId(item, i);
    const key = getKey(item);
    const existing = renderedMap.get(id);
    let node: NodeT;

    if (existing && existing.key === key) {
      node = existing.node;
    } else {
      node = buildNode(item, i);

      if (existing?.node && existing.node.parentNode === container) {
        container.replaceChild(node, existing.node);
      }

      renderedMap.set(id, { node, key });
    }

    const curAtIndex = container.children[i] ?? null;

    if (curAtIndex !== node) {
      container.insertBefore(node, curAtIndex);
    }
  }
}

/**
 * Compute stable DOM/Svelte keyed-each identifier for a chat message.
 */
export function messageDOMKey(m: ChatMessage | null | undefined, i: number) {
  if (m?._clientID) {
    return `client:${m._clientID}`;
  }

  if (m && m.id !== undefined) {
    return `id:${m.id}`;
  }

  return `idx:${i}`;
}

function formatTopicRenderSignature(top: TopicRecord | null | undefined) {
  if (!top) {
    return '';
  }

  return `${top.title}:${top.attention_state}:${top.status}:${Boolean(top.needs_user)}`;
}

function formatMessageTokenUsage(m: ChatMessage) {
  return [
    m.model || '',
    m.prompt_tokens || 0,
    m.cached_tokens || 0,
    m.completion_tokens || 0,
    m.cost_usd || 0,
  ];
}

/**
 * Compute deterministic render signature for a message bubble given topic/UI state.
 */
export function messageRenderKey(m: ChatMessage, opts: MessageRenderKeyOptions) {
  const { topicByID, isEventsFeed, detailVisibility, resolveTopicTone } = opts;
  const top = m.topic_id ? topicByID.get(m.topic_id) : null;
  const tone = !isEventsFeed && m.topic_id ? resolveTopicTone(m.topic_id) : -1;

  return JSON.stringify([
    m.role || '',
    m.content || '',
    m.topic_id || '',
    m.reply_to_id || 0,
    m.source || '',
    m.created_at || '',
    m._sendState || '',
    m._sendError || '',
    formatTopicRenderSignature(top),
    tone,
    ...formatMessageTokenUsage(m),
    m.widgets || null,
    detailVisibility,
  ]);
}

function normalizeOptimisticMatchContent(raw: string | null | undefined) {
  return (raw || '')
    .trim()
    .replace(
      /^(?:\/(?:new|auto-approve|autoapprove|yolo|ping|notify|[a-z0-9._-]+)|\$[a-z0-9._-]+)\s+/gi,
      ''
    )
    .trim();
}

function optimisticMatchesServerMessage(opt: ChatMessage, srv: ChatMessage) {
  if (srv.role !== 'user') {
    return false;
  }

  if (opt._serverID && srv.id === opt._serverID) {
    return true;
  }

  if (opt._sendState !== 'pending') {
    return false;
  }

  if (!isNumber(srv.id) || srv.id <= (opt._afterMaxServerID || 0)) {
    return false;
  }

  if (opt.topic_id && srv.topic_id && opt.topic_id !== srv.topic_id) {
    return false;
  }

  const optText = (opt.content || '').trim();
  const srvText = (srv.content || '').trim();

  if (optText === srvText) {
    return true;
  }

  const optNorm = normalizeOptimisticMatchContent(optText);

  return Boolean(optNorm && optNorm === srvText);
}

function isConfirmedMessageEntry(
  item: ConfirmedMessageEntry | ChatMessage
): item is ConfirmedMessageEntry {
  return 'msg' in item || 'addedAtLoadSeq' in item;
}

function unwrapConfirmedMessage(item: ConfirmedMessageEntry | ChatMessage) {
  if (isConfirmedMessageEntry(item)) {
    return item.msg ?? null;
  }

  return item;
}

function collectConfirmedEntries(confirmedMsgs: ConfirmedMessagesInput) {
  if (!confirmedMsgs) {
    return [];
  }

  if (confirmedMsgs instanceof Map) {
    return Array.from(confirmedMsgs.values());
  }

  return isArrayOf(confirmedMsgs) ? confirmedMsgs : [];
}

function appendConfirmedMessages(
  base: ChatMessage[],
  serverIDs: Set<number>,
  confirmedMsgs: ConfirmedMessagesInput,
  focus: string
) {
  const extras: ChatMessage[] = [];

  for (const item of collectConfirmedEntries(confirmedMsgs)) {
    const m = unwrapConfirmedMessage(item);

    if (!(m && isNumber(m.id)) || m.id <= 0 || serverIDs.has(m.id)) {
      continue;
    }

    if (focus && m.topic_id !== focus) {
      continue;
    }

    serverIDs.add(m.id);
    extras.push(m);
  }

  extras.sort((a, b) => Number(a.id) - Number(b.id));
  base.push(...extras);
}

function matchesAnyServerMessage(
  opt: ChatMessage,
  base: readonly ChatMessage[],
  matchedServerIDs: Set<number>
) {
  for (const srv of base) {
    if (!isNumber(srv.id) || matchedServerIDs.has(srv.id)) {
      continue;
    }

    if (optimisticMatchesServerMessage(opt, srv)) {
      matchedServerIDs.add(srv.id);

      return true;
    }
  }

  return false;
}

function collectPendingOptimistic(
  optimisticMsgs: readonly ChatMessage[],
  base: readonly ChatMessage[],
  serverIDs: Set<number>,
  focus: string
) {
  const matchedServerIDs = new Set<number>();
  const pendingOrFailed: ChatMessage[] = [];

  for (const opt of optimisticMsgs) {
    if (focus && opt.topic_id !== focus) {
      continue;
    }

    if (opt._serverID && serverIDs.has(opt._serverID)) {
      continue;
    }

    if (!matchesAnyServerMessage(opt, base, matchedServerIDs)) {
      pendingOrFailed.push(opt);
    }
  }

  return pendingOrFailed;
}

/**
 * Merge authoritative server messages with locally confirmed and in-flight/failed optimistic messages without duplicates.
 */
export function mergeChatMessages(
  serverMsgs: readonly ChatMessage[] = [],
  optimisticMsgs: readonly ChatMessage[] = [],
  confirmedMsgs: ConfirmedMessagesInput = null,
  focusedTopicID: string = ''
) {
  const focus = focusedTopicID.trim();
  const base = isArrayOf(serverMsgs) ? serverMsgs.slice() : [];
  const serverIDs = new Set<number>();

  for (const m of base) {
    if (isNumber(m.id) && m.id > 0) {
      serverIDs.add(m.id);
    }
  }

  appendConfirmedMessages(base, serverIDs, confirmedMsgs, focus);

  const pendingOrFailed = collectPendingOptimistic(
    isArrayOf(optimisticMsgs) ? optimisticMsgs : [],
    base,
    serverIDs,
    focus
  );

  return [...base, ...pendingOrFailed];
}

/**
 * Classify SSE stream status into compact indicator dot and optional status-bar banner props.
 */
export function classifyStreamStatusDot(statusText: string | null | undefined) {
  const s = (statusText || 'connecting').trim().toLowerCase();

  if (s === 'live') {
    return {
      dotClass: 'chat-status-dot chat-status-dot-live',
      title: 'Connected (live)',
      ariaLabel: 'Stream live',
      bannerText: '',
      bannerVariant: '',
    } satisfies StreamStatusClassification;
  }

  if (s === 'reconnecting') {
    return {
      dotClass: 'chat-status-dot chat-status-dot-reconnecting',
      title: 'Reconnecting…',
      ariaLabel: 'Stream reconnecting',
      bannerText: 'Reconnecting…',
      bannerVariant: 'warn',
    } satisfies StreamStatusClassification;
  }

  if (s === 'offline') {
    return {
      dotClass: 'chat-status-dot chat-status-dot-offline',
      title: 'Offline',
      ariaLabel: 'Stream offline',
      bannerText: 'Offline',
      bannerVariant: 'danger',
    } satisfies StreamStatusClassification;
  }

  return {
    dotClass: 'chat-status-dot chat-status-dot-connecting',
    title: `Stream status: ${s}`,
    ariaLabel: `Stream status: ${s}`,
    bannerText: '',
    bannerVariant: '',
  } satisfies StreamStatusClassification;
}

function formatToolsSummaryText(run: ActiveRunState) {
  const steps = isArrayOf(run.steps) ? run.steps : [];
  const stepTopCount = steps.filter((s) => !s.inner).length;
  const stepInnerCount = steps.filter((s) => s.inner).length;

  const topCount = isNumber(run.tool_calls) ? Math.max(run.tool_calls, stepTopCount) : stepTopCount;

  const innerCount = isNumber(run.inner_tool_calls)
    ? Math.max(run.inner_tool_calls, stepInnerCount)
    : stepInnerCount;

  if (innerCount > 0) {
    const innerText = `${innerCount} inner call${innerCount === 1 ? '' : 's'}`;

    return topCount > 0 ? `${topCount} tool${topCount === 1 ? '' : 's'} · ${innerText}` : innerText;
  }

  if (topCount > 0) {
    return `${topCount} tool${topCount === 1 ? '' : 's'} used`;
  }

  return '';
}

function formatMultiToolHeadline(
  activeTools: readonly ActiveToolCall[],
  startedAt: string | undefined,
  nowMs: number
) {
  const names = activeTools
    .slice(0, 2)
    .flatMap((t) => (t.name ? [t.name] : []))
    .join(', ');

  const extra = activeTools.length > 2 ? ` +${activeTools.length - 2}` : '';

  const earliest =
    activeTools.flatMap((t) => (t.started_at ? [t.started_at] : [])).sort()[0] || startedAt;

  const elapsed = formatElapsedSince(earliest, nowMs);

  return `Running ${activeTools.length} tools${names ? `: ${names}${extra}` : ''}${elapsed ? ` · ${elapsed}` : ''}`;
}

function formatThinkingHeadline(
  run: ActiveRunState,
  modelLabel: string,
  gt: string,
  toolsSummary: string,
  nowMs: number
) {
  const parts = [`Thinking (${modelLabel}${gt})`];

  if ((run.round || 0) > 1) {
    parts.push(`round ${run.round}/${run.max_rounds || 60}`);
  }

  if (toolsSummary) {
    parts.push(toolsSummary);
  }

  const ts = run.started_at ? Date.parse(run.started_at) : Number.NaN;

  if (Number.isFinite(ts) && nowMs - ts >= 2000) {
    const elapsed = formatElapsedSince(run.started_at, nowMs);

    if (elapsed) {
      parts.push(elapsed);
    }
  }

  return parts.join(' · ');
}

function formatActiveToolsHeadline(
  activeTools: readonly ActiveToolCall[],
  startedAt: string | undefined,
  nowMs: number
) {
  if (activeTools.length > 1) {
    return formatMultiToolHeadline(activeTools, startedAt, nowMs);
  }

  const t = activeTools[0];
  const argPart = t.summary ? `(${t.summary})` : '';
  const elapsed = formatElapsedSince(t.started_at || startedAt, nowMs);

  return `Calling ${t.name || 'tool'}${argPart}${elapsed ? ` · ${elapsed}` : ''}`;
}

function formatWritingHeadline(modelLabel: string, gt: string, toolsSummary: string) {
  const toolsPart = toolsSummary ? ` · ${toolsSummary}` : '';

  return `Writing (${modelLabel || 'assistant'}${gt})${toolsPart}`;
}

function formatModelPhaseHeadline(run: ActiveRunState, nowMs: number) {
  const toolsSummary = formatToolsSummaryText(run);
  const modelLabel = run.model ? shortModelName(run.model) : '';
  const gt = run.grant_turn ? ` · topic ${run.grant_turn}/${run.grant_max_turns || 5}` : '';

  if (run.phase === 'streaming' || run.has_text) {
    return formatWritingHeadline(modelLabel, gt, toolsSummary);
  }

  if (!run.model || run.phase === 'routing') {
    return 'Routing…';
  }

  return formatThinkingHeadline(run, modelLabel, gt, toolsSummary, nowMs);
}

function formatRunBaseHeadline(run: ActiveRunState, nowMs: number) {
  const activeTools = isArrayOf(run.active_tools) ? run.active_tools : [];

  if (run.phase === 'approval') {
    const elapsed = formatElapsedSince(run.started_at, nowMs);

    return `Waiting for approval (${run.tool_name || 'action'})${elapsed ? ` · ${elapsed}` : ''}…`;
  }

  if (activeTools.length > 0) {
    return formatActiveToolsHeadline(activeTools, run.started_at, nowMs);
  }

  if (run.tool_name) {
    const elapsed = formatElapsedSince(run.started_at, nowMs);

    return `Calling ${run.tool_name}${elapsed ? ` · ${elapsed}` : ''}`;
  }

  return formatModelPhaseHeadline(run, nowMs);
}

/**
 * Format a single-line status headline for an active assistant run.
 */
export function formatActivityHeadline(
  run: ActiveRunState | null | undefined,
  queuedCount: number = 0,
  nowMs: number = Date.now()
) {
  if (!run) {
    return '';
  }

  if (run.stopping) {
    return 'Stopping…';
  }

  const base = formatRunBaseHeadline(run, nowMs);

  return queuedCount > 0 ? `${base} · ${queuedCount} queued` : base;
}

function formatHeadToolsLabel(activeTools: readonly ActiveToolCall[], elapsed: string) {
  const names = activeTools
    .slice(0, 2)
    .flatMap((t) => (t.name ? [t.name] : []))
    .join(', ');

  const extra = activeTools.length > 2 ? ` +${activeTools.length - 2}` : '';

  return `Running ${names || 'tool'}${extra}${elapsed ? ` · ${elapsed}` : ''}`;
}

function formatIdleHeadPhase(r: ActiveRunState, elapsed: string) {
  if (!r.model || r.phase === 'routing') {
    return 'Routing…';
  }

  const roundPart = (r.round || 0) > 1 ? ` · round ${r.round}` : '';

  return `Thinking${roundPart}${elapsed ? ` · ${elapsed}` : ''}`;
}

/**
 * Format compact header phase label for a live streaming assistant card.
 */
export function formatStreamHeadPhase(
  entry: { run?: ActiveRunState; text?: string },
  nowMs: number = Date.now()
) {
  const r = entry.run || {};

  if (r.stopping) {
    return 'Stopping…';
  }

  const activeTools = isArrayOf(r.active_tools) ? r.active_tools : [];
  const elapsed = formatElapsedSince(r.started_at, nowMs);

  if (r.phase === 'approval') {
    return `Waiting for approval (${r.tool_name || 'action'})${elapsed ? ` · ${elapsed}` : ''}`;
  }

  if (activeTools.length > 0) {
    return formatHeadToolsLabel(activeTools, elapsed);
  }

  if (entry.text?.trim()) {
    return elapsed ? `Writing · ${elapsed}` : 'Writing…';
  }

  return formatIdleHeadPhase(r, elapsed);
}

/**
 * Return true while a run is still in the brief pure-routing phase before reveal.
 */
export function isPureRoutingRun(
  entry: Pick<StreamEntry, 'run' | 'reasoning' | 'routingRevealed'>
) {
  const r = entry.run;
  const hasTools = isArrayOf(r.active_tools) && r.active_tools.length > 0;
  const hasSteps = isArrayOf(r.steps) && r.steps.length > 0;
  const hasReasoning = Boolean(entry.reasoning && entry.reasoning.trim().length > 0);

  return (
    (!r.model || r.phase === 'routing') &&
    !r.has_text &&
    !hasTools &&
    !hasSteps &&
    !hasReasoning &&
    !r.stopping &&
    !entry.routingRevealed
  );
}

function parseResponseObject(text: string) {
  if (!text) {
    return null;
  }

  try {
    const parsed = parseJsonValue(text);

    return readJsonObject(parsed);
  } catch {
    return null;
  }
}

function createFetchApi(fetchImpl: typeof fetch) {
  const fn: StreamApiFn = async (method, path, body, opts = {}) => {
    const headers: { [key: string]: string } = {};
    let serialized: string | undefined;

    if (body !== undefined) {
      headers['Content-Type'] = 'application/json';
      serialized = JSON.stringify(body);
    }

    const resp = await fetchImpl(path, {
      method,
      headers,
      body: serialized,
      credentials: 'same-origin',
      signal: opts.signal ?? undefined,
    });

    const parsed = parseResponseObject(await resp.text());

    if (!resp.ok) {
      const msg = getStringProp(parsed, 'error') || `${resp.status} ${resp.statusText}`;

      throw new Error(msg);
    }

    return parsed;
  };

  return fn;
}

function scheduleFrame(cb: () => void) {
  if (typeof requestAnimationFrame !== 'undefined') {
    return { kind: 'raf', id: requestAnimationFrame(cb) } satisfies StreamFrameHandle;
  }

  return { kind: 'timer', id: setTimeout(cb, 0) } satisfies StreamFrameHandle;
}

function cancelFrame(handle: StreamFrameHandle) {
  if (!handle) {
    return;
  }

  if (handle.kind === 'raf' && typeof cancelAnimationFrame !== 'undefined') {
    cancelAnimationFrame(handle.id);
  } else if (handle.kind === 'timer') {
    clearTimeout(handle.id);
  }
}

function noop() {
  return undefined;
}

function streamKeyOf(topicID: string | null | undefined) {
  return (topicID || '').trim();
}

function resolvePayloadTopicID(d: SSEEventPayload) {
  return streamKeyOf(d.topic_id || getStringProp(d.data, 'topic_id'));
}

function buildRunStartState(tid: string, sd: JsonObject | undefined, prevRun: ActiveRunState) {
  const triggerPreview = getStringProp(sd, 'trigger_preview') || prevRun.trigger_preview || '';

  const startedAt =
    getStringProp(sd, 'started_at') || prevRun.started_at || new Date().toISOString();

  return {
    topic_id: tid,
    model: getStringProp(sd, 'model'),
    phase: getStringProp(sd, 'phase', 'thinking') || 'thinking',
    trigger_preview: triggerPreview,
    started_at: startedAt,
    grant_turn: getNumberProp(sd, 'grant_turn', 0),
    grant_max_turns: getNumberProp(sd, 'grant_max_turns', 5) || 5,
    round: 1,
    max_rounds: 60,
    tool_calls: 0,
    inner_tool_calls: 0,
    tool_name: '',
    active_tools: [],
    steps: [],
    stopping: false,
    has_text: false,
  } satisfies ActiveRunState;
}

function nextToolCallCount(
  rawVal: JsonValue | undefined,
  prev: number,
  isInner: boolean,
  countInner: boolean
) {
  if (isNumber(rawVal)) {
    return rawVal;
  }

  return isInner === countInner ? prev + 1 : prev;
}

function applyToolStartToEntry(entry: StreamEntry, td: JsonObject | undefined) {
  const isInner = getBooleanProp(td, 'inner');
  const tdName = getStringProp(td, 'name', 'tool') || 'tool';
  const tdRound = getNumberProp(td, 'round', 0);
  const tdToolCalls = getNumberProp(td, 'tool_calls', 0);
  const tdInnerCalls = getNumberProp(td, 'inner_tool_calls', 0);

  const callID =
    getStringProp(td, 'call_id') || `${tdName}-${tdRound}-${tdToolCalls}-${tdInnerCalls}`;

  const prevActive = isArrayOf(entry.run.active_tools) ? entry.run.active_tools : [];
  const nextActive = prevActive.filter((a) => a.call_id !== callID);
  nextActive.push({
    call_id: callID,
    name: tdName,
    summary: getStringProp(td, 'summary'),
    args_preview: getStringProp(td, 'args_preview'),
    started_at: getStringProp(td, 'started_at') || new Date().toISOString(),
    inner: isInner,
  });

  const tdModel = getStringProp(td, 'model');
  const tdMaxRounds = getNumberProp(td, 'max_rounds', 0);

  entry.run = {
    ...entry.run,
    model: tdModel || entry.run.model || '',
    phase: 'tool',
    tool_name: tdName,
    round: tdRound || entry.run.round || 0,
    max_rounds: tdMaxRounds || entry.run.max_rounds || 60,
    tool_calls: nextToolCallCount(td?.tool_calls, entry.run.tool_calls || 0, isInner, false),
    inner_tool_calls: nextToolCallCount(
      td?.inner_tool_calls,
      entry.run.inner_tool_calls || 0,
      isInner,
      true
    ),
    active_tools: nextActive,
  };
}

function removeFinishedTool(
  prevActive: readonly ActiveToolCall[],
  tdCallID: string,
  tdName: string
) {
  if (tdCallID) {
    return prevActive.filter((a) => a.call_id !== tdCallID);
  }

  if (!tdName) {
    return prevActive.slice();
  }

  const idx = prevActive.findIndex((a) => a.name === tdName);

  if (idx < 0) {
    return prevActive.slice();
  }

  return [...prevActive.slice(0, idx), ...prevActive.slice(idx + 1)];
}

function applyToolDoneToEntry(entry: StreamEntry, td: JsonObject | undefined) {
  const tdCallID = getStringProp(td, 'call_id');
  const tdName = getStringProp(td, 'name');
  const prevActive = isArrayOf(entry.run.active_tools) ? entry.run.active_tools : [];
  const nextActive = removeFinishedTool(prevActive, tdCallID, tdName);
  const prevSteps = isArrayOf(entry.run.steps) ? entry.run.steps : [];
  const tdRound = getNumberProp(td, 'round', 0);

  const stepObj: StreamStep = {
    call_id: tdCallID,
    name: tdName || 'tool',
    summary: getStringProp(td, 'summary'),
    args_preview: getStringProp(td, 'args_preview'),
    output_preview: getStringProp(td, 'output_preview'),
    status: getStringProp(td, 'status', 'ok') || 'ok',
    duration_ms: getNumberProp(td, 'duration_ms', 0),
    error: getStringProp(td, 'error'),
    round: tdRound || entry.run.round || 0,
    inner: getBooleanProp(td, 'inner'),
  };

  const deduped = tdCallID ? prevSteps.filter((s) => s.call_id !== tdCallID) : prevSteps;
  const nextSteps = [...deduped, stepObj].slice(-40);
  const tdMaxRounds = getNumberProp(td, 'max_rounds', 0);

  entry.run = {
    ...entry.run,
    phase: nextActive.length > 0 ? 'tool' : entry.run.has_text ? 'streaming' : 'thinking',
    tool_name: nextActive.length > 0 ? nextActive[0].name || '' : '',
    round: tdRound || entry.run.round,
    max_rounds: tdMaxRounds || entry.run.max_rounds,
    tool_calls: isNumber(td?.tool_calls) ? td.tool_calls : entry.run.tool_calls,
    inner_tool_calls: isNumber(td?.inner_tool_calls)
      ? td.inner_tool_calls
      : entry.run.inner_tool_calls,
    active_tools: nextActive,
    steps: nextSteps,
  };
}

function mergeServerRunIntoEntry(entry: StreamEntry, r: ActiveRunState) {
  const wasStopping = Boolean(entry.run.stopping);

  const hadText =
    Boolean(entry.run.has_text) || Boolean(entry.text && entry.text.trim().length > 0);

  if (isString(r.reasoning) && r.reasoning.length > entry.reasoning.length) {
    entry.reasoning = r.reasoning;
  }

  if (isArrayOf(r.notes) && r.notes.length > entry.notes.length) {
    entry.notes = r.notes.slice();
  }

  entry.run = {
    ...entry.run,
    ...r,
    active_tools: isArrayOf(r.active_tools) ? r.active_tools : [],
    steps: isArrayOf(r.steps) ? r.steps : [],
    stopping: wasStopping,
    has_text: hadText,
  };

  if (
    entry.run.model ||
    (entry.run.phase && entry.run.phase !== 'routing') ||
    (entry.run.active_tools && entry.run.active_tools.length > 0) ||
    (entry.run.steps && entry.run.steps.length > 0) ||
    entry.reasoning
  ) {
    entry.routingRevealed = true;
  }
}

function snapshotEntry(entry: StreamEntry, focusedTopicID: string) {
  const pureRouting = isPureRoutingRun(entry);
  const hiddenByFocus = Boolean(focusedTopicID && entry.key !== focusedTopicID);

  return {
    key: entry.key,
    runSeq: entry.runSeq,
    completing: entry.completing,
    run: {
      ...entry.run,
      active_tools: isArrayOf(entry.run.active_tools) ? entry.run.active_tools.slice() : [],
      steps: isArrayOf(entry.run.steps) ? entry.run.steps.slice() : [],
    },
    text: entry.text,
    reasoning: entry.reasoning,
    notes: entry.notes.slice(),
    userToggledWork: entry.userToggledWork,
    openToolIDs: Array.from(entry.openToolIDs),
    routingRevealed: entry.routingRevealed,
    pureRouting,
    visible: !(hiddenByFocus || pureRouting),
  } satisfies StreamEntrySnapshot;
}

function createEmptyStreamEntry(key: string) {
  return {
    key,
    runSeq: 0,
    completing: false,
    run: {
      topic_id: key,
      model: '',
      phase: 'routing',
      round: 0,
      max_rounds: 60,
      tool_calls: 0,
      inner_tool_calls: 0,
      tool_name: '',
      active_tools: [],
      steps: [],
      stopping: false,
      has_text: false,
    },
    text: '',
    reasoning: '',
    notes: [],
    userToggledWork: null,
    openToolIDs: new Set<string>(),
    raf: null,
    workRaf: null,
    routingRevealed: false,
  } satisfies StreamEntry;
}

function isCustomSSEEvent(
  ev: CustomEvent<SSEEventDetail | undefined> | SSEEventDetail
): ev is CustomEvent<SSEEventDetail | undefined> {
  return 'detail' in ev;
}

function extractSSEDetail(evOrDetail: CustomEvent<SSEEventDetail | undefined> | SSEEventDetail) {
  if (isCustomSSEEvent(evOrDetail)) {
    return evOrDetail.detail ?? { type: evOrDetail.type };
  }

  return evOrDetail;
}

function readDataIDString(data: JsonObject | undefined) {
  const raw = data?.id;

  if (isString(raw)) {
    return raw;
  }

  if (isNumber(raw)) {
    return String(raw);
  }

  return '';
}

/**
 * Pure callback-driven controller managing SSE subscription, reconnection reloads,
 * live active streams, routing reveal timers, and cancel safety timeouts.
 */
export function createChatStreamController(deps: ChatStreamControllerDeps) {
  const {
    signal = null,
    activeChannel,
    initialStreamStatus = 'connecting',
    api: injectedApi,
    fetchFn = typeof fetch !== 'undefined' ? fetch.bind(globalThis) : undefined,
    listenWindow = true,
    getFocusedTopicID,
    isNearBottom = () => false,
    scrollMessagesToBottom = noop,
    loadChannelData,
    refreshAllTopics = null,
    onChannelsUpdated,
    fetchLocationStatus,
    onLocationUpdated,
    onAutoApproveUpdated,
    onStatusChange,
    onStreamsChange,
    onToast,
    onSessionsSSE,
    onSchedulesSSE,
    onDismissPendingApproval,
    onChannelReset,
  } = deps;

  const callApi: StreamApiFn =
    injectedApi ||
    (fetchFn
      ? createFetchApi(fetchFn)
      : () => Promise.reject(new Error('No fetch or api implementation provided')));

  const activeStreams = new Map<string, StreamEntry>();
  const routingRevealTimers = new Map<string, ReturnType<typeof setTimeout>>();
  const safetyCancelTimers = new Map<string, ReturnType<typeof setTimeout>>();
  let queuedCount = 0;
  let channelAttentionTimer: ReturnType<typeof setTimeout> | null = null;
  let allTopicsTimer: ReturnType<typeof setTimeout> | null = null;
  let lastStreamStatus = initialStreamStatus || 'connecting';
  let currentStatusInfo = classifyStreamStatusDot(lastStreamStatus);

  const getStreams = () => {
    const focus = getFocusedTopicID();

    return Array.from(activeStreams.values()).map((entry) => snapshotEntry(entry, focus));
  };

  const getVisibleStreams = (focusedTopicID?: string) => {
    const focus = focusedTopicID !== undefined ? focusedTopicID : getFocusedTopicID();

    return Array.from(activeStreams.values())
      .map((entry) => snapshotEntry(entry, focus))
      .filter((snap) => snap.visible);
  };

  const scheduleRoutingRevealIfNeeded = (entry: StreamEntry) => {
    if (!isPureRoutingRun(entry) || routingRevealTimers.has(entry.key)) {
      return;
    }

    const timer = setTimeout(() => {
      routingRevealTimers.delete(entry.key);
      const cur = activeStreams.get(entry.key);

      if (cur) {
        cur.routingRevealed = true;
        emitStreams();
      }
    }, 350);

    routingRevealTimers.set(entry.key, timer);
  };

  const emitStreams = () => {
    for (const entry of activeStreams.values()) {
      scheduleRoutingRevealIfNeeded(entry);
    }

    onStreamsChange?.(getStreams(), queuedCount);
  };

  const clearTopicTimers = (key: string) => {
    const rt = routingRevealTimers.get(key);

    if (rt) {
      clearTimeout(rt);
      routingRevealTimers.delete(key);
    }

    const st = safetyCancelTimers.get(key);

    if (st) {
      clearTimeout(st);
      safetyCancelTimers.delete(key);
    }
  };

  const clearStreamEntry = (topicID: string) => {
    const key = streamKeyOf(topicID);
    clearTopicTimers(key);

    const entry = activeStreams.get(key);

    if (!entry) {
      emitStreams();

      return;
    }

    cancelFrame(entry.raf);
    entry.raf = null;
    cancelFrame(entry.workRaf);
    entry.workRaf = null;
    activeStreams.delete(key);
    emitStreams();
  };

  const clearAllStreams = () => {
    for (const t of routingRevealTimers.values()) {
      clearTimeout(t);
    }

    routingRevealTimers.clear();

    for (const t of safetyCancelTimers.values()) {
      clearTimeout(t);
    }

    safetyCancelTimers.clear();

    for (const entry of activeStreams.values()) {
      cancelFrame(entry.raf);
      cancelFrame(entry.workRaf);
    }

    activeStreams.clear();
    emitStreams();
  };

  const ensureStreamEntry = (topicID: string) => {
    const key = streamKeyOf(topicID);
    const existing = activeStreams.get(key);

    if (existing) {
      return existing;
    }

    const entry = createEmptyStreamEntry(key);
    activeStreams.set(key, entry);

    return entry;
  };

  const setStatus = (txt: string) => {
    currentStatusInfo = classifyStreamStatusDot(txt);
    onStatusChange?.(txt || 'connecting', currentStatusInfo);

    return currentStatusInfo;
  };

  setStatus(lastStreamStatus);

  const refreshChannelsNow = async () => {
    try {
      const res = await callApi('GET', '/v1/assistant/channels', undefined, { signal });

      if (signal?.aborted) {
        return;
      }

      onChannelsUpdated?.(getArrayProp(res, 'channels'));
    } catch {
      return;
    }
  };

  const scheduleChannelAttentionRefresh = () => {
    if (channelAttentionTimer) {
      return;
    }

    channelAttentionTimer = setTimeout(() => {
      channelAttentionTimer = null;
      void refreshChannelsNow();
    }, 400);
  };

  const scheduleAllTopicsRefresh = () => {
    if (!refreshAllTopics || allTopicsTimer) {
      return;
    }

    allTopicsTimer = setTimeout(() => {
      allTopicsTimer = null;
      void refreshAllTopics();
    }, 300);
  };

  const syncServerActiveRuns = (runsList: readonly ActiveRunState[] | null | undefined) => {
    const list = isArrayOf(runsList) ? runsList : [];
    const seen = new Set<string>();

    for (const r of list) {
      const k = streamKeyOf(r.topic_id);
      seen.add(k);
      mergeServerRunIntoEntry(ensureStreamEntry(k), r);
    }

    for (const k of Array.from(activeStreams.keys())) {
      if (!(seen.has(k) || activeStreams.get(k)?.completing)) {
        clearStreamEntry(k);
      }
    }

    emitStreams();
  };

  const markStopping = (key: string, val: boolean) => {
    if (key) {
      const cur = activeStreams.get(key);

      if (cur) {
        cur.run.stopping = val;
      }
    } else {
      for (const cur of activeStreams.values()) {
        cur.run.stopping = val;
      }
    }

    emitStreams();
  };

  const scheduleSafetyCancelReload = (key: string) => {
    onToast?.('Stopping run…', 'info');
    const prevTimer = safetyCancelTimers.get(key);

    if (prevTimer) {
      clearTimeout(prevTimer);
    }

    const safety = setTimeout(() => {
      safetyCancelTimers.delete(key);

      if ((key && activeStreams.has(key)) || (!key && activeStreams.size > 0)) {
        void loadChannelData();
      }
    }, 2500);

    safetyCancelTimers.set(key, safety);
  };

  const cancelStreamRun = async (topicID: string) => {
    const key = streamKeyOf(topicID);
    markStopping(key, true);

    try {
      const res = await callApi(
        'POST',
        `/v1/assistant/channels/${encodeURIComponent(activeChannel)}/cancel`,
        { topic_id: key, clear_queued: false },
        { signal }
      );

      if (getBooleanProp(res, 'cancelled_run') || getNumberProp(res, 'cancelled_queued', 0) > 0) {
        scheduleSafetyCancelReload(key);

        return;
      }

      if (key) {
        clearStreamEntry(key);
      } else {
        clearAllStreams();
      }

      onToast?.('Run already finished', 'info');
      void loadChannelData();
    } catch (err) {
      markStopping(key, false);
      onToast?.(readErrorMessage(err), 'error');
    }
  };

  const handleReadyEvent = (d: SSEEventPayload) => {
    const wasDisconnected =
      lastStreamStatus === 'reconnecting' ||
      lastStreamStatus === 'disconnected' ||
      lastStreamStatus === 'offline';

    lastStreamStatus = 'live';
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

  const handleSSE = (evOrDetail: CustomEvent<SSEEventDetail> | SSEEventDetail) => {
    const detail = extractSSEDetail(evOrDetail);
    const type = detail.type || '';
    const d: SSEEventPayload = detail.payload || {};

    switch (type) {
      case 'status':
        lastStreamStatus = d.status || 'live';
        setStatus(lastStreamStatus);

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
      case 'message_created':
      case 'message_updated':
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

  const onFleetSSEEvent = (ev: Event) => {
    handleSSE(ev);
  };

  const onFleetOnline = () => {
    void loadChannelData();
    void refreshChannelsNow();
    void refreshAllTopics?.();
  };

  if (listenWindow && typeof window !== 'undefined') {
    window.addEventListener('fleet-sse', onFleetSSEEvent);
    window.addEventListener('fleet-online', onFleetOnline);
  }

  return {
    handleSSE,
    syncServerActiveRuns,
    getStreams,
    getVisibleStreams,
    getQueuedCount: () => queuedCount,
    setQueuedCount: (n: number) => {
      queuedCount = n || 0;
      emitStreams();
    },
    getStatus: () => currentStatusInfo,
    setStatus,
    toggleWorkOpen: (topicID: string, open: boolean) => {
      const entry = activeStreams.get(streamKeyOf(topicID));

      if (entry) {
        entry.userToggledWork = open;
        emitStreams();
      }
    },
    toggleToolOpen: (topicID: string, stepKey: string, open: boolean) => {
      const entry = activeStreams.get(streamKeyOf(topicID));

      if (entry) {
        if (open) {
          entry.openToolIDs.add(stepKey);
        } else {
          entry.openToolIDs.delete(stepKey);
        }

        emitStreams();
      }
    },
    clearAllStreams,
    clearStreamEntry,
    cancelStreamRun,
    refreshChannelsNow,
    destroy: () => {
      if (channelAttentionTimer) {
        clearTimeout(channelAttentionTimer);
        channelAttentionTimer = null;
      }

      if (allTopicsTimer) {
        clearTimeout(allTopicsTimer);
        allTopicsTimer = null;
      }

      clearAllStreams();

      if (listenWindow && typeof window !== 'undefined') {
        window.removeEventListener('fleet-sse', onFleetSSEEvent);
        window.removeEventListener('fleet-online', onFleetOnline);
      }
    },
  } satisfies ChatStreamController;
}
