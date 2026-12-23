import { describe, expect, it, vi } from 'vitest';
import type { JsonObject } from '../decode';
import { handleSSEFrame, type SseHostCallbacks, subscribeFleetSSE } from './appSse';

describe('subscribeFleetSSE', () => {
  it('filters fleet-sse events by type and cleans up listener on unsubscribe', () => {
    const received: JsonObject[] = [];

    const unsubscribe = subscribeFleetSSE(['inbox_updated', 'triage_updated'], (detail) => {
      received.push(detail);
    });

    try {
      window.dispatchEvent(
        new CustomEvent('fleet-sse', { detail: { type: 'ignored_event', payload: { id: 1 } } })
      );
      window.dispatchEvent(
        new CustomEvent('fleet-sse', { detail: { type: 'inbox_updated', payload: { id: 2 } } })
      );
      expect(received).toHaveLength(1);
      expect(received[0]).toEqual({ type: 'inbox_updated', payload: { id: 2 } });
    } finally {
      unsubscribe();
    }

    window.dispatchEvent(
      new CustomEvent('fleet-sse', { detail: { type: 'triage_updated', payload: { id: 3 } } })
    );
    expect(received).toHaveLength(1);
  });

  it('debounces matching events and cancels pending timers on unsubscribe', () => {
    vi.useFakeTimers();
    const received: JsonObject[] = [];

    const unsubscribe = subscribeFleetSSE(
      ['timers_updated'],
      (detail) => {
        received.push(detail);
      },
      250
    );

    try {
      window.dispatchEvent(
        new CustomEvent('fleet-sse', { detail: { type: 'timers_updated', payload: { seq: 1 } } })
      );
      vi.advanceTimersByTime(100);
      window.dispatchEvent(
        new CustomEvent('fleet-sse', { detail: { type: 'timers_updated', payload: { seq: 2 } } })
      );
      vi.advanceTimersByTime(249);
      expect(received).toHaveLength(0);

      vi.advanceTimersByTime(1);
      expect(received).toHaveLength(1);
      expect(received[0]).toEqual({ type: 'timers_updated', payload: { seq: 2 } });

      window.dispatchEvent(
        new CustomEvent('fleet-sse', { detail: { type: 'timers_updated', payload: { seq: 3 } } })
      );
      unsubscribe();
      vi.advanceTimersByTime(300);
      expect(received).toHaveLength(1);
    } finally {
      unsubscribe();
      vi.useRealTimers();
    }
  });
});

function makeTestHost() {
  const toasts: { message: string; kind: string }[] = [];
  const dispatched: { type: string }[] = [];

  const host: SseHostCallbacks = {
    getIsAdmin: () => true,
    getRoute: () => 'overview',
    getActiveChatChannel: () => 'general',
    getAlertsActive: () => false,
    getWebPushSubscribed: () => false,
    getOverview: () => null,
    getSseStatus: () => 'live',
    setSseStatus: () => undefined,
    dispatchSSE: (type) => {
      dispatched.push({ type });
    },
    toast: (message, kind) => {
      toasts.push({ message, kind });
    },
    navigate: () => undefined,
    startPresenceHeartbeat: () => undefined,
    reportWebPresence: () => undefined,
    syncOverviewBadgeCount: () => undefined,
    scheduleOverviewBadgeRefresh: () => undefined,
    onNonFatalError: () => undefined,
  };

  return { host, toasts, dispatched };
}

describe('handleSSEFrame outbox noise filtering', () => {
  it('suppresses silent, drop, defer, and low-priority outbox toasts', () => {
    const { host, toasts } = makeTestHost();

    handleSSEFrame(host, 'outbox', {
      channel_id: 'work',
      data: {
        id: 1,
        title: 'Silent item',
        body: 'skip',
        priority: 'normal',
        notify_action: 'silent',
      },
    });
    handleSSEFrame(host, 'outbox', {
      channel_id: 'work',
      data: {
        id: 2,
        title: 'Dropped item',
        body: 'skip',
        priority: 'normal',
        notify_action: 'drop',
      },
    });
    handleSSEFrame(host, 'outbox', {
      channel_id: 'work',
      data: {
        id: 3,
        title: 'Deferred item',
        body: 'skip',
        priority: 'normal',
        notify_action: 'defer',
      },
    });
    handleSSEFrame(host, 'outbox', {
      channel_id: 'work',
      data: {
        id: 4,
        title: 'Low item',
        body: 'skip',
        priority: 'low',
        notify_action: 'notify',
      },
    });

    expect(toasts).toEqual([]);
  });

  it('shows normal and urgent outbox toasts', () => {
    const { host, toasts } = makeTestHost();

    handleSSEFrame(host, 'outbox', {
      channel_id: 'work',
      data: {
        id: 5,
        title: 'Review PR #44',
        body: 'Ready',
        priority: 'normal',
        notify_action: 'notify',
      },
    });
    handleSSEFrame(host, 'outbox', {
      channel_id: 'ops',
      data: {
        id: 6,
        title: 'API down',
        body: '503 spike',
        priority: 'urgent',
        notify_action: 'urgent',
      },
    });

    expect(toasts).toEqual([
      { message: 'Review PR #44: Ready', kind: 'info' },
      { message: 'API down: 503 spike', kind: 'warn' },
    ]);
  });
});
