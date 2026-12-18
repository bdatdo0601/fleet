// oxlint-disable landmines/colocated-tests -- integration test covers src/views/TriageView.svelte and src/components/triage/*
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { getStringProp, parseJsonObject, readJsonObject } from '../lib/decode';
import { setupFleetTestServer, testServer } from '../test-server.test-utils';
import TriageView from './TriageView.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();
});

describe('TriageView integration', () => {
  it('loads Rules, runs dry-run simulator, inspects Digests & triggers Force Triage, updates Policy & previews prompt, and lists Decision Log', async () => {
    let savedInstructions = '';

    testServer.use(
      http.get('/v1/assistant/triage/status', () =>
        HttpResponse.json({
          enabled: true,
          ready_count: 1,
          settling_count: 0,
          deferred_count: 0,
          open_count: 2,
          last_run_at: '2026-12-17T12:00:00Z',
        })
      ),
      http.get('/v1/assistant/triage/rules', () =>
        HttpResponse.json({
          rules: [
            {
              id: 'rule-github-noise',
              position: 40,
              name: 'GitHub Routine Chatter',
              enabled: true,
              origin: 'agent',
              match_expr: 'source == "github" && type == "github.push"',
              action: 'noise',
              hit_count: 7,
            },
          ],
        })
      ),
      http.get('/v1/assistant/triage/suggestions', () => HttpResponse.json({ suggestions: [] })),
      http.post('/v1/assistant/triage/rules/simulate', async ({ request }) => {
        const body = parseJsonObject(await request.text()) ?? {};

        return HttpResponse.json({
          ok: true,
          total_checked: 12,
          matched_count: 4,
          samples: [
            {
              digest_id: 'dg-1',
              event_type: getStringProp(body, 'match_expr'),
              title: 'Pushed main',
            },
          ],
        });
      }),
      http.get('/v1/assistant/triage/digests', () =>
        HttpResponse.json({
          items: [
            {
              id: 'dg-pkt-1',
              trace_key: 'gh:pr:org/repo#99',
              category: 'github',
              subject: 'github:org/repo#99',
              title: 'CI failure on PR #99',
              severity: 'error',
              event_count: 3,
              trusted: true,
              settle_tier: 'immediate',
              packet_state: 'collecting',
              created_at: '2026-12-17T11:55:00Z',
              updated_at: '2026-12-17T11:58:00Z',
            },
          ],
          collecting_count: 1,
        })
      ),
      http.post('/v1/assistant/triage/digests/:id/triage', ({ params }) =>
        HttpResponse.json({
          ok: true,
          digest: {
            id: String(params.id || ''),
            category: 'github',
            title: 'CI failure on PR #99',
            severity: 'error',
            event_count: 3,
            trusted: true,
            settle_tier: 'immediate',
            packet_state: 'triaged',
            triage_outcome: 'surfaced',
            created_at: '2026-12-17T11:55:00Z',
            updated_at: '2026-12-17T12:00:00Z',
          },
        })
      ),
      http.get('/v1/assistant/config', () =>
        HttpResponse.json({
          events: {
            quiet_hours_start: '23:00',
            quiet_hours_end: '07:00',
            timezone: 'UTC',
            triage: {
              enabled: true,
              ingest_audit_events: false,
              compaction_mode: 'auto',
              compact_min_events: 3,
              compact_max_chars: 1500,
              triage_instructions: savedInstructions,
              settle_tiers: [
                {
                  id: 'immediate',
                  label: 'Immediate',
                  match_expr: 'severity in ["error", "critical"]',
                  debounce_seconds: 0,
                  max_wait_seconds: 0,
                  max_events_per_packet: 20,
                },
              ],
            },
          },
        })
      ),
      http.patch('/v1/assistant/config', async ({ request }) => {
        const body = parseJsonObject(await request.text()) ?? {};
        const events = readJsonObject(body.events);
        const triage = readJsonObject(events?.triage);
        savedInstructions = getStringProp(triage, 'triage_instructions');

        return HttpResponse.json({ events });
      }),
      http.get('/v1/assistant/triage/prompt-preview', () =>
        HttpResponse.json({
          system_prompt: `VERBATIM PROMPT PREVIEW\n${savedInstructions}`,
          triage_instructions: savedInstructions,
          model: 'deepseek/deepseek-v4.1-flash-1214',
          compaction_model: 'google/gemini-2.5-flash',
          research_model: 'anthropic/claude-sonnet-5.5',
          suggest_rules: false,
        })
      ),
      http.get('/v1/assistant/triage/decisions', () =>
        HttpResponse.json({
          decisions: [
            {
              id: 42,
              digest_id: 'dg-pkt-1',
              briefing_id: 'br-99',
              stage: 'triage',
              outcome: 'surfaced',
              actor_type: 'llm',
              actor_id: 'deepseek',
              reason: 'PR #99 requires author review',
              created_at: '2026-12-17T12:00:00Z',
            },
          ],
        })
      ),
      http.get('/v1/assistant/triage/intelligence', () =>
        HttpResponse.json({
          window_days: 30,
          distill_enabled: true,
          structured_output: true,
          stream_profiles: [
            {
              id: 'github',
              category: 'github',
              label: 'GitHub',
              archetype: 'work_item',
              group_key: 'github',
              group_label: 'GitHub',
              track_kind: 'pr',
              track_badge: 'PR',
              source: 'builtin',
            },
          ],
          source_signals: [],
          policy: {
            path: '_agent/memory/TRIAGE_POLICY.md',
            markdown: '# Triage Editorial Policy\n',
            is_scaffold: true,
            feedback_count: 0,
            needs_distill: false,
          },
        })
      )
    );

    render(TriageView, { props: { subRoute: 'rules' } });

    await screen.findByText('GitHub Routine Chatter');
    expect(screen.queryByRole('button', { name: 'Reset Built-ins' })).toBeNull();
    expect(screen.getByRole('button', { name: /Agent/i })).toBeTruthy();
    await screen.findByText('agent');
    const simInput = screen.getByPlaceholderText(/source == "github"/);
    await fireEvent.input(simInput, { target: { value: 'type == "github.push"' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Simulate Against Recent Packets' }));
    await screen.findByText(/12 recent packet\(s\)/);
    cleanup();

    render(TriageView, { props: { subRoute: 'digests' } });
    await screen.findByText('CI failure on PR #99');
    await fireEvent.click(screen.getByRole('button', { name: 'Force Triage' }));
    cleanup();

    render(TriageView, { props: { subRoute: 'policy' } });

    const instrBox = await screen.findByPlaceholderText(
      /Explicit instructions for Stage 2 Triage LLM/
    );

    await fireEvent.input(instrBox, { target: { value: 'Always prioritize #deploy warnings.' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Save Triage Policy' }));

    await waitFor(() => {
      expect(savedInstructions).toBe('Always prioritize #deploy warnings.');
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Inspect Full System Prompt' }));
    await screen.findByText(/VERBATIM PROMPT PREVIEW/);
    cleanup();

    render(TriageView, { props: { subRoute: 'intelligence' } });
    await screen.findByText('Registered Stream Profiles (1)');
    cleanup();

    render(TriageView, { props: { subRoute: 'decisions' } });
    await screen.findByText('PR #99 requires author review');
    await screen.findByText('br-99');
  });

  it('displays visible error banner when triage status reports last_error', async () => {
    testServer.use(
      http.get('/v1/assistant/triage/status', () =>
        HttpResponse.json({
          enabled: true,
          ready_count: 2,
          settling_count: 1,
          deferred_count: 0,
          open_count: 0,
          last_run_at: '2026-12-18T14:00:00Z',
          last_error: 'assistant API key is not configured',
        })
      ),
      http.get('/v1/assistant/triage/rules', () => HttpResponse.json({ rules: [] })),
      http.get('/v1/assistant/triage/suggestions', () => HttpResponse.json({ suggestions: [] }))
    );

    render(TriageView, { props: { subRoute: 'rules' } });

    await screen.findByText(/Last triage sweep error: assistant API key is not configured/);
  });
});
