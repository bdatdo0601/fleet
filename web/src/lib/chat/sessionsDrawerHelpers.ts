import { tick } from 'svelte';
import { getBooleanProp, isNumber, isString, type JsonObject } from '../decode';
import { appStore } from '../stores/app.svelte';
import type {
  AgentRoutingConfig,
  AgentSession,
  DeviceRecord,
  PathsCatalog,
  ProviderNode,
} from '../types';
import {
  buildQuickSpawnRepos,
  QUICK_SPAWN_HARNESS_STORAGE_KEY,
  type ResolvedSessionDeepLink,
} from './sessions';
import type { StorageLike } from './topics';

export interface ProvidersResponse {
  config?: AgentRoutingConfig;
  nodes?: ProviderNode[];
}

export interface DevicesResponse {
  devices?: Array<DeviceRecord & { ip?: string }>;
}

export interface ArtifactEntry {
  text: string;
  kind: 'markdown' | 'diff';
}

export interface SpawnMeta {
  provRes: ProvidersResponse;
  devRes: DevicesResponse;
  pathsCatalog: PathsCatalog;
}

export function deviceRepoKey(dev: string) {
  return dev || '__auto__';
}

export function readStoredHarness(store: StorageLike | null) {
  const raw = store ? (store.getItem(QUICK_SPAWN_HARNESS_STORAGE_KEY) || '').trim() : '';

  if (raw === 'agy' || raw === 'codex') {
    return raw;
  }

  return 'claude' as const;
}

export function resolveInitialDevice(
  store: StorageLike | null,
  devices: string[],
  autoAllowed: boolean,
  storageKey: string
) {
  const savedDevice = store ? store.getItem(storageKey) : null;
  let nextDevice = autoAllowed ? '' : devices[0] || '';

  if (!isString(savedDevice)) {
    return nextDevice;
  }

  const trimmedDev = savedDevice.trim();

  if (trimmedDev === '' && autoAllowed) {
    nextDevice = '';
  } else if (trimmedDev && devices.includes(trimmedDev)) {
    nextDevice = trimmedDev;
  }

  return nextDevice;
}

export function resolveInitialRepo(
  meta: SpawnMeta,
  loadedRepoMap: Record<string, string>,
  legacySavedRepo: string,
  nextDevice: string,
  defaultDevices: string[]
) {
  const fromMap = loadedRepoMap[deviceRepoKey(nextDevice)] || '';

  if (fromMap) {
    return fromMap;
  }

  const cfg = meta.provRes.config || {};

  const initialRepos = buildQuickSpawnRepos(meta.pathsCatalog, {
    device: nextDevice,
    defaultDevices,
    deviceConfigs: cfg.devices || {},
  });

  if (!nextDevice && legacySavedRepo) {
    return legacySavedRepo;
  }

  if (legacySavedRepo && initialRepos.some((r) => r.value === legacySavedRepo)) {
    return legacySavedRepo;
  }

  return initialRepos[0]?.value || '';
}

export function collectDeviceIPMap(devRes: DevicesResponse | null | undefined) {
  const nextIPs: Record<string, string> = {};

  for (const d of devRes?.devices || []) {
    if (d.name && d.ip) {
      nextIPs[d.name] = d.ip;
    }
  }

  return nextIPs;
}

export function extractActiveDeviceNames(devRes: DevicesResponse | null | undefined) {
  const names: string[] = [];

  for (const d of devRes?.devices || []) {
    if (!d.revoked_at && d.kind !== 'mobile') {
      names.push(d.name);
    }
  }

  return names;
}

function applySessionMetaFields(patch: Partial<AgentSession>, obj: JsonObject) {
  if (isString(obj.device)) {
    patch.device = obj.device;
  }

  if (isString(obj.harness)) {
    patch.harness = obj.harness;
  }

  if (isString(obj.backend)) {
    patch.backend = obj.backend;
  }

  if (isString(obj.name)) {
    patch.name = obj.name;
  }

  if (isString(obj.title)) {
    patch.title = obj.title;
  }

  if (isString(obj.cwd)) {
    patch.cwd = obj.cwd;
  }

  if (isString(obj.repo)) {
    patch.repo = obj.repo;
  }

  if (isString(obj.branch)) {
    patch.branch = obj.branch;
  }
}

function applySessionStatusFields(patch: Partial<AgentSession>, obj: JsonObject) {
  if (isString(obj.state)) {
    patch.state = obj.state;
  }

  const liveVal = obj.live;

  if ('live' in obj && liveVal !== null) {
    patch.live = getBooleanProp(obj, 'live');
  }

  if (isString(obj.summary)) {
    patch.summary = obj.summary;
  }

  if (isString(obj.last_assistant)) {
    patch.last_assistant = obj.last_assistant;
  }

  if (isString(obj.updated_at)) {
    patch.updated_at = obj.updated_at;
  }

  if (isString(obj.git_diff_stat)) {
    patch.git_diff_stat = obj.git_diff_stat;
  }

  if (isNumber(obj.waiting_seconds)) {
    patch.waiting_seconds = obj.waiting_seconds;
  }

  if (isNumber(obj.state_age_seconds)) {
    patch.state_age_seconds = obj.state_age_seconds;
  }
}

export function decodeAgentSessionPatch(obj: JsonObject, sid: string) {
  const patch: Partial<AgentSession> = { session_id: sid };
  applySessionMetaFields(patch, obj);
  applySessionStatusFields(patch, obj);

  return patch;
}

export function upsertSessionIntoList(
  list: AgentSession[],
  sid: string,
  patch: Partial<AgentSession>,
  fullFallback: AgentSession
) {
  const idx = list.findIndex((s) => s.session_id === sid);

  if (idx >= 0) {
    list[idx] = { ...list[idx], ...patch };

    return list;
  }

  return [fullFallback, ...list];
}

export function applySessionProgressLists(
  baseLive: AgentSession[],
  baseClosed: AgentSession[],
  closedLoaded: boolean,
  dataObj: JsonObject,
  sid: string
) {
  const patch = decodeAgentSessionPatch(dataObj, sid);
  const isClosed = !patch.live || patch.state === 'closed' || patch.state === 'exited';
  let nextLive = baseLive.slice();
  let nextClosed = baseClosed.slice();
  const idx = nextLive.findIndex((s) => s.session_id === sid);

  const fullFallback: AgentSession = {
    session_id: sid,
    state: patch.state || 'unknown',
    ...patch,
  };

  if (isClosed) {
    if (idx >= 0) {
      nextLive.splice(idx, 1);
    }

    if (closedLoaded) {
      nextClosed = upsertSessionIntoList(nextClosed, sid, patch, fullFallback);
    }
  } else {
    nextLive = upsertSessionIntoList(nextLive, sid, patch, fullFallback);
  }

  return { nextLive, nextClosed };
}

export function hostPrefixForPlatform(plat: string) {
  if (plat === 'ios' || plat === 'macos') {
    return 'Rex host';
  }

  if (plat === 'android') {
    return 'RexPocket host';
  }

  return 'Rex / RexPocket host';
}

export function resizeReplyTextarea(ta: HTMLTextAreaElement) {
  ta.style.height = 'auto';

  if (ta.scrollHeight > 0) {
    ta.style.height = `${Math.min(Math.max(ta.scrollHeight, 54), 140)}px`;
  }
}

export function openRexAppNotice(linkInfo: ResolvedSessionDeepLink) {
  if (!linkInfo.appUrl.startsWith('rex://')) {
    return;
  }

  const rex = linkInfo.rexTarget;

  if (rex?.session) {
    void appStore.copyText(rex.session);
    appStore.toast(`Opening Rex — ${rex.session} on ${rex.host || 'host'}`, 'ok');
  } else {
    appStore.toast(`Opening Rex on ${rex?.host || 'host'}`, 'ok');
  }
}

export function resolveSessionStorage(storage: StorageLike | null | undefined) {
  if (storage !== undefined) {
    return storage;
  }

  try {
    return 'localStorage' in globalThis ? localStorage : null;
  } catch {
    return null;
  }
}

export function isTypingInElement(container: HTMLElement | null) {
  if (!container) {
    return false;
  }

  const ae = globalThis.document.activeElement;

  return Boolean(
    ae &&
      container.contains(ae) &&
      (ae.tagName === 'INPUT' || ae.tagName === 'TEXTAREA' || ae.tagName === 'SELECT')
  );
}

export async function preserveContainerScrollAnchor(
  container: HTMLElement | null,
  anchorSessionID: string,
  mutate: () => void | Promise<void>
) {
  let prevCardOffset: number | null = null;

  if (container && anchorSessionID) {
    const listRect = container.getBoundingClientRect();

    const cardEl = Array.from(container.querySelectorAll<HTMLElement>('[data-session-id]')).find(
      (el) => el.dataset.sessionId === anchorSessionID
    );

    if (cardEl) {
      prevCardOffset = cardEl.getBoundingClientRect().top - listRect.top;
    }
  }

  await mutate();
  await tick();

  if (container && anchorSessionID && prevCardOffset !== null) {
    const nextCard = Array.from(container.querySelectorAll<HTMLElement>('[data-session-id]')).find(
      (el) => el.dataset.sessionId === anchorSessionID
    );

    if (nextCard) {
      const listRect = container.getBoundingClientRect();
      const cardRect = nextCard.getBoundingClientRect();
      const layoutOffset = cardRect.top - listRect.top + container.scrollTop;
      container.scrollTop = Math.max(0, Math.round(layoutOffset - prevCardOffset));
    }
  }
}
