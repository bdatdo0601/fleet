<script lang="ts">
  import { formatBytes, relTime } from '../../lib/api';
  import {
    categoryBadgeVariant,
    formatCpuPct,
    formatUptime,
    type MachineRoleSeries,
    type MachineSummary,
    type OrphanLogEntry,
  } from '../../lib/machineTelemetry';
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
  import KeyValueList, { type KeyValueItem } from '../ui/KeyValueList.svelte';

  interface Props {
    machine: MachineSummary;
    roleSeries?: MachineRoleSeries[];
    orphanLogs?: OrphanLogEntry[];
  }

  let { machine, roleSeries = [], orphanLogs = [] }: Props = $props();

  let roleFilter = $state('all');

  const latest = $derived(machine.latest);
  const allProcs = $derived(latest?.fleet_processes || []);

  const roleChipItems = $derived.by(() => {
    const items = [{ id: 'all', label: `All (${allProcs.length})` }];

    for (const rb of machine.role_breakdown) {
      items.push({ id: rb.category, label: `${rb.category} (${rb.count})` });
    }

    return items;
  });

  $effect(() => {
    const valid = roleChipItems.some((item) => item.id === roleFilter);

    if (!valid) {
      roleFilter = 'all';
    }
  });

  const filteredProcs = $derived(
    roleFilter === 'all' ? allProcs : allProcs.filter((p) => p.category === roleFilter)
  );

  const runtimeItems = $derived.by(() => {
    const rt = latest?.go_runtime;

    if (!rt) {
      return [] satisfies KeyValueItem[];
    }

    return [
      { label: 'Daemon', value: rt.daemon, mono: true },
      { label: 'PID', value: String(rt.pid), mono: true },
      { label: 'Goroutines', value: String(rt.goroutines), mono: true },
      { label: 'Heap Alloc', value: formatBytes(rt.heap_alloc_bytes), mono: true },
      { label: 'Heap In-Use', value: formatBytes(rt.heap_inuse_bytes), mono: true },
      { label: 'Go Sys', value: formatBytes(rt.sys_bytes), mono: true },
      { label: 'GC Cycles', value: String(rt.num_gc), mono: true },
      { label: 'Daemon Uptime', value: formatUptime(rt.uptime_seconds), mono: true },
    ] satisfies KeyValueItem[];
  });
</script>

<div class="flex flex-col gap-4">
  <Section
    title={`Fleet Processes · ${machine.device}`}
    subtitle="Live per-PID processes by Fleet role, MCP bridge, mesh relay, and shared Chrome"
  >
    {#if !latest}
      <EmptyState description={`No live process sample received for ${machine.device} yet.`} />
    {:else if allProcs.length === 0}
      <EmptyState description={`Click "Sample Machines Now" or wait for the next heartbeat for per-PID process details on ${machine.device}.`} />
    {:else}
      <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
        <FilterChips
          items={roleChipItems}
          active={roleFilter}
          ariaLabel="Filter processes by category"
          onSelect={(next) => {
            roleFilter = next;
          }}
        />
        <span class="font-mono text-[12px] text-text-soft">
          {latest.fleet_binary_count} fleet binary · {latest.fleet_process_count} core/mesh · {latest.browser_process_count} browser
        </span>
      </div>

      <div class={TABLE_WRAP_CLS}>
        <table class={TABLE_CLS}>
          <thead class={THEAD_CLS}>
            <tr>
              <th class={TABLE_TH_CLS}>Role</th>
              <th class={TABLE_TH_CLS}>Category</th>
              <th class={TABLE_TH_CLS}>PID</th>
              <th class={TABLE_TH_CLS}>User</th>
              <th class={TABLE_TH_CLS}>CPU (Core)</th>
              <th class={TABLE_TH_CLS}>RSS</th>
              <th class={TABLE_TH_CLS}>Uptime</th>
              <th class={TABLE_TH_CLS}>Command</th>
            </tr>
          </thead>
          <tbody class={TBODY_CLS}>
            {#each filteredProcs as proc (proc.pid)}
              <tr class={TABLE_TR_CLS}>
                <td data-label="Role" class={TABLE_TD_CLS}>
                  <span class="font-mono font-semibold text-text">{proc.role}</span>
                </td>
                <td data-label="Category" class={TABLE_TD_CLS}>
                  <div class="flex flex-wrap items-center gap-1 max-md:justify-end">
                    <Badge text={proc.category} variant={categoryBadgeVariant(proc.category)} />
                    {#if !proc.expected}
                      <Badge text="unexpected" variant="danger" />
                    {/if}
                  </div>
                </td>
                <td data-label="PID" class={`${TABLE_TD_CLS} font-mono`}>{proc.pid}</td>
                <td data-label="User" class={`${TABLE_TD_CLS} font-mono text-text-muted`}>{proc.user}</td>
                <td data-label="CPU (Core)" class={`${TABLE_TD_CLS} font-mono`}>{formatCpuPct(proc.cpu_pct)}</td>
                <td data-label="RSS" class={`${TABLE_TD_CLS} font-mono`}>{formatBytes(proc.rss_bytes)}</td>
                <td data-label="Uptime" class={`${TABLE_TD_CLS} font-mono text-text-soft`}>{proc.elapsed || '—'}</td>
                <td data-label="Command" class={`${TABLE_TD_CLS} font-mono text-[11.5px] text-text-muted wrap-anywhere`}>
                  {proc.summary}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    {/if}
  </Section>

  {#if roleSeries.length > 0}
    <Section title="Fleet Process Roles (VictoriaMetrics)" subtitle="Aggregated RSS, CPU %, and instance count per role">
      <div class={TABLE_WRAP_CLS}>
        <table class={TABLE_CLS}>
          <thead class={THEAD_CLS}>
            <tr>
              <th class={TABLE_TH_CLS}>Device</th>
              <th class={TABLE_TH_CLS}>Role</th>
              <th class={TABLE_TH_CLS}>Category</th>
              <th class={TABLE_TH_CLS}>Count</th>
              <th class={TABLE_TH_CLS}>CPU (Core)</th>
              <th class={TABLE_TH_CLS}>RSS</th>
            </tr>
          </thead>
          <tbody class={TBODY_CLS}>
            {#each roleSeries as rs (`${rs.device}:${rs.role}:${rs.category}`)}
              <tr class={TABLE_TR_CLS}>
                <td data-label="Device" class={`${TABLE_TD_CLS} font-mono`}>{rs.device}</td>
                <td data-label="Role" class={`${TABLE_TD_CLS} font-mono font-semibold`}>{rs.role}</td>
                <td data-label="Category" class={TABLE_TD_CLS}>
                  <Badge text={rs.category} variant={categoryBadgeVariant(rs.category)} />
                </td>
                <td data-label="Count" class={`${TABLE_TD_CLS} font-mono`}>{rs.count}</td>
                <td data-label="CPU (Core)" class={`${TABLE_TD_CLS} font-mono`}>{formatCpuPct(rs.cpu_pct)}</td>
                <td data-label="RSS" class={`${TABLE_TD_CLS} font-mono`}>{formatBytes(rs.rss_bytes)}</td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    </Section>
  {/if}

  {#if latest}
    <div class="grid grid-cols-[repeat(auto-fit,minmax(min(320px,100%),1fr))] gap-4">
      {#if runtimeItems.length > 0}
        <Section title="Daemon Go Runtime" subtitle={`Live runtime counters from ${latest.collector}`}>
          <Card>
            <KeyValueList items={runtimeItems} />
          </Card>
        </Section>
      {/if}

      <Section title="Top Host Processes" subtitle="Top non-Fleet processes by RSS for host context">
        {#if latest.top_host_processes.length === 0}
          <EmptyState description="Click Sample Machines Now to capture non-Fleet host processes." />
        {:else}
          <div class={TABLE_WRAP_CLS}>
            <table class={TABLE_CLS}>
              <thead class={THEAD_CLS}>
                <tr>
                  <th class={TABLE_TH_CLS}>Process</th>
                  <th class={TABLE_TH_CLS}>PID</th>
                  <th class={TABLE_TH_CLS}>User</th>
                  <th class={TABLE_TH_CLS}>CPU</th>
                  <th class={TABLE_TH_CLS}>RSS</th>
                </tr>
              </thead>
              <tbody class={TBODY_CLS}>
                {#each latest.top_host_processes as hp (hp.pid)}
                  <tr class={TABLE_TR_CLS}>
                    <td data-label="Process" class={`${TABLE_TD_CLS} font-mono font-medium`}>{hp.name}</td>
                    <td data-label="PID" class={`${TABLE_TD_CLS} font-mono`}>{hp.pid}</td>
                    <td data-label="User" class={`${TABLE_TD_CLS} font-mono text-text-muted`}>{hp.user}</td>
                    <td data-label="CPU" class={`${TABLE_TD_CLS} font-mono`}>{formatCpuPct(hp.cpu_pct)}</td>
                    <td data-label="RSS" class={`${TABLE_TD_CLS} font-mono`}>{formatBytes(hp.rss_bytes)}</td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
        {/if}
      </Section>
    </div>
  {/if}

  {#if orphanLogs.length > 0}
    <Section title="Orphan Process Alerts" subtitle="Unexpected temp/test Fleet binaries recorded in VictoriaLogs">
      <div class="flex flex-col gap-2">
        {#each orphanLogs as ol, i (`${ol.time}:${ol.device}:${i}`)}
          <Card>
            <div class="flex flex-wrap items-center justify-between gap-2 text-[12px]">
              <Badge text={ol.device || 'host'} variant="warn" />
              <span class="font-mono text-text-soft">{relTime(ol.time)}</span>
            </div>
            <p class="m-0 mt-1 font-mono text-[12px] text-text-muted">{ol.message}</p>
          </Card>
        {/each}
      </div>
    </Section>
  {/if}
</div>
