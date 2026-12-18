// oxlint-disable landmines/colocated-tests -- component integration test exercises TriageGroupingSection
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { getStringProp, parseJsonObject } from '../../lib/decode';
import { appStore } from '../../lib/stores/app.svelte';
import type { CorrelationRule, GroupingCalibrationSummary } from '../../lib/triageTypes';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import TriageGroupingSection from './TriageGroupingSection.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();

  while (appStore.toasts.length > 0) {
    appStore.dismissToast(appStore.toasts[0].id);
  }
});

describe('TriageGroupingSection', () => {
  it('loads correlation rules + calibration summary, runs simulation, and creates a rule', async () => {
    const existingRules: CorrelationRule[] = [
      {
        id: 'cr-1',
        position: 10,
        name: 'Ticket ENG group',
        enabled: true,
        origin: 'agent',
        match_expr: 'category == "slack"',
        action: 'group_by_key',
        key_prefix: 'ticket',
        extract_regex: '(ENG-[0-9]+)',
        hit_count: 3,
        created_at: '2026-12-18T00:00:00Z',
        updated_at: '2026-12-18T00:00:00Z',
      },
    ];

    const feedback: GroupingCalibrationSummary = {
      total_events: 6,
      auto_attached: 3,
      suggested: 2,
      user_merged: 1,
      user_split: 1,
      user_accepted: 1,
      user_rejected: 1,
      jev_buckets: [{ bucket: '0.70-0.85', total: 2, splits: 1, accepted: 1, rejected: 1 }],
      recommendations: ['Raise jev_suggest_threshold from 0.55 toward 0.65.'],
      recent_lessons: ['split slack from unrelated PR'],
      recent_events: [],
      active_rules_count: 1,
      exclusions_count: 2,
    };

    let createdName = '';

    testServer.use(
      http.get('*/v1/assistant/triage/correlation-rules', () =>
        HttpResponse.json({ rules: existingRules })
      ),
      http.get('*/v1/assistant/triage/grouping/feedback*', () => HttpResponse.json(feedback)),
      http.post('*/v1/assistant/triage/correlation-rules/simulate', () =>
        HttpResponse.json({
          ok: true,
          total_checked: 10,
          matched_count: 1,
          samples: [
            {
              digest_id: 'dg-sim-1',
              category: 'slack',
              title: 'Ticket ENG-99 escalation',
              extracted_keys: ['custom:ticket:eng-99'],
              created_at: '2026-12-18T00:10:00Z',
            },
          ],
        })
      ),
      http.post('*/v1/assistant/triage/correlation-rules', async ({ request }) => {
        const obj = parseJsonObject(await request.text());

        createdName = getStringProp(obj, 'name');

        return HttpResponse.json({
          ok: true,
          rule: {
            ...existingRules[0],
            id: 'cr-2',
            name: createdName || 'New Rule',
            origin: 'user',
          },
        });
      })
    );

    const onChange = vi.fn();

    render(TriageGroupingSection, {
      props: {
        grouping: {
          enabled: true,
          jev_enabled: true,
          jev_auto_attach_threshold: 0.85,
          jev_auto_attach_margin: 0.15,
          jev_suggest_threshold: 0.55,
          untrusted_semantic_mode: 'suggest_only',
          max_tracks_per_briefing: 8,
          grouping_instructions: '',
        },
        onChange,
      },
    });

    await waitFor(() => expect(screen.getByText('Ticket ENG group')).toBeTruthy());
    expect(screen.getByText('Auto-attached: 3')).toBeTruthy();
    expect(screen.getByText('Raise jev_suggest_threshold from 0.55 toward 0.65.')).toBeTruthy();

    await fireEvent.input(screen.getByPlaceholderText('Rule name'), {
      target: { value: 'Billing ticket matcher' },
    });
    await fireEvent.input(screen.getByPlaceholderText('match_expr (e.g. category == "slack")'), {
      target: { value: 'category == "slack"' },
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Simulate' }));
    await waitFor(() =>
      expect(screen.getByText('Simulation matched 1 / 10 recent digests')).toBeTruthy()
    );

    await fireEvent.click(screen.getByRole('button', { name: 'Add Rule' }));
    await waitFor(() => expect(createdName).toBe('Billing ticket matcher'));
  });

  it('handles null calibration slices gracefully without getting stuck refreshing', async () => {
    testServer.use(
      http.get('*/v1/assistant/triage/correlation-rules', () => HttpResponse.json({ rules: [] })),
      http.get('*/v1/assistant/triage/grouping/feedback*', () =>
        HttpResponse.json({
          total_events: 0,
          auto_attached: 0,
          suggested: 0,
          user_merged: 0,
          user_split: 0,
          user_accepted: 0,
          user_rejected: 0,
          jev_buckets: null,
          recommendations: null,
          recent_lessons: null,
          recent_events: null,
          active_rules_count: 0,
          exclusions_count: 0,
        })
      )
    );

    render(TriageGroupingSection, {
      props: {
        grouping: {
          enabled: true,
          jev_enabled: true,
          jev_auto_attach_threshold: 0.85,
          jev_auto_attach_margin: 0.15,
          jev_suggest_threshold: 0.55,
          untrusted_semantic_mode: 'suggest_only',
          max_tracks_per_briefing: 8,
          grouping_instructions: '',
        },
        onChange: vi.fn(),
      },
    });

    await waitFor(() => expect(screen.getByText('Auto-attached: 0')).toBeTruthy());
    const refreshBtn = screen.getByRole('button', { name: 'Refresh Calibration' });

    expect(refreshBtn).toBeTruthy();
    expect(refreshBtn.hasAttribute('disabled')).toBe(false);
  });
});
