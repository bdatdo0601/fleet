import { tick } from 'svelte';
import type { SpawnMetadata } from '../agentsSpawn';
import { isString } from '../decode';
import { appStore } from '../stores/app.svelte';
import type { ResolvedSessionDeepLink } from './sessionsDeepLink';
import { buildQuickSpawnRepos, QUICK_SPAWN_HARNESS_STORAGE_KEY } from './sessionsFormat';
import type { StorageLike } from './topics';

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
  devices: readonly string[],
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
  meta: SpawnMetadata,
  loadedRepoMap: Record<string, string>,
  legacySavedRepo: string,
  nextDevice: string,
  defaultDevices: readonly string[]
) {
  const fromMap = loadedRepoMap[deviceRepoKey(nextDevice)] || '';

  if (fromMap) {
    return fromMap;
  }

  const initialRepos = buildQuickSpawnRepos(meta.pathsCatalog, {
    device: nextDevice,
    defaultDevices,
    deviceConfigs: meta.config.devices || {},
  });

  if (!nextDevice && legacySavedRepo) {
    return legacySavedRepo;
  }

  if (legacySavedRepo && initialRepos.some((r) => r.value === legacySavedRepo)) {
    return legacySavedRepo;
  }

  return initialRepos[0]?.value || '';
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
