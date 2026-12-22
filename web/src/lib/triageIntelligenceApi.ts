import { api } from './api';

export type StreamArchetype = 'work_item' | 'rolling_digest' | 'ephemeral_alert';

export interface StreamProfile {
  id: string;
  category: string;
  label: string;
  archetype: string;
  group_key: string;
  group_label: string;
  track_kind: string;
  track_badge: string;
  rolling_key_template?: string;
  fyi_ttl_hours?: number;
  match_type_prefixes?: string[];
  match_subj_prefixes?: string[];
  skip_jev_correlation?: boolean;
  source?: string;
}

export interface SourceSignalStats {
  source_key: string;
  category: string;
  surfaced: number;
  digests_total: number;
  digests_withheld?: number;
  digests_dropped: number;
  opened: number;
  investigated: number;
  done: number;
  snoozed: number;
  rule_created: number;
  ranked_lower?: number;
  ranked_higher?: number;
  user_noise?: number;
  engagement_rate: number;
  dismiss_rate: number;
  signal_label: string;
  sample_trace_key?: string;
  last_updated_at?: string;
}

export interface TriagePolicySummary {
  path: string;
  markdown: string;
  is_scaffold: boolean;
  last_distilled_at?: string;
  last_error?: string;
  model?: string;
  feedback_count: number;
  needs_distill: boolean;
}

export interface TriageIntelligenceOverview {
  stream_profiles: StreamProfile[];
  source_signals: SourceSignalStats[];
  policy: TriagePolicySummary;
  distill_enabled: boolean;
  structured_output: boolean;
  window_days: number;
}

export function fetchTriageIntelligence(windowDays = 30) {
  return api<TriageIntelligenceOverview>(
    'GET',
    `/v1/assistant/triage/intelligence?window_days=${encodeURIComponent(String(windowDays))}`
  );
}

export function triggerTriagePolicyDistill() {
  return api<{ ok: boolean; policy: TriagePolicySummary }>(
    'POST',
    '/v1/assistant/triage/policy/distill',
    {}
  );
}

export function saveTriagePolicyMarkdown(markdown: string) {
  return api<{ ok: boolean; policy: TriagePolicySummary }>(
    'PUT',
    '/v1/assistant/triage/policy/memory',
    { markdown }
  );
}
