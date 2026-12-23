import { api } from '../api';
import type { BriefingWorkstream, LiveBriefingItem, WorkstreamMatchRules } from '../triageTypes';

export interface UpsertWorkstreamInput {
  key?: string;
  label: string;
  description?: string;
  match_rules?: WorkstreamMatchRules;
  priority_bias?: string;
  pinned?: boolean;
  position?: number;
  status?: string;
}

export function fetchWorkstreams(includeArchived = false) {
  const qs = includeArchived ? '?include_archived=1' : '';

  return api<{ workstreams: BriefingWorkstream[] }>('GET', `/v1/assistant/workstreams${qs}`);
}

export function upsertWorkstream(input: UpsertWorkstreamInput) {
  return api<{ ok: boolean; workstream: BriefingWorkstream }>(
    'POST',
    '/v1/assistant/workstreams',
    input
  );
}

export function updateWorkstream(key: string, input: Partial<UpsertWorkstreamInput>) {
  return api<{ ok: boolean; workstream: BriefingWorkstream }>(
    'PUT',
    `/v1/assistant/workstreams/${encodeURIComponent(key)}`,
    input
  );
}

export function mergeWorkstreams(sourceKey: string, targetKey: string) {
  return api<{ ok: boolean; workstream: BriefingWorkstream; moved_count: number }>(
    'POST',
    '/v1/assistant/workstreams/merge',
    { source_key: sourceKey, target_key: targetKey }
  );
}

export function archiveWorkstream(key: string, hard = false) {
  const qs = hard ? '?hard=1' : '';

  return api<{ ok: boolean }>(
    'DELETE',
    `/v1/assistant/workstreams/${encodeURIComponent(key)}${qs}`
  );
}

export function assignBriefingWorkstream(
  briefingId: string,
  payload: {
    workstream_key: string;
    workstream_label?: string;
    pin?: boolean;
    remember_rule?: boolean;
  }
) {
  return api<{ ok: boolean; item: LiveBriefingItem; workstream: BriefingWorkstream }>(
    'POST',
    `/v1/assistant/briefing/${encodeURIComponent(briefingId)}/workstream`,
    payload
  );
}

export function generateBriefingSurface(briefingId: string, intent = '') {
  return api<{ ok: boolean; item: LiveBriefingItem }>(
    'POST',
    `/v1/assistant/briefing/${encodeURIComponent(briefingId)}/surface`,
    intent ? { intent } : {}
  );
}

export function fetchVaultFileContent(vault: string, path: string) {
  const params = new URLSearchParams({ vault, path });

  return api<{ vault: string; path: string; content: string }>(
    'GET',
    `/v1/assistant/vault/file?${params.toString()}`
  );
}
