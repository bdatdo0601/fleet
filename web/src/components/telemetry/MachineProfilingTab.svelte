<script lang="ts">
  import { untrack } from 'svelte';
  import { api, formatBytes, relTime } from '../../lib/api';
  import {
    formatCpuPct,
    formatUptime,
    type MachineInsight,
    type MachineSampleResponse,
    type MachineTelemetryDashboard,
    type MachineWindow,
    usageBarColor,
  } from '../../lib/machineTelemetry';
  import type { ObservabilityStatus } from '../../lib/observability';
  import { reconcileValue } from '../../lib/reconcile';
  import { appStore } from '../../lib/stores/app.svelte';
  import type { BadgeVariant, NavContext } from '../../lib/types';
  import { SELECT_CLS } from '../../lib/uiClasses';
  import Badge from '../Badge.svelte';
  import Section from '../Section.svelte';
  import AlertBanner from '../ui/AlertBanner.svelte';
  import Card from '../ui/Card.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import FilterChips from '../ui/FilterChips.svelte';
  import MachineProcessTable from './MachineProcessTable.svelte';
  import MachineTimelineChart from './MachineTimelineChart.svelte';
  import ObservabilityStackCard from './ObservabilityStackCard.svelte';

  interface Props {
    ctx?: Partial<NavContext>;
    reloadSeq?: number;
  }

  let { ctx, reloadSeq = 0 }: Props = $props();

  const windowItems: readonly { id: MachineWindow; label: string }[] = [
    { id: '1h', label: '1h' },
    { id: '6h', label: '6h' },
    { id: '24h', label: '24h' },
    { id: '7d', label: '7d' },
  ];

  let win = $state<MachineWindow>('24h');
  let selectedDevice = $state('');
  let localReloadSeq = $state(0);
  let sampling = $state(false);
  let loading = $state(true);
  let loadError = $state('');
  let obsStatus = $state<ObservabilityStatus | null>(null);
  let dashboard = $state<MachineTelemetryDashboard | null>(null);

  function insightVariant(severity: MachineInsight['severity']) {
    if (severity === 'danger') {
      return 'danger' satisfies BadgeVariant;
    }

    if (severity === 'warn') {
      return 'warn' satisfies BadgeVariant;
    }

    return 'info' satisfies BadgeVariant;
  }

  const activeMachine = $derived.by(() => {
    const machines = dashboard?.machines || [];

    if (machines.length === 0) {
      return null;
    }

    const target = selectedDevice || dashboard?.selected_device || '';

    for (const m of machines) {
      if (m.device === target) {
        return m;
      }
    }

    return machines[0];
  });

  async function sampleNow() {
    sampling = true;

    try {
      const res = await api<MachineSampleResponse>('POST', '/v1/telemetry/machines/sample', {});
      const count = res.sampled.length;
      const errKeys = Object.keys(res.errors || {});

      if (errKeys.length > 0) {
        appStore.toast(`Sampled ${count} machine(s); ${errKeys.length} failed`, 'warn');
      } else {
        appStore.toast(`Sampled ${count} machine(s)`, 'ok');
      }

      localReloadSeq += 1;
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), 'error');
    } finally {
      sampling = false;
    }
  }

  async function loadProfilingData(ac: AbortController, queryString: string) {
    try {
      const obsRes = await api<ObservabilityStatus>(
        'GET',
        '/v1/telemetry/observability/status',
        undefined,
        { signal: ac.signal }
      );

      if (ac.signal.aborted) {
        return;
      }

      obsStatus = obsRes;

      if (!obsRes.installed) {
        dashboard = null;
        loading = false;

        return;
      }

      const res = await api<MachineTelemetryDashboard>(
        'GET',
        `/v1/telemetry/machines?${queryString}`,
        undefined,
        { signal: ac.signal }
      );

      if (ac.signal.aborted) {
        return;
      }

      dashboard = dashboard ? reconcileValue(dashboard, res) : res;
      loading = false;
    } catch (err) {
      if ((err instanceof Error && err.name === 'AbortError') || ac.signal.aborted) {
        return;
      }

      loadError = err instanceof Error ? err.message : String(err);
      loading = false;
    }
  }

  $effect(() => {
    const admin = appStore.isAdmin;
    const curWin = win;
    const curDev = selectedDevice;
    const _seq = reloadSeq + localReloadSeq;
    const _epoch = appStore.routeEpoch;
    const _refresh = appStore.refreshEpoch;
    void _seq;
    void _epoch;
    void _refresh;

    if (!admin) {
      loading = false;

      return;
    }

    const ac = new AbortController();
    const externalSig = ctx?.signal;
    const onExternalAbort = () => ac.abort();

    if (externalSig) {
      if (externalSig.aborted) {
        ac.abort();

        return;
      }

      externalSig.addEventListener('abort', onExternalAbort, { once: true });
    }

    const qs = new URLSearchParams();
    qs.set('window', curWin);

    if (curDev) {
      qs.set('device', curDev);
    }

    loading = untrack(() => !(dashboard || obsStatus));
    loadError = '';

    void loadProfilingData(ac, qs.toString());

    return () => {
      ac.abort();
      externalSig?.removeEventListener('abort', onExternalAbort);
    };
  });
</script>

{#if loadError && !dashboard && !obsStatus}
  <AlertBanner variant="danger" role="alert">Failed to load machine profiling: {loadError}</AlertBanner>
{:else if loading && !dashboard && !obsStatus}
  <EmptyState description="Loading observability status…" />
{:else if obsStatus && !obsStatus.installed}
  <ObservabilityStackCard
    status={obsStatus}
    onChanged={() => {
      localReloadSeq += 1;
    }}
  />
{:else}
  {#if obsStatus}
    <ObservabilityStackCard
      status={obsStatus}
      onChanged={() => {
        localReloadSeq += 1;
      }}
    />
  {/if}

  <Card as="section" className="mb-4">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div class="flex flex-wrap items-center gap-2">
      <FilterChips
        items={windowItems}
        active={win}
        ariaLabel="Machine profiling window"
        onSelect={(next) => {
          win = next;
        }}
      />

      {#if (dashboard?.machines || []).length > 0}
        <select
          aria-label="Inspect machine"
          class={SELECT_CLS}
          value={selectedDevice || dashboard?.selected_device || ''}
          onchange={(ev) => {
            selectedDevice = ev.currentTarget.value;
          }}
        >
          {#each dashboard?.machines || [] as m (m.device)}
            <option value={m.device}>{m.device}</option>
          {/each}
        </select>
      {/if}
    </div>

    <div class="flex flex-wrap items-center gap-2">
      {#if dashboard?.generated_at}
        <span class="font-mono text-[12px] text-text-soft">
          updated {relTime(dashboard.generated_at)}
        </span>
      {/if}
      <button
        type="button"
        class="btn btn-sm btn-primary"
        disabled={sampling}
        onclick={() => void sampleNow()}
      >
        {sampling ? 'Sampling…' : 'Sample Now'}
      </button>
    </div>
  </div>
</Card>

  {#if loadError && !dashboard}
    <AlertBanner variant="danger" role="alert">Failed to load machine profiling: {loadError}</AlertBanner>
  {:else if loading && !dashboard}
    <EmptyState description="Loading machine profiling…" />
  {:else if dashboard}
  {#if loadError}
    <AlertBanner variant="danger" className="mb-4" role="alert">
      Failed to refresh machine profiling: {loadError}
    </AlertBanner>
  {/if}

  {@const sum = dashboard.summary}

  <div class="mb-4 grid grid-cols-[repeat(auto-fit,minmax(min(210px,100%),1fr))] gap-3">
    <Card>
      <div class="text-[12px] font-medium text-text-soft">Fleet CPU Intensity</div>
      <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] text-text">
        {formatCpuPct(sum.total_fleet_cpu_pct)}
      </div>
      <div class="mt-2 text-[11.5px] text-text-soft">
        avg {formatCpuPct(sum.avg_fleet_cpu_host_pct)} of host capacity
        {#if sum.hottest_cpu_device}
          · top {sum.hottest_cpu_device}
        {/if}
      </div>
    </Card>

    <Card>
      <div class="text-[12px] font-medium text-text-soft">Fleet Memory (Core)</div>
      <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] text-text">
        {formatBytes(sum.total_fleet_rss_bytes)}
      </div>
      <div class="mt-2 text-[11.5px] text-text-soft">
        shared Chrome {formatBytes(sum.total_browser_rss_bytes)}
      </div>
    </Card>

    <Card>
      <div class="text-[12px] font-medium text-text-soft">Fleet Processes</div>
      <div class="mt-1 flex items-center gap-2 font-mono text-[24px] font-bold tracking-[-0.02em] text-text">
        <span>{sum.total_fleet_binaries}</span>
        {#if sum.total_orphan_processes > 0}
          <Badge text={`${sum.total_orphan_processes} orphan`} variant="danger" />
        {/if}
      </div>
      <div class="mt-2 text-[11.5px] text-text-soft">
        {sum.total_fleet_processes} core/mesh · {sum.total_browser_processes} browser
      </div>
    </Card>

    <Card>
      <div class="text-[12px] font-medium text-text-soft">Machines</div>
      <div class="mt-1 font-mono text-[24px] font-bold tracking-[-0.02em] text-text">
        {sum.reporting_count} / {sum.machine_count}
      </div>
      <div class="mt-2 text-[11.5px] text-text-soft">
        {sum.online_count} online · window {dashboard.window}
      </div>
    </Card>
  </div>

  {#if dashboard.insights.length > 0}
    <Section title="Resource &amp; Process Insights" subtitle="Orphaned processes, CPU spikes, memory pressure, and disk alerts">
      <div class="grid grid-cols-[repeat(auto-fit,minmax(min(300px,100%),1fr))] gap-2.5">
        {#each dashboard.insights as ins (`${ins.device}:${ins.category}:${ins.title}`)}
          <Card>
            <div class="mb-1 flex flex-wrap items-center justify-between gap-2">
              <div class="flex flex-wrap items-center gap-1.5">
                <Badge text={ins.category} variant={insightVariant(ins.severity)} />
                <span class="font-mono text-[11.5px] text-text-soft">{ins.device}</span>
                <span class="text-[13px] font-semibold text-text">{ins.title}</span>
              </div>
              <button
                type="button"
                class="btn btn-sm"
                onclick={() => {
                  selectedDevice = ins.device;
                }}
              >
                Inspect
              </button>
            </div>
            <p class="m-0 text-[12px] text-text-soft">{ins.detail}</p>
          </Card>
        {/each}
      </div>
    </Section>
  {/if}

  <Section title="Machines" subtitle="Click a machine to inspect its timeline and Fleet process table">
    {#if dashboard.machines.length === 0}
      <EmptyState description="No machines registered in this fleet." />
    {:else}
      <div class="grid grid-cols-[repeat(auto-fit,minmax(min(280px,100%),1fr))] gap-3">
        {#each dashboard.machines as m (m.device)}
          {@const isSelected = activeMachine?.device === m.device}
          {@const s = m.latest}
          <button
            type="button"
            aria-pressed={isSelected ? 'true' : 'false'}
            class={`min-w-0 cursor-pointer rounded-[12px] border px-4 py-3.5 text-left transition-colors ${isSelected ? 'border-accent bg-accent-soft/25 shadow-card' : 'border-border-subtle bg-surface shadow-card hover:border-border-strong'}`}
            onclick={() => {
              selectedDevice = m.device;
            }}
          >
            <div class="mb-2 flex flex-wrap items-center justify-between gap-2">
              <div class="min-w-0">
                <div class="flex flex-wrap items-center gap-1.5">
                  <span class="font-mono text-[14px] font-bold text-text">{m.device}</span>
                  <Badge text={m.kind} variant={m.kind === 'lighthouse' ? 'info' : 'neutral'} />
                </div>
                {#if s}
                  <div class="mt-0.5 truncate text-[11.5px] text-text-soft">
                    {s.model || `${s.os}/${s.arch}`} · {s.cpu_cores} cores · up {formatUptime(s.uptime_seconds)}
                  </div>
                {/if}
              </div>
              <Badge text={m.online ? 'online' : 'offline'} variant={m.online ? 'ok' : 'neutral'} />
            </div>

            {#if s}
              <div class="flex flex-col gap-2 text-[12px]">
                <div>
                  <div class="mb-0.5 flex justify-between font-mono">
                    <span class="text-text-soft">Host CPU</span>
                    <span class="text-text">
                      {formatCpuPct(s.host_cpu_pct)} · Fleet {formatCpuPct(s.fleet_cpu_host_pct)}
                    </span>
                  </div>
                  <svg viewBox="0 0 100 6" class="h-1.5 w-full rounded-full bg-surface-alt" aria-hidden="true">
                    <rect
                      x="0"
                      y="0"
                      width={Math.min(100, Math.max(0, Math.round(s.host_cpu_pct)))}
                      height="6"
                      rx="3"
                      fill={usageBarColor(s.host_cpu_pct)}
                    />
                  </svg>
                </div>

                <div>
                  <div class="mb-0.5 flex justify-between font-mono">
                    <span class="text-text-soft">Host RAM</span>
                    <span class="text-text">
                      {formatBytes(s.mem_used_bytes)} / {formatBytes(s.mem_total_bytes)} ({formatCpuPct(s.mem_used_pct)})
                    </span>
                  </div>
                  <svg viewBox="0 0 100 6" class="h-1.5 w-full rounded-full bg-surface-alt" aria-hidden="true">
                    <rect
                      x="0"
                      y="0"
                      width={Math.min(100, Math.max(0, Math.round(s.mem_used_pct)))}
                      height="6"
                      rx="3"
                      fill={usageBarColor(s.mem_used_pct)}
                    />
                  </svg>
                </div>

                <div class="flex flex-wrap items-center justify-between gap-2 border-t border-border-subtle pt-1.5 font-mono text-[11.5px] text-text-soft">
                  <span>Fleet {formatBytes(s.fleet_rss_bytes)} · {s.fleet_binary_count} bins</span>
                  <span>Load {s.load_1.toFixed(2)} · Disk {formatCpuPct(s.disk_used_pct)}</span>
                </div>
                <div class="flex flex-wrap items-center justify-between gap-2 font-mono text-[11px] text-text-soft">
                  <span>Chrome {formatBytes(s.browser_rss_bytes)}</span>
                  <span>{relTime(s.sampled_at)}</span>
                </div>
              </div>
            {:else}
              <p class="m-0 text-[12px] text-text-soft">Waiting for first node heartbeat or manual sample.</p>
            {/if}
          </button>
        {/each}
      </div>
    {/if}
  </Section>

  {#if activeMachine}
    <MachineTimelineChart timeline={dashboard.timeline} deviceLabel={activeMachine.device} />
    <MachineProcessTable machine={activeMachine} />
  {/if}
  {/if}
{/if}
