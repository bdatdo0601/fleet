// oxlint-disable landmines/colocated-tests -- integration test covers cutover chat, briefing drawer, and trace UI
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { appStore } from '../../lib/stores/app.svelte';
import type { ChatMessage } from '../../lib/types';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import ModalHost from '../ModalHost.svelte';
import ToastContainer from '../ToastContainer.svelte';
import ChatActivityGroupRow from './ChatActivityGroupRow.svelte';
import ChatBriefingDrawer from './ChatBriefingDrawer.svelte';
import ChatMessageBubble from './ChatMessageBubble.svelte';
import ItemTracePanel from './ItemTracePanel.svelte';

setupFleetTestServer();

afterEach(() => {
  appStore.closeModal();
  cleanup();

  while (appStore.toasts.length > 0) {
    appStore.dismissToast(appStore.toasts[0].id);
  }
});

describe('Triage workflow cutover UI', () => {
  it('collapses briefing_seed, bg_worker, and digest_summary rows by default with Trace links', async () => {
    const messages: ChatMessage[] = [
      {
        id: 1,
        role: 'assistant',
        source: 'briefing_seed',
        external_id: 'briefing:br-101:top-9',
        content: '### Briefing Item: API latency spike\n- Details hidden until expanded',
        created_at: '2026-12-22T12:00:00Z',
      },
      {
        id: 2,
        role: 'assistant',
        source: 'bg_worker',
        external_id: 'worker:briefing_recheck:123|briefing:br-101',
        content: 'Checked 1 item\n\nDetailed worker findings hidden until click.',
        created_at: '2026-12-22T12:01:00Z',
      },
      {
        id: 3,
        role: 'assistant',
        source: 'digest_summary',
        external_id: 'digest:dg-202:456',
        content: 'Triaged 3 digests · 1 briefed, 1 enriching, 1 deferred',
        created_at: '2026-12-22T12:02:00Z',
      },
    ];

    render(ChatMessageBubble, { props: { message: messages[0] } });
    render(ChatMessageBubble, { props: { message: messages[1] } });
    render(ChatMessageBubble, { props: { message: messages[2] } });

    expect(screen.queryByText(/Details hidden until expanded/)).toBeNull();
    expect(screen.queryByText(/Detailed worker findings hidden until click/)).toBeNull();

    const toggles = screen.getAllByRole('button', { expanded: false });
    expect(toggles.length).toBeGreaterThanOrEqual(3);

    await fireEvent.click(toggles[0]);
    expect(screen.getByText(/Details hidden until expanded/)).toBeTruthy();

    expect(screen.getAllByRole('button', { name: 'Trace' }).length).toBe(3);
  });

  it('renders live workers strip, deferred and auto-handled shelves, and item worker/action metadata', async () => {
    const now = new Date().toISOString();
    let promoteHit = false;

    testServer.use(
      http.get('/v1/assistant/briefing', () =>
        HttpResponse.json({
          max_items: 20,
          counts: { total: 1, action: 1, fyi: 0, deferred: 1 },
          active_workers: [
            {
              kind: 'briefing_recheck',
              target_id: 'br-live-1',
              target_type: 'briefing',
              title: 'PR #42 CI check',
              status: 'running',
              step: 'Checking workflow logs',
              run_id: 'run-1',
              updated_at: now,
            },
          ],
          deferred_digests: [
            {
              id: 'dg-def-1',
              category: 'ci',
              title: 'Staging build pending',
              wait_for: 'smoke tests',
              defer_until: now,
              defer_count: 1,
              updated_at: now,
            },
          ],
          auto_handled: [
            {
              id: 'dg-auto-1',
              target_type: 'digest',
              category: 'rss',
              title: 'Weekly promo email',
              outcome: 'digest_only',
              reason: 'low priority newsletter',
              updated_at: now,
            },
          ],
          items: [
            {
              id: 'br-live-1',
              digest_id: 'br-live-1',
              category: 'github',
              severity: 'warn',
              subject: 'org/repo#42',
              title: 'PR #42 CI check',
              headline: 'PR #42 CI check',
              summary: 'Flaky unit test detected.',
              channel_id: 'general',
              group_key: 'repo:org/repo',
              group_label: 'org/repo',
              urgency: 'action',
              priority_score: 88,
              event_count: 1,
              trusted: true,
              worker_status: 'running',
              worker_step: 'Checking workflow logs',
              actions_taken: [
                {
                  action_id: 'ping',
                  label: 'Checked CI',
                  summary: '2 jobs green',
                  status: 'ok',
                },
              ],
              suggested_actions: [
                {
                  id: 'act-inv',
                  kind: 'investigate',
                  label: 'Investigate PR',
                  prompt: 'Check PR #42 logs',
                },
              ],
              created_at: now,
              updated_at: now,
            },
          ],
          recently_cleared: [],
        })
      ),
      http.post('/v1/assistant/triage/digests/dg-auto-1/promote', () => {
        promoteHit = true;

        return HttpResponse.json({ ok: true });
      })
    );

    render(ToastContainer);
    render(ModalHost);
    render(ChatBriefingDrawer, {
      props: {
        active: true,
      },
    });

    await waitFor(() => {
      expect(screen.getAllByText('PR #42 CI check').length).toBeGreaterThanOrEqual(1);
    });

    expect(screen.getAllByText(/Checking workflow logs/).length).toBeGreaterThanOrEqual(1);
    expect(screen.getByText('Auto-acted (1)')).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: 'PR #42 CI check' }));
    expect(screen.getByText(/Checked CI/)).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Investigate PR' })).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: /Deferred \(1\)/ }));
    expect(screen.getByText('Staging build pending')).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: /Auto-handled \(1\)/ }));
    expect(screen.getByText('Weekly promo email')).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: 'Promote' }));

    await waitFor(() => {
      expect(promoteHit).toBe(true);
    });
  });

  it('loads and displays decision trace, Jev metadata, correlation events, and worker runs', async () => {
    const now = new Date().toISOString();

    testServer.use(
      http.get('/v1/assistant/briefing/br-trace-1/trace', () =>
        HttpResponse.json({
          briefing: {
            id: 'br-trace-1',
            digest_id: 'br-trace-1',
            headline: 'Deploy alert',
            category: 'infra',
            severity: 'warn',
            channel_id: 'general',
            group_key: 'g',
            group_label: 'g',
            urgency: 'action',
            event_count: 1,
            created_at: now,
            updated_at: now,
          },
          decisions: [
            {
              id: 1,
              stage: 'triage',
              outcome: 'route:recheck_briefing',
              actor_type: 'jev',
              actor_id: 'jev-v1',
              reason: 'jev fast-path recheck_briefing (p=0.93, margin=0.41)',
              trust_verdict: 'trusted',
              metadata: { jev_prob: 0.93 },
              created_at: now,
            },
          ],
          correlation_events: [
            {
              id: 10,
              briefing_id: 'br-trace-1',
              event_kind: 'attached',
              link_source: 'deterministic',
              reason: 'matched trace_key',
              created_at: now,
            },
          ],
          worker_runs: [],
          digests: [],
        })
      )
    );

    render(ItemTracePanel, {
      props: {
        targetType: 'briefing',
        targetId: 'br-trace-1',
      },
    });

    await waitFor(() => {
      expect(screen.getByText('Decision Timeline (1)')).toBeTruthy();
    });

    expect(screen.getByText(/route:recheck_briefing/)).toBeTruthy();
    expect(screen.getByText(/jev_prob: 0.93/)).toBeTruthy();
    expect(screen.getByText('Correlation (1)')).toBeTruthy();
  });

  it('collapses consecutive digest rows into one expandable group and lazily loads legacy digest titles', async () => {
    const now = '2026-12-23T04:10:00Z';

    testServer.use(
      http.get('/v1/assistant/triage/digests/dg-legacy-1/trace', () =>
        HttpResponse.json({
          digest: {
            id: 'dg-legacy-1',
            category: 'slack',
            title: 'Deploy approval ping in #ops',
            subject: 'slack:ops:1',
            packet_state: 'deferred',
            triage_outcome: 'deferred',
            triage_reason: 'waiting for CI',
            created_at: now,
            updated_at: now,
          },
          decisions: [],
        })
      )
    );

    const groupedMsgs: ChatMessage[] = [
      {
        id: 11,
        role: 'assistant',
        source: 'digest_summary',
        external_id: 'digest:dg-struct-1:1',
        content: 'Triaged 1 digest · 1 briefed',
        created_at: '2026-12-23T04:08:00Z',
        widgets: [
          {
            kind: 'digest_summary_items',
            data: {
              items: [
                {
                  digest_id: 'dg-struct-1',
                  category: 'github',
                  title: 'PR #308 CI green',
                  outcome: 'briefed',
                  reason: 'ready to review',
                },
              ],
            },
          },
        ],
      },
      {
        id: 12,
        role: 'assistant',
        source: 'digest_summary',
        external_id: 'digest:dg-legacy-1:2',
        content: 'Triaged 1 digest · 1 deferred',
        created_at: '2026-12-23T04:10:00Z',
      },
    ];

    render(ChatActivityGroupRow, {
      props: {
        messages: groupedMsgs,
        detailVisibility: 'normal',
      },
    });

    expect(screen.getByText('Digest · 2')).toBeTruthy();
    expect(screen.queryByText('PR #308 CI green')).toBeNull();

    await fireEvent.click(screen.getByRole('button', { expanded: false }));

    expect(screen.getByText('PR #308 CI green')).toBeTruthy();

    await waitFor(() => {
      expect(screen.getByText('Deploy approval ping in #ops')).toBeTruthy();
    });
  });

  it('expands a standalone structured digest row without duplicating its headline', async () => {
    render(ChatMessageBubble, {
      props: {
        message: {
          id: 21,
          role: 'assistant',
          source: 'digest_summary',
          external_id: 'digest:dg-solo-1:1',
          content: 'Triaged 1 digest · 1 escalated\n\n- **ci** Prod smoke failed — escalated',
          created_at: '2026-12-23T04:12:00Z',
          widgets: [
            {
              kind: 'digest_summary_items',
              data: {
                items: [
                  {
                    digest_id: 'dg-solo-1',
                    category: 'ci',
                    title: 'Prod smoke failed',
                    outcome: 'escalated',
                    reason: 'timeout',
                  },
                ],
              },
            },
          ],
        },
      },
    });

    const toggle = screen.getByRole('button', { expanded: false });
    await fireEvent.click(toggle);

    expect(screen.getByText('Prod smoke failed')).toBeTruthy();
    expect(screen.getAllByText(/Triaged 1 digest · 1 escalated/)).toHaveLength(1);
  });
});
