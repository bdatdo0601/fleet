import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import { toggleBrowserAlertsState } from './appPush';
import type { ToastKind } from './appTypes';
import {
  hasMatchingVapidKey,
  isIOSNonStandaloneEnv,
  subscribeWebPushWithManager,
  unsubscribeWebPushWithManager,
  urlBase64ToUint8Array,
} from './webPush';

setupFleetTestServer();

function bytesToBase64Url(bytes: Uint8Array) {
  let bin = '';

  for (const b of bytes) {
    bin += String.fromCharCode(b);
  }

  return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

function makeFakeSubscription(endpoint: string, keyBytes: Uint8Array) {
  let unsubscribeCalls = 0;
  const keyCopy = new ArrayBuffer(keyBytes.byteLength);
  new Uint8Array(keyCopy).set(keyBytes);

  const sub: Pick<PushSubscription, 'endpoint' | 'options' | 'toJSON' | 'unsubscribe'> = {
    endpoint,
    options: {
      userVisibleOnly: true,
      applicationServerKey: keyCopy,
    },
    toJSON: () => ({
      endpoint,
      keys: { p256dh: 'fake-p256dh', auth: 'fake-auth' },
    }),
    unsubscribe: () => {
      unsubscribeCalls += 1;

      return Promise.resolve(true);
    },
  };

  return { sub, getUnsubscribeCalls: () => unsubscribeCalls };
}

afterEach(() => {
  localStorage.clear();
});

describe('webPush helpers', () => {
  it('decodes base64url VAPID public keys and compares keys accurately', () => {
    const sample = new Uint8Array([4, 251, 255, 62, 63, 0, 128, 17]);
    const encoded = bytesToBase64Url(sample);
    const decoded = urlBase64ToUint8Array(encoded);
    expect(Array.from(decoded)).toEqual(Array.from(sample));

    const sameBuf = sample.buffer.slice(sample.byteOffset, sample.byteOffset + sample.byteLength);
    expect(hasMatchingVapidKey(sameBuf, sample)).toBe(true);
    expect(hasMatchingVapidKey(null, sample)).toBe(false);
    expect(hasMatchingVapidKey(sameBuf, new Uint8Array([1, 2, 3]))).toBe(false);
  });

  it('detects non-standalone iOS Safari accurately', () => {
    const iphoneUA = 'Mozilla/5.0 (iPhone; CPU iPhone OS 17_4 like Mac OS X)';
    const ipadDesktopUA = 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)';

    expect(isIOSNonStandaloneEnv(iphoneUA, 5, false, false)).toBe(true);
    expect(isIOSNonStandaloneEnv(iphoneUA, 5, true, false)).toBe(false);
    expect(isIOSNonStandaloneEnv(iphoneUA, 5, false, true)).toBe(false);
    expect(isIOSNonStandaloneEnv(ipadDesktopUA, 5, false, false)).toBe(true);
    expect(isIOSNonStandaloneEnv(ipadDesktopUA, 0, false, false)).toBe(false);
  });

  it('subscribes, posts subscription, and unsubscribes cleanly', async () => {
    const keyBytes = new Uint8Array(65).fill(4);
    const fake = makeFakeSubscription('https://push.example.com/sub-1', keyBytes);
    let subscribeCalls = 0;

    const seen: { method: string; body: string }[] = [];

    testServer.use(
      http.get('/v1/assistant/push/vapid-public-key', () =>
        HttpResponse.json({ public_key: bytesToBase64Url(keyBytes) })
      ),
      http.post('/v1/assistant/push/subscriptions', async ({ request }) => {
        seen.push({ method: 'POST', body: await request.text() });

        return HttpResponse.json({ subscription: { id: 'push-1' } }, { status: 201 });
      }),
      http.delete('/v1/assistant/push/subscriptions', async ({ request }) => {
        seen.push({ method: 'DELETE', body: await request.text() });

        return HttpResponse.json({ ok: true });
      })
    );

    const ok = await subscribeWebPushWithManager(
      {
        getSubscription: () => Promise.resolve(null),
        subscribe: () => {
          subscribeCalls += 1;

          return Promise.resolve(fake.sub);
        },
      },
      'Laptop PWA'
    );

    expect(ok).toBe(true);
    expect(subscribeCalls).toBe(1);
    expect(seen).toHaveLength(1);
    expect(seen[0].method).toBe('POST');
    expect(seen[0].body).toContain('https://push.example.com/sub-1');
    expect(seen[0].body).toContain('Laptop PWA');

    const unsubbed = await unsubscribeWebPushWithManager({
      getSubscription: () => Promise.resolve(fake.sub),
    });

    expect(unsubbed).toBe(true);
    expect(seen).toHaveLength(2);
    expect(seen[1].method).toBe('DELETE');
    expect(fake.getUnsubscribeCalls()).toBe(1);
  });

  it('re-subscribes when existing subscription VAPID key mismatches server key', async () => {
    const oldKey = new Uint8Array(65).fill(1);
    const newKey = new Uint8Array(65).fill(2);
    const oldFake = makeFakeSubscription('https://push.example.com/old', oldKey);
    const newFake = makeFakeSubscription('https://push.example.com/new', newKey);
    let subscribeCalls = 0;

    let postedEndpoint = '';
    let deletedEndpoint = '';

    testServer.use(
      http.get('/v1/assistant/push/vapid-public-key', () =>
        HttpResponse.json({ public_key: bytesToBase64Url(newKey) })
      ),
      http.delete('/v1/assistant/push/subscriptions', async ({ request }) => {
        deletedEndpoint = await request.text();

        return HttpResponse.json({ ok: true });
      }),
      http.post('/v1/assistant/push/subscriptions', async ({ request }) => {
        postedEndpoint = await request.text();

        return HttpResponse.json({ subscription: { id: 'push-2' } }, { status: 201 });
      })
    );

    const ok = await subscribeWebPushWithManager({
      getSubscription: () => Promise.resolve(oldFake.sub),
      subscribe: () => {
        subscribeCalls += 1;

        return Promise.resolve(newFake.sub);
      },
    });

    expect(ok).toBe(true);
    expect(oldFake.getUnsubscribeCalls()).toBe(1);
    expect(deletedEndpoint).toContain('https://push.example.com/old');
    expect(subscribeCalls).toBe(1);
    expect(postedEndpoint).toContain('https://push.example.com/new');
  });

  it('warns when toggling alerts in an insecure context', async () => {
    const toasts: { msg: string; kind: ToastKind }[] = [];

    await toggleBrowserAlertsState(
      false,
      (msg, kind) => toasts.push({ msg, kind }),
      () => undefined
    );

    expect(toasts[0]?.kind).toBe('warn');
    expect(toasts[0]?.msg).toContain('HTTPS');
  });
});
