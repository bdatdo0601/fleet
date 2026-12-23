import { api } from '../api';

export interface PushSubscriptionView {
  id: string;
  endpoint_host: string;
  label?: string;
  device_name?: string;
  user_agent?: string;
  created_at: string;
  updated_at: string;
  last_success_at?: string;
  last_error?: string;
}

export function urlBase64ToUint8Array(base64String: string) {
  const clean = base64String.trim();
  const padLen = (4 - (clean.length % 4)) % 4;
  const padded = (clean + '='.repeat(padLen)).replace(/-/g, '+').replace(/_/g, '/');
  const raw = atob(padded);
  const out = new Uint8Array(raw.length);

  for (let i = 0; i < raw.length; i += 1) {
    out[i] = raw.charCodeAt(i);
  }

  return out;
}

export function isWebPushSupported() {
  return (
    typeof window !== 'undefined' &&
    window.isSecureContext &&
    'serviceWorker' in navigator &&
    'PushManager' in window &&
    typeof Notification !== 'undefined'
  );
}

function hasNavigatorStandalone(nav: Navigator): nav is Navigator & { standalone?: boolean } {
  return 'standalone' in nav;
}

export function isIOSNonStandaloneEnv(
  userAgent: string,
  maxTouchPoints: number,
  standaloneMedia: boolean,
  standaloneNav: boolean
) {
  const isIOS =
    /iPad|iPhone|iPod/.test(userAgent) || (userAgent.includes('Macintosh') && maxTouchPoints > 1);

  if (!isIOS) {
    return false;
  }

  return !(standaloneMedia || standaloneNav);
}

function readStandaloneMedia() {
  try {
    return window.matchMedia('(display-mode: standalone)').matches;
  } catch {
    return false;
  }
}

export function isIOSNonStandalone() {
  if (typeof window === 'undefined' || typeof navigator === 'undefined') {
    return false;
  }

  const ua = navigator.userAgent || '';
  const standaloneMedia = readStandaloneMedia();
  const standaloneNav = hasNavigatorStandalone(navigator) && navigator.standalone === true;

  return isIOSNonStandaloneEnv(ua, navigator.maxTouchPoints, standaloneMedia, standaloneNav);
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

async function getSwRegistration() {
  const existing = await navigator.serviceWorker.getRegistration();

  if (existing) {
    return existing;
  }

  return navigator.serviceWorker.register('/sw.js', { updateViaCache: 'none' });
}

export async function getActiveWebPushSubscription() {
  if (!isWebPushSupported()) {
    return null;
  }

  try {
    const reg = await navigator.serviceWorker.getRegistration();

    if (!reg) {
      return null;
    }

    return await reg.pushManager.getSubscription();
  } catch {
    return null;
  }
}

export type PushSubscriptionLike = Pick<
  PushSubscription,
  'endpoint' | 'options' | 'toJSON' | 'unsubscribe'
>;

export interface PushManagerLike {
  getSubscription: () => Promise<PushSubscriptionLike | null>;
  subscribe: (options?: PushSubscriptionOptionsInit) => Promise<PushSubscriptionLike>;
}

async function postPushSubscription(sub: PushSubscriptionLike, label?: string) {
  const json = sub.toJSON();

  await api('POST', '/v1/assistant/push/subscriptions', {
    endpoint: json.endpoint || sub.endpoint,
    keys: json.keys || {},
    label: label || '',
  });
}

export function hasMatchingVapidKey(a: ArrayBuffer | null | undefined, b: Uint8Array) {
  if (!a) {
    return false;
  }

  const view = new Uint8Array(a);

  if (view.length !== b.length) {
    return false;
  }

  for (let i = 0; i < view.length; i += 1) {
    if (view[i] !== b[i]) {
      return false;
    }
  }

  return true;
}

export async function subscribeWebPushWithManager(pushManager: PushManagerLike, label?: string) {
  const { public_key: publicKey } = await api<{ public_key: string }>(
    'GET',
    '/v1/assistant/push/vapid-public-key'
  );

  if (!publicKey) {
    throw new Error('Server returned empty VAPID public key');
  }

  const keyBytes = urlBase64ToUint8Array(publicKey);
  let sub = await pushManager.getSubscription();

  if (sub && !hasMatchingVapidKey(sub.options.applicationServerKey, keyBytes)) {
    try {
      await api('DELETE', '/v1/assistant/push/subscriptions', { endpoint: sub.endpoint });
    } catch {
      void 0;
    }

    await sub.unsubscribe();
    sub = null;
  }

  if (!sub) {
    sub = await pushManager.subscribe({
      userVisibleOnly: true,
      applicationServerKey: keyBytes,
    });
  }

  await postPushSubscription(sub, label);

  return true;
}

export async function subscribeWebPush(label?: string) {
  if (!isWebPushSupported()) {
    return false;
  }

  const reg = await getSwRegistration();
  await navigator.serviceWorker.ready;

  return subscribeWebPushWithManager(reg.pushManager, label);
}

export async function unsubscribeWebPushWithManager(
  pushManager: Pick<PushManagerLike, 'getSubscription'>
) {
  const sub = await pushManager.getSubscription();

  if (!sub) {
    return false;
  }

  try {
    await api('DELETE', '/v1/assistant/push/subscriptions', { endpoint: sub.endpoint });
  } catch {
    void 0;
  }

  await sub.unsubscribe();

  return true;
}

export async function unsubscribeWebPush() {
  if (!isWebPushSupported()) {
    return false;
  }

  const reg = await navigator.serviceWorker.getRegistration();

  if (!reg) {
    return false;
  }

  return unsubscribeWebPushWithManager(reg.pushManager);
}

export async function syncExistingWebPushSubscription() {
  if (!(isAlertsPermissionActive() && isWebPushSupported())) {
    return false;
  }

  try {
    const sub = await getActiveWebPushSubscription();

    if (!sub) {
      return false;
    }

    await postPushSubscription(sub);

    return true;
  } catch {
    return false;
  }
}

export function listPushSubscriptions() {
  return api<{
    enabled: boolean;
    vapid_public_key: string;
    subscriptions: PushSubscriptionView[];
  }>('GET', '/v1/assistant/push/subscriptions');
}

export async function deletePushSubscriptionById(id: string) {
  await api('DELETE', `/v1/assistant/push/subscriptions/${encodeURIComponent(id)}`);
}
