import type { JsonObject } from './decode';

export type AttentionKind =
  | 'needs_you'
  | 'upcoming'
  | 'in_progress'
  | 'waiting_other'
  | 'fyi'
  | 'low';

export type BriefingDimension = 'workstream' | 'attention' | 'source' | 'time';

export type BriefingBlockKind =
  | 'status_strip'
  | 'schedule'
  | 'entity_list'
  | 'metrics'
  | 'conversation'
  | 'vault_notes'
  | 'checklist'
  | 'key_values'
  | 'callout';

export interface BriefingBlock {
  kind: string;
  title?: string;
  tone?: string;
  data: JsonObject;
}

export interface WorkstreamMatchRules {
  repos?: string[];
  categories?: string[];
  senders?: string[];
  channels?: string[];
  keywords?: string[];
}

export interface BriefingWorkstream {
  key: string;
  label: string;
  description?: string;
  match_rules: WorkstreamMatchRules;
  priority_bias: string;
  pinned?: boolean;
  position: number;
  origin: string;
  status: string;
  created_at?: string;
  updated_at?: string;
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
  digest_id?: string;
  id?: string;
  type?: string;
  event_type?: string;
  severity?: string;
  source?: string;
  subject?: string;
  title?: string;
  created_at?: string;
}

export interface RuleTestResponse {
  ok?: boolean;
  total_checked: number;
  matched_count: number;
  samples: RuleTestSample[];
}
