// oxlint-disable landmines/colocated-tests -- component integration test exercises TriageIntelligenceTab
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { getStringProp, parseJsonObject } from '../../lib/decode';
import { appStore } from '../../lib/stores/app.svelte';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import TriageIntelligenceTab from './TriageIntelligenceTab.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();

  while (appStore.toasts.length > 0) {
    appStore.dismissToast(appStore.toasts[0].id);
  }
});

describe('TriageIntelligenceTab', () => {
  it('renders stream profiles, source precision stats, noise rule action, policy save, and distill trigger', async () => {
    let savedMarkdown = '';
    let distilledTriggered = false;

    testServer.use(
      http.get('/v1/assistant/triage/intelligence', () =>
        HttpResponse.json({
          window_days: 30,
          distill_enabled: true,
          structured_output: true,
          stream_profiles: [
            {
              id: 'rss',
              category: 'rss',
              label: 'Reading & RSS',
              archetype: 'rolling_digest',
              group_key: 'rss',
              group_label: 'Reading & RSS',
              track_kind: 'rss',
              track_badge: 'RSS',
              rolling_key_template: 'rss:{date}',
              fyi_ttl_hours: 24,
              match_type_prefixes: ['rss.'],
              skip_jev_correlation: true,
              source: 'builtin',
            },
          ],
          source_signals: [
            {
              source_key: 'rss:spam.example.com',
              category: 'rss',
              surfaced: 6,
              digests_total: 8,
              digests_dropped: 2,
              opened: 0,
              investigated: 0,
              done: 3,
              snoozed: 2,
              rule_created: 0,
              engagement_rate: 0,
              dismiss_rate: 0.83,
              signal_label: 'low_signal',
              sample_trace_key: 'rss:spam.example.com:post-9',
            },
          ],
          policy: {
            path: '_agent/memory/TRIAGE_POLICY.md',
            markdown: '# Triage Editorial Policy\n- Prioritize production CI.\n',
            is_scaffold: false,
            feedback_count: 5,
            needs_distill: true,
          },
        })
      ),
      http.put('/v1/assistant/triage/policy/memory', async ({ request }) => {
        const body = parseJsonObject(await request.text()) ?? {};

        savedMarkdown = getStringProp(body, 'markdown');

        return HttpResponse.json({
          ok: true,
          policy: {
            path: '_agent/memory/TRIAGE_POLICY.md',
            markdown: savedMarkdown,
            is_scaffold: false,
            feedback_count: 5,
            needs_distill: false,
          },
        });
      }),
      http.post('/v1/assistant/triage/policy/distill', () => {
        distilledTriggered = true;

        return HttpResponse.json({
          ok: true,
          policy: {
            path: '_agent/memory/TRIAGE_POLICY.md',
            markdown: '# Triage Editorial Policy\n- Distilled rule: mute rss:spam.example.com.\n',
            is_scaffold: false,
            last_distilled_at: '2026-12-18T12:00:00Z',
            feedback_count: 5,
            needs_distill: false,
          },
        });
      })
    );

    render(TriageIntelligenceTab, {});

    await screen.findByText('Reading & RSS');
    await screen.findByText('Rolling digest');
    await screen.findByText('Skip Jev');
    await screen.findByText('rss:spam.example.com');
    await screen.findByText('Low signal');

    const editor = await screen.findByLabelText('Editorial triage policy markdown');

    await fireEvent.input(editor, {
      target: { value: '# Triage Editorial Policy\n- Always surface urgent Slack DMs.\n' },
    });
    await fireEvent.click(screen.getByRole('button', { name: 'Save Policy' }));

    await waitFor(() => {
      expect(savedMarkdown).toContain('Always surface urgent Slack DMs');
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Distill Now' }));

    await waitFor(() => {
      expect(distilledTriggered).toBe(true);
    });

    await fireEvent.click(screen.getByRole('button', { name: '+ Route Rule' }));
    expect(appStore.activeModal?.title).toBe('Create Routing Rule from Source Signal');
  });
});
