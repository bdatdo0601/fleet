import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import {
  buildOverviewPayload,
  setupFleetTestServer,
  testServer,
} from '../../test-server.test-utils';
import { appStore } from './app.svelte';

setupFleetTestServer();

afterEach(() => {
  appStore.navigate('#overview');
  window.location.hash = '';
  localStorage.clear();
});

describe('appStore background refresh', () => {
  it('reconciles overview in place without bumping routeEpoch or aborting route signal', async () => {
    let uptime = 3600;
    let waiting = 1;

    testServer.use(
      http.get('/v1/overview', () => {
        const base = buildOverviewPayload(true);

        return HttpResponse.json({
          ...base,
          server: { ...base.server, uptime_seconds: uptime },
          agents: { ...base.agents, waiting },
        });
      })
    );

    window.location.hash = '#overview';
    await appStore.refresh();

    const prevEpoch = appStore.routeEpoch;
    const prevSignal = appStore.currentSignal;
    const prevOverview = appStore.overview;
    let cleanupCalls = 0;

    appStore.registerRouteCleanup(() => {
      cleanupCalls += 1;
    });

    uptime = 3615;
    waiting = 3;
    await appStore.refresh({ background: true });

    expect(appStore.routeEpoch).toBe(prevEpoch);
    expect(prevSignal.aborted).toBe(false);
    expect(appStore.currentSignal).toBe(prevSignal);
    expect(cleanupCalls).toBe(0);
    expect(appStore.overview).toBe(prevOverview);
    expect(appStore.overview?.agents?.waiting).toBe(3);

    testServer.use(http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(false))));
    window.location.hash = '#devices';
    window.dispatchEvent(new HashChangeEvent('hashchange'));

    await appStore.refresh({ background: true });
    expect(window.location.hash).toBe('#overview');
    expect(appStore.route).toBe('overview');
  });
});
