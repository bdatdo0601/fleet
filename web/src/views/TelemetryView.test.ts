// oxlint-disable landmines/colocated-tests -- test targets src/views/TelemetryView.svelte
import { fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { beforeEach, describe, expect, it } from 'vitest';
import { appStore } from '../lib/stores/app.svelte';
import { buildOverviewPayload, setupFleetTestServer, testServer } from '../test-server.test-utils';
import TelemetryView from './TelemetryView.svelte';

setupFleetTestServer();

beforeEach(async () => {
  testServer.use(http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))));
  await appStore.refresh();
});

function buildSampleInference() {
  return {
    window: '24h',
    since: '2026-12-13T00:00:00Z',
    generated_at: '2026-12-14T00:00:00Z',
    truncated: false,
    total_scanned: 18,
    totals: {
      calls: 18,
      ok_calls: 17,
      error_calls: 1,
      timeout_calls: 0,
      canceled_calls: 0,
      fallback_calls: 2,
      local_calls: 3,
      error_rate_pct: 5.5,
      cost_usd: 1.42,
      cost_share_pct: 100,
      avg_cost_usd: 0.0789,
      prompt_tokens: 42_000,
      cached_tokens: 18_000,
      completion_tokens: 6500,
      reasoning_tokens: 1200,
      cache_hit_pct: 42.9,
      avg_duration_ms: 820,
      p50_ms: 610,
      p95_ms: 1940,
      p99_ms: 2300,
      max_ms: 2400,
      ttft_p50_ms: 240,
      ttft_p95_ms: 680,
      tokens_per_sec: 44.2,
    },
    lanes: [
      {
        lane: 'foreground',
        calls: 10,
        ok_calls: 10,
        error_calls: 0,
        timeout_calls: 0,
        canceled_calls: 0,
        fallback_calls: 0,
        local_calls: 0,
        error_rate_pct: 0,
        cost_usd: 1.12,
        cost_share_pct: 78.9,
        avg_cost_usd: 0.112,
        prompt_tokens: 28_000,
        cached_tokens: 14_000,
        completion_tokens: 4500,
        reasoning_tokens: 900,
        cache_hit_pct: 50,
        avg_duration_ms: 910,
        p50_ms: 680,
        p95_ms: 1940,
        p99_ms: 2100,
        max_ms: 2200,
        ttft_p50_ms: 240,
        ttft_p95_ms: 680,
        tokens_per_sec: 48,
      },
      {
        lane: 'background',
        calls: 8,
        ok_calls: 7,
        error_calls: 1,
        timeout_calls: 0,
        canceled_calls: 0,
        fallback_calls: 2,
        local_calls: 3,
        error_rate_pct: 12.5,
        cost_usd: 0.3,
        cost_share_pct: 21.1,
        avg_cost_usd: 0.0375,
        prompt_tokens: 14_000,
        cached_tokens: 4000,
        completion_tokens: 2000,
        reasoning_tokens: 300,
        cache_hit_pct: 28.6,
        avg_duration_ms: 700,
        p50_ms: 510,
        p95_ms: 1400,
        p99_ms: 2400,
        max_ms: 2400,
        ttft_p50_ms: 0,
        ttft_p95_ms: 0,
        tokens_per_sec: 32,
      },
    ],
    modules: [],
    streams: [
      {
        module: 'assistant',
        stream: 'chat_reply',
        lane: 'foreground',
        call_kind: 'chat',
        top_model: 'anthropic/claude-sonnet-4',
        calls: 10,
        ok_calls: 10,
        error_calls: 0,
        timeout_calls: 0,
        canceled_calls: 0,
        fallback_calls: 0,
        local_calls: 0,
        error_rate_pct: 0,
        cost_usd: 1.12,
        cost_share_pct: 78.9,
        avg_cost_usd: 0.112,
        prompt_tokens: 28_000,
        cached_tokens: 14_000,
        completion_tokens: 4500,
        reasoning_tokens: 900,
        cache_hit_pct: 50,
        avg_duration_ms: 910,
        p50_ms: 680,
        p95_ms: 1940,
        p99_ms: 2100,
        max_ms: 2200,
        ttft_p50_ms: 240,
        ttft_p95_ms: 680,
        tokens_per_sec: 48,
      },
    ],
    models: [
      {
        model: 'anthropic/claude-sonnet-4',
        provider: 'openrouter',
        upstream_providers: ['Anthropic'],
        is_local: false,
        calls: 15,
        ok_calls: 14,
        error_calls: 1,
        timeout_calls: 0,
        canceled_calls: 0,
        fallback_calls: 2,
        local_calls: 0,
        error_rate_pct: 6.7,
        cost_usd: 1.42,
        cost_share_pct: 100,
        avg_cost_usd: 0.0947,
        prompt_tokens: 40_000,
        cached_tokens: 18_000,
        completion_tokens: 6000,
        reasoning_tokens: 1200,
        cache_hit_pct: 45,
        avg_duration_ms: 880,
        p50_ms: 660,
        p95_ms: 1940,
        p99_ms: 2400,
        max_ms: 2400,
        ttft_p50_ms: 240,
        ttft_p95_ms: 680,
        tokens_per_sec: 46,
      },
    ],
    timeline: [
      {
        timestamp: '2026-12-13T23:00:00Z',
        calls: 18,
        foreground_calls: 10,
        background_calls: 8,
        probe_calls: 0,
        errors: 1,
        cost_usd: 1.42,
        foreground_cost_usd: 1.12,
        background_cost_usd: 0.3,
        prompt_tokens: 42_000,
        cached_tokens: 18_000,
        completion_tokens: 6500,
        reasoning_tokens: 1200,
        p50_ms: 610,
        p95_ms: 1940,
      },
    ],
    insights: [
      {
        severity: 'warn',
        category: 'cost',
        title: 'Assistant spend concentrated on chat_reply',
        detail: 'chat_reply accounts for 78.9% of 24h inference cost.',
        module: 'assistant',
        stream: 'chat_reply',
      },
    ],
    health: {
      status: 'healthy',
      summary: 'All systems nominal',
      assistant_reachable: true,
      daily_spend_usd: 1.42,
      daily_soft_cap_usd: 10,
      active_runs: 1,
      subsystems: [
        {
          name: 'Curator',
          status: 'ok',
          detail: '0 pending, 0 failed',
          metric: 'anthropic/claude-haiku-4.5',
        },
      ],
    },
    filters: {
      modules: ['assistant', 'memory'],
      streams: ['chat_reply', 'curate'],
      models: ['anthropic/claude-sonnet-4'],
    },
    recent_calls: [
      {
        id: 101,
        source: 'inference_call',
        created_at: '2026-12-13T23:59:00Z',
        lane: 'foreground',
        module: 'assistant',
        stream: 'chat_reply',
        call_kind: 'chat',
        provider: 'openrouter',
        model: 'anthropic/claude-sonnet-4',
        is_local: false,
        status: 'ok',
        duration_ms: 640,
        ttft_ms: 210,
        prompt_tokens: 2400,
        cached_tokens: 1200,
        completion_tokens: 420,
        cost_usd: 0.084,
      },
    ],
    slowest_calls: [],
    failed_calls: [
      {
        id: 99,
        source: 'inference_call',
        created_at: '2026-12-13T22:10:00Z',
        lane: 'background',
        module: 'memory',
        stream: 'curate',
        call_kind: 'chat',
        provider: 'openrouter',
        model: 'anthropic/claude-sonnet-4',
        is_local: false,
        is_fallback: true,
        status: 'error',
        duration_ms: 2400,
        prompt_tokens: 1500,
        cached_tokens: 0,
        completion_tokens: 0,
        cost_usd: 0,
        error_text: 'upstream 429 rate limited',
      },
    ],
    fallback_calls: [
      {
        id: 99,
        source: 'inference_call',
        created_at: '2026-12-13T22:10:00Z',
        lane: 'background',
        module: 'memory',
        stream: 'curate',
        call_kind: 'chat',
        provider: 'openrouter',
        model: 'anthropic/claude-sonnet-4',
        is_local: false,
        is_fallback: true,
        status: 'error',
        duration_ms: 2400,
        prompt_tokens: 1500,
        cached_tokens: 0,
        completion_tokens: 0,
        cost_usd: 0,
        error_text: 'upstream 429 rate limited',
      },
    ],
  };
}

function buildSampleMachine() {
  return {
    window: '24h',
    since: '2026-12-13T00:00:00Z',
    generated_at: '2026-12-14T00:00:00Z',
    selected_device: 'all',
    summary: {
      machine_count: 1,
      reporting_count: 1,
      online_count: 1,
      total_fleet_binaries: 2,
      total_fleet_processes: 1,
      total_browser_processes: 1,
      total_orphan_processes: 0,
      total_fleet_cpu_pct: 4.5,
      avg_fleet_cpu_host_pct: 0.45,
      total_fleet_rss_bytes: 256_000_000,
      total_browser_rss_bytes: 120_000_000,
    },
    machines: [
      {
        device: 'workstation',
        kind: 'laptop',
        online: true,
        has_sample: true,
        latest: {
          device: 'workstation',
          sampled_at: '2026-12-14T00:00:00Z',
          collector: 'darwin-sysctl',
          os: 'darwin',
          arch: 'arm64',
          model: 'MacBookPro18,2',
          cpu_cores: 10,
          host_cpu_pct: 23.4,
          load_1: 2.1,
          load_5: 1.8,
          load_15: 1.6,
          mem_total_bytes: 34_359_738_368,
          mem_used_bytes: 17_179_869_184,
          mem_used_pct: 50,
          swap_used_bytes: 0,
          disk_total_bytes: 500_000_000_000,
          disk_used_bytes: 200_000_000_000,
          disk_used_pct: 40,
          uptime_seconds: 86_400,
          total_processes: 120,
          fleet_cpu_pct: 4.5,
          fleet_cpu_host_pct: 0.45,
          fleet_rss_bytes: 256_000_000,
          fleet_mem_pct: 0.7,
          fleet_binary_count: 2,
          fleet_process_count: 1,
          browser_cpu_pct: 1.5,
          browser_rss_bytes: 120_000_000,
          browser_process_count: 1,
          orphan_count: 0,
          go_runtime: {
            daemon: 'serve',
            pid: 4242,
            goroutines: 48,
            heap_alloc_bytes: 64_000_000,
            heap_inuse_bytes: 80_000_000,
            sys_bytes: 128_000_000,
            num_gc: 12,
            uptime_seconds: 3600,
          },
          fleet_processes: [
            {
              pid: 4242,
              ppid: 1,
              user: 'datdo',
              role: 'serve',
              category: 'core',
              binary: 'fleet',
              summary: 'fleet serve',
              cpu_pct: 4.5,
              rss_bytes: 256_000_000,
              elapsed: '1h',
              expected: true,
            },
          ],
          top_host_processes: [],
        },
        window: {
          samples: 12,
          avg_host_cpu_pct: 22,
          peak_host_cpu_pct: 38,
          avg_fleet_cpu_pct: 4,
          peak_fleet_cpu_pct: 9,
          avg_fleet_cpu_host_pct: 0.4,
          peak_fleet_cpu_host_pct: 0.9,
          avg_mem_used_pct: 49,
          peak_mem_used_pct: 52,
          avg_fleet_rss_bytes: 250_000_000,
          peak_fleet_rss_bytes: 260_000_000,
          avg_browser_rss_bytes: 110_000_000,
          peak_browser_rss_bytes: 125_000_000,
          peak_fleet_processes: 2,
        },
        role_breakdown: [],
      },
    ],
    timeline: [
      {
        timestamp: '2026-12-13T23:00:00Z',
        samples: 4,
        host_cpu_pct: 23.4,
        fleet_cpu_pct: 4.5,
        fleet_cpu_host_pct: 0.45,
        browser_cpu_host_pct: 0.15,
        mem_used_pct: 50,
        fleet_mem_pct: 0.7,
        mem_used_bytes: 17_179_869_184,
        swap_used_bytes: 0,
        fleet_rss_bytes: 256_000_000,
        browser_rss_bytes: 120_000_000,
        disk_used_pct: 40,
        fleet_process_count: 1,
        load_1: 2.1,
        load_5: 1.8,
        load_15: 1.6,
        net_rx_bytes_per_sec: 1200,
        net_tx_bytes_per_sec: 800,
        mesh_rx_bytes_per_sec: 600,
        mesh_tx_bytes_per_sec: 400,
        go_goroutines: 48,
        go_heap_alloc_bytes: 64_000_000,
        go_heap_inuse_bytes: 80_000_000,
        go_sys_bytes: 128_000_000,
      },
    ],
    role_series: [],
    orphan_logs: [],
    insights: [],
  };
}

describe('TelemetryView', () => {
  it('gates non-admin users', async () => {
    testServer.use(http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(false))));
    await appStore.refresh();

    render(TelemetryView);

    expect(screen.getByText('Admin privileges required to inspect observability.')).toBeTruthy();
  });

  it('shows install prompt when observability plugin is not installed and installs without firing dashboard queries', async () => {
    let installed = false;
    let inferenceCalls = 0;

    testServer.use(
      http.get('/v1/telemetry/observability/status', () =>
        HttpResponse.json({
          installed,
          running: installed,
          vm_ok: installed,
          vl_ok: installed,
          vmui_url: installed ? '/v1/telemetry/vmui/vmui/' : undefined,
          vlui_url: installed ? '/v1/telemetry/vmui/select/vmui/' : undefined,
          spool_path: '/var/lib/fleet/telemetry/hose-2026-12-13.jsonl',
          spool_bytes: 0,
          spool_files: 0,
        })
      ),
      http.get('/v1/telemetry/inference', () => {
        inferenceCalls += 1;

        return HttpResponse.json(buildSampleInference());
      }),
      http.post('/v1/plugins/install', async ({ request }) => {
        const body = await request.json();

        expect(body).toEqual({ target: 'observability' });
        installed = true;

        return HttpResponse.json({ ok: true });
      })
    );

    render(TelemetryView);

    await screen.findByText('Observability Plugin Required');
    expect(inferenceCalls).toBe(0);

    const installBtn = await screen.findByRole('button', { name: /Install Observability Plugin/i });
    await fireEvent.click(installBtn);

    await screen.findByText('VictoriaMetrics · ok');
    await screen.findByText('Total Spend (24h)');
    expect(inferenceCalls).toBeGreaterThan(0);
  });

  it('renders spool warning and all seven native observability tabs cleanly', async () => {
    let sampleCalled = false;
    let clearCalled = false;
    let lastLogsQuery = '';

    testServer.use(
      http.get('/v1/telemetry/observability/status', () =>
        HttpResponse.json({
          installed: true,
          running: true,
          url: 'https://observability.fleet.example.com',
          domain: 'fleet.example.com',
          vm_ok: true,
          vl_ok: true,
          hose_ok: true,
          vmui_url: '/v1/telemetry/vmui/vmui/',
          vlui_url: '/v1/telemetry/vmui/select/vmui/',
          vmui_external_url: 'https://observability.fleet.example.com/vmui/',
          vlui_external_url: 'https://observability.fleet.example.com/select/vmui/',
          tailed_logs: ['serve', 'openrouter'],
          scraped_plugins: ['notes'],
          spool_path: '/var/lib/fleet/telemetry/hose-2026-12-13.jsonl',
          spool_bytes: 4096,
          spool_files: 2,
        })
      ),
      http.post('/v1/telemetry/observability/spool/clear', () => {
        clearCalled = true;

        return HttpResponse.json({
          installed: true,
          running: true,
          vm_ok: true,
          vl_ok: true,
          hose_ok: true,
          spool_bytes: 0,
          spool_files: 0,
        });
      }),
      http.get('/v1/telemetry/inference', () => HttpResponse.json(buildSampleInference())),
      http.post('/v1/telemetry/machines/sample', () => {
        sampleCalled = true;

        return HttpResponse.json({ ok: true, sampled: ['workstation'], errors: {} });
      }),
      http.get('/v1/telemetry/machines', () => HttpResponse.json(buildSampleMachine())),
      http.get('/v1/telemetry/ops', () =>
        HttpResponse.json({
          window: '24h',
          since: '2026-12-13T00:00:00Z',
          generated_at: '2026-12-14T00:00:00Z',
          health: {
            status: 'healthy',
            summary: 'All subsystems nominal',
            assistant_reachable: true,
            daily_spend_usd: 1.42,
            daily_soft_cap_usd: 10,
            active_runs: 1,
            subsystems: [
              {
                name: 'Memory Curator',
                status: 'ok',
                detail: '0 pending, 0 failed',
                metric: 'anthropic/claude-haiku-4.5',
              },
            ],
          },
          timeline: [],
          failed_calls: [],
        })
      ),
      http.get('/v1/assistant/doctor', () =>
        HttpResponse.json({
          checks: [{ name: 'openrouter', status: 'ok', detail: 'Reachable' }],
        })
      ),
      http.get('/v1/telemetry/traffic', () =>
        HttpResponse.json({
          window: '24h',
          since: '2026-12-13T00:00:00Z',
          generated_at: '2026-12-14T00:00:00Z',
          totals: {
            requests: 420,
            error_rate_pct: 0.5,
            avg_latency_ms: 42,
            http_ingress_bytes: 204_800,
            http_egress_bytes: 1_048_576,
            mesh_rx_bytes_per_sec: 5120,
            mesh_tx_bytes_per_sec: 4096,
          },
          by_endpoint: [
            {
              service: 'edge',
              subdomain: 'chat.fleet.example.com',
              requests: 420,
              errors_4xx_5xx: 2,
              error_rate_pct: 0.5,
              avg_latency_ms: 42,
              ingress_bytes: 204_800,
              egress_bytes: 1_048_576,
            },
          ],
          timeline: [],
          filters: { services: ['edge'], subdomains: ['chat.fleet.example.com'] },
        })
      ),
      http.get('/v1/telemetry/logs', ({ request }) => {
        lastLogsQuery = new URL(request.url).searchParams.get('q') || '';

        return HttpResponse.json({
          window: '1h',
          query: lastLogsQuery || '*',
          generated_at: '2026-12-14T00:00:00Z',
          rows: [
            {
              _time: '2026-12-13T23:59:10Z',
              level: 'error',
              service: 'assistant',
              source: 'ops_health',
              _msg: 'provider request timed out',
            },
          ],
          stats: [{ service: 'assistant', level: 'error', rows: 1 }],
          filters: { services: ['assistant'], plugins: [], sources: ['ops_health'] },
        });
      })
    );

    render(TelemetryView);

    await screen.findByText('Hose · live');
    await screen.findByText(/Telemetry fallback spool/i);
    await fireEvent.click(screen.getByRole('button', { name: 'Clear Spool' }));
    await waitFor(() => expect(clearCalled).toBe(true));

    await screen.findAllByText('$1.42');
    await screen.findByText('Assistant spend concentrated on chat_reply');
    await screen.findAllByText('chat_reply');

    const inspectBtn = await screen.findByRole('button', { name: 'Inspect' });
    await fireEvent.click(inspectBtn);
    await screen.findByText('Inference Call Log');
    await fireEvent.click(screen.getByRole('button', { name: 'Details' }));
    await screen.findByText(/tokens in=2400 cached=1200 out=420/);

    await fireEvent.click(screen.getByRole('tab', { name: 'Machines' }));
    await screen.findByText(/MacBookPro18,2/);
    await screen.findByText(/fleet serve/);
    await fireEvent.click(screen.getByRole('button', { name: /Sample Machines Now/i }));
    await waitFor(() => expect(sampleCalled).toBe(true));

    await fireEvent.click(screen.getByRole('tab', { name: 'Ops & Health' }));
    await screen.findByText('All subsystems nominal');
    await fireEvent.click(screen.getByRole('button', { name: /Run Doctor Checks/i }));
    await screen.findByText('openrouter');

    await fireEvent.click(screen.getByRole('tab', { name: 'Traffic' }));
    await screen.findAllByText('chat.fleet.example.com');

    await fireEvent.click(screen.getByRole('tab', { name: 'Logs' }));
    await screen.findByText('Log Explorer');
    const logRowBtn = await screen.findByText('provider request timed out');
    await fireEvent.click(logRowBtn);
    const viewJsonBtn = await screen.findByRole('button', { name: 'View JSON' });
    await fireEvent.click(viewJsonBtn);
    await screen.findByRole('button', { name: 'Copy JSON' });

    const searchInput = screen.getByLabelText('LogsQL or text search');
    await fireEvent.input(searchInput, { target: { value: 'timed out' } });
    await fireEvent.click(screen.getByRole('button', { name: 'Search' }));
    await waitFor(() => expect(lastLogsQuery).toBe('timed out'));

    await fireEvent.click(screen.getByRole('tab', { name: 'Explorer' }));
    const vmuiFrame = await screen.findByTitle('VictoriaMetrics VMUI Explorer');
    expect(vmuiFrame.getAttribute('src')).toBe('https://observability.fleet.example.com/vmui/');
    expect(vmuiFrame.getAttribute('sandbox')).toBe(
      'allow-scripts allow-same-origin allow-forms allow-downloads'
    );
    expect(vmuiFrame.getAttribute('referrerpolicy')).toBe('no-referrer');

    await fireEvent.click(screen.getByRole('button', { name: 'Logs (VMUI)' }));
    const vluiFrame = await screen.findByTitle('VictoriaLogs VMUI Explorer');
    expect(vluiFrame.getAttribute('src')).toBe(
      'https://observability.fleet.example.com/select/vmui/'
    );
  });

  it('falls back to same-origin VMUI proxy when external URL is absent', async () => {
    testServer.use(
      http.get('/v1/telemetry/observability/status', () =>
        HttpResponse.json({
          installed: true,
          running: true,
          vm_ok: true,
          vl_ok: true,
          hose_ok: true,
          vmui_url: '/v1/telemetry/vmui/vmui/',
          vlui_url: '/v1/telemetry/vmui/select/vmui/',
        })
      ),
      http.get('/v1/telemetry/inference', () => HttpResponse.json(buildSampleInference()))
    );

    render(TelemetryView);

    await fireEvent.click(await screen.findByRole('tab', { name: 'Explorer' }));
    const vmuiFrame = await screen.findByTitle('VictoriaMetrics VMUI Explorer');
    expect(vmuiFrame.getAttribute('src')).toBe('/v1/telemetry/vmui/vmui/');
    expect(vmuiFrame.getAttribute('sandbox')).toBe(
      'allow-scripts allow-same-origin allow-forms allow-downloads'
    );
  });
});
