// oxlint-disable landmines/colocated-tests -- integration test exercises InboxDigestSection via InboxView
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { getStringProp, parseJsonObject } from '../../lib/decode';
import { appStore } from '../../lib/stores/app.svelte';
import type { DigestItem } from '../../lib/types';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import InboxView from '../../views/InboxView.svelte';
import ToastContainer from '../ToastContainer.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();

  while (appStore.toasts.length > 0) {
    appStore.dismissToast(appStore.toasts[0].id);
  }

  window.location.hash = '';
});

describe('InboxDigestSection mark all read', () => {
  it('marks all unread digest items read in one action', async () => {
    let unreadDigest: DigestItem[] = [
      {
        id: 'dig-bulk-1',
        title: 'First Unread Digest',
        summary: 'PR #12 ready for review',
        source: 'github',
        updated_at: '2026-12-09T11:00:00Z',
      },
      {
        id: 'dig-bulk-2',
        title: 'Second Unread Digest',
        summary: 'Deploy finished cleanly',
        source: 'infra',
        updated_at: '2026-12-09T11:05:00Z',
      },
    ];

    let readAllCalls = 0;

    testServer.use(
      http.get('/v1/assistant/attention', () =>
        HttpResponse.json({
          agents: [],
          topics: [],
          approvals: [],
          digest: unreadDigest,
          mutes: [],
          notify_jobs: [],
          retired_notify_jobs: [],
          counts: {
            total: unreadDigest.length,
            waiting_agents: 0,
            idle_agents: 0,
            topics: 0,
            approvals: 0,
            unread_digest: unreadDigest.length,
            read_digest: readAllCalls > 0 ? 2 : 0,
          },
        })
      ),
      http.post('/v1/assistant/digest/read-all', () => {
        readAllCalls += 1;
        const marked = unreadDigest.length;
        unreadDigest = [];

        return HttpResponse.json({ ok: true, marked });
      })
    );

    window.location.hash = '#inbox/digest';
    await appStore.refresh();
    render(ToastContainer);
    render(InboxView, { props: { initialTab: 'digest' } });

    await screen.findByText('First Unread Digest');
    await screen.findByText('Second Unread Digest');

    const markAllBtn = screen.getByRole('button', { name: 'Mark all read' });
    await fireEvent.click(markAllBtn);

    await waitFor(() => {
      expect(readAllCalls).toBe(1);
    });
    await screen.findByText('Marked 2 digest items read');
    await screen.findByText(/All caught up — no unread digest items/i);
    expect(screen.queryByRole('button', { name: 'Mark all read' })).toBeNull();
  });

  it('displays TriageToolbar, triage_note, held badge, and runs Triage / quick actions', async () => {
    const futureHold = new Date(Date.now() + 2 * 60 * 60 * 1000).toISOString();
    let runCalls = 0;
    let lastAction = '';

    const items: DigestItem[] = [
      {
        id: 'dg-tr-1',
        title: 'Held CI warning',
        summary: 'Flaky integration suite on staging',
        source: 'github',
        status: 'unread',
        triage_note: 'Waiting for retry run',
        hold_until: futureHold,
        updated_at: '2026-12-09T11:10:00Z',
      },
    ];

    testServer.use(
      http.get('/v1/assistant/triage/status', () =>
        HttpResponse.json({
          enabled: true,
          mode: 'debounce',
          interval_minutes: 15,
          last_run_at: '2026-12-09T11:00:00Z',
          reviewed_count: 3,
          direct_notified_count: 1,
          pending_unread_count: 1,
          settling_count: 2,
        })
      ),
      http.post('/v1/assistant/triage/run', () => {
        runCalls += 1;

        return HttpResponse.json({
          ok: true,
          status: {
            enabled: true,
            mode: 'debounce',
            interval_minutes: 15,
            last_run_at: '2026-12-09T11:15:00Z',
            reviewed_count: 1,
            pending_unread_count: 0,
            settling_count: 0,
          },
        });
      }),
      http.get('/v1/assistant/attention', () =>
        HttpResponse.json({
          agents: [],
          topics: [],
          approvals: [],
          digest: items,
          mutes: [],
          notify_jobs: [],
          retired_notify_jobs: [],
          counts: { total: 1, unread_digest: 1 },
        })
      ),
      http.get('/v1/assistant/digest', () =>
        HttpResponse.json({
          items,
          unread_count: 1,
          read_count: 0,
          has_more: false,
        })
      ),
      http.post('/v1/assistant/digest/:id/action', async ({ request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        lastAction = getStringProp(body, 'action');

        return HttpResponse.json({
          ok: true,
          action: lastAction,
          digest_id: 'dg-tr-1',
          channel_id: 'general',
          topic_id: 'top-new',
        });
      }),
      http.get('/v1/assistant/config', () => HttpResponse.json({ config: { enabled: true } })),
      http.get('/v1/assistant/stream-prefs', () => HttpResponse.json({ content: '' }))
    );

    window.location.hash = '#inbox/digest';
    await appStore.refresh();
    render(ToastContainer);
    render(InboxView, { props: { initialTab: 'digest' } });

    await screen.findByText('Triage: Waiting for retry run');
    await screen.findByText(/Held until /);

    await fireEvent.click(screen.getByRole('button', { name: 'More Triage actions' }));
    await fireEvent.click(screen.getByRole('menuitem', { name: /Run Triage sweep now/ }));

    await waitFor(() => {
      expect(runCalls).toBe(1);
    });
    await screen.findByText('Triage sweep completed');

    await fireEvent.click(screen.getByRole('button', { name: 'Done' }));

    await waitFor(() => {
      expect(lastAction).toBe('done');
    });
    await screen.findByText('Marked done');

    await fireEvent.click(screen.getByRole('button', { name: 'Triage' }));
    await screen.findByText('Debounce');
    await screen.findByText(/2 settling/);
    await screen.findByText('Triage Cadence & Budgets');
  });
});
