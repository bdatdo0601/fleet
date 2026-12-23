// oxlint-disable landmines/colocated-tests -- integration test exercises Memory Graph v3 UI components
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { type JsonObject, readJsonObject } from '../../lib/decode';
import { appStore } from '../../lib/stores/app.svelte';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import MemoryView from '../../views/MemoryView.svelte';
import MemoryDetailModal from './MemoryDetailModal.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();

  while (appStore.toasts.length > 0) {
    appStore.dismissToast(appStore.toasts[0].id);
  }
});

describe('Unified Memory Graph v3 UI', () => {
  it('toggles memory policy and runs bulk suppress from Memories tab', async () => {
    let policySaved: JsonObject | null = null;
    let bulkReq: JsonObject | null = null;

    testServer.use(
      http.get('/v1/memory/scopes', () => HttpResponse.json({ scopes: ['global', 'assistant'] })),
      http.get('/v1/memory/policy', () =>
        HttpResponse.json({ enabled: true, agent_read_enabled: true })
      ),
      http.put('/v1/memory/policy', async ({ request }) => {
        const body = readJsonObject(await request.json());
        policySaved = body;

        return HttpResponse.json(body);
      }),
      http.get('/v1/memory', () =>
        HttpResponse.json({
          memories: [
            {
              id: 1,
              scope: 'assistant',
              key: 'coffee',
              kind: 'preference',
              status: 'active',
              pinned: true,
              strength: 1,
              stability_days: 90,
              activation: 0.98,
              summary: 'Prefers black pour-over',
              body: 'Prefers black pour-over in the morning',
              source: 'reflector',
              revision: 1,
              evidence_count: 2,
              edge_count: 1,
            },
          ],
        })
      ),
      http.post('/v1/memory/bulk', async ({ request }) => {
        bulkReq = readJsonObject(await request.json());

        return HttpResponse.json({ succeeded: 1, failed: 0 });
      })
    );

    render(MemoryView, { props: { subRoute: 'entries' } });

    await waitFor(() => {
      expect(screen.getByText('coffee')).toBeTruthy();
    });

    const readToggle = screen.getByLabelText('Agent Read');
    await fireEvent.click(readToggle);

    await waitFor(() => {
      expect(policySaved).toEqual({ enabled: true, agent_read_enabled: false });
    });

    await fireEvent.click(screen.getByLabelText('Select assistant/coffee'));
    await fireEvent.click(screen.getByRole('button', { name: 'Forget' }));

    await waitFor(() => {
      expect(bulkReq).toMatchObject({
        action: 'suppress',
        items: [{ scope: 'assistant', key: 'coffee' }],
      });
    });
  });

  it('shows a 409 CAS conflict banner in MemoryDetailModal on stale save', async () => {
    testServer.use(
      http.post('/v1/memory', () =>
        HttpResponse.json(
          { error: 'Revision conflict', code: 'revision_conflict', current_revision: 5 },
          { status: 409 }
        )
      )
    );

    render(MemoryDetailModal, {
      props: {
        item: {
          id: 1,
          scope: 'assistant',
          key: 'coffee',
          kind: 'preference',
          status: 'active',
          pinned: true,
          summary: 'Pour-over',
          body: 'Black pour-over',
          source: 'human',
          revision: 2,
        },
        evidence: [
          {
            id: 1,
            scope: 'assistant',
            key: 'coffee',
            revision: 2,
            source_kind: 'assistant_topic',
            channel_id: 'general',
            topic_id: 'top-1',
            excerpt: 'I drink black pour-over.',
          },
        ],
        edges: [],
        recentUsage: [],
        history: [],
      },
    });

    await waitFor(() => {
      expect(screen.getByText('I drink black pour-over.')).toBeTruthy();
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Save Changes' }));

    await waitFor(() => {
      expect(screen.getByText(/server rev 5/i)).toBeTruthy();
    });
  });

  it('renders Graph tab contradictions and resolves pinned conflict', async () => {
    let resolvedPayload: JsonObject | null = null;

    testServer.use(
      http.get('/v1/memory/scopes', () => HttpResponse.json({ scopes: ['global', 'repo:fleet'] })),
      http.get('/v1/memory/graph', () =>
        HttpResponse.json({
          nodes: [
            {
              id: 10,
              scope: 'global',
              key: 'package-manager',
              kind: 'preference',
              status: 'active',
              pinned: true,
              summary: 'Use pnpm',
              body: 'Prefer pnpm.',
              source: 'human',
              revision: 1,
            },
            {
              id: 11,
              scope: 'global',
              key: 'package-manager-conflict-1',
              kind: 'preference',
              status: 'active',
              pinned: false,
              summary: 'Use bun instead',
              body: 'Session switched to bun.',
              source: 'reflector',
              revision: 1,
            },
          ],
          edges: [
            {
              id: 77,
              src_id: 11,
              rel: 'contradicts',
              dst_id: 10,
              weight: 1,
              reason: 'Newer session prefers bun',
              source: 'reflector',
              created_at: '2026-12-20T00:00:00Z',
              src_scope: 'global',
              src_key: 'package-manager-conflict-1',
              src_kind: 'preference',
              src_summary: 'Use bun instead',
              dst_scope: 'global',
              dst_key: 'package-manager',
              dst_kind: 'preference',
              dst_summary: 'Use pnpm',
            },
          ],
          contradictions: [
            {
              edge_id: 77,
              reason: 'Newer session prefers bun',
              created_at: '2026-12-20T00:00:00Z',
              challenger_id: 11,
              challenger_scope: 'global',
              challenger_key: 'package-manager-conflict-1',
              challenger_kind: 'preference',
              challenger_summary: 'Use bun instead',
              pinned_id: 10,
              pinned_scope: 'global',
              pinned_key: 'package-manager',
              pinned_kind: 'preference',
              pinned_summary: 'Use pnpm',
            },
          ],
        })
      ),
      http.post('/v1/memory/contradictions/:id/resolve', async ({ request }) => {
        resolvedPayload = readJsonObject(await request.json());

        return HttpResponse.json({ ok: true });
      })
    );

    render(MemoryView, { props: { subRoute: 'graph' } });

    await waitFor(() => {
      expect(screen.getByText(/Pinned Contradiction\(s\) Need Resolution/)).toBeTruthy();
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Keep Pinned' }));

    await waitFor(() => {
      expect(resolvedPayload).toEqual({ resolution: 'keep_pinned' });
    });
  });

  it('renders Observations tab log, unreflected buffer, and transcript recall search', async () => {
    testServer.use(
      http.get('/v1/memory/scopes', () => HttpResponse.json({ scopes: ['global', 'repo:fleet'] })),
      http.get('/v1/memory/observations', () =>
        HttpResponse.json({
          observations: [
            {
              id: 501,
              scope: 'repo:fleet',
              source_kind: 'agent_session',
              source_id: 'sess-42',
              priority: 'high',
              observed_at: '2026-12-20T01:00:00Z',
              body: 'Switched memory engine to SQLite graph with activation decay.',
              token_est: 24,
              after_seq: 0,
              through_seq: 10,
              created_at: '2026-12-20T01:00:00Z',
            },
          ],
          unreflected: [
            {
              scope: 'repo:fleet',
              count: 1,
              token_est: 24,
              oldest_at: '2026-12-20T01:00:00Z',
              latest_at: '2026-12-20T01:00:00Z',
            },
          ],
        })
      ),
      http.get('/v1/assistant/recall', () =>
        HttpResponse.json({
          hits: [
            {
              message_id: 44,
              channel_id: 'general',
              topic_id: 'top-old',
              topic_title: 'Earlier Deploy',
              role: 'assistant',
              snippet: 'Rolled back gateway to v2.1',
              created_at: '2026-12-19T12:00:00Z',
            },
          ],
        })
      )
    );

    render(MemoryView, { props: { subRoute: 'observations' } });

    await waitFor(() => {
      expect(screen.getByText(/Switched memory engine to SQLite graph/)).toBeTruthy();
      expect(screen.getByText('sess-42')).toBeTruthy();
    });

    await fireEvent.input(screen.getByLabelText('Recall search query'), {
      target: { value: 'gateway' },
    });
    await fireEvent.click(screen.getByRole('button', { name: 'Search Recall' }));

    await waitFor(() => {
      expect(screen.getByText('Rolled back gateway to v2.1')).toBeTruthy();
    });
  });
});
