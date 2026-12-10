import {
  getStringProp,
  type JsonObject,
  type JsonValue,
  parseJsonValue,
  readJsonObject,
} from './decode';
import type { PathsCatalog } from './types';

export {
  buildRepoSuggestions,
  copyToClipboard,
  daysUntil,
  formatBytes,
  formatDefaultPoolHint,
  formatDuration,
  formatMessageTarget,
  type MessageTargetSpec,
  relTime,
  shortDate,
} from './format';

export {
  type BuiltReadReceipt,
  buildReadReceiptPayload,
  createReceiptAckState,
  forgetDigestReadAck,
  type ReadReceiptInput,
  sendReadReceipt,
} from './receipts';

export class ApiError extends Error {
  status: number;
  data: JsonObject | null;

  constructor(message: string, status: number, data: JsonObject | null) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.data = data;
  }
}

export async function api<T = JsonObject>(
  method: string,
  path: string,
  body?: JsonValue | Record<never, never>,
  opts: { signal?: AbortSignal } = {}
) {
  const headers: { [key: string]: string } = {};

  const fetchOpts: RequestInit = {
    method,
    headers,
    credentials: 'same-origin',
  };

  if (opts.signal) {
    fetchOpts.signal = opts.signal;
  }

  if (body !== undefined) {
    headers['Content-Type'] = 'application/json';
    fetchOpts.body = JSON.stringify(body);
  }

  const resp = await fetch(path, fetchOpts);
  const text = await resp.text();
  let data: JsonObject | null = null;

  if (text) {
    try {
      const parsed = parseJsonValue(text);
      data = readJsonObject(parsed);
    } catch {
      data = null;
    }
  }

  if (!resp.ok) {
    const errField = getStringProp(data, 'error');
    const reasonField = getStringProp(data, 'reason');

    const msg =
      errField && reasonField
        ? `${errField}: ${reasonField}`
        : reasonField || errField || `${resp.status} ${resp.statusText}`;

    throw new ApiError(msg, resp.status, data);
  }

  // WARNING: JSON payload shape is governed by the backend endpoint contract for T.
  return data as T;
}

export async function fetchPathsCatalog(device = '', opts: { signal?: AbortSignal } = {}) {
  const qs = device ? `?device=${encodeURIComponent(device)}` : '';

  try {
    const res = await api<Partial<PathsCatalog>>('GET', `/v1/agents/paths${qs}`, undefined, opts);

    return {
      paths: Array.isArray(res.paths) ? res.paths : [],
      repos: Array.isArray(res.repos) ? res.repos : [],
      workspaces: res.workspaces ?? {},
    } satisfies PathsCatalog;
  } catch (err) {
    if (err instanceof Error && err.name === 'AbortError') {
      throw err;
    }

    return { paths: [], repos: [], workspaces: {} } satisfies PathsCatalog;
  }
}

export interface WorkerRuntime {
  device?: string;
  role?: string;
  online?: boolean;
  connected?: boolean;
  last_poll_at?: string;
  updated_at?: string;
}

export function isWorkerOnline(
  workersOrRuntimes: WorkerRuntime[] | null | undefined,
  dev: string,
  nowMs = Date.now()
) {
  const row = (workersOrRuntimes || []).find((r) => r.device === dev || r.role === `worker:${dev}`);

  if (!(row && (row.online || row.connected))) {
    return false;
  }

  if (row.online === true && !row.last_poll_at && !row.updated_at) {
    return true;
  }

  const ts = Date.parse(row.last_poll_at || row.updated_at || '');

  return Number.isFinite(ts) && nowMs - ts <= 90 * 1000;
}

export function resolveRouteSection(hashSection: string, currentRoute = '', isAdmin = false) {
  const hash = (hashSection || '').trim();

  if (hash) {
    return hash;
  }

  const cur = (currentRoute || '').trim();

  if (cur) {
    return cur;
  }

  return isAdmin ? 'chat' : 'overview';
}

export function shouldSkipAutoRefresh(section: string, sub = '') {
  return (
    section === 'system' ||
    section === 'slacker' ||
    section === 'chat' ||
    section === 'inbox' ||
    section === 'events' ||
    section === 'skills' ||
    section === 'plugins' ||
    (section === 'memory' && (sub === 'curator' || sub === 'context')) ||
    (section === 'agents' && (sub === 'messages' || sub === 'routing'))
  );
}

export const USER_ACTIVE_WINDOW_MS = 180_000;
let lastUserActivityAt = 0;
let activityTrackingInstalled = false;

export function markUserActivity() {
  const now = Date.now();
  const wasInactive = lastUserActivityAt === 0 || now - lastUserActivityAt > USER_ACTIVE_WINDOW_MS;
  lastUserActivityAt = now;

  if (wasInactive && typeof window !== 'undefined' && typeof CustomEvent !== 'undefined') {
    window.dispatchEvent(new CustomEvent('fleet-user-active'));
  }
}

export function isUserActivelyViewing(now = Date.now()) {
  if (typeof document !== 'undefined' && document.hidden) {
    return false;
  }

  if (lastUserActivityAt <= 0) {
    return false;
  }

  return now - lastUserActivityAt <= USER_ACTIVE_WINDOW_MS;
}

export function syncWebPresence() {
  if (typeof window !== 'undefined' && typeof CustomEvent !== 'undefined') {
    window.dispatchEvent(new CustomEvent('fleet-presence-sync'));
  }
}

export function initUserActivityTracking(onBecomeActive?: () => void) {
  if (
    activityTrackingInstalled ||
    typeof document === 'undefined' ||
    typeof window === 'undefined'
  ) {
    return;
  }

  activityTrackingInstalled = true;

  if (!document.hidden) {
    lastUserActivityAt = Date.now();
  }

  const onActiveEvent = () => {
    const wasInactive = !isUserActivelyViewing();
    markUserActivity();

    if (wasInactive && onBecomeActive) {
      onBecomeActive();
    }
  };

  let lastMoveAt = 0;

  const onPointerMove = () => {
    const now = Date.now();

    if (now - lastMoveAt < 5000) {
      return;
    }

    lastMoveAt = now;
    onActiveEvent();
  };

  for (const evName of ['pointerdown', 'keydown', 'wheel', 'touchstart']) {
    document.addEventListener(evName, onActiveEvent, { passive: true });
  }

  document.addEventListener('pointermove', onPointerMove, { passive: true });
  window.addEventListener('focus', onActiveEvent);
  document.addEventListener('visibilitychange', () => {
    if (!document.hidden) {
      onActiveEvent();
    }
  });
}
