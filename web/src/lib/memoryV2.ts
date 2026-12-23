import { type ApiError, api } from './api';
import { isNumber } from './decode';
import type { MemoryEntry } from './memory';

export const MEMORY_KINDS = [
  'preference',
  'constraint',
  'decision',
  'procedure',
  'project',
  'commitment',
  'person',
  'resource',
] as const;

export const MEMORY_EDGE_RELS = [
  'supersedes',
  'overrides',
  'derived_from',
  'requires',
  'supports',
  'contradicts',
  'references',
  'part_of',
] as const;

export const MEMORY_SCOPE_SUGGESTIONS = [
  'global',
  'assistant',
  'wiki:agent',
  'channel:general',
  'project:fleet',
  'repo:fleet',
] as const;

export interface MemoryPolicy {
  enabled: boolean;
  agent_read_enabled: boolean;
}

export interface OverviewMemorySummary {
  total?: number;
  active?: number;
  dormant?: number;
  archived?: number;
  superseded?: number;
  suppressed?: number;
  pinned_count?: number;
  edge_count?: number;
  observation_count?: number;
  unreflected_observations?: number;
  unreflected_tokens?: number;
  contradiction_count?: number;
  total_revisions?: number;
}

export interface OverviewReflectorSummary {
  enabled?: boolean;
  configured?: boolean;
  pending_jobs?: number;
  last_error?: string;
  failed_jobs?: number;
  unreflected_observations?: number;
  unreflected_tokens?: number;
}

export interface MemoryEvidence {
  id: number;
  memory_id?: number;
  scope?: string;
  key?: string;
  revision: number;
  observation_id?: number;
  source_kind: string;
  channel_id?: string;
  topic_id?: string;
  session_id?: string;
  after_seq?: number;
  through_seq?: number;
  excerpt: string;
  created_at?: string;
}

export interface RecallHit {
  message_id: number;
  channel_id: string;
  topic_id: string;
  topic_title?: string;
  topic_status?: string;
  role: string;
  snippet: string;
  created_at: string;
}

export interface TopicCompaction {
  id: string;
  channel_id: string;
  topic_id: string;
  context_epoch: number;
  origin: string;
  status: string;
  from_msg_id: number;
  through_msg_id: number;
  summary_markdown: string;
  source_tokens: number;
  summary_tokens: number;
  created_at: string;
  adopted_at?: string;
}

interface BulkActionResponse {
  succeeded: number;
  failed: number;
  errors?: string[];
}

interface ConflictDetails {
  currentRevision: number | null;
  message: string;
}

export function extractRevisionConflict(err: ApiError) {
  if (err.status !== 409) {
    return null;
  }

  const rawRev = err.data?.current_revision;
  const currentRevision = isNumber(rawRev) ? rawRev : null;

  return {
    currentRevision,
    message: err.message || 'Memory was modified by another device or worker.',
  } satisfies ConflictDetails;
}

export function fetchMemoryPolicy(signal?: AbortSignal) {
  return api<MemoryPolicy>('GET', '/v1/memory/policy', undefined, { signal });
}

export function updateMemoryPolicy(policy: MemoryPolicy) {
  return api<MemoryPolicy>('PUT', '/v1/memory/policy', policy);
}

export function suppressMemory(
  scope: string,
  key: string,
  expectedRevision?: number,
  reason = 'web_suppress'
) {
  return api<{ memory: MemoryEntry }>('POST', '/v1/memory/suppress', {
    scope,
    key,
    expected_revision: expectedRevision,
    reason,
  });
}

export function unsuppressMemory(
  scope: string,
  key: string,
  expectedRevision?: number,
  reason = 'web_unsuppress'
) {
  return api<{ memory: MemoryEntry }>('POST', '/v1/memory/unsuppress', {
    scope,
    key,
    expected_revision: expectedRevision,
    reason,
  });
}

export function bulkMemoryAction(
  items: Array<{ scope: string; key: string }>,
  action: 'pin' | 'unpin' | 'suppress' | 'archive' | 'move_scope',
  targetScope = '',
  reason = 'web_bulk'
) {
  return api<BulkActionResponse>('POST', '/v1/memory/bulk', {
    items,
    action,
    target_scope: targetScope,
    reason,
  });
}

export async function fetchMemoryEvidence(
  scope: string,
  key: string,
  limit = 20,
  signal?: AbortSignal
) {
  const q = new URLSearchParams({ scope, key, limit: String(limit) });

  const data = await api<{ evidence?: MemoryEvidence[] }>(
    'GET',
    `/v1/memory/evidence?${q.toString()}`,
    undefined,
    { signal }
  );

  return data.evidence || [];
}

export async function fetchTopicCompactions(topicId = '', signal?: AbortSignal) {
  const qs = topicId ? `?topic_id=${encodeURIComponent(topicId)}` : '';

  const data = await api<{ compactions?: TopicCompaction[] }>(
    'GET',
    `/v1/assistant/compactions${qs}`,
    undefined,
    { signal }
  );

  return data.compactions || [];
}

export function compactTopicNow(topicId: string) {
  return api<{ compaction: TopicCompaction }>(
    'POST',
    `/v1/assistant/topics/${encodeURIComponent(topicId)}/compact`,
    {}
  );
}

export function searchTranscriptRecall(
  query: string,
  channelId = '',
  limit = 15,
  signal?: AbortSignal
) {
  const q = new URLSearchParams({ q: query, limit: String(limit) });

  if (channelId.trim()) {
    q.set('channel', channelId.trim());
  }

  return api<{ hits?: RecallHit[] }>('GET', `/v1/assistant/recall?${q.toString()}`, undefined, {
    signal,
  });
}
