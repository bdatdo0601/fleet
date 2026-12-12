export interface EventIngressRule {
  id?: string;
  name?: string;
  enabled: boolean;
  match_query: string;
  sink: 'noise' | 'digest' | 'immediate';
  channel_id?: string;
  priority?: 'normal' | 'urgent' | '';
}

export interface EventTriageConfig {
  enabled?: boolean;
  interval_minutes?: number;
  max_escalations_per_hour?: number;
  min_salience_early_trigger?: number;
  respect_quiet_hours?: boolean;
  model?: string;
}

export interface TriageStatus {
  enabled: boolean;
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
