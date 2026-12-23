import { api } from './api';
import type {
  BriefingDigestLink,
  BriefingTraceResponse,
  DigestPacket,
  DigestPacketsPageResponse,
  DigestTraceResponse,
  EventDecision,
  LiveBriefingItem,
  RuleTestResponse,
  TriageRule,
  TriageRuleSuggestion,
  TriageStatus,
  TriageSystemPromptPreview,
} from './triageTypes';

export interface TriageRuleDraft {
  id?: string;
  position?: number;
  name: string;
  enabled: boolean;
  match_expr: string;
  action: TriageRule['action'];
  action_params?: TriageRule['action_params'];
  reason?: string;
  expires_at?: string;
}

export function suggestMatchExprFromSubject(opts: {
  category?: string;
  subject?: string;
  traceKey?: string;
  type?: string;
  source?: string;
}) {
  if (opts.type && opts.source) {
    return `type == ${JSON.stringify(opts.type)} && source == ${JSON.stringify(opts.source)}`;
  }

  if (opts.traceKey) {
    return `trace_key == ${JSON.stringify(opts.traceKey)}`;
  }

  if (opts.subject) {
    return `subject == ${JSON.stringify(opts.subject)}`;
  }

  if (opts.category) {
    return `category == ${JSON.stringify(opts.category)}`;
  }

  return 'category == "other"';
}

export function fetchTriageRules() {
  return api<{ rules: TriageRule[] }>('GET', '/v1/assistant/triage/rules');
}

export function upsertTriageRule(rule: TriageRuleDraft) {
  if (rule.id) {
    return api<{ ok?: boolean; rule: TriageRule }>(
      'PUT',
      `/v1/assistant/triage/rules/${encodeURIComponent(rule.id)}`,
      rule
    );
  }

  return api<{ ok?: boolean; rule: TriageRule }>('POST', '/v1/assistant/triage/rules', rule);
}

export function reorderTriageRules(ids: string[]) {
  return api<{ ok?: boolean; rules: TriageRule[] }>('PUT', '/v1/assistant/triage/rules/reorder', {
    ids,
  });
}

export function deleteTriageRule(id: string) {
  return api<{ ok?: boolean }>('DELETE', `/v1/assistant/triage/rules/${encodeURIComponent(id)}`);
}

export function simulateTriageRule(matchExpr: string, limit = 50) {
  return api<RuleTestResponse>('POST', '/v1/assistant/triage/rules/simulate', {
    match_expr: matchExpr,
    limit,
  });
}

export function fetchTriageSuggestions(status = 'pending', limit = 40) {
  const q = new URLSearchParams({ limit: String(limit) });

  if (status) {
    q.set('status', status);
  }

  return api<{ suggestions: TriageRuleSuggestion[] }>(
    'GET',
    `/v1/assistant/triage/suggestions?${q.toString()}`
  );
}

export function acceptTriageSuggestion(id: string) {
  return api<{ ok?: boolean; rule: TriageRule; suggestion: TriageRuleSuggestion }>(
    'POST',
    `/v1/assistant/triage/suggestions/${encodeURIComponent(id)}/accept`,
    {}
  );
}

export function dismissTriageSuggestion(id: string) {
  return api<{ ok?: boolean; suggestion: TriageRuleSuggestion }>(
    'POST',
    `/v1/assistant/triage/suggestions/${encodeURIComponent(id)}/dismiss`,
    {}
  );
}

export function fetchTriageStatus() {
  return api<TriageStatus>('GET', '/v1/assistant/triage/status');
}

export function runTriageNow(mode: 'sweep' | 'briefing' = 'sweep') {
  return api<{ ok?: boolean; status: TriageStatus }>('POST', '/v1/assistant/triage/run', { mode });
}

export function fetchDigestPackets(
  opts: {
    packet_state?: string;
    outcome?: string;
    category?: string;
    before?: string;
    limit?: number;
  } = {}
) {
  const q = new URLSearchParams({ limit: String(opts.limit ?? 40) });

  if (opts.packet_state && opts.packet_state !== 'all') {
    q.set('packet_state', opts.packet_state);
  }

  if (opts.outcome && opts.outcome !== 'all') {
    q.set('outcome', opts.outcome);
  }

  if (opts.category && opts.category !== 'all') {
    q.set('category', opts.category);
  }

  if (opts.before) {
    q.set('before', opts.before);
  }

  return api<DigestPacketsPageResponse>('GET', `/v1/assistant/triage/digests?${q.toString()}`);
}

export function fetchDigestPacketDetail(id: string) {
  return api<{ digest: DigestPacket }>(
    'GET',
    `/v1/assistant/triage/digests/${encodeURIComponent(id)}`
  );
}

export function forceTriageDigest(id: string) {
  return api<{ ok?: boolean; digest: DigestPacket }>(
    'POST',
    `/v1/assistant/triage/digests/${encodeURIComponent(id)}/triage`,
    {}
  );
}

export function fetchTriagePromptPreview() {
  return api<TriageSystemPromptPreview>('GET', '/v1/assistant/triage/prompt-preview');
}

export function fetchTriageDecisions(
  opts: { stage?: string; outcome?: string; search?: string; limit?: number } = {}
) {
  const q = new URLSearchParams({ limit: String(opts.limit ?? 80) });

  if (opts.stage && opts.stage !== 'all') {
    q.set('stage', opts.stage);
  }

  if (opts.outcome && opts.outcome !== 'all') {
    q.set('outcome', opts.outcome);
  }

  if (opts.search?.trim()) {
    q.set('search', opts.search.trim());
  }

  return api<{ decisions: EventDecision[] }>(
    'GET',
    `/v1/assistant/triage/decisions?${q.toString()}`
  );
}

export function fetchBriefingDigests(briefingId: string) {
  return api<{ digests: BriefingDigestLink[] }>(
    'GET',
    `/v1/assistant/briefing/${encodeURIComponent(briefingId)}/digests`
  );
}

export function fetchBriefingTrace(briefingId: string) {
  return api<BriefingTraceResponse>(
    'GET',
    `/v1/assistant/briefing/${encodeURIComponent(briefingId)}/trace`
  );
}

export function fetchDigestTrace(digestId: string) {
  return api<DigestTraceResponse>(
    'GET',
    `/v1/assistant/triage/digests/${encodeURIComponent(digestId)}/trace`
  );
}

export function promoteDigestToBriefing(digestId: string) {
  return api<{ ok?: boolean; briefing: LiveBriefingItem }>(
    'POST',
    `/v1/assistant/triage/digests/${encodeURIComponent(digestId)}/promote`,
    {}
  );
}

export function recheckBriefingNow(briefingId: string) {
  return api<{ ok?: boolean; job_id?: number }>(
    'POST',
    `/v1/assistant/briefing/${encodeURIComponent(briefingId)}/recheck`,
    {}
  );
}
