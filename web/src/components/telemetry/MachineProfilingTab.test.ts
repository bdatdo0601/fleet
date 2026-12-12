// oxlint-disable landmines/colocated-tests -- test targets MachineProfilingTab.svelte
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import type { MachineTelemetryDashboard } from '../../lib/machineTelemetry';
import { appStore } from '../../lib/stores/app.svelte';
import {
  buildOverviewPayload,
  mockPostJson,
  setupFleetTestServer,
  testServer,
} from '../../test-server.test-utils';
import MachineProfilingTab from './MachineProfilingTab.svelte';

setupFleetTestServer();

function makeMachineDashboard(overrides: Partial<MachineTelemetryDashboard> = {}) {
  const now = new Date().toISOString();

  return {
    window: '24h',
    since: new Date(Date.now() - 86_400_000).toISOString(),
    generated_at: now,
    selected_device: 'laptop',
    summary: {
      machine_count: 2,
      reporting_count: 2,
      online_count: 2,
      total_fleet_binaries: 7,
      total_fleet_processes: 8,
      total_browser_processes: 3,
      total_orphan_processes: 1,
      total_fleet_cpu_pct: 24.5,
      avg_fleet_cpu_host_pct: 1.8,
      total_fleet_rss_bytes: 180 * 1024 * 1024,
      total_browser_rss_bytes: 320 * 1024 * 1024,
      hottest_cpu_device: 'laptop',
      hottest_mem_device: 'lighthouse',
    },
    machines: [
      {
        device: 'lighthouse',
        kind: 'lighthouse',
        online: true,
        has_sample: true,
        latest: {
          device: 'lighthouse',
          sampled_at: now,
          collector: 'lighthouse',
          os: 'darwin',
          arch: 'arm64',
          model: 'Mac15,12',
          cpu_cores: 8,
          host_cpu_pct: 14.2,
          load_1: 1.8,
          load_5: 1.7,
          load_15: 1.5,
          mem_total_bytes: 16 * 1024 * 1024 * 1024,
          mem_used_bytes: 9 * 1024 * 1024 * 1024,
          mem_used_pct: 56.3,
          swap_used_bytes: 0,
          disk_total_bytes: 500 * 1024 * 1024 * 1024,
          disk_used_bytes: 210 * 1024 * 1024 * 1024,
          disk_used_pct: 42.0,
          uptime_seconds: 86_400 * 4,
          total_processes: 220,
          fleet_cpu_pct: 10.5,
          fleet_cpu_host_pct: 1.3,
          fleet_rss_bytes: 110 * 1024 * 1024,
          fleet_mem_pct: 0.7,
          fleet_binary_count: 4,
          fleet_process_count: 5,
          browser_cpu_pct: 0,
          browser_rss_bytes: 0,
          browser_process_count: 0,
          orphan_count: 0,
          go_runtime: {
            daemon: 'fleet serve',
            pid: 901,
            goroutines: 54,
            heap_alloc_bytes: 18 * 1024 * 1024,
            heap_inuse_bytes: 26 * 1024 * 1024,
            sys_bytes: 48 * 1024 * 1024,
            num_gc: 19,
            uptime_seconds: 7200,
          },
          fleet_processes: [
            {
              pid: 901,
              ppid: 1,
              user: 'root',
              role: 'fleet serve',
              category: 'core',
              binary: 'fleet',
              summary: 'fleet serve --port 7443',
              cpu_pct: 6.2,
              rss_bytes: 48 * 1024 * 1024,
              elapsed: '04-00:00:00',
              expected: true,
            },
          ],
          top_host_processes: [
            {
              pid: 201,
              user: 'root',
              name: 'WindowServer',
              cpu_pct: 5.4,
              rss_bytes: 190 * 1024 * 1024,
              elapsed: '04-00:00:00',
            },
          ],
        },
        window: {
          samples: 10,
          avg_host_cpu_pct: 13.0,
          peak_host_cpu_pct: 20.0,
          avg_fleet_cpu_pct: 9.2,
          peak_fleet_cpu_pct: 15.0,
          avg_fleet_cpu_host_pct: 1.1,
          peak_fleet_cpu_host_pct: 1.9,
          avg_mem_used_pct: 55.0,
          peak_mem_used_pct: 58.0,
          avg_fleet_rss_bytes: 105 * 1024 * 1024,
          peak_fleet_rss_bytes: 112 * 1024 * 1024,
          avg_browser_rss_bytes: 0,
          peak_browser_rss_bytes: 0,
          peak_fleet_processes: 5,
        },
        role_breakdown: [{ category: 'core', count: 1, cpu_pct: 6.2, rss_bytes: 48 * 1024 * 1024 }],
      },
      {
        device: 'laptop',
        kind: 'mac',
        online: true,
        has_sample: true,
        latest: {
          device: 'laptop',
          sampled_at: now,
          collector: 'node',
          os: 'darwin',
          arch: 'arm64',
          model: 'Mac16,6',
          cpu_cores: 14,
          host_cpu_pct: 19.6,
          load_1: 4.45,
          load_5: 5.1,
          load_15: 4.8,
          mem_total_bytes: 36 * 1024 * 1024 * 1024,
          mem_used_bytes: 21 * 1024 * 1024 * 1024,
          mem_used_pct: 58.3,
          swap_used_bytes: 980 * 1024 * 1024,
          disk_total_bytes: 1000 * 1024 * 1024 * 1024,
          disk_used_bytes: 400 * 1024 * 1024 * 1024,
          disk_used_pct: 40.0,
          uptime_seconds: 86_400 * 15,
          total_processes: 390,
          fleet_cpu_pct: 14.0,
          fleet_cpu_host_pct: 1.0,
          fleet_rss_bytes: 70 * 1024 * 1024,
          fleet_mem_pct: 0.2,
          fleet_binary_count: 3,
          fleet_process_count: 3,
          browser_cpu_pct: 1.2,
          browser_rss_bytes: 320 * 1024 * 1024,
          browser_process_count: 3,
          orphan_count: 1,
          go_runtime: {
            daemon: 'fleet node',
            pid: 60_304,
            goroutines: 38,
            heap_alloc_bytes: 12 * 1024 * 1024,
            heap_inuse_bytes: 19 * 1024 * 1024,
            sys_bytes: 34 * 1024 * 1024,
            num_gc: 12,
            uptime_seconds: 2040,
          },
          fleet_processes: [
            {
              pid: 60_304,
              ppid: 1,
              user: 'datdo',
              role: 'fleet node',
              category: 'core',
              binary: 'fleet',
              summary: 'fleet node --backend auto',
              cpu_pct: 8.5,
              rss_bytes: 35 * 1024 * 1024,
              elapsed: '34:00',
              expected: true,
            },
            {
              pid: 29_347,
              ppid: 1,
              user: 'datdo',
              role: 'fleet test/temp',
              category: 'orphan',
              binary: 'fleet',
              summary: 'fleet session agy __rex-run slack-c1-2',
              cpu_pct: 0.0,
              rss_bytes: 5 * 1024 * 1024,
              elapsed: '03-15:03:58',
              expected: false,
            },
          ],
          top_host_processes: [
            {
              pid: 1111,
              user: 'datdo',
              name: 'Antigravity',
              cpu_pct: 18.2,
              rss_bytes: 1200 * 1024 * 1024,
              elapsed: '02:15:00',
            },
          ],
        },
        window: {
          samples: 12,
          avg_host_cpu_pct: 18.4,
          peak_host_cpu_pct: 29.5,
          avg_fleet_cpu_pct: 12.0,
          peak_fleet_cpu_pct: 18.0,
          avg_fleet_cpu_host_pct: 0.9,
          peak_fleet_cpu_host_pct: 1.3,
          avg_mem_used_pct: 58.0,
          peak_mem_used_pct: 61.0,
          avg_fleet_rss_bytes: 68 * 1024 * 1024,
          peak_fleet_rss_bytes: 74 * 1024 * 1024,
          avg_browser_rss_bytes: 300 * 1024 * 1024,
          peak_browser_rss_bytes: 340 * 1024 * 1024,
          peak_fleet_processes: 4,
        },
        role_breakdown: [
          { category: 'core', count: 1, cpu_pct: 8.5, rss_bytes: 35 * 1024 * 1024 },
          { category: 'orphan', count: 1, cpu_pct: 0.0, rss_bytes: 5 * 1024 * 1024 },
        ],
      },
    ],
    timeline: [
      {
        timestamp: now,
        samples: 2,
        host_cpu_pct: 19.6,
        fleet_cpu_pct: 14.0,
        fleet_cpu_host_pct: 1.0,
        mem_used_pct: 58.3,
        fleet_rss_bytes: 70 * 1024 * 1024,
        browser_rss_bytes: 320 * 1024 * 1024,
        fleet_process_count: 3,
        load_1: 4.45,
      },
    ],
    insights: [
      {
        severity: 'warn',
        category: 'processes',
        device: 'laptop',
        title: '1 orphaned Fleet test/temp process(es)',
        detail: 'laptop has temp-binary fleet process(es): 29347 (fleet test/temp).',
      },
    ],
    ...overrides,
  } satisfies MachineTelemetryDashboard;
}

afterEach(() => {
  cleanup();
});

describe('MachineProfilingTab', () => {
  it('renders KPIs, orphan insights, process breakdown, Go runtime, host processes, and supports sampling and window/device switching', async () => {
    testServer.use(http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))));
    await appStore.refresh();

    const requestedUrls: string[] = [];
    let samplePostCount = 0;
    let persesStopCount = 0;

    testServer.use(
      http.get('/v1/telemetry/observability/status', () =>
        HttpResponse.json({
          installed: true,
          running: true,
          url: 'https://observability.fleet.example.com',
          vm_ok: true,
          vl_ok: true,
          perses_running: true,
          idle_timeout: '10m',
          dashboards: [
            {
              slug: 'machines',
              title: 'Fleet Machines',
              path: '/projects/fleet/dashboards/machines',
              url: 'https://observability.fleet.example.com/projects/fleet/dashboards/machines',
            },
          ],
          tailed_logs: ['serve', 'plugin:slacker'],
          scraped_plugins: ['slacker'],
          spool_bytes: 0,
          spool_files: 0,
        })
      ),
      http.post('/v1/telemetry/observability/perses/stop', () => {
        persesStopCount += 1;

        return HttpResponse.json({ ok: true, stopped: true });
      }),
      http.get('/v1/telemetry/machines', ({ request }) => {
        requestedUrls.push(request.url);
        const u = new URL(request.url);
        const dev = u.searchParams.get('device') || 'laptop';

        return HttpResponse.json(makeMachineDashboard({ selected_device: dev }));
      }),
      http.post('/v1/telemetry/machines/sample', () => {
        samplePostCount += 1;

        return HttpResponse.json({
          ok: true,
          sampled: ['lighthouse', 'laptop'],
          errors: {},
        });
      })
    );

    render(MachineProfilingTab);

    await screen.findByText('Fleet CPU Intensity');
    expect(screen.getByText('VictoriaMetrics · ok')).toBeTruthy();
    expect(screen.getByText('VictoriaLogs · ok')).toBeTruthy();
    expect(screen.getByRole('link', { name: 'Fleet Machines' })).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: 'Sleep Perses' }));
    await waitFor(() => {
      expect(persesStopCount).toBe(1);
    });
    expect(screen.getByText('24.5%')).toBeTruthy();
    expect(screen.getByText('1 orphan')).toBeTruthy();
    expect(screen.getByText(/1 orphaned Fleet test\/temp process/i)).toBeTruthy();
    expect(screen.getByText('fleet test/temp')).toBeTruthy();
    expect(screen.getByText('unexpected')).toBeTruthy();
    expect(screen.getByText('Antigravity')).toBeTruthy();
    expect(screen.getByText('38')).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: 'orphan (1)' }));
    expect(screen.queryByText('fleet node --backend auto')).toBeNull();
    expect(screen.getByText('fleet session agy __rex-run slack-c1-2')).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: 'Fleet Memory' }));
    expect(screen.getByText(/Stacked Fleet binaries RSS vs shared Chrome RSS/i)).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: '7d' }));
    await waitFor(() => {
      expect(requestedUrls.some((u) => u.includes('window=7d'))).toBe(true);
    });

    const lhButton = screen.getByRole('button', { name: /lighthouse/i });
    await fireEvent.click(lhButton);
    await waitFor(() => {
      expect(requestedUrls.some((u) => u.includes('device=lighthouse'))).toBe(true);
    });
    expect(screen.getByText('fleet serve --port 7443')).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: 'Sample Now' }));
    await waitFor(() => {
      expect(samplePostCount).toBe(1);
    });
  });

  it('shows only the install prompt and avoids polling /v1/telemetry/machines when observability plugin is not installed', async () => {
    testServer.use(http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))));
    await appStore.refresh();

    let machineCalls = 0;

    testServer.use(
      http.get('/v1/telemetry/observability/status', () =>
        HttpResponse.json({
          installed: false,
          running: false,
          vm_ok: false,
          vl_ok: false,
          perses_running: false,
          spool_path: '/tmp/fleet/telemetry/hose-2026-12-12.jsonl',
          spool_bytes: 2048,
          spool_files: 1,
        })
      ),
      http.get('/v1/telemetry/machines', () => {
        machineCalls += 1;

        return HttpResponse.json(makeMachineDashboard());
      })
    );

    const installPayloadPromise = mockPostJson('/v1/plugins/install', {
      ok: true,
      plugin: { manifest: { name: 'observability' } },
    });

    render(MachineProfilingTab);

    await screen.findByText('Observability Plugin Required');
    expect(screen.getByText(/hose-2026-12-12\.jsonl/)).toBeTruthy();
    expect(machineCalls).toBe(0);
    expect(screen.queryByRole('button', { name: 'Sample Now' })).toBeNull();

    await fireEvent.click(screen.getByRole('button', { name: 'Install Observability Plugin' }));
    const installBody = await installPayloadPromise;
    expect(installBody.target).toBe('observability');
  });
});
