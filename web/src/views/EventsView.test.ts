// oxlint-disable landmines/colocated-tests -- test targets src/views/EventsView.svelte
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { tick } from 'svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import ModalHost from '../components/ModalHost.svelte';
import ToastContainer from '../components/ToastContainer.svelte';
import { getStringProp, type JsonObject, parseJsonObject } from '../lib/decode';
import { appStore } from '../lib/stores/app.svelte';
import type { EventTrustStamp, FleetEvent } from '../lib/triageTypes';
import { setupFleetTestServer, testServer } from '../test-server.test-utils';
import EventsView from './EventsView.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();

  while (appStore.modalOpen) {
    appStore.closeModal(false);
  }

  while (appStore.toasts.length > 0) {
    appStore.dismissToast(appStore.toasts[0].id);
  }

  window.location.hash = '';
});

function buildBulkEvents(fromId: number, toId: number) {
  const out: FleetEvent[] = [];

  for (let id = fromId; id >= toId; id -= 1) {
    out.push({
      id,
      type: id % 25 === 0 ? 'infra.error' : 'agent.transition',
      severity: id % 25 === 0 ? 'error' : id % 10 === 0 ? 'warn' : 'info',
      source: 'agents',
      actor: 'laptop',
      title: `Event item #${id}`,
      summary: `Detailed summary for #${id}`,
      created_at: '2026-12-09T11:20:00Z',
    });
  }

  return out;
}

describe('EventsView integration', () => {
  it('renders compact expandable rows, filters by severity/domain/search, expands payload, and escalates to a channel', async () => {
    const sampleEvents: FleetEvent[] = [
      {
        id: 101,
        type: 'infra.tls_error',
        severity: 'error',
        source: 'node:office',
        actor: 'caddy',
        subject: 'tls:fleet.example.com',
        title: 'TLS certificate renewal failed',
        summary: 'ACME challenge returned 503 from DNS provider',
        payload: { domain: 'fleet.example.com', retry_in_sec: 120 },
        created_at: '2026-12-09T11:20:00Z',
      },
      {
        id: 100,
        type: 'github.pr.opened',
        severity: 'info',
        source: 'github:webhook',
        actor: 'bdatdo0601',
        subject: 'github:org/repo#88',
        title: 'PR #88 opened',
        summary: 'Add telemetry panel',
        created_at: '2026-12-09T11:10:00Z',
      },
      {
        id: 99,
        type: 'bigboi.github.pr.merged',
        severity: 'info',
        source: 'github',
        actor: 'bdatdo0601',
        subject: 'org/repo',
        title: 'Merged PR #89 on org/repo',
        summary: 'Unify GitHub event source',
        created_at: '2026-12-09T11:05:00Z',
      },
    ];

    const escalations: { id: string; channel_id: string; note: string }[] = [];
    const navigated: string[] = [];

    testServer.use(
      http.get('/v1/events', () => HttpResponse.json({ events: sampleEvents, has_more: false })),
      http.get('/v1/assistant/channels', () =>
        HttpResponse.json({
          channels: [
            { id: 'general', title: '#general' },
            { id: 'work', title: '#work' },
            { id: 'events', title: '#events' },
          ],
        })
      ),
      http.post('/v1/assistant/events/:id/escalate', async ({ params, request }) => {
        const body = parseJsonObject(await request.text());
        const ch = getStringProp(body, 'channel_id', 'general');
        const note = getStringProp(body, 'note');
        escalations.push({ id: String(params.id), channel_id: ch, note });

        return HttpResponse.json({
          ok: true,
          event_id: Number(params.id),
          channel_id: ch,
          topic_id: 'top-ev-101',
          message_id: 55,
        });
      })
    );

    render(ToastContainer);
    render(ModalHost);
    render(EventsView, {
      props: {
        ctx: {
          navigate: (h: string) => {
            navigated.push(h);
          },
          signal: new AbortController().signal,
        },
      },
    });

    await screen.findByText('TLS certificate renewal failed');
    await screen.findByText('PR #88 opened');
    expect(screen.queryByText('ACME challenge returned 503 from DNS provider')).toBeNull();

    await fireEvent.click(screen.getByRole('button', { name: /Error/ }));
    expect(screen.getByText('TLS certificate renewal failed')).toBeTruthy();
    expect(screen.queryByText('PR #88 opened')).toBeNull();

    await fireEvent.click(screen.getByRole('button', { name: /^All/ }));
    const domainSelect = screen.getByLabelText('Filter by domain');
    await fireEvent.change(domainSelect, { target: { value: 'github.' } });
    expect(screen.getByText('PR #88 opened')).toBeTruthy();
    expect(screen.getByText('Merged PR #89 on org/repo')).toBeTruthy();
    expect(screen.queryByText('TLS certificate renewal failed')).toBeNull();

    await fireEvent.change(domainSelect, { target: { value: '' } });
    const searchInput = screen.getByLabelText('Filter events');
    await fireEvent.input(searchInput, { target: { value: 'ACME' } });
    expect(screen.getByText('TLS certificate renewal failed')).toBeTruthy();
    expect(screen.queryByText('PR #88 opened')).toBeNull();

    const errorRow = screen.getByText('TLS certificate renewal failed').closest('[data-event-row]');
    expect(errorRow).toBeInstanceOf(HTMLElement);

    if (!(errorRow instanceof HTMLElement)) {
      throw new Error('errorRow missing');
    }

    const rowToggle = within(errorRow).getByRole('button', {
      name: /TLS certificate renewal failed/,
    });

    expect(rowToggle.getAttribute('aria-expanded')).toBe('false');
    await fireEvent.click(rowToggle);
    expect(rowToggle.getAttribute('aria-expanded')).toBe('true');

    await within(errorRow).findByText('ACME challenge returned 503 from DNS provider');
    await fireEvent.click(within(errorRow).getByText('Payload'));
    expect(within(errorRow).getByText(/"retry_in_sec": 120/)).toBeTruthy();

    await fireEvent.click(within(errorRow).getByRole('button', { name: 'Escalate' }));
    const targetSelect = within(errorRow).getByLabelText('Target channel');

    if (!(targetSelect instanceof HTMLSelectElement)) {
      throw new Error('targetSelect missing');
    }

    const optValues = [...targetSelect.options].map((o) => o.value);
    expect(optValues).toEqual(['general', 'work']);

    await fireEvent.change(targetSelect, { target: { value: 'work' } });
    const noteArea = within(errorRow).getByPlaceholderText(/Optional prompt/i);
    await fireEvent.input(noteArea, { target: { value: 'Check DNS credentials' } });
    await fireEvent.click(within(errorRow).getByRole('button', { name: 'Send to Assistant' }));

    await waitFor(() => {
      expect(escalations).toHaveLength(1);
    });
    expect(escalations[0]).toEqual({
      id: '101',
      channel_id: 'work',
      note: 'Check DNS credentials',
    });
    await screen.findByText('Escalated to #work');
    expect(navigated).toEqual(['#chat/work?topic=top-ev-101']);
    expect(within(errorRow).getByRole('button', { name: 'Escalated → #work' })).toBeTruthy();
  });

  it('virtualizes rows, loads older pages via infinite scroll, collapses expanded rows, and handles empty filter clear', async () => {
    const page1 = buildBulkEvents(300, 101);
    const page2 = buildBulkEvents(100, 1);
    const requestedURLs: string[] = [];

    testServer.use(
      http.get('/v1/events', ({ request }) => {
        requestedURLs.push(request.url);
        const url = new URL(request.url);
        const beforeID = url.searchParams.get('before_id');

        if (beforeID === '101') {
          return HttpResponse.json({
            events: page2,
            has_more: false,
          });
        }

        return HttpResponse.json({
          events: page1,
          has_more: true,
          next_before_id: 101,
        });
      }),
      http.get('/v1/assistant/channels', () =>
        HttpResponse.json({ channels: [{ id: 'general', title: '#general' }] })
      )
    );

    render(ToastContainer);
    render(ModalHost);
    render(EventsView, {
      props: {
        ctx: {
          navigate: () => undefined,
          signal: new AbortController().signal,
        },
      },
    });

    await screen.findByText('Event item #300');

    const scrollEl = document.querySelector('[data-events-scroll-container]');
    expect(scrollEl instanceof HTMLElement).toBe(true);

    if (!(scrollEl instanceof HTMLElement)) {
      throw new Error('Missing events scroll container');
    }

    let mockScrollTop = 0;
    let totalCount = page1.length;

    Object.defineProperty(scrollEl, 'clientHeight', {
      configurable: true,
      value: 400,
    });
    Object.defineProperty(scrollEl, 'scrollHeight', {
      configurable: true,
      get: () => totalCount * 36,
    });
    Object.defineProperty(scrollEl, 'scrollTop', {
      configurable: true,
      get: () => mockScrollTop,
      set: (val: number) => {
        mockScrollTop = val;
      },
    });

    await fireEvent.scroll(scrollEl);
    await tick();

    const initialRendered = document.querySelectorAll('[data-event-row]');
    expect(initialRendered.length).toBeGreaterThan(0);
    expect(initialRendered.length).toBeLessThan(40);
    expect(screen.queryByText('Event item #101')).toBeNull();

    await fireEvent.click(screen.getByRole('button', { name: /Event item #300/ }));
    await screen.findByText('Detailed summary for #300');
    await fireEvent.click(screen.getByRole('button', { name: 'Collapse all' }));
    await waitFor(() => {
      expect(screen.queryByText('Detailed summary for #300')).toBeNull();
    });

    mockScrollTop = page1.length * 36 - 420;
    await fireEvent.scroll(scrollEl);

    await waitFor(() => {
      expect(requestedURLs.some((u) => u.includes('before_id=101'))).toBe(true);
    });
    totalCount = page1.length + page2.length;

    mockScrollTop = totalCount * 36 - 420;
    await fireEvent.scroll(scrollEl);
    await screen.findByText('Event item #1');
    await screen.findByText('End of event stream · 300 events');

    const searchInput = screen.getByLabelText('Filter events');
    await fireEvent.input(searchInput, { target: { value: 'no-such-event' } });
    await screen.findByText('No events match the current filters.');
    await fireEvent.click(screen.getByRole('button', { name: 'Clear filters' }));
    await screen.findByText('Event item #1');
  });

  it('reconnects EventsView SSE with exponential backoff on CLOSED and on Refresh button click', async () => {
    const origES = globalThis.EventSource;

    const streams: {
      url: string;
      readyState: number;
      closed: boolean;
      listeners: Map<string, Set<EventListener>>;
      emitOpen: () => void;
      emitError: (state?: number) => void;
    }[] = [];

    class EventsMockES {
      static readonly CONNECTING = 0;
      static readonly OPEN = 1;
      static readonly CLOSED = 2;

      url: string;
      readyState = EventsMockES.CONNECTING;
      closed = false;
      listeners = new Map<string, Set<EventListener>>();

      constructor(url: string | URL) {
        this.url = String(url);
        streams.push(this);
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
        this.readyState = EventsMockES.CLOSED;
      }

      emitOpen() {
        this.readyState = EventsMockES.OPEN;

        for (const cb of this.listeners.get('open') ?? []) {
          cb(new Event('open'));
        }
      }

      emitError(state = EventsMockES.CLOSED) {
        this.readyState = state;

        for (const cb of this.listeners.get('error') ?? []) {
          cb(new Event('error'));
        }
      }
    }

    vi.useFakeTimers({ shouldAdvanceTime: true });
    Object.defineProperty(globalThis, 'EventSource', { configurable: true, value: EventsMockES });

    testServer.use(
      http.get('/v1/events', () => HttpResponse.json({ events: [], has_more: false })),
      http.get('/v1/assistant/channels', () => HttpResponse.json({ channels: [] }))
    );

    try {
      const testCtx = {
        navigate: () => undefined,
        get signal() {
          return appStore.currentSignal;
        },
      };

      const { rerender } = render(EventsView, {
        props: {
          ctx: testCtx,
        },
      });

      await waitFor(() => expect(streams).toHaveLength(1));
      streams[0].emitOpen();
      await screen.findByText('Live');

      streams[0].emitError(EventsMockES.CLOSED);
      await screen.findByText('Reconnecting');

      vi.advanceTimersByTime(1000);
      await waitFor(() => expect(streams).toHaveLength(2));
      streams[1].emitOpen();
      await screen.findByText('Live');

      await fireEvent.click(screen.getByRole('button', { name: 'Refresh' }));
      await waitFor(() => expect(streams).toHaveLength(3));

      window.location.hash = '#overview/events/tls';
      appStore.applyHashRoute();
      await waitFor(() => expect(streams).toHaveLength(4));
      streams[3].emitOpen();
      await screen.findByText('Live');

      await rerender({ ctx: testCtx, sub: 'tls' });
      await waitFor(() => expect(streams.length).toBeGreaterThanOrEqual(5));
      streams[streams.length - 1].emitOpen();
      await screen.findByText('Live');
      const searchInput = screen.getByLabelText('Filter events');

      if (!(searchInput instanceof HTMLInputElement)) {
        throw new Error('Filter events input missing');
      }

      expect(searchInput.value).toBe('tls');
    } finally {
      vi.useRealTimers();
      Object.defineProperty(globalThis, 'EventSource', { configurable: true, value: origES });
    }
  });

  it('allows admins to trust and untrust events inline from the event stream', async () => {
    await appStore.refresh();

    let currentTrust: EventTrustStamp = {
      verdict: 'untrusted',
      source: 'default:external',
    };

    const trustRequests: JsonObject[] = [];

    testServer.use(
      http.get('/v1/events', () =>
        HttpResponse.json({
          events: [
            {
              id: 501,
              type: 'github.pr_comment',
              severity: 'info',
              source: 'github:webhook',
              actor: 'octocat',
              title: 'Comment on PR #12',
              trust: currentTrust,
              created_at: '2026-12-14T12:00:00Z',
            },
          ],
          has_more: false,
        })
      ),
      http.get('/v1/assistant/channels', () =>
        HttpResponse.json({ channels: [{ id: 'general', title: '#general' }] })
      ),
      http.put('/v1/assistant/permissions/event-trust', async ({ request }) => {
        const body = parseJsonObject(await request.text());

        if (!body) {
          return HttpResponse.json({ error: 'invalid body' }, { status: 400 });
        }

        const trust = getStringProp(body, 'trust') === 'trusted' ? 'trusted' : 'untrusted';

        trustRequests.push(body);
        currentTrust = {
          verdict: trust,
          source: 'rule:github:webhook/github.pr_comment/octocat',
        };

        return HttpResponse.json({ ok: true });
      })
    );

    render(ToastContainer);
    render(ModalHost);
    render(EventsView, { props: { ctx: { navigate: () => undefined } } });

    const rowBtn = await screen.findByRole('button', { name: /github\.pr_comment/i });
    expect(within(rowBtn).getByText('untrusted')).toBeTruthy();

    await fireEvent.click(rowBtn);
    const details = await screen.findByRole('region', { name: 'Details for github.pr_comment' });
    expect(within(details).getByText('Untrusted')).toBeTruthy();

    await fireEvent.click(within(details).getByRole('button', { name: 'Trust' }));
    await fireEvent.click(within(details).getByRole('button', { name: 'Trust actor (octocat)' }));

    await waitFor(() => expect(trustRequests).toHaveLength(1));
    expect(trustRequests[0]).toMatchObject({
      source: 'github:webhook',
      type: 'github.pr_comment',
      actor: 'octocat',
      trust: 'trusted',
    });

    await waitFor(() => expect(within(details).getByText('Trusted')).toBeTruthy());

    await fireEvent.click(within(details).getByRole('button', { name: 'Untrust' }));
    await fireEvent.click(
      within(details).getByRole('button', {
        name: 'Untrust all github:webhook · github.pr_comment',
      })
    );

    await waitFor(() => expect(trustRequests).toHaveLength(2));
    expect(trustRequests[1]).toMatchObject({
      source: 'github:webhook',
      type: 'github.pr_comment',
      trust: 'untrusted',
    });
    expect(trustRequests[1].actor).toBeUndefined();

    await waitFor(() => expect(within(details).getByText('Untrusted')).toBeTruthy());
  });
});
