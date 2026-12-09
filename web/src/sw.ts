/// <reference lib="webworker" />
declare const self: ServiceWorkerGlobalScope & {
  __WB_MANIFEST: (string | { url: string; revision?: string | null })[];
};

const CACHE_NAME = 'fleet-console-v50';

function isStringEntry(entry: string | { url: string; revision?: string | null }): entry is string {
  return typeof entry === 'string';
}

function readManifestEntryUrl(entry: string | { url: string; revision?: string | null }) {
  const url = isStringEntry(entry) ? entry : entry.url;

  return url.startsWith('/') ? url : `/${url}`;
}

const MANIFEST_URLS = self.__WB_MANIFEST.map(readManifestEntryUrl);

const APP_SHELL = Array.from(
  new Set(['/', '/manifest.webmanifest', '/favicon.ico', '/apple-touch-icon.png', ...MANIFEST_URLS])
);

self.addEventListener('install', (event: ExtendableEvent) => {
  event.waitUntil(
    caches
      .open(CACHE_NAME)
      .then((cache) => cache.addAll(APP_SHELL))
      .then(() => self.skipWaiting())
  );
});

self.addEventListener('activate', (event: ExtendableEvent) => {
  event.waitUntil(
    caches
      .keys()
      .then((keys) =>
        Promise.all(keys.filter((k) => k !== CACHE_NAME).map((k) => caches.delete(k)))
      )
      .then(() => self.clients.claim())
  );
});

async function writeCacheEntry(req: Request, copy: Response) {
  try {
    const cache = await caches.open(CACHE_NAME);
    await cache.put(req, copy);
  } catch {
    return;
  }
}

async function handleAppShellFetch(event: FetchEvent, req: Request, url: URL) {
  try {
    const resp = await fetch(req);

    if (resp.ok) {
      const copy = resp.clone();
      event.waitUntil(writeCacheEntry(req, copy));
    }

    return resp;
  } catch {
    const cached = await caches.match(req);

    if (cached) {
      return cached;
    }

    if (req.mode === 'navigate' && url.pathname !== '/assistant-widget') {
      const shell = await caches.match('/');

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

self.addEventListener('fetch', (event: FetchEvent) => {
  const req = event.request;

  if (req.method !== 'GET') {
    return;
  }

  const url = new URL(req.url);

  if (url.origin !== self.location.origin) {
    return;
  }

  if (
    url.pathname === '/v1/assistant/stream' ||
    (req.headers.get('accept') || '').includes('text/event-stream')
  ) {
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

  event.respondWith(handleAppShellFetch(event, req, url));
});
