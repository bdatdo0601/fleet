<script lang="ts">
  import { api, formatBytes } from '../../lib/api';
  import {
    formatCpuPct,
    formatUptime,
    type MachineInsight,
    type MachineSampleAction,
    type MachineTelemetryDashboard,
    type MachineWindow,
  } from '../../lib/machineTelemetry';
  import { appStore } from '../../lib/stores/app.svelte';
  import type { BadgeVariant } from '../../lib/types';
  import {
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
  import MachineProcessTable from './MachineProcessTable.svelte';
  import MachineTimelineChart from './MachineTimelineChart.svelte';

  interface Props {
    dashboard: MachineTelemetryDashboard;
    win: MachineWindow;
    selectedDevice: string;
    onSelectWindow: (next: MachineWindow) => void;
    onSelectDevice: (device: string) => void;
    onReload: () => void;
  }

  let {
    dashboard,
    win,
    selectedDevice,
    onSelectWindow,
    onSelectDevice,
    onReload,
  }: Props = $props();

  const windowItems: readonly { id: MachineWindow; label: string }[] = [
    { id: '1h', label: '1h' },
    { id: '6h', label: '6h' },
    { id: '24h', label: '24h' },
    { id: '7d', label: '7d' },
    { id: '30d', label: '30d' },
  ];

  let sampling = $state(false);

  const activeDevice = $derived(selectedDevice || dashboard.selected_device || 'all');

  const activeMachine = $derived.by(() => {
    if (dashboard.machines.length === 0) {
      return null;
    }

    const found = dashboard.machines.find((m) => m.device === activeDevice);

    return found || dashboard.machines[0];
  });

  const sum = $derived(dashboard.summary);

  function insightVariant(severity: MachineInsight['severity']) {
    if (severity === 'danger') {
      return 'danger' satisfies BadgeVariant;
    }

    if (severity === 'warn') {
      return 'warn' satisfies BadgeVariant;
    }

    return 'info' satisfies BadgeVariant;
  }

  async function sampleMachinesNow() {
    sampling = true;

    try {
      const res = await api<MachineSampleAction>('POST', '/v1/telemetry/machines/sample', {});
      const sampled = res.sampled ?? [];
      const errCount = Object.keys(res.errors ?? {}).length;

      const summary =
        errCount > 0
          ? `Sampled ${sampled.length} machine(s) with ${errCount} error(s)`
          : `Sampled ${sampled.length} machine(s)`;

      appStore.toast(summary, errCount > 0 ? 'error' : 'ok');
      onReload();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), 'error');
    } finally {
      sampling = false;
    }
  }
</script>

<Card as="section" className="mb-4">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <FilterChips items={windowItems} active={win} ariaLabel="Machine window" onSelect={onSelectWindow} />
    <div class="flex flex-wrap items-center gap-2">
      <button type="button" class="btn btn-sm" disabled={sampling} onclick={() => void sampleMachinesNow()}>
        {sampling ? 'Sampling…' : 'Sample Machines Now'}
      </button>
    </div>
  </div>
</Card>

<div class="mb-4 grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3">
  <Card className="border-l-[3px] border-l-info-text">
    <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">Reporting Hosts</div>
    <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] tabular-nums text-text">
      {sum.reporting_count} / {sum.machine_count}
    </div>
    <div class="mt-2 text-[11.5px] tabular-nums text-text-soft">
      {sum.online_count} online · {sum.total_fleet_binaries} binaries
    </div>
  </Card>

  <Card>
    <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">Fleet RSS Footprint</div>
    <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] tabular-nums text-text">
      {formatBytes(sum.total_fleet_rss_bytes)}
    </div>
    <div class="mt-2 text-[11.5px] tabular-nums text-text-soft">
      avg {formatCpuPct(sum.avg_fleet_cpu_host_pct)} host CPU
      {#if sum.hottest_mem_device}
        · top {sum.hottest_mem_device}
      {/if}
    </div>
  </Card>

  <Card>
    <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">Browser RSS Footprint</div>
    <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] tabular-nums text-text">
      {formatBytes(sum.total_browser_rss_bytes)}
    </div>
    <div class="mt-2 text-[11.5px] tabular-nums text-text-soft">
      {sum.total_browser_processes} browser process(es)
    </div>
  </Card>

  <Card className={sum.total_orphan_processes > 0 ? 'border-l-[3px] border-l-danger-text' : 'border-l-[3px] border-l-ok-text'}>
    <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">Fleet Processes &amp; Orphans</div>
    <div class="mt-1 flex items-center gap-2">
      <span class="font-mono text-[24px] font-bold tracking-[-0.02em] tabular-nums text-text">{sum.total_fleet_processes}</span>
      {#if sum.total_orphan_processes > 0}
        <Badge text={`${sum.total_orphan_processes} orphan`} variant="danger" />
      {:else}
        <Badge text="0 orphan" variant="ok" />
      {/if}
    </div>
    <div class="mt-2 text-[11.5px] tabular-nums text-text-soft">
      {#if sum.hottest_cpu_device}
        hottest CPU {sum.hottest_cpu_device}
      {:else}
        total core CPU {formatCpuPct(sum.total_fleet_cpu_pct)}
      {/if}
    </div>
  </Card>
</div>

{#if dashboard.insights.length > 0}
  <Section title="Resource &amp; Process Insights" subtitle="Orphaned processes, CPU spikes, memory pressure, and disk alerts">
    <div class="grid grid-cols-[repeat(auto-fit,minmax(min(280px,100%),1fr))] gap-2.5">
      {#each dashboard.insights as ins (`${ins.device}:${ins.category}:${ins.title}`)}
        <Card>
          <div class="mb-1 flex flex-wrap items-center justify-between gap-2">
            <div class="flex flex-wrap items-center gap-1.5">
              <Badge text={ins.category} variant={insightVariant(ins.severity)} />
              <span class="text-[13px] font-semibold text-text">{ins.title}</span>
            </div>
            <button type="button" class="btn btn-sm" onclick={() => onSelectDevice(ins.device)}>
              Inspect
            </button>
          </div>
          <p class="m-0 text-[12px] text-text-soft">{ins.detail}</p>
        </Card>
      {/each}
    </div>
  </Section>
{/if}

<Section title="Machines" subtitle="Select a machine to inspect its timeline, process table, and Go runtime">
  {#if dashboard.machines.length === 0}
    <EmptyState description="No machines registered in this fleet yet." />
  {:else}
    <div class={TABLE_WRAP_CLS}>
      <table class={TABLE_CLS}>
        <thead class={THEAD_CLS}>
          <tr>
            <th class={TABLE_TH_CLS}>Device</th>
            <th class={TABLE_TH_CLS}>Status</th>
            <th class={TABLE_TH_CLS}>Host / Fleet CPU</th>
            <th class={TABLE_TH_CLS}>RAM / Swap</th>
            <th class={TABLE_TH_CLS}>Fleet / Browser RSS</th>
            <th class={TABLE_TH_CLS}>Disk / Load / Uptime</th>
            <th class={TABLE_TH_CLS}>Processes</th>
          </tr>
        </thead>
        <tbody class={TBODY_CLS}>
          {#each dashboard.machines as m (m.device)}
            {@const lat = m.latest}
            {@const isSelected = activeMachine?.device === m.device}
            <tr class={isSelected ? `${TABLE_TR_CLS} bg-accent-soft/20` : TABLE_TR_CLS}>
              <td data-label="Device" class={TABLE_TD_CLS}>
                <button
                  type="button"
                  class="cursor-pointer border-0 bg-transparent p-0 text-left font-mono font-semibold text-accent-text hover:underline"
                  onclick={() => onSelectDevice(m.device)}
                >
                  {m.device}
                </button>
                <div class="mt-0.5 flex flex-wrap items-center gap-1 text-[11px] text-text-soft max-md:justify-end">
                  <Badge text={m.kind} variant={m.kind === 'lighthouse' ? 'info' : 'neutral'} />
                  {#if lat}
                    <span>{lat.os}/{lat.arch}{lat.model ? ` · ${lat.model}` : ''}</span>
                  {/if}
                </div>
              </td>
              <td data-label="Status" class={TABLE_TD_CLS}>
                <Badge text={m.online ? 'online' : 'offline'} variant={m.online ? 'ok' : 'neutral'} />
              </td>
              <td data-label="CPU" class={TABLE_TD_CLS}>
                {#if lat}
                  <div class="font-mono">{formatCpuPct(lat.host_cpu_pct)} host · {formatCpuPct(lat.fleet_cpu_host_pct)} fleet</div>
                  <div class="text-[11px] text-text-soft">
                    {lat.cpu_cores} cores · peak {formatCpuPct(m.window.peak_host_cpu_pct)}
                  </div>
                {:else}
                  <span class="text-text-soft">—</span>
                {/if}
              </td>
              <td data-label="RAM" class={TABLE_TD_CLS}>
                {#if lat}
                  <div class="font-mono">{formatCpuPct(lat.mem_used_pct)} ({formatBytes(lat.mem_used_bytes)})</div>
                  <div class="text-[11px] text-text-soft">
                    swap {formatBytes(lat.swap_used_bytes)} · peak {formatCpuPct(m.window.peak_mem_used_pct)}
                  </div>
                {:else}
                  <span class="text-text-soft">—</span>
                {/if}
              </td>
              <td data-label="Fleet RSS" class={TABLE_TD_CLS}>
                {#if lat}
                  <div class="font-mono">{formatBytes(lat.fleet_rss_bytes)} ({formatCpuPct(lat.fleet_mem_pct)})</div>
                  <div class="text-[11px] text-text-soft">browser {formatBytes(lat.browser_rss_bytes)}</div>
                {:else}
                  <span class="text-text-soft">—</span>
                {/if}
              </td>
              <td data-label="Disk / Uptime" class={TABLE_TD_CLS}>
                {#if lat}
                  <div class="font-mono">{formatCpuPct(lat.disk_used_pct)} disk · load {lat.load_1.toFixed(2)}</div>
                  <div class="text-[11px] text-text-soft">up {formatUptime(lat.uptime_seconds)}</div>
                {:else}
                  <span class="text-text-soft">—</span>
                {/if}
              </td>
              <td data-label="Processes" class={TABLE_TD_CLS}>
                {#if lat}
                  <div class="font-mono">{lat.fleet_process_count} fleet / {lat.total_processes} total</div>
                  <div class="text-[11px] text-text-soft">
                    {lat.fleet_binary_count} bin · {lat.browser_process_count} browser
                    {#if lat.orphan_count > 0}
                      · <span class="text-danger-text">{lat.orphan_count} orphan</span>
                    {/if}
                  </div>
                {:else}
                  <span class="text-text-soft">—</span>
                {/if}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}
</Section>

<MachineTimelineChart timeline={dashboard.timeline} deviceLabel={activeMachine?.device || 'all'} />

{#if activeMachine}
  <MachineProcessTable
    machine={activeMachine}
    roleSeries={dashboard.role_series}
    orphanLogs={dashboard.orphan_logs}
  />
{/if}
