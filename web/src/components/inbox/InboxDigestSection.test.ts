// oxlint-disable landmines/colocated-tests -- integration test exercises InboxDigestSection via InboxView
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { getNumberProp, getStringProp, parseJsonObject } from '../../lib/decode';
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
          counts: {
            total: unreadDigest.length,
            waiting_agents: 0,
            idle_agents: 0,
            topics: 0,
            approvals: 0,
            open_digest: unreadDigest.length,
            handled_digest: readAllCalls > 0 ? 2 : 0,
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

  it('displays TriageToolbar, triage_note, settling badge, and runs Triage / ignore_events actions', async () => {
    const futureSettle = new Date(Date.now() + 2 * 60 * 60 * 1000).toISOString();
    let runCalls = 0;
    let lastAction = '';
    let lastHours: number | undefined;

    const items: DigestItem[] = [
      {
        id: 'dg-tr-1',
        title: 'Settling CI warning',
        ignore_item_target: 'github:ci#1',
        summary: 'Flaky integration suite on staging',
        source: 'github',
        status: 'open',
        triage_note: 'Waiting for retry run',
        settle_until: futureSettle,
        updated_at: '2026-12-09T11:10:00Z',
      },
    ];

    testServer.use(
      http.get('/v1/assistant/triage/status', () =>
        HttpResponse.json({
          enabled: true,
          max_pending_digests: 10,
          last_run_at: '2026-12-09T11:00:00Z',
          reviewed_count: 3,
          direct_notified_count: 1,
          open_count: 1,
          settling_count: 2,
          pending_digests_count: 2,
        })
      ),
      http.post('/v1/assistant/triage/run', () => {
        runCalls += 1;

        return HttpResponse.json({
          ok: true,
          status: {
            enabled: true,
            max_pending_digests: 10,
            last_run_at: '2026-12-09T11:15:00Z',
            reviewed_count: 1,
            open_count: 0,
            settling_count: 0,
            pending_digests_count: 0,
          },
        });
      }),
      http.get('/v1/assistant/attention', () =>
        HttpResponse.json({
          agents: [],
          topics: [],
          approvals: [],
          digest: items,
          mutes: [],
          counts: { total: 1, open_digest: 1 },
        })
      ),
      http.get('/v1/assistant/digest', () =>
        HttpResponse.json({
          items,
          open_count: 1,
          handled_count: 0,
          noise_count: 0,
          has_more: false,
        })
      ),
      http.post('/v1/assistant/digest/:id/action', async ({ request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        lastAction = getStringProp(body, 'action');
        lastHours = getNumberProp(body, 'hours', -1);

        return HttpResponse.json({
          ok: true,
          action: lastAction,
          hours: lastHours,
          digest_id: 'dg-tr-1',
          channel_id: 'general',
          topic_id: 'top-new',
        });
      }),
      http.get('/v1/assistant/config', () => HttpResponse.json({ config: { enabled: true } })),
      http.get('/v1/assistant/stream-prefs', () => HttpResponse.json({ content: '' }))
    );

    window.location.hash = '#inbox/digest';
    await appStore.refresh();
    render(ToastContainer);
    render(InboxView, { props: { initialTab: 'digest' } });

    await screen.findByText('Triage: Waiting for retry run');
    await screen.findByText('Settling');

    await fireEvent.click(screen.getByRole('button', { name: 'More Triage actions' }));
    await fireEvent.click(screen.getByRole('menuitem', { name: /Run Triage sweep now/ }));

    await waitFor(() => {
      expect(runCalls).toBe(1);
    });
    await screen.findByText('Triage sweep completed');

    await fireEvent.click(screen.getByRole('button', { name: 'Mute this item' }));

    await waitFor(() => {
      expect(lastAction).toBe('ignore_events');
      expect(lastHours).toBe(24);
    });
    await screen.findByText('Muted this item for 24h');

    await fireEvent.click(screen.getByRole('button', { name: 'Triage' }));
    await screen.findByText('EDF Debounce');
    await screen.findByText(/2 settling/);
    await screen.findByText('Triage Cadence & Budgets');
  });

  it('constrains and wraps long unbroken URLs and tokens inside DigestCard boundaries', async () => {
    const longUrl = `https://example.com/${'segment_without_spaces_'.repeat(6)}end`;
    const longToken = `unbroken_trace_token_${'x'.repeat(120)}`;
    const now = new Date().toISOString();

    const item: DigestItem = {
      id: 'dg-overflow-1',
      category: 'github',
      suggested_channel: 'general',
      subject: 'bdatdo0601/fleet#999',
      title: `PR_${longToken}`,
      summary: `Summary link: ${longUrl}`,
      bullets: [`Bullet ${longUrl}`],
      severity: 'info',
      status: 'open',
      source: 'github',
      triage_note: `Note ${longToken}`,
      created_at: now,
      updated_at: now,
    };

    testServer.use(
      http.get('/v1/assistant/attention', () =>
        HttpResponse.json({
          items: [],
          digest: [item],
          mutes: [],
          counts: { total: 1, open_digest: 1 },
        })
      ),
      http.get('/v1/assistant/digest', () =>
        HttpResponse.json({
          items: [item],
          total: 1,
          unread: 1,
          has_more: false,
        })
      )
    );

    window.location.hash = '#inbox/digest';
    await appStore.refresh();
    render(ToastContainer);
    render(InboxView, { props: { initialTab: 'digest' } });

    const bulletEl = await screen.findByText(`Bullet ${longUrl}`);
    const cardEl = bulletEl.closest('article');
    const summaryEl = await screen.findByText(`Summary link: ${longUrl}`);
    const triageEl = (await screen.findByText(`Triage: Note ${longToken}`)).parentElement;

    expect(cardEl?.className).toContain('overflow-hidden');
    expect(cardEl?.className).toContain('min-w-0');
    expect(bulletEl.className).toContain('wrap-anywhere');
    expect(summaryEl.className).toContain('wrap-anywhere');
    expect(triageEl?.className).toContain('wrap-anywhere');
  });

  it('renders STAR brief, collapsible raw events, burst settling indicator, and trust future controls', async () => {
    const futureSettle = new Date(Date.now() + 90_000).toISOString();

    const trustPayloads: Array<{
      source: string;
      type: string;
      actor?: string;
      trust: string;
    }> = [];

    const items: DigestItem[] = [
      {
        id: 'dg-star-1',
        title: 'Deploy PR #42 ready',
        category: 'github',
        source: 'github',
        status: 'open',
        trusted: true,
        event_count: 1,
        brief: {
          situation: 'PR #42 fixes token refresh.',
          task: 'Review and merge before release.',
          action: 'CI ran unit and lint suites.',
          result: 'All checks passed.',
          current_state: 'action_needed',
          state_detail: 'Needs final review before merge',
          model: 'local/qwen3:8b',
          revision: 1,
        },
        raw_events: [
          {
            digest_id: 'dg-star-1',
            raw_event_id: 901,
            event_type: 'github.pr.review_requested',
            source: 'github',
            title: 'Review requested on PR #42',
            summary: 'Alice asked for review after fixing refresh test',
            severity: 'info',
            trusted: true,
            created_at: '2026-12-16T10:00:00Z',
          },
        ],
        updated_at: '2026-12-16T10:01:00Z',
      },
      {
        id: 'dg-burst-2',
        title: 'Slack channel burst',
        category: 'slack',
        source: 'plugin:slacker',
        status: 'open',
        trusted: false,
        triage_tier: 'bursty',
        event_count: 3,
        settle_until: futureSettle,
        untrusted_events: [{ source: 'plugin:slacker', type: 'slack.message', actor: 'U_EXT' }],
        raw_events: [
          {
            digest_id: 'dg-burst-2',
            raw_event_id: 902,
            event_type: 'slack.message',
            source: 'plugin:slacker',
            actor: 'U_EXT',
            title: 'Check staging deploy?',
            summary: 'Saw timeout spikes after deploy',
            severity: 'warn',
            trusted: false,
            created_at: '2026-12-16T10:02:00Z',
          },
        ],
        updated_at: '2026-12-16T10:02:00Z',
      },
    ];

    testServer.use(
      http.get('/v1/assistant/attention', () =>
        HttpResponse.json({
          agents: [],
          topics: [],
          approvals: [],
          digest: items,
          mutes: [],
          counts: { total: items.length, open_digest: items.length },
        })
      ),
      http.get('/v1/assistant/digest', () =>
        HttpResponse.json({
          items,
          open_count: items.length,
          handled_count: 0,
          noise_count: 0,
          has_more: false,
        })
      ),
      http.put('/v1/assistant/permissions/event-trust', async ({ request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        trustPayloads.push({
          source: getStringProp(body, 'source'),
          type: getStringProp(body, 'type'),
          actor: getStringProp(body, 'actor') || undefined,
          trust: getStringProp(body, 'trust'),
        });

        return HttpResponse.json({ ok: true });
      })
    );

    window.location.hash = '#inbox/digest';
    await appStore.refresh();
    render(ToastContainer);
    render(InboxView, { props: { initialTab: 'digest' } });

    await screen.findByText('Deploy PR #42 ready');
    await screen.findByText('Action needed');
    await screen.findByText('Needs final review before merge');
    await screen.findByText('local/qwen3:8b');
    await screen.findByText('PR #42 fixes token refresh.');
    await screen.findByText('Review and merge before release.');
    await screen.findByText('CI ran unit and lint suites.');
    await screen.findByText('All checks passed.');

    await screen.findByText('Trusted');
    await screen.findByText('Untrusted');
    await screen.findByText('Settling · burst');
    await screen.findByText(/Burst settling: coalescing rapid updates/);

    const starArticle = screen.getByText('Deploy PR #42 ready').closest('article');

    if (!starArticle) {
      throw new Error('Expected DigestCard article for dg-star-1');
    }

    const starWithin = within(starArticle);
    const rawToggle = starWithin.getByRole('button', { name: /Raw events \(1\)/ });
    expect(rawToggle.getAttribute('aria-expanded')).toBe('false');
    expect(starWithin.queryByText('Alice asked for review after fixing refresh test')).toBeNull();

    await fireEvent.click(rawToggle);
    expect(rawToggle.getAttribute('aria-expanded')).toBe('true');
    await starWithin.findByText('Alice asked for review after fixing refresh test');
    await starWithin.findByText('github.pr.review_requested');

    const untrustBtn = starWithin.getAllByRole('button', { name: 'Untrust future' })[0];
    await fireEvent.click(untrustBtn);
    await waitFor(() => {
      expect(trustPayloads).toHaveLength(1);
    });
    expect(trustPayloads[0]).toEqual({
      source: 'github',
      type: 'github.pr.review_requested',
      actor: undefined,
      trust: 'untrusted',
    });

    const burstArticle = screen.getByText('Slack channel burst').closest('article');

    if (!burstArticle) {
      throw new Error('Expected DigestCard article for dg-burst-2');
    }

    const burstWithin = within(burstArticle);
    await fireEvent.click(burstWithin.getByRole('button', { name: 'Trust future' }));
    await fireEvent.click(burstWithin.getByRole('button', { name: 'This actor (U_EXT)' }));

    await waitFor(() => {
      expect(trustPayloads).toHaveLength(2);
    });
    expect(trustPayloads[1]).toEqual({
      source: 'plugin:slacker',
      type: 'slack.message',
      actor: 'U_EXT',
      trust: 'trusted',
    });
  });

  it('renders P1 priority badge and live_status pill alongside STAR brief on digest cards', async () => {
    const items: DigestItem[] = [
      {
        id: 'dg-star-pri-1',
        title: 'Release PR #88 canary check',
        category: 'github',
        source: 'github',
        status: 'open',
        trusted: true,
        priority_score: 85,
        priority_reason: 'top priority in batch',
        live_status: 'CI running',
        watch_condition: 'Canary checks pass',
        event_count: 1,
        external_links: [
          {
            rel: 'source',
            provider: 'github',
            label: 'PR #88',
            url: 'https://github.com/org/repo/pull/88',
          },
        ],
        raw_events: [
          {
            raw_event_id: 88,
            event_type: 'github.pull_request',
            source: 'github:webhook',
            title: 'PR #88 canary check queued',
            url: 'https://github.com/org/repo/pull/88',
            trusted: false,
          },
        ],
        brief: {
          situation: 'Canary workflow running on PR #88.',
          task: 'Monitor deployment health.',
          current_state: 'waiting',
          state_detail: 'Canary smoke test in progress',
          model: 'local/qwen3:8b',
          revision: 1,
        },
        updated_at: '2026-12-17T08:00:00Z',
      },
    ];

    testServer.use(
      http.get('/v1/assistant/attention', () =>
        HttpResponse.json({
          agents: [],
          topics: [],
          approvals: [],
          digest: items,
          mutes: [],
          counts: { total: 1, open_digest: 1 },
        })
      ),
      http.get('/v1/assistant/digest', () =>
        HttpResponse.json({
          items,
          open_count: 1,
          handled_count: 0,
          noise_count: 0,
          has_more: false,
        })
      )
    );

    window.location.hash = '#inbox/digest';
    await appStore.refresh();
    render(ToastContainer);
    render(InboxView, { props: { initialTab: 'digest' } });

    await screen.findByText('Release PR #88 canary check');
    await screen.findByText('P1');
    await screen.findByText('CI running');
    await screen.findByText('Canary workflow running on PR #88.');
    await screen.findByText('Canary smoke test in progress');
    expect(screen.getByRole('link', { name: /^PR #88/ }).getAttribute('href')).toBe(
      'https://github.com/org/repo/pull/88'
    );
    await fireEvent.click(screen.getByRole('button', { name: /Raw events \(1\)/i }));
    expect(
      screen
        .getByRole('link', { name: /https:\/\/github\.com\/org\/repo\/pull\/88/ })
        .getAttribute('target')
    ).toBe('_blank');
  });
});
