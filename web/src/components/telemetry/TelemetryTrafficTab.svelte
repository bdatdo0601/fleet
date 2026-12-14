<script lang="ts">
  import { formatBytes } from '../../lib/api';
  import {
    formatChartTime,
    formatMs,
    formatPct,
    formatRateBytes,
    type TelemetryWindow,
    type TrafficDashboard,
  } from '../../lib/telemetry';
  import {
    SELECT_CLS,
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_TR_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    THEAD_CLS,
  } from '../../lib/uiClasses';
  import Badge from '../Badge.svelte';
  import Section from '../Section.svelte';
  import Card from '../ui/Card.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import FilterChips from '../ui/FilterChips.svelte';

  interface Props {
    dashboard: TrafficDashboard;
    win: TelemetryWindow;
    selectedService: string;
    selectedSubdomain: string;
    onSelectWindow: (next: TelemetryWindow) => void;
    onSelectService: (service: string) => void;
    onSelectSubdomain: (subdomain: string) => void;
  }

  let {
    dashboard,
    win,
    selectedService,
    selectedSubdomain,
    onSelectWindow,
    onSelectService,
    onSelectSubdomain,
  }: Props = $props();

  const windowItems: readonly { id: TelemetryWindow; label: string }[] = [
    { id: '1h', label: '1h' },
    { id: '6h', label: '6h' },
    { id: '24h', label: '24h' },
    { id: '7d', label: '7d' },
    { id: '30d', label: '30d' },
  ];

  type TrafficChartMode = 'http_req' | 'http_bytes' | 'mesh' | 'host';

  const modeItems: readonly { id: TrafficChartMode; label: string }[] = [
    { id: 'http_req', label: 'HTTP Reqs & Latency' },
    { id: 'http_bytes', label: 'HTTP Ingress & Egress' },
    { id: 'mesh', label: 'Nebula Mesh Rx/Tx' },
    { id: 'host', label: 'Host Net Rx/Tx' },
  ];

  let chartMode = $state<TrafficChartMode>('http_req');
  let hoveredIdx = $state<number | null>(null);

  const svgW = 720;
  const svgH = 190;
  const padL = 8;
  const padR = 8;
  const padT = 14;
  const padB = 26;
  const plotW = svgW - padL - padR;
  const plotH = svgH - padT - padB;

  const totals = $derived(dashboard.totals);
  const timeline = $derived(dashboard.timeline);

  const maxReq = $derived.by(() => {
    let top = 0;

    for (const p of timeline) {
      top = Math.max(top, p.requests_per_sec);
    }

    return top > 0 ? top : 1;
  });

  const maxLat = $derived.by(() => {
    let top = 0;

    for (const p of timeline) {
      top = Math.max(top, p.avg_latency_ms);
    }

    return top > 0 ? top : 50;
  });

  const maxHttpBytes = $derived.by(() => {
    let top = 0;

    for (const p of timeline) {
      top = Math.max(top, p.ingress_bytes_per_sec, p.egress_bytes_per_sec);
    }

    return top > 0 ? top : 1024;
  });

  const maxMeshBytes = $derived.by(() => {
    let top = 0;

    for (const p of timeline) {
      top = Math.max(top, p.mesh_rx_bytes_per_sec, p.mesh_tx_bytes_per_sec);
    }

    return top > 0 ? top : 1024;
  });

  const maxHostBytes = $derived.by(() => {
    let top = 0;

    for (const p of timeline) {
      top = Math.max(top, p.host_rx_bytes_per_sec, p.host_tx_bytes_per_sec);
    }

    return top > 0 ? top : 1024;
  });

  const chartPoints = $derived.by(() => {
    const n = timeline.length;

    if (n === 0) {
      return [];
    }

    const slotW = plotW / n;
    const barW = Math.max(3, Math.min(22, slotW * 0.68));

    return timeline.map((p, i) => {
      const cx = padL + slotW * i + slotW / 2;
      const x = cx - barW / 2;
      const reqH = (p.requests_per_sec / maxReq) * plotH;
      const errH = (p.errors_per_sec / maxReq) * plotH;
      const latY = padT + plotH - (p.avg_latency_ms / maxLat) * plotH;
      const inY = padT + plotH - (p.ingress_bytes_per_sec / maxHttpBytes) * plotH;
      const outY = padT + plotH - (p.egress_bytes_per_sec / maxHttpBytes) * plotH;
      const meshRxY = padT + plotH - (p.mesh_rx_bytes_per_sec / maxMeshBytes) * plotH;
      const meshTxY = padT + plotH - (p.mesh_tx_bytes_per_sec / maxMeshBytes) * plotH;
      const hostRxY = padT + plotH - (p.host_rx_bytes_per_sec / maxHostBytes) * plotH;
      const hostTxY = padT + plotH - (p.host_tx_bytes_per_sec / maxHostBytes) * plotH;

      return {
        idx: i,
        point: p,
        cx,
        x,
        barW,
        reqY: padT + plotH - reqH,
        reqH,
        errY: padT + plotH - errH,
        errH,
        latY,
        inY,
        outY,
        meshRxY,
        meshTxY,
        hostRxY,
        hostTxY,
      };
    });
  });

  const latLine = $derived(
    chartPoints.map((c) => `${c.cx.toFixed(1)},${c.latY.toFixed(1)}`).join(' ')
  );

  const inLine = $derived(
    chartPoints.map((c) => `${c.cx.toFixed(1)},${c.inY.toFixed(1)}`).join(' ')
  );

  const outLine = $derived(
    chartPoints.map((c) => `${c.cx.toFixed(1)},${c.outY.toFixed(1)}`).join(' ')
  );

  const meshRxLine = $derived(
    chartPoints.map((c) => `${c.cx.toFixed(1)},${c.meshRxY.toFixed(1)}`).join(' ')
  );

  const meshTxLine = $derived(
    chartPoints.map((c) => `${c.cx.toFixed(1)},${c.meshTxY.toFixed(1)}`).join(' ')
  );

  const hostRxLine = $derived(
    chartPoints.map((c) => `${c.cx.toFixed(1)},${c.hostRxY.toFixed(1)}`).join(' ')
  );

  const hostTxLine = $derived(
    chartPoints.map((c) => `${c.cx.toFixed(1)},${c.hostTxY.toFixed(1)}`).join(' ')
  );

  const yMaxLabel = $derived.by(() => {
    if (chartMode === 'http_req') {
      return `${maxReq.toFixed(1)} req/s · ${formatMs(maxLat)}`;
    }

    if (chartMode === 'http_bytes') {
      return formatRateBytes(maxHttpBytes);
    }

    if (chartMode === 'mesh') {
      return formatRateBytes(maxMeshBytes);
    }

    return formatRateBytes(maxHostBytes);
  });

  const activePoint = $derived(
    hoveredIdx !== null && hoveredIdx >= 0 && hoveredIdx < timeline.length
      ? timeline[hoveredIdx]
      : timeline.length > 0
        ? timeline[timeline.length - 1]
        : null
  );
</script>

<div class="mb-4 flex flex-wrap items-center gap-2">
  <FilterChips
    items={windowItems}
    active={win}
    ariaLabel="Traffic window"
    onSelect={onSelectWindow}
  />

  <select
    class={`${SELECT_CLS} max-w-[190px]`}
    aria-label="Filter traffic by service"
    value={selectedService}
    onchange={(e) => onSelectService(e.currentTarget.value)}
  >
    <option value="">All services</option>
    {#each dashboard.filters.services as svc (svc)}
      <option value={svc}>{svc}</option>
    {/each}
  </select>

  <select
    class={`${SELECT_CLS} max-w-[210px]`}
    aria-label="Filter traffic by subdomain"
    value={selectedSubdomain}
    onchange={(e) => onSelectSubdomain(e.currentTarget.value)}
  >
    <option value="">All subdomains</option>
    {#each dashboard.filters.subdomains as sub (sub)}
      <option value={sub}>{sub}</option>
    {/each}
  </select>

  {#if selectedService || selectedSubdomain}
    <button
      type="button"
      class="btn btn-sm"
      onclick={() => {
        onSelectService('');
        onSelectSubdomain('');
      }}
    >
      Clear
    </button>
  {/if}
</div>

<div class="mb-4 grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3">
  <Card className="border-l-[3px] border-l-info-text">
    <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">HTTP Requests ({dashboard.window})</div>
    <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] tabular-nums text-text">
      {totals.requests.toLocaleString()}
    </div>
    <div class="mt-1.5 text-[11.5px] tabular-nums text-text-muted">
      Error rate {formatPct(totals.error_rate_pct)}
    </div>
  </Card>

  <Card>
    <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">Avg Latency</div>
    <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] tabular-nums text-text">
      {formatMs(totals.avg_latency_ms)}
    </div>
    <div class="mt-1.5 text-[11.5px] text-text-muted">Edge proxy response average</div>
  </Card>

  <Card>
    <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">HTTP Ingress / Egress</div>
    <div class="mt-1 font-mono text-[18px] font-bold tracking-[-0.01em] tabular-nums text-text">
      {formatBytes(totals.http_ingress_bytes)} / {formatBytes(totals.http_egress_bytes)}
    </div>
    <div class="mt-1.5 text-[11.5px] text-text-muted">Inbound request vs outbound response body</div>
  </Card>

  <Card className="border-l-[3px] border-l-ok-text">
    <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">Nebula Mesh Rx / Tx</div>
    <div class="mt-1 font-mono text-[18px] font-bold tracking-[-0.01em] tabular-nums text-text">
      {formatRateBytes(totals.mesh_rx_bytes_per_sec)} / {formatRateBytes(totals.mesh_tx_bytes_per_sec)}
    </div>
    <div class="mt-1.5 text-[11.5px] text-text-muted">Wire tunnel throughput across peers</div>
  </Card>
</div>

<Card as="section" className="mb-4">
  <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
    <div>
      <h2 class="m-0 text-[15px] font-semibold text-text">Traffic Timeline</h2>
      <p class="m-0 mt-0.5 text-[12px] text-text-soft">
        {#if chartMode === 'http_req'}
          Requests/sec bars with error spike overlay and average latency line
        {:else if chartMode === 'http_bytes'}
          Edge HTTP ingress and egress bandwidth rates
        {:else if chartMode === 'mesh'}
          Nebula overlay network transmit and receive throughput
        {:else}
          Physical host NIC receive and transmit rates
        {/if}
      </p>
    </div>

    <FilterChips
      items={modeItems}
      active={chartMode}
      ariaLabel="Traffic chart series"
      onSelect={(next) => {
        chartMode = next;
      }}
    />
  </div>

  {#if timeline.length === 0}
    <EmptyState description="No edge HTTP or mesh traffic metrics available for this window." />
  {:else}
    {#if activePoint}
      <div
        class="mb-2.5 flex flex-wrap items-center justify-between gap-2 rounded-[8px] border border-border-subtle bg-surface-alt px-3 py-1.5 text-[12px]"
      >
        <span class="font-mono font-semibold text-text">{formatChartTime(activePoint.timestamp)}</span>
        <div class="flex flex-wrap items-center gap-3 font-mono text-text-muted">
          <span>{activePoint.requests_per_sec.toFixed(2)} req/s</span>
          <span>{activePoint.errors_per_sec.toFixed(2)} err/s</span>
          <span>lat {formatMs(activePoint.avg_latency_ms)}</span>
          <span>in {formatRateBytes(activePoint.ingress_bytes_per_sec)}</span>
          <span>out {formatRateBytes(activePoint.egress_bytes_per_sec)}</span>
          <span>mesh {formatRateBytes(activePoint.mesh_rx_bytes_per_sec)} / {formatRateBytes(activePoint.mesh_tx_bytes_per_sec)}</span>
        </div>
      </div>
    {/if}

    <div class="relative w-full overflow-x-auto">
      <svg
        viewBox={`0 0 ${svgW} ${svgH}`}
        class="h-[190px] w-full min-w-[440px] select-none"
        role="img"
        aria-label="Traffic timeline chart"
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

        {#if chartMode === 'http_req'}
          {#each chartPoints as c (c.idx)}
            <rect
              x={c.x}
              y={c.reqY}
              width={c.barW}
              height={Math.max(c.reqH, 0)}
              rx="2"
              fill="var(--info-text)"
              opacity="0.7"
            />
            {#if c.errH > 0}
              <rect
                x={c.x}
                y={c.errY}
                width={c.barW}
                height={Math.max(c.errH, 2)}
                rx="2"
                fill="var(--danger-text)"
              />
            {/if}
          {/each}
          <polyline fill="none" stroke="var(--accent)" stroke-width="2" points={latLine} />
        {:else if chartMode === 'http_bytes'}
          <polyline fill="none" stroke="var(--info-text)" stroke-width="2" points={inLine} />
          <polyline fill="none" stroke="var(--accent)" stroke-width="2" points={outLine} />
        {:else if chartMode === 'mesh'}
          <polyline fill="none" stroke="var(--ok-text)" stroke-width="2" points={meshRxLine} />
          <polyline fill="none" stroke="var(--warn-text)" stroke-width="2" points={meshTxLine} />
        {:else}
          <polyline fill="none" stroke="var(--info-text)" stroke-width="2" points={hostRxLine} />
          <polyline fill="none" stroke="var(--accent)" stroke-width="2" points={hostTxLine} />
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
            aria-label={`Inspect traffic bucket ${formatChartTime(c.point.timestamp)}`}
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

<Section title="Endpoint Breakdown" subtitle="Edge request volume, HTTP errors, latency, and byte transfer by service and subdomain">
  {#if dashboard.by_endpoint.length === 0}
    <EmptyState description="No HTTP edge endpoints recorded in this window." />
  {:else}
    <div class={TABLE_WRAP_CLS}>
      <table class={TABLE_CLS}>
        <thead class={THEAD_CLS}>
          <tr>
            <th class={TABLE_TH_CLS}>Service</th>
            <th class={TABLE_TH_CLS}>Subdomain</th>
            <th class={TABLE_TH_CLS}>Requests</th>
            <th class={TABLE_TH_CLS}>4xx / 5xx</th>
            <th class={TABLE_TH_CLS}>Error Rate</th>
            <th class={TABLE_TH_CLS}>Avg Latency</th>
            <th class={TABLE_TH_CLS}>Ingress</th>
            <th class={TABLE_TH_CLS}>Egress</th>
          </tr>
        </thead>
        <tbody class={TBODY_CLS}>
          {#each dashboard.by_endpoint as ep (`${ep.service}-${ep.subdomain}`)}
            <tr class={TABLE_TR_CLS}>
              <td class={`${TABLE_TD_CLS} font-mono text-[12px] font-semibold text-text`}>
                {ep.service || '—'}
              </td>
              <td class={`${TABLE_TD_CLS} font-mono text-[12px]`}>{ep.subdomain || '—'}</td>
              <td class={`${TABLE_TD_CLS} font-mono text-[12px]`}>
                {ep.requests.toLocaleString()}
              </td>
              <td class={`${TABLE_TD_CLS} font-mono text-[12px]`}>
                {#if ep.errors_4xx_5xx > 0}
                  <Badge text={String(ep.errors_4xx_5xx)} variant="danger" />
                {:else}
                  0
                {/if}
              </td>
              <td class={`${TABLE_TD_CLS} font-mono text-[12px]`}>
                {formatPct(ep.error_rate_pct)}
              </td>
              <td class={`${TABLE_TD_CLS} font-mono text-[12px]`}>
                {formatMs(ep.avg_latency_ms)}
              </td>
              <td class={`${TABLE_TD_CLS} font-mono text-[12px]`}>
                {formatBytes(ep.ingress_bytes)}
              </td>
              <td class={`${TABLE_TD_CLS} font-mono text-[12px]`}>
                {formatBytes(ep.egress_bytes)}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}
</Section>
