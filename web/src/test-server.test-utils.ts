import { HttpResponse, http } from 'msw';
import { setupServer } from 'msw/node';
import { afterAll, afterEach, beforeAll } from 'vitest';
import { getStringProp, type JsonObject, parseJsonObject } from './lib/decode';

export function buildOverviewPayload(isAdmin = true) {
  return {
    caller: {
      name: isAdmin ? 'macbook' : 'iphone',
      ip: '100.64.0.10',
      group: isAdmin ? 'admin' : 'family',
      is_admin: isAdmin,
    },
    server: {
      version: '1.2.3',
      commit: 'abc1234',
      uptime_seconds: 3600,
      lighthouse_ip: '100.64.0.1',
      api_port: 8080,
      mesh_cidr: '100.64.0.0/16',
      tls_domain: 'fleet.example.com',
    },
    devices: { total: 4, online: 3, active: 4, admins: 1, managed: 2, mobiles: 1 },
    agents: { total: 2, live: 1, working: 1, waiting: 1, idle: 0, closed: 1 },
    memory: {
      total: 12,
      active: 10,
      always_count: 3,
      searchable_count: 7,
      pending_proposals: 2,
    },
    assistant: {
      enabled: true,
      pending_approvals: 1,
      needs_user_topics: 1,
      attention_count: 3,
      unread_digest: 1,
    },
    nodes: { online: 2, total: 2 },
    ddns: { configured: true, name: 'fleet.example.com', zone_id: 'zone-1' },
    plugins: {
      installed: 0,
      with_edge: 0,
      with_storage: 0,
      with_mcp: 0,
    },
  };
}

export function createDefaultHandlers() {
  return [
    http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))),
    http.get('/v1/sessions', () => HttpResponse.json({ sessions: [], nodes: [], profiles: [] })),
    http.get('/v1/providers', () => HttpResponse.json({ nodes: [], profiles: [] })),
    http.get('/v1/agents/config', () =>
      HttpResponse.json({ default_devices: [], default_strategy: 'least_loaded', devices: {} })
    ),
    http.get('/v1/agents/routing', () =>
      HttpResponse.json({ default_devices: [], default_strategy: 'least_loaded', devices: {} })
    ),
    http.get('/v1/agents/paths', () => HttpResponse.json({ paths: [], repos: [], workspaces: {} })),
    http.get('/v1/assistant/inbox', () =>
      HttpResponse.json({
        items: [],
        counts: { queued: 0, running: 0, done: 0, failed: 0, cancelled: 0 },
        workers: {
          max_workers: 8,
          max_background_workers: 4,
          active_total: 0,
          active_interactive: 0,
          active_background: 0,
          workers: [],
        },
      })
    ),
    http.post('/v1/assistant/inbox/:id/cancel', ({ params }) =>
      HttpResponse.json({
        ok: true,
        cancelled: true,
        item: {
          id: Number(params.id || 0),
          channel_id: 'general',
          source: 'event',
          status: 'cancelled',
        },
      })
    ),
    http.post('/v1/assistant/inbox/:id/retry', ({ params }) =>
      HttpResponse.json({
        ok: true,
        item: {
          id: Number(params.id || 0),
          channel_id: 'general',
          source: 'event',
          status: 'queued',
        },
      })
    ),
    http.post('/v1/assistant/inbox/:id/stop', () => HttpResponse.json({ ok: true, stopped: true })),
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
    http.post('/v1/assistant/digest/:id/action', async ({ params, request }) => {
      const body = parseJsonObject(await request.text()) ?? {};

      return HttpResponse.json({
        ok: true,
        action: getStringProp(body, 'action') || 'done',
        digest_id: String(params.id || ''),
      });
    }),
    http.get('/v1/assistant/triage/status', () =>
      HttpResponse.json({
        enabled: true,
        max_pending_digests: 10,
        open_count: 0,
        ready_count: 0,
        settling_count: 0,
        pending_digests_count: 0,
        dead_events_count: 0,
      })
    ),
    http.post('/v1/assistant/triage/run', () =>
      HttpResponse.json({
        ok: true,
        status: {
          enabled: true,
          max_pending_digests: 10,
          reviewed_count: 0,
          open_count: 0,
          ready_count: 0,
          settling_count: 0,
          pending_digests_count: 0,
        },
      })
    ),
    http.get('/v1/assistant/events/decisions', () => HttpResponse.json({ decisions: {} })),
    http.get('/v1/assistant/events/:id/trace', () => HttpResponse.json({ decisions: [] })),
    http.get('/v1/assistant/digest/:id/trace', () => HttpResponse.json({ decisions: [] })),
    http.get('/v1/assistant/approvals/:id/trace', () => HttpResponse.json({ decisions: [] })),
    http.get('/v1/events/dead', () => HttpResponse.json({ dead_events: [] })),
    http.post('/v1/events/dead/:id/replay', () => HttpResponse.json({ ok: true })),
    http.post('/v1/events/dead/:id/discard', () => HttpResponse.json({ ok: true })),
    http.get('/v1/assistant/stream-prefs', () => HttpResponse.json({ content: '' })),
    http.put('/v1/assistant/stream-prefs', async ({ request }) => {
      const body = parseJsonObject(await request.text()) ?? {};

      return HttpResponse.json({
        ok: true,
        content: getStringProp(body, 'content'),
      });
    }),
    http.post('/v1/assistant/events/rules/test', () =>
      HttpResponse.json({
        ok: true,
        total_checked: 0,
        matched_count: 0,
        samples: [],
      })
    ),
    http.get('/v1/assistant/channels', () =>
      HttpResponse.json({
        channels: [
          {
            id: 'general',
            name: 'general',
            is_default: true,
            default_model: 'google/gemini-2.5-pro',
          },
        ],
      })
    ),
    http.get('/v1/assistant/messages', () =>
      HttpResponse.json({ messages: [], topics: [], has_more: false })
    ),
    http.get('/v1/assistant/topics', () => HttpResponse.json({ topics: [] })),
    http.post('/v1/assistant/topics/merge', () =>
      HttpResponse.json({
        topic: { id: 'top-merged', title: 'Merged', slug: 'merged' },
        merged_count: 1,
      })
    ),
    http.post('/v1/assistant/topics/batch', () => HttpResponse.json({ topics: [] })),
    http.post('/v1/assistant/topics/tidy', () =>
      HttpResponse.json({
        ok: true,
        report: {
          trigger: 'manual',
          reconciled: 0,
          orphans_pruned: 0,
          archived: 0,
          decayed: 0,
          merged: 0,
          ran_at: new Date().toISOString(),
        },
      })
    ),
    http.get('/v1/assistant/config', () =>
      HttpResponse.json({ enabled: true, default_model: 'google/gemini-2.5-pro', mcp_servers: [] })
    ),
    http.get('/v1/assistant/schedules', () =>
      HttpResponse.json({ timers: [], watches: [], builtins: [] })
    ),
    http.get('/v1/assistant/location', () => HttpResponse.json({ locations: [] })),
    http.get('/v1/assistant/permissions', () =>
      HttpResponse.json({ rules: [], observed: [], grants: [] })
    ),
    http.get('/v1/assistant/permissions/paths', () => HttpResponse.json({ entries: [] })),
    http.get('/v1/assistant/permissions/grants', () => HttpResponse.json({ grants: [] })),
    http.get('/v1/assistant/permissions/event-trust', () => HttpResponse.json({ rules: [] })),
    http.get('/v1/assistant/workspace', () => HttpResponse.json({ files: [], dirs: [] })),
    http.get('/v1/assistant/approvals', () => HttpResponse.json({ approvals: [] })),
    http.get('/v1/assistant/timers', () => HttpResponse.json({ timers: [] })),
    http.get('/v1/assistant/skills', () => HttpResponse.json({ skills: [] })),
    http.get('/v1/assistant/vault/file', () => HttpResponse.json({ content: '', exists: false })),
    http.get('/v1/assistant/vault/files', () => HttpResponse.json({ files: [] })),
    http.get('/v1/assistant/vault/search', () => HttpResponse.json({ hits: [] })),
    http.get('/v1/assistant/vault/history', () => HttpResponse.json({ commits: [] })),
    http.post('/v1/assistant/presence', () => HttpResponse.json({ ok: true })),
    http.post('/v1/assistant/receipts', () => HttpResponse.json({ ok: true })),
    http.post('/v1/assistant/digest/read-all', () => HttpResponse.json({ ok: true, marked: 0 })),
    http.post('/v1/assistant/events/:id/escalate', () =>
      HttpResponse.json({ ok: true, channel_id: 'general', topic_id: 'top-event-1', message_id: 1 })
    ),
    http.get('/v1/events', () => HttpResponse.json({ events: [], has_more: false })),
    http.get('/v1/devices', () => HttpResponse.json({ devices: [], ca_id: 'ca-1' })),
    http.get('/v1/revocations', () => HttpResponse.json({ revocations: [] })),
    http.get('/v1/assistant/status', () =>
      HttpResponse.json({ enabled: true, pending_approvals: 0, needs_user_topics: 0 })
    ),
    http.get('/v1/assistant/doctor', () => HttpResponse.json({ checks: [] })),
    http.get('/v1/assistant/mcp', () => HttpResponse.json({ servers: [] })),
    http.get('/v1/assistant/sandbox/files', () => HttpResponse.json({ files: [] })),
    http.get('/v1/assistant/files', () => HttpResponse.json({ files: [] })),
    http.get('/v1/ddns', () => HttpResponse.json({ configured: false })),
    http.get('/v1/tls', () => HttpResponse.json({ configured: false })),
    http.get('/v1/logs', () => HttpResponse.json({ text: '', lines: [] })),
    http.get('/v1/plugins', () => HttpResponse.json({ plugins: [] })),
    http.get('/v1/plugins/doctor', () => HttpResponse.json({ healthy: true, plugins: [] })),
    http.get('/v1/plugins/:name', ({ params }) =>
      HttpResponse.json(
        { error: `plugin "${String(params.name)}" is not installed` },
        { status: 404 }
      )
    ),
    http.get('/v1/plugins/:name/store/collections', () => HttpResponse.json({ collections: [] })),
    http.get('/v1/plugins/:name/store/search', () => HttpResponse.json({ records: [] })),
    http.get('/v1/plugins/:name/store/:collection', () => HttpResponse.json({ records: [] })),
    http.get('/v1/nebula/status', () => HttpResponse.json({ running: true, restart_count: 0 })),
    http.get('/v1/memory', () => HttpResponse.json({ entries: [] })),
    http.get('/v1/memory/context', () => HttpResponse.json({ content: '', items: [] })),
    http.get('/v1/memory/item', () => HttpResponse.json({ entry: null })),
    http.get('/v1/memory/scopes', () => HttpResponse.json({ scopes: [] })),
    http.get('/v1/memory/history', () => HttpResponse.json({ revisions: [] })),
    http.get('/v1/memory/proposals', () => HttpResponse.json({ proposals: [] })),
    http.get('/v1/memory/curator', () => HttpResponse.json({ status: { configured: false } })),
    http.post('/v1/telemetry/machines/sample', () =>
      HttpResponse.json({ ok: true, sampled: [], errors: {} })
    ),
    http.get('/v1/telemetry/observability/status', () =>
      HttpResponse.json({
        installed: true,
        running: true,
        url: 'https://observability.fleet.example.com',
        domain: 'fleet.example.com',
        vm_ok: true,
        vl_ok: true,
        vmui_url: '/v1/telemetry/vmui/vmui/',
        vlui_url: '/v1/telemetry/vmui/select/vmui/',
        vmui_external_url: 'https://observability.fleet.example.com/vmui/',
        vlui_external_url: 'https://observability.fleet.example.com/select/vmui/',
        tailed_logs: ['serve'],
        scraped_plugins: [],
        spool_bytes: 0,
        spool_files: 0,
      })
    ),
    http.get('/v1/telemetry/inference', () =>
      HttpResponse.json({
        window: '24h',
        since: '2026-12-13T00:00:00Z',
        generated_at: '2026-12-14T00:00:00Z',
        truncated: false,
        total_scanned: 0,
        totals: {
          calls: 0,
          ok_calls: 0,
          error_calls: 0,
          timeout_calls: 0,
          canceled_calls: 0,
          fallback_calls: 0,
          local_calls: 0,
          error_rate_pct: 0,
          cost_usd: 0,
          cost_share_pct: 0,
          avg_cost_usd: 0,
          prompt_tokens: 0,
          cached_tokens: 0,
          completion_tokens: 0,
          reasoning_tokens: 0,
          cache_hit_pct: 0,
          avg_duration_ms: 0,
          p50_ms: 0,
          p95_ms: 0,
          p99_ms: 0,
          max_ms: 0,
          ttft_p50_ms: 0,
          ttft_p95_ms: 0,
          tokens_per_sec: 0,
        },
        lanes: [],
        modules: [],
        streams: [],
        models: [],
        timeline: [],
        insights: [],
        health: {
          status: 'healthy',
          summary: 'All systems nominal',
          assistant_reachable: true,
          daily_spend_usd: 0,
          daily_soft_cap_usd: 10,
          active_runs: 0,
          subsystems: [],
        },
        filters: { modules: [], streams: [], models: [] },
        recent_calls: [],
        slowest_calls: [],
        failed_calls: [],
        fallback_calls: [],
      })
    ),
    http.get('/v1/telemetry/machines', () =>
      HttpResponse.json({
        window: '24h',
        since: '2026-12-13T00:00:00Z',
        generated_at: '2026-12-14T00:00:00Z',
        selected_device: 'all',
        summary: {
          machine_count: 0,
          reporting_count: 0,
          online_count: 0,
          total_fleet_binaries: 0,
          total_fleet_processes: 0,
          total_browser_processes: 0,
          total_orphan_processes: 0,
          total_fleet_cpu_pct: 0,
          avg_fleet_cpu_host_pct: 0,
          total_fleet_rss_bytes: 0,
          total_browser_rss_bytes: 0,
        },
        machines: [],
        timeline: [],
        role_series: [],
        orphan_logs: [],
        insights: [],
      })
    ),
    http.get('/v1/telemetry/ops', () =>
      HttpResponse.json({
        window: '24h',
        since: '2026-12-13T00:00:00Z',
        generated_at: '2026-12-14T00:00:00Z',
        health: {
          status: 'healthy',
          summary: 'All systems nominal',
          assistant_reachable: true,
          daily_spend_usd: 0,
          daily_soft_cap_usd: 10,
          active_runs: 0,
          subsystems: [],
        },
        timeline: [],
        failed_calls: [],
      })
    ),
    http.get('/v1/telemetry/traffic', () =>
      HttpResponse.json({
        window: '24h',
        since: '2026-12-13T00:00:00Z',
        generated_at: '2026-12-14T00:00:00Z',
        totals: {
          requests: 0,
          error_rate_pct: 0,
          avg_latency_ms: 0,
          http_ingress_bytes: 0,
          http_egress_bytes: 0,
          mesh_rx_bytes_per_sec: 0,
          mesh_tx_bytes_per_sec: 0,
        },
        by_endpoint: [],
        timeline: [],
        filters: { services: [], subdomains: [] },
      })
    ),
    http.get('/v1/telemetry/logs', () =>
      HttpResponse.json({
        window: '1h',
        query: '*',
        generated_at: '2026-12-14T00:00:00Z',
        rows: [],
        stats: [],
        filters: { services: [], plugins: [], sources: [] },
      })
    ),
    http.get('/v1/auth/status', () =>
      HttpResponse.json({
        config: { enabled: false },
        jwks_kid: 'kid-test',
        has_ssh_ca: false,
        revocation_epoch: 0,
        mesh_domain: 'fleet.example.com',
        callback_url: 'https://fleet.example.com/_fleet/auth/callback',
        active_devices: 2,
        revoked_devices: 0,
        plugins: [],
      })
    ),
  ];
}

export const testServer = setupServer(...createDefaultHandlers());

export function setupFleetTestServer() {
  beforeAll(() => {
    testServer.listen({ onUnhandledRequest: 'error' });
  });

  afterEach(() => {
    testServer.resetHandlers();
  });

  afterAll(() => {
    testServer.close();
  });
}

export function createJsonSignal() {
  let resolveFn: ((payload: JsonObject) => void) | undefined;

  const promise = new Promise<JsonObject>((resolve) => {
    resolveFn = resolve;
  });

  return {
    promise,
    record: async (request: Request) => {
      const text = await request.text();
      const obj = text ? (parseJsonObject(text) ?? {}) : {};

      if (resolveFn) {
        resolveFn(obj);
      }

      return obj;
    },
  };
}

export function mockPostJson(path: string, responseBody: JsonObject = { ok: true }, status = 200) {
  const signal = createJsonSignal();

  testServer.use(
    http.post(path, async ({ request }) => {
      await signal.record(request);

      return HttpResponse.json(responseBody, { status });
    })
  );

  return signal.promise;
}

export function mockMethodJson(
  method: 'post' | 'put' | 'patch' | 'delete',
  path: string,
  responseBody: JsonObject = { ok: true },
  status = 200
) {
  const signal = createJsonSignal();

  testServer.use(
    http[method](path, async ({ request }) => {
      await signal.record(request);

      return HttpResponse.json(responseBody, { status });
    })
  );

  return signal.promise;
}
