import type { JsonObject, JsonValue } from '../decode';
import type { ChatMessage, ChatWidget } from '../types';
import type { TopicRecord } from './topics';

export type { ChatMessage };

export interface ActiveToolCall {
  call_id?: string;
  name?: string;
  summary?: string;
  args_preview?: string;
  started_at?: string;
  inner?: boolean;
}

export interface StreamStep extends Omit<ActiveToolCall, 'started_at'> {
  output_preview?: string;
  status?: string;
  duration_ms?: number;
  error?: string;
  round?: number;
}

export interface ActiveRunState {
  run_id?: string;
  event_id?: number;
  channel_id?: string;
  topic_id?: string;
  model?: string;
  source?: string;
  trigger_source?: string;
  lane?: string;
  visibility?: string;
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

export interface StreamEntrySnapshot
  extends Pick<
    StreamEntry,
    | 'key'
    | 'lastSeq'
    | 'run'
    | 'text'
    | 'reasoning'
    | 'notes'
    | 'userToggledWork'
    | 'routingRevealed'
  > {
  openToolIDs: string[];
  pureRouting: boolean;
  visible: boolean;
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

export interface StreamRuntimeState {
  lastStreamStatus: string;
  lastSSESeq: number | null;
  queuedCount: number;
}

export interface ChatStreamControllerDeps {
  signal?: AbortSignal | null;
  activeChannel: string;
  initialStreamStatus?: string;
  api?: StreamApiFn;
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
  onSchedulesSSE?: (type: string, payload: SSEEventPayload) => void;
  onBriefingSSE?: (type: string, payload: SSEEventPayload) => void;
  onDismissPendingApproval?: (approvalID: string) => boolean;
  onApprovalCreated?: (approval: JsonObject) => void;
  onMessageCreated?: (msg: ChatMessage, seq: number) => void;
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
