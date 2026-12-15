import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, it } from 'vitest';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import ApprovalProvenanceBox from './ApprovalProvenanceBox.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();
});

describe('ApprovalProvenanceBox', () => {
  it('shows effect class, HITL rule/reason, untrusted inputs, and fetches approval trace', async () => {
    testServer.use(
      http.get('/v1/assistant/approvals/apr-prov-1/trace', () =>
        HttpResponse.json({
          decisions: [
            {
              id: 11,
              approval_id: 'apr-prov-1',
              stage: 'hitl',
              outcome: 'hitl_ask',
              actor_type: 'policy',
              actor_id: 'external_mcp:external=ask',
              reason: 'untrusted external effect requires approval',
              trust_verdict: 'untrusted',
              trust_source: 'github:webhook',
              created_at: '2026-12-14T10:05:00Z',
            },
          ],
        })
      )
    );

    render(ApprovalProvenanceBox, {
      props: {
        approval: {
          id: 'apr-prov-1',
          tool_name: 'github_comment',
          hitl_effect_class: 'external_effect',
          hitl_reason: 'untrusted_external_effect',
          hitl_rule: 'external_mcp:external=ask',
          hitl_scorecard: {
            score: 15,
            band: 'ask',
            auto_min: 80,
            ask_below: 20,
            factors: [
              { key: 'actor', label: 'Untrusted actor', delta: -30, reason: 'untrusted_actor' },
              {
                key: 'blast_radius',
                label: 'External effect',
                delta: -25,
                reason: 'external_effect_action',
              },
            ],
          },
          trigger_source: 'event_batch',
          trigger_actor: 'triage',
          trigger_digest_id: 'dg-99',
          untrusted_events: [
            {
              event_id: 120,
              source: 'github:webhook',
              type: 'github.issue_comment',
              actor: 'octocat',
              trust_source: 'untrusted',
            },
          ],
        },
      },
    });

    screen.getByText('External effect');
    screen.getByText('Why flagged: untrusted_external_effect');
    screen.getByText('external_mcp:external=ask');
    screen.getByText('Score 15/100 · ask');
    screen.getByText('Untrusted actor -30');
    screen.getByText('External effect -25');
    screen.getByText(/github:webhook · github.issue_comment \(octocat\) \[untrusted\]/);

    await fireEvent.click(screen.getByRole('button', { name: 'Trace Decision' }));
    await screen.findByText('untrusted external effect requires approval');
  });
});
