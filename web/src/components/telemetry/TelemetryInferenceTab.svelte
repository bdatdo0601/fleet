<script lang="ts">
  import {
    formatMs,
    formatPct,
    formatTokens,
    formatUsd,
    type InferenceTelemetryDashboard,
    type TelemetryInsight,
  } from '../../lib/telemetry';
  import type { BadgeVariant } from '../../lib/types';
  import Badge from '../Badge.svelte';
  import Section from '../Section.svelte';
  import Card from '../ui/Card.svelte';
  import TelemetryModelsTable from './TelemetryModelsTable.svelte';
  import TelemetryStreamsTable from './TelemetryStreamsTable.svelte';
  import TelemetryTimelineChart from './TelemetryTimelineChart.svelte';

  interface Props {
    dashboard: InferenceTelemetryDashboard;
    onApplyInsight: (ins: TelemetryInsight) => void;
    onInspectStream: (moduleName: string, streamName?: string) => void;
    onFilterModel: (model: string) => void;
  }

  let { dashboard, onApplyInsight, onInspectStream, onFilterModel }: Props = $props();

  const t = $derived(dashboard.totals);
  const fgLane = $derived(dashboard.lanes.find((l) => l.lane === 'foreground'));
  const bgLane = $derived(dashboard.lanes.find((l) => l.lane === 'background'));
  const probeLane = $derived(dashboard.lanes.find((l) => l.lane === 'probe'));
  const reliability = $derived(t.calls > 0 ? Math.max(0, 100 - t.error_rate_pct) : 100);

  const fgCostShare = $derived.by(() => {
    const total = t.cost_usd || 0;
    const fg = fgLane?.cost_usd || 0;

    if (total <= 0) {
      return 0;
    }

    return Math.min(100, Math.max(0, (fg / total) * 100));
  });

  function insightVariant(severity: TelemetryInsight['severity']) {
    if (severity === 'danger') {
      return 'danger' satisfies BadgeVariant;
    }

    if (severity === 'warn') {
      return 'warn' satisfies BadgeVariant;
    }

    return 'info' satisfies BadgeVariant;
  }
</script>

<div class="mb-4 grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3">
  <Card className="border-l-[3px] border-l-accent">
    <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">Total Spend ({dashboard.window})</div>
    <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] tabular-nums text-text">
      {formatUsd(t.cost_usd)}
    </div>
    <svg viewBox="0 0 100 6" class="mt-2 h-1.5 w-full rounded-full bg-warn-bg" aria-hidden="true">
      <rect x="0" y="0" width={Math.round(fgCostShare)} height="6" rx="3" fill="var(--accent)" />
    </svg>
    <div class="mt-1.5 font-mono text-[11.5px] tabular-nums text-text-soft">
      fg {formatUsd(fgLane?.cost_usd)} · bg {formatUsd(bgLane?.cost_usd)}
    </div>
  </Card>

  <Card>
    <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">Inference Calls</div>
    <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] tabular-nums text-text">{t.calls.toLocaleString()}</div>
    <div class="mt-2 text-[11.5px] tabular-nums text-text-soft">
      {fgLane?.calls || 0} fg · {bgLane?.calls || 0} bg · {probeLane?.calls || 0} probe
      {#if t.local_calls > 0}
        · {t.local_calls} local
      {/if}
    </div>
  </Card>

  <Card>
    <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">Latency</div>
    <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] tabular-nums text-text">
      {formatMs(t.p95_ms)} <span class="text-[12px] font-normal text-text-soft">p95</span>
    </div>
    <div class="mt-2 text-[11.5px] tabular-nums text-text-soft">
      p50 {formatMs(t.p50_ms)} · TTFT p95 {formatMs(t.ttft_p95_ms)}
    </div>
  </Card>

  <Card>
    <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">Prompt Cache Hit</div>
    <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] tabular-nums text-text">
      {formatPct(t.cache_hit_pct)}
    </div>
    <div class="mt-2 text-[11.5px] tabular-nums text-text-soft">
      {formatTokens(t.cached_tokens)} / {formatTokens(t.prompt_tokens)} in · {formatTokens(t.completion_tokens)} out
    </div>
  </Card>

  <Card className={t.error_rate_pct >= 10 ? 'border-l-[3px] border-l-danger-text' : t.error_rate_pct >= 2 ? 'border-l-[3px] border-l-warn-text' : 'border-l-[3px] border-l-ok-text'}>
    <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">Reliability</div>
    <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] tabular-nums text-text">
      {formatPct(reliability)}
    </div>
    <div class="mt-2 text-[11.5px] tabular-nums text-text-soft">
      {t.error_calls} err · {t.timeout_calls} timeout · {t.fallback_calls} fallback
    </div>
  </Card>

  <Card>
    <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">Output Throughput</div>
    <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] tabular-nums text-text">
      {t.tokens_per_sec > 0 ? `${t.tokens_per_sec.toFixed(1)}` : '—'}
      {#if t.tokens_per_sec > 0}
        <span class="text-[12px] font-normal text-text-soft">tok/s</span>
      {/if}
    </div>
    <div class="mt-2 text-[11.5px] tabular-nums text-text-soft">
      {formatTokens(t.reasoning_tokens)} reasoning · avg {formatUsd(t.avg_cost_usd)}
    </div>
  </Card>
</div>

{#if dashboard.insights.length > 0}
  <Section title="Optimization Insights" subtitle="Automated cost, cache, latency, and reliability findings">
    <div class="grid grid-cols-[repeat(auto-fit,minmax(min(300px,100%),1fr))] gap-2.5">
      {#each dashboard.insights as ins (`${ins.category}:${ins.title}`)}
        <Card>
          <div class="mb-1 flex flex-wrap items-center justify-between gap-2">
            <div class="flex flex-wrap items-center gap-1.5">
              <Badge text={ins.category} variant={insightVariant(ins.severity)} />
              <span class="text-[13px] font-semibold text-text">{ins.title}</span>
            </div>
            {#if ins.module || ins.stream || ins.model}
              <button type="button" class="btn btn-sm" onclick={() => onApplyInsight(ins)}>
                Focus
              </button>
            {/if}
          </div>
          <p class="m-0 text-[12px] text-text-soft">{ins.detail}</p>
        </Card>
      {/each}
    </div>
  </Section>
{/if}

<TelemetryTimelineChart timeline={dashboard.timeline} />

<TelemetryStreamsTable
  streams={dashboard.streams}
  modules={dashboard.modules}
  onInspectStream={onInspectStream}
/>

<TelemetryModelsTable
  models={dashboard.models}
  onFilterModel={onFilterModel}
/>
