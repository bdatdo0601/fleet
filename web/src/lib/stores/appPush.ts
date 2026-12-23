import { initUserActivityTracking, isUserActivelyViewing } from '../api';
import { getStringProp, readErrorMessage, readJsonObject } from '../decode';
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
import {
  deletePushSubscriptionById,
  getActiveWebPushSubscription,
  isAlertsPermissionActive,
  isIOSNonStandalone,
  isWebPushSupported,
  listPushSubscriptions,
  type PushSubscriptionView,
  subscribeWebPush,
  syncExistingWebPushSubscription,
  unsubscribeWebPush,
  urlBase64ToUint8Array,
} from './webPush';

export {
  deletePushSubscriptionById,
  getActiveWebPushSubscription,
  isAlertsPermissionActive,
  isIOSNonStandalone,
  isWebPushSupported,
  listPushSubscriptions,
  type PushSubscriptionView,
  subscribeWebPush,
  syncExistingWebPushSubscription,
  unsubscribeWebPush,
  urlBase64ToUint8Array,
};

export interface BrowserAlertOpts {
  alertsActive: boolean;
  webPushSubscribed?: boolean;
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
  overview: OverviewData | null;
  offline: boolean;
  installPrompt: BeforeInstallPromptEvent | null;
  applySavedTheme: () => void;
  updateAlertsState: () => void;
  toast: (message: string, kind: ToastKind) => void;
  setAutoRefresh: (ms: number) => void;
  scheduleOverviewBadgeRefresh: () => void;
  refresh: () => Promise<void>;
  applyHashRoute: () => void;
  navigate: (hash: string) => void;
  cleanupTimers: () => void;
}

export async function toggleBrowserAlertsState(
  currentlyActive: boolean,
  toast: (message: string, kind: ToastKind) => void,
  syncState: () => void,
  setWebPushSubscribed?: (subscribed: boolean) => void
) {
  if (isIOSNonStandalone()) {
    toast('On iOS/iPadOS, add Fleet to your Home Screen first to enable Web Push alerts', 'warn');

    return;
  }

  if (
    typeof window === 'undefined' ||
    !window.isSecureContext ||
    typeof Notification === 'undefined'
  ) {
    toast('Browser notifications require HTTPS (configure `fleet tls`)', 'warn');

    return;
  }

  if (currentlyActive) {
    try {
      await unsubscribeWebPush();
    } catch (err) {
      toast(readErrorMessage(err, 'Failed to unsubscribe push'), 'warn');
    }

    localStorage.setItem('fleet_alerts', '0');
    setWebPushSubscribed?.(false);
    syncState();
    toast('Push & browser alerts muted on this device', 'info');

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

  if (isWebPushSupported()) {
    try {
      const ok = await subscribeWebPush();
      setWebPushSubscribed?.(ok);
      syncState();
      toast('Web Push alerts enabled on this device', 'ok');

      return;
    } catch (err) {
      setWebPushSubscribed?.(false);
      syncState();
      toast(
        `Tab alerts enabled, but Web Push registration failed: ${readErrorMessage(err)}`,
        'warn'
      );

      return;
    }
  }

  setWebPushSubscribed?.(false);
  syncState();
  toast('Browser tab alerts enabled', 'ok');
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
  if (
    typeof document === 'undefined' ||
    !document.hidden ||
    !opts.alertsActive ||
    opts.webPushSubscribed
  ) {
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

export function installAppLifecycle(host: AppLifecycleHost) {
  if (typeof window === 'undefined') {
    return () => undefined;
  }

  host.applySavedTheme();
  host.updateAlertsState();
  host.offline = typeof navigator !== 'undefined' && !navigator.onLine;

  const darkMedia = getDarkMediaQuery();

  const onDarkChange = () => {
    const saved = localStorage.getItem('fleet_theme');

    if (saved !== 'light' && saved !== 'dark') {
      host.applySavedTheme();
    }
  };

  darkMedia?.addEventListener('change', onDarkChange);

  const onBeforeInstall = (ev: Event) => {
    ev.preventDefault();

    if (isBeforeInstallPromptEvent(ev)) {
      host.installPrompt = ev;
    }
  };

  const onAppInstalled = () => {
    host.installPrompt = null;
    host.toast('Fleet installed as app', 'ok');
  };

  const onSwMessage = (ev: MessageEvent) => {
    const data = readJsonObject(ev.data);

    if (data && getStringProp(data, 'type') === 'fleet-push-navigate') {
      const url = getStringProp(data, 'url');
      const hashIdx = url.indexOf('#');

      if (hashIdx >= 0) {
        host.navigate(url.slice(hashIdx));
      }
    }
  };

  window.addEventListener('beforeinstallprompt', onBeforeInstall);
  window.addEventListener('appinstalled', onAppInstalled);

  const swContainer = typeof navigator !== 'undefined' ? navigator.serviceWorker : undefined;
  swContainer?.addEventListener('message', onSwMessage);

  const savedRefresh = Number.parseInt(localStorage.getItem('fleet_refresh_ms') || '15000', 10);
  host.setAutoRefresh(Number.isNaN(savedRefresh) ? 15_000 : savedRefresh);

  const onOffline = () => {
    host.offline = true;
  };

  const onOverviewRefresh = () => host.scheduleOverviewBadgeRefresh();

  const onHashChange = () => {
    if (!host.overview) {
      void host.refresh();
    } else {
      host.applyHashRoute();
    }
  };

  window.addEventListener('offline', onOffline);
  window.addEventListener('fleet-overview-refresh', onOverviewRefresh);
  window.addEventListener('hashchange', onHashChange);

  void host.refresh();
  void syncExistingWebPushSubscription();

  return () => {
    darkMedia?.removeEventListener('change', onDarkChange);
    window.removeEventListener('beforeinstallprompt', onBeforeInstall);
    window.removeEventListener('appinstalled', onAppInstalled);
    swContainer?.removeEventListener('message', onSwMessage);
    window.removeEventListener('offline', onOffline);
    window.removeEventListener('fleet-overview-refresh', onOverviewRefresh);
    window.removeEventListener('hashchange', onHashChange);
    host.cleanupTimers();
  };
}
