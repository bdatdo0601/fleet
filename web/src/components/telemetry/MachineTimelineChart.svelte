<script lang="ts">
  import { formatBytes } from '../../lib/api';
  import type { MachineTimelineBucket } from '../../lib/machineTelemetry';
  import {
    buildPolyline,
    chartBarHeight,
    chartSlotGeometry,
    chartY,
    formatPct,
    formatRateBytes,
    maxSeriesValue,
    TIMELINE_CHART_GEOMETRY,
  } from '../../lib/telemetry';
  import TimelineChartCard from './TimelineChartCard.svelte';

  interface Props {
    timeline: MachineTimelineBucket[];
    deviceLabel: string;
  }

  let { timeline, deviceLabel }: Props = $props();

  type ChartMetric = 'cpu' | 'memory' | 'load' | 'network' | 'runtime';

  const metricItems: readonly { id: ChartMetric; label: string }[] = [
    { id: 'cpu', label: 'CPU Split' },
    { id: 'memory', label: 'Memory & Swap' },
    { id: 'load', label: 'Load & Disk' },
    { id: 'network', label: 'Network (Host / Mesh)' },
    { id: 'runtime', label: 'Go Runtime' },
  ];

  let metric = $state<ChartMetric>('cpu');

  const plotBottom = TIMELINE_CHART_GEOMETRY.padT + TIMELINE_CHART_GEOMETRY.plotH;

  const maxMemBytes = $derived(
    maxSeriesValue(
      timeline,
      (b) => Math.max(b.fleet_rss_bytes + b.browser_rss_bytes, b.mem_used_bytes, b.swap_used_bytes),
      100 * 1024 * 1024
    )
  );

  const maxLoad = $derived(
    maxSeriesValue(timeline, (b) => Math.max(b.load_1, b.load_5, b.load_15), 4)
  );

  const maxNetRate = $derived(
    maxSeriesValue(
      timeline,
      (b) =>
        Math.max(
          b.net_rx_bytes_per_sec,
          b.net_tx_bytes_per_sec,
          b.mesh_rx_bytes_per_sec,
          b.mesh_tx_bytes_per_sec
        ),
      1024
    )
  );

  const maxRuntimeBytes = $derived(
    maxSeriesValue(
      timeline,
      (b) => Math.max(b.go_heap_alloc_bytes, b.go_heap_inuse_bytes, b.go_sys_bytes),
      64 * 1024 * 1024
    )
  );

  const maxGoroutines = $derived(maxSeriesValue(timeline, (b) => b.go_goroutines, 50));

  const chartPoints = $derived.by(() => {
    if (timeline.length === 0) {
      return [];
    }

    const { barW, cxAt } = chartSlotGeometry(timeline.length, 24, 0.72);

    return timeline.map((b, i) => {
      const cx = cxAt(i);

      return {
        idx: i,
        cx,
        x: cx - barW / 2,
        barW,
        hostCpuY: chartY(b.host_cpu_pct, 100, true),
        fleetCpuY: chartY(b.fleet_cpu_host_pct, 100, true),
        browserCpuY: chartY(b.browser_cpu_host_pct, 100, true),
        fleetMemH: chartBarHeight(b.fleet_rss_bytes, maxMemBytes),
        browserMemH: chartBarHeight(b.browser_rss_bytes, maxMemBytes),
        swapY: chartY(b.swap_used_bytes, maxMemBytes, true),
        hostMemY: chartY(b.mem_used_bytes, maxMemBytes, true),
        load1Y: chartY(b.load_1, maxLoad, true),
        load5Y: chartY(b.load_5, maxLoad, true),
        diskY: chartY(b.disk_used_pct, 100, true),
        netRxY: chartY(b.net_rx_bytes_per_sec, maxNetRate, true),
        netTxY: chartY(b.net_tx_bytes_per_sec, maxNetRate, true),
        meshRxY: chartY(b.mesh_rx_bytes_per_sec, maxNetRate, true),
        meshTxY: chartY(b.mesh_tx_bytes_per_sec, maxNetRate, true),
        heapY: chartY(b.go_heap_alloc_bytes, maxRuntimeBytes, true),
        sysY: chartY(b.go_sys_bytes, maxRuntimeBytes, true),
        goroutinesY: chartY(b.go_goroutines, maxGoroutines, true),
      };
    });
  });
</script>

<TimelineChartCard
  title={`Resource Timeline · ${deviceLabel}`}
  subtitle="Host, Fleet, browser, network, and Go runtime trajectories over time"
  items={timeline}
  modes={metricItems}
  activeMode={metric}
  onSelectMode={(next) => {
    metric = next;
  }}
  modeAriaLabel="Machine timeline metric"
  chartAriaLabel="Machine resource timeline"
  emptyDescription="No time-series points recorded in this window yet."
>
  {#snippet readout(activeBucket)}
    <span>Host CPU {formatPct(activeBucket.host_cpu_pct)}</span>
    <span>Fleet CPU {formatPct(activeBucket.fleet_cpu_host_pct)}</span>
    <span>Fleet RSS {formatBytes(activeBucket.fleet_rss_bytes)}</span>
    <span>Browser {formatBytes(activeBucket.browser_rss_bytes)}</span>
    <span>RAM {formatPct(activeBucket.mem_used_pct)}</span>
    <span>Disk {formatPct(activeBucket.disk_used_pct)}</span>
    <span>Net {formatRateBytes(activeBucket.net_rx_bytes_per_sec)}↓ / {formatRateBytes(activeBucket.net_tx_bytes_per_sec)}↑</span>
    <span>Goroutines {activeBucket.go_goroutines}</span>
  {/snippet}

  {#snippet series()}
    {#if metric === 'cpu'}
      <polyline fill="none" stroke="var(--text-soft)" stroke-width="2" points={buildPolyline(chartPoints, (p) => p.hostCpuY)} />
      <polyline fill="none" stroke="var(--accent)" stroke-width="2.2" points={buildPolyline(chartPoints, (p) => p.fleetCpuY)} />
      <polyline fill="none" stroke="var(--warn-text)" stroke-width="1.8" points={buildPolyline(chartPoints, (p) => p.browserCpuY)} />
    {:else if metric === 'memory'}
      {#each chartPoints as pt (pt.idx)}
        <rect x={pt.x} y={plotBottom - pt.fleetMemH - pt.browserMemH} width={pt.barW} height={Math.max(pt.browserMemH, 0)} rx="2" fill="var(--warn-text)" opacity="0.72" />
        <rect x={pt.x} y={plotBottom - pt.fleetMemH} width={pt.barW} height={Math.max(pt.fleetMemH, 0)} rx="2" fill="var(--accent)" opacity="0.9" />
      {/each}
      <polyline fill="none" stroke="var(--text-soft)" stroke-width="1.8" points={buildPolyline(chartPoints, (p) => p.hostMemY)} />
      <polyline fill="none" stroke="var(--danger-text)" stroke-dasharray="4 3" stroke-width="1.6" points={buildPolyline(chartPoints, (p) => p.swapY)} />
    {:else if metric === 'load'}
      <polyline fill="none" stroke="var(--accent)" stroke-width="2" points={buildPolyline(chartPoints, (p) => p.load1Y)} />
      <polyline fill="none" stroke="var(--info-text)" stroke-width="1.8" points={buildPolyline(chartPoints, (p) => p.load5Y)} />
      <polyline fill="none" stroke="var(--warn-text)" stroke-dasharray="4 3" stroke-width="1.8" points={buildPolyline(chartPoints, (p) => p.diskY)} />
    {:else if metric === 'network'}
      <polyline fill="none" stroke="var(--text-soft)" stroke-width="1.8" points={buildPolyline(chartPoints, (p) => p.netRxY)} />
      <polyline fill="none" stroke="var(--info-text)" stroke-width="1.8" points={buildPolyline(chartPoints, (p) => p.netTxY)} />
      <polyline fill="none" stroke="var(--accent)" stroke-width="2.2" points={buildPolyline(chartPoints, (p) => p.meshRxY)} />
      <polyline fill="none" stroke="var(--ok-text)" stroke-width="2" points={buildPolyline(chartPoints, (p) => p.meshTxY)} />
    {:else}
      <polyline fill="none" stroke="var(--accent)" stroke-width="2" points={buildPolyline(chartPoints, (p) => p.heapY)} />
      <polyline fill="none" stroke="var(--info-text)" stroke-width="1.8" points={buildPolyline(chartPoints, (p) => p.sysY)} />
      <polyline fill="none" stroke="var(--warn-text)" stroke-dasharray="4 3" stroke-width="1.8" points={buildPolyline(chartPoints, (p) => p.goroutinesY)} />
    {/if}
  {/snippet}

  {#snippet legend()}
    {#if metric === 'cpu'}
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-full bg-text-soft"></span>Host CPU %</span>
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-full bg-accent"></span>Fleet CPU % (Host)</span>
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-full bg-warn-text"></span>Browser CPU % (Host)</span>
    {:else if metric === 'memory'}
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-[2px] bg-accent"></span>Fleet RSS</span>
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-[2px] bg-warn-text"></span>Browser RSS</span>
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-full bg-text-soft"></span>Host Used RAM</span>
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-full bg-danger-text"></span>Swap Used</span>
    {:else if metric === 'load'}
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-full bg-accent"></span>Load 1m</span>
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-full bg-info-text"></span>Load 5m</span>
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-full bg-warn-text"></span>Disk Used %</span>
    {:else if metric === 'network'}
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-full bg-text-soft"></span>Host Rx</span>
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-full bg-info-text"></span>Host Tx</span>
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-full bg-accent"></span>Nebula Mesh Rx</span>
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-full bg-ok-text"></span>Nebula Mesh Tx</span>
    {:else}
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-full bg-accent"></span>Go Heap Alloc</span>
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-full bg-info-text"></span>Go Sys Bytes</span>
      <span class="inline-flex items-center gap-1.5"><span class="inline-block size-2.5 rounded-full bg-warn-text"></span>Goroutines</span>
    {/if}
  {/snippet}
</TimelineChartCard>
