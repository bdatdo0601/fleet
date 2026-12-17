import type { JsonObject } from './decode';
import type { ExternalLink } from './externalLinks';

export interface EventIngressRule {
  confirmed_stream?: string;
  mute_sender_key?: string;
  mute_pattern?: string;
  id?: string;
  name?: string;
  enabled: boolean;
  match_query: string;
  sink: 'noise' | 'digest' | 'escalate';
  expires_at?: string;
  reason?: string;
  channel_id?: string;
  priority?: 'normal' | 'urgent' | 'immediate' | 'fast' | 'bursty' | 'low' | '';
}

export interface EventTriageConfig {
  enabled?: boolean;
  max_pending_digests?: number;
  fast_debounce_seconds?: number;
  fast_max_wait_seconds?: number;
  bursty_debounce_seconds?: number;
  bursty_max_wait_seconds?: number;
  low_debounce_seconds?: number;
  low_max_wait_seconds?: number;
  briefing_merge_minutes?: number;
  respect_quiet_hours?: boolean;
  digest_model?: string;
  model?: string;
  briefing_model?: string;
  briefing_synthesis_model?: string;
}

export interface DigestBrief {
  addressed_to?: string;
  open_question?: string;
  situation?: string;
  task?: string;
  action?: string;
  result?: string;
  current_state?: string;
  state_detail?: string;
  model?: string;
  revision?: number;
  synthesized_at?: string;
}

export interface DigestRawEvent {
  digest_id?: string;
  raw_event_id: number;
  event_type: string;
  source: string;
  actor?: string;
  title?: string;
  summary?: string;
  url?: string;
  severity?: string;
  trusted: boolean;
  trust_source?: string;
  current_rule_trusted?: boolean;
  current_rule_source?: string;
  created_at?: string;
}

export interface TriageStatus {
  enabled: boolean;
  max_pending_digests?: number;
  quiet_hours_active?: boolean;
  last_run_at?: string;
  last_mode?: string;
  reviewed_count?: number;
  direct_notified_count?: number;
  investigated_count?: number;
  handled_count?: number;
  noise_count?: number;
  stale_conflicts_count?: number;
  open_count?: number;
  ready_count?: number;
  settling_count?: number;
  deferred_count?: number;
  pending_digests_count?: number;
  pending_events_count?: number;
  dead_events_count?: number;
  next_due_at?: string;
  last_error?: string;
}

export interface DigestActionResponse {
  ok: boolean;
  action: string;
  digest_id: string;
  hours?: number;
  scope?: string;
  hold_until?: string;
  on_timeout?: string;
  channel_id?: string;
  topic_id?: string;
  topic_slug?: string;
}

export interface BriefingLinkedTopic {
  topic_id: string;
  channel_id: string;
  slug: string;
  title: string;
  status: string;
}

export interface LiveBriefingItem {
  digest_id: string;
  category: string;
  severity: string;
  subject?: string;
  trace_key?: string;
  status?: string;
  topic_id?: string;
  topic_slug?: string;
  linked_topics?: BriefingLinkedTopic[];
  title: string;
  summary?: string;
  channel_id: string;
  group_key: string;
  group_label: string;
  urgency: string;
  ignore_item_target?: string;
  ignore_stream_target?: string;
  ignore_source_target?: string;
  triage_note?: string;
  brief_line?: string;
  suggested_action?: string;
  brief?: DigestBrief;
  external_links?: ExternalLink[];
  briefing_state?: string;
  priority_score?: number;
  priority_reason?: string;
  live_status?: string;
  watch_condition?: string;
  watch_max_checks?: number;
  next_check_at?: string;
  check_count?: number;
  event_count: number;
  created_at: string;
  updated_at: string;
  expires_at?: string;
  expiry_condition?: string;
}

export interface LiveBriefingCounts {
  total: number;
  action: number;
  fyi: number;
  deferred: number;
}

export interface LiveBriefingClearedItem {
  digest_id: string;
  category: string;
  channel_id: string;
  title: string;
  brief_line?: string;
  resolution_reason?: string;
  resolved_at: string;
}

export interface LiveBriefingBoard {
  morning?: string[];
  items: LiveBriefingItem[];
  recently_cleared?: LiveBriefingClearedItem[];
  counts: LiveBriefingCounts;
  max_items: number;
  fyi_ttl_hours?: number;
  action_ttl_hours?: number;
  recheck_policy?: string;
  last_sweep_at?: string;
}

export interface MuteRule {
  id: string;
  pattern?: string;
  subject?: string;
  actor?: string;
  reason?: string;
  until?: string;
  scope?: string;
  source?: string;
  kind?: string;
}

export interface RuleTestSample {
  id: string;
  type: string;
  severity?: string;
  source?: string;
  subject?: string;
  title?: string;
  created_at?: string;
}

export interface RuleTestResponse {
  ok: boolean;
  total_checked: number;
  matched_count: number;
  samples: RuleTestSample[];
}

export interface EventDecision {
  id: number;
  raw_event_id?: number;
  digest_id?: string;
  inbox_id?: number;
  topic_id?: string;
  approval_id?: string;
  stage: string;
  outcome: string;
  actor_type: string;
  actor_id?: string;
  reason?: string;
  trust_verdict?: string;
  trust_source?: string;
  channel_id?: string;
  metadata?: JsonObject;
  created_at: string;
}

export interface DeadEvent {
  id: number;
  stage: string;
  consumer: string;
  raw_event_id?: number;
  digest_id?: string;
  inbox_id?: number;
  source?: string;
  event_type?: string;
  raw_payload_json?: string;
  headers_json?: string;
  error_code: string;
  error_message: string;
  attempts: number;
  status: 'dead' | 'replayed' | 'discarded';
  note?: string;
  created_at: string;
  updated_at: string;
  replayed_at?: string;
}

export interface DeadEventsListResponse {
  dead_events: DeadEvent[];
  has_more?: boolean;
  next_before_id?: number;
}

export interface EventTrustStamp {
  verdict: 'trusted' | 'untrusted';
  source: string;
}

export interface FleetEvent {
  id: number;
  type: string;
  kind?: string;
  visibility?: string;
  severity: string;
  source: string;
  actor?: string;
  subject?: string;
  channel_hint?: string;
  dedupe_key?: string;
  title?: string;
  summary?: string;
  tags?: string[];
  trust?: EventTrustStamp;
  entity?: JsonObject;
  payload?: JsonObject;
  decision?: EventDecision;
  created_at: string;
}

export interface EventsListResponse {
  events: FleetEvent[];
  has_more?: boolean;
  next_before_id?: number;
}

export interface WorkerActiveRun {
  run_id: string;
  event_id: number;
  channel_id: string;
  topic_id?: string;
  topic_title?: string;
  source: string;
  lane?: string;
  visibility?: string;
  approval_policy?: string;
  trigger_preview?: string;
  phase: string;
  started_at?: string;
}

export interface WorkerSpec {
  lane: string;
  visibility: string;
  approval_policy?: string;
  required_tool?: string;
  target_digest_ids?: string[];
  escalate_on_block?: boolean;
  title?: string;
}

export interface WorkerRunSummary {
  run_id: string;
  status: string;
  model?: string;
  lane?: string;
  visibility?: string;
  approval_policy?: string;
  round: number;
  result_summary?: string;
  result_json?: string;
  escalated_topic_id?: string;
  usage?: JsonObject;
  updated_at?: string;
}

export interface WorkerRunStepView {
  id: number;
  round: number;
  kind: string;
  call_id?: string;
  tool_name?: string;
  status?: string;
  summary?: string;
  error?: string;
  duration_ms?: number;
  output?: string;
  created_at: string;
}

export interface WorkerRunDetailResponse {
  inbox: InboxQueueItem;
  spec: WorkerSpec;
  run?: WorkerRunSummary | null;
  steps: WorkerRunStepView[];
}

export interface InboxQueueItem {
  id: number;
  channel_id: string;
  topic_id?: string;
  source: string;
  dedupe_key?: string;
  payload_json?: string;
  model_override?: string;
  status: string;
  error?: string;
  attempts?: number;
  created_at?: string;
  updated_at?: string;
  spec?: WorkerSpec;
  run?: WorkerRunSummary;
}

export interface InboxQueueCounts {
  queued?: number;
  running?: number;
  done?: number;
  failed?: number;
  cancelled?: number;
}

export interface InboxQueueResponse {
  items: InboxQueueItem[];
  counts?: InboxQueueCounts;
  workers?: WorkerPoolSnapshot;
}

export interface WorkerPoolSnapshot {
  max_workers: number;
  max_background_workers: number;
  active_total: number;
  active_interactive: number;
  active_background: number;
  workers: WorkerActiveRun[];
}

export interface OutboxRecord {
  id: number;
  channel_id: string;
  priority: string;
  title?: string;
  body: string;
  actionable?: boolean;
  time_sensitive?: boolean;
  expires_at?: string;
  notify_action?: string;
  notify_actor?: string;
  notify_reason?: string;
  delivered: boolean;
  created_at: string;
  delivered_at?: string;
}
