// oxlint-disable landmines/colocated-tests -- component integration test exercises ChatBriefingDrawer
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { getStringProp, parseJsonObject } from '../../lib/decode';
import type { LiveBriefingBoard } from '../../lib/triageTypes';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import ChatBriefingDrawer from './ChatBriefingDrawer.svelte';

setupFleetTestServer();

function makeBoard() {
  const now = new Date().toISOString();
  const soon = new Date(Date.now() + 30 * 60_000).toISOString();

  return {
    items: [
      {
        id: 'br-agent-1',
        digest_id: 'br-agent-1',
        category: 'agent',
        card_kind: 'agent_work',
        attention_kind: 'in_progress',
        workstream_key: 'iron-fillet',
        workstream_label: 'iron-fillet',
        goal_title: 'LTO Loading Indicator',
        headline: 'Hit typecheck error',
        title: 'LTO Loading Indicator',
        summary: 'Fixing typecheck error and project-lock-sheet bug.',
        live_status: 'Agent fixing',
        severity: 'warn',
        urgency: 'fyi',
        priority_score: 60,
        channel_id: 'general',
        group_key: 'repo:purplefish-ai/iron-fillet',
        group_label: 'purplefish-ai/iron-fillet',
        event_count: 2,
        created_at: now,
        updated_at: now,
      },
      {
        id: 'br-cal-1',
        digest_id: 'br-cal-1',
        category: 'calendar',
        card_kind: 'meeting',
        attention_kind: 'upcoming',
        workstream_key: 'recruiting',
        workstream_label: 'Recruiting',
        due_at: soon,
        headline: 'Parker Dodson Call',
        title: 'Parker Dodson Call',
        summary: 'Intro call at 1:30 PM ET.',
        severity: 'info',
        urgency: 'fyi',
        priority_score: 65,
        channel_id: 'general',
        group_key: 'calendar',
        group_label: 'Calendar',
        card_blocks: [
          {
            kind: 'vault_notes',
            title: 'Prep notes',
            data: {
              notes: [{ vault: 'primary', path: 'meetings/parker-prep.md', title: 'parker-prep' }],
            },
          },
        ],
        event_count: 1,
        created_at: now,
        updated_at: now,
      },
      {
        id: 'br-sig-1',
        digest_id: 'br-sig-1',
        category: 'signal',
        card_kind: 'message_thread',
        attention_kind: 'needs_you',
        workstream_key: 'personal',
        workstream_label: 'Personal & Social',
        headline: 'Fort Lee Crash meetup',
        title: 'Fort Lee Crash meetup',
        summary: 'Joe asks about JFK25 next week.',
        severity: 'info',
        urgency: 'action',
        priority_score: 75,
        channel_id: 'general',
        group_key: 'signal',
        group_label: 'Signal',
        card_blocks: [
          {
            kind: 'conversation',
            data: {
              provider: 'signal',
              room: 'Fort Lee Crash',
              awaiting_from: 'user',
              preview: 'meet up in JFK25 next week?',
            },
          },
        ],
        event_count: 1,
        created_at: now,
        updated_at: now,
      },
    ],
    workstreams: [
      {
        key: 'iron-fillet',
        label: 'iron-fillet',
        match_rules: { repos: ['purplefish-ai/iron-fillet'] },
        priority_bias: 'normal',
        pinned: true,
        position: 1,
        origin: 'repo',
        status: 'active',
      },
      {
        key: 'recruiting',
        label: 'Recruiting',
        match_rules: {},
        priority_bias: 'normal',
        pinned: false,
        position: 2,
        origin: 'user',
        status: 'active',
      },
    ],
    recently_cleared: [
      {
        id: 'br-ack-1',
        category: 'mail',
        channel_id: 'general',
        state: 'acknowledged',
        headline: 'Previously caught up email',
        resolution_reason: 'Caught up',
        resolved_by: 'user_ack',
        resolved_at: now,
      },
    ],
    counts: {
      total: 3,
      action: 1,
      needs_you: 1,
      active: 1,
      upcoming: 1,
      fyi: 0,
      low: 0,
      deferred: 0,
    },
    max_items: 24,
  } satisfies LiveBriefingBoard;
}

describe('Briefing generative rework drawer', () => {
  beforeEach(() => {
    window.localStorage.clear();
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
  });

  it('groups by workstream, enforces strict amber only on needs_you, shows vault prep chips, and switches dimensions', async () => {
    const actions: Array<{ id: string; action: string }> = [];

    testServer.use(
      http.get('*/v1/assistant/briefing', () => HttpResponse.json(makeBoard())),
      http.post('*/v1/assistant/briefing/:id/action', async ({ params, request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        const action = getStringProp(body, 'action');
        actions.push({ id: String(params.id), action });

        return HttpResponse.json({ ok: true, action, digest_id: String(params.id) });
      })
    );

    render(ChatBriefingDrawer, { props: { active: true } });

    await waitFor(() => {
      expect(screen.getByText('LTO Loading Indicator')).not.toBeNull();
    });

    expect(screen.getByText('Live · 1 needs you · 1 active · 1 upcoming')).not.toBeNull();
    expect(screen.getByText('In progress')).not.toBeNull();
    expect(screen.queryByText('P2')).toBeNull();
    expect(screen.getByText('parker-prep')).not.toBeNull();
    expect(screen.getAllByText('Needs you').length).toBeGreaterThanOrEqual(1);
    expect(screen.getByText('Awaiting your reply')).not.toBeNull();

    await fireEvent.click(screen.getByRole('tab', { name: 'Time' }));
    expect(screen.getByText('Imminent (<2h)')).not.toBeNull();

    await fireEvent.click(screen.getByRole('tab', { name: 'Needs you' }));
    expect(screen.getAllByText('In progress').length).toBeGreaterThanOrEqual(1);

    const ackButtons = screen.getAllByRole('button', { name: 'Caught up' });
    await fireEvent.click(ackButtons[0]);
    await waitFor(() => {
      expect(actions[0]?.action).toBe('ack');
    });

    await fireEvent.click(screen.getByText(/Caught up \/ Cleared \(1\)/));
    await fireEvent.click(screen.getByRole('button', { name: 'Undo' }));
    await waitFor(() => {
      expect(actions.some((a) => a.id === 'br-ack-1' && a.action === 'reopen')).toBe(true);
    });
  });

  it('renders valid A2UI visual view by default without a Visual view button and suppresses broken legacy surfaces', async () => {
    const now = new Date().toISOString();
    const board: LiveBriefingBoard = makeBoard();

    board.items = [
      {
        id: 'br-a2ui-good',
        digest_id: 'br-a2ui-good',
        category: 'mail',
        card_kind: 'message_thread',
        attention_kind: 'needs_you',
        workstream_key: 'recruiting',
        workstream_label: 'Recruiting',
        headline: 'Peter asks to chat at 4pm EST',
        title: 'Peter asks to chat at 4pm EST',
        summary: 'Raw duplicate summary that should stay hidden behind visual view.',
        severity: 'info',
        urgency: 'action',
        priority_score: 72,
        channel_id: 'general',
        group_key: 'mail',
        group_label: 'Mail',
        event_count: 1,
        created_at: now,
        updated_at: now,
        ui_surface: {
          version: '0.9',
          surfaceId: 'surface-1',
          root: 'root',
          components: [
            { id: 'root', component: 'Column', children: ['msg', 'btn'] },
            { id: 'msg', component: 'Text', text: 'Visual A2UI recruiter summary' },
            {
              id: 'btn',
              component: 'Button',
              label: 'Draft reply',
              variant: 'primary',
              action: { prompt: 'Draft reply to Peter' },
            },
          ],
        },
      },
      {
        id: 'br-a2ui-broken',
        digest_id: 'br-a2ui-broken',
        category: 'mail',
        card_kind: 'message_thread',
        attention_kind: 'fyi',
        workstream_key: 'recruiting',
        workstream_label: 'Recruiting',
        headline: 'Alba sent Founding Engineer JD',
        title: 'Alba sent Founding Engineer JD',
        summary: 'Fallback summary for broken legacy surface.',
        severity: 'info',
        urgency: 'fyi',
        priority_score: 40,
        channel_id: 'general',
        group_key: 'mail',
        group_label: 'Mail',
        event_count: 1,
        created_at: now,
        updated_at: now,
        ui_surface: {
          root: 'root',
          components: [{ id: 'root', type: 'Column', items: [] }],
          dataModel: {},
        },
      },
    ];

    testServer.use(http.get('*/v1/assistant/briefing', () => HttpResponse.json(board)));

    render(ChatBriefingDrawer, { props: { active: true } });

    await waitFor(() => {
      expect(screen.getByText('Peter asks to chat at 4pm EST')).not.toBeNull();
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Peter asks to chat at 4pm EST' }));
    expect(screen.getByText('Visual A2UI recruiter summary')).not.toBeNull();
    expect(screen.getByRole('button', { name: 'Draft reply' })).not.toBeNull();
    expect(
      screen.queryByText('Raw duplicate summary that should stay hidden behind visual view.')
    ).toBeNull();
    expect(screen.queryByRole('button', { name: 'Visual view' })).toBeNull();

    await fireEvent.click(screen.getByRole('button', { name: 'More briefing actions' }));
    expect(screen.getByRole('menuitem', { name: 'Regenerate visual' })).not.toBeNull();

    await fireEvent.click(screen.getByRole('button', { name: 'Alba sent Founding Engineer JD' }));
    expect(screen.getByText('Fallback summary for broken legacy surface.')).not.toBeNull();
    expect(screen.queryByText('Empty A2UI surface')).toBeNull();
    expect(screen.queryByRole('button', { name: 'Visual view' })).toBeNull();
  });

  it('dispatches A2UI Action Registry and briefing events directly without assistant proxy and suppresses duplicate metadata', async () => {
    const now = new Date().toISOString();
    const board: LiveBriefingBoard = makeBoard();
    const actionPrepCalls: string[] = [];
    const actionExecCalls: string[] = [];
    const briefingActions: Array<{ id: string; action: string }> = [];

    board.items = [
      {
        id: 'br-direct-1',
        digest_id: 'br-direct-1',
        category: 'mail',
        card_kind: 'message_thread',
        attention_kind: 'needs_you',
        workstream_key: 'recruiting',
        workstream_label: 'Recruiting',
        headline: 'Reply to Peter O’Neill',
        title: 'Reply to Peter O’Neill',
        summary: 'Same-day recruiter request.',
        suggested_action: 'Hidden duplicate next step',
        priority_reason: 'Hidden duplicate why line',
        severity: 'info',
        urgency: 'action',
        priority_score: 78,
        channel_id: 'general',
        group_key: 'mail',
        group_label: 'Mail',
        digest_count: 1,
        event_count: 1,
        created_at: now,
        updated_at: now,
        trusted: true,
        suggested_actions: [
          {
            id: 'sa-1',
            kind: 'action',
            label: 'Archive thread',
            action_id: 'mail.archive',
            args: { thread_id: 'thr-123' },
            requires_confirm: false,
          },
        ],
        ui_surface: {
          version: '0.9',
          surfaceId: 'surface-1',
          root: 'root',
          components: [
            { id: 'root', component: 'Column', children: ['summary', 'btns'] },
            { id: 'summary', component: 'Text', text: 'Direct visual card content' },
            { id: 'btns', component: 'Row', children: ['btn_reg', 'btn_ack'] },
            {
              id: 'btn_reg',
              component: 'Button',
              label: 'Archive thread',
              variant: 'primary',
              action: { event: { name: 'action:mail.archive', context: { thread_id: 'thr-123' } } },
            },
            {
              id: 'btn_ack',
              component: 'Button',
              label: 'Mark caught up',
              variant: 'secondary',
              action: { event: { name: 'briefing.ack' } },
            },
          ],
        },
      },
    ];

    testServer.use(
      http.get('*/v1/assistant/briefing', () => HttpResponse.json(board)),
      http.post('*/v1/assistant/composer/actions/prepare', async ({ request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        const actionId = getStringProp(body, 'action_id');
        actionPrepCalls.push(actionId);

        return HttpResponse.json({
          action_id: actionId,
          label: 'Archive thread',
          execution_policy: 'auto',
          target_kind: 'mcp',
          args: { thread_id: 'thr-123' },
          ready: true,
          requires_confirm: false,
        });
      }),
      http.post('*/v1/assistant/composer/actions/execute', async ({ request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        const actionId = getStringProp(body, 'action_id');
        actionExecCalls.push(actionId);

        return HttpResponse.json({
          handled: true,
          status: 'executed',
          action_id: actionId,
          summary: 'Archived thread',
        });
      }),
      http.post('*/v1/assistant/briefing/:id/action', async ({ params, request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        const action = getStringProp(body, 'action');
        briefingActions.push({ id: String(params.id), action });

        return HttpResponse.json({ ok: true, action, digest_id: String(params.id) });
      })
    );

    render(ChatBriefingDrawer, { props: { active: true } });

    await waitFor(() => {
      expect(screen.getByText('Reply to Peter O’Neill')).not.toBeNull();
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Reply to Peter O’Neill' }));
    expect(screen.getByText('Direct visual card content')).not.toBeNull();
    expect(screen.queryByText(/Hidden duplicate next step/)).toBeNull();
    expect(screen.queryByText(/Hidden duplicate why line/)).toBeNull();
    expect(screen.queryByText(/Timeline \(1 Digest\)/)).toBeNull();
    expect(screen.getAllByRole('button', { name: 'Archive thread' })).toHaveLength(1);

    await fireEvent.click(screen.getByRole('button', { name: 'Archive thread' }));
    await waitFor(() => {
      expect(actionPrepCalls).toEqual(['mail.archive']);
      expect(actionExecCalls).toEqual(['mail.archive']);
    });
    expect(briefingActions.some((a) => a.action === 'investigate')).toBe(false);

    await fireEvent.click(screen.getByRole('button', { name: 'Mark caught up' }));
    await waitFor(() => {
      expect(briefingActions).toContainEqual({ id: 'br-direct-1', action: 'ack' });
    });
  });
});
