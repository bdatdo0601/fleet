import { HttpResponse, http } from 'msw';
import { readJsonObject, toJsonValue } from './lib/decode';

export function createBriefingTestHandlers() {
  return [
    http.get('/v1/assistant/briefing', () =>
      HttpResponse.json({
        items: [],
        counts: { total: 0, action: 0, fyi: 0, deferred: 0 },
        max_items: 12,
        recheck_policy: 'active',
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
          recheck_policy: 'active',
        },
      })
    ),
    http.get('/v1/assistant/inbox/:id/run', ({ params }) => {
      const id = Number(params.id || 0);

      return HttpResponse.json({
        inbox: {
          id,
          channel_id: 'general',
          source: 'event_triage',
          status: 'done',
        },
        spec: {
          lane: 'background',
          visibility: 'silent',
          approval_policy: 'auto',
        },
        run: null,
        steps: [],
      });
    }),
    http.post('/v1/assistant/inbox/:id/escalate', ({ params }) =>
      HttpResponse.json({
        ok: true,
        inbox_id: Number(params.id || 0),
        channel_id: 'general',
        topic_id: 'top-escalated',
      })
    ),
    http.patch('/v1/assistant/topics/:id', () => HttpResponse.json({ ok: true })),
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
    http.post('/v1/assistant/composer/assist', () => HttpResponse.json({ enabled: false })),
    http.get('/v1/assistant/composer/actions', () =>
      HttpResponse.json({
        actions: [],
        decision_model: 'typesafe/jev-1.16',
        extraction_model: 'cloudflare/clairic',
      })
    ),
    http.get('/v1/assistant/composer/actions/:id', ({ params }) =>
      HttpResponse.json({
        action: {
          id: String(params.id || ''),
          source: 'custom',
          enabled: true,
          label: String(params.id || ''),
          trigger: 'Sample trigger',
          target_kind: 'builtin',
          target_ref: 'open_schedules',
          execution_policy: 'confirm',
          transcript_mode: 'compact_log',
        },
      })
    ),
    http.put('/v1/assistant/composer/actions/:id', async ({ params, request }) => {
      const rec = readJsonObject(toJsonValue(await request.json())) ?? {};

      return HttpResponse.json({
        action: {
          id: String(params.id || ''),
          source: 'custom',
          enabled: true,
          label: 'Custom Action',
          trigger: 'Sample trigger',
          target_kind: 'mcp',
          target_ref: 'mcp.demo.tool',
          execution_policy: 'confirm',
          transcript_mode: 'compact_log',
          ...rec,
        },
      });
    }),
    http.patch('/v1/assistant/composer/actions/:id', async ({ params, request }) => {
      const rec = readJsonObject(toJsonValue(await request.json())) ?? {};

      return HttpResponse.json({
        action: {
          id: String(params.id || ''),
          source: 'builtin',
          enabled: true,
          label: String(params.id || ''),
          trigger: 'Sample trigger',
          target_kind: 'builtin',
          target_ref: 'open_schedules',
          execution_policy: 'auto',
          transcript_mode: 'compact_log',
          ...rec,
        },
      });
    }),
    http.delete('/v1/assistant/composer/actions/:id', () => HttpResponse.json({ ok: true })),
    http.post('/v1/assistant/composer/actions/:id/test', ({ params }) =>
      HttpResponse.json({
        action_id: String(params.id || ''),
        all_passed: true,
        cases: [],
      })
    ),
    http.post('/v1/assistant/composer/actions/prepare', () =>
      HttpResponse.json({
        action_id: '',
        label: '',
        execution_policy: 'confirm',
        target_kind: 'builtin',
        args: {},
        ready: false,
        requires_confirm: false,
      })
    ),
    http.post('/v1/assistant/composer/actions/execute', () =>
      HttpResponse.json({ handled: false, status: 'fallback', fallback: 'chat' })
    ),
    http.post('/v1/assistant/composer/fastpath', () =>
      HttpResponse.json({ handled: false, fallback: 'chat' })
    ),
  ];
}
