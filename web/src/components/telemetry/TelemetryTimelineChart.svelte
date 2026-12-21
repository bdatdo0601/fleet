<script lang="ts">
  import {
    buildPolyline,
    chartBarHeight,
    chartSlotGeometry,
    chartY,
    formatMs,
    formatTokens,
    formatUsd,
    maxSeriesValue,
    TIMELINE_CHART_GEOMETRY,
    type TimelineBucket,
  } from '../../lib/telemetry';
  import TimelineChartCard from './TimelineChartCard.svelte';

  interface Props {
    timeline: TimelineBucket[];
  }

  let { timeline }: Props = $props();

  type ChartMetric = 'cost' | 'calls' | 'latency' | 'tokens';

  const metricItems: readonly { id: ChartMetric; label: string }[] = [
    { id: 'cost', label: 'Cost (Fg / Bg)' },
    { id: 'calls', label: 'Calls & Errors' },
    { id: 'latency', label: 'Latency (p50 / p95)' },
    { id: 'tokens', label: 'Tokens' },
  ];

  const metricSubtitles: Record<ChartMetric, string> = {
    cost: 'Stacked foreground vs background/probe spend per bucket',
    calls: 'Total requests vs errors & timeouts per bucket',
    tokens: 'Prompt vs completion tokens per bucket',
    latency: 'p50 and p95 latency across buckets',
  };

  let metric = $state<ChartMetric>('cost');

  const plotBottom = TIMELINE_CHART_GEOMETRY.padT + TIMELINE_CHART_GEOMETRY.plotH;

  const maxCost = $derived(maxSeriesValue(timeline, (b) => b.cost_usd, 0.001));
  const maxCalls = $derived(maxSeriesValue(timeline, (b) => b.calls, 1));
  const maxLatency = $derived(maxSeriesValue(timeline, (b) => b.p95_ms, 100));

  const maxTokens = $derived(
    maxSeriesValue(timeline, (b) => b.prompt_tokens + b.completion_tokens, 1000)
  );

  const chartBars = $derived.by(() => {
    if (timeline.length === 0) {
      return [];
    }

    const { barW, cxAt } = chartSlotGeometry(timeline.length, 26, 0.72);

    return timeline.map((b, i) => {
      const cx = cxAt(i);
      const fgH = chartBarHeight(b.foreground_cost_usd, maxCost);
      const bgH = chartBarHeight(Math.max(b.cost_usd - b.foreground_cost_usd, 0), maxCost);
      const callH = chartBarHeight(b.calls, maxCalls);
      const errH = chartBarHeight(b.errors, maxCalls);
      const inH = chartBarHeight(b.prompt_tokens, maxTokens);
      const outH = chartBarHeight(b.completion_tokens, maxTokens);

      return {
        idx: i,
        calls: b.calls,
        cx,
        x: cx - barW / 2,
        barW,
        fgY: plotBottom - fgH,
        fgH,
        bgY: plotBottom - fgH - bgH,
        bgH,
        callY: plotBottom - callH,
        callH,
        errY: plotBottom - errH,
        errH,
        inY: plotBottom - inH,
        inH,
        outY: plotBottom - inH - outH,
        outH,
        p50Y: chartY(b.p50_ms, maxLatency),
        p95Y: chartY(b.p95_ms, maxLatency),
      };
    });
  });

  const p50Points = $derived(buildPolyline(chartBars, (p) => p.p50Y));
  const p95Points = $derived(buildPolyline(chartBars, (p) => p.p95Y));

  const yMaxLabel = $derived.by(() => {
    if (metric === 'cost') {
      return formatUsd(maxCost);
    }

    if (metric === 'calls') {
      return `${maxCalls} calls`;
    }

    if (metric === 'tokens') {
      return `${formatTokens(maxTokens)} tok`;
    }

    return formatMs(maxLatency);
  });
</script>

<TimelineChartCard
  title="Inference Timeline"
  subtitle={metricSubtitles[metric]}
  items={timeline}
  modes={metricItems}
  activeMode={metric}
  onSelectMode={(next) => {
    metric = next;
  }}
  modeAriaLabel="Timeline metric"
  chartAriaLabel="Inference timeline chart"
  emptyDescription="No timeline buckets available for this window."
  {yMaxLabel}
  inspectLabelPrefix="Inspect bucket"
>
  {#snippet readout(activeBucket)}
    <span>Total {formatUsd(activeBucket.cost_usd)}</span>
    <span>Fg {formatUsd(activeBucket.foreground_cost_usd)}</span>
    <span>Bg {formatUsd(activeBucket.background_cost_usd)}</span>
    <span>{activeBucket.calls} calls</span>
    {#if activeBucket.errors > 0}
      <span class="font-semibold text-danger-text">{activeBucket.errors} err</span>
    {/if}
    <span>{formatTokens(activeBucket.prompt_tokens)} in / {formatTokens(activeBucket.completion_tokens)} out</span>
    <span>p50 {formatMs(activeBucket.p50_ms)} · p95 {formatMs(activeBucket.p95_ms)}</span>
  {/snippet}

  {#snippet series()}
    {#if metric === 'cost'}
      {#each chartBars as bar (bar.idx)}
        <rect x={bar.x} y={bar.bgY} width={bar.barW} height={Math.max(bar.bgH, 0)} rx="2" fill="var(--warn-text)" opacity="0.72" />
        <rect x={bar.x} y={bar.fgY} width={bar.barW} height={Math.max(bar.fgH, 0)} rx="2" fill="var(--accent)" opacity="0.92" />
      {/each}
    {:else if metric === 'calls'}
      {#each chartBars as bar (bar.idx)}
        <rect x={bar.x} y={bar.callY} width={bar.barW} height={Math.max(bar.callH, 0)} rx="2" fill="var(--info-text)" opacity="0.65" />
        {#if bar.errH > 0}
          <rect x={bar.x} y={bar.errY} width={bar.barW} height={Math.max(bar.errH, 2)} rx="2" fill="var(--danger-text)" />
        {/if}
      {/each}
    {:else if metric === 'tokens'}
      {#each chartBars as bar (bar.idx)}
        <rect x={bar.x} y={bar.outY} width={bar.barW} height={Math.max(bar.outH, 0)} rx="2" fill="var(--ok-text)" opacity="0.82" />
        <rect x={bar.x} y={bar.inY} width={bar.barW} height={Math.max(bar.inH, 0)} rx="2" fill="var(--info-text)" opacity="0.72" />
      {/each}
    {:else}
      <polyline fill="none" stroke="var(--warn-text)" stroke-width="2" points={p95Points} />
      <polyline fill="none" stroke="var(--accent)" stroke-width="2" points={p50Points} />
      {#each chartBars as bar (bar.idx)}
        {#if bar.calls > 0}
          <circle cx={bar.cx} cy={bar.p95Y} r="3" fill="var(--warn-text)" />
          <circle cx={bar.cx} cy={bar.p50Y} r="3" fill="var(--accent)" />
        {/if}
      {/each}
    {/if}
  {/snippet}

  {#snippet legend()}
    {#if metric === 'cost'}
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-[2px] bg-accent"></span>Foreground</span>
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-[2px] bg-warn-text opacity-75"></span>Background &amp; Probes</span>
    {:else if metric === 'calls'}
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-[2px] bg-info-text opacity-70"></span>Total Calls</span>
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-[2px] bg-danger-text"></span>Errors &amp; Timeouts</span>
    {:else if metric === 'tokens'}
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-[2px] bg-info-text opacity-75"></span>Prompt Tokens</span>
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-[2px] bg-ok-text opacity-85"></span>Completion Tokens</span>
    {:else}
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-full bg-accent"></span>p50 Latency</span>
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-full bg-warn-text"></span>p95 Latency</span>
    {/if}
  {/snippet}
</TimelineChartCard>
