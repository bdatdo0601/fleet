import { tick } from 'svelte';
import { isBoolean, isString, type JsonObject } from '../decode';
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

/** Progress events are full hub snapshots. Omitted optional fields clear prior values. */
export function isSessionSnapshot(data?: JsonObject): data is JsonObject & AgentSession {
  return Boolean(
    data &&
      isString(data.session_id) &&
      data.session_id &&
      isString(data.state) &&
      data.state &&
      isBoolean(data.live)
  );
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

export function editingSessionID(container: HTMLElement | null) {
  const field = document.activeElement;

  if (!(field && container?.contains(field) && field.matches('input, textarea, select'))) {
    return undefined;
  }

  return field.closest<HTMLElement>('[data-session-id]')?.dataset.sessionId;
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
