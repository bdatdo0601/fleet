// oxlint-disable landmines/colocated-tests -- test targets src/views/TelemetryView.svelte
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { appStore } from '../lib/stores/app.svelte';
import { buildOverviewPayload, setupFleetTestServer, testServer } from '../test-server.test-utils';
import TelemetryView from './TelemetryView.svelte';

setupFleetTestServer();

afterEach(() => {
  cleanup();
  window.location.hash = '';
});

describe('TelemetryView', () => {
  it('shows admin gate when user is not admin', async () => {
    testServer.use(http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(false))));
    await appStore.refresh();
    appStore.navigate('#telemetry');

    render(TelemetryView);

    expect(screen.getByText(/Admin privileges required to inspect observability/i)).toBeTruthy();
  });

  it('shows install prompt with spool path when observability plugin is not installed', async () => {
    let legacyEndpointCalled = false;
    let installedCalled = false;

    await appStore.refresh();
    appStore.navigate('#telemetry');

    testServer.use(
      http.get('/v1/telemetry/inference', () => {
        legacyEndpointCalled = true;

        return HttpResponse.json({});
      }),
      http.get('/v1/telemetry/machines', () => {
        legacyEndpointCalled = true;

        return HttpResponse.json({});
      }),
      http.get('/v1/telemetry/observability/status', () =>
        HttpResponse.json({
          installed: false,
          running: false,
          vm_ok: false,
          vl_ok: false,
          perses_running: false,
          idle_timeout: '10m',
          spool_path: '/var/lib/fleet/telemetry/hose-2026-12-12.ndjson',
          spool_bytes: 2048,
          spool_files: 1,
        })
      ),
      http.post('/v1/plugins/install', async ({ request }) => {
        const body = await request.json();

        expect(body).toEqual({ target: 'observability' });
        installedCalled = true;

        return HttpResponse.json({ ok: true });
      })
    );

    render(TelemetryView);

    await screen.findByText(/Observability Plugin Required/i);
    expect(screen.getByText(/\/var\/lib\/fleet\/telemetry\/hose-2026-12-12\.ndjson/i)).toBeTruthy();
    expect(screen.queryByRole('button', { name: /Sample Machines Now/i })).toBeNull();

    const installBtn = screen.getByRole('button', { name: /Install Observability Plugin/i });

    await fireEvent.click(installBtn);

    await waitFor(() => expect(installedCalled).toBe(true));
    expect(legacyEndpointCalled).toBe(false);
  });

  it('renders observability stack dashboards, triggers machine sampling, and runs doctor checks', async () => {
    let sampledCalled = false;

    await appStore.refresh();
    appStore.navigate('#telemetry');

    testServer.use(
      http.post('/v1/telemetry/machines/sample', () => {
        sampledCalled = true;

        return HttpResponse.json({
          ok: true,
          sampled: ['macmini', 'lighthouse'],
          errors: {},
        });
      }),
      http.get('/v1/assistant/doctor', () =>
        HttpResponse.json({
          checks: [
            {
              name: 'openrouter',
              status: 'ok',
              detail: 'Connected (fast=anthropic/claude-haiku-4.5)',
            },
          ],
        })
      )
    );

    render(TelemetryView);

    await screen.findByText(/Observability Stack/i);

    for (const title of [
      'Fleet Machines',
      'Inference & Cost',
      'Call Explorer',
      'Operational Health',
      'Ingress & Egress',
      'Logs Explorer',
    ]) {
      expect(screen.getByRole('link', { name: title })).toBeTruthy();
    }

    const sampleBtn = screen.getByRole('button', { name: /Sample Machines Now/i });

    await fireEvent.click(sampleBtn);
    await waitFor(() => expect(sampledCalled).toBe(true));

    const doctorBtn = screen.getByRole('button', { name: /Run Doctor Checks/i });

    await fireEvent.click(doctorBtn);
    await screen.findByText('openrouter');
    expect(screen.getByText(/Connected \(fast=anthropic\/claude-haiku-4\.5\)/i)).toBeTruthy();
  });

  it('shows error banner on initial failure and refresh failure', async () => {
    await appStore.refresh();
    appStore.navigate('#telemetry');

    testServer.use(
      http.get('/v1/telemetry/observability/status', () =>
        HttpResponse.json({ error: 'observability unavailable' }, { status: 500 })
      )
    );

    const { unmount } = render(TelemetryView);

    await screen.findByText(/Failed to load observability status: observability unavailable/i);
    unmount();

    let failRefresh = false;

    testServer.use(
      http.get('/v1/telemetry/observability/status', () => {
        if (failRefresh) {
          return HttpResponse.json({ error: 'post-load outage' }, { status: 500 });
        }

        return HttpResponse.json({
          installed: true,
          running: true,
          vm_ok: true,
          vl_ok: true,
          perses_running: false,
          idle_timeout: '10m',
          dashboards: [],
          spool_bytes: 0,
          spool_files: 0,
        });
      })
    );

    render(TelemetryView);

    await screen.findByText(/Observability Stack/i);
    failRefresh = true;
    await fireEvent.click(screen.getByRole('button', { name: 'Refresh' }));
    await screen.findByText(/Failed to refresh observability status: post-load outage/i);
  });
});
