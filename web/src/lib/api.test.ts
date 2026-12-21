import { HttpResponse, http } from 'msw';
import { describe, expect, it } from 'vitest';
import { setupFleetTestServer, testServer } from '../test-server.test-utils';
import { ApiError, AUTH_REQUIRED_EVENT, api, createAbortScope } from './api';
import {
  getStringProp,
  isArrayOf,
  isNumber,
  isString,
  readJsonObject,
  readStringArrayProp,
  safeParseJsonObject,
} from './decode';
import { uploadPluginBundle } from './plugins';

setupFleetTestServer();

describe('api auth event', () => {
  it('dispatches fleet:auth-required event when API returns 401 with login_url', async () => {
    testServer.use(
      http.get('/v1/overview', () =>
        HttpResponse.json(
          { error: 'authentication required', login_url: '/_fleet/auth/login' },
          { status: 401 }
        )
      )
    );

    let receivedUrl = '';

    const listener = (ev: Event) => {
      if (ev instanceof CustomEvent) {
        const obj = readJsonObject(ev.detail);

        receivedUrl = getStringProp(obj, 'loginUrl');
      }
    };

    window.addEventListener(AUTH_REQUIRED_EVENT, listener);

    try {
      await expect(api('GET', '/v1/overview')).rejects.toThrow(ApiError);
      expect(receivedUrl).toBe('/_fleet/auth/login');
    } finally {
      window.removeEventListener(AUTH_REQUIRED_EVENT, listener);
    }
  });
});

describe('decode helpers and uploadPluginBundle', () => {
  it('supports readStringArrayProp, safeParseJsonObject, and isArrayOf', () => {
    expect(readStringArrayProp({ tags: ['a', 1, 'b', null] }, 'tags')).toEqual(['a', 'b']);
    expect(readStringArrayProp(null, 'tags')).toEqual([]);

    expect(safeParseJsonObject('{"ok":true}')).toEqual({ ok: true });
    expect(safeParseJsonObject('[1,2]')).toBeNull();
    expect(safeParseJsonObject('{bad json')).toBeNull();

    expect(isArrayOf(['x', 'y'], isString)).toBe(true);
    expect(isArrayOf(['x', 2], isString)).toBe(false);
    expect(isArrayOf([1, 2, 3], isNumber)).toBe(true);
    expect(isArrayOf('not-array', isString)).toBe(false);
  });

  it('parses plugin bundle upload responses and errors via shared API parser', async () => {
    testServer.use(
      http.post('/v1/plugins/install', ({ request }) => {
        const url = new URL(request.url);

        if (url.searchParams.get('no_service') === '1') {
          return HttpResponse.json({
            plugin: {
              dir: '/var/lib/fleet/plugins/demo',
              manifest: { name: 'demo', version: '1.2.3' },
            },
          });
        }

        return HttpResponse.json(
          { error: 'invalid_bundle', reason: 'missing manifest.json' },
          { status: 400 }
        );
      })
    );

    const file = new File(['gzip-bytes'], 'demo.tar.gz', { type: 'application/gzip' });
    const okRes = await uploadPluginBundle(file, true);
    expect(okRes.plugin.manifest.name).toBe('demo');
    expect(okRes.plugin.manifest.version).toBe('1.2.3');

    await expect(uploadPluginBundle(file, false)).rejects.toThrow(
      'invalid_bundle: missing manifest.json'
    );
  });
});

describe('createAbortScope', () => {
  it('propagates external signal aborts and detaches listeners on dispose', () => {
    const external = new AbortController();
    const scope = createAbortScope(external.signal);
    expect(scope.signal.aborted).toBe(false);

    external.abort();
    expect(scope.signal.aborted).toBe(true);
    scope.dispose();

    const preAborted = new AbortController();
    preAborted.abort();
    const preScope = createAbortScope(preAborted.signal);
    expect(preScope.signal.aborted).toBe(true);
    preScope.dispose();

    const manualScope = createAbortScope();
    expect(manualScope.signal.aborted).toBe(false);
    manualScope.abort();
    expect(manualScope.signal.aborted).toBe(true);
    manualScope.dispose();
  });
});
