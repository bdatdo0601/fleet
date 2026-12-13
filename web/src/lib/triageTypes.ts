import type { JsonObject } from './decode';

export interface EventIngressRule {
  id?: string;
  name?: string;
  enabled: boolean;
  match_query: string;
  sink: 'noise' | 'digest' | 'immediate';
  channel_id?: string;
  priority?: 'normal' | 'urgent' | 'immediate' | 'fast' | 'bursty' | 'low' | '';
}

export interface EventTriageConfig {
  enabled?: boolean;
  mode?: 'debounce' | 'interval';
  interval_minutes?: number;
  max_escalations_per_hour?: number;
  min_salience_early_trigger?: number;
  fast_debounce_seconds?: number;
  fast_max_wait_seconds?: number;
  bursty_debounce_seconds?: number;
  bursty_max_wait_seconds?: number;
  briefing_merge_minutes?: number;
  respect_quiet_hours?: boolean;
  model?: string;
}

export interface TriageStatus {
  enabled: boolean;
  mode?: 'debounce' | 'interval';
  interval_minutes: number;
  last_run_at?: string;
  last_mode?: string;
  reviewed_count?: number;
  direct_notified_count?: number;
  investigated_count?: number;
  handled_count?: number;
  held_count?: number;
  noise_count?: number;
  deferred_count?: number;
  pending_unread_count?: number;
  settling_count?: number;
  next_due_at?: string;
  unread_salience?: number;
  last_error?: string;
}

export interface DigestActionResponse {
  ok: boolean;
  action: string;
  digest_id: string;
  channel_id?: string;
  topic_id?: string;
  topic_slug?: string;
  hold_until?: string;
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

export interface FleetEvent {
  id: number;
  type: string;
  severity: string;
  source: string;
  actor?: string;
  subject?: string;
  channel_hint?: string;
  dedupe_key?: string;
  title?: string;
  summary?: string;
  payload?: JsonObject;
  created_at: string;
}

export interface EventsListResponse {
  events: FleetEvent[];
  has_more?: boolean;
  next_before_id?: number;
}
