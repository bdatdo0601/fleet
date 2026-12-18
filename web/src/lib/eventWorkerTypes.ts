import type { JsonObject } from './decode';

export interface EventDecision {
  id: number;
  raw_event_id?: number;
  digest_id?: string;
  briefing_id?: string;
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

export interface WorkerRunDetailResponse {
  inbox: InboxQueueItem;
  spec: WorkerSpec;
  run?: WorkerRunSummary | null;
  steps: WorkerRunStepView[];
}

export interface InboxQueueCounts {
  queued?: number;
  running?: number;
  done?: number;
  failed?: number;
  cancelled?: number;
}

export interface WorkerPoolSnapshot {
  max_workers: number;
  max_background_workers: number;
  active_total: number;
  active_interactive: number;
  active_background: number;
  workers: WorkerActiveRun[];
}

export interface InboxQueueResponse {
  items: InboxQueueItem[];
  counts?: InboxQueueCounts;
  workers?: WorkerPoolSnapshot;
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
