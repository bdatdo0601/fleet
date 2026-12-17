// oxlint-disable landmines/colocated-tests -- integration test exercises InboxTriageSettingsSection standalone
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { getBooleanProp, getObjectProp, getStringProp, parseJsonObject } from '../../lib/decode';
import { appStore } from '../../lib/stores/app.svelte';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import ToastContainer from '../ToastContainer.svelte';
import InboxTriageSettingsSection from './InboxTriageSettingsSection.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();

  while (appStore.toasts.length > 0) {
    appStore.dismissToast(appStore.toasts[0].id);
  }
});

describe('InboxTriageSettingsSection', () => {
  it('loads triage config, STREAM_PREFS.md, and mutes, tests ingress rules, and saves both', async () => {
    let savedPrefs = '';
    let testedQuery = '';
    let savedMaxPendingDigests = 0;
    let savedFastDebounce = 0;
    let savedDigestModel = '';
    let savedBriefingModel = '';
    let savedBriefingSynthesisModel = '';
    let savedJevScoringEnabled: boolean | undefined;
    let savedRuleCount = 0;

    const initialConfig = {
      enabled: true,
      events: {
        triage: {
          enabled: true,
          max_pending_digests: 10,
          fast_debounce_seconds: 15,
          fast_max_wait_seconds: 45,
          bursty_debounce_seconds: 30,
          bursty_max_wait_seconds: 120,
          briefing_merge_minutes: 15,
          respect_quiet_hours: true,
          digest_model: 'local/default',
        },
        ingress_rules: [
          {
            id: 'r-1',
            name: 'Drop slack bot',
            enabled: true,
            match_query: 'source:slack type:slack.notification',
            sink: 'noise' as const,
          },
        ],
      },
    };

    testServer.use(
      http.get('/v1/assistant/config', () => HttpResponse.json({ config: initialConfig })),
      http.post('/v1/assistant/config', async ({ request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        const events = getObjectProp(body, 'events');
        const triage = events ? getObjectProp(events, 'triage') : null;
        savedFastDebounce = Number(triage?.fast_debounce_seconds || 0);
        savedMaxPendingDigests = Number(triage?.max_pending_digests || 0);
        savedDigestModel = getStringProp(triage, 'digest_model');
        savedBriefingModel = getStringProp(triage, 'briefing_model');
        savedBriefingSynthesisModel = getStringProp(triage, 'briefing_synthesis_model');
        savedJevScoringEnabled = getBooleanProp(triage, 'jev_scoring_enabled', true);
        savedRuleCount = Array.isArray(events?.ingress_rules) ? events.ingress_rules.length : 0;

        return HttpResponse.json({ config: { ...initialConfig, ...body } });
      }),
      http.get('/v1/assistant/stream-prefs', () =>
        HttpResponse.json({ content: '# Initial Prefs\n- Prioritize CI errors.\n' })
      ),
      http.put('/v1/assistant/stream-prefs', async ({ request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        savedPrefs = getStringProp(body, 'content');

        return HttpResponse.json({ ok: true, content: savedPrefs });
      }),
      http.get('/v1/assistant/attention', () =>
        HttpResponse.json({
          agents: [],
          topics: [],
          approvals: [],
          digest: [],
          mutes: [
            {
              id: 'mute-slack-bots',
              pattern: 'slack.*',
              subject: 'slack:work:C9:*',
              reason: 'noisy webhook bots',
            },
          ],
        })
      ),
      http.post('/v1/assistant/events/rules/test', async ({ request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        testedQuery = getStringProp(body, 'match_query');

        return HttpResponse.json({
          ok: true,
          total_checked: 20,
          matched_count: 1,
          samples: [
            {
              id: '42',
              type: 'slack.notification',
              source: 'slack',
              subject: 'slack:work:C9:1',
              title: 'Daily digest bot ping',
            },
          ],
        });
      })
    );

    render(ToastContainer);
    render(InboxTriageSettingsSection);

    await screen.findByRole('button', { name: 'Test rule' });
    expect(screen.queryByRole('button', { name: 'Save Cadence & Rules' })).toBeNull();
    expect(screen.getAllByRole('button', { name: 'Save Triage Settings' })).toHaveLength(1);

    await fireEvent.click(screen.getByRole('button', { name: 'Test rule' }));
    await waitFor(() => {
      expect(testedQuery).toBe('source:slack type:slack.notification');
    });
    await screen.findByText('Matched 1 of 20 recent events');
    await screen.findByText(/Daily digest bot ping/);

    await fireEvent.click(screen.getByRole('button', { name: '+ Add rule' }));
    expect(screen.getAllByPlaceholderText('e.g. Mute noisy bots')).toHaveLength(2);

    const maxPendingInput = screen.getByLabelText('Max Pending Digests (early flush)');
    await fireEvent.input(maxPendingInput, { target: { value: '14' } });
    const fastDebInput = screen.getByLabelText('Fast Debounce (seconds)');
    await fireEvent.input(fastDebInput, { target: { value: '20' } });
    const digestModelInput = screen.getByLabelText('Digest Synthesizer Model');
    await screen.findByDisplayValue('local/default');
    await fireEvent.input(digestModelInput, {
      target: { value: 'local/qwen3:8b' },
    });
    const briefingModelInput = screen.getByLabelText('Briefing Model');
    await fireEvent.input(briefingModelInput, {
      target: { value: 'thinkingmachines/inkling-2-small' },
    });
    const synthModelInput = screen.getByLabelText('Briefing Synthesis Model');
    await fireEvent.input(synthModelInput, {
      target: { value: 'anthropic/claude-sonnet-5.5' },
    });

    const jevToggle = screen.getByLabelText(/Enable batched Jev priority scoring/i);

    if (!(jevToggle instanceof HTMLInputElement)) {
      throw new Error('expected Jev scoring toggle input');
    }

    expect(jevToggle.checked).toBe(true);
    await fireEvent.click(jevToggle);

    await fireEvent.click(screen.getByRole('button', { name: 'Save Triage Settings' }));

    await waitFor(() => {
      expect(savedFastDebounce).toBe(20);
      expect(savedMaxPendingDigests).toBe(14);
      expect(savedDigestModel).toBe('local/qwen3:8b');
      expect(savedBriefingModel).toBe('thinkingmachines/inkling-2-small');
      expect(savedBriefingSynthesisModel).toBe('anthropic/claude-sonnet-5.5');
      expect(savedJevScoringEnabled).toBe(false);
      expect(savedRuleCount).toBe(2);
    });
    await screen.findByText('Triage settings saved');

    await fireEvent.click(screen.getByRole('tab', { name: /Preferences & Mutes/ }));
    await screen.findByDisplayValue(/Prioritize CI errors/);
    await screen.findByText(/noisy webhook bots/);

    const prefsBox = screen.getByLabelText('STREAM_PREFS.md Content');
    await fireEvent.input(prefsBox, {
      target: { value: '# Updated Prefs\n- Escalate prod outages immediately.\n' },
    });
    await fireEvent.click(screen.getByRole('button', { name: 'Save Stream Preferences' }));

    await waitFor(() => {
      expect(savedPrefs).toBe('# Updated Prefs\n- Escalate prod outages immediately.\n');
    });
    await screen.findByText('Saved STREAM_PREFS.md');
  });
});
