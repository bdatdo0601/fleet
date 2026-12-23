import { HttpResponse, http } from 'msw';

export function createMemoryTestHandlers() {
  return [
    http.get('/v1/memory', () => HttpResponse.json({ memories: [] })),
    http.get('/v1/memory/policy', () =>
      HttpResponse.json({ enabled: true, agent_read_enabled: true })
    ),
    http.get('/v1/memory/context', () =>
      HttpResponse.json({
        pinned_count: 0,
        active_count: 0,
        observation_count: 0,
        total_count: 0,
        rendered: '',
      })
    ),
    http.get('/v1/memory/item', () =>
      HttpResponse.json({ memory: null, edges: [], evidence: [], recent_usage: [], history: [] })
    ),
    http.get('/v1/memory/scopes', () => HttpResponse.json({ scopes: [] })),
    http.get('/v1/memory/history', () => HttpResponse.json({ revisions: [] })),
    http.get('/v1/memory/activity', () => HttpResponse.json({ revisions: [] })),
    http.get('/v1/memory/graph', () =>
      HttpResponse.json({ nodes: [], edges: [], contradictions: [] })
    ),
    http.get('/v1/memory/observations', () =>
      HttpResponse.json({ observations: [], unreflected: [] })
    ),
    http.get('/v1/memory/jobs', () => HttpResponse.json({ jobs: [] })),
    http.get('/v1/memory/reflector', () =>
      HttpResponse.json({ configured: false, enabled: false })
    ),
    http.get('/v1/memory/decay/config', () =>
      HttpResponse.json({
        active_threshold: 0.35,
        dormant_threshold: 0.1,
        reinforce_step: 0.25,
        stability_growth: 1.5,
        max_stability_days: 365,
        fault_strength_mult: 0.5,
        fault_stability_mult: 0.5,
        kind_stability_days: {},
      })
    ),
  ];
}
