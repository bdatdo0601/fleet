import { api, fetchPathsCatalog } from './api';
import type { BadgeVariant } from './types';

export type MemoryTab = 'entries' | 'graph' | 'observations' | 'activity';

export interface MemoryEntry {
  id?: number;
  scope: string;
  key: string;
  kind: string;
  status: string;
  summary: string;
  body: string;
  pinned?: boolean;
  strength?: number;
  stability_days?: number;
  activation?: number;
  access_count?: number;
  last_accessed_at?: string;
  valid_until?: string;
  source: string;
  device?: string;
  origin_path?: string;
  revision: number;
  evidence_count?: number;
  edge_count?: number;
  updated_at?: string;
  hop?: number;
}

export interface MemoryRevision {
  id?: number;
  scope: string;
  key: string;
  revision: number;
  kind?: string;
  status: string;
  pinned?: boolean;
  source: string;
  device?: string;
  created_at?: string;
  reason: string;
  summary: string;
  body: string;
}

export interface MemoryEdgeView {
  id: number;
  src_id: number;
  rel: string;
  dst_id: number;
  weight: number;
  reason?: string;
  source: string;
  created_at: string;
  direction?: 'out' | 'in';
  src_scope: string;
  src_key: string;
  src_kind: string;
  src_summary: string;
  src_origin_path?: string;
  dst_scope: string;
  dst_key: string;
  dst_kind: string;
  dst_summary: string;
  dst_origin_path?: string;
  neighbor_scope?: string;
  neighbor_key?: string;
  neighbor_kind?: string;
  neighbor_summary?: string;
  neighbor_origin_path?: string;
}

export interface MemoryContradiction {
  edge_id: number;
  reason?: string;
  created_at: string;
  challenger_id: number;
  challenger_scope: string;
  challenger_key: string;
  challenger_kind: string;
  challenger_summary: string;
  pinned_id: number;
  pinned_scope: string;
  pinned_key: string;
  pinned_kind: string;
  pinned_summary: string;
}

export interface MemorySubgraph {
  nodes: MemoryEntry[];
  edges: MemoryEdgeView[];
  contradictions: MemoryContradiction[];
}

export interface MemoryObservation {
  id: number;
  scope: string;
  source_kind: string;
  source_id: string;
  priority: string;
  observed_at: string;
  referenced_at?: string;
  body: string;
  token_est: number;
  after_seq: number;
  through_seq: number;
  reflected_at?: string;
  created_at: string;
}

export interface ScopeObservationStats {
  scope: string;
  count: number;
  token_est: number;
  oldest_at: string;
  latest_at: string;
}

export interface MemoryUsageRecord {
  id: number;
  memory_id: number;
  session_id?: string;
  topic_id?: string;
  mode: string;
  outcome: string;
  note?: string;
  created_at: string;
}

export interface MemoryContextResponse {
  pinned_count: number;
  active_count: number;
  observation_count: number;
  total_count: number;
  rendered: string;
  scopes?: string[];
  read_disabled?: boolean;
}

export interface ReflectorStatus {
  enabled?: boolean;
  configured?: boolean;
  provider?: string;
  base_url?: string;
  model?: string;
  observer_model?: string;
  api_key_hint?: string;
  zdr?: boolean;
  data_collection?: string;
  keep_alive?: string;
  num_ctx?: number;
  reflect_token_threshold?: number;
  pending_jobs?: number;
  failed_jobs?: number;
  unreflected_observations?: number;
  unreflected_tokens?: number;
  last_run_at?: string;
  last_decay_at?: string;
  last_error?: string;
  processed_count?: number;
}

export interface ReflectReport {
  scope: string;
  observations_read: number;
  nodes_created: number;
  nodes_updated: number;
  contradictions_found: number;
  wiki_candidates?: string[];
  error?: string;
}

export interface DecayConfig {
  active_threshold: number;
  dormant_threshold: number;
  reinforce_step: number;
  stability_growth: number;
  max_stability_days: number;
  fault_strength_mult: number;
  fault_stability_mult: number;
  kind_stability_days: Record<string, number>;
}

export interface DecayReport {
  evaluated: number;
  demoted_dormant: number;
  archived: number;
  reactivated: number;
  skipped_pinned: number;
  ran_at: string;
}

export interface MemoryJob {
  id: number;
  kind: string;
  scope: string;
  target_id: string;
  status: string;
  attempts: number;
  last_error?: string;
  created_at: string;
  updated_at: string;
}

interface MemoryEntryFilter {
  q: string;
  scope: string;
  kind: string;
  pinnedOnly: boolean;
  status: string;
  limit: number;
}

function buildMemoryQuery(filter: MemoryEntryFilter) {
  const q = new URLSearchParams();

  if (filter.q.trim()) {
    q.set('q', filter.q.trim());
  }

  if (filter.scope && !filter.scope.endsWith(':')) {
    q.set('scope', filter.scope);
  }

  if (filter.kind) {
    q.set('kind', filter.kind);
  }

  if (filter.pinnedOnly) {
    q.set('pinned', 'true');
  }

  if (filter.status === 'all') {
    q.set('include_dormant', 'true');
    q.set('include_archived', 'true');
    q.set('include_suppressed', 'true');
  } else if (filter.status === 'active_dormant') {
    q.set('include_dormant', 'true');
  } else if (filter.status === 'suppressed') {
    q.set('status', 'suppressed');
    q.set('include_suppressed', 'true');
  } else if (filter.status) {
    q.set('status', filter.status);
  }

  q.set('limit', String(filter.limit));

  return q.toString();
}

function mergeMemoryScopes(apiScopes: string[] = [], catalogRepos: string[] = []) {
  const set = new Set<string>();

  for (const scope of apiScopes) {
    if (scope) {
      set.add(scope);
    }
  }

  for (const repo of catalogRepos) {
    if (repo) {
      set.add(`repo:${repo}`);
    }
  }

  return Array.from(set).sort((a, b) => {
    if (a === 'global') {
      return -1;
    }

    if (b === 'global') {
      return 1;
    }

    if (a === 'assistant') {
      return -1;
    }

    if (b === 'assistant') {
      return 1;
    }

    return a.localeCompare(b);
  });
}

export async function fetchMemoryScopes(signal?: AbortSignal) {
  const [memData, catalog] = await Promise.all([
    api<{ scopes?: string[] }>('GET', '/v1/memory/scopes', undefined, { signal }),
    fetchPathsCatalog('', { signal }),
  ]);

  return mergeMemoryScopes(memData.scopes || [], catalog.repos);
}

export async function fetchMemoryEntries(filter: MemoryEntryFilter, signal?: AbortSignal) {
  const data = await api<{ memories?: MemoryEntry[] }>(
    'GET',
    `/v1/memory?${buildMemoryQuery(filter)}`,
    undefined,
    { signal }
  );

  const all = data.memories || [];

  if (filter.scope.endsWith(':')) {
    return all.filter((m) => m.scope.startsWith(filter.scope));
  }

  return all;
}

export function fetchMemoryContext(
  opts: { mode?: 'coding' | 'assistant'; repo?: string; device?: string; channel?: string },
  signal?: AbortSignal
) {
  const q = new URLSearchParams();

  if (opts.mode === 'assistant') {
    q.set('mode', 'assistant');

    if (opts.channel?.trim()) {
      q.set('channel', opts.channel.trim());
    }
  } else {
    if (opts.repo) {
      q.set('repo', opts.repo);
    }

    if (opts.device?.trim()) {
      q.set('device', opts.device.trim());
    }
  }

  const qs = q.toString();

  return api<MemoryContextResponse>('GET', `/v1/memory/context${qs ? `?${qs}` : ''}`, undefined, {
    signal,
  });
}

export async function fetchMemoryActivity(limit = 60, signal?: AbortSignal) {
  const data = await api<{ revisions?: MemoryRevision[] }>(
    'GET',
    `/v1/memory/activity?limit=${limit}`,
    undefined,
    { signal }
  );

  return data.revisions || [];
}

export function fetchMemoryGraph(
  opts: { scope?: string; kind?: string; rel?: string; includeDormant?: boolean; limit?: number },
  signal?: AbortSignal
) {
  const q = new URLSearchParams();

  if (opts.scope) {
    q.set('scope', opts.scope);
  }

  if (opts.kind) {
    q.set('kind', opts.kind);
  }

  if (opts.rel) {
    q.set('rel', opts.rel);
  }

  q.set('include_dormant', opts.includeDormant === false ? 'false' : 'true');
  q.set('limit', String(opts.limit || 120));

  return api<MemorySubgraph>('GET', `/v1/memory/graph?${q.toString()}`, undefined, { signal });
}

export function addMemoryEdge(body: {
  src_scope: string;
  src_key: string;
  rel: string;
  dst_scope: string;
  dst_key: string;
  reason?: string;
}) {
  return api<{ edge: MemoryEdgeView }>('POST', '/v1/memory/edges', body);
}

export function deleteMemoryEdge(id: number) {
  return api<{ ok: boolean }>('DELETE', `/v1/memory/edges/${id}`);
}

export function resolveMemoryContradiction(
  edgeId: number,
  resolution: 'keep_pinned' | 'accept_new'
) {
  return api<{ ok: boolean }>('POST', `/v1/memory/contradictions/${edgeId}/resolve`, {
    resolution,
  });
}

export function sendMemoryFeedback(body: {
  scope: string;
  key: string;
  outcome: 'helpful' | 'corrected';
  note?: string;
}) {
  return api<{ memory: MemoryEntry }>('POST', '/v1/memory/feedback', {
    ...body,
    mode: 'manual',
  });
}

export function setMemoryPinned(scope: string, key: string, pinned: boolean) {
  return api<{ memory: MemoryEntry }>('POST', '/v1/memory/pin', { scope, key, pinned });
}

export function fetchMemoryObservations(
  opts: { scope?: string; sourceKind?: string; unreflected?: boolean; q?: string; limit?: number },
  signal?: AbortSignal
) {
  const q = new URLSearchParams();

  if (opts.scope) {
    q.set('scope', opts.scope);
  }

  if (opts.sourceKind) {
    q.set('source_kind', opts.sourceKind);
  }

  if (opts.unreflected !== undefined) {
    q.set('unreflected', opts.unreflected ? 'true' : 'false');
  }

  if (opts.q?.trim()) {
    q.set('q', opts.q.trim());
  }

  q.set('limit', String(opts.limit || 60));

  return api<{ observations: MemoryObservation[]; unreflected: ScopeObservationStats[] }>(
    'GET',
    `/v1/memory/observations?${q.toString()}`,
    undefined,
    { signal }
  );
}

export function triggerObserveSessions(limit = 20) {
  return api<{ observed: number }>('POST', '/v1/memory/observe', { limit });
}

export function triggerReflectNow(scope = '') {
  return api<{ reports: ReflectReport[]; status: ReflectorStatus }>('POST', '/v1/memory/reflect', {
    scope,
    force: true,
  });
}

export function triggerDecaySweep() {
  return api<DecayReport>('POST', '/v1/memory/decay', {});
}

export function fetchDecayConfig(signal?: AbortSignal) {
  return api<DecayConfig>('GET', '/v1/memory/decay/config', undefined, { signal });
}

export function saveDecayConfig(cfg: DecayConfig) {
  return api<DecayConfig>('PUT', '/v1/memory/decay/config', cfg);
}

export function fetchReflectorStatus(signal?: AbortSignal) {
  return api<ReflectorStatus>('GET', '/v1/memory/reflector', undefined, { signal });
}

export function fetchMemoryJobs(status = '', limit = 30, signal?: AbortSignal) {
  const q = new URLSearchParams({ limit: String(limit) });

  if (status) {
    q.set('status', status);
  }

  return api<{ jobs: MemoryJob[] }>('GET', `/v1/memory/jobs?${q.toString()}`, undefined, {
    signal,
  });
}

export function retryFailedMemoryJobs() {
  return api<{ retried: number }>('POST', '/v1/memory/jobs/retry', {});
}

export interface BadgeInfo {
  text: string;
  variant: BadgeVariant;
}

export function reflectorStateBadge(st: ReflectorStatus) {
  if (st.enabled) {
    return { text: 'Enabled', variant: 'ok' } satisfies BadgeInfo;
  }

  if (st.configured) {
    return { text: 'Disabled', variant: 'warn' } satisfies BadgeInfo;
  }

  return { text: 'Not Configured', variant: 'neutral' } satisfies BadgeInfo;
}

export function activationLabel(it: MemoryEntry) {
  if (it.pinned) {
    return 'pinned';
  }

  if (it.kind === 'resource') {
    return 'wiki';
  }

  const pct = Math.round((it.activation ?? it.strength ?? 1) * 100);
  const days = Math.round(it.stability_days ?? 60);

  return `${pct}% · ${days}d`;
}

export function activationVariant(it: MemoryEntry) {
  if (it.pinned) {
    return 'info' satisfies BadgeVariant;
  }

  if (it.kind === 'resource') {
    return 'neutral' satisfies BadgeVariant;
  }

  const act = it.activation ?? it.strength ?? 1;

  if (act >= 0.6) {
    return 'ok' satisfies BadgeVariant;
  }

  if (act >= 0.35) {
    return 'warn' satisfies BadgeVariant;
  }

  return 'danger' satisfies BadgeVariant;
}

export interface PersistedMemoryState {
  tab: MemoryTab;
  q: string;
  scope: string;
  kind: string;
  pinnedOnly: boolean;
  status: string;
  ctxRepo: string;
  ctxDevice: string;
  reflectReports: ReflectReport[] | null;
}

export const persistedMem: PersistedMemoryState = {
  tab: 'entries',
  q: '',
  scope: '',
  kind: '',
  pinnedOnly: false,
  status: 'active_dormant',
  ctxRepo: '',
  ctxDevice: '',
  reflectReports: null,
};
