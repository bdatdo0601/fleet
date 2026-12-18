import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  mockMethodJson,
  mockPostJson,
  setupFleetTestServer,
  testServer,
} from '../../../test-server.test-utils';
import ToastContainer from '../../ToastContainer.svelte';
import SessionOwnershipBar from './SessionOwnershipBar.svelte';

setupFleetTestServer();

afterEach(cleanup);

describe('SessionOwnershipBar', () => {
  it('displays standalone state, opens a topic, and supports attaching to a briefing', async () => {
    const onOwnerChanged = vi.fn();

    const createdTopicPromise = mockPostJson('/v1/assistant/topics', {
      topic: { id: 'top-sess-1', channel_id: 'general', slug: 'session-worker-1' },
    });

    const attachedBriefingPromise = mockPostJson('/v1/assistant/briefing/:id/sessions', {
      ok: true,
    });

    testServer.use(
      http.get('/v1/assistant/topics', () => HttpResponse.json({ topics: [] })),
      http.get('/v1/assistant/briefing', () =>
        HttpResponse.json({
          items: [
            {
              digest_id: 'br-watch-1',
              headline: 'Watching agent worker-1',
              category: 'agent',
              severity: 'warn',
              urgency: 'action',
              status: 'watching',
              channel_id: 'work',
              group_key: 'agent',
              group_label: 'Agents',
              event_count: 1,
              created_at: new Date().toISOString(),
              updated_at: new Date().toISOString(),
            },
          ],
          counts: { total: 1, action: 1, fyi: 0, deferred: 0 },
          max_items: 24,
        })
      )
    );

    render(ToastContainer);
    render(SessionOwnershipBar, {
      props: {
        sessionId: 'mac:claude:worker-1',
        sessionName: 'worker-1',
        owner: undefined,
        onOwnerChanged,
      },
    });

    await screen.findByText('Standalone');
    await fireEvent.click(screen.getByRole('button', { name: 'Open topic' }));

    const createdReq = await createdTopicPromise;
    expect(createdReq).toMatchObject({
      session_id: 'mac:claude:worker-1',
      channel: 'general',
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Attach…' }));
    await screen.findByText('Watching agent worker-1');
    await fireEvent.click(screen.getByRole('button', { name: 'Save' }));

    const attachReq = await attachedBriefingPromise;
    expect(attachReq).toMatchObject({ session_id: 'mac:claude:worker-1' });
  });

  it('supports detaching from an existing topic owner', async () => {
    const onOwnerChanged = vi.fn();

    const detachPromise = mockMethodJson('delete', '/v1/assistant/topics/:tid/sessions/:sid', {
      ok: true,
    });

    render(ToastContainer);
    render(SessionOwnershipBar, {
      props: {
        sessionId: 'mac:claude:worker-2',
        owner: {
          session_id: 'mac:claude:worker-2',
          owner_kind: 'topic',
          owner_id: 'top-owned-1',
          channel_id: 'work',
          topic_slug: 'deploy-fix',
          topic_title: 'Deploy Fix',
        },
        onOwnerChanged,
      },
    });

    await screen.findByRole('button', { name: 'Topic $deploy-fix' });
    await fireEvent.click(screen.getByRole('button', { name: 'Detach' }));
    await expect(detachPromise).resolves.toBeDefined();
  });
});
