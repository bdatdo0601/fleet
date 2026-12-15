// oxlint-disable landmines/colocated-tests -- component integration test exercises ChatBriefingDrawer
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { getStringProp, parseJsonObject } from '../../lib/decode';
import { appStore } from '../../lib/stores/app.svelte';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import ToastContainer from '../ToastContainer.svelte';
import ChatBriefingDrawer from './ChatBriefingDrawer.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();

  while (appStore.toasts.length > 0) {
    appStore.dismissToast(appStore.toasts[0].id);
  }
});

describe('ChatBriefingDrawer', () => {
  it('renders action and grouped FYI briefings, runs 1-tap actions, and supports scoped clearing', async () => {
    const now = Date.now();
    const iso = (offsetMs: number) => new Date(now + offsetMs).toISOString();

    let boardItems = [
      {
        digest_id: 'lb-act-1',
        category: 'github',
        severity: 'error',
        subject: 'github:fleet/app#88',
        title: 'Main CI workflow failed',
        summary: 'Unit test job exited 1',
        channel_id: 'work',
        group_key: 'repo:fleet/app',
        group_label: 'app',
        urgency: 'action',
        ignore_item_target: 'github:fleet/app#88',
        ignore_source_target: 'github:fleet/app#88',
        event_count: 1,
        created_at: iso(-15 * 60_000),
        updated_at: iso(-15 * 60_000),
        expires_at: iso(23 * 60 * 60_000),
      },
      {
        digest_id: 'lb-fyi-1',
        category: 'slack',
        severity: 'info',
        subject: 'slack:T1:C9:m1',
        title: 'Design sync notes',
        summary: 'Figma link shared',
        channel_id: 'general',
        group_key: 'conv:slack:T1:C9',
        group_label: 'Slack',
        urgency: 'fyi',
        ignore_item_target: 'slack:T1:C9:m1',
        ignore_source_target: 'slack:T1:C9*',
        event_count: 1,
        created_at: iso(-10 * 60_000),
        updated_at: iso(-10 * 60_000),
        expires_at: iso(3 * 60 * 60_000),
      },
      {
        digest_id: 'lb-fyi-2',
        category: 'slack',
        severity: 'info',
        subject: 'slack:T1:C9:m2',
        title: 'Button spacing tweak',
        summary: 'Adjusted mobile padding',
        channel_id: 'general',
        group_key: 'conv:slack:T1:C9',
        group_label: 'Slack',
        urgency: 'fyi',
        ignore_item_target: 'slack:T1:C9:m2',
        ignore_source_target: 'slack:T1:C9*',
        event_count: 1,
        created_at: iso(-8 * 60_000),
        updated_at: iso(-8 * 60_000),
        expires_at: iso(3 * 60 * 60_000),
      },
      {
        digest_id: 'lb-fyi-3',
        category: 'slack',
        severity: 'info',
        subject: 'slack:T1:C9:m3',
        title: 'Lunch poll reminder',
        summary: 'Pick sushi or tacos',
        channel_id: 'general',
        group_key: 'conv:slack:T1:C9',
        group_label: 'Slack',
        urgency: 'fyi',
        ignore_item_target: 'slack:T1:C9:m3',
        ignore_source_target: 'slack:T1:C9*',
        event_count: 1,
        created_at: iso(-5 * 60_000),
        updated_at: iso(-5 * 60_000),
        expires_at: iso(45 * 60_000),
      },
    ];

    const actionReqs: Array<{ id: string; action: string; scope?: unknown; hours?: unknown }> = [];
    const clearReqs: Array<{ scope: string; group_key: string }> = [];

    const buildBoard = () => ({
      items: boardItems,
      counts: {
        total: boardItems.length,
        action: boardItems.filter((it) => it.urgency === 'action').length,
        fyi: boardItems.filter((it) => it.urgency !== 'action').length,
        deferred: 1,
      },
      max_items: 12,
      fyi_ttl_hours: 4,
      action_ttl_hours: 24,
    });

    testServer.use(
      http.get('/v1/assistant/briefing', () => HttpResponse.json(buildBoard())),
      http.post('/v1/assistant/digest/:id/action', async ({ params, request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        const id = String(params.id || '');
        const action = getStringProp(body, 'action');
        actionReqs.push({ id, action, scope: body.scope, hours: body.hours });
        boardItems = boardItems.filter((it) => it.digest_id !== id);

        if (action === 'open_thread') {
          return HttpResponse.json({
            ok: true,
            action,
            digest_id: id,
            channel_id: 'work',
            topic_id: 'top-ci-88',
          });
        }

        return HttpResponse.json({ ok: true, action, digest_id: id });
      }),
      http.post('/v1/assistant/briefing/clear', async ({ request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        const scope = getStringProp(body, 'scope');
        const groupKey = getStringProp(body, 'group_key');
        clearReqs.push({ scope, group_key: groupKey });

        const before = boardItems.length;

        if (scope === 'group') {
          boardItems = boardItems.filter(
            (it) => it.group_key.toLowerCase() !== groupKey.toLowerCase()
          );
        } else if (scope === 'fyi') {
          boardItems = boardItems.filter((it) => it.urgency === 'action');
        } else {
          boardItems = [];
        }

        return HttpResponse.json({
          ok: true,
          cleared: before - boardItems.length,
          board: buildBoard(),
        });
      })
    );

    const onFocusTopic = vi.fn();
    const onBadgeChange = vi.fn();
    const onOpenInbox = vi.fn();

    render(ToastContainer);
    render(ChatBriefingDrawer, {
      props: {
        active: true,
        onFocusTopic,
        onBadgeChange,
        onOpenInbox,
      },
    });

    await screen.findByText('Live · 1 action · 3 FYI · 1 deferred');
    await screen.findByText('Action needed (1)');
    await screen.findByText('Main CI workflow failed');
    await screen.findByText('Slack');
    expect(onBadgeChange).toHaveBeenCalledWith({ count: 4, actionCount: 1 });

    await fireEvent.click(screen.getAllByRole('button', { name: 'Open' })[0]);
    await waitFor(() => {
      expect(actionReqs).toContainEqual({
        id: 'lb-act-1',
        action: 'open_thread',
        scope: undefined,
        hours: undefined,
      });
    });
    expect(onFocusTopic).toHaveBeenCalledWith('top-ci-88', 'work');

    await fireEvent.click(screen.getByRole('button', { name: /Slack/ }));
    await screen.findByText('Design sync notes');
    await screen.findByText(/exp 45m/);

    await fireEvent.click(screen.getAllByRole('button', { name: 'Mute this item' })[0]);
    await waitFor(() => {
      expect(actionReqs).toContainEqual({
        id: 'lb-fyi-1',
        action: 'ignore_events',
        scope: 'item',
        hours: 24,
      });
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Clear' }));
    await waitFor(() => {
      expect(clearReqs).toContainEqual({ scope: 'group', group_key: 'conv:slack:t1:c9' });
    });

    await screen.findByText('All clear — no active briefings. FYI auto-expires after 4h (max 12).');
    expect(onBadgeChange).toHaveBeenLastCalledWith({ count: 0, actionCount: 0 });
  });
});
