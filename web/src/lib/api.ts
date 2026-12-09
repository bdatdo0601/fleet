import {
  getStringProp,
  type JsonObject,
  type JsonValue,
  parseJsonValue,
  readJsonObject,
} from './decode';
import type { PathCatalogEntry, PathsCatalog, ReceiptAckState, RepoSuggestion } from './types';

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

export function relTime(iso?: string | null) {
  if (!iso) {
    return 'never';
  }

  const ms = Date.parse(iso);

  if (Number.isNaN(ms)) {
    return iso;
  }

  const secs = Math.max(Math.floor((Date.now() - ms) / 1000), 0);

  if (secs < 45) {
    return 'just now';
  }

  const units: [string, number][] = [
    ['d', 86_400],
    ['h', 3600],
    ['m', 60],
  ];

  for (const [label, size] of units) {
    if (secs >= size) {
      return `${Math.floor(secs / size)}${label} ago`;
    }
  }

  return `${secs}s ago`;
}

export function formatDuration(secs: number | string | null | undefined) {
  const s = Math.max(Math.floor(Number(secs) || 0), 0);

  if (s < 60) {
    return `${s}s`;
  }

  const mins = Math.floor(s / 60);

  if (mins < 60) {
    return `${mins}m`;
  }

  const hrs = Math.floor(mins / 60);
  const rem = mins % 60;

  if (hrs < 24) {
    return rem > 0 ? `${hrs}h${rem}m` : `${hrs}h`;
  }

  const days = Math.floor(hrs / 24);
  const remH = hrs % 24;

  return remH > 0 ? `${days}d${remH}h` : `${days}d`;
}

export function shortDate(iso?: string | null) {
  if (!iso) {
    return '-';
  }

  return iso.slice(0, 10);
}

export function daysUntil(iso?: string | null) {
  if (!iso) {
    return null;
  }

  const ms = Date.parse(iso);

  if (Number.isNaN(ms)) {
    return null;
  }

  return Math.floor((ms - Date.now()) / 86_400_000);
}

export function formatBytes(bytes: number | string | null | undefined) {
  const n = Number(bytes) || 0;

  if (n < 1024) {
    return `${n} B`;
  }

  if (n < 1024 * 1024) {
    return `${(n / 1024).toFixed(1)} KB`;
  }

  return `${(n / (1024 * 1024)).toFixed(2)} MB`;
}

export async function copyToClipboard(text: string) {
  const val = text;
  let copied = false;

  if (
    typeof window !== 'undefined' &&
    window.isSecureContext &&
    isClipboardWriter(navigator.clipboard)
  ) {
    try {
      await navigator.clipboard.writeText(val);
      copied = true;
    } catch {
      copied = false;
    }
  }

  if (!copied && typeof document !== 'undefined') {
    const ta = document.createElement('textarea');
    ta.value = val;
    ta.className = 'offscreen-copy';
    ta.setAttribute('readonly', '');
    document.body.appendChild(ta);
    ta.focus();
    ta.select();

    try {
      // oxlint-disable-next-line typescript/no-deprecated -- non-HTTPS Tailscale clipboard fallback
      copied = document.execCommand('copy');
    } catch {
      copied = false;
    }

    ta.remove();
  }

  return copied;
}

function isClipboardWriter(clipboard: Clipboard | undefined): clipboard is Clipboard {
  return clipboard !== undefined && typeof clipboard.writeText === 'function';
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

export interface MessageTargetSpec {
  to_session?: string;
  to_device?: string;
  to_repo?: string;
}

export function formatMessageTarget(m?: MessageTargetSpec | null) {
  if (!m) {
    return 'all';
  }

  if (m.to_session) {
    return m.to_session;
  }

  if (m.to_device) {
    return `device:${m.to_device}`;
  }

  if (m.to_repo) {
    return `repo:${m.to_repo}`;
  }

  return 'all';
}

export function formatDefaultPoolHint(defaultDevices: string[] = []) {
  return `default (${defaultDevices.length > 0 ? defaultDevices.join(', ') : 'none'})`;
}

interface RepoBucket {
  value: string;
  repo: string;
  subpath: string;
  path: string;
  devices: Set<string>;
  matchesTarget: boolean;
  last_seen: string;
  use_count: number;
  sampleDetail: string;
}

function resolveSuggestionValue(
  entry: PathCatalogEntry,
  targets: string[],
  allHaveWS: boolean,
  deviceConfigs: { [device: string]: { workspace_dir?: string } }
) {
  const hasTargets = targets.length > 0;
  const matchesTarget = !hasTargets || targets.includes(entry.device);

  if (!(matchesTarget || (allHaveWS && entry.subpath))) {
    return null;
  }

  const devHasWS = Boolean(deviceConfigs[entry.device]?.workspace_dir);

  const value = hasTargets
    ? allHaveWS && entry.subpath
      ? entry.subpath
      : entry.tilde_path || entry.path
    : (devHasWS && entry.subpath) || entry.tilde_path || entry.path;

  return value ? { value, matchesTarget } : null;
}

function accumulateRepoBucket(
  byValue: Map<string, RepoBucket>,
  p: PathCatalogEntry,
  val: string,
  matchesTarget: boolean
) {
  const existing = byValue.get(val);

  if (!existing) {
    byValue.set(val, {
      value: val,
      repo: p.repo || '',
      subpath: p.subpath || '',
      path: p.path,
      devices: new Set([p.device]),
      matchesTarget,
      last_seen: p.last_seen || '',
      use_count: p.use_count || 1,
      sampleDetail: `${p.device}: ${p.path}`,
    });

    return;
  }

  existing.devices.add(p.device);
  existing.matchesTarget = existing.matchesTarget || matchesTarget;
  existing.use_count += p.use_count || 1;

  if ((p.last_seen || '') > existing.last_seen) {
    existing.last_seen = p.last_seen || '';
  }

  if (!existing.repo && p.repo) {
    existing.repo = p.repo;
  }
}

export function buildRepoSuggestions(
  catalog: Partial<PathsCatalog> | null | undefined,
  targetDevices: string[] = [],
  deviceConfigs: { [device: string]: { workspace_dir?: string } } = {}
) {
  const entries = (catalog && Array.isArray(catalog.paths) ? catalog.paths : []).filter(
    (p): p is PathCatalogEntry => Boolean(p.path)
  );

  const targets = Array.isArray(targetDevices) ? targetDevices.filter(Boolean) : [];

  const allHaveWS =
    targets.length > 0 && targets.every((d) => Boolean(deviceConfigs[d]?.workspace_dir));

  const byValue = new Map<string, RepoBucket>();

  for (const p of entries) {
    const resolved = resolveSuggestionValue(p, targets, allHaveWS, deviceConfigs);

    if (resolved) {
      accumulateRepoBucket(byValue, p, resolved.value, resolved.matchesTarget);
    }
  }

  return Array.from(byValue.values())
    .sort((a, b) => {
      if (a.matchesTarget !== b.matchesTarget) {
        return a.matchesTarget ? -1 : 1;
      }

      if (a.last_seen !== b.last_seen) {
        return a.last_seen > b.last_seen ? -1 : 1;
      }

      if (a.use_count !== b.use_count) {
        return b.use_count - a.use_count;
      }

      return a.value.localeCompare(b.value);
    })
    .map((item) => {
      const devList = Array.from(item.devices).sort();
      const repoTag = item.repo && item.repo !== item.value ? ` (${item.repo})` : '';
      const devTag = devList.length > 0 ? ` · ${devList.join(', ')}` : '';

      return {
        ...item,
        devices: devList,
        label: `${item.value}${repoTag}`,
        detail: `${item.repo ? `repo:${item.repo} · ` : ''}${item.sampleDetail}${devTag}`,
      } satisfies RepoSuggestion;
    });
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
    section === 'skills' ||
    (section === 'memory' && sub === 'curator') ||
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

export function createReceiptAckState() {
  return {
    channelWatermark: new Map<string, number>(),
    messageIDs: new Set<number>(),
    approvalIDs: new Set<string>(),
    outboxIDs: new Set<number>(),
  } satisfies ReceiptAckState;
}

function trimBoundedSet<T>(set: Set<T>, maxSize = 500) {
  while (set.size > maxSize) {
    const first = set.values().next().value;

    if (first === undefined) {
      break;
    }

    set.delete(first);
  }
}

export interface ReadReceiptInput {
  source?: string;
  channelID?: string;
  topicID?: string;
  upToMessageID?: number;
  messageIDs?: number[];
  approvalIDs?: string[];
  outboxIDs?: number[];
}

export interface BuiltReadReceipt {
  payload: {
    source: string;
    channel_id?: string;
    topic_id?: string;
    up_to_message_id?: number;
    message_ids?: number[];
    approval_ids?: string[];
    outbox_ids?: number[];
  };
  newWatermark: number;
  newMsgs: number[];
  newAprs: string[];
  newOutbox: number[];
}

function collectNewPositiveIDs(
  rawIDs: number[],
  seenSet: Set<number> | undefined,
  watermark: number
) {
  const out: number[] = [];

  for (const rawID of rawIDs) {
    if (!Number.isFinite(rawID) || rawID <= 0) {
      continue;
    }

    if (watermark > 0 && rawID <= watermark) {
      continue;
    }

    if (seenSet?.has(rawID)) {
      continue;
    }

    if (!out.includes(rawID)) {
      out.push(rawID);
    }
  }

  return out;
}

function collectNewStringIDs(rawIDs: string[], seenSet: Set<string> | undefined) {
  const out: string[] = [];

  for (const rawID of rawIDs) {
    const id = rawID.trim();

    if (!id || seenSet?.has(id) || out.includes(id)) {
      continue;
    }

    out.push(id);
  }

  return out;
}

function computeWatermarkUpdate(channelID: string, upTo: number, ackState: ReceiptAckState | null) {
  const prev = ackState && channelID ? ackState.channelWatermark.get(channelID) || 0 : 0;

  if (channelID && upTo > 0 && upTo > prev) {
    return { newWatermark: upTo, effectiveWatermark: upTo };
  }

  return { newWatermark: 0, effectiveWatermark: prev };
}

function assembleReceiptPayload(
  source: string,
  channelID: string,
  topicID: string,
  newWatermark: number,
  newMsgs: number[],
  newAprs: string[],
  newOutbox: number[]
) {
  const payload: BuiltReadReceipt['payload'] = {
    source,
  };

  if (channelID) {
    payload.channel_id = channelID;
  }

  if (topicID) {
    payload.topic_id = topicID;
  }

  if (newWatermark > 0) {
    payload.up_to_message_id = newWatermark;
  }

  if (newMsgs.length > 0) {
    payload.message_ids = newMsgs;
  }

  if (newAprs.length > 0) {
    payload.approval_ids = newAprs;
  }

  if (newOutbox.length > 0) {
    payload.outbox_ids = newOutbox;
  }

  return { payload, newWatermark, newMsgs, newAprs, newOutbox } satisfies BuiltReadReceipt;
}

export function buildReadReceiptPayload(
  input: ReadReceiptInput = {},
  ackState: ReceiptAckState | null = null
) {
  const channelID = (input.channelID || '').trim();
  const topicID = (input.topicID || '').trim();
  const upTo = input.upToMessageID || 0;
  const { newWatermark, effectiveWatermark } = computeWatermarkUpdate(channelID, upTo, ackState);

  const newMsgs = collectNewPositiveIDs(
    input.messageIDs ?? [],
    ackState?.messageIDs,
    effectiveWatermark
  );

  const newAprs = collectNewStringIDs(input.approvalIDs ?? [], ackState?.approvalIDs);
  const newOutbox = collectNewPositiveIDs(input.outboxIDs ?? [], ackState?.outboxIDs, 0);

  if (
    newWatermark === 0 &&
    newMsgs.length === 0 &&
    newAprs.length === 0 &&
    newOutbox.length === 0
  ) {
    return null;
  }

  const source = (input.source || 'web').trim() || 'web';

  return assembleReceiptPayload(
    source,
    channelID,
    topicID,
    newWatermark,
    newMsgs,
    newAprs,
    newOutbox
  );
}

const defaultReceiptAckState = createReceiptAckState();

function recordAckState(built: BuiltReadReceipt, channelID: string) {
  const prevWatermark = channelID ? defaultReceiptAckState.channelWatermark.get(channelID) || 0 : 0;

  if (built.newWatermark > 0 && channelID) {
    defaultReceiptAckState.channelWatermark.set(channelID, built.newWatermark);
  }

  for (const id of built.newMsgs) {
    defaultReceiptAckState.messageIDs.add(id);
  }

  for (const id of built.newAprs) {
    defaultReceiptAckState.approvalIDs.add(id);
  }

  for (const id of built.newOutbox) {
    defaultReceiptAckState.outboxIDs.add(id);
  }

  trimBoundedSet(defaultReceiptAckState.messageIDs);
  trimBoundedSet(defaultReceiptAckState.approvalIDs);
  trimBoundedSet(defaultReceiptAckState.outboxIDs);

  return prevWatermark;
}

function rollbackAckState(built: BuiltReadReceipt, channelID: string, prevWatermark: number) {
  if (built.newWatermark > 0 && channelID) {
    if (prevWatermark > 0) {
      defaultReceiptAckState.channelWatermark.set(channelID, prevWatermark);
    } else {
      defaultReceiptAckState.channelWatermark.delete(channelID);
    }
  }

  for (const id of built.newMsgs) {
    defaultReceiptAckState.messageIDs.delete(id);
  }

  for (const id of built.newAprs) {
    defaultReceiptAckState.approvalIDs.delete(id);
  }

  for (const id of built.newOutbox) {
    defaultReceiptAckState.outboxIDs.delete(id);
  }
}

export async function sendReadReceipt(input: ReadReceiptInput = {}, isAdmin = true) {
  if (!isAdmin || typeof fetch === 'undefined') {
    return false;
  }

  const built = buildReadReceiptPayload(input, defaultReceiptAckState);

  if (!built) {
    return false;
  }

  const channelID = built.payload.channel_id || '';
  const prevWatermark = recordAckState(built, channelID);

  try {
    await api('POST', '/v1/assistant/receipts', built.payload);

    return true;
  } catch {
    rollbackAckState(built, channelID, prevWatermark);

    return false;
  }
}
