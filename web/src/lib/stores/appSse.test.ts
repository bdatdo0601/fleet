import { describe, expect, it, vi } from 'vitest';
import type { JsonObject } from '../decode';
import { subscribeFleetSSE } from './appSse';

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
