import {
  getStringProp,
  isJsonObject,
  isString,
  type JsonObject,
  type JsonValue,
  parseJsonValue,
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
  type ReadReceiptInput,
  sendReadReceipt,
} from './receipts';

export const AUTH_REQUIRED_EVENT = 'fleet:auth-required';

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

interface ParsedApiBody {
  parsed: JsonValue | null;
  objData: JsonObject | null;
  parseFailed: boolean;
}

function parseApiBody(status: number, text: string) {
  if (status === 204 || !text.trim()) {
    return { parsed: null, objData: null, parseFailed: false } satisfies ParsedApiBody;
  }

  try {
    const parsed = parseJsonValue(text);

    return {
      parsed,
      objData: isJsonObject(parsed) ? parsed : null,
      parseFailed: false,
    } satisfies ParsedApiBody;
  } catch {
    return { parsed: null, objData: null, parseFailed: true } satisfies ParsedApiBody;
  }
}

function buildApiError(resp: Response, text: string, bodyState: ParsedApiBody) {
  const errField = getStringProp(bodyState.objData, 'error');
  const reasonField = getStringProp(bodyState.objData, 'reason');
  const loginUrl = getStringProp(bodyState.objData, 'login_url');

  if (resp.status === 401 && loginUrl && typeof window !== 'undefined') {
    window.dispatchEvent(new CustomEvent(AUTH_REQUIRED_EVENT, { detail: { loginUrl } }));
  }

  const trimmed = text.trim();

  const isHtmlError =
    trimmed.startsWith('<!DOCTYPE') ||
    trimmed.startsWith('<!doctype') ||
    trimmed.startsWith('<html');

  const textMsg = isString(bodyState.parsed)
    ? bodyState.parsed.trim()
    : bodyState.parseFailed && !isHtmlError && trimmed.length <= 200
      ? trimmed
      : '';

  const msg =
    errField && reasonField
      ? `${errField}: ${reasonField}`
      : reasonField || errField || textMsg || `${resp.status} ${resp.statusText}`;

  return new ApiError(msg, resp.status, bodyState.objData);
}

function resolveApiPayload(resp: Response, text: string, bodyState: ParsedApiBody) {
  if (bodyState.parseFailed) {
    throw new ApiError('Invalid JSON response from server', resp.status, null);
  }

  if (resp.status === 204 || !text.trim()) {
    return {} satisfies JsonObject;
  }

  if (bodyState.objData !== null) {
    return bodyState.objData;
  }

  if (bodyState.parsed === null) {
    return {} satisfies JsonObject;
  }

  return bodyState.parsed;
}

export async function parseApiResponse<T = JsonObject>(resp: Response) {
  const text = await resp.text();
  const bodyState = parseApiBody(resp.status, text);

  if (!resp.ok) {
    throw buildApiError(resp, text, bodyState);
  }

  // WARNING: JSON payload shape is governed by the backend endpoint contract for T.
  return resolveApiPayload(resp, text, bodyState) as T;
}

export interface AbortScope {
  signal: AbortSignal;
  abort: () => void;
  dispose: () => void;
}

export function createAbortScope(externalSig?: AbortSignal) {
  const controller = new AbortController();
  const onExternalAbort = () => controller.abort();

  if (externalSig) {
    if (externalSig.aborted) {
      controller.abort();
    } else {
      externalSig.addEventListener('abort', onExternalAbort, { once: true });
    }
  }

  return {
    signal: controller.signal,
    abort: () => controller.abort(),
    dispose: () => {
      controller.abort();
      externalSig?.removeEventListener('abort', onExternalAbort);
    },
  } satisfies AbortScope;
}

let pendingWrites = 0;

export function hasPendingWrites() {
  return pendingWrites > 0;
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

  const writing = method !== 'GET' && method !== 'HEAD';

  if (writing) {
    pendingWrites += 1;
  }

  try {
    const resp = await fetch(path, fetchOpts);

    return await parseApiResponse<T>(resp);
  } finally {
    if (writing) {
      pendingWrites -= 1;
    }
  }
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
    section === 'chat' ||
    section === 'inbox' ||
    section === 'events' ||
    section === 'skills' ||
    section === 'plugins' ||
    (section === 'overview' && (sub === 'events' || sub.startsWith('events/'))) ||
    (section === 'agent' &&
      (sub === 'skills' ||
        sub.startsWith('skills/') ||
        sub === 'memory/curator' ||
        sub === 'memory/context')) ||
    (section === 'fleet' && (sub === 'messages' || sub === 'routing')) ||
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
    return () => undefined;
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

  const activeEvents = ['pointerdown', 'keydown', 'wheel', 'touchstart'] as const;

  for (const evName of activeEvents) {
    document.addEventListener(evName, onActiveEvent, { passive: true });
  }

  const onVisibilityChange = () => {
    if (!document.hidden) {
      onActiveEvent();
    }
  };

  document.addEventListener('pointermove', onPointerMove, { passive: true });
  window.addEventListener('focus', onActiveEvent);
  document.addEventListener('visibilitychange', onVisibilityChange);

  return () => {
    for (const evName of activeEvents) {
      document.removeEventListener(evName, onActiveEvent);
    }

    document.removeEventListener('pointermove', onPointerMove);
    window.removeEventListener('focus', onActiveEvent);
    document.removeEventListener('visibilitychange', onVisibilityChange);
    activityTrackingInstalled = false;
  };
}
