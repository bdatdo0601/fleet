import { HttpResponse, http } from 'msw';
import { getStringProp, parseJsonObject, readJsonObject, toJsonValue } from './lib/decode';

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
    http.get('/v1/assistant/briefing/:id/digests', () => HttpResponse.json({ digests: [] })),
    http.post('/v1/assistant/briefing/:id/action', async ({ params, request }) => {
      const body = parseJsonObject(await request.text()) ?? {};

      return HttpResponse.json({
        ok: true,
        action: getStringProp(body, 'action') || 'done',
        digest_id: String(params.id || ''),
      });
    }),
    http.post('/v1/assistant/digest/:id/action', async ({ params, request }) => {
      const body = parseJsonObject(await request.text()) ?? {};

      return HttpResponse.json({
        ok: true,
        action: getStringProp(body, 'action') || 'done',
        digest_id: String(params.id || ''),
      });
    }),
    http.get('/v1/assistant/triage/rules', () => HttpResponse.json({ rules: [] })),
    http.post('/v1/assistant/triage/rules', async ({ request }) => {
      const body = parseJsonObject(await request.text()) ?? {};

      return HttpResponse.json({
        ok: true,
        rule: {
          id: getStringProp(body, 'id') || 'rule-test-1',
          position: 10,
          name: getStringProp(body, 'name') || 'Rule',
          enabled: true,
          origin: 'user',
          match_expr: getStringProp(body, 'match_expr') || 'true',
          action: getStringProp(body, 'action') || 'noise',
        },
      });
    }),
    http.put('/v1/assistant/triage/rules/reorder', () =>
      HttpResponse.json({ ok: true, rules: [] })
    ),
    http.post('/v1/assistant/triage/rules/reset-builtins', () =>
      HttpResponse.json({ ok: true, rules: [] })
    ),
    http.put('/v1/assistant/triage/rules/:id', async ({ params, request }) => {
      const body = parseJsonObject(await request.text()) ?? {};

      return HttpResponse.json({
        ok: true,
        rule: {
          id: String(params.id || 'rule-1'),
          position: 10,
          name: getStringProp(body, 'name') || 'Rule',
          enabled: Boolean(body.enabled ?? true),
          origin: getStringProp(body, 'origin') || 'user',
          match_expr: getStringProp(body, 'match_expr') || 'true',
          action: getStringProp(body, 'action') || 'noise',
        },
      });
    }),
    http.delete('/v1/assistant/triage/rules/:id', () => HttpResponse.json({ ok: true })),
    http.post('/v1/assistant/triage/rules/simulate', () =>
      HttpResponse.json({ ok: true, total_checked: 0, matched_count: 0, samples: [] })
    ),
    http.get('/v1/assistant/triage/suggestions', () => HttpResponse.json({ suggestions: [] })),
    http.get('/v1/assistant/triage/digests', () => HttpResponse.json({ items: [] })),
    http.get('/v1/assistant/triage/prompt-preview', () =>
      HttpResponse.json({
        system_prompt: 'Default Triage System Prompt',
        triage_instructions: '',
        model: 'deepseek/deepseek-v4.1-flash-1214',
        compaction_model: 'google/gemini-2.5-flash',
        research_model: 'anthropic/claude-sonnet-5.5',
        suggest_rules: false,
      })
    ),
    http.get('/v1/assistant/triage/decisions', () => HttpResponse.json({ decisions: [] })),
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
