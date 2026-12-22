// oxlint-disable landmines/colocated-tests -- component integration test exercises ChatBriefingDrawer ranking and low-priority shelf
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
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

describe('ChatBriefingDrawer ranking and low-priority shelf', () => {
  it('opens BriefingRankModal from Rank button and posts rank_lower without mute_source', async () => {
    const nowMs = Date.now();
    const iso = (offsetMs: number) => new Date(nowMs + offsetMs).toISOString();

    const boardItems = [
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
      has_mute_source: boolean;
    }[] = [];

    testServer.use(
      http.get('/v1/assistant/briefing', () =>
        HttpResponse.json({
          items: boardItems,
          counts: {
            total: boardItems.length,
            action: 0,
            fyi: boardItems.length,
            low: 0,
            deferred: 0,
          },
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
          has_mute_source: 'mute_source' in body,
        });

        return HttpResponse.json({ ok: true, action: getStringProp(body, 'action') });
      })
    );

    render(ModalHost);
    render(ToastContainer);
    render(ChatBriefingDrawer, { props: { active: true } });

    const card = await screen.findByRole('button', { name: 'Flash sale newsletter promo' });
    await fireEvent.click(card);
    await fireEvent.click(await screen.findByRole('button', { name: 'Rank' }));

    expect(screen.queryByText(/Also mute this sender/i)).toBeNull();
    await fireEvent.click(await screen.findByRole('button', { name: 'Promo / Ad' }));
    await fireEvent.click(screen.getByRole('button', { name: 'Rank Lower & Save' }));

    await waitFor(() => {
      expect(postedBodies).toHaveLength(1);
    });
    expect(postedBodies[0]).toMatchObject({
      id: 'lb-promo-1',
      action: 'rank_lower',
      noise_category: 'promo',
      policy_rule: 'Rank promotions, deals, and advertisements as low priority.',
      has_mute_source: false,
    });
  });

  it('shows counts until expansion and distinguishes Slack destinations with the same label', async () => {
    const nowMs = Date.now();
    const iso = (offsetMs: number) => new Date(nowMs + offsetMs).toISOString();

    testServer.use(
      http.get('/v1/assistant/briefing', () =>
        HttpResponse.json({
          items: [
            {
              digest_id: 'lb-main-1',
              category: 'slack',
              severity: 'warn',
              subject: 'slack:T1:C1',
              title: 'ISO drawing workflow',
              brief_line: 'ISO drawing workflow still requires Place on canvas',
              summary: 'Jayson hit a weld error and is awaiting BOM rules.',
              watch_condition: 'Await Jayson error detail',
              external_links: [
                {
                  rel: 'thread',
                  provider: 'slack',
                  label: 'Slack #fillet-packet-review',
                  url: 'https://slack.example/1',
                },
                {
                  rel: 'thread',
                  provider: 'slack',
                  label: 'Slack #fillet-packet-review',
                  url: 'https://slack.example/2',
                },
                {
                  rel: 'thread',
                  provider: 'slack',
                  label: 'Slack #fillet-packet-review',
                  url: 'https://slack.example/3',
                },
              ],
              channel_id: 'general',
              group_key: 'slack:c1',
              group_label: 'Slack · #fillet-packet-review',
              urgency: 'action',
              suggested_links: [
                { id: 's1', target_headline: 'Weld review', status: 'pending' },
                { id: 's2', target_headline: 'Old review', status: 'dismissed' },
              ],
              priority_score: 75,
              event_count: 3,
              created_at: iso(-5 * 60_000),
              updated_at: iso(-5 * 60_000),
            },
            {
              digest_id: 'lb-low-1',
              category: 'mail',
              severity: 'info',
              subject: 'mail:promo',
              title: 'Weekend sale promo',
              brief_line: 'Weekend promo newsletter',
              summary: 'Routine marketing blast.',
              channel_id: 'general',
              group_key: 'mail',
              group_label: 'Mail',
              urgency: 'low',
              priority_score: 12,
              event_count: 1,
              created_at: iso(-15 * 60_000),
              updated_at: iso(-15 * 60_000),
            },
          ],
          counts: { total: 2, action: 1, fyi: 0, low: 1, deferred: 0 },
          max_items: 24,
          recheck_policy: 'active',
        })
      )
    );

    render(ChatBriefingDrawer, { props: { active: true } });

    const mainCard = await screen.findByText('ISO drawing workflow still requires Place on canvas');
    expect(screen.queryByRole('link')).toBeNull();
    expect(screen.getByText('3 links')).toBeTruthy();
    expect(screen.getByText('1 suggestion')).toBeTruthy();
    expect(screen.queryByText(/Weld review/)).toBeNull();

    const lowToggle = await screen.findByRole('button', { name: /Low priority \(1\)/ });
    expect(screen.queryByText('Weekend promo newsletter')).toBeNull();
    await fireEvent.click(lowToggle);
    await screen.findByText('Weekend promo newsletter');

    await fireEvent.click(mainCard);
    await screen.findByText(/watching: Await Jayson error detail/);
    expect(screen.getByText(/Weld review/)).toBeTruthy();
    expect(screen.queryByText(/Old review/)).toBeNull();

    for (const n of [1, 2, 3]) {
      const link = screen.getByRole('link', { name: `Slack #fillet-packet-review · Message ${n}` });
      expect(link.getAttribute('href')).toBe(`https://slack.example/${n}`);
    }

    await fireEvent.click(mainCard);
    expect(screen.queryByRole('link')).toBeNull();
    expect(screen.queryByText(/Weld review/)).toBeNull();
    expect(screen.getByText('3 links')).toBeTruthy();
  });
});
