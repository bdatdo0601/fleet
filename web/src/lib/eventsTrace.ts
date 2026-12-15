import { api } from './api';
import type { DeadEventsListResponse, EventDecision, FleetEvent } from './triageTypes';
import type { EventTraceReport } from './types';

export interface DeadEventQueryParams {
  status?: string;
  stage?: string;
  limit?: number;
  beforeId?: number;
}

export async function fetchEventDecisions(rawEventIDs: readonly number[]) {
  const clean = rawEventIDs.filter((id) => Number.isFinite(id) && id > 0);

  if (clean.length === 0) {
    const empty: Record<string, EventDecision> = {};

    return empty;
  }

  const res = await api<{ decisions?: Record<string, EventDecision> }>(
    'GET',
    `/v1/assistant/events/decisions?raw_event_ids=${clean.join(',')}`
  );

  return res.decisions ?? {};
}

export function fetchEventTrace(rawEventID: number) {
  return api<EventTraceReport>('GET', `/v1/assistant/events/${rawEventID}/trace`);
}

export function fetchDigestTrace(digestID: string) {
  return api<EventTraceReport>('GET', `/v1/assistant/digest/${encodeURIComponent(digestID)}/trace`);
}

export function fetchApprovalTrace(approvalID: string) {
  return api<EventTraceReport>(
    'GET',
    `/v1/assistant/approvals/${encodeURIComponent(approvalID)}/trace`
  );
}

export function fetchDeadEvents(params: DeadEventQueryParams = {}) {
  const q = new URLSearchParams();

  if (params.status) {
    q.set('status', params.status);
  }

  if (params.stage) {
    q.set('stage', params.stage);
  }

  if (params.limit && params.limit > 0) {
    q.set('limit', String(params.limit));
  }

  if (params.beforeId && params.beforeId > 0) {
    q.set('before_id', String(params.beforeId));
  }

  const qs = q.toString();

  return api<DeadEventsListResponse>('GET', `/v1/events/dead${qs ? `?${qs}` : ''}`);
}

export function replayDeadEvent(id: number, note = '') {
  return api('POST', `/v1/events/dead/${id}/replay`, note.trim() ? { note: note.trim() } : {});
}

export function discardDeadEvent(id: number, note = '') {
  return api('POST', `/v1/events/dead/${id}/discard`, note.trim() ? { note: note.trim() } : {});
}

export function setEventTrustForEvent(
  ev: FleetEvent,
  trust: 'trusted' | 'untrusted',
  scope: 'actor' | 'category'
) {
  const actor = scope === 'actor' ? (ev.actor || '').trim() : '';

  return api('PUT', '/v1/assistant/permissions/event-trust', {
    source: (ev.source || '').trim() || 'fleet',
    type: (ev.type || '').trim() || '*',
    actor: actor || undefined,
    trust,
    note: `${trust === 'trusted' ? 'Trusted' : 'Untrusted'} in Event Stream`,
  });
}
