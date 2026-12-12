<script lang="ts">
  import { formatBytes } from '../../lib/api';
  import { formatCpuPct, type MachineTimelineBucket } from '../../lib/machineTelemetry';
  import Card from '../ui/Card.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import FilterChips from '../ui/FilterChips.svelte';

  interface Props {
    timeline: MachineTimelineBucket[];
    deviceLabel: string;
  }

  let { timeline, deviceLabel }: Props = $props();

  type ChartMetric = 'cpu' | 'memory' | 'host';

  const metricItems: readonly { id: ChartMetric; label: string }[] = [
    { id: 'cpu', label: 'Fleet vs Host CPU' },
    { id: 'memory', label: 'Fleet Memory' },
    { id: 'host', label: 'Host RAM & Load' },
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
      const total = b.fleet_rss_bytes + b.browser_rss_bytes;

      if (total > top) {
        top = total;
      }
    }

    return top > 0 ? top : 100 * 1024 * 1024;
  });

  const maxLoad = $derived.by(() => {
    let top = 0;

    for (const b of timeline) {
      if (b.load_1 > top) {
        top = b.load_1;
      }
    }

    return top > 0 ? top : 4;
  });

  function formatBucketTime(iso: string) {
    const dt = new Date(iso);

    if (Number.isNaN(dt.getTime())) {
      return iso;
    }

    return dt.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  }

  const chartPoints = $derived.by(() => {
    const n = timeline.length;

    if (n === 0) {
      return [];
    }

    const slotW = plotW / n;
    const barW = Math.max(3, Math.min(26, slotW * 0.72));

    return timeline.map((b, i) => {
      const cx = padL + slotW * i + slotW / 2;
      const x = cx - barW / 2;
      const hostCpuY = padT + plotH - (Math.min(100, Math.max(0, b.host_cpu_pct)) / 100) * plotH;
      const fleetCpuPct = Math.min(100, Math.max(0, b.fleet_cpu_host_pct));
      const fleetCpuY = padT + plotH - (fleetCpuPct / 100) * plotH;
      const fleetMemH = (b.fleet_rss_bytes / maxMemBytes) * plotH;
      const browserMemH = (b.browser_rss_bytes / maxMemBytes) * plotH;
      const hostRamY = padT + plotH - (Math.min(100, Math.max(0, b.mem_used_pct)) / 100) * plotH;
      const loadY = padT + plotH - (b.load_1 / maxLoad) * plotH;

      return {
        idx: i,
        bucket: b,
        slotX: padL + slotW * i,
        slotW,
        cx,
        x,
        barW,
        hostCpuY,
        fleetCpuY,
        fleetMemY: padT + plotH - fleetMemH,
        fleetMemH,
        browserMemY: padT + plotH - fleetMemH - browserMemH,
        browserMemH,
        hostRamY,
        loadY,
      };
    });
  });

  const hostCpuPts = $derived(
    chartPoints.map((p) => `${p.cx.toFixed(1)},${p.hostCpuY.toFixed(1)}`).join(' ')
  );

  const fleetCpuPts = $derived(
    chartPoints.map((p) => `${p.cx.toFixed(1)},${p.fleetCpuY.toFixed(1)}`).join(' ')
  );

  const hostRamPts = $derived(
    chartPoints.map((p) => `${p.cx.toFixed(1)},${p.hostRamY.toFixed(1)}`).join(' ')
  );

  const loadPts = $derived(
    chartPoints.map((p) => `${p.cx.toFixed(1)},${p.loadY.toFixed(1)}`).join(' ')
  );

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
      <h2 class="m-0 text-[15px] font-semibold text-text">
        Resource Timeline{deviceLabel ? ` · ${deviceLabel}` : ''}
      </h2>
      <p class="m-0 mt-0.5 text-[12px] text-text-soft">
        {#if metric === 'cpu'}
          Host total CPU % vs Fleet share of host capacity
        {:else if metric === 'memory'}
          Stacked Fleet binaries RSS vs shared Chrome RSS
        {:else}
          Host RAM usage % vs 1m load average
        {/if}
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
    <EmptyState description="No machine samples recorded for this window yet." />
  {:else}
    {#if activeBucket}
      <div
        class="mb-2.5 flex flex-wrap items-center justify-between gap-2 rounded-[8px] border border-border-subtle bg-surface-alt px-3 py-1.5 text-[12px]"
      >
        <span class="font-mono font-semibold text-text">{formatBucketTime(activeBucket.timestamp)}</span>
        <div class="flex flex-wrap items-center gap-3 font-mono text-text-muted">
          <span>Host CPU {formatCpuPct(activeBucket.host_cpu_pct)}</span>
          <span>
            Fleet CPU {formatCpuPct(activeBucket.fleet_cpu_host_pct)} ({formatCpuPct(activeBucket.fleet_cpu_pct)} core)
          </span>
          <span>Fleet {formatBytes(activeBucket.fleet_rss_bytes)}</span>
          <span>Chrome {formatBytes(activeBucket.browser_rss_bytes)}</span>
          <span>RAM {formatCpuPct(activeBucket.mem_used_pct)}</span>
          <span>Load {activeBucket.load_1.toFixed(2)}</span>
          <span>{activeBucket.fleet_process_count} procs</span>
        </div>
      </div>
    {/if}

    <div class="relative w-full overflow-x-auto">
      <svg
        viewBox={`0 0 ${svgW} ${svgH}`}
        class="h-[190px] w-full min-w-[440px] select-none"
        role="img"
        aria-label="Machine resource timeline chart"
      >
        <line
          x1={padL}
          y1={padT + plotH}
          x2={svgW - padR}
          y2={padT + plotH}
          stroke="var(--border)"
          stroke-width="1"
        />
        <line
          x1={padL}
          y1={padT + plotH / 2}
          x2={svgW - padR}
          y2={padT + plotH / 2}
          stroke="var(--border-subtle)"
          stroke-dasharray="3 3"
          stroke-width="1"
        />

        {#if metric === 'cpu'}
          <polyline fill="none" stroke="var(--info-text)" stroke-width="2" points={hostCpuPts} />
          <polyline fill="none" stroke="var(--accent)" stroke-width="2.2" points={fleetCpuPts} />
          {#each chartPoints as pt (pt.idx)}
            <circle cx={pt.cx} cy={pt.hostCpuY} r="2.8" fill="var(--info-text)" />
            <circle cx={pt.cx} cy={pt.fleetCpuY} r="3" fill="var(--accent)" />
          {/each}
        {:else if metric === 'memory'}
          {#each chartPoints as bar (bar.idx)}
            <rect
              x={bar.x}
              y={bar.browserMemY}
              width={bar.barW}
              height={Math.max(bar.browserMemH, 0)}
              rx="2"
              fill="var(--warn-text)"
              opacity="0.7"
            />
            <rect
              x={bar.x}
              y={bar.fleetMemY}
              width={bar.barW}
              height={Math.max(bar.fleetMemH, 0)}
              rx="2"
              fill="var(--accent)"
              opacity="0.92"
            />
          {/each}
        {:else}
          <polyline fill="none" stroke="var(--ok-text)" stroke-width="2" points={hostRamPts} />
          <polyline fill="none" stroke="var(--warn-text)" stroke-width="2" points={loadPts} />
          {#each chartPoints as pt (pt.idx)}
            <circle cx={pt.cx} cy={pt.hostRamY} r="2.8" fill="var(--ok-text)" />
            <circle cx={pt.cx} cy={pt.loadY} r="2.8" fill="var(--warn-text)" />
          {/each}
        {/if}

        {#each chartPoints as pt (pt.idx)}
          {#if pt.idx === 0 || pt.idx === chartPoints.length - 1 || pt.idx % Math.max(1, Math.floor(chartPoints.length / 6)) === 0}
            <text
              x={pt.cx}
              y={svgH - 6}
              text-anchor="middle"
              fill="var(--text-soft)"
              font-size="10"
              font-family="var(--font-mono)"
            >
              {formatBucketTime(pt.bucket.timestamp)}
            </text>
          {/if}
          {#if hoveredIdx === pt.idx}
            <rect
              x={pt.slotX}
              y={padT}
              width={pt.slotW}
              height={plotH}
              fill="var(--accent)"
              opacity="0.08"
            />
          {/if}
        {/each}
      </svg>

      <div class="pointer-events-auto absolute inset-x-2 top-[14px] bottom-[26px] flex min-w-[424px]">
        {#each chartPoints as pt (pt.idx)}
          <button
            type="button"
            class="h-full flex-1 cursor-crosshair border-0 bg-transparent p-0 focus-visible:bg-accent-soft/30 focus-visible:outline-none"
            aria-label={`Inspect bucket ${formatBucketTime(pt.bucket.timestamp)}`}
            onmouseenter={() => {
              hoveredIdx = pt.idx;
            }}
            onmouseleave={() => {
              hoveredIdx = null;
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
        <span class="inline-flex items-center gap-1.5">
          <span class="inline-block size-2.5 rounded-[2px] bg-info-text"></span>
          Host CPU %
        </span>
        <span class="inline-flex items-center gap-1.5">
          <span class="inline-block size-2.5 rounded-[2px] bg-accent"></span>
          Fleet CPU (% of host)
        </span>
      {:else if metric === 'memory'}
        <span class="inline-flex items-center gap-1.5">
          <span class="inline-block size-2.5 rounded-[2px] bg-accent"></span>
          Fleet Binaries &amp; Mesh
        </span>
        <span class="inline-flex items-center gap-1.5">
          <span class="inline-block size-2.5 rounded-[2px] bg-warn-text opacity-75"></span>
          Shared Fleet Chrome
        </span>
      {:else}
        <span class="inline-flex items-center gap-1.5">
          <span class="inline-block size-2.5 rounded-[2px] bg-ok-text"></span>
          Host RAM %
        </span>
        <span class="inline-flex items-center gap-1.5">
          <span class="inline-block size-2.5 rounded-[2px] bg-warn-text"></span>
          Load (1m)
        </span>
      {/if}
    </div>
  {/if}
</Card>
