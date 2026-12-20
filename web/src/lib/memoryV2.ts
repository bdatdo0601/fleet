import { type ApiError, api } from './api';
import { isNumber } from './decode';
import type { MemoryEntry } from './memory';

export const MEMORY_KINDS = [
  'preference',
  'feedback',
  'project',
  'reference',
  'commitment',
  'person',
] as const;

export const MEMORY_SCOPE_SUGGESTIONS = [
  'global',
  'assistant',
  'channel:general',
  'channel:fleet-ops',
  'project:fleet',
] as const;

export interface MemoryPolicy {
  enabled: boolean;
  agent_read_enabled: boolean;
}

export interface MemoryEvidence {
  id: number;
  scope: string;
  key: string;
  revision: number;
  source_kind: string;
  channel_id?: string;
  topic_id?: string;
  msg_id?: number;
  session_id?: string;
  excerpt: string;
  created_at?: string;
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
  open_loops?: string[];
  source_tokens: number;
  summary_tokens: number;
  model?: string;
  created_at: string;
  adopted_at?: string;
}

export interface MemoryExtractionJob {
  id: number;
  channel_id: string;
  topic_id: string;
  after_msg_id: number;
  through_msg_id: number;
  trigger_kind: string;
  intent: string;
  status: string;
  attempts: number;
  last_error?: string;
  extracted_count: number;
  created_at: string;
  updated_at: string;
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

export interface BulkActionResponse {
  succeeded: number;
  failed: number;
  errors?: string[];
}

export interface ConflictDetails {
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
  action: 'suppress' | 'archive' | 'promote_always' | 'move_scope',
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

export async function fetchMemoryEvidence(scope: string, key: string, signal?: AbortSignal) {
  const qs = new URLSearchParams({ scope, key, limit: '50' });

  const res = await api<{ evidence?: MemoryEvidence[] }>(
    'GET',
    `/v1/memory/evidence?${qs.toString()}`,
    undefined,
    { signal }
  );

  return res.evidence || [];
}

export async function fetchTopicCompactions(topicId = '', signal?: AbortSignal) {
  const qs = new URLSearchParams({ limit: '50' });

  if (topicId.trim()) {
    qs.set('topic_id', topicId.trim());
  }

  const res = await api<{ compactions?: TopicCompaction[] }>(
    'GET',
    `/v1/assistant/compactions?${qs.toString()}`,
    undefined,
    { signal }
  );

  return res.compactions || [];
}

export function compactTopicNow(topicId: string) {
  return api<{ compaction: TopicCompaction }>(
    'POST',
    `/v1/assistant/topics/${encodeURIComponent(topicId)}/compact`,
    {}
  );
}

export function discardCompactionCandidate(compactionId: string) {
  return api<{ ok: boolean }>(
    'POST',
    `/v1/assistant/compactions/${encodeURIComponent(compactionId)}/discard`,
    {}
  );
}

export async function fetchMemoryExtractions(status = '', signal?: AbortSignal) {
  const qs = new URLSearchParams({ limit: '50' });

  if (status.trim()) {
    qs.set('status', status.trim());
  }

  const res = await api<{ extractions?: MemoryExtractionJob[]; pending?: number }>(
    'GET',
    `/v1/assistant/memory/extractions?${qs.toString()}`,
    undefined,
    { signal }
  );

  return {
    extractions: res.extractions || [],
    pending: res.pending ?? 0,
  };
}

export function runMemoryExtractor(limit = 20) {
  return api<{ processed: number; pending: number }>('POST', '/v1/assistant/memory/extract', {
    limit,
  });
}

export function setExtractionStatus(id: number, status: 'queued' | 'skipped') {
  return api<{ ok: boolean }>('POST', `/v1/assistant/memory/extractions/${id}/status`, { status });
}

export async function searchTranscriptRecall(
  q: string,
  channel = '',
  includeArchived = true,
  signal?: AbortSignal
) {
  const qs = new URLSearchParams({
    q: q.trim(),
    include_archived: includeArchived ? '1' : '0',
    limit: '30',
  });

  if (channel.trim()) {
    qs.set('channel', channel.trim());
  }

  const res = await api<{ hits?: RecallHit[] }>(
    'GET',
    `/v1/assistant/recall?${qs.toString()}`,
    undefined,
    { signal }
  );

  return res.hits || [];
}
