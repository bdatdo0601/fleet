import { collectDeviceIPMap, type DevicesResponse } from '../../../lib/agentsSpawn';
import { api } from '../../../lib/api';
import { readErrorMessage } from '../../../lib/decode';
import type { AgentSession } from '../../../lib/types';

let sharedDeviceIPsPromise: Promise<Record<string, string>> | null = null;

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
    .then((devRes) => collectDeviceIPMap(devRes.devices))
    .catch(() => fallback)
    .finally(() => {
      sharedDeviceIPsPromise = null;
    });

  return sharedDeviceIPsPromise;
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
