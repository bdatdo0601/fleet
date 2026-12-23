/// <reference lib="webworker" />

import { getStringProp, readJsonObject, safeParseJsonObject } from './lib/decode';

export type ManifestObjectEntry = { url: string; revision?: string | null };

export type ManifestEntry = string | ManifestObjectEntry;

export interface SwExtendableEvent {
  waitUntil: (promise: Promise<void>) => void;
}

export interface SwFetchEvent extends SwExtendableEvent {
  request: Request;
  respondWith: (response: Response | PromiseLike<Response>) => void;
}

export interface SwPushData {
  text: () => string;
}

export interface SwPushEvent extends SwExtendableEvent {
  data?: SwPushData | null;
}

export interface SwPushNotificationData {
  url: string;
  channel_id: string;
  topic_id: string;
  approval_id: string;
}

export interface SwPushNavigateMessage {
  type: 'fleet-push-navigate';
  url: string;
}

export interface SwNotificationLike {
  data?: SwPushNotificationData | null;
  close: () => void;
}

export interface SwNotificationClickEvent extends SwExtendableEvent {
  notification: SwNotificationLike;
}

export interface SwWindowClientLike {
  url: string;
  focus: () => Promise<void>;
  postMessage: (message: SwPushNavigateMessage) => void;
}

export interface SwPushRuntime {
  origin: string;
  showNotification: (title: string, options: NotificationOptions) => Promise<void>;
  matchAllClients: () => Promise<readonly SwWindowClientLike[]>;
  openWindow: (url: string) => Promise<void>;
}

function readPushPayload(data: SwPushData | null | undefined) {
  const fallback = {
    title: 'Fleet Assistant',
    body: '',
    tag: 'fleet-general',
    url: '/#chat/general',
    channelId: 'general',
    topicId: '',
    approvalId: '',
  };

  if (!data) {
    return fallback;
  }

  let rawText: string;

  try {
    rawText = data.text().trim();
  } catch {
    return fallback;
  }

  if (!rawText) {
    return fallback;
  }

  const rec = safeParseJsonObject(rawText);

  if (!rec) {
    return { ...fallback, body: rawText };
  }

  const rawUrl = getStringProp(rec, 'url') || fallback.url;
  const safeUrl = rawUrl.startsWith('/') ? rawUrl : fallback.url;

  return {
    title: getStringProp(rec, 'title') || fallback.title,
    body: getStringProp(rec, 'body'),
    tag: getStringProp(rec, 'tag') || fallback.tag,
    url: safeUrl,
    channelId: getStringProp(rec, 'channel_id') || fallback.channelId,
    topicId: getStringProp(rec, 'topic_id'),
    approvalId: getStringProp(rec, 'approval_id'),
  };
}

function resolveNotificationTargetUrl(data: SwNotificationLike['data']) {
  const rec = readJsonObject(data);
  const raw = rec ? getStringProp(rec, 'url') : '';

  return raw.startsWith('/') ? raw : '/#chat/general';
}

declare const self: ServiceWorkerGlobalScope & {
  __WB_MANIFEST?: ManifestEntry[];
};

const CACHE_PREFIX = 'fleet-console-';
const HASHED_ASSET_RE = /^\/assets\/.+-[A-Za-z0-9_-]{8,}\.[a-z0-9]+$/i;

function isStringEntry(entry: ManifestEntry): entry is string {
  return typeof entry === 'string';
}

export function readManifestEntryUrl(entry: ManifestEntry) {
  const url = isStringEntry(entry) ? entry : entry.url;

  if (url === 'index.html' || url === '/index.html') {
    return '/';
  }

  return url.startsWith('/') ? url : `/${url}`;
}

function readManifestEntryRevision(entry: ManifestEntry) {
  if (isStringEntry(entry)) {
    return '';
  }

  return entry.revision ?? '';
}

function isImmutableManifestEntry(entry: ManifestEntry) {
  return !isStringEntry(entry) && entry.revision === null;
}

function hashFnv1a64Hex(input: string) {
  let h1 = 0x81_1c_9d_c5;
  let h2 = 0x81_1c_9d_c5 ^ 0x9e_37_79_b9;

  for (let i = 0; i < input.length; i += 1) {
    const code = input.charCodeAt(i);
    h1 ^= code;
    h1 = Math.imul(h1, 0x01_00_01_93);
    h2 ^= code + i;
    h2 = Math.imul(h2, 0x01_00_01_93);
  }

  return (h1 >>> 0).toString(16).padStart(8, '0') + (h2 >>> 0).toString(16).padStart(8, '0');
}

export function deriveSwCacheName(entries: readonly ManifestEntry[]) {
  if (entries.length === 0) {
    return `${CACHE_PREFIX}dev`;
  }

  const normalized = entries
    .map((entry) => `${readManifestEntryUrl(entry)}@${readManifestEntryRevision(entry)}`)
    .sort()
    .join('\n');

  return `${CACHE_PREFIX}${hashFnv1a64Hex(normalized)}`;
}

export function buildAppShellUrls(entries: readonly ManifestEntry[]) {
  return Array.from(
    new Set([
      '/',
      '/manifest.webmanifest',
      '/favicon.ico',
      '/apple-touch-icon.png',
      ...entries.map(readManifestEntryUrl),
    ])
  );
}

export function buildImmutableAssetSet(entries: readonly ManifestEntry[]) {
  const set = new Set<string>();

  for (const entry of entries) {
    const url = readManifestEntryUrl(entry);

    if (url.startsWith('/assets/') && isImmutableManifestEntry(entry)) {
      set.add(url);
    }
  }

  return set;
}

export function isImmutableHashedAsset(
  pathname: string,
  entries: readonly ManifestEntry[],
  immutableUrls = buildImmutableAssetSet(entries)
) {
  if (!pathname.startsWith('/assets/')) {
    return false;
  }

  if (immutableUrls.has(pathname)) {
    return true;
  }

  const knownRevisioned = entries.some(
    (entry) => readManifestEntryUrl(entry) === pathname && !isImmutableManifestEntry(entry)
  );

  if (knownRevisioned) {
    return false;
  }

  return HASHED_ASSET_RE.test(pathname);
}

async function writeCacheEntry(cacheName: string, req: Request, copy: Response) {
  try {
    const cache = await caches.open(cacheName);
    await cache.put(req, copy);
  } catch {
    return;
  }
}

export async function handleImmutableAssetFetch(
  event: SwFetchEvent,
  req: Request,
  cacheName: string
) {
  const cache = await caches.open(cacheName);
  const cached = await cache.match(req);

  if (cached) {
    return cached;
  }

  try {
    const resp = await fetch(req);

    if (
      isCacheableAppShellResponse(resp) &&
      !(resp.headers.get('content-type') || '').toLowerCase().includes('text/html')
    ) {
      const copy = resp.clone();
      event.waitUntil(writeCacheEntry(cacheName, req, copy));
    }

    return resp;
  } catch {
    return new Response('Offline', {
      status: 503,
      headers: { 'Content-Type': 'text/plain; charset=utf-8' },
    });
  }
}

export function isCacheableAppShellResponse(resp: Response) {
  if (!resp.ok || resp.redirected) {
    return false;
  }

  const cc = (resp.headers.get('cache-control') || '').toLowerCase();

  if (cc.includes('no-store') || cc.includes('private')) {
    return false;
  }

  if (resp.headers.has('set-cookie')) {
    return false;
  }

  return true;
}

function isHTMLContentType(resp: Response) {
  return (resp.headers.get('content-type') || '').toLowerCase().includes('text/html');
}

function shouldCacheAppShellResponse(url: URL, resp: Response, appShellSet?: ReadonlySet<string>) {
  const allowedPath =
    !appShellSet ||
    url.pathname === '/' ||
    appShellSet.has(url.pathname) ||
    url.pathname.startsWith('/assets/');

  if (!(allowedPath && isCacheableAppShellResponse(resp))) {
    return false;
  }

  return !(url.pathname.startsWith('/assets/') && isHTMLContentType(resp));
}

export async function handleAppShellFetch(
  event: SwFetchEvent,
  req: Request,
  url: URL,
  cacheName: string,
  appShellSet?: ReadonlySet<string>
) {
  try {
    const resp = await fetch(req);

    if (shouldCacheAppShellResponse(url, resp, appShellSet)) {
      const copy = resp.clone();
      event.waitUntil(writeCacheEntry(cacheName, req, copy));
    }

    return resp;
  } catch {
    const cache = await caches.open(cacheName);
    const cached = (await cache.match(req)) || (await caches.match(req));

    if (cached) {
      return cached;
    }

    if (req.mode === 'navigate' && url.pathname !== '/assistant-widget') {
      const shell = (await cache.match('/')) || (await caches.match('/'));

      if (shell) {
        return shell;
      }
    }

    return new Response('Offline', {
      status: 503,
      headers: { 'Content-Type': 'text/plain; charset=utf-8' },
    });
  }
}

function useNetworkOnly(req: Request, url: URL, origin: string) {
  return (
    url.origin !== origin ||
    (url.pathname === '/' && req.cache === 'no-store') ||
    url.pathname.startsWith('/_fleet/') ||
    url.pathname.startsWith('/auth/') ||
    url.pathname === '/assistant-widget' ||
    url.pathname.startsWith('/assistant-widget/') ||
    url.pathname === '/v1/assistant/stream' ||
    (req.headers.get('accept') || '').includes('text/event-stream')
  );
}

export function createSwHandlers(
  entries: readonly ManifestEntry[],
  origin: string,
  pushRuntime?: SwPushRuntime
) {
  const cacheName = deriveSwCacheName(entries);
  const appShell = buildAppShellUrls(entries);
  const appShellSet = new Set(appShell);
  const immutableUrls = buildImmutableAssetSet(entries);

  return {
    cacheName,
    appShell,
    onInstall: (event: SwExtendableEvent, skipWaiting: () => Promise<void>) => {
      event.waitUntil(
        caches
          .open(cacheName)
          .then((cache) => cache.addAll(appShell))
          .then(() => skipWaiting())
      );
    },
    onActivate: (event: SwExtendableEvent, claimClients: () => Promise<void>) => {
      event.waitUntil(
        caches
          .keys()
          .then((keys) =>
            Promise.all(
              keys
                .filter((k) => k.startsWith(CACHE_PREFIX) && k !== cacheName)
                .map((k) => caches.delete(k))
            )
          )
          .then(() => claimClients())
      );
    },
    onFetch: (event: SwFetchEvent) => {
      const req = event.request;

      if (req.method !== 'GET') {
        return;
      }

      const url = new URL(req.url);

      if (useNetworkOnly(req, url, origin)) {
        return;
      }

      if (url.pathname.startsWith('/v1/')) {
        event.respondWith(
          fetch(req).catch(
            () =>
              new Response(JSON.stringify({ error: 'Offline: unable to reach fleet lighthouse' }), {
                status: 503,
                headers: { 'Content-Type': 'application/json; charset=utf-8' },
              })
          )
        );

        return;
      }

      if (isImmutableHashedAsset(url.pathname, entries, immutableUrls)) {
        event.respondWith(handleImmutableAssetFetch(event, req, cacheName));

        return;
      }

      event.respondWith(handleAppShellFetch(event, req, url, cacheName, appShellSet));
    },
    onPush: (event: SwPushEvent) => {
      if (!pushRuntime) {
        return;
      }

      const payload = readPushPayload(event.data);

      event.waitUntil(
        pushRuntime.showNotification(payload.title, {
          body: payload.body,
          tag: payload.tag,
          icon: '/assets/icon-192.png',
          badge: '/assets/icon-192.png',
          data: {
            url: payload.url,
            channel_id: payload.channelId,
            topic_id: payload.topicId,
            approval_id: payload.approvalId,
          },
        })
      );
    },
    onNotificationClick: (event: SwNotificationClickEvent) => {
      event.notification.close();

      if (!pushRuntime) {
        return;
      }

      const targetUrl = resolveNotificationTargetUrl(event.notification.data);

      event.waitUntil(
        pushRuntime.matchAllClients().then(async (clientList) => {
          const sameOrigin = clientList.find((c) => {
            try {
              return new URL(c.url).origin === pushRuntime.origin;
            } catch {
              return false;
            }
          });

          if (sameOrigin) {
            await sameOrigin.focus();
            sameOrigin.postMessage({ type: 'fleet-push-navigate', url: targetUrl });

            return;
          }

          await pushRuntime.openWindow(targetUrl);
        })
      );
    },
  };
}

if ('skipWaiting' in self) {
  const rawManifest = self.__WB_MANIFEST;
  const manifest: readonly ManifestEntry[] = Array.isArray(rawManifest) ? rawManifest : [];

  const handlers = createSwHandlers(manifest, self.location.origin, {
    origin: self.location.origin,
    showNotification: (title, options) => self.registration.showNotification(title, options),
    matchAllClients: async () => {
      const list = await self.clients.matchAll({ type: 'window', includeUncontrolled: true });

      return list.map((c) => ({
        url: c.url,
        focus: async () => {
          await c.focus();
        },
        postMessage: (message: SwPushNavigateMessage) => c.postMessage(message),
      }));
    },
    openWindow: async (url) => {
      await self.clients.openWindow(url);
    },
  });

  self.addEventListener('install', (event: ExtendableEvent) => {
    handlers.onInstall(event, () => self.skipWaiting());
  });

  self.addEventListener('activate', (event: ExtendableEvent) => {
    handlers.onActivate(event, () => self.clients.claim());
  });

  self.addEventListener('fetch', (event: FetchEvent) => {
    handlers.onFetch(event);
  });

  self.addEventListener('push', (event: PushEvent) => {
    handlers.onPush(event);
  });

  self.addEventListener('notificationclick', (event: NotificationEvent) => {
    handlers.onNotificationClick(event);
  });
}
