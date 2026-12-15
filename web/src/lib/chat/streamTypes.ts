import type { JsonObject, JsonValue } from '../decode';
import type { ChatWidget } from '../types';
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
  run_id?: string;
  event_id?: number;
  channel_id?: string;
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
  approval_id?: string;
  active_tools?: ActiveToolCall[];
  steps?: StreamStep[];
  stopping?: boolean;
  has_text?: boolean;
  topic_title?: string;
  text?: string;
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
  channel_id?: string;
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
  lastSeq: number;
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
  lastSeq: number;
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
  seq?: number;
  run_id?: string;
  reconnected?: boolean;
  status?: string;
  channel_id?: string;
  topic_id?: string;
  data?: JsonObject;
}

export interface MessagePatchPayload {
  id: number;
  topic_id?: string;
  content?: string;
  widgets?: ChatWidget[];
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
  onBriefingSSE?: (type: string, payload: SSEEventPayload) => void;
  onDismissPendingApproval?: (approvalID: string) => boolean;
  onApprovalCreated?: (approval: JsonObject) => void;
  onMessageCreated?: (msg: import('../types').ChatMessage, seq: number) => void;
  onMessageUpdated?: (patch: MessagePatchPayload) => boolean;
  onTopicsUpdated?: (topic?: TopicRecord | null) => void;
  onGrantUpdated?: () => void;
  onChannelReset?: () => void;
}

export interface ChatStreamController {
  handleSSE: (evOrDetail: CustomEvent<SSEEventDetail> | SSEEventDetail) => void;
  syncServerActiveRuns: (
    runsList: readonly ActiveRunState[] | null | undefined,
    snapshotSeq?: number
  ) => void;
  getStreams: () => StreamEntrySnapshot[];
  getVisibleStreams: (focusedTopicID?: string) => StreamEntrySnapshot[];
  getQueuedCount: () => number;
  setQueuedCount: (n: number) => void;
  getStatus: () => StreamStatusClassification;
  setStatus: (txt: string) => StreamStatusClassification;
  toggleWorkOpen: (runKey: string, open: boolean) => void;
  toggleToolOpen: (runKey: string, stepKey: string, open: boolean) => void;
  clearAllStreams: () => void;
  clearStreamEntry: (runKey: string) => void;
  cancelStreamRun: (runKeyOrTopicID: string, topicID?: string) => Promise<void>;
  refreshChannelsNow: () => Promise<void>;
  destroy: () => void;
}
