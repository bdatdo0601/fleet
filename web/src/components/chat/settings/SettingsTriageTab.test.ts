// oxlint-disable landmines/colocated-tests -- component integration test exercises SettingsTriageTab via ChatSettingsModal
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { getStringProp, parseJsonObject } from '../../../lib/decode';
import { appStore } from '../../../lib/stores/app.svelte';
import { setupFleetTestServer, testServer } from '../../../test-server.test-utils';
import ToastContainer from '../../ToastContainer.svelte';
import ChatSettingsModal from '../ChatSettingsModal.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();

  while (appStore.toasts.length > 0) {
    appStore.dismissToast(appStore.toasts[0].id);
  }
});

describe('SettingsTriageTab', () => {
  it('loads STREAM_PREFS.md, saves updates, displays mutes, and tests ingress rules', async () => {
    let savedPrefs = '';
    let testedQuery = '';

    const initialConfig = {
      enabled: true,
      events: {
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
      http.get('/v1/assistant/config', () => HttpResponse.json(initialConfig)),
      http.get('/v1/assistant/mcp/status', () => HttpResponse.json({ servers: [] })),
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
          notify_jobs: [],
          retired_notify_jobs: [],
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
    render(ChatSettingsModal, {
      props: {
        initialTab: 'triage',
        initialConfig,
        initialTimers: [],
      },
    });

    await screen.findByDisplayValue(/Prioritize CI errors/);
    await screen.findByText(/noisy webhook bots/);

    const testBtn = screen.getByRole('button', { name: 'Test rule' });
    await fireEvent.click(testBtn);

    await waitFor(() => {
      expect(testedQuery).toBe('source:slack type:slack.notification');
    });
    await screen.findByText('Matched 1 of 20 recent events');
    await screen.findByText(/Daily digest bot ping/);

    await fireEvent.click(screen.getByRole('button', { name: '+ Add rule' }));
    expect(screen.getAllByPlaceholderText('e.g. Mute noisy bots')).toHaveLength(2);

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
