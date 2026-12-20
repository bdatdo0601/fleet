import { api, fetchPathsCatalog } from './api';
import type { BadgeVariant } from './types';

export type MemoryTab = 'entries' | 'shortterm' | 'proposals' | 'context' | 'history' | 'curator';

export type MemoryKind =
  | 'preference'
  | 'feedback'
  | 'project'
  | 'reference'
  | 'commitment'
  | 'person';

export type MemoryTier = 'always' | 'searchable';

export type MemoryStatus = 'active' | 'archived' | 'superseded' | 'suppressed';

export interface MemoryEntry {
  scope: string;
  key: string;
  kind: string;
  tier: string;
  status: string;
  summary: string;
  body: string;
  source: string;
  device?: string;
  revision: number;
  evidence_count?: number;
  locked?: boolean;
  updated_at?: string;
}

export interface MemoryRevision {
  scope: string;
  key: string;
  revision: number;
  status: string;
  source: string;
  device?: string;
  created_at?: string;
  reason: string;
  summary: string;
  body: string;
}

export interface MemoryProposal {
  id: string | number;
  scope?: string;
  key?: string;
  target_scope?: string;
  target_key?: string;
  action?: string;
  kind?: string;
  tier?: string;
  status?: string;
  summary?: string;
  body?: string;
  model?: string;
  proposed_by?: string;
  reason?: string;
  created_at?: string;
  updated_at?: string;
}

export interface MemoryContextResponse {
  always_count: number;
  searchable_count: number;
  rendered: string;
  scopes?: string[];
}

export interface CuratorStatus {
  enabled?: boolean;
  configured?: boolean;
  pending_jobs?: number;
  failed_jobs?: number;
  pending_proposals?: number;
  processed_count?: number;
  last_run_at?: string;
  last_error?: string;
  provider?: string;
  model?: string;
  base_url?: string;
  api_key_hint?: string;
  review_global?: boolean;
  data_collection?: string;
  zdr?: boolean;
  keep_alive?: string;
  num_ctx?: number;
}

export interface CuratorReport {
  memory_scope: string;
  memory_key: string;
  action: string;
  target_scope?: string;
  target_key?: string;
  applied?: boolean;
  queued_proposal_id?: number;
  error?: string;
  reason?: string;
}

export function bucketProposals(proposals?: MemoryProposal[] | null) {
  const pending: MemoryProposal[] = [];
  const approved: MemoryProposal[] = [];
  const rejected: MemoryProposal[] = [];

  for (const p of proposals || []) {
    if (p.status === 'approved') {
      approved.push(p);
    } else if (p.status === 'rejected') {
      rejected.push(p);
    } else {
      pending.push(p);
    }
  }

  return { pending, approved, rejected };
}

export interface MemoryEntryFilter {
  q: string;
  scope: string;
  kind: string;
  tier: string;
  status: string;
  limit: number;
}

export function buildMemoryQuery(filter: MemoryEntryFilter) {
  const q = new URLSearchParams();

  if (filter.q.trim()) {
    q.set('q', filter.q.trim());
  }

  if (filter.scope) {
    q.set('scope', filter.scope);
  }

  if (filter.kind) {
    q.set('kind', filter.kind);
  }

  if (filter.tier) {
    q.set('tier', filter.tier);
  }

  if (filter.status === 'all') {
    q.set('include_archived', 'true');
    q.set('include_suppressed', 'true');
  } else if (filter.status === 'suppressed') {
    q.set('status', 'suppressed');
    q.set('include_suppressed', 'true');
  } else if (filter.status) {
    q.set('status', filter.status);
  }

  q.set('limit', String(filter.limit));

  return q.toString();
}

export function mergeMemoryScopes(apiScopes: string[] = [], catalogRepos: string[] = []) {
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

  if (set.size === 0) {
    return ['global'];
  }

  return Array.from(set).sort();
}

export function proposalTargetLabel(p: MemoryProposal) {
  const scope = p.target_scope || p.scope || '';
  const key = p.target_key || p.key || '';

  return `#${p.id} ${scope}/${key}`;
}

export function proposalStatusVariant(status?: string) {
  if (status === 'approved') {
    return 'ok' satisfies BadgeVariant;
  }

  if (status === 'rejected') {
    return 'danger' satisfies BadgeVariant;
  }

  return 'warn' satisfies BadgeVariant;
}

export interface CuratorStateBadge {
  label: string;
  variant: BadgeVariant;
}

export function curatorStateBadge(st?: CuratorStatus | null) {
  if (st?.enabled) {
    return { label: 'Enabled', variant: 'ok' } satisfies CuratorStateBadge;
  }

  if (st?.configured) {
    return { label: 'Disabled', variant: 'neutral' } satisfies CuratorStateBadge;
  }

  return { label: 'Not configured', variant: 'neutral' } satisfies CuratorStateBadge;
}

export async function fetchMemoryScopes(signal?: AbortSignal) {
  const [res, cat] = await Promise.all([
    api<{ scopes?: string[] }>('GET', '/v1/memory/scopes', undefined, { signal }),
    fetchPathsCatalog('', { signal }),
  ]);

  return mergeMemoryScopes(res.scopes || [], cat.repos);
}

export async function fetchMemoryEntries(filter: MemoryEntryFilter, signal?: AbortSignal) {
  const qs = buildMemoryQuery(filter);

  const res = await api<{ memories?: MemoryEntry[] }>('GET', `/v1/memory?${qs}`, undefined, {
    signal,
  });

  return res.memories || [];
}

export async function fetchMemoryProposals(
  propViewMode: 'board' | 'list',
  propStatus: string,
  signal?: AbortSignal
) {
  const isBoard = propViewMode !== 'list';

  const qs = isBoard
    ? '?limit=200'
    : propStatus
      ? `?status=${encodeURIComponent(propStatus)}&limit=200`
      : '?limit=200';

  const res = await api<{ proposals?: MemoryProposal[] }>(
    'GET',
    `/v1/memory/proposals${qs}`,
    undefined,
    { signal }
  );

  return res.proposals || [];
}

export interface PersistedMemState {
  tab: MemoryTab;
  propViewMode: 'board' | 'list';
  q: string;
  scope: string;
  kind: string;
  tier: string;
  status: string;
  limit: number;
  propStatus: string;
  selectedProps: Array<string | number>;
  ctxRepo: string;
  ctxDevice: string;
  curatorReports: CuratorReport[] | null;
}

const savedPropView =
  typeof localStorage !== 'undefined' && localStorage.getItem('fleet_proposals_view') === 'list'
    ? 'list'
    : 'board';

export const persistedMem: PersistedMemState = {
  tab: 'entries',
  propViewMode: savedPropView,
  q: '',
  scope: '',
  kind: '',
  tier: '',
  status: 'active',
  limit: 50,
  propStatus: 'pending',
  selectedProps: [],
  ctxRepo: '',
  ctxDevice: '',
  curatorReports: null,
};

export function fetchMemoryContext(
  repo: string,
  device: string,
  signal?: AbortSignal,
  options?: { mode?: 'coding' | 'assistant'; channel?: string }
) {
  const q = new URLSearchParams();

  if (options?.mode === 'assistant') {
    q.set('mode', 'assistant');

    if (options.channel) {
      q.set('channel', options.channel);
    }
  } else {
    if (repo) {
      q.set('repo', repo);
    }

    if (device) {
      q.set('device', device);
    }
  }

  return api<MemoryContextResponse>('GET', `/v1/memory/context?${q.toString()}`, undefined, {
    signal,
  });
}

export async function fetchMemoryHistory(signal?: AbortSignal) {
  const res = await api<{ revisions?: MemoryRevision[] }>(
    'GET',
    '/v1/memory/history?limit=100',
    undefined,
    { signal }
  );

  return res.revisions || [];
}

export function fetchCuratorStatus(signal?: AbortSignal) {
  return api<CuratorStatus>('GET', '/v1/memory/curator', undefined, { signal });
}
