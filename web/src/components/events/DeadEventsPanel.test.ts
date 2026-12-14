// oxlint-disable landmines/colocated-tests -- integration test exercises DeadEventsPanel with ToastContainer
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { appStore } from '../../lib/stores/app.svelte';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import ToastContainer from '../ToastContainer.svelte';
import DeadEventsPanel from './DeadEventsPanel.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();

  while (appStore.toasts.length > 0) {
    appStore.dismissToast(appStore.toasts[0].id);
  }
});

describe('DeadEventsPanel', () => {
  it('lists dead events and replays or discards entries', async () => {
    let replayCalled = 0;
    let discardCalled = 0;

    let deadRows = [
      {
        id: 7,
        stage: 'ingest',
        consumer: 'webhook',
        source: 'github:webhook',
        event_type: 'github.pull_request',
        error_code: 'validation_failed',
        error_message: 'missing event summary field',
        raw_payload_json: '{"action":"opened"}',
        attempts: 1,
        status: 'dead',
        created_at: '2026-12-14T10:00:00Z',
        updated_at: '2026-12-14T10:00:00Z',
      },
      {
        id: 8,
        stage: 'consumer',
        consumer: 'filter_stream',
        source: 'slack:webhook',
        event_type: 'slack.message',
        error_code: 'handler_error',
        error_message: 'downstream timeout',
        attempts: 2,
        status: 'dead',
        created_at: '2026-12-14T10:01:00Z',
        updated_at: '2026-12-14T10:01:00Z',
      },
    ];

    testServer.use(
      http.get('/v1/events/dead', ({ request }) => {
        const url = new URL(request.url);
        const st = url.searchParams.get('status') || '';
        const rows = st ? deadRows.filter((r) => r.status === st) : deadRows;

        return HttpResponse.json({ dead_events: rows });
      }),
      http.post('/v1/events/dead/7/replay', () => {
        replayCalled += 1;
        deadRows = deadRows.map((r) => (r.id === 7 ? { ...r, status: 'replayed' } : r));

        return HttpResponse.json({ ok: true });
      }),
      http.post('/v1/events/dead/8/discard', () => {
        discardCalled += 1;
        deadRows = deadRows.map((r) => (r.id === 8 ? { ...r, status: 'discarded' } : r));

        return HttpResponse.json({ ok: true });
      })
    );

    render(ToastContainer);
    render(DeadEventsPanel);

    await screen.findByText('missing event summary field');
    await screen.findByText('downstream timeout');

    await fireEvent.click(screen.getAllByRole('button', { name: 'Inspect Payload' })[0]);
    await screen.findByText('{"action":"opened"}');

    await fireEvent.click(screen.getAllByRole('button', { name: 'Replay' })[0]);
    await waitFor(() => {
      expect(replayCalled).toBe(1);
    });
    await screen.findByText('Replayed dead event #7');
    await waitFor(() => {
      expect(screen.queryByText('missing event summary field')).toBeNull();
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Discard' }));
    await waitFor(() => {
      expect(discardCalled).toBe(1);
    });
    await screen.findByText('Discarded dead event #8');
  });
});
