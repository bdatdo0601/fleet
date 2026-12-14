<script lang="ts">
  import {
    formatChartTime,
    formatMs,
    formatPct,
    formatUsd,
    type OpsTimelinePoint,
  } from '../../lib/telemetry';
  import Card from '../ui/Card.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import FilterChips from '../ui/FilterChips.svelte';

  interface Props {
    timeline: OpsTimelinePoint[];
  }

  let { timeline }: Props = $props();

  type OpsMetricMode = 'spend' | 'fleet' | 'pipelines' | 'errors';

  const modeItems: readonly { id: OpsMetricMode; label: string }[] = [
    { id: 'spend', label: 'Spend vs Cap' },
    { id: 'fleet', label: 'Nodes & Agents' },
    { id: 'pipelines', label: 'Curator & Embedder' },
    { id: 'errors', label: 'Errors & Store' },
  ];

  let mode = $state<OpsMetricMode>('spend');
  let hoveredIdx = $state<number | null>(null);

  const svgW = 720;
  const svgH = 190;
  const padL = 8;
  const padR = 8;
  const padT = 14;
  const padB = 26;
  const plotW = svgW - padL - padR;
  const plotH = svgH - padT - padB;

  const maxSpend = $derived.by(() => {
    let top = 0;

    for (const p of timeline) {
      top = Math.max(top, p.daily_spend_usd, p.daily_soft_cap_usd);
    }

    return top > 0 ? top * 1.1 : 1;
  });

  const maxFleet = $derived.by(() => {
    let top = 0;

    for (const p of timeline) {
      top = Math.max(top, p.nodes_total, p.nodes_online, p.agents_live, p.agents_waiting);
    }

    return top > 0 ? top : 1;
  });

  const maxPipeline = $derived.by(() => {
    let top = 0;

    for (const p of timeline) {
      top = Math.max(top, p.curator_pending, p.curator_failed, p.embedder_pending);
    }

    return top > 0 ? top : 1;
  });

  const maxErrRate = $derived.by(() => {
    let top = 0;

    for (const p of timeline) {
      if (p.inference_err_rate > top) {
        top = p.inference_err_rate;
      }
    }

    return top > 0 ? top : 5;
  });

  const maxStoreLat = $derived.by(() => {
    let top = 0;

    for (const p of timeline) {
      if (p.store_avg_latency_ms > top) {
        top = p.store_avg_latency_ms;
      }
    }

    return top > 0 ? top : 50;
  });

  const chartPoints = $derived.by(() => {
    const n = timeline.length;

    if (n === 0) {
      return [];
    }

    const slotW = plotW / n;
    const barW = Math.max(3, Math.min(24, slotW * 0.68));

    return timeline.map((p, i) => {
      const cx = padL + slotW * i + slotW / 2;
      const x = cx - barW / 2;
      const spendH = (p.daily_spend_usd / maxSpend) * plotH;
      const capY = padT + plotH - (p.daily_soft_cap_usd / maxSpend) * plotH;
      const nodesY = padT + plotH - (p.nodes_online / maxFleet) * plotH;
      const agentsY = padT + plotH - (p.agents_live / maxFleet) * plotH;
      const curatorH = (p.curator_pending / maxPipeline) * plotH;
      const embedderH = (p.embedder_pending / maxPipeline) * plotH;
      const failedH = (p.curator_failed / maxPipeline) * plotH;
      const errY = padT + plotH - (p.inference_err_rate / maxErrRate) * plotH;
      const storeLatY = padT + plotH - (p.store_avg_latency_ms / maxStoreLat) * plotH;

      return {
        idx: i,
        point: p,
        cx,
        x,
        barW,
        spendY: padT + plotH - spendH,
        spendH,
        capY,
        nodesY,
        agentsY,
        curatorY: padT + plotH - curatorH,
        curatorH,
        embedderY: padT + plotH - embedderH,
        embedderH,
        failedY: padT + plotH - failedH,
        failedH,
        errY,
        storeLatY,
      };
    });
  });

  const capLine = $derived(
    chartPoints.map((c) => `${c.cx.toFixed(1)},${c.capY.toFixed(1)}`).join(' ')
  );

  const nodesLine = $derived(
    chartPoints.map((c) => `${c.cx.toFixed(1)},${c.nodesY.toFixed(1)}`).join(' ')
  );

  const agentsLine = $derived(
    chartPoints.map((c) => `${c.cx.toFixed(1)},${c.agentsY.toFixed(1)}`).join(' ')
  );

  const errLine = $derived(
    chartPoints.map((c) => `${c.cx.toFixed(1)},${c.errY.toFixed(1)}`).join(' ')
  );

  const storeLatLine = $derived(
    chartPoints.map((c) => `${c.cx.toFixed(1)},${c.storeLatY.toFixed(1)}`).join(' ')
  );

  const yMaxLabel = $derived.by(() => {
    if (mode === 'spend') {
      return formatUsd(maxSpend);
    }

    if (mode === 'fleet') {
      return `${maxFleet}`;
    }

    if (mode === 'pipelines') {
      return `${maxPipeline} jobs`;
    }

    return `${formatPct(maxErrRate)} / ${formatMs(maxStoreLat)}`;
  });

  const activePoint = $derived(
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
      <h2 class="m-0 text-[15px] font-semibold text-text">Operational Trends</h2>
      <p class="m-0 mt-0.5 text-[12px] text-text-soft">
        {#if mode === 'spend'}
          Daily inference spend against configured soft cap
        {:else if mode === 'fleet'}
          Connected nodes and active worker agents over time
        {:else if mode === 'pipelines'}
          Pending memory curation, embedding queue, and curator failures
        {:else}
          Inference error rate (%) and plugin store latency
        {/if}
      </p>
    </div>

    <FilterChips
      items={modeItems}
      active={mode}
      ariaLabel="Operational chart metric"
      onSelect={(next) => {
        mode = next;
      }}
    />
  </div>

  {#if timeline.length === 0}
    <EmptyState description="No operational samples collected in this window yet." />
  {:else}
    {#if activePoint}
      <div
        class="mb-2.5 flex flex-wrap items-center justify-between gap-2 rounded-[8px] border border-border-subtle bg-surface-alt px-3 py-1.5 text-[12px]"
      >
        <span class="font-mono font-semibold text-text">{formatChartTime(activePoint.timestamp)}</span>
        <div class="flex flex-wrap items-center gap-3 font-mono text-text-muted">
          <span>Spend {formatUsd(activePoint.daily_spend_usd)} / {formatUsd(activePoint.daily_soft_cap_usd)}</span>
          <span>Nodes {activePoint.nodes_online}/{activePoint.nodes_total}</span>
          <span>Agents {activePoint.agents_live} live · {activePoint.agents_waiting} wait</span>
          <span>Curator {activePoint.curator_pending}p / {activePoint.curator_failed}f</span>
          <span>Embed {activePoint.embedder_pending}p</span>
          <span>Err {formatPct(activePoint.inference_err_rate)}</span>
          <span>Store {formatMs(activePoint.store_avg_latency_ms)}</span>
        </div>
      </div>
    {/if}

    <div class="relative w-full overflow-x-auto">
      <svg
        viewBox={`0 0 ${svgW} ${svgH}`}
        class="h-[190px] w-full min-w-[440px] select-none"
        role="img"
        aria-label="Operational health timeline chart"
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

        {#if mode === 'spend'}
          {#each chartPoints as c (c.idx)}
            <rect
              x={c.x}
              y={c.spendY}
              width={c.barW}
              height={Math.max(c.spendH, 0)}
              rx="2"
              fill="var(--accent)"
              opacity="0.88"
            />
          {/each}
          <polyline fill="none" stroke="var(--warn-text)" stroke-dasharray="4 3" stroke-width="2" points={capLine} />
        {:else if mode === 'fleet'}
          <polyline fill="none" stroke="var(--ok-text)" stroke-width="2" points={nodesLine} />
          <polyline fill="none" stroke="var(--accent)" stroke-width="2" points={agentsLine} />
          {#each chartPoints as c (c.idx)}
            <circle cx={c.cx} cy={c.nodesY} r="3" fill="var(--ok-text)" />
            <circle cx={c.cx} cy={c.agentsY} r="3" fill="var(--accent)" />
          {/each}
        {:else if mode === 'pipelines'}
          {#each chartPoints as c (c.idx)}
            <rect
              x={c.x}
              y={c.curatorY}
              width={Math.max(2, c.barW * 0.48)}
              height={Math.max(c.curatorH, 0)}
              rx="1.5"
              fill="var(--info-text)"
              opacity="0.85"
            />
            <rect
              x={c.x + c.barW * 0.52}
              y={c.embedderY}
              width={Math.max(2, c.barW * 0.48)}
              height={Math.max(c.embedderH, 0)}
              rx="1.5"
              fill="var(--warn-text)"
              opacity="0.82"
            />
            {#if c.failedH > 0}
              <rect
                x={c.x}
                y={c.failedY}
                width={c.barW}
                height={Math.max(c.failedH, 2)}
                rx="1.5"
                fill="var(--danger-text)"
                opacity="0.85"
              />
            {/if}
          {/each}
        {:else}
          <polyline fill="none" stroke="var(--danger-text)" stroke-width="2" points={errLine} />
          <polyline fill="none" stroke="var(--info-text)" stroke-width="2" points={storeLatLine} />
          {#each chartPoints as c (c.idx)}
            <circle cx={c.cx} cy={c.errY} r="2.5" fill="var(--danger-text)" />
            <circle cx={c.cx} cy={c.storeLatY} r="2.5" fill="var(--info-text)" />
          {/each}
        {/if}

        {#each chartPoints as c (c.idx)}
          {#if c.idx === 0 || c.idx === chartPoints.length - 1 || c.idx % Math.max(1, Math.floor(chartPoints.length / 5)) === 0}
            <text
              x={c.cx}
              y={svgH - 6}
              text-anchor="middle"
              fill="var(--text-soft)"
              font-size="10"
              font-family="var(--font-mono)"
            >
              {formatChartTime(c.point.timestamp)}
            </text>
          {/if}
        {/each}
      </svg>

      <div class="pointer-events-auto absolute inset-x-2 top-[14px] bottom-[26px] flex min-w-[424px]">
        {#each chartPoints as c (c.idx)}
          <button
            type="button"
            class="h-full flex-1 cursor-crosshair border-0 bg-transparent p-0 focus-visible:bg-accent-soft/30 focus-visible:outline-none"
            aria-label={`Inspect operational sample ${formatChartTime(c.point.timestamp)}`}
            onmouseenter={() => {
              hoveredIdx = c.idx;
            }}
            onfocus={() => {
              hoveredIdx = c.idx;
            }}
            onmouseleave={() => {
              if (hoveredIdx === c.idx) {
                hoveredIdx = null;
              }
            }}
          ></button>
        {/each}
      </div>
    </div>
  {/if}
</Card>
