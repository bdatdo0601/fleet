// oxlint-disable landmines/colocated-tests -- test targets src/views/TelemetryView.svelte
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { HttpResponse, http } from 'msw';
import { afterEach, describe, expect, it } from 'vitest';
import { appStore } from '../lib/stores/app.svelte';
import type { InferenceTelemetryDashboard } from '../lib/telemetry';
import { buildOverviewPayload, setupFleetTestServer, testServer } from '../test-server.test-utils';
import TelemetryView from './TelemetryView.svelte';

setupFleetTestServer();

function makeDashboard(overrides: Partial<InferenceTelemetryDashboard> = {}) {
  const now = new Date().toISOString();

  return {
    window: '24h',
    since: new Date(Date.now() - 86_400_000).toISOString(),
    generated_at: now,
    truncated: false,
    total_scanned: 14,
    totals: {
      calls: 14,
      ok_calls: 12,
      error_calls: 1,
      timeout_calls: 1,
      canceled_calls: 0,
      fallback_calls: 1,
      local_calls: 3,
      error_rate_pct: 14.3,
      cost_usd: 0.145,
      cost_share_pct: 100,
      avg_cost_usd: 0.0104,
      prompt_tokens: 42_000,
      cached_tokens: 18_000,
      completion_tokens: 2800,
      reasoning_tokens: 120,
      cache_hit_pct: 42.9,
      avg_duration_ms: 1240,
      p50_ms: 980,
      p95_ms: 3400,
      p99_ms: 4800,
      max_ms: 5000,
      ttft_p50_ms: 210,
      ttft_p95_ms: 490,
      tokens_per_sec: 72.4,
    },
    lanes: [
      {
        lane: 'foreground',
        calls: 6,
        ok_calls: 6,
        error_calls: 0,
        timeout_calls: 0,
        canceled_calls: 0,
        fallback_calls: 0,
        local_calls: 0,
        error_rate_pct: 0,
        cost_usd: 0.055,
        cost_share_pct: 37.9,
        avg_cost_usd: 0.0092,
        prompt_tokens: 15_000,
        cached_tokens: 11_000,
        completion_tokens: 1200,
        reasoning_tokens: 100,
        cache_hit_pct: 73.3,
        avg_duration_ms: 1600,
        p50_ms: 1400,
        p95_ms: 3200,
        p99_ms: 3200,
        max_ms: 3200,
        ttft_p50_ms: 210,
        ttft_p95_ms: 490,
        tokens_per_sec: 72.4,
      },
      {
        lane: 'background',
        calls: 8,
        ok_calls: 6,
        error_calls: 1,
        timeout_calls: 1,
        canceled_calls: 0,
        fallback_calls: 1,
        local_calls: 3,
        error_rate_pct: 25,
        cost_usd: 0.09,
        cost_share_pct: 62.1,
        avg_cost_usd: 0.0112,
        prompt_tokens: 27_000,
        cached_tokens: 7000,
        completion_tokens: 1600,
        reasoning_tokens: 20,
        cache_hit_pct: 25.9,
        avg_duration_ms: 950,
        p50_ms: 820,
        p95_ms: 5000,
        p99_ms: 5000,
        max_ms: 5000,
        ttft_p50_ms: 0,
        ttft_p95_ms: 0,
        tokens_per_sec: 0,
      },
      {
        lane: 'probe',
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
    ],
    modules: [
      {
        module: 'memory_pipeline',
        stream_count: 1,
        top_model: 'anthropic/claude-haiku-4.5',
        calls: 8,
        ok_calls: 6,
        error_calls: 1,
        timeout_calls: 1,
        canceled_calls: 0,
        fallback_calls: 1,
        local_calls: 0,
        error_rate_pct: 25,
        cost_usd: 0.09,
        cost_share_pct: 62.1,
        avg_cost_usd: 0.0112,
        prompt_tokens: 27_000,
        cached_tokens: 7000,
        completion_tokens: 1600,
        reasoning_tokens: 20,
        cache_hit_pct: 25.9,
        avg_duration_ms: 950,
        p50_ms: 820,
        p95_ms: 5000,
        p99_ms: 5000,
        max_ms: 5000,
        ttft_p50_ms: 0,
        ttft_p95_ms: 0,
        tokens_per_sec: 0,
      },
      {
        module: 'chat',
        stream_count: 1,
        top_model: 'anthropic/claude-sonnet-4.5',
        calls: 6,
        ok_calls: 6,
        error_calls: 0,
        timeout_calls: 0,
        canceled_calls: 0,
        fallback_calls: 0,
        local_calls: 0,
        error_rate_pct: 0,
        cost_usd: 0.055,
        cost_share_pct: 37.9,
        avg_cost_usd: 0.0092,
        prompt_tokens: 15_000,
        cached_tokens: 11_000,
        completion_tokens: 1200,
        reasoning_tokens: 100,
        cache_hit_pct: 73.3,
        avg_duration_ms: 1600,
        p50_ms: 1400,
        p95_ms: 3200,
        p99_ms: 3200,
        max_ms: 3200,
        ttft_p50_ms: 210,
        ttft_p95_ms: 490,
        tokens_per_sec: 72.4,
      },
    ],
    streams: [
      {
        module: 'memory_pipeline',
        stream: 'memory_pipeline.observer',
        lane: 'background',
        call_kind: 'complete_text',
        top_model: 'anthropic/claude-haiku-4.5',
        calls: 8,
        ok_calls: 6,
        error_calls: 1,
        timeout_calls: 1,
        canceled_calls: 0,
        fallback_calls: 1,
        local_calls: 0,
        error_rate_pct: 25,
        cost_usd: 0.09,
        cost_share_pct: 62.1,
        avg_cost_usd: 0.0112,
        prompt_tokens: 27_000,
        cached_tokens: 7000,
        completion_tokens: 1600,
        reasoning_tokens: 20,
        cache_hit_pct: 25.9,
        avg_duration_ms: 950,
        p50_ms: 820,
        p95_ms: 5000,
        p99_ms: 5000,
        max_ms: 5000,
        ttft_p50_ms: 0,
        ttft_p95_ms: 0,
        tokens_per_sec: 0,
      },
      {
        module: 'chat',
        stream: 'chat.web',
        lane: 'foreground',
        call_kind: 'stream_chat',
        top_model: 'anthropic/claude-sonnet-4.5',
        calls: 6,
        ok_calls: 6,
        error_calls: 0,
        timeout_calls: 0,
        canceled_calls: 0,
        fallback_calls: 0,
        local_calls: 0,
        error_rate_pct: 0,
        cost_usd: 0.055,
        cost_share_pct: 37.9,
        avg_cost_usd: 0.0092,
        prompt_tokens: 15_000,
        cached_tokens: 11_000,
        completion_tokens: 1200,
        reasoning_tokens: 100,
        cache_hit_pct: 73.3,
        avg_duration_ms: 1600,
        p50_ms: 1400,
        p95_ms: 3200,
        p99_ms: 3200,
        max_ms: 3200,
        ttft_p50_ms: 210,
        ttft_p95_ms: 490,
        tokens_per_sec: 72.4,
      },
    ],
    models: [
      {
        model: 'anthropic/claude-haiku-4.5',
        provider: 'openrouter',
        upstream_providers: ['Anthropic'],
        is_local: false,
        calls: 8,
        ok_calls: 6,
        error_calls: 1,
        timeout_calls: 1,
        canceled_calls: 0,
        fallback_calls: 1,
        local_calls: 0,
        error_rate_pct: 25,
        cost_usd: 0.09,
        cost_share_pct: 62.1,
        avg_cost_usd: 0.0112,
        prompt_tokens: 27_000,
        cached_tokens: 7000,
        completion_tokens: 1600,
        reasoning_tokens: 20,
        cache_hit_pct: 25.9,
        avg_duration_ms: 950,
        p50_ms: 820,
        p95_ms: 5000,
        p99_ms: 5000,
        max_ms: 5000,
        ttft_p50_ms: 0,
        ttft_p95_ms: 0,
        tokens_per_sec: 0,
      },
    ],
    timeline: [
      {
        timestamp: now,
        calls: 14,
        foreground_calls: 6,
        background_calls: 8,
        probe_calls: 0,
        errors: 2,
        cost_usd: 0.145,
        foreground_cost_usd: 0.055,
        background_cost_usd: 0.09,
        p50_ms: 980,
        p95_ms: 3400,
      },
    ],
    insights: [
      {
        severity: 'warn',
        category: 'cost',
        title: 'Background inference drives majority of spend',
        detail: 'Background streams represent 62.1% ($0.0900) of window spend.',
        module: 'memory_pipeline',
        stream: 'memory_pipeline.observer',
      },
    ],
    health: {
      status: 'degraded',
      summary: 'Degraded: Inference Reliability',
      assistant_reachable: true,
      daily_spend_usd: 0.145,
      daily_soft_cap_usd: 1.0,
      active_runs: 1,
      subsystems: [
        {
          name: 'Assistant Daemon',
          status: 'ok',
          detail: '1 active run(s)',
          metric: '1 active',
        },
        {
          name: 'Inference Reliability',
          status: 'warn',
          detail: '2/14 failed or timed out',
          metric: '14.3% err',
        },
      ],
    },
    filters: {
      modules: ['chat', 'memory_pipeline'],
      streams: ['chat.web', 'memory_pipeline.observer'],
      models: ['anthropic/claude-haiku-4.5', 'anthropic/claude-sonnet-4.5'],
    },
    recent_calls: [
      {
        id: 101,
        source: 'assistant',
        created_at: now,
        lane: 'foreground',
        module: 'chat',
        stream: 'chat.web',
        call_kind: 'stream_chat',
        provider: 'openrouter',
        upstream_provider: 'Anthropic',
        model: 'anthropic/claude-sonnet-4.5',
        channel_id: 'general',
        round_num: 1,
        is_local: false,
        status: 'ok',
        duration_ms: 1400,
        ttft_ms: 210,
        prompt_tokens: 2500,
        cached_tokens: 1800,
        completion_tokens: 220,
        cost_usd: 0.009,
      },
    ],
    slowest_calls: [
      {
        id: 102,
        source: 'assistant',
        created_at: now,
        lane: 'background',
        module: 'memory_pipeline',
        stream: 'memory_pipeline.observer',
        call_kind: 'complete_text',
        provider: 'openrouter',
        model: 'anthropic/claude-haiku-4.5',
        is_local: false,
        is_fallback: true,
        status: 'timeout',
        error_text: 'context deadline exceeded',
        duration_ms: 5000,
        prompt_tokens: 4000,
        cached_tokens: 0,
        completion_tokens: 0,
        cost_usd: 0.015,
      },
    ],
    failed_calls: [
      {
        id: 102,
        source: 'assistant',
        created_at: now,
        lane: 'background',
        module: 'memory_pipeline',
        stream: 'memory_pipeline.observer',
        call_kind: 'complete_text',
        provider: 'openrouter',
        model: 'anthropic/claude-haiku-4.5',
        is_local: false,
        is_fallback: true,
        status: 'timeout',
        error_text: 'context deadline exceeded',
        duration_ms: 5000,
        prompt_tokens: 4000,
        cached_tokens: 0,
        completion_tokens: 0,
        cost_usd: 0.015,
      },
    ],
    ...overrides,
  } satisfies InferenceTelemetryDashboard;
}

afterEach(() => {
  cleanup();
  appStore.navigate('#telemetry');
});

describe('TelemetryView', () => {
  it('enforces admin guard when caller is not an admin', async () => {
    testServer.use(http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(false))));
    await appStore.refresh();

    render(TelemetryView);

    expect(
      screen.getByText(/Admin privileges required to inspect inference telemetry/i)
    ).toBeTruthy();
  });

  it('renders KPIs, optimization insights, filters, stream/module breakdown, health doctor, and call log', async () => {
    testServer.use(http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))));
    await appStore.refresh();

    const requestedUrls: string[] = [];

    testServer.use(
      http.get('/v1/telemetry/inference', ({ request }) => {
        requestedUrls.push(request.url);

        return HttpResponse.json(makeDashboard());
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

    render(TelemetryView, { props: { subRoute: '' } });

    await screen.findByText('$0.145');
    expect(screen.getByText(/Background inference drives majority of spend/i)).toBeTruthy();
    expect(screen.getByText('memory_pipeline.observer')).toBeTruthy();
    expect(screen.getByText('chat.web')).toBeTruthy();

    await fireEvent.click(screen.getByRole('button', { name: 'By Module' }));
    expect(screen.getAllByText('1 stream(s)')).toHaveLength(2);

    await fireEvent.click(screen.getByRole('button', { name: 'By Stream' }));
    await fireEvent.click(screen.getByRole('button', { name: 'Focus' }));

    await waitFor(() => {
      expect(requestedUrls.some((u) => u.includes('module=memory_pipeline'))).toBe(true);
    });

    await fireEvent.click(screen.getByRole('button', { name: '7d' }));
    await fireEvent.click(screen.getByRole('button', { name: 'Foreground' }));

    await waitFor(() => {
      expect(
        requestedUrls.some((u) => u.includes('window=7d') && u.includes('lane=foreground'))
      ).toBe(true);
    });

    await fireEvent.click(screen.getByRole('button', { name: 'Clear Filters' }));

    const inspectButtons = screen.getAllByRole('button', { name: 'Inspect' });
    await fireEvent.click(inspectButtons[0]);

    await screen.findByText(/Inference Call Log/i);
    await fireEvent.click(screen.getByRole('button', { name: /Slowest/i }));
    expect(screen.getByText(/context deadline exceeded/i)).toBeTruthy();

    await fireEvent.click(screen.getByRole('tab', { name: 'Health & Ops' }));
    await screen.findByText('Assistant Daemon');

    await fireEvent.click(screen.getByRole('button', { name: /Run Doctor Checks/i }));
    await screen.findByText(/Connected \(fast=anthropic\/claude-haiku-4\.5\)/i);

    await fireEvent.click(screen.getByRole('tab', { name: 'Machines' }));
    await screen.findByText('Fleet CPU Intensity');
  });

  it('shows error banner when telemetry API fails', async () => {
    testServer.use(http.get('/v1/overview', () => HttpResponse.json(buildOverviewPayload(true))));
    await appStore.refresh();

    testServer.use(
      http.get('/v1/telemetry/inference', () =>
        HttpResponse.json({ error: 'telemetry unavailable' }, { status: 500 })
      )
    );

    render(TelemetryView);
    await screen.findByText(/Failed to load inference telemetry/i);

    cleanup();

    let failTelemetry = false;
    testServer.use(
      http.get('/v1/telemetry/inference', () => {
        if (failTelemetry) {
          return HttpResponse.json({ error: 'post-load telemetry outage' }, { status: 500 });
        }

        return HttpResponse.json(makeDashboard());
      })
    );

    render(TelemetryView, { props: { subRoute: '' } });
    await screen.findByText('$0.145');

    failTelemetry = true;
    await appStore.refresh({ background: true });
    await screen.findByText(/Failed to refresh inference telemetry: post-load telemetry outage/i);
    expect(screen.getByText('$0.145')).toBeTruthy();
  });
});
