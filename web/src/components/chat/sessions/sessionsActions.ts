import { type FollowUpResponse, respondToPendingSession } from '../../../lib/agents';
import { api } from '../../../lib/api';
import {
  type ArtifactEntry,
  collectDeviceIPMap,
  type DevicesResponse,
} from '../../../lib/chat/sessionsDrawerHelpers';
import {
  getObjectProp,
  getStringProp,
  type JsonObject,
  readErrorMessage,
  readJsonObject,
} from '../../../lib/decode';
import { appStore } from '../../../lib/stores/app.svelte';
import type { AgentSession } from '../../../lib/types';

let sharedDeviceIPsPromise: Promise<Record<string, string>> | null = null;

export function subscribeSessionSSE(
  onEvent: (type: string, payload?: { data?: JsonObject }) => void
) {
  const onSSE = (ev: Event) => {
    const parsed = extractSessionSSE(ev);

    if (parsed) {
      onEvent(parsed.type, parsed.payload);
    }
  };

  window.addEventListener('fleet-sse', onSSE);

  return () => {
    window.removeEventListener('fleet-sse', onSSE);
  };
}

export function extractSessionSSE(ev: Event) {
  if (!(ev instanceof CustomEvent)) {
    return null;
  }

  const detail = readJsonObject(ev.detail);
  const sseType = getStringProp(detail, 'type');

  if (!sseType) {
    return null;
  }

  const payloadObj = getObjectProp(detail, 'payload');

  return {
    type: sseType,
    payload: payloadObj ? { data: getObjectProp(payloadObj, 'data') ?? undefined } : undefined,
  };
}

export function respondToSessionPendingAction(
  ag: AgentSession,
  payload: { decision: 'approve' | 'deny' | 'answer'; option_index?: number; answer?: string },
  onDone: () => Promise<void>
) {
  return respondToPendingSession(
    ag.session_id,
    { action_id: ag.pending_action?.action_id || '', ...payload },
    onDone
  );
}

export async function sendSessionFollowUp(sid: string, message: string) {
  const res = await api<FollowUpResponse>(
    'POST',
    `/v1/sessions/${encodeURIComponent(sid)}/follow-up`,
    { message, mode: 'auto' }
  );

  appStore.toast(`Delivered via ${res.via} (${res.mode})`, 'ok');

  return res;
}

export async function fetchSessionArtifact(
  sid: string,
  query: string,
  kind: 'markdown' | 'diff' = 'diff'
) {
  const res = await api<{ content?: string }>(
    'GET',
    `/v1/sessions/${encodeURIComponent(sid)}/artifacts/read?${query}`
  );

  return {
    text: res.content || '(empty)',
    kind,
  } satisfies ArtifactEntry;
}

export async function fetchSessionsList(includeClosed: boolean, signal: AbortSignal) {
  const query = includeClosed ? '?include_closed=true' : '';

  const res = await api<{ sessions?: AgentSession[] }>('GET', `/v1/sessions${query}`, undefined, {
    signal,
  });

  return Array.isArray(res.sessions) ? res.sessions : [];
}

export function fetchDeviceIPsCached(fallback: Record<string, string>) {
  if (sharedDeviceIPsPromise) {
    return sharedDeviceIPsPromise;
  }

  sharedDeviceIPsPromise = api<DevicesResponse>('GET', '/v1/devices')
    .then((devRes) => collectDeviceIPMap(devRes))
    .catch(() => fallback)
    .finally(() => {
      sharedDeviceIPsPromise = null;
    });

  return sharedDeviceIPsPromise;
}

export function mergeSessionIntoList(list: AgentSession[], spawned: AgentSession | undefined) {
  if (!spawned?.session_id) {
    return list;
  }

  const idx = list.findIndex((s) => s.session_id === spawned.session_id);

  if (idx >= 0) {
    const copy = list.slice();
    copy[idx] = spawned;

    return copy;
  }

  return [spawned, ...list];
}

export function partitionSessions(all: AgentSession[]) {
  const live = all.filter((s) => s.live && s.state !== 'closed' && s.state !== 'exited');
  const closed = all.filter((s) => !s.live || s.state === 'closed' || s.state === 'exited');

  return { live, closed };
}

export function isAbortLikeError(err: Error | string, signal: AbortSignal) {
  return signal.aborted || (err instanceof Error && err.name === 'AbortError');
}

export function omitRecordKey<T>(record: Record<string, T>, key: string) {
  const next = { ...record };
  delete next[key];

  return next;
}

export function toSessionActionError(err: Error | string, fallback: string) {
  return err instanceof Error ? err : new Error(readErrorMessage(err, fallback));
}
