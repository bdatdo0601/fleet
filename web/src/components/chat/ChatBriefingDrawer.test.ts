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
  it('merges channel groups, summarizes generic titles cleanly, expands actions on tap, and supports scoped clearing', async () => {
    const now = Date.now();
    const iso = (offsetMs: number) => new Date(now + offsetMs).toISOString();

    let boardItems = [
      {
        digest_id: 'lb-act-1',
        category: 'github',
        severity: 'error',
        subject: 'github:fleet/app#88',
        title: 'Main CI workflow failed',
        brief_line: 'Main CI failed on unit tests (#88)',
        summary: 'Unit test job exited 1 in CI workflow.',
        suggested_action: 'Inspect CI logs for failing package',
        briefing_state: 'open',
        next_check_at: iso(120 * 60_000),
        channel_id: 'work',
        group_key: 'repo:fleet/app',
        group_label: 'app',
        urgency: 'action',
        ignore_item_target: 'github:fleet/app#88',
        ignore_source_target: 'github:fleet/app#88',
        event_count: 1,
        created_at: iso(-15 * 60_000),
        updated_at: iso(-15 * 60_000),
      },
      {
        digest_id: 'lb-slack-warn',
        category: 'slack',
        severity: 'warn',
        subject: 'slack:T1:C9:w1',
        title: 'Slack mention in #eng',
        brief_line: 'Alice asked for approval on deploy PR in #eng',
        summary: 'Full Slack message: Need sign-off before freeze.',
        suggested_action: 'Reply in thread or approve rollout',
        briefing_state: 'needs_input',
        next_check_at: iso(45 * 60_000),
        channel_id: 'general',
        group_key: 'conv:slack:T1:C9:t1',
        group_label: 'Slack · #eng',
        urgency: 'action',
        ignore_stream_target: 'slack.message',
        ignore_item_target: 'slack:T1:C9:w1',
        ignore_source_target: 'slack:T1:C9:*',
        event_count: 1,
        created_at: iso(-12 * 60_000),
        updated_at: iso(-12 * 60_000),
      },
      {
        digest_id: 'lb-fyi-1',
        category: 'slack',
        severity: 'info',
        subject: 'slack:T1:C9:m1',
        title: 'Slack message in #eng',
        brief_line: '',
        summary: 'Figma link shared for mobile spacing tweaks.',
        channel_id: 'general',
        group_key: 'conv:slack:T1:C9:t2',
        group_label: 'Slack · #eng',
        urgency: 'fyi',
        ignore_item_target: 'slack:T1:C9:m1',
        ignore_source_target: 'slack:T1:C9:*',
        event_count: 1,
        created_at: iso(-10 * 60_000),
        updated_at: iso(-10 * 60_000),
      },
      {
        digest_id: 'lb-fyi-2',
        category: 'slack',
        severity: 'info',
        subject: 'slack:T1:C9:m2',
        title: 'Button spacing tweak',
        brief_line: 'Adjusted mobile padding on buttons',
        summary: 'Adjusted mobile padding',
        channel_id: 'general',
        group_key: 'conv:slack:T1:C9',
        group_label: 'Slack · #eng',
        urgency: 'fyi',
        ignore_item_target: 'slack:T1:C9:m2',
        ignore_source_target: 'slack:T1:C9:*',
        event_count: 1,
        created_at: iso(-8 * 60_000),
        updated_at: iso(-8 * 60_000),
      },
    ];

    const actionReqs: Array<{ id: string; action: string; scope?: unknown; hours?: unknown }> = [];
    const clearReqs: Array<{ scope: string; group_key: string }> = [];

    const buildBoard = () => ({
      items: boardItems,
      morning: ['lb-slack-warn'],
      counts: {
        total: boardItems.length,
        action: boardItems.filter((it) => it.urgency === 'action').length,
        fyi: boardItems.filter((it) => it.urgency !== 'action').length,
        deferred: 1,
      },
      max_items: 12,
      recheck_policy: 'active',
    });

    testServer.use(
      http.get('/v1/assistant/briefing', () => HttpResponse.json(buildBoard())),
      http.post('/v1/assistant/digest/:id/action', async ({ params, request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        const id = String(params.id || '');
        const action = getStringProp(body, 'action');
        actionReqs.push({ id, action, scope: body.scope, hours: body.hours });
        boardItems = boardItems.filter((it) => it.digest_id !== id);

        if (action === 'open_thread' || action === 'investigate') {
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
            (it) => !it.group_key.toLowerCase().startsWith(groupKey.toLowerCase())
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

    await screen.findByText('Live · 2 action · 2 FYI · 1 deferred');
    await screen.findByText('Urgent (1)');
    await screen.findByText('Main CI failed on unit tests (#88)');
    expect(screen.getAllByText('Slack · #eng')).toHaveLength(1);
    await screen.findByText('Morning catch-up · 1 overnight');
    await screen.findByText('Figma link shared for mobile spacing tweaks.');
    expect(screen.queryByRole('button', { name: 'Thread' })).toBeNull();
    expect(screen.queryByText('Full Slack message: Need sign-off before freeze.')).toBeNull();
    expect(onBadgeChange).toHaveBeenCalledWith({ count: 4, actionCount: 2 });

    await fireEvent.click(
      screen.getByRole('button', { name: 'Alice asked for approval on deploy PR in #eng' })
    );
    await screen.findByText('Full Slack message: Need sign-off before freeze.');
    await screen.findByText('Reply in thread or approve rollout');
    await screen.findByText(/recheck 45m/);
    expect(screen.getByRole('button', { name: 'Thread' })).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: 'More briefing actions' }));
    expect(screen.getByText('Mute target · slack:T1:C9:w1')).toBeTruthy();
    expect(screen.getByText('Source · slack:T1:C9:*')).toBeTruthy();
    await fireEvent.click(screen.getByRole('menuitem', { name: 'Mute entire stream forever…' }));
    expect(appStore.activeModal?.confirmMessage).toContain(
      'slack.message event across all accounts'
    );
    appStore.resolveConfirm(false);
    expect(actionReqs).toHaveLength(0);
    await fireEvent.click(screen.getByRole('button', { name: 'More briefing actions' }));
    await fireEvent.click(screen.getByRole('menuitem', { name: 'Mute this item (24h)' }));
    await waitFor(() => {
      expect(actionReqs).toContainEqual({
        id: 'lb-slack-warn',
        action: 'ignore_events',
        scope: 'item',
        hours: 24,
      });
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Investigate' }));
    await waitFor(() => {
      expect(actionReqs).toContainEqual({
        id: 'lb-act-1',
        action: 'investigate',
        scope: undefined,
        hours: undefined,
      });
    });
    expect(onFocusTopic).toHaveBeenCalledWith('top-ci-88', 'work');

    await fireEvent.click(screen.getByRole('button', { name: 'Clear' }));
    await waitFor(() => {
      expect(clearReqs).toContainEqual({ scope: 'group', group_key: 'conv:slack:t1:c9' });
    });

    await screen.findByText(
      'All clear — no active briefings. Action items stay live until resolved · FYI items clear automatically.'
    );
    expect(onBadgeChange).toHaveBeenLastCalledWith({ count: 0, actionCount: 0 });
  });

  it('renders ongoing linked topic chips and supports spawning a new thread', async () => {
    const now = Date.now();
    const iso = (offsetMs: number) => new Date(now + offsetMs).toISOString();
    const actionReqs: Array<{ id: string; action: string; force_new_topic: unknown }> = [];

    const board = {
      items: [
        {
          digest_id: 'lb-linked-1',
          category: 'github',
          severity: 'warn',
          subject: 'bdatdo0601/fleet#217',
          title: 'PR #217 review requested',
          brief_line: 'PR #217 needs review',
          summary: 'Review CI & changes.',
          channel_id: 'work',
          group_key: 'github',
          group_label: 'GitHub',
          urgency: 'action',
          status: 'investigating',
          event_count: 1,
          created_at: iso(-5 * 60_000),
          updated_at: iso(-5 * 60_000),
          linked_topics: [
            {
              topic_id: 'top-linked-a',
              channel_id: 'work',
              slug: 'pr-217-ci',
              title: 'PR 217 CI',
              status: 'ongoing',
            },
            {
              topic_id: 'top-closed-b',
              channel_id: 'work',
              slug: 'pr-217-old',
              title: 'Old closed topic',
              status: 'done',
            },
          ],
        },
      ],
      counts: { total: 1, action: 1, fyi: 0, deferred: 0 },
      max_items: 12,
      recheck_policy: 'active',
    };

    testServer.use(
      http.get('/v1/assistant/briefing', () => HttpResponse.json(board)),
      http.post('/v1/assistant/digest/:id/action', async ({ params, request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        const id = String(params.id || '');
        const action = getStringProp(body, 'action');
        actionReqs.push({ id, action, force_new_topic: body.force_new_topic });

        return HttpResponse.json({
          ok: true,
          action,
          digest_id: id,
          channel_id: 'work',
          topic_id: 'top-linked-new',
        });
      })
    );

    const onFocusTopic = vi.fn();

    render(ToastContainer);
    render(ChatBriefingDrawer, {
      props: {
        active: true,
        onFocusTopic,
      },
    });

    const chip = await screen.findByRole('button', { name: '$pr-217-ci' });
    expect(screen.queryByRole('button', { name: '$pr-217-old' })).toBeNull();

    await fireEvent.click(chip);
    expect(onFocusTopic).toHaveBeenCalledWith('top-linked-a', 'work');

    await fireEvent.click(screen.getByText('PR #217 needs review'));
    const newThreadBtn = await screen.findByRole('button', { name: 'New thread' });
    await fireEvent.click(newThreadBtn);

    await waitFor(() => {
      expect(actionReqs).toContainEqual({
        id: 'lb-linked-1',
        action: 'open_thread',
        force_new_topic: true,
      });
    });

    expect(await screen.findByText('PR #217 needs review')).toBeTruthy();
  });

  it('displays FYI expiry hints and refreshes when SSE signals briefing pruning', async () => {
    const now = Date.now();
    const iso = (offsetMs: number) => new Date(now + offsetMs).toISOString();

    let boardItems = [
      {
        digest_id: 'lb-act-keep',
        category: 'github',
        severity: 'warn',
        subject: 'github:fleet/app#12',
        title: 'Action card without expiry',
        brief_line: 'Needs review on PR #12',
        summary: 'Review requested on PR #12.',
        channel_id: 'work',
        group_key: 'repo:fleet/app',
        group_label: 'app',
        urgency: 'action',
        expires_at: iso(60 * 60_000),
        event_count: 1,
        created_at: iso(-5 * 60_000),
        updated_at: iso(-5 * 60_000),
      },
      {
        digest_id: 'lb-fyi-exp',
        category: 'infra',
        severity: 'info',
        subject: 'infra:deploy-1',
        title: 'Staging rollout started',
        brief_line: 'Staging rollout started for v2',
        summary: 'Rolling out v2 to staging.',
        channel_id: 'general',
        group_key: 'infra:deploy-1',
        group_label: 'Infra',
        urgency: 'fyi',
        expires_at: iso(45 * 60_000),
        expiry_condition: 'Deploy finishes',
        event_count: 1,
        created_at: iso(-2 * 60_000),
        updated_at: iso(-2 * 60_000),
      },
    ];

    testServer.use(
      http.get('/v1/assistant/briefing', () =>
        HttpResponse.json({
          items: boardItems,
          counts: {
            total: boardItems.length,
            action: boardItems.filter((it) => it.urgency === 'action').length,
            fyi: boardItems.filter((it) => it.urgency !== 'action').length,
            deferred: 0,
          },
          max_items: 24,
          fyi_ttl_hours: 24,
          recheck_policy: 'active',
        })
      )
    );

    render(ChatBriefingDrawer, {
      props: { active: true },
    });

    await screen.findByText('Staging rollout started for v2');
    expect(screen.getAllByText('exp 45m')).toHaveLength(1);
    expect(screen.queryByText('exp 1h')).toBeNull();

    await fireEvent.click(screen.getByText('Staging rollout started for v2'));
    await screen.findByText(/auto-clears: Deploy finishes/);

    boardItems = boardItems.filter((it) => it.digest_id !== 'lb-fyi-exp');
    window.dispatchEvent(
      new CustomEvent('fleet-sse', {
        detail: { type: 'attention_updated', data: { kind: 'briefing_pruned', count: 1 } },
      })
    );

    await waitFor(() => {
      expect(screen.queryByText('Staging rollout started for v2')).toBeNull();
    });
    expect(screen.getByText('Needs review on PR #12')).toBeTruthy();
  });
});
