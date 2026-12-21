<script lang="ts">
  import {
    buildPolyline,
    chartBarHeight,
    chartSlotGeometry,
    chartY,
    formatMs,
    formatPct,
    formatUsd,
    maxSeriesValue,
    type OpsTimelinePoint,
    TIMELINE_CHART_GEOMETRY,
  } from '../../lib/telemetry';
  import TimelineChartCard from './TimelineChartCard.svelte';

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

  const modeSubtitles: Record<OpsMetricMode, string> = {
    spend: 'Daily inference spend against configured soft cap',
    fleet: 'Connected nodes and active worker agents over time',
    pipelines: 'Pending memory curation, embedding queue, and curator failures',
    errors: 'Inference error rate (%) and plugin store latency',
  };

  let mode = $state<OpsMetricMode>('spend');

  const plotBottom = TIMELINE_CHART_GEOMETRY.padT + TIMELINE_CHART_GEOMETRY.plotH;

  const maxSpend = $derived(
    maxSeriesValue(timeline, (p) => Math.max(p.daily_spend_usd, p.daily_soft_cap_usd), 1, 1.1)
  );

  const maxFleet = $derived(
    maxSeriesValue(
      timeline,
      (p) => Math.max(p.nodes_total, p.nodes_online, p.agents_live, p.agents_waiting),
      1
    )
  );

  const maxPipeline = $derived(
    maxSeriesValue(
      timeline,
      (p) => Math.max(p.curator_pending, p.curator_failed, p.embedder_pending),
      1
    )
  );

  const maxErrRate = $derived(maxSeriesValue(timeline, (p) => p.inference_err_rate, 5));
  const maxStoreLat = $derived(maxSeriesValue(timeline, (p) => p.store_avg_latency_ms, 50));

  const chartPoints = $derived.by(() => {
    if (timeline.length === 0) {
      return [];
    }

    const { barW, cxAt } = chartSlotGeometry(timeline.length, 24, 0.68);

    return timeline.map((p, i) => {
      const cx = cxAt(i);
      const spendH = chartBarHeight(p.daily_spend_usd, maxSpend);
      const curatorH = chartBarHeight(p.curator_pending, maxPipeline);
      const embedderH = chartBarHeight(p.embedder_pending, maxPipeline);
      const failedH = chartBarHeight(p.curator_failed, maxPipeline);

      return {
        idx: i,
        cx,
        x: cx - barW / 2,
        barW,
        spendY: plotBottom - spendH,
        spendH,
        capY: chartY(p.daily_soft_cap_usd, maxSpend),
        nodesY: chartY(p.nodes_online, maxFleet),
        agentsY: chartY(p.agents_live, maxFleet),
        curatorY: plotBottom - curatorH,
        curatorH,
        embedderY: plotBottom - embedderH,
        embedderH,
        failedY: plotBottom - failedH,
        failedH,
        errY: chartY(p.inference_err_rate, maxErrRate),
        storeLatY: chartY(p.store_avg_latency_ms, maxStoreLat),
      };
    });
  });

  const capLine = $derived(buildPolyline(chartPoints, (c) => c.capY));
  const nodesLine = $derived(buildPolyline(chartPoints, (c) => c.nodesY));
  const agentsLine = $derived(buildPolyline(chartPoints, (c) => c.agentsY));
  const errLine = $derived(buildPolyline(chartPoints, (c) => c.errY));
  const storeLatLine = $derived(buildPolyline(chartPoints, (c) => c.storeLatY));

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
</script>

<TimelineChartCard
  title="Operational Trends"
  subtitle={modeSubtitles[mode]}
  items={timeline}
  modes={modeItems}
  activeMode={mode}
  onSelectMode={(next) => {
    mode = next;
  }}
  modeAriaLabel="Operational chart metric"
  chartAriaLabel="Operational health timeline chart"
  emptyDescription="No operational samples collected in this window yet."
  {yMaxLabel}
  inspectLabelPrefix="Inspect operational sample"
  clearOnLeave={true}
>
  {#snippet readout(activePoint)}
    <span>Spend {formatUsd(activePoint.daily_spend_usd)} / {formatUsd(activePoint.daily_soft_cap_usd)}</span>
    <span>Nodes {activePoint.nodes_online}/{activePoint.nodes_total}</span>
    <span>Agents {activePoint.agents_live} live · {activePoint.agents_waiting} wait</span>
    <span>Curator {activePoint.curator_pending}p / {activePoint.curator_failed}f</span>
    <span>Embed {activePoint.embedder_pending}p</span>
    <span>Err {formatPct(activePoint.inference_err_rate)}</span>
    <span>Store {formatMs(activePoint.store_avg_latency_ms)}</span>
  {/snippet}

  {#snippet series()}
    {#if mode === 'spend'}
      {#each chartPoints as c (c.idx)}
        <rect x={c.x} y={c.spendY} width={c.barW} height={Math.max(c.spendH, 0)} rx="2" fill="var(--accent)" opacity="0.88" />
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
        <rect x={c.x} y={c.curatorY} width={Math.max(2, c.barW * 0.48)} height={Math.max(c.curatorH, 0)} rx="1.5" fill="var(--info-text)" opacity="0.85" />
        <rect x={c.x + c.barW * 0.52} y={c.embedderY} width={Math.max(2, c.barW * 0.48)} height={Math.max(c.embedderH, 0)} rx="1.5" fill="var(--warn-text)" opacity="0.82" />
        {#if c.failedH > 0}
          <rect x={c.x} y={c.failedY} width={c.barW} height={Math.max(c.failedH, 2)} rx="1.5" fill="var(--danger-text)" opacity="0.85" />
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
  {/snippet}
</TimelineChartCard>
