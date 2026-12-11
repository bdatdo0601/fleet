import { initUserActivityTracking, isUserActivelyViewing } from '../api';
import { readErrorMessage } from '../decode';
import type { OverviewData } from '../types';
import {
  type BeforeInstallPromptEvent,
  getDarkMediaQuery,
  hasClearAppBadge,
  hasSetAppBadge,
  isBeforeInstallPromptEvent,
  type SseStatus,
  type ToastKind,
} from './appTypes';

export interface BrowserAlertOpts {
  alertsActive: boolean;
  title: string;
  body: string;
  channelID: string;
  onNavigate: (hash: string) => void;
  onError: (msg: string) => void;
}

export interface WebPresencePayload {
  visible: boolean;
  route: string;
  activeChatChannel: string;
  activeChatTopic: string;
  onError: (msg: string) => void;
}

export interface PresenceHeartbeatOpts {
  getSseStatus: () => SseStatus;
  reportPresence: (visible: boolean) => void;
}

export interface PresenceHeartbeatHandle {
  timer: ReturnType<typeof setInterval>;
  cleanup: () => void;
}

export interface AppLifecycleHost {
  applySavedTheme: () => void;
  updateAlertsState: () => void;
  setOffline: (offline: boolean) => void;
  setInstallPrompt: (ev: BeforeInstallPromptEvent | null) => void;
  toast: (message: string, kind: ToastKind) => void;
  setAutoRefresh: (ms: number) => void;
  handleOnline: () => void;
  scheduleOverviewBadgeRefresh: () => void;
  hasOverview: () => boolean;
  refresh: () => void;
  applyHashRoute: () => void;
  onNonFatalError: (msg: string) => void;
  cleanupTimers: () => void;
}

export function isAlertsPermissionActive() {
  if (typeof window === 'undefined') {
    return false;
  }

  return (
    localStorage.getItem('fleet_alerts') === '1' &&
    typeof Notification !== 'undefined' &&
    Notification.permission === 'granted'
  );
}

export async function toggleBrowserAlertsState(
  currentlyActive: boolean,
  toast: (message: string, kind: ToastKind) => void,
  syncState: () => void
) {
  if (
    typeof window === 'undefined' ||
    !window.isSecureContext ||
    typeof Notification === 'undefined'
  ) {
    toast('Browser notifications require HTTPS (configure `fleet tls`)', 'warn');

    return;
  }

  if (currentlyActive) {
    localStorage.setItem('fleet_alerts', '0');
    syncState();
    toast('Desktop PWA alerts muted', 'info');

    return;
  }

  let perm = Notification.permission;

  if (perm === 'default') {
    perm = await Notification.requestPermission();
  }

  if (perm !== 'granted') {
    toast('Notification permission was denied by browser', 'warn');
    syncState();

    return;
  }

  localStorage.setItem('fleet_alerts', '1');
  syncState();
  toast('Desktop PWA alerts enabled', 'ok');
}

export function computeChatBadgeCount(ov: OverviewData | null) {
  if (!ov?.assistant) {
    return 0;
  }

  return (ov.assistant.pending_approvals || 0) + (ov.assistant.needs_user_topics || 0);
}

export function computeOverviewBadgeCount(ov: OverviewData | null) {
  const waitingCount = ov?.agents?.waiting || 0;
  const attentionCount = ov?.assistant?.attention_count || 0;

  return Math.max(computeChatBadgeCount(ov) + waitingCount, attentionCount);
}

export async function syncNavigatorAppBadge(count: number, onError: (msg: string) => void) {
  try {
    if (count > 0 && hasSetAppBadge(navigator)) {
      await navigator.setAppBadge(count);
    } else if (count <= 0 && hasClearAppBadge(navigator)) {
      await navigator.clearAppBadge();
    }
  } catch (err) {
    onError(readErrorMessage(err));
  }
}

export function showBrowserAlert(opts: BrowserAlertOpts) {
  if (typeof document === 'undefined' || !document.hidden || !opts.alertsActive) {
    return;
  }

  try {
    const n = new Notification(opts.title || 'Fleet Assistant', {
      body: opts.body || '',
      tag: `fleet-${opts.channelID || 'general'}`,
    });

    n.onclick = () => {
      try {
        window.focus();
      } catch (err) {
        opts.onError(readErrorMessage(err));
      }

      opts.onNavigate(`#chat/${opts.channelID || 'general'}`);
      n.close();
    };
  } catch (err) {
    opts.onError(readErrorMessage(err));
  }
}

export async function postWebPresence(opts: WebPresencePayload) {
  const active = opts.visible && isUserActivelyViewing();

  try {
    await fetch('/v1/assistant/presence', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        visible: opts.visible,
        active,
        route: opts.route || '',
        channel_id: opts.activeChatChannel || '',
        topic_id: opts.activeChatTopic || '',
      }),
      keepalive: true,
    });
  } catch (err) {
    opts.onError(readErrorMessage(err));
  }
}

export function startPresenceHeartbeat(opts: PresenceHeartbeatOpts) {
  if (typeof window === 'undefined') {
    return null;
  }

  const stopActivity = initUserActivityTracking(() => {
    if (opts.getSseStatus() === 'live') {
      opts.reportPresence(!document.hidden);
    }
  });

  const onPresenceSync = () => {
    if (opts.getSseStatus() === 'live') {
      opts.reportPresence(!document.hidden);
    }
  };

  const onVisibilityChange = () => {
    if (opts.getSseStatus() === 'live') {
      opts.reportPresence(!document.hidden);
    }
  };

  const onPageHide = () => opts.reportPresence(false);

  window.addEventListener('fleet-presence-sync', onPresenceSync);
  document.addEventListener('visibilitychange', onVisibilityChange);
  window.addEventListener('pagehide', onPageHide);

  const timer = setInterval(() => {
    if (!document.hidden && opts.getSseStatus() === 'live') {
      opts.reportPresence(true);
    }
  }, 45_000);

  return {
    timer,
    cleanup: () => {
      clearInterval(timer);
      stopActivity();
      window.removeEventListener('fleet-presence-sync', onPresenceSync);
      document.removeEventListener('visibilitychange', onVisibilityChange);
      window.removeEventListener('pagehide', onPageHide);
    },
  } satisfies PresenceHeartbeatHandle;
}

async function registerServiceWorker(onError: (msg: string) => void) {
  try {
    await navigator.serviceWorker.register('/sw.js');
  } catch (err) {
    onError(readErrorMessage(err));
  }
}

export interface AppLifecycleStoreAdapter {
  overview: OverviewData | null;
  offline: boolean;
  installPrompt: BeforeInstallPromptEvent | null;
  lastNonFatalError: string;
  applySavedTheme: () => void;
  updateAlertsState: () => void;
  toast: (message: string, kind: ToastKind) => void;
  setAutoRefresh: (ms: number) => void;
  handleOnline: () => void;
  scheduleOverviewBadgeRefresh: () => void;
  refresh: () => Promise<void>;
  applyHashRoute: () => void;
  cleanupTimers: () => void;
}

export function createLifecycleHost(store: AppLifecycleStoreAdapter) {
  return {
    applySavedTheme: () => store.applySavedTheme(),
    updateAlertsState: () => store.updateAlertsState(),
    setOffline: (offline) => {
      store.offline = offline;
    },
    setInstallPrompt: (ev) => {
      store.installPrompt = ev;
    },
    toast: (msg, kind) => store.toast(msg, kind),
    setAutoRefresh: (ms) => store.setAutoRefresh(ms),
    handleOnline: () => store.handleOnline(),
    scheduleOverviewBadgeRefresh: () => store.scheduleOverviewBadgeRefresh(),
    hasOverview: () => Boolean(store.overview),
    refresh: () => {
      void store.refresh();
    },
    applyHashRoute: () => store.applyHashRoute(),
    onNonFatalError: (msg) => {
      store.lastNonFatalError = msg;
    },
    cleanupTimers: () => store.cleanupTimers(),
  } satisfies AppLifecycleHost;
}

export function installAutoRefreshInterval(
  ms: number,
  prevTimer: ReturnType<typeof setInterval> | null,
  onTick: () => void
) {
  if (typeof localStorage !== 'undefined') {
    localStorage.setItem('fleet_refresh_ms', String(ms));
  }

  if (prevTimer) {
    clearInterval(prevTimer);
  }

  if (ms > 0 && typeof window !== 'undefined') {
    return setInterval(onTick, ms);
  }

  return null;
}

export async function triggerInstallPrompt(
  promptEv: BeforeInstallPromptEvent | null,
  onError: (msg: string) => void
) {
  if (!promptEv) {
    return null;
  }

  await promptEv.prompt();

  try {
    await promptEv.userChoice;
  } catch (err) {
    onError(readErrorMessage(err));
  }

  return null;
}

export function clearTimerRefs(
  refreshTimer: ReturnType<typeof setInterval> | null,
  presenceHandle: PresenceHeartbeatHandle | null,
  assistantES: EventSource | null
) {
  if (refreshTimer) {
    clearInterval(refreshTimer);
  }

  presenceHandle?.cleanup();
  assistantES?.close();
}

export function installAppLifecycle(host: AppLifecycleHost) {
  if (typeof window === 'undefined') {
    return () => undefined;
  }

  host.applySavedTheme();
  host.updateAlertsState();
  host.setOffline(typeof navigator !== 'undefined' && !navigator.onLine);

  const darkMedia = getDarkMediaQuery();

  const onDarkChange = () => {
    const saved = localStorage.getItem('fleet_theme');

    if (saved !== 'light' && saved !== 'dark') {
      host.applySavedTheme();
    }
  };

  darkMedia?.addEventListener('change', onDarkChange);

  if ('serviceWorker' in navigator && window.isSecureContext) {
    void registerServiceWorker((msg) => host.onNonFatalError(msg));
  }

  const onBeforeInstall = (ev: Event) => {
    ev.preventDefault();

    if (isBeforeInstallPromptEvent(ev)) {
      host.setInstallPrompt(ev);
    }
  };

  const onAppInstalled = () => {
    host.setInstallPrompt(null);
    host.toast('Fleet installed as app', 'ok');
  };

  window.addEventListener('beforeinstallprompt', onBeforeInstall);
  window.addEventListener('appinstalled', onAppInstalled);

  const savedRefresh = Number.parseInt(localStorage.getItem('fleet_refresh_ms') || '15000', 10);
  host.setAutoRefresh(Number.isNaN(savedRefresh) ? 15_000 : savedRefresh);

  const onOnline = () => host.handleOnline();
  const onOffline = () => host.setOffline(true);
  const onOverviewRefresh = () => host.scheduleOverviewBadgeRefresh();

  const onHashChange = () => {
    if (!host.hasOverview()) {
      host.refresh();
    } else {
      host.applyHashRoute();
    }
  };

  window.addEventListener('online', onOnline);
  window.addEventListener('offline', onOffline);
  window.addEventListener('fleet-overview-refresh', onOverviewRefresh);
  window.addEventListener('hashchange', onHashChange);

  host.refresh();

  return () => {
    darkMedia?.removeEventListener('change', onDarkChange);
    window.removeEventListener('beforeinstallprompt', onBeforeInstall);
    window.removeEventListener('appinstalled', onAppInstalled);
    window.removeEventListener('online', onOnline);
    window.removeEventListener('offline', onOffline);
    window.removeEventListener('fleet-overview-refresh', onOverviewRefresh);
    window.removeEventListener('hashchange', onHashChange);
    host.cleanupTimers();
  };
}
