import type {
  ActiveWorkerBrief,
  AttachedSessionSummary,
  AutoHandledSummary,
  BriefingActionTaken,
  BriefingLinkedTopic,
  BriefingSuggestedAction,
  DeferredDigestSummary,
} from './briefingTraceTypes';
import type { JsonObject } from './decode';
import type { ExternalLink } from './externalLinks';
import type { BriefingBlock, BriefingWorkstream } from './triageBriefingTypes';
import type { SourceSignalStats, StreamProfile } from './triageIntelligenceApi';

export interface SettleTierConfig {
  id: string;
  label: string;
  match_expr: string;
  debounce_seconds: number;
  max_wait_seconds: number;
  max_events_per_packet: number;
}

export interface EventTriageConfig {
  enabled?: boolean;
  ingest_audit_events?: boolean;
  settle_tiers?: SettleTierConfig[];
  max_pending_packets?: number;
  compaction_mode?: 'auto' | 'always' | 'off' | '';
  compact_min_events?: number;
  compact_max_chars?: number;
  compaction_model?: string;
  model?: string;
  research_model?: string;
  prior_context_days?: number;
  max_defers?: number;
  respect_quiet_hours?: boolean;
  triage_instructions?: string;
  suggest_rules?: boolean;
  structured_output?: boolean;
  distill_policy_enabled?: boolean;
  stream_profiles?: StreamProfile[];
  fyi_ttl_hours_by_category?: Record<string, number>;
  board_max_items?: number;
  overflow_mode?: 'collapse_fyi' | 'drop_oldest_fyi' | '';
  scheduled_flush_enabled?: boolean;
  scheduled_flush_times?: string[];
  watch_backoff_minutes?: number[];
  watch_max_checks?: number;
  digest_retention_days?: number;
  briefing_retention_days?: number;
  grouping?: BriefingGroupingConfig;
}

export interface BriefingGroupingConfig {
  enabled?: boolean;
  jev_enabled?: boolean;
  jev_auto_attach_threshold?: number;
  jev_auto_attach_margin?: number;
  jev_suggest_threshold?: number;
  untrusted_semantic_mode?: 'suggest_only' | 'high_jev' | '';
  max_tracks_per_briefing?: number;
  grouping_instructions?: string;
}

export interface BriefingTrack {
  id: string;
  briefing_id: string;
  trace_key: string;
  kind: string;
  kind_label?: string;
  label: string;
  status: string;
  status_line?: string;
  session_id?: string;
  repo?: string;
  branch?: string;
  trusted?: boolean;
  link_source: string;
  link_confidence?: number;
  external_links?: ExternalLink[];
  digest_count?: number;
  entity_keys?: string[];
  created_at: string;
  updated_at: string;
}

export interface BriefingLinkSuggestion {
  id: string;
  source_briefing_id: string;
  target_briefing_id: string;
  source_track_id?: string;
  confidence: number;
  reason?: string;
  status: string;
  target_headline?: string;
  target_group_label?: string;
  created_at: string;
  updated_at: string;
}

export interface BriefingLinkEvent {
  id: number;
  event_kind: string;
  briefing_id: string;
  target_briefing_id?: string;
  track_id?: string;
  digest_id?: string;
  track_kind?: string;
  peer_track_kinds?: string[];
  link_source?: string;
  jev_prob?: number;
  jev_margin?: number;
  matched_keys?: string[];
  repo?: string;
  channel_id?: string;
  reason?: string;
  created_at: string;
}

export interface CorrelationRule {
  id: string;
  position: number;
  name: string;
  enabled: boolean;
  origin: string;
  match_expr: string;
  action: string;
  key_prefix?: string;
  extract_regex?: string;
  target_kind?: string;
  reason?: string;
  hit_count: number;
  last_hit_at?: string;
  created_at: string;
  updated_at: string;
}

export interface CorrelationRuleSample {
  digest_id: string;
  category: string;
  title: string;
  extracted_keys?: string[];
  target_kind?: string;
  created_at: string;
}

export interface CorrelationRuleTestResponse {
  ok?: boolean;
  total_checked: number;
  matched_count: number;
  samples: CorrelationRuleSample[];
}

export interface GroupingBucketStats {
  bucket: string;
  total: number;
  splits: number;
  accepted: number;
  rejected: number;
}

export interface GroupingCalibrationSummary {
  total_events: number;
  auto_attached: number;
  suggested: number;
  user_merged: number;
  user_split: number;
  user_accepted: number;
  user_rejected: number;
  by_source?: Record<string, number>;
  jev_buckets: GroupingBucketStats[];
  recommendations: string[];
  recent_lessons: string[];
  recent_events: BriefingLinkEvent[];
  active_rules_count: number;
  exclusions_count: number;
}

export interface PacketOpenLoop {
  ask: string;
  owner: string;
  by?: string;
}

export interface PacketSummary {
  headline: string;
  facts?: string[];
  open_loops?: PacketOpenLoop[];
  actors?: string[];
  signal_hint?: string;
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
  evidence?: JsonObject[];
  items?: Array<{ title?: string; url?: string; source?: string; summary?: string }>;
  triage_hints?: {
    category?: string;
    archetype?: string;
    bucket_key?: string;
    bucket_label?: string;
    rolling_key?: string;
    track_kind?: string;
    track_label?: string;
    content_trust?: string;
  };
  payload_excerpt?: string;
  created_at?: string;
}

export interface DigestPacket {
  id: string;
  trace_key?: string;
  category: string;
  archetype?: string;
  rolling_key?: string;
  source_signal?: SourceSignalStats;
  subject?: string;
  suggested_channel?: string;
  title: string;
  summary?: string;
  severity: string;
  session_id?: string;
  repo?: string;
  event_count: number;
  latest_event_id?: number;
  trusted: boolean;
  untrusted_events?: {
    event_id?: number;
    source?: string;
    type?: string;
    actor?: string;
    trust_source?: string;
  }[];
  external_links?: ExternalLink[];
  settle_tier: string;
  first_event_at?: string;
  settle_until?: string;
  packet_state: string;
  sealed_at?: string;
  packet_summary?: PacketSummary | null;
  triage_outcome?: string;
  triage_rule_id?: string;
  triage_actor?: string;
  triage_reason?: string;
  defer_until?: string;
  defer_count?: number;
  defer_wait_for?: string;
  defer_on_timeout?: string;
  triaged_at?: string;
  created_at: string;
  updated_at: string;
  raw_events?: DigestRawEvent[];
  worker_status?: string;
  worker_run_id?: string;
  worker_step?: string;
  briefing_id?: string;
}

export interface DigestPacketsPageResponse {
  items: DigestPacket[];
  next_cursor?: string;
  has_more?: boolean;
  collecting_count?: number;
  triaging_count?: number;
  enriching_count?: number;
  deferred_count?: number;
  triaged_count?: number;
  digest_only_count?: number;
  noise_count?: number;
}

export interface TriageRuleActionParams {
  channel?: string;
  priority?: number;
  notify_mode?: string;
  urgency?: string;
  headline?: string;
  resolution_reason?: string;
  defer_minutes?: number;
  min_urgency?: string;
  note?: string;
}

export interface TriageRule {
  id: string;
  position: number;
  name: string;
  enabled: boolean;
  origin: string;
  match_expr: string;
  action: string;
  action_params?: TriageRuleActionParams;
  reason?: string;
  expires_at?: string;
  hit_count?: number;
  last_hit_at?: string;
  created_at?: string;
  updated_at?: string;
}

export interface TriageRuleSuggestion {
  id: string;
  name: string;
  match_expr: string;
  action: string;
  action_params?: TriageRuleActionParams;
  reason?: string;
  sample_digest_id?: string;
  status: string;
  created_at: string;
  reviewed_at?: string;
}

export interface TriageSystemPromptPreview {
  system_prompt: string;
  triage_instructions: string;
  model: string;
  compaction_model: string;
  research_model: string;
  suggest_rules: boolean;
}

export interface BriefingDigestLink {
  briefing_id: string;
  digest_id: string;
  role: string;
  track_id?: string;
  category?: string;
  trusted?: boolean;
  linked_at: string;
  title?: string;
  summary?: string;
  triage_outcome?: string;
  packet_summary?: PacketSummary | null;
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
  rule_id?: string;
  briefing?: LiveBriefingItem;
}

export type {
  AttentionKind,
  BriefingBlock,
  BriefingBlockKind,
  BriefingDimension,
  BriefingWorkstream,
  WorkstreamMatchRules,
} from './triageBriefingTypes';

export interface LiveBriefingItem {
  id?: string;
  digest_id: string;
  category: string;
  archetype?: string;
  card_kind?: string;
  attention_kind?: string;
  workstream_key?: string;
  workstream_label?: string;
  goal_title?: string;
  due_at?: string;
  card_blocks?: BriefingBlock[];
  ui_surface?: JsonObject | null;
  ui_surface_rev?: string;
  pinned_fields?: string[];
  acknowledged_at?: string;
  rolling_key?: string;
  severity: string;
  subject?: string;
  trace_key?: string;
  status?: string;
  state?: string;
  topic_id?: string;
  topic_slug?: string;
  linked_topics?: BriefingLinkedTopic[];
  attached_sessions?: AttachedSessionSummary[];
  title: string;
  headline?: string;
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
  facts?: string[];
  open_loops?: PacketOpenLoop[];
  digest_count?: number;
  tracks?: BriefingTrack[];
  suggested_links?: BriefingLinkSuggestion[];
  entity_keys?: string[];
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
  expiry_reason?: string;
  trusted?: boolean;
  worker_status?: string;
  worker_step?: string;
  worker_run_id?: string;
  worker_updated_at?: string;
  actions_taken?: BriefingActionTaken[];
  suggested_actions?: BriefingSuggestedAction[];
}

export interface LiveBriefingCounts {
  total: number;
  action: number;
  needs_you?: number;
  active?: number;
  upcoming?: number;
  fyi: number;
  low?: number;
  deferred: number;
}

export interface LiveBriefingClearedItem {
  id?: string;
  digest_id?: string;
  category: string;
  channel_id: string;
  state?: string;
  title?: string;
  headline?: string;
  brief_line?: string;
  resolution_reason?: string;
  resolved_by?: string;
  resolved_at: string;
}

export interface LiveBriefingBoard {
  morning?: string[];
  items: LiveBriefingItem[];
  workstreams?: BriefingWorkstream[];
  recently_cleared?: LiveBriefingClearedItem[];
  active_workers?: ActiveWorkerBrief[];
  deferred_digests?: DeferredDigestSummary[];
  auto_handled?: AutoHandledSummary[];
  counts: LiveBriefingCounts;
  max_items: number;
  fyi_ttl_hours?: number;
  action_ttl_hours?: number;
  recheck_policy?: string;
  last_sweep_at?: string;
}

export * from './briefingTraceTypes';

export * from './eventWorkerTypes';

export type { MuteRule, RuleTestResponse, RuleTestSample } from './triageBriefingTypes';
