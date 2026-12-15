// oxlint-disable landmines/colocated-tests -- integration test exercises InboxTriageSettingsSection standalone
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { getObjectProp, getStringProp, parseJsonObject } from '../../lib/decode';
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
    let savedMaxHolds = 0;
    let savedMaxHoldHours = 0;
    let savedMaxEvents = 0;
    let savedFastDebounce = 0;
    let savedRuleCount = 0;

    const initialConfig = {
      enabled: true,
      events: {
        triage: {
          enabled: true,
          fast_debounce_seconds: 15,
          fast_max_wait_seconds: 45,
          bursty_debounce_seconds: 30,
          bursty_max_wait_seconds: 120,
          briefing_merge_minutes: 15,
          max_escalations_per_hour: 12,
          max_holds: 4,
          max_hold_hours: 6,
          respect_quiet_hours: true,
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
        savedMaxEvents = Number(triage?.max_events || 0);
        savedMaxHolds = Number(triage?.max_holds || 0);
        savedMaxHoldHours = Number(triage?.max_hold_hours || 0);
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

    const maxEventsInput = screen.getByLabelText('Max Pending Events (early flush)');
    await fireEvent.input(maxEventsInput, { target: { value: '8' } });
    const fastDebInput = screen.getByLabelText('Fast Debounce (seconds)');
    await fireEvent.input(fastDebInput, { target: { value: '20' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Save Triage Settings' }));

    await waitFor(() => {
      expect(savedFastDebounce).toBe(20);
      expect(savedMaxEvents).toBe(8);
      expect(savedMaxHolds).toBe(4);
      expect(savedMaxHoldHours).toBe(6);
      expect(savedRuleCount).toBe(2);
    });
    await screen.findByText('Triage settings saved');

    const maxHoldsInput = screen.getByLabelText('Max Holds per Digest');
    await fireEvent.input(maxHoldsInput, { target: { value: '6' } });
    const maxHoldHoursInput = screen.getByLabelText('Max Hold Window (hours)');
    await fireEvent.input(maxHoldHoursInput, { target: { value: '12' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Save Triage Settings' }));

    await waitFor(() => {
      expect(savedMaxHolds).toBe(6);
      expect(savedMaxHoldHours).toBe(12);
    });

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
