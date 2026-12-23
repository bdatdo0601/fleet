import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import {
  createSwHandlers,
  deriveSwCacheName,
  isImmutableHashedAsset,
  type ManifestEntry,
  type SwExtendableEvent,
  type SwFetchEvent,
} from './sw';
import { setupFleetTestServer, testServer } from './test-server.test-utils';

setupFleetTestServer();

function createMockCacheStorage(initialEntries: Record<string, Record<string, Response>> = {}) {
  const stores = new Map<string, Map<string, Response>>();

  for (const [name, entries] of Object.entries(initialEntries)) {
    const store = new Map<string, Response>();

    for (const [key, resp] of Object.entries(entries)) {
      store.set(key, resp);
    }

    stores.set(name, store);
  }

  const getUrlKey = (req: RequestInfo | URL) => {
    if (req instanceof Request) {
      return new URL(req.url).pathname;
    }

    if (req instanceof URL) {
      return req.pathname;
    }

    return req.startsWith('http') ? new URL(req).pathname : req;
  };

  const open = (name: string) => {
    let store = stores.get(name);

    if (!store) {
      store = new Map<string, Response>();
      stores.set(name, store);
    }

    const cache: Pick<Cache, 'match' | 'put' | 'addAll'> = {
      match: (req) => Promise.resolve(store.get(getUrlKey(req))?.clone()),
      put: (req, resp) => {
        store.set(getUrlKey(req), resp);

        return Promise.resolve();
      },
      addAll: (urls) => {
        for (const u of urls) {
          store.set(getUrlKey(u), new Response(`cached:${getUrlKey(u)}`, { status: 200 }));
        }

        return Promise.resolve();
      },
    };

    // WARNING: Mock Cache implements all Cache methods invoked by sw.ts in tests.
    return Promise.resolve(cache as Cache);
  };

  const storage: Pick<CacheStorage, 'open' | 'keys' | 'delete' | 'match'> = {
    open,
    keys: () => Promise.resolve(Array.from(stores.keys())),
    delete: (name) => Promise.resolve(stores.delete(name)),
    match: (req) => {
      const key = getUrlKey(req);

      for (const store of stores.values()) {
        const hit = store.get(key);

        if (hit) {
          return Promise.resolve(hit.clone());
        }
      }

      return Promise.resolve(undefined);
    },
  };

  return { storage, stores };
}

function makeExtendableHarness() {
  const pending: Promise<void>[] = [];

  const event: SwExtendableEvent = {
    waitUntil: (promise) => {
      pending.push(promise);
    },
  };

  return {
    event,
    flush: async () => {
      await Promise.all(pending);
    },
  };
}

function makeFetchHarness(url: string, opts: { headers?: Record<string, string> } = {}) {
  const pending: Promise<void>[] = [];
  let responded: Response | PromiseLike<Response> | null = null;
  const req = new Request(url, { method: 'GET', headers: opts.headers });

  const event: SwFetchEvent = {
    request: req,
    waitUntil: (promise) => {
      pending.push(promise);
    },
    respondWith: (resp) => {
      responded = resp;
    },
  };

  return {
    event,
    getResponse: async () => {
      const resolved = responded ? await responded : null;
      await Promise.all(pending);

      return resolved;
    },
  };
}

const originalCaches = globalThis.caches;

afterEach(() => {
  Object.defineProperty(globalThis, 'caches', { configurable: true, value: originalCaches });
});

describe('service worker cache versioning and fetch routing', () => {
  const manifest: ManifestEntry[] = [
    { url: 'index.html', revision: 'rev-html-1' },
    { url: 'manifest.webmanifest', revision: 'rev-manifest-1' },
    { url: 'assets/index-BK319mbR.js', revision: null },
    { url: 'assets/style-vEwshcQV.css', revision: null },
    { url: 'assets/icon-192.png', revision: 'rev-icon-1' },
  ];

  it('precaches the served root once and leaves build probes to the network', () => {
    const handlers = createSwHandlers(manifest, 'https://fleet.test');

    expect(handlers.appShell.filter((url) => url === '/')).toHaveLength(1);
    expect(handlers.appShell).not.toContain('/index.html');
    handlers.onFetch({
      request: new Request('https://fleet.test/', { cache: 'no-store' }),
      waitUntil: () => {
        throw new Error('unexpected cache write');
      },
      respondWith: () => {
        throw new Error('unexpected offline fallback');
      },
    });
  });

  it('derives deterministic cache names from __WB_MANIFEST URLs and revisions', () => {
    const c1 = deriveSwCacheName(manifest);
    const c2 = deriveSwCacheName([...manifest].reverse());

    const c3 = deriveSwCacheName([
      { url: 'index.html', revision: 'rev-html-2' },
      ...manifest.slice(1),
    ]);

    expect(c1).toMatch(/^fleet-console-[0-9a-f]{16}$/);
    expect(c1).toBe(c2);
    expect(c1).not.toBe(c3);
    expect(deriveSwCacheName([])).toBe('fleet-console-dev');
  });

  it('identifies immutable hashed /assets/* vs revisioned static assets', () => {
    expect(isImmutableHashedAsset('/assets/index-BK319mbR.js', manifest)).toBe(true);
    expect(isImmutableHashedAsset('/assets/chunk-AbCdEf12.js', manifest)).toBe(true);
    expect(isImmutableHashedAsset('/assets/icon-192.png', manifest)).toBe(false);
    expect(isImmutableHashedAsset('/index.html', manifest)).toBe(false);
  });

  it('cleans obsolete caches on activate and serves immutable /assets/* cache-first', async () => {
    const currentCache = deriveSwCacheName(manifest);

    const { storage, stores } = createMockCacheStorage({
      'fleet-console-stale-1': { '/': new Response('old shell', { status: 200 }) },
      [currentCache]: {
        '/assets/index-BK319mbR.js': new Response('console.log("cached bundle")', {
          status: 200,
        }),
        '/assets/icon-192.png': new Response('cached-icon', { status: 200 }),
        '/': new Response('<html>cached shell</html>', { status: 200 }),
      },
    });

    Object.defineProperty(globalThis, 'caches', { configurable: true, value: storage });

    let assetNetHits = 0;
    let iconNetHits = 0;

    testServer.use(
      http.get('https://fleet.test/assets/index-BK319mbR.js', () => {
        assetNetHits += 1;

        return new Response('console.log("fresh bundle")', { status: 200 });
      }),
      http.get('https://fleet.test/assets/icon-192.png', () => {
        iconNetHits += 1;

        return new Response('fresh-icon', { status: 200 });
      }),
      http.get('https://fleet.test/v1/overview', () => HttpResponse.error())
    );

    const sw = createSwHandlers(manifest, 'https://fleet.test');
    const act = makeExtendableHarness();
    let claimed = false;

    sw.onActivate(act.event, () => {
      claimed = true;

      return Promise.resolve();
    });

    await act.flush();
    expect(claimed).toBe(true);
    expect(Array.from(stores.keys())).toEqual([currentCache]);

    const assetEv = makeFetchHarness('https://fleet.test/assets/index-BK319mbR.js');
    sw.onFetch(assetEv.event);
    const assetResp = await assetEv.getResponse();
    expect(await assetResp?.text()).toBe('console.log("cached bundle")');
    expect(assetNetHits).toBe(0);

    const iconEv = makeFetchHarness('https://fleet.test/assets/icon-192.png');
    sw.onFetch(iconEv.event);
    const iconResp = await iconEv.getResponse();
    expect(await iconResp?.text()).toBe('fresh-icon');
    expect(iconNetHits).toBe(1);

    const apiEv = makeFetchHarness('https://fleet.test/v1/overview');
    sw.onFetch(apiEv.event);
    const apiResp = await apiEv.getResponse();
    expect(apiResp?.status).toBe(503);
    expect(await apiResp?.json()).toEqual({ error: 'Offline: unable to reach fleet lighthouse' });
  });

  it('bypasses /_fleet/ and /assistant-widget, respects no-store/redirects/allowlist, and scopes cache pruning', async () => {
    const currentCache = deriveSwCacheName(manifest);

    const { storage, stores } = createMockCacheStorage({
      'fleet-console-stale-2': { '/': new Response('old', { status: 200 }) },
      'other-app-cache': { '/data': new Response('keep', { status: 200 }) },
    });

    Object.defineProperty(globalThis, 'caches', { configurable: true, value: storage });

    testServer.use(
      http.get(
        'https://fleet.test/index.html',
        () =>
          new Response('<html>no-store</html>', {
            status: 200,
            headers: { 'Cache-Control': 'no-store' },
          })
      ),
      http.get(
        'https://fleet.test/some-dynamic-page',
        () => new Response('dynamic', { status: 200 })
      ),
      http.get('https://fleet.test/manifest.webmanifest', () =>
        Response.redirect('https://fleet.test/other', 302)
      ),
      http.get('https://fleet.test/other', () => new Response('redirected target', { status: 200 }))
    );

    const sw = createSwHandlers(manifest, 'https://fleet.test');
    const act = makeExtendableHarness();
    sw.onActivate(act.event, () => Promise.resolve());
    await act.flush();
    expect(Array.from(stores.keys())).toEqual(['other-app-cache']);

    for (const url of [
      'https://fleet.test/_fleet/auth/login',
      'https://fleet.test/_fleet/auth/callback?code=abc&state=xyz',
      'https://fleet.test/_fleet/auth/status',
      'https://fleet.test/auth/cli-approve',
      'https://fleet.test/assistant-widget',
      'https://fleet.test/assistant-widget/frame',
    ]) {
      const ev = makeFetchHarness(url);
      sw.onFetch(ev.event);
      expect(await ev.getResponse()).toBeNull();
    }

    const noStoreEv = makeFetchHarness('https://fleet.test/index.html');
    sw.onFetch(noStoreEv.event);
    await noStoreEv.getResponse();

    const dynEv = makeFetchHarness('https://fleet.test/some-dynamic-page');
    sw.onFetch(dynEv.event);
    await dynEv.getResponse();

    const redirEv = makeFetchHarness('https://fleet.test/manifest.webmanifest');
    sw.onFetch(redirEv.event);
    await redirEv.getResponse();

    const currentStore = stores.get(currentCache);
    expect(currentStore?.has('/index.html') ?? false).toBe(false);
    expect(currentStore?.has('/some-dynamic-page') ?? false).toBe(false);
    expect(currentStore?.has('/manifest.webmanifest') ?? false).toBe(false);
  });

  it('does not cache redirected or text/html responses for immutable assets', async () => {
    const manifest: ManifestEntry[] = [
      { url: 'assets/app-abc12345.js', revision: '1' },
      { url: 'assets/vendor-def67890.js', revision: '1' },
    ];

    const currentCache = deriveSwCacheName(manifest);

    const { storage, stores } = createMockCacheStorage();
    Object.defineProperty(globalThis, 'caches', { value: storage, configurable: true });

    testServer.use(
      http.get(
        'https://fleet.test/assets/app-abc12345.js',
        () =>
          new HttpResponse('<html>login</html>', {
            status: 200,
            headers: { 'Content-Type': 'text/html; charset=utf-8' },
          })
      ),
      http.get(
        'https://fleet.test/assets/vendor-def67890.js',
        () =>
          new HttpResponse('console.log(1)', {
            status: 200,
            headers: { 'Content-Type': 'application/javascript', 'Cache-Control': 'no-store' },
          })
      )
    );

    const sw = createSwHandlers(manifest, 'https://fleet.test');

    const htmlEv = makeFetchHarness('https://fleet.test/assets/app-abc12345.js');
    sw.onFetch(htmlEv.event);
    await htmlEv.getResponse();

    const noStoreEv = makeFetchHarness('https://fleet.test/assets/vendor-def67890.js');
    sw.onFetch(noStoreEv.event);
    await noStoreEv.getResponse();

    const store = stores.get(currentCache);
    expect(store?.has('/assets/app-abc12345.js') ?? false).toBe(false);
    expect(store?.has('/assets/vendor-def67890.js') ?? false).toBe(false);
  });

  it('displays Web Push notifications and handles notification clicks', async () => {
    const shown: { title: string; options: NotificationOptions }[] = [];
    const opened: string[] = [];
    const focused: string[] = [];
    const posted: { url: string; msg: { type: string; url: string } }[] = [];

    let clientsList: {
      url: string;
      focus: () => Promise<void>;
      postMessage: (msg: { type: string; url: string }) => void;
    }[] = [];

    const sw = createSwHandlers(manifest, 'https://fleet.test', {
      origin: 'https://fleet.test',
      showNotification: (title, options) => {
        shown.push({ title, options });

        return Promise.resolve();
      },
      matchAllClients: () => Promise.resolve(clientsList),
      openWindow: (url) => {
        opened.push(url);

        return Promise.resolve();
      },
    });

    const jsonPush = makeExtendableHarness();
    sw.onPush({
      ...jsonPush.event,
      data: {
        text: () =>
          JSON.stringify({
            title: 'Approval needed',
            body: 'Run deploy script',
            tag: 'approval:apr-1',
            url: '/#chat/work?topic=t1',
            channel_id: 'work',
            topic_id: 't1',
            approval_id: 'apr-1',
          }),
      },
    });
    await jsonPush.flush();

    expect(shown[0]?.title).toBe('Approval needed');
    expect(shown[0]?.options.body).toBe('Run deploy script');
    expect(shown[0]?.options.tag).toBe('approval:apr-1');
    expect(shown[0]?.options.icon).toBe('/assets/icon-192.png');

    const textPush = makeExtendableHarness();
    sw.onPush({ ...textPush.event, data: { text: () => 'Plain alert text' } });
    await textPush.flush();
    expect(shown[1]?.title).toBe('Fleet Assistant');
    expect(shown[1]?.options.body).toBe('Plain alert text');

    const emptyPush = makeExtendableHarness();
    sw.onPush({ ...emptyPush.event, data: null });
    await emptyPush.flush();
    expect(shown[2]?.title).toBe('Fleet Assistant');

    let closedCount = 0;
    clientsList = [
      {
        url: 'https://fleet.test/#overview',
        focus: () => {
          focused.push('https://fleet.test/#overview');

          return Promise.resolve();
        },
        postMessage: (msg) => {
          posted.push({ url: 'https://fleet.test/#overview', msg });
        },
      },
    ];
    const clickFocus = makeExtendableHarness();
    sw.onNotificationClick({
      ...clickFocus.event,
      notification: {
        data: { url: '/#chat/work?topic=t1', channel_id: 'work', topic_id: 't1', approval_id: '' },
        close: () => {
          closedCount += 1;
        },
      },
    });
    await clickFocus.flush();
    expect(closedCount).toBe(1);
    expect(focused).toEqual(['https://fleet.test/#overview']);
    expect(posted[0]?.msg).toEqual({ type: 'fleet-push-navigate', url: '/#chat/work?topic=t1' });

    clientsList = [];
    const clickOpen = makeExtendableHarness();
    sw.onNotificationClick({
      ...clickOpen.event,
      notification: {
        data: { url: '/#chat/general', channel_id: 'general', topic_id: '', approval_id: '' },
        close: () => {
          closedCount += 1;
        },
      },
    });
    await clickOpen.flush();
    expect(closedCount).toBe(2);
    expect(opened).toEqual(['/#chat/general']);
  });
});
