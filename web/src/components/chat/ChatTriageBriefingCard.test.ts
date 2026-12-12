// oxlint-disable landmines/colocated-tests -- component integration test exercises ChatTriageBriefingCard
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { getStringProp, parseJsonObject } from '../../lib/decode';
import { appStore } from '../../lib/stores/app.svelte';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import ToastContainer from '../ToastContainer.svelte';
import ChatTriageBriefingCard from './ChatTriageBriefingCard.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();

  while (appStore.toasts.length > 0) {
    appStore.dismissToast(appStore.toasts[0].id);
  }
});

describe('ChatTriageBriefingCard', () => {
  it('resolves items independently and focuses spawned topic without affecting siblings', async () => {
    const captured: Array<{ id: string; action: string; message_id: unknown }> = [];

    testServer.use(
      http.post('/v1/assistant/digest/:id/action', async ({ params, request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        const id = String(params.id || '');
        const action = getStringProp(body, 'action');
        captured.push({ id, action, message_id: body.message_id });

        if (action === 'open_thread') {
          return HttpResponse.json({
            ok: true,
            action,
            digest_id: id,
            channel_id: 'general',
            topic_id: 'top-pr-77',
            topic_slug: 'pr-77-review',
          });
        }

        if (action === 'snooze') {
          return HttpResponse.json({
            ok: true,
            action,
            digest_id: id,
            hold_until: '2026-12-12T22:00:00Z',
          });
        }

        return HttpResponse.json({ ok: true, action, digest_id: id });
      })
    );

    const onFocusTopic = vi.fn();

    render(ToastContainer);
    render(ChatTriageBriefingCard, {
      props: {
        title: 'Triage Briefing (2 items)',
        messageId: 901,
        onFocusTopic,
        data: {
          items: [
            {
              digest_id: 'dg-brief-1',
              category: 'github',
              severity: 'warn',
              title: 'PR #77 review needed',
              summary: 'Check API contract changes.',
              status: 'open',
              channel_id: 'general',
            },
            {
              digest_id: 'dg-brief-2',
              category: 'slack',
              severity: 'info',
              title: 'Team lunch thread',
              summary: 'Picking spot for Friday.',
              status: 'open',
              channel_id: 'general',
            },
          ],
        },
      },
    });

    await screen.findByText('PR #77 review needed');
    await screen.findByText('Team lunch thread');

    const openBtns = screen.getAllByRole('button', { name: 'Open thread' });
    expect(openBtns).toHaveLength(2);
    await fireEvent.click(openBtns[0]);

    await waitFor(() => {
      expect(captured).toHaveLength(1);
    });
    expect(captured[0]).toEqual({ id: 'dg-brief-1', action: 'open_thread', message_id: 901 });
    expect(onFocusTopic).toHaveBeenCalledWith('top-pr-77');

    const slugBtn = await screen.findByRole('button', { name: '$pr-77-review' });
    await fireEvent.click(slugBtn);
    expect(onFocusTopic).toHaveBeenCalledTimes(2);

    const doneBtns = screen.getAllByRole('button', { name: 'Done' });
    expect(doneBtns).toHaveLength(1);
    await fireEvent.click(doneBtns[0]);

    await waitFor(() => {
      expect(captured).toHaveLength(2);
    });
    expect(captured[1]).toEqual({ id: 'dg-brief-2', action: 'done', message_id: 901 });
    await screen.findByText('Done');
  });
});
