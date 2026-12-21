import type { HITLScorecard } from './chat/permissions';
import type { AgentSessionRecord } from './chat/sessionsTypes';
import type { WidgetActionState } from './chat/widgetActionState';
import type { JsonObject, JsonValue } from './decode';
import type { ExternalLink } from './externalLinks';
import type { DigestRawEvent, MuteRule, PacketSummary } from './triageTypes';

export type BadgeVariant = 'neutral' | 'info' | 'ok' | 'warn' | 'danger';

export interface CallerInfo {
  name: string;
  ip: string;
  group: string;
  is_admin?: boolean;
}

export interface OverviewDevicesSummary {
  total?: number;
  online?: number;
  active?: number;
  admins?: number;
  managed?: number;
  mobiles?: number;
  expiring_soon?: number;
  outdated?: number;
  revoked?: number;
}

export interface OverviewAgentsSummary {
  total?: number;
  live?: number;
  working?: number;
  waiting?: number;
  idle?: number;
  closed?: number;
}

export interface OverviewMemorySummary {
  total?: number;
  active?: number;
  always_count?: number;
  searchable_count?: number;
  archived?: number;
  total_revisions?: number;
  pending_proposals?: number;
}

export interface OverviewAssistantSummary {
  enabled?: boolean;
  pending_approvals?: number;
  needs_user_topics?: number;
  attention_count?: number;
  unread_digest?: number;
  briefing_count?: number;
  briefing_action_count?: number;
}

export interface OverviewData {
  caller: CallerInfo;
  devices?: OverviewDevicesSummary;
  agents?: OverviewAgentsSummary;
  memory?: OverviewMemorySummary;
  assistant?: OverviewAssistantSummary;
  usage?: HarnessUsageItem[];
}

export interface UsageWindow {
  label: string;
  used_percent?: number;
  resets_at?: string;
}

export interface UsageMetrics {
  model?: string;
  session_cost_usd?: number | string;
  context_used_pct?: number | string;
  lifetime_tokens?: number | string;
  current_streak_days?: number | string;
  conversations_24h?: number | string;
  steps_24h?: number | string;
  active_conversations?: number | string;
}

export interface HarnessUsageItem {
  harness: string;
  plan?: string;
  status?: string;
  detail?: string;
  device?: string;
  source?: string;
  updated_at?: string;
  windows?: UsageWindow[];
  metrics?: UsageMetrics;
}

export interface PathCatalogEntry {
  device: string;
  path: string;
  tilde_path?: string;
  subpath?: string;
  repo?: string;
  source?: string;
  use_count?: number;
  last_seen?: string;
}

export interface PathsCatalog {
  paths: PathCatalogEntry[];
  repos: string[];
  workspaces: JsonObject;
}

export interface RepoSuggestion {
  value: string;
  repo: string;
  subpath: string;
  path: string;
  devices: string[];
  matchesTarget: boolean;
  last_seen: string;
  use_count: number;
  sampleDetail: string;
  label: string;
  detail: string;
}

export interface ReceiptAckState {
  channelWatermark: Map<string, number>;
  messageIDs: Set<number>;
  approvalIDs: Set<string>;
  outboxIDs: Set<number>;
  digestIDs: Set<string>;
}

export interface UntrustedEventRef {
  event_id?: number;
  source: string;
  type: string;
  actor?: string;
  trust_source?: string;
}

export interface ApprovalRecord {
  id: string;
  channel_id?: string;
  topic_id?: string;
  tool_name?: string;
  summary?: string;
  args_json?: string;
  risk_level?: string;
  domain?: string;
  web_only?: boolean;
  untrusted_turn?: boolean;
  untrusted_events?: UntrustedEventRef[];
  hitl_reason?: string;
  hitl_rule?: string;
  hitl_effect_class?: string;
  hitl_scorecard?: HITLScorecard;
  trigger_source?: string;
  trigger_actor?: string;
  trigger_digest_id?: string;
  trigger_event_ids?: number[];
  created_at?: string;
  mcp_server?: string;
  command?: string;
  device?: string;
  cwd?: string;
  source_tool?: string;
  status?: string;
  reason?: string;
  decision?: string;
}

export interface AgentCapabilityStatus {
  ok?: boolean;
  via?: string;
  reason?: string;
  code?: string;
  parallel_safe?: boolean;
}

export interface AgentCapabilities {
  follow_up_idle?: AgentCapabilityStatus;
  queue_while_busy?: AgentCapabilityStatus;
  steer_mid_turn?: AgentCapabilityStatus;
  live_stream?: AgentCapabilityStatus;
  remote_approve?: AgentCapabilityStatus;
  turn_reply?: AgentCapabilityStatus;
  read_artifacts?: AgentCapabilityStatus;
  remote_ui?: string;
}

export interface AgentLiveProgressStep {
  title?: string;
  status?: string;
}

export interface AgentLiveProgress {
  phase?: string;
  steps?: AgentLiveProgressStep[];
  files_touched?: string[];
  recent_text?: string;
  last_error?: string;
  updated_at?: string;
}

export interface AgentTurnDigest {
  turn_number?: number;
  stop_reason?: string;
  user_prompt?: string;
  final_assistant?: string;
  git_diff_stat?: string;
}

export interface AgentSessionEvent {
  kind: string;
  summary: string;
  created_at?: string;
}

export interface AgentSessionNote {
  author: string;
  body: string;
  created_at?: string;
}

export interface AgentArtifactEntry {
  kind: string;
  path: string;
  size_bytes: number;
}

export interface AgentPendingAction {
  action_id?: string;
  tool?: string;
  detail?: string;
  kind?: string;
  event?: string;
  options?: string;
  summary?: string;
}

export interface AgentSession
  extends Pick<AgentSessionRecord, 'full_raw_id' | 'remote_url' | 'rex_session' | 'rex_block'> {
  session_id: string;
  device?: string;
  harness?: string;
  backend?: string;
  name?: string;
  title?: string;
  cwd?: string;
  repo?: string;
  branch?: string;
  pid?: number;
  live?: boolean;
  git_diff_stat?: string;
  git_status?: string;
  git_remote_url?: string;
  external_links?: ExternalLink[];
  close_reason?: string;
  state: string;
  state_changed_at?: string;
  state_age_seconds?: number;
  waiting_seconds?: number;
  started_at?: string;
  updated_at?: string;
  summary?: string;
  last_assistant?: string;
  last_digest?: AgentTurnDigest;
  events?: AgentSessionEvent[];
  notes?: AgentSessionNote[];
  pending_action?: AgentPendingAction;
  live_progress?: AgentLiveProgress;
  effective_capabilities?: AgentCapabilities;
  capabilities?: AgentCapabilities;
  has_screen?: boolean;
  last_user_prompt?: string;
  last_stop_reason?: string;
  turn_count?: number;
}

export interface ProviderNode {
  device: string;
  online?: boolean;
  health_status?: string;
  health_issues?: { code: string; summary: string }[];
  default_backend?: string;
  live_sessions?: number;
  version?: string;
  providers?: { provider: string; backend: string; available?: boolean }[];
}

export interface ProviderCapabilityRule {
  supported?: boolean;
  requires_runtime_check?: boolean;
  mechanism?: string;
}

export interface ProviderProfile {
  provider: string;
  backend: string;
  follow_up_idle?: ProviderCapabilityRule;
  queue_while_busy?: ProviderCapabilityRule;
  steer_mid_turn?: ProviderCapabilityRule;
  turn_reply_capture?: ProviderCapabilityRule;
  archive_reconcile?: ProviderCapabilityRule;
}

export interface AgentRoutingConfig {
  default_devices?: string[];
  default_strategy?: string;
  default_policy?: string;
  devices?: { [device: string]: { workspace_dir?: string } };
}

export interface DeviceRecord {
  name: string;
  kind?: string;
  revoked_at?: string;
  ip?: string;
  group?: string;
  profile?: string;
  last_seen?: string;
  not_after?: string;
  client_version?: string;
}

export interface ChatTopic {
  id?: string;
  topic_id?: string;
  channel_id?: string;
  slug?: string;
  title?: string;
  summary?: string;
  state?: string;
  attention_state?: string;
  approval_policy?: string;
  source?: string;
  can_mute?: boolean;
  mute_target?: string;
  mute_label?: string;
  deferred_until?: string;
  active_tools?: string[];
  phase?: string;
  unread_count?: number;
  pending_approvals?: number;
  updated_at?: string;
  created_at?: string;
  status?: string;
  turn_count?: number;
}

export interface DigestItem {
  ignore_item_target?: string;
  ignore_stream_target?: string;
  ignore_source_target?: string;
  id: string;
  title?: string;
  summary?: string;
  category?: string;
  source?: string;
  subject?: string;
  repo?: string;
  session_id?: string;
  severity?: string;
  status?: string;
  read_at?: string;
  read_source?: string;
  suggested_channel?: string;
  target_channel?: string;
  escalated_channel?: string;
  escalated_topic_id?: string;
  escalated_inbox_id?: number;
  disposition_reason?: string;
  event_count?: number;
  bullets?: JsonValue[];
  trusted?: boolean;
  untrusted_events?: UntrustedEventRef[];
  packet_summary?: PacketSummary | null;
  raw_events?: DigestRawEvent[];
  external_links?: ExternalLink[];
  reviewed_event_count?: number;
  last_reviewed_at?: string;
  revision?: number;
  reviewed_revision?: number;
  triage_note?: string;
  briefing_message_id?: number;
  briefing_group_key?: string;
  briefing_group_label?: string;
  briefing_urgency?: string;
  briefing_expires_at?: string;
  briefing_expiry_condition?: string;
  briefing_line?: string;
  briefing_suggested_action?: string;
  briefing_state?: string;
  priority_score?: number;
  priority_reason?: string;
  live_status?: string;
  watch_condition?: string;
  watch_max_checks?: number;
  briefing_next_check_at?: string;
  briefing_check_count?: number;
  triage_tier?: string;
  first_unreviewed_at?: string;
  settle_until?: string;
  hold_until?: string;
  hold_count?: number;
  defer_wait_for?: string;
  defer_on_timeout?: string;
  created_at?: string;
  updated_at?: string;
}

export interface DigestPageResponse {
  items: DigestItem[];
  open_count: number;
  notified_count?: number;
  investigating_count?: number;
  handled_count: number;
  noise_count: number;
  has_more: boolean;
  next_cursor?: string;
}

export interface AttentionFeed {
  agents?: AgentSession[];
  topics?: ChatTopic[];
  approvals?: ApprovalRecord[];
  digest?: DigestItem[];
  mutes?: MuteRule[];
  counts?: {
    total?: number;
    waiting_agents?: number;
    idle_agents?: number;
    topics?: number;
    approvals?: number;
    open_digest?: number;
    notified_digest?: number;
    investigating_digest?: number;
    handled_digest?: number;
    noise_digest?: number;
    queued_inbox?: number;
    running_inbox?: number;
  };
}

export interface EventTraceReport {
  raw_events?: import('./triageTypes').FleetEvent[];
  digest?: DigestItem | null;
  decisions: import('./triageTypes').EventDecision[];
  approvals?: ApprovalRecord[];
}

export interface ChatWidget {
  kind?: string;
  title?: string;
  summary?: string;
  html?: string;
  data?: JsonValue;
  action_state?: WidgetActionState;
}

export interface ChatToolStep {
  call_id?: string;
  name?: string;
  summary?: string;
  args_preview?: string;
  output_preview?: string;
  status?: string;
  error?: string;
  duration_ms?: number;
  started_at?: string;
  round?: number;
  inner?: boolean;
}

export interface ChatMessage {
  id?: number;
  local_id?: string;
  _clientID?: string;
  role: string;
  content?: string;
  channel_id?: string;
  topic_id?: string;
  reply_to_id?: number;
  source?: string;
  model?: string;
  created_at?: string;
  updated_at?: string;
  kind?: string;
  reasoning?: string;
  notes?: string[];
  tool_calls?: number;
  inner_tool_calls?: number;
  prompt_tokens?: number;
  cached_tokens?: number;
  completion_tokens?: number;
  cost_usd?: number;
  tool_steps?: ChatToolStep[];
  widgets?: ChatWidget[];
  a2ui?: JsonObject;
  approval?: ApprovalRecord;
  sandbox_run?: JsonObject;
  oauth?: JsonObject;
  data?: JsonObject;
  _sendState?: 'pending' | 'failed' | 'sent';
  _sendError?: string;
  _serverID?: number;
  _afterMaxServerID?: number;
}

export interface NavContext {
  refresh: () => Promise<void>;
  navigate: (hash: string) => void;
  openMenu: () => void;
  signal: AbortSignal;
}

export interface ModalOptions {
  wide?: boolean;
  fullscreen?: boolean;
  onClose?: () => void;
}

export type {
  BriefingDigestLink,
  DeadEvent,
  DeadEventsListResponse,
  DigestPacket,
  DigestRawEvent,
  EventDecision,
  EventsListResponse,
  FleetEvent,
  InboxQueueCounts,
  InboxQueueItem,
  InboxQueueResponse,
  MuteRule,
  PacketOpenLoop,
  PacketSummary,
  TriageRule,
} from './triageTypes';
