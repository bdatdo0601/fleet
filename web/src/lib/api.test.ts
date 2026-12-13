import { HttpResponse, http } from 'msw';
import { describe, expect, it } from 'vitest';
import { setupFleetTestServer, testServer } from '../test-server.test-utils';
import { ApiError, AUTH_REQUIRED_EVENT, api } from './api';
import { getStringProp, readJsonObject } from './decode';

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
