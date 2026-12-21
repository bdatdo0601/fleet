<script lang="ts">
  import { formatBytes } from '../../lib/api';
  import {
    buildPolyline,
    chartBarHeight,
    chartSlotGeometry,
    chartY,
    formatMs,
    formatPct,
    formatRateBytes,
    maxSeriesValue,
    TELEMETRY_WINDOW_OPTIONS,
    type TelemetryWindow,
    TIMELINE_CHART_GEOMETRY,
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
  import EmptyState from '../ui/EmptyState.svelte';
  import FilterChips from '../ui/FilterChips.svelte';
  import TelemetryStatCard from './TelemetryStatCard.svelte';
  import TimelineChartCard from './TimelineChartCard.svelte';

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

  type TrafficChartMode = 'http_req' | 'http_bytes' | 'mesh' | 'host';

  const modeItems: readonly { id: TrafficChartMode; label: string }[] = [
    { id: 'http_req', label: 'HTTP Reqs & Latency' },
    { id: 'http_bytes', label: 'HTTP Ingress & Egress' },
    { id: 'mesh', label: 'Nebula Mesh Rx/Tx' },
    { id: 'host', label: 'Host Net Rx/Tx' },
  ];

  const modeSubtitles: Record<TrafficChartMode, string> = {
    http_req: 'Requests/sec bars with error spike overlay and average latency line',
    http_bytes: 'Edge HTTP ingress and egress bandwidth rates',
    mesh: 'Nebula overlay network transmit and receive throughput',
    host: 'Physical host NIC receive and transmit rates',
  };

  let chartMode = $state<TrafficChartMode>('http_req');

  const plotBottom = TIMELINE_CHART_GEOMETRY.padT + TIMELINE_CHART_GEOMETRY.plotH;
  const totals = $derived(dashboard.totals);
  const timeline = $derived(dashboard.timeline);

  const maxReq = $derived(maxSeriesValue(timeline, (p) => p.requests_per_sec, 1));
  const maxLat = $derived(maxSeriesValue(timeline, (p) => p.avg_latency_ms, 50));

  const maxHttpBytes = $derived(
    maxSeriesValue(timeline, (p) => Math.max(p.ingress_bytes_per_sec, p.egress_bytes_per_sec), 1024)
  );

  const maxMeshBytes = $derived(
    maxSeriesValue(timeline, (p) => Math.max(p.mesh_rx_bytes_per_sec, p.mesh_tx_bytes_per_sec), 1024)
  );

  const maxHostBytes = $derived(
    maxSeriesValue(timeline, (p) => Math.max(p.host_rx_bytes_per_sec, p.host_tx_bytes_per_sec), 1024)
  );

  const chartPoints = $derived.by(() => {
    if (timeline.length === 0) {
      return [];
    }

    const { barW, cxAt } = chartSlotGeometry(timeline.length, 22, 0.68);

    return timeline.map((p, i) => {
      const cx = cxAt(i);
      const reqH = chartBarHeight(p.requests_per_sec, maxReq);
      const errH = chartBarHeight(p.errors_per_sec, maxReq);

      return {
        idx: i,
        cx,
        x: cx - barW / 2,
        barW,
        reqY: plotBottom - reqH,
        reqH,
        errY: plotBottom - errH,
        errH,
        latY: chartY(p.avg_latency_ms, maxLat),
        inY: chartY(p.ingress_bytes_per_sec, maxHttpBytes),
        outY: chartY(p.egress_bytes_per_sec, maxHttpBytes),
        meshRxY: chartY(p.mesh_rx_bytes_per_sec, maxMeshBytes),
        meshTxY: chartY(p.mesh_tx_bytes_per_sec, maxMeshBytes),
        hostRxY: chartY(p.host_rx_bytes_per_sec, maxHostBytes),
        hostTxY: chartY(p.host_tx_bytes_per_sec, maxHostBytes),
      };
    });
  });

  const latLine = $derived(buildPolyline(chartPoints, (c) => c.latY));
  const inLine = $derived(buildPolyline(chartPoints, (c) => c.inY));
  const outLine = $derived(buildPolyline(chartPoints, (c) => c.outY));
  const meshRxLine = $derived(buildPolyline(chartPoints, (c) => c.meshRxY));
  const meshTxLine = $derived(buildPolyline(chartPoints, (c) => c.meshTxY));
  const hostRxLine = $derived(buildPolyline(chartPoints, (c) => c.hostRxY));
  const hostTxLine = $derived(buildPolyline(chartPoints, (c) => c.hostTxY));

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
</script>

<div class="mb-4 flex flex-wrap items-center gap-2">
  <FilterChips
    items={TELEMETRY_WINDOW_OPTIONS}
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
  <TelemetryStatCard
    label={`HTTP Requests (${dashboard.window})`}
    value={totals.requests.toLocaleString()}
    detail={`Error rate ${formatPct(totals.error_rate_pct)}`}
    accentClass="border-l-[3px] border-l-info-text"
    detailClass="mt-1.5 text-[11.5px] tabular-nums text-text-muted"
  />
  <TelemetryStatCard
    label="Avg Latency"
    value={formatMs(totals.avg_latency_ms)}
    detail="Edge proxy response average"
    detailClass="mt-1.5 text-[11.5px] text-text-muted"
  />
  <TelemetryStatCard
    label="HTTP Ingress / Egress"
    value={`${formatBytes(totals.http_ingress_bytes)} / ${formatBytes(totals.http_egress_bytes)}`}
    detail="Inbound request vs outbound response body"
    compactValue={true}
    detailClass="mt-1.5 text-[11.5px] text-text-muted"
  />
  <TelemetryStatCard
    label="Nebula Mesh Rx / Tx"
    value={`${formatRateBytes(totals.mesh_rx_bytes_per_sec)} / ${formatRateBytes(totals.mesh_tx_bytes_per_sec)}`}
    detail="Wire tunnel throughput across peers"
    compactValue={true}
    accentClass="border-l-[3px] border-l-ok-text"
    detailClass="mt-1.5 text-[11.5px] text-text-muted"
  />
</div>

<TimelineChartCard
  title="Traffic Timeline"
  subtitle={modeSubtitles[chartMode]}
  items={timeline}
  modes={modeItems}
  activeMode={chartMode}
  onSelectMode={(next) => {
    chartMode = next;
  }}
  modeAriaLabel="Traffic chart series"
  chartAriaLabel="Traffic timeline chart"
  emptyDescription="No edge HTTP or mesh traffic metrics available for this window."
  {yMaxLabel}
  inspectLabelPrefix="Inspect traffic bucket"
  clearOnLeave={true}
>
  {#snippet readout(activePoint)}
    <span>{activePoint.requests_per_sec.toFixed(2)} req/s</span>
    <span>{activePoint.errors_per_sec.toFixed(2)} err/s</span>
    <span>lat {formatMs(activePoint.avg_latency_ms)}</span>
    <span>in {formatRateBytes(activePoint.ingress_bytes_per_sec)}</span>
    <span>out {formatRateBytes(activePoint.egress_bytes_per_sec)}</span>
    <span>mesh {formatRateBytes(activePoint.mesh_rx_bytes_per_sec)} / {formatRateBytes(activePoint.mesh_tx_bytes_per_sec)}</span>
  {/snippet}

  {#snippet series()}
    {#if chartMode === 'http_req'}
      {#each chartPoints as c (c.idx)}
        <rect x={c.x} y={c.reqY} width={c.barW} height={Math.max(c.reqH, 0)} rx="2" fill="var(--info-text)" opacity="0.7" />
        {#if c.errH > 0}
          <rect x={c.x} y={c.errY} width={c.barW} height={Math.max(c.errH, 2)} rx="2" fill="var(--danger-text)" />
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
  {/snippet}
</TimelineChartCard>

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
