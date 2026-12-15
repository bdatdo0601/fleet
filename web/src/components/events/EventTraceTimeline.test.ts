import { cleanup, render, screen } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, it } from 'vitest';
import { setupFleetTestServer, testServer } from '../../test-server.test-utils';
import EventTraceTimeline from './EventTraceTimeline.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();
});

describe('EventTraceTimeline', () => {
  it('renders chronological decision trace and linked digest for an event', async () => {
    testServer.use(
      http.get('/v1/assistant/events/42/trace', () =>
        HttpResponse.json({
          digest: {
            id: 'dg-pr-42',
            title: 'PR #42 CI checks failed',
            status: 'investigating',
            escalated_channel: 'work',
            escalated_topic_id: 'top-42',
          },
          decisions: [
            {
              id: 1,
              raw_event_id: 42,
              stage: 'ingress',
              outcome: 'digest',
              actor_type: 'policy',
              actor_id: 'default',
              reason: 'stayed in digest buffer for triage',
              trust_verdict: 'untrusted',
              trust_source: 'github:webhook',
              channel_id: 'work',
              created_at: '2026-12-14T10:00:00Z',
            },
            {
              id: 2,
              raw_event_id: 42,
              digest_id: 'dg-pr-42',
              stage: 'triage',
              outcome: 'investigate',
              actor_type: 'llm',
              actor_id: 'triage',
              reason: 'failing test run on main PR',
              channel_id: 'work',
              created_at: '2026-12-14T10:01:00Z',
            },
            {
              id: 3,
              raw_event_id: 42,
              digest_id: 'dg-pr-42',
              stage: 'notify',
              outcome: 'notify',
              actor_type: 'jev',
              actor_id: 'notify_gate',
              reason: 'actionability: CI regression on main',
              channel_id: 'work',
              created_at: '2026-12-14T10:02:00Z',
            },
          ],
          approvals: [
            {
              id: 'apr-1',
              tool_name: 'github_comment',
              status: 'pending',
            },
          ],
        })
      )
    );

    render(EventTraceTimeline, {
      props: {
        mode: 'event',
        targetId: 42,
      },
    });

    await screen.findByText('stayed in digest buffer for triage');
    await screen.findByText('failing test run on main PR');
    await screen.findByText('actionability: CI regression on main');
    await screen.findByText('Digest: investigating');
    await screen.findByText('github_comment: pending');
  });
});
