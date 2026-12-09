// oxlint-disable landmines/colocated-tests -- integration test exercises InboxDigestSection via InboxView
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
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
});
