// oxlint-disable landmines/colocated-tests -- integration test exercises unified Memory v2 UI components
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

describe('Unified Memory Management v2 UI', () => {
  it('toggles memory policy and runs bulk suppress from Entries tab', async () => {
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
      http.get('/v1/assistant/memory/extractions', () =>
        HttpResponse.json({ extractions: [], pending: 2 })
      ),
      http.get('/v1/memory', () =>
        HttpResponse.json({
          memories: [
            {
              scope: 'assistant',
              key: 'coffee',
              kind: 'preference',
              tier: 'always',
              status: 'active',
              summary: 'Prefers black pour-over',
              body: 'Prefers black pour-over in the morning',
              source: 'assistant_extract',
              revision: 1,
              evidence_count: 2,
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
      expect(screen.getByText('2 ev')).toBeTruthy();
    });

    const readToggle = screen.getByLabelText('Agent Read Enabled');
    await fireEvent.click(readToggle);

    await waitFor(() => {
      expect(policySaved).toEqual({ enabled: true, agent_read_enabled: false });
    });

    await fireEvent.click(screen.getByLabelText('Select assistant/coffee'));
    await fireEvent.click(screen.getByRole('button', { name: 'Suppress' }));

    await waitFor(() => {
      expect(bulkReq).toMatchObject({
        action: 'suppress',
        items: [{ scope: 'assistant', key: 'coffee' }],
      });
    });
  });

  it('shows a 409 CAS conflict banner in MemoryDetailModal on stale save', async () => {
    testServer.use(
      http.get('/v1/memory/evidence', () =>
        HttpResponse.json({
          evidence: [
            {
              id: 1,
              scope: 'assistant',
              key: 'coffee',
              revision: 2,
              source_kind: 'chat_msg',
              channel_id: 'general',
              topic_id: 'top-1',
              msg_id: 9,
              excerpt: 'I drink black pour-over.',
            },
          ],
        })
      ),
      http.post('/v1/memory', () =>
        HttpResponse.json(
          { error: 'Revision conflict', code: 'revision_conflict', current_revision: 5 },
          { status: 409 }
        )
      )
    );

    render(MemoryDetailModal, {
      props: {
        scope: 'assistant',
        key: 'coffee',
        initialDetail: {
          memory: {
            scope: 'assistant',
            key: 'coffee',
            kind: 'preference',
            tier: 'always',
            status: 'active',
            summary: 'Pour-over',
            body: 'Black pour-over',
            source: 'human',
            revision: 2,
          },
          history: [],
        },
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

  it('renders Short-Term compactions, extraction queue, recall sandbox, and incognito count', async () => {
    testServer.use(
      http.get('/v1/memory/scopes', () => HttpResponse.json({ scopes: ['global', 'assistant'] })),
      http.get('/v1/memory/policy', () =>
        HttpResponse.json({ enabled: true, agent_read_enabled: true })
      ),
      http.get('/v1/assistant/compactions', () =>
        HttpResponse.json({
          compactions: [
            {
              id: 'cmp-1',
              channel_id: 'general',
              topic_id: 'top-long',
              context_epoch: 1,
              origin: 'proactive_bg',
              status: 'candidate',
              from_msg_id: 1,
              through_msg_id: 18,
              summary_markdown: 'Summary text',
              source_tokens: 4000,
              summary_tokens: 500,
              created_at: '2026-12-20T00:00:00Z',
            },
          ],
        })
      ),
      http.get('/v1/assistant/memory/extractions', () =>
        HttpResponse.json({ extractions: [], pending: 0 })
      ),
      http.get('/v1/assistant/topics', () =>
        HttpResponse.json({ topics: [{ id: 'top-inc', incognito: true }] })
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

    render(MemoryView, { props: { subRoute: 'shortterm' } });

    await waitFor(() => {
      expect(screen.getByText('top-long')).toBeTruthy();
      expect(screen.getByText('Incognito Topics: 1')).toBeTruthy();
      expect(screen.getByRole('button', { name: 'Discard Candidate' })).toBeTruthy();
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
