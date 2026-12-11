import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';
import EmptyState from '../../components/ui/EmptyState.svelte';
import {
  buildOverviewPayload,
  setupFleetTestServer,
  testServer,
} from '../../test-server.test-utils';
import { ApiError, api } from '../api';
import type { JsonObject } from '../decode';
import { appStore, SSE_EVENT_TYPES } from './app.svelte';
import { startPresenceHeartbeat } from './appPush';
import { createAssistantSseClient, createSseHostCallbacks } from './appSse';
import { applyModalConfirmResolution, type ModalDescriptor } from './appTypes';

setupFleetTestServer();

const originalEventSource = globalThis.EventSource;
let mockInstances: MockEventSource[] = [];

class MockEventSource {
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  static readonly CLOSED = 2;

  readonly url: string;
  readyState = MockEventSource.CONNECTING;
  closed = false;
  private listeners = new Map<string, Set<EventListener>>();

  constructor(url: string | URL) {
    this.url = String(url);
    mockInstances.push(this);
  }

  addEventListener(type: string, cb: EventListener) {
    let set = this.listeners.get(type);

    if (!set) {
      set = new Set();
      this.listeners.set(type, set);
    }

    set.add(cb);
  }

  removeEventListener(type: string, cb: EventListener) {
    this.listeners.get(type)?.delete(cb);
  }

  close() {
    this.closed = true;
    this.readyState = MockEventSource.CLOSED;
  }

  emitOpen() {
    this.readyState = MockEventSource.OPEN;

    for (const cb of this.listeners.get('open') ?? []) {
      cb(new Event('open'));
    }
  }

  emitError(readyState = MockEventSource.CLOSED) {
    this.readyState = readyState;

    for (const cb of this.listeners.get('error') ?? []) {
      cb(new Event('error'));
    }
  }

  emitNamed(type: string, data: Record<string, string | number | boolean>) {
    this.readyState = MockEventSource.OPEN;
    const ev = new MessageEvent(type, { data: JSON.stringify(data) });

    for (const cb of this.listeners.get(type) ?? []) {
      cb(ev);
    }
  }
}

function resetStoreModals() {
  while (appStore.modalOpen) {
    appStore.closeModal(false);
  }
}

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
  mockInstances = [];
  Object.defineProperty(globalThis, 'EventSource', {
    configurable: true,
    value: originalEventSource,
  });
  appStore.cleanupTimers();
  resetStoreModals();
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

describe('appStore SSE, modal stack, presence cleanup, and api parsing', () => {
  it('includes inbox_updated in SSE_EVENT_TYPES and reconnects with exponential backoff on CLOSED', async () => {
    expect(SSE_EVENT_TYPES).toContain('inbox_updated');

    testServer.use(http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))));
    await appStore.refresh();

    vi.useFakeTimers();
    Object.defineProperty(globalThis, 'EventSource', {
      configurable: true,
      value: MockEventSource,
    });

    const sseEvents: string[] = [];

    const onSse = (ev: Event) => {
      if (!(ev instanceof CustomEvent)) {
        return;
      }

      // WARNING: fleet-sse dispatches CustomEvent with { type, payload } detail.
      const customEv = ev as CustomEvent<{ type?: string; payload?: JsonObject }>;

      if (customEv.detail.type) {
        sseEvents.push(customEv.detail.type);
      }
    };

    window.addEventListener('fleet-sse', onSse);
    let badgeRefreshScheduled = false;
    const baseCallbacks = createSseHostCallbacks(appStore);

    const client = createAssistantSseClient({
      ...baseCallbacks,
      scheduleOverviewBadgeRefresh: () => {
        badgeRefreshScheduled = true;
      },
    });

    try {
      client.connect();
      expect(mockInstances).toHaveLength(1);
      const first = mockInstances[0];
      first.emitOpen();
      first.emitNamed('inbox_updated', { unread_digest: 4 });
      expect(sseEvents).toContain('inbox_updated');
      expect(badgeRefreshScheduled).toBe(true);

      first.emitError(MockEventSource.CLOSED);
      expect(appStore.sseStatus).toBe('reconnecting');
      expect(client.getReconnectAttempt()).toBe(1);

      vi.advanceTimersByTime(999);
      expect(mockInstances).toHaveLength(1);
      vi.advanceTimersByTime(1);
      expect(mockInstances).toHaveLength(2);

      mockInstances[1].emitError(MockEventSource.CLOSED);
      expect(client.getReconnectAttempt()).toBe(2);
      vi.advanceTimersByTime(1999);
      expect(mockInstances).toHaveLength(2);
      vi.advanceTimersByTime(1);
      expect(mockInstances).toHaveLength(3);

      mockInstances[2].emitOpen();
      mockInstances[2].emitNamed('ready', { seq: 1 });
      expect(client.getReconnectAttempt()).toBe(0);
      expect(appStore.sseStatus).toBe('live');

      client.disconnect();
      expect(mockInstances[2].closed).toBe(true);
      expect(appStore.sseStatus).toBe('disconnected');
    } finally {
      window.removeEventListener('fleet-sse', onSse);
      client.disconnect();
    }
  });

  it('pops only the top confirm modal on acceptance and settles displaced confirms in openModal', async () => {
    let baseClosedCount = 0;

    const baseDescriptor: ModalDescriptor = {
      id: 1,
      title: 'Base modal',
      onClose: () => {
        baseClosedCount += 1;
      },
    };

    let topResolved: boolean | null = null;

    const topConfirm: ModalDescriptor = {
      id: 2,
      title: 'Confirm step',
      confirmMessage: 'Proceed?',
      onConfirmResolve: (accepted) => {
        topResolved = accepted;
      },
    };

    const nextStack = applyModalConfirmResolution([baseDescriptor, topConfirm], true);
    expect(topResolved).toBe(true);
    expect(baseClosedCount).toBe(0);
    expect(nextStack).toEqual([baseDescriptor]);

    let displacedClosed = false;

    appStore.openModal(
      'Initial modal',
      EmptyState,
      { description: 'first' },
      {
        onClose: () => {
          displacedClosed = true;
        },
      }
    );

    const displacedPromise = appStore.confirmDialog('Pending confirm', 'Confirm something?');
    appStore.openModal('Replacement modal', EmptyState, { description: 'second' });

    await expect(displacedPromise).resolves.toBe(false);
    expect(displacedClosed).toBe(true);
    expect(appStore.modalStack).toHaveLength(1);
    expect(appStore.activeModal?.title).toBe('Replacement modal');
  });

  it('handles 204/empty/null/array/invalid JSON safely in api() and cleans up heartbeat listeners', async () => {
    testServer.use(
      http.delete('/v1/test/empty-204', () => new HttpResponse(null, { status: 204 })),
      http.get('/v1/test/json-null', () => new HttpResponse('null', { status: 200 })),
      http.get('/v1/test/json-array', () => HttpResponse.json(['alpha', 'beta'])),
      http.get(
        '/v1/test/bad-json-200',
        () => new HttpResponse('<html>not json</html>', { status: 200 })
      ),
      http.get('/v1/test/text-500', () => new HttpResponse('backend overloaded', { status: 500 }))
    );

    const r204 = await api('DELETE', '/v1/test/empty-204');
    expect(r204).toEqual({});

    const rNull = await api('GET', '/v1/test/json-null');
    expect(rNull).toEqual({});

    const rArr = await api<string[]>('GET', '/v1/test/json-array');
    expect(rArr).toEqual(['alpha', 'beta']);

    await expect(api('GET', '/v1/test/bad-json-200')).rejects.toThrow(ApiError);
    await expect(api('GET', '/v1/test/text-500')).rejects.toThrow('backend overloaded');

    let presenceCalls = 0;

    const handle = startPresenceHeartbeat({
      getSseStatus: () => 'live',
      reportPresence: () => {
        presenceCalls += 1;
      },
    });

    expect(handle).toBeTruthy();
    window.dispatchEvent(new CustomEvent('fleet-presence-sync'));
    expect(presenceCalls).toBe(1);

    handle?.cleanup();
    window.dispatchEvent(new CustomEvent('fleet-presence-sync'));
    expect(presenceCalls).toBe(1);
  });
});
