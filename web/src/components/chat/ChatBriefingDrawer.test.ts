// oxlint-disable landmines/colocated-tests -- component integration test exercises ChatBriefingDrawer
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { getStringProp, parseJsonObject } from '../../lib/decode';
import { appStore } from '../../lib/stores/app.svelte';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import ModalHost from '../ModalHost.svelte';
import ToastContainer from '../ToastContainer.svelte';
import ChatBriefingDrawer from './ChatBriefingDrawer.svelte';

setupFleetTestServer();

afterEach(() => {
  appStore.closeModal();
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
        external_links: [
          {
            rel: 'source',
            provider: 'slack',
            label: 'Slack #eng',
            url: 'https://acme.slack.com/archives/C9/p1',
            app_urls: { default: 'slack://channel?team=T1&id=C9' },
          },
        ],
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
      http.post('/v1/assistant/briefing/:id/action', async ({ params, request }) => {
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
    const slackAppLink = screen.getByRole('link', { name: /^Slack #eng$/ });
    expect(slackAppLink.getAttribute('href')).toBe('slack://channel?team=T1&id=C9');
    expect(slackAppLink.getAttribute('target')).toBeNull();
    expect(slackAppLink.getAttribute('rel')).toBeNull();
    const slackWebLink = screen.getByRole('link', { name: 'Slack #eng (Open in browser)' });
    expect(slackWebLink.getAttribute('href')).toBe('https://acme.slack.com/archives/C9/p1');
    expect(slackWebLink.getAttribute('target')).toBe('_blank');
    expect(slackWebLink.getAttribute('rel')).toBe('noopener noreferrer');
    expect(onBadgeChange).toHaveBeenCalledWith({ count: 4, actionCount: 2 });

    await fireEvent.click(
      screen.getByRole('button', { name: 'Alice asked for approval on deploy PR in #eng' })
    );
    await screen.findByText('Full Slack message: Need sign-off before freeze.');
    await screen.findByText('Reply in thread or approve rollout');
    await screen.findByText(/recheck 45m/);
    expect(screen.getByRole('button', { name: 'Thread' })).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: 'More briefing actions' }));
    expect(screen.getByRole('menuitem', { name: 'Control / Add Rule…' })).toBeTruthy();
    expect(screen.getByRole('menuitem', { name: 'Manage Triage Rules →' })).toBeTruthy();
    await fireEvent.click(screen.getByRole('menuitem', { name: 'Defer 4h' }));
    await waitFor(() => {
      expect(actionReqs).toContainEqual({
        id: 'lb-slack-warn',
        action: 'defer',
        scope: undefined,
        hours: 4,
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
          attached_sessions: [
            {
              session_id: 'laptop:codex:ci-runner',
              owner_kind: 'briefing',
              owner_id: 'lb-linked-1',
              source: 'direct',
            },
            {
              session_id: 'laptop:claude:pr-helper',
              owner_kind: 'topic',
              owner_id: 'top-linked-a',
              source: 'topic',
              topic_id: 'top-linked-a',
              topic_slug: 'pr-217-ci',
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
      http.post('/v1/assistant/briefing/:id/action', async ({ params, request }) => {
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

    const chip = await screen.findByRole('button', { name: /\$pr-217-ci/ });
    const closedChip = screen.getByRole('button', { name: /\$pr-217-old/ });
    expect(closedChip.textContent).toContain('done');
    expect(screen.getByText('ci-runner')).toBeTruthy();
    expect(screen.getByText('pr-helper')).toBeTruthy();
    expect(screen.getByText('(via $pr-217-ci)')).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Detach laptop:codex:ci-runner' })).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Detach laptop:claude:pr-helper' })).toBeNull();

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

  it('sorts groups and items by priority_score, renders P1/P2 + live_status badges, and toggles recently auto-cleared items', async () => {
    const now = Date.now();
    const iso = (offsetMs: number) => new Date(now + offsetMs).toISOString();

    const board = {
      items: [
        {
          digest_id: 'lb-low-newest',
          category: 'github',
          severity: 'info',
          subject: 'github:fleet/docs#1',
          title: 'Docs typo fix merged',
          brief_line: 'Docs PR merged cleanly',
          summary: 'Fixed README link.',
          live_status: 'Idle',
          priority_score: 42,
          channel_id: 'general',
          group_key: 'repo:fleet/docs',
          group_label: 'Docs',
          urgency: 'fyi',
          event_count: 1,
          created_at: iso(-1 * 60_000),
          updated_at: iso(-1 * 60_000),
        },
        {
          digest_id: 'lb-p1-act',
          category: 'github',
          severity: 'warn',
          subject: 'github:fleet/core#99',
          title: 'Release PR #99 deploy approval',
          brief_line: 'Approve release PR #99 deploy',
          summary: 'Production deploy window closes at 17:00 UTC.',
          suggested_action: 'Approve release workflow run',
          live_status: 'Needs approval',
          priority_score: 88,
          priority_reason: 'jev:critical · deadline today',
          watch_condition: 'PR #99 merged or deploy completed',
          channel_id: 'work',
          group_key: 'repo:fleet/core',
          group_label: 'Core',
          urgency: 'action',
          event_count: 2,
          created_at: iso(-20 * 60_000),
          updated_at: iso(-20 * 60_000),
        },
        {
          digest_id: 'lb-p2-act',
          category: 'slack',
          severity: 'warn',
          subject: 'slack:T1:C2:m1',
          title: 'Follow-up in #ops',
          brief_line: 'Bob asked about canary rollback window',
          summary: 'Need confirmation on rollback threshold.',
          suggested_action: 'Reply in #ops thread',
          live_status: 'Checking Slack',
          priority_score: 64,
          priority_reason: 'jev:high · slack',
          channel_id: 'work',
          group_key: 'conv:slack:T1:C2',
          group_label: 'Ops',
          urgency: 'action',
          event_count: 1,
          created_at: iso(-5 * 60_000),
          updated_at: iso(-5 * 60_000),
        },
      ],
      recently_cleared: [
        {
          digest_id: 'dg-clr-1',
          category: 'ci',
          channel_id: 'work',
          title: 'Staging deploy #412',
          brief_line: 'Staging deploy #412 verified',
          resolution_reason: 'Follow-up smoke suite passed',
          resolved_at: iso(-3 * 60_000),
        },
      ],
      counts: { total: 3, action: 2, fyi: 1, deferred: 0 },
      max_items: 24,
      recheck_policy: 'active',
    };

    testServer.use(http.get('/v1/assistant/briefing', () => HttpResponse.json(board)));

    render(ChatBriefingDrawer, { props: { active: true } });

    const p1Line = await screen.findByText('Approve release PR #99 deploy');
    const p2Line = await screen.findByText('Bob asked about canary rollback window');
    expect(p1Line.compareDocumentPosition(p2Line) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

    const p1Badge = await screen.findByText('P1');
    expect(p1Badge.getAttribute('title')).toContain('P1 (88)');
    await screen.findByText('P2');
    await screen.findByText('Needs approval');
    await screen.findByText('Checking Slack');

    await fireEvent.click(p1Line);
    expect(screen.queryByText(/P88/)).toBeNull();
    await screen.findByText(/jev:critical · deadline today/);
    await screen.findByText(/watching: PR #99 merged or deploy completed/);

    const clearedToggle = await screen.findByRole('button', {
      name: /Recently auto-cleared \(1\)/,
    });

    expect(screen.queryByText('Staging deploy #412 verified')).toBeNull();
    await fireEvent.click(clearedToggle);
    await screen.findByText('Staging deploy #412 verified');
    await screen.findByText('Follow-up smoke suite passed');
  });

  it('renders facts, open_loops, and lazily loaded Digest timeline when expanding a live briefing item', async () => {
    const now = Date.now();
    const iso = (offsetMs: number) => new Date(now + offsetMs).toISOString();

    const board = {
      items: [
        {
          id: 'br-split-1',
          digest_id: 'br-split-1',
          category: 'github',
          severity: 'warn',
          subject: 'github:fleet/app#77',
          trace_key: 'gh:pr:fleet/app#77',
          headline: 'Approve PR #77 deploy',
          title: 'Deploy PR #77 ready',
          brief_line: 'Approve PR #77 deploy',
          summary: 'PR #77 needs final deploy sign-off.',
          live_status: 'Waiting on review in #ops',
          priority_score: 84,
          priority_reason: 'triage · github',
          channel_id: 'work',
          group_key: 'repo:fleet/app',
          group_label: 'app',
          urgency: 'action',
          digest_count: 2,
          facts: ['CI passed on commit abc123', 'Artifact signed for rollout'],
          open_loops: [{ ask: 'Approve production deploy workflow', owner: 'user' }],
          event_count: 2,
          created_at: iso(-5 * 60_000),
          updated_at: iso(-5 * 60_000),
        },
      ],
      counts: { total: 1, action: 1, fyi: 0, deferred: 0 },
      max_items: 24,
      recheck_policy: 'active',
    };

    testServer.use(
      http.get('/v1/assistant/briefing', () => HttpResponse.json(board)),
      http.get('/v1/assistant/briefing/br-split-1/digests', () =>
        HttpResponse.json({
          digests: [
            {
              briefing_id: 'br-split-1',
              digest_id: 'dg-init-1',
              role: 'created',
              linked_at: iso(-10 * 60_000),
              title: 'PR #77 opened',
              summary: 'Opened by alice with the deploy manifest change.',
              triage_outcome: 'surfaced',
            },
            {
              briefing_id: 'br-split-1',
              digest_id: 'dg-upd-2',
              role: 'updated',
              linked_at: iso(-5 * 60_000),
              title: 'CI succeeded on PR #77',
              triage_outcome: 'updated_briefing',
            },
          ],
        })
      )
    );

    render(ModalHost);
    render(ChatBriefingDrawer, { props: { active: true } });

    const headline = await screen.findByText('Approve PR #77 deploy');
    await screen.findByText('Waiting on review in #ops');

    await fireEvent.click(headline);

    await screen.findByText('CI passed on commit abc123');
    await screen.findByText('Artifact signed for rollout');
    await screen.findByText('Approve production deploy workflow');

    const timelineBtn = await screen.findByRole('button', { name: /Timeline \(2 Digests\)/ });
    await fireEvent.click(timelineBtn);

    await screen.findByText('PR #77 opened');
    await screen.findByText('CI succeeded on PR #77');

    expect(screen.queryByText('Opened by alice with the deploy manifest change.')).toBeNull();
    const sourceToggles = screen.getAllByRole('button', { name: 'Show source text' });
    expect(sourceToggles).toHaveLength(1);
    await fireEvent.click(sourceToggles[0]);
    await screen.findByText('Opened by alice with the deploy manifest change.');

    await fireEvent.click(screen.getByRole('button', { name: 'Full text' }));
    const dialog = await screen.findByRole('dialog');
    await within(dialog).findByRole('heading', { name: 'Approve PR #77 deploy' });
    within(dialog).getByText('PR #77 needs final deploy sign-off.');
    within(dialog).getByText('Approve production deploy workflow');
    await within(dialog).findByText('Opened by alice with the deploy manifest change.');
    within(dialog).getByRole('button', { name: 'Copy text' });
  });

  it('groups expanded briefing links by provider and site, and drops a rolling digest link', async () => {
    const now = Date.now();
    const iso = (offsetMs: number) => new Date(now + offsetMs).toISOString();
    const longLabel = 'Checkpoint starvation in SQLite WAL mode and how to avoid writer stalls';
    const postedBodies: { action: string; item_url: string }[] = [];

    let boardItem = {
      digest_id: 'lb-links-1',
      category: 'rss',
      archetype: 'rolling_digest',
      severity: 'info',
      subject: 'interest:rss',
      title: 'Daily reading',
      brief_line: 'Reading: SQLite WAL, Go GC, and a related PR',
      summary: 'Storage and runtime posts tied to the fleet store work.',
      external_links: [
        { rel: 'source', provider: 'rss', label: longLabel, url: 'https://example.com/wal' },
        {
          rel: 'source',
          provider: 'github',
          label: 'fleet PR #12',
          url: 'https://github.com/o/fleet/pull/12',
        },
        { rel: 'source', provider: 'rss', label: 'GC pacing notes', url: 'https://example.com/gc' },
        { rel: 'source', provider: 'rss', label: 'Ad: webinar', url: 'https://ads.example.net/w' },
      ],
      channel_id: 'general',
      group_key: 'rss',
      group_label: 'Reading & RSS',
      urgency: 'fyi',
      event_count: 1,
      created_at: iso(-10 * 60_000),
      updated_at: iso(-10 * 60_000),
    };

    testServer.use(
      http.get('/v1/assistant/briefing', () =>
        HttpResponse.json({
          items: [boardItem],
          counts: { total: 1, action: 0, fyi: 1, deferred: 0 },
          max_items: 24,
          recheck_policy: 'active',
        })
      ),
      http.post('/v1/assistant/briefing/:id/action', async ({ request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        const itemUrl = getStringProp(body, 'item_url');
        postedBodies.push({ action: getStringProp(body, 'action'), item_url: itemUrl });
        boardItem = {
          ...boardItem,
          external_links: boardItem.external_links.filter((l) => l.url !== itemUrl),
        };

        return HttpResponse.json({ ok: true });
      })
    );

    render(ChatBriefingDrawer, { props: { active: true } });

    await fireEvent.click(
      await screen.findByRole('button', { name: 'Reading: SQLite WAL, Go GC, and a related PR' })
    );

    const linkList = await screen.findByLabelText('Briefing links');

    const headings = within(linkList)
      .getAllByRole('heading')
      .map((h) => h.textContent.trim());

    expect(headings).toEqual(['example.com · 2', 'GitHub', 'ads.example.net']);

    within(linkList).getByRole('link', { name: new RegExp(longLabel) });

    await fireEvent.click(
      within(linkList).getByRole('button', { name: 'Remove link Ad: webinar' })
    );

    await waitFor(() => {
      expect(postedBodies).toEqual([
        { action: 'drop_item', item_url: 'https://ads.example.net/w' },
      ]);
    });
    await waitFor(() => {
      expect(screen.queryByRole('link', { name: /Ad: webinar/ })).toBeNull();
    });
  });

  it('keeps briefing cards non-shrinking inside a min-h-0 vertical scroll container', async () => {
    const now = Date.now();
    const iso = (offsetMs: number) => new Date(now + offsetMs).toISOString();

    const groupedBoard = {
      items: [
        {
          digest_id: 'lb-scroll-urgent',
          category: 'github',
          severity: 'error',
          subject: 'github:fleet/app#101',
          title: 'Urgent CI failure on main',
          brief_line: 'Urgent CI failure on main (#101)',
          summary: 'Build failed on main.',
          channel_id: 'work',
          group_key: 'repo:fleet/app',
          group_label: 'App',
          urgency: 'action',
          event_count: 1,
          created_at: iso(-20 * 60_000),
          updated_at: iso(-20 * 60_000),
        },
        {
          digest_id: 'lb-scroll-g1-a',
          category: 'github',
          severity: 'warn',
          subject: 'github:fleet/core#201',
          title: 'Core PR #201 needs review',
          brief_line: 'Review Core PR #201',
          summary: 'Review pending.',
          channel_id: 'work',
          group_key: 'repo:fleet/core',
          group_label: 'Core',
          urgency: 'action',
          event_count: 1,
          created_at: iso(-15 * 60_000),
          updated_at: iso(-15 * 60_000),
        },
        {
          digest_id: 'lb-scroll-g1-b',
          category: 'github',
          severity: 'info',
          subject: 'github:fleet/core#202',
          title: 'Core PR #202 merged',
          brief_line: 'Core PR #202 merged',
          summary: 'Merged cleanly.',
          channel_id: 'work',
          group_key: 'repo:fleet/core',
          group_label: 'Core',
          urgency: 'fyi',
          event_count: 1,
          created_at: iso(-12 * 60_000),
          updated_at: iso(-12 * 60_000),
        },
        {
          digest_id: 'lb-scroll-g2-a',
          category: 'slack',
          severity: 'info',
          subject: 'slack:T1:C9:s1',
          title: 'Slack message in #ops',
          brief_line: 'Deploy window confirmed in #ops',
          summary: 'Window starts at 18:00 UTC.',
          channel_id: 'general',
          group_key: 'conv:slack:T1:C9',
          group_label: 'Slack · #ops',
          urgency: 'fyi',
          event_count: 1,
          created_at: iso(-10 * 60_000),
          updated_at: iso(-10 * 60_000),
        },
        {
          digest_id: 'lb-scroll-g2-b',
          category: 'slack',
          severity: 'info',
          subject: 'slack:T1:C9:s2',
          title: 'Slack message in #ops',
          brief_line: 'Canary metrics green in #ops',
          summary: 'Zero errors observed.',
          channel_id: 'general',
          group_key: 'conv:slack:T1:C9',
          group_label: 'Slack · #ops',
          urgency: 'fyi',
          event_count: 1,
          created_at: iso(-8 * 60_000),
          updated_at: iso(-8 * 60_000),
        },
      ],
      morning: ['lb-scroll-g1-a'],
      recently_cleared: [
        {
          digest_id: 'dg-scroll-clr-1',
          category: 'ci',
          channel_id: 'work',
          title: 'Nightly build #90',
          brief_line: 'Nightly build #90 green',
          resolution_reason: 'All checks passed',
          resolved_at: iso(-3 * 60_000),
        },
      ],
      counts: { total: 5, action: 2, fyi: 3, deferred: 0 },
      max_items: 24,
      recheck_policy: 'active',
    };

    testServer.use(http.get('/v1/assistant/briefing', () => HttpResponse.json(groupedBoard)));

    const { container } = render(ChatBriefingDrawer, { props: { active: true } });

    await screen.findByText('Urgent CI failure on main (#101)');
    await screen.findByText('Morning catch-up · 1 overnight');
    await screen.findByText('Canary metrics green in #ops');
    await screen.findByRole('button', { name: /Recently auto-cleared \(1\)/ });

    const scrollPane = container.querySelector('div.overflow-y-auto');
    expect(scrollPane).toBeTruthy();

    for (const cls of [
      'flex-1',
      'basis-0',
      'min-h-0',
      'min-w-0',
      'overflow-y-auto',
      'overflow-x-hidden',
      'overscroll-contain',
    ]) {
      expect(scrollPane?.classList.contains(cls)).toBe(true);
    }

    const toolbar = scrollPane?.previousElementSibling;
    expect(toolbar?.classList.contains('shrink-0')).toBe(true);

    const directSections = Array.from(scrollPane?.children ?? []).filter(
      (el) => el.tagName === 'SECTION'
    );

    expect(directSections).toHaveLength(5);

    for (const section of directSections) {
      expect(section.classList.contains('shrink-0')).toBe(true);
    }

    const groupCards = directSections.filter((el) => el.classList.contains('overflow-hidden'));
    expect(groupCards).toHaveLength(2);

    const articles = Array.from(container.querySelectorAll('article'));
    expect(articles).toHaveLength(5);

    for (const article of articles) {
      expect(article.classList.contains('shrink-0')).toBe(true);
    }

    cleanup();

    const flatBoard = {
      items: [groupedBoard.items[3]],
      counts: { total: 1, action: 0, fyi: 1, deferred: 0 },
      max_items: 24,
      recheck_policy: 'active',
    };

    testServer.use(http.get('/v1/assistant/briefing', () => HttpResponse.json(flatBoard)));

    const { container: flatContainer } = render(ChatBriefingDrawer, { props: { active: true } });

    await screen.findByText('Deploy window confirmed in #ops');

    const flatArticles = Array.from(flatContainer.querySelectorAll('article'));
    expect(flatArticles).toHaveLength(1);
    expect(flatArticles[0]?.classList.contains('shrink-0')).toBe(true);
  });

  it('groups legacy and normalized RSS briefings under Reading & RSS and renders RSS track badges', async () => {
    const nowMs = Date.now();
    const iso = (offsetMs: number) => new Date(nowMs + offsetMs).toISOString();

    const rssBoard = {
      items: [
        {
          digest_id: 'lb-rss-1',
          category: 'other',
          archetype: 'rolling_digest',
          rolling_key: 'rss:2026-12-18',
          severity: 'info',
          subject: 'interest:rss',
          title: 'Daily RSS digest',
          brief_line: 'Compiler and database performance deep dives',
          summary: 'Two engineering posts worth reading.',
          priority_reason: 'Matches systems programming focus',
          channel_id: 'general',
          group_key: 'bigboi.interest.synced:src-1',
          group_label: 'General',
          urgency: 'fyi',
          priority_score: 62,
          event_count: 1,
          tracks: [
            {
              id: 'trk-rss-1',
              briefing_id: 'lb-rss-1',
              trace_key: 'interest:rss',
              kind: 'rss',
              label: 'Lobsters & Pragmatic',
              status: 'active',
              trusted: false,
              link_source: 'triage_llm',
              created_at: iso(-20 * 60_000),
              updated_at: iso(-20 * 60_000),
            },
          ],
          created_at: iso(-20 * 60_000),
          updated_at: iso(-20 * 60_000),
        },
        {
          digest_id: 'lb-rss-2',
          category: 'rss',
          severity: 'info',
          subject: 'interest:source:src-2',
          title: 'Weekly systems feed',
          brief_line: 'Distributed consensus notes and storage benchmarks',
          summary: 'New benchmark walkthroughs.',
          channel_id: 'general',
          group_key: 'interest:source:src-2',
          group_label: 'RSS',
          urgency: 'fyi',
          priority_score: 58,
          event_count: 1,
          created_at: iso(-10 * 60_000),
          updated_at: iso(-10 * 60_000),
        },
      ],
      counts: { total: 2, action: 0, fyi: 2, deferred: 0 },
      max_items: 24,
      recheck_policy: 'active',
    };

    testServer.use(http.get('/v1/assistant/briefing', () => HttpResponse.json(rssBoard)));

    render(ChatBriefingDrawer, { props: { active: true } });

    await screen.findByText('Reading & RSS');
    const firstItem = await screen.findByText('Compiler and database performance deep dives');
    await screen.findByText('Distributed consensus notes and storage benchmarks');
    expect(screen.queryByText(/Why:/)).toBeNull();
    await fireEvent.click(firstItem);
    expect(screen.queryByText(/Tracks \(/)).toBeNull();
    await screen.findByText('Rolling digest');
    await screen.findByText(/Why: Matches systems programming focus/);
  });

  it('opens BriefingNoiseModal from Noise button and posts mark_noise with category, rule, and mute_source', async () => {
    const nowMs = Date.now();
    const iso = (offsetMs: number) => new Date(nowMs + offsetMs).toISOString();

    let boardItems = [
      {
        digest_id: 'lb-promo-1',
        category: 'mail',
        severity: 'info',
        subject: 'mail:promo-sender',
        title: '50% off summer sale!',
        brief_line: 'Flash sale newsletter promo',
        summary: 'Limited time discount on tools.',
        channel_id: 'general',
        group_key: 'mail:promo-sender',
        group_label: 'Mail',
        urgency: 'fyi',
        ignore_source_target: 'mail:promo-sender',
        event_count: 1,
        created_at: iso(-5 * 60_000),
        updated_at: iso(-5 * 60_000),
      },
    ];

    const postedBodies: {
      id: string;
      action: string;
      noise_category: string;
      policy_rule: string;
      mute_source: boolean;
    }[] = [];

    testServer.use(
      http.get('/v1/assistant/briefing', () =>
        HttpResponse.json({
          items: boardItems,
          counts: { total: boardItems.length, action: 0, fyi: boardItems.length, deferred: 0 },
          max_items: 24,
          recheck_policy: 'active',
        })
      ),
      http.post('/v1/assistant/briefing/:id/action', async ({ params, request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        postedBodies.push({
          id: String(params.id || ''),
          action: getStringProp(body, 'action'),
          noise_category: getStringProp(body, 'noise_category'),
          policy_rule: getStringProp(body, 'policy_rule'),
          mute_source: body.mute_source === true,
        });
        boardItems = boardItems.filter((it) => it.digest_id !== String(params.id || ''));

        return HttpResponse.json({ ok: true, action: getStringProp(body, 'action') });
      })
    );

    render(ModalHost);
    render(ToastContainer);
    render(ChatBriefingDrawer, { props: { active: true } });

    const card = await screen.findByRole('button', { name: 'Flash sale newsletter promo' });
    await fireEvent.click(card);
    await fireEvent.click(await screen.findByRole('button', { name: 'Noise' }));

    await fireEvent.click(await screen.findByRole('button', { name: 'Promo / Ad' }));
    await fireEvent.click(screen.getByLabelText('Also mute this sender/source (Stage 0 rule)'));
    await fireEvent.click(screen.getByRole('button', { name: 'Mark Noise & Save' }));

    await waitFor(() => {
      expect(postedBodies).toHaveLength(1);
    });
    expect(postedBodies[0]).toMatchObject({
      id: 'lb-promo-1',
      action: 'mark_noise',
      noise_category: 'promo',
      policy_rule: 'Never surface promotions, deals, or advertisements.',
      mute_source: true,
    });
  });

  it('prunes a single rolling digest fact via drop_item without closing the briefing card', async () => {
    const nowMs = Date.now();
    const iso = (offsetMs: number) => new Date(nowMs + offsetMs).toISOString();

    let boardItem = {
      digest_id: 'lb-roll-drop-1',
      category: 'rss',
      archetype: 'rolling_digest',
      rolling_key: 'rss:2026-12-18',
      severity: 'info',
      subject: 'interest:rss',
      title: 'Daily RSS digest',
      brief_line: 'Systems posts and one sponsored link',
      summary: 'Mixed feed digest.',
      facts: ['Great SQLite WAL internals post', 'Sponsored webinar announcement'],
      external_links: [
        {
          rel: 'source',
          provider: 'rss',
          label: 'SQLite WAL post',
          url: 'https://example.com/sqlite-wal',
        },
        {
          rel: 'source',
          provider: 'rss',
          label: 'Sponsored webinar',
          url: 'https://ads.example.com/webinar',
        },
      ],
      channel_id: 'general',
      group_key: 'interest:rss',
      group_label: 'RSS',
      urgency: 'fyi',
      event_count: 2,
      created_at: iso(-10 * 60_000),
      updated_at: iso(-10 * 60_000),
    };

    const postedBodies: { id: string; action: string; item_text: string }[] = [];

    testServer.use(
      http.get('/v1/assistant/briefing', () =>
        HttpResponse.json({
          items: [boardItem],
          counts: { total: 1, action: 0, fyi: 1, deferred: 0 },
          max_items: 24,
          recheck_policy: 'active',
        })
      ),
      http.post('/v1/assistant/briefing/:id/action', async ({ params, request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        const itemText = getStringProp(body, 'item_text');
        postedBodies.push({
          id: String(params.id || ''),
          action: getStringProp(body, 'action'),
          item_text: itemText,
        });
        boardItem = {
          ...boardItem,
          facts: boardItem.facts.filter((f) => f !== itemText),
        };

        return HttpResponse.json({ ok: true, action: getStringProp(body, 'action') });
      })
    );

    render(ToastContainer);
    render(ChatBriefingDrawer, { props: { active: true } });

    const card = await screen.findByRole('button', {
      name: 'Systems posts and one sponsored link',
    });

    await fireEvent.click(card);

    const dropButtons = await screen.findAllByRole('button', { name: 'Less like this' });
    expect(dropButtons).toHaveLength(2);
    await fireEvent.click(dropButtons[1]);

    await waitFor(() => {
      expect(postedBodies).toHaveLength(1);
    });
    expect(postedBodies[0]).toMatchObject({
      id: 'lb-roll-drop-1',
      action: 'drop_item',
      item_text: 'Sponsored webinar announcement',
    });
    await screen.findByText('Systems posts and one sponsored link');
    await screen.findByText(/Great SQLite WAL internals post/);
  });

  it('simplifies expanded multi-track CI briefings by hiding duplicate pills, collapsing CI links, and deduplicating facts and open loops', async () => {
    const now = Date.now();
    const iso = (offsetMs: number) => new Date(now + offsetMs).toISOString();

    const board = {
      items: [
        {
          digest_id: 'lb-ci-multi',
          category: 'github',
          severity: 'info',
          subject: 'bdatdo0601/fleet#274',
          title: 'PR #274 CI running',
          brief_line: 'fleet PR #274 CI: web-test green, test-go/lint-go running',
          summary:
            'Run 50635657983 on PR #274 finished release-build and lint-web while test-go and lint-go are still running.',
          suggested_action: 'No action needed; wait for remaining CI jobs and squash merge to land',
          channel_id: 'general',
          group_key: 'repo:bdatdo0601/fleet',
          group_label: 'bdatdo0601/fleet',
          urgency: 'fyi',
          event_count: 8,
          created_at: iso(-10 * 60_000),
          updated_at: iso(-2 * 60_000),
          facts: [
            'release-build and lint-web completed for run 50635657983',
            'test-go, lint-go and build still in progress',
            'Squash merge of PR #274 to main not yet landed',
          ],
          open_loops: [
            { ask: 'Confirm remaining jobs in run 50635657983 pass', owner: 'other' },
            { ask: 'Complete squash merge of PR #274 to main', owner: 'other' },
            { ask: 'Approve release tag publication', owner: 'user' },
            {
              ask: 'Confirm remaining jobs (test-go, lint-go, build) pass in run 50635657983',
              owner: 'other',
            },
            { ask: 'Complete squash merge to main', owner: 'other' },
            { ask: 'Wait for remaining CI jobs and squash merge to land', owner: 'other' },
          ],
          external_links: [
            {
              provider: 'github',
              label: 'CI',
              url: 'https://github.com/bdatdo0601/fleet/actions/runs/50635657983/job/1',
            },
            {
              provider: 'github',
              label: 'CI',
              url: 'https://github.com/bdatdo0601/fleet/actions/runs/50635657983/job/2',
            },
            {
              provider: 'github',
              label: 'CI',
              url: 'https://github.com/bdatdo0601/fleet/actions/runs/50635657983/job/3',
            },
            {
              provider: 'github',
              label: 'CI',
              url: 'https://github.com/bdatdo0601/fleet/actions/runs/50635657983/job/4',
            },
            {
              provider: 'github',
              label: 'CI',
              url: 'https://github.com/bdatdo0601/fleet/actions/runs/50635657983/job/5',
            },
            {
              provider: 'github',
              label: 'CI',
              url: 'https://github.com/bdatdo0601/fleet/actions/runs/50635657983/job/6',
            },
            {
              provider: 'github',
              label: 'CI',
              url: 'https://github.com/bdatdo0601/fleet/actions/runs/50635657983/job/7',
            },
            {
              provider: 'github',
              label: 'bdatdo0601/fleet',
              url: 'https://github.com/bdatdo0601/fleet',
            },
          ],
          tracks: [
            {
              id: 'trk-pr',
              briefing_id: 'lb-ci-multi',
              trace_key: 'gh:pr:bdatdo0601/fleet#274',
              kind: 'pr',
              label: 'PR #274',
              status: 'waiting',
              status_line: 'PR #274 synced; squash merge pending',
              trusted: false,
              link_source: 'deterministic',
              link_confidence: 1,
              created_at: iso(-10 * 60_000),
              updated_at: iso(-2 * 60_000),
            },
            {
              id: 'trk-ci',
              briefing_id: 'lb-ci-multi',
              trace_key: 'gh:ci:bdatdo0601/fleet#50635657983',
              kind: 'ci',
              label: 'Workflow job build',
              status: 'waiting',
              status_line: 'test-go and lint-go still running',
              trusted: false,
              link_source: 'deterministic',
              link_confidence: 1,
              external_links: [
                {
                  provider: 'github',
                  label: 'PR #274',
                  url: 'https://github.com/bdatdo0601/fleet/pull/274',
                },
              ],
              created_at: iso(-9 * 60_000),
              updated_at: iso(-2 * 60_000),
            },
          ],
        },
      ],
      counts: { total: 1, action: 0, fyi: 1, deferred: 0 },
      max_items: 24,
      recheck_policy: 'active',
    };

    testServer.use(http.get('/v1/assistant/briefing', () => HttpResponse.json(board)));

    render(ChatBriefingDrawer, { props: { active: true } });

    await screen.findByText('PR #274 · waiting');
    expect(screen.queryByRole('button', { name: '+ Session' })).toBeNull();

    await fireEvent.click(
      screen.getByRole('button', {
        name: 'fleet PR #274 CI: web-test green, test-go/lint-go running',
      })
    );

    expect(screen.queryByText('PR #274 · waiting')).toBeNull();
    expect(screen.queryByText('deterministic (100%)')).toBeNull();
    expect(screen.queryByText('test-go, lint-go and build still in progress')).toBeNull();
    await screen.findByText('Squash merge of PR #274 to main not yet landed');
    expect(screen.getByRole('button', { name: '+ Session' })).toBeTruthy();

    const linkBar = await screen.findByLabelText('Briefing links');
    expect(within(linkBar).getAllByRole('link', { name: /CI Run/ })).toHaveLength(1);
    within(linkBar).getByRole('link', { name: /bdatdo0601\/fleet/ });
    within(linkBar).getByRole('link', { name: /PR #274/ });

    await screen.findByText('Approve release tag publication');
    expect(screen.queryByText('Wait for remaining CI jobs and squash merge to land')).toBeNull();
    expect(screen.queryAllByText(/Complete squash merge/)).toHaveLength(1);
  });
});
