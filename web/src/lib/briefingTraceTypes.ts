import type { JsonObject } from './decode';
import type { EventDecision, WorkerRunStepView } from './eventWorkerTypes';
import type {
  BriefingDigestLink,
  BriefingLinkEvent,
  DigestPacket,
  LiveBriefingItem,
} from './triageTypes';

export interface BriefingLinkedTopic {
  topic_id: string;
  channel_id: string;
  slug: string;
  title: string;
  status: string;
  needs_user?: boolean;
}

export interface AttachedSessionSummary {
  session_id: string;
  owner_kind: string;
  owner_id: string;
  source?: string;
  topic_id?: string;
  topic_slug?: string;
  explicit_watch?: boolean;
  attached_by?: string;
  updated_at?: string;
}

export interface TopicLinkedBriefing {
  briefing_id: string;
  headline: string;
  state: string;
  urgency: string;
  live_status?: string;
  channel_id?: string;
  created_at?: string;
}

export interface SessionOwnerSummary {
  session_id: string;
  owner_kind: string;
  owner_id: string;
  channel_id?: string;
  topic_slug?: string;
  topic_title?: string;
  briefing_headline?: string;
  explicit_watch?: boolean;
  attached_by?: string;
  updated_at?: string;
}

export interface BriefingActionTaken {
  action_id?: string;
  tool_id?: string;
  label: string;
  summary?: string;
  status: string;
  run_id?: string;
  executed_at?: string;
}

export interface BriefingSuggestedAction {
  id: string;
  kind: 'action' | 'investigate' | 'recheck';
  label: string;
  description?: string;
  action_id?: string;
  args?: JsonObject;
  prompt?: string;
  reason?: string;
  requires_confirm?: boolean;
  confidence?: number;
  source?: string;
}

export interface ActiveWorkerBrief {
  kind: string;
  target_id: string;
  target_type: string;
  title: string;
  status: string;
  step?: string;
  run_id?: string;
  updated_at?: string;
}

export interface DeferredDigestSummary {
  id: string;
  category: string;
  title: string;
  wait_for?: string;
  defer_until?: string;
  defer_count: number;
  reason?: string;
  updated_at: string;
}

export interface AutoHandledSummary {
  id: string;
  target_type: string;
  category: string;
  title: string;
  outcome: string;
  actor?: string;
  reason?: string;
  briefing_id?: string;
  updated_at: string;
}

export interface WorkerRunDetail {
  inbox: { id: number; source: string; status: string; created_at: string };
  run?: { id: string; status: string; model?: string; round: number; result_summary?: string };
  steps: WorkerRunStepView[];
}

export interface BriefingTraceResponse {
  briefing: LiveBriefingItem;
  decisions: EventDecision[];
  correlation_events?: BriefingLinkEvent[];
  worker_runs?: WorkerRunDetail[];
  digests: BriefingDigestLink[];
}

export interface DigestTraceResponse {
  digest: DigestPacket;
  decisions: EventDecision[];
  worker_runs?: WorkerRunDetail[];
  briefing?: LiveBriefingItem | null;
}
