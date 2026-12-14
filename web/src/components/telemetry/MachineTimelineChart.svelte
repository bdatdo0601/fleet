<script lang="ts">
  import { formatBytes } from '../../lib/api';
  import { formatCpuPct, type MachineTimelineBucket } from '../../lib/machineTelemetry';
  import { formatChartTime, formatRateBytes } from '../../lib/telemetry';
  import Card from '../ui/Card.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import FilterChips from '../ui/FilterChips.svelte';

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
  let hoveredIdx = $state<number | null>(null);

  const svgW = 720;
  const svgH = 190;
  const padL = 8;
  const padR = 8;
  const padT = 14;
  const padB = 26;
  const plotW = svgW - padL - padR;
  const plotH = svgH - padT - padB;

  const maxMemBytes = $derived.by(() => {
    let top = 0;

    for (const b of timeline) {
      const total = Math.max(b.fleet_rss_bytes + b.browser_rss_bytes, b.mem_used_bytes, b.swap_used_bytes);

      if (total > top) {
        top = total;
      }
    }

    return top > 0 ? top : 100 * 1024 * 1024;
  });

  const maxLoad = $derived.by(() => {
    let top = 0;

    for (const b of timeline) {
      const m = Math.max(b.load_1, b.load_5, b.load_15);

      if (m > top) {
        top = m;
      }
    }

    return top > 0 ? top : 4;
  });

  const maxNetRate = $derived.by(() => {
    let top = 0;

    for (const b of timeline) {
      const m = Math.max(b.net_rx_bytes_per_sec, b.net_tx_bytes_per_sec, b.mesh_rx_bytes_per_sec, b.mesh_tx_bytes_per_sec);

      if (m > top) {
        top = m;
      }
    }

    return top > 0 ? top : 1024;
  });

  const maxRuntimeBytes = $derived.by(() => {
    let top = 0;

    for (const b of timeline) {
      const m = Math.max(b.go_heap_alloc_bytes, b.go_heap_inuse_bytes, b.go_sys_bytes);

      if (m > top) {
        top = m;
      }
    }

    return top > 0 ? top : 64 * 1024 * 1024;
  });

  const maxGoroutines = $derived.by(() => {
    let top = 0;

    for (const b of timeline) {
      if (b.go_goroutines > top) {
        top = b.go_goroutines;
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
    const barW = Math.max(3, Math.min(24, slotW * 0.72));

    return timeline.map((b, i) => {
      const cx = padL + slotW * i + slotW / 2;
      const x = cx - barW / 2;

      const yFor = (val: number, maxVal: number) =>
        padT + plotH - (Math.min(maxVal, Math.max(0, val)) / maxVal) * plotH;

      return {
        idx: i,
        bucket: b,
        cx,
        x,
        barW,
        hostCpuY: yFor(b.host_cpu_pct, 100),
        fleetCpuY: yFor(b.fleet_cpu_host_pct, 100),
        browserCpuY: yFor(b.browser_cpu_host_pct, 100),
        fleetMemH: (b.fleet_rss_bytes / maxMemBytes) * plotH,
        browserMemH: (b.browser_rss_bytes / maxMemBytes) * plotH,
        swapY: yFor(b.swap_used_bytes, maxMemBytes),
        hostMemY: yFor(b.mem_used_bytes, maxMemBytes),
        load1Y: yFor(b.load_1, maxLoad),
        load5Y: yFor(b.load_5, maxLoad),
        diskY: yFor(b.disk_used_pct, 100),
        netRxY: yFor(b.net_rx_bytes_per_sec, maxNetRate),
        netTxY: yFor(b.net_tx_bytes_per_sec, maxNetRate),
        meshRxY: yFor(b.mesh_rx_bytes_per_sec, maxNetRate),
        meshTxY: yFor(b.mesh_tx_bytes_per_sec, maxNetRate),
        heapY: yFor(b.go_heap_alloc_bytes, maxRuntimeBytes),
        sysY: yFor(b.go_sys_bytes, maxRuntimeBytes),
        goroutinesY: yFor(b.go_goroutines, maxGoroutines),
      };
    });
  });

  function poly(fn: (p: (typeof chartPoints)[number]) => number) {
    return chartPoints.map((p) => `${p.cx.toFixed(1)},${fn(p).toFixed(1)}`).join(' ');
  }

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
      <h2 class="m-0 text-[15px] font-semibold text-text">Resource Timeline · {deviceLabel}</h2>
      <p class="m-0 mt-0.5 text-[12px] text-text-soft">
        Host, Fleet, browser, network, and Go runtime trajectories over time
      </p>
    </div>

    <FilterChips
      items={metricItems}
      active={metric}
      ariaLabel="Machine timeline metric"
      onSelect={(next) => {
        metric = next;
      }}
    />
  </div>

  {#if timeline.length === 0}
    <EmptyState description="No time-series points recorded in this window yet." />
  {:else}
    {#if activeBucket}
      <div class="mb-2.5 flex flex-wrap items-center justify-between gap-2 rounded-[8px] border border-border-subtle bg-surface-alt px-3 py-1.5 text-[12px]">
        <span class="font-mono font-semibold text-text">{formatChartTime(activeBucket.timestamp)}</span>
        <div class="flex flex-wrap items-center gap-3 font-mono text-text-muted">
          <span>Host CPU {formatCpuPct(activeBucket.host_cpu_pct)}</span>
          <span>Fleet CPU {formatCpuPct(activeBucket.fleet_cpu_host_pct)}</span>
          <span>Fleet RSS {formatBytes(activeBucket.fleet_rss_bytes)}</span>
          <span>Browser {formatBytes(activeBucket.browser_rss_bytes)}</span>
          <span>RAM {formatCpuPct(activeBucket.mem_used_pct)}</span>
          <span>Disk {formatCpuPct(activeBucket.disk_used_pct)}</span>
          <span>Net {formatRateBytes(activeBucket.net_rx_bytes_per_sec)}↓ / {formatRateBytes(activeBucket.net_tx_bytes_per_sec)}↑</span>
          <span>Goroutines {activeBucket.go_goroutines}</span>
        </div>
      </div>
    {/if}

    <div class="relative w-full overflow-x-auto">
      <svg
        viewBox={`0 0 ${svgW} ${svgH}`}
        class="h-[190px] w-full min-w-[440px] select-none"
        role="img"
        aria-label="Machine resource timeline"
      >
        <line x1={padL} y1={padT + plotH} x2={svgW - padR} y2={padT + plotH} stroke="var(--border)" stroke-width="1" />
        <line x1={padL} y1={padT + plotH / 2} x2={svgW - padR} y2={padT + plotH / 2} stroke="var(--border-subtle)" stroke-dasharray="3 3" stroke-width="1" />

        {#if metric === 'cpu'}
          <polyline fill="none" stroke="var(--text-soft)" stroke-width="2" points={poly((p) => p.hostCpuY)} />
          <polyline fill="none" stroke="var(--accent)" stroke-width="2.2" points={poly((p) => p.fleetCpuY)} />
          <polyline fill="none" stroke="var(--warn-text)" stroke-width="1.8" points={poly((p) => p.browserCpuY)} />
        {:else if metric === 'memory'}
          {#each chartPoints as pt (pt.idx)}
            <rect x={pt.x} y={padT + plotH - pt.fleetMemH - pt.browserMemH} width={pt.barW} height={Math.max(pt.browserMemH, 0)} rx="2" fill="var(--warn-text)" opacity="0.72" />
            <rect x={pt.x} y={padT + plotH - pt.fleetMemH} width={pt.barW} height={Math.max(pt.fleetMemH, 0)} rx="2" fill="var(--accent)" opacity="0.9" />
          {/each}
          <polyline fill="none" stroke="var(--text-soft)" stroke-width="1.8" points={poly((p) => p.hostMemY)} />
          <polyline fill="none" stroke="var(--danger-text)" stroke-dasharray="4 3" stroke-width="1.6" points={poly((p) => p.swapY)} />
        {:else if metric === 'load'}
          <polyline fill="none" stroke="var(--accent)" stroke-width="2" points={poly((p) => p.load1Y)} />
          <polyline fill="none" stroke="var(--info-text)" stroke-width="1.8" points={poly((p) => p.load5Y)} />
          <polyline fill="none" stroke="var(--warn-text)" stroke-dasharray="4 3" stroke-width="1.8" points={poly((p) => p.diskY)} />
        {:else if metric === 'network'}
          <polyline fill="none" stroke="var(--text-soft)" stroke-width="1.8" points={poly((p) => p.netRxY)} />
          <polyline fill="none" stroke="var(--info-text)" stroke-width="1.8" points={poly((p) => p.netTxY)} />
          <polyline fill="none" stroke="var(--accent)" stroke-width="2.2" points={poly((p) => p.meshRxY)} />
          <polyline fill="none" stroke="var(--ok-text)" stroke-width="2" points={poly((p) => p.meshTxY)} />
        {:else}
          <polyline fill="none" stroke="var(--accent)" stroke-width="2" points={poly((p) => p.heapY)} />
          <polyline fill="none" stroke="var(--info-text)" stroke-width="1.8" points={poly((p) => p.sysY)} />
          <polyline fill="none" stroke="var(--warn-text)" stroke-dasharray="4 3" stroke-width="1.8" points={poly((p) => p.goroutinesY)} />
        {/if}

        {#each chartPoints as pt (pt.idx)}
          {#if pt.idx === 0 || pt.idx === chartPoints.length - 1 || pt.idx % Math.max(1, Math.floor(chartPoints.length / 5)) === 0}
            <text x={pt.cx} y={svgH - 6} text-anchor="middle" fill="var(--text-soft)" font-size="10" font-family="var(--font-mono)">
              {formatChartTime(pt.bucket.timestamp)}
            </text>
          {/if}
        {/each}
      </svg>

      <div class="pointer-events-auto absolute inset-x-2 top-[14px] bottom-[26px] flex min-w-[424px]">
        {#each chartPoints as pt (pt.idx)}
          <button
            type="button"
            class="h-full flex-1 cursor-crosshair border-0 bg-transparent p-0 focus-visible:bg-accent-soft/30 focus-visible:outline-none"
            aria-label={`Inspect ${formatChartTime(pt.bucket.timestamp)}`}
            onmouseenter={() => {
              hoveredIdx = pt.idx;
            }}
            onfocus={() => {
              hoveredIdx = pt.idx;
            }}
            onclick={() => {
              hoveredIdx = pt.idx;
            }}
          ></button>
        {/each}
      </div>
    </div>

    <div class="mt-2 flex flex-wrap items-center gap-4 text-[11.5px] text-text-soft">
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
    </div>
  {/if}
</Card>
