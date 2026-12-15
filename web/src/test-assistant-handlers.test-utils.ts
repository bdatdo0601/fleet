import { HttpResponse, http } from 'msw';

export function createBriefingTestHandlers() {
  return [
    http.get('/v1/assistant/briefing', () =>
      HttpResponse.json({
        items: [],
        counts: { total: 0, action: 0, fyi: 0, deferred: 0 },
        max_items: 12,
        fyi_ttl_hours: 4,
        action_ttl_hours: 24,
      })
    ),
    http.post('/v1/assistant/briefing/clear', () =>
      HttpResponse.json({
        ok: true,
        cleared: 0,
        board: {
          items: [],
          counts: { total: 0, action: 0, fyi: 0, deferred: 0 },
          max_items: 12,
          fyi_ttl_hours: 4,
          action_ttl_hours: 24,
        },
      })
    ),
    http.get('/v1/assistant/attention', () =>
      HttpResponse.json({
        agents: [],
        topics: [],
        approvals: [],
        digest: [],
        mutes: [],
        counts: {
          total: 0,
          waiting_agents: 0,
          idle_agents: 0,
          topics: 0,
          approvals: 0,
          open_digest: 0,
          notified_digest: 0,
          investigating_digest: 0,
          handled_digest: 0,
          noise_digest: 0,
        },
      })
    ),
    http.get('/v1/assistant/digest', () =>
      HttpResponse.json({
        items: [],
        open_count: 0,
        notified_count: 0,
        investigating_count: 0,
        handled_count: 0,
        noise_count: 0,
        has_more: false,
        next_cursor: '',
      })
    ),
  ];
}
