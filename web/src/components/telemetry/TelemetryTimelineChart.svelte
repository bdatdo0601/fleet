<script lang="ts">
  import {
    formatChartTime,
    formatMs,
    formatTokens,
    formatUsd,
    type TimelineBucket,
  } from '../../lib/telemetry';
  import Card from '../ui/Card.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import FilterChips from '../ui/FilterChips.svelte';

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

  let metric = $state<ChartMetric>('cost');
  let hoveredIdx = $state<number | null>(null);

  const svgW = 720;
  const svgH = 190;
  const padL = 8;
  const padR = 8;
  const padT = 14;
  const padB = 26;
  const plotW = svgW - padL - padR;
  const plotH = svgH - padT - padB;

  const maxCost = $derived.by(() => {
    let top = 0;

    for (const b of timeline) {
      if (b.cost_usd > top) {
        top = b.cost_usd;
      }
    }

    return top > 0 ? top : 0.001;
  });

  const maxCalls = $derived.by(() => {
    let top = 0;

    for (const b of timeline) {
      if (b.calls > top) {
        top = b.calls;
      }
    }

    return top > 0 ? top : 1;
  });

  const maxLatency = $derived.by(() => {
    let top = 0;

    for (const b of timeline) {
      if (b.p95_ms > top) {
        top = b.p95_ms;
      }
    }

    return top > 0 ? top : 100;
  });

  const maxTokens = $derived.by(() => {
    let top = 0;

    for (const b of timeline) {
      const total = b.prompt_tokens + b.completion_tokens;

      if (total > top) {
        top = total;
      }
    }

    return top > 0 ? top : 1000;
  });

  const chartBars = $derived.by(() => {
    const n = timeline.length;

    if (n === 0) {
      return [];
    }

    const slotW = plotW / n;
    const barW = Math.max(3, Math.min(26, slotW * 0.72));

    return timeline.map((b, i) => {
      const cx = padL + slotW * i + slotW / 2;
      const x = cx - barW / 2;
      const fgH = (b.foreground_cost_usd / maxCost) * plotH;
      const bgCost = Math.max(b.cost_usd - b.foreground_cost_usd, 0);
      const bgH = (bgCost / maxCost) * plotH;
      const callH = (b.calls / maxCalls) * plotH;
      const errH = (b.errors / maxCalls) * plotH;
      const p50Y = padT + plotH - (b.p50_ms / maxLatency) * plotH;
      const p95Y = padT + plotH - (b.p95_ms / maxLatency) * plotH;
      const inH = (b.prompt_tokens / maxTokens) * plotH;
      const outH = (b.completion_tokens / maxTokens) * plotH;

      return {
        idx: i,
        bucket: b,
        cx,
        x,
        barW,
        fgY: padT + plotH - fgH,
        fgH,
        bgY: padT + plotH - fgH - bgH,
        bgH,
        callY: padT + plotH - callH,
        callH,
        errY: padT + plotH - errH,
        errH,
        inY: padT + plotH - inH,
        inH,
        outY: padT + plotH - inH - outH,
        outH,
        p50Y,
        p95Y,
      };
    });
  });

  const p50Points = $derived(
    chartBars.map((p) => `${p.cx.toFixed(1)},${p.p50Y.toFixed(1)}`).join(' ')
  );

  const p95Points = $derived(
    chartBars.map((p) => `${p.cx.toFixed(1)},${p.p95Y.toFixed(1)}`).join(' ')
  );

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

  const activeBucket = $derived(
    hoveredIdx !== null && hoveredIdx >= 0 && hoveredIdx < timeline.length
      ? timeline[hoveredIdx]
      : timeline.length > 0
        ? timeline[timeline.length - 1]
        : null
  );
</script>

<Card as="section" className="mb-4">
  <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
    <div>
      <h2 class="m-0 text-[15px] font-semibold text-text">Inference Timeline</h2>
      <p class="m-0 mt-0.5 text-[12px] text-text-soft">
        {#if metric === 'cost'}
          Stacked foreground vs background/probe spend per bucket
        {:else if metric === 'calls'}
          Total requests vs errors &amp; timeouts per bucket
        {:else if metric === 'tokens'}
          Prompt vs completion tokens per bucket
        {:else}
          p50 and p95 latency across buckets
        {/if}
      </p>
    </div>

    <FilterChips
      items={metricItems}
      active={metric}
      ariaLabel="Timeline metric"
      onSelect={(next) => {
        metric = next;
      }}
    />
  </div>

  {#if timeline.length === 0}
    <EmptyState description="No timeline buckets available for this window." />
  {:else}
    {#if activeBucket}
      <div
        class="mb-2.5 flex flex-wrap items-center justify-between gap-2 rounded-[8px] border border-border-subtle bg-surface-alt px-3 py-1.5 text-[12px]"
      >
        <span class="font-mono font-semibold text-text">{formatChartTime(activeBucket.timestamp)}</span>
        <div class="flex flex-wrap items-center gap-3 font-mono text-text-muted">
          <span>Total {formatUsd(activeBucket.cost_usd)}</span>
          <span>Fg {formatUsd(activeBucket.foreground_cost_usd)}</span>
          <span>Bg {formatUsd(activeBucket.background_cost_usd)}</span>
          <span>{activeBucket.calls} calls</span>
          {#if activeBucket.errors > 0}
            <span class="font-semibold text-danger-text">{activeBucket.errors} err</span>
          {/if}
          <span>{formatTokens(activeBucket.prompt_tokens)} in / {formatTokens(activeBucket.completion_tokens)} out</span>
          <span>p50 {formatMs(activeBucket.p50_ms)} · p95 {formatMs(activeBucket.p95_ms)}</span>
        </div>
      </div>
    {/if}

    <div class="relative w-full overflow-x-auto">
      <svg
        viewBox={`0 0 ${svgW} ${svgH}`}
        class="h-[190px] w-full min-w-[440px] select-none"
        role="img"
        aria-label="Inference timeline chart"
      >
        <line x1={padL} y1={padT + plotH} x2={svgW - padR} y2={padT + plotH} stroke="var(--border)" stroke-width="1" />
        <line
          x1={padL}
          y1={padT + plotH / 2}
          x2={svgW - padR}
          y2={padT + plotH / 2}
          stroke="var(--border-subtle)"
          stroke-dasharray="3 3"
          stroke-width="1"
        />
        <text
          x={padL + 2}
          y={padT + 10}
          fill="var(--text-soft)"
          font-size="10"
          font-family="var(--font-mono)"
        >
          {yMaxLabel}
        </text>

        {#if metric === 'cost'}
          {#each chartBars as bar (bar.idx)}
            <rect
              x={bar.x}
              y={bar.bgY}
              width={bar.barW}
              height={Math.max(bar.bgH, 0)}
              rx="2"
              fill="var(--warn-text)"
              opacity="0.72"
            />
            <rect
              x={bar.x}
              y={bar.fgY}
              width={bar.barW}
              height={Math.max(bar.fgH, 0)}
              rx="2"
              fill="var(--accent)"
              opacity="0.92"
            />
          {/each}
        {:else if metric === 'calls'}
          {#each chartBars as bar (bar.idx)}
            <rect
              x={bar.x}
              y={bar.callY}
              width={bar.barW}
              height={Math.max(bar.callH, 0)}
              rx="2"
              fill="var(--info-text)"
              opacity="0.65"
            />
            {#if bar.errH > 0}
              <rect
                x={bar.x}
                y={bar.errY}
                width={bar.barW}
                height={Math.max(bar.errH, 2)}
                rx="2"
                fill="var(--danger-text)"
              />
            {/if}
          {/each}
        {:else if metric === 'tokens'}
          {#each chartBars as bar (bar.idx)}
            <rect
              x={bar.x}
              y={bar.outY}
              width={bar.barW}
              height={Math.max(bar.outH, 0)}
              rx="2"
              fill="var(--ok-text)"
              opacity="0.82"
            />
            <rect
              x={bar.x}
              y={bar.inY}
              width={bar.barW}
              height={Math.max(bar.inH, 0)}
              rx="2"
              fill="var(--info-text)"
              opacity="0.72"
            />
          {/each}
        {:else}
          <polyline fill="none" stroke="var(--warn-text)" stroke-width="2" points={p95Points} />
          <polyline fill="none" stroke="var(--accent)" stroke-width="2" points={p50Points} />
          {#each chartBars as bar (bar.idx)}
            {#if bar.bucket.calls > 0}
              <circle cx={bar.cx} cy={bar.p95Y} r="3" fill="var(--warn-text)" />
              <circle cx={bar.cx} cy={bar.p50Y} r="3" fill="var(--accent)" />
            {/if}
          {/each}
        {/if}

        {#each chartBars as bar (bar.idx)}
          {#if bar.idx === 0 || bar.idx === chartBars.length - 1 || bar.idx % Math.max(1, Math.floor(chartBars.length / 5)) === 0}
            <text
              x={bar.cx}
              y={svgH - 6}
              text-anchor="middle"
              fill="var(--text-soft)"
              font-size="10"
              font-family="var(--font-mono)"
            >
              {formatChartTime(bar.bucket.timestamp)}
            </text>
          {/if}
        {/each}
      </svg>

      <div class="pointer-events-auto absolute inset-x-2 top-[14px] bottom-[26px] flex min-w-[424px]">
        {#each chartBars as bar (bar.idx)}
          <button
            type="button"
            class="h-full flex-1 cursor-crosshair border-0 bg-transparent p-0 focus-visible:bg-accent-soft/30 focus-visible:outline-none"
            aria-label={`Inspect bucket ${formatChartTime(bar.bucket.timestamp)}`}
            onmouseenter={() => {
              hoveredIdx = bar.idx;
            }}
            onfocus={() => {
              hoveredIdx = bar.idx;
            }}
            onclick={() => {
              hoveredIdx = bar.idx;
            }}
          ></button>
        {/each}
      </div>
    </div>

    <div class="mt-2 flex flex-wrap items-center gap-4 text-[11.5px] text-text-soft">
      {#if metric === 'cost'}
        <span class="inline-flex items-center gap-1.5">
          <span class="inline-block size-2.5 rounded-[2px] bg-accent"></span>
          Foreground
        </span>
        <span class="inline-flex items-center gap-1.5">
          <span class="inline-block size-2.5 rounded-[2px] bg-warn-text opacity-75"></span>
          Background &amp; Probes
        </span>
      {:else if metric === 'calls'}
        <span class="inline-flex items-center gap-1.5">
          <span class="inline-block size-2.5 rounded-[2px] bg-info-text opacity-70"></span>
          Total Calls
        </span>
        <span class="inline-flex items-center gap-1.5">
          <span class="inline-block size-2.5 rounded-[2px] bg-danger-text"></span>
          Errors &amp; Timeouts
        </span>
      {:else if metric === 'tokens'}
        <span class="inline-flex items-center gap-1.5">
          <span class="inline-block size-2.5 rounded-[2px] bg-info-text opacity-75"></span>
          Prompt Tokens
        </span>
        <span class="inline-flex items-center gap-1.5">
          <span class="inline-block size-2.5 rounded-[2px] bg-ok-text opacity-85"></span>
          Completion Tokens
        </span>
      {:else}
        <span class="inline-flex items-center gap-1.5">
          <span class="inline-block size-2.5 rounded-full bg-accent"></span>
          p50 Latency
        </span>
        <span class="inline-flex items-center gap-1.5">
          <span class="inline-block size-2.5 rounded-full bg-warn-text"></span>
          p95 Latency
        </span>
      {/if}
    </div>
  {/if}
</Card>
