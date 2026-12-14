<script lang="ts">
  import { api, relTime } from '../../lib/api';
  import type { DoctorCheckResult, DoctorReport } from '../../lib/chat/settingsTypes';
  import {
    callStatusBadgeVariant,
    formatMs,
    formatPct,
    formatTokens,
    formatUsd,
    healthBadgeVariant,
    type OpsDashboard,
    type TelemetryWindow,
  } from '../../lib/telemetry';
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
  import AlertBanner from '../ui/AlertBanner.svelte';
  import Card from '../ui/Card.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import FilterChips from '../ui/FilterChips.svelte';
  import OpsTrendsChart from './OpsTrendsChart.svelte';

  interface Props {
    dashboard: OpsDashboard;
    win: TelemetryWindow;
    onSelectWindow: (next: TelemetryWindow) => void;
  }

  let { dashboard, win, onSelectWindow }: Props = $props();

  const windowItems: readonly { id: TelemetryWindow; label: string }[] = [
    { id: '1h', label: '1h' },
    { id: '6h', label: '6h' },
    { id: '24h', label: '24h' },
    { id: '7d', label: '7d' },
    { id: '30d', label: '30d' },
  ];

  let doctorRunning = $state(false);
  let doctorError = $state('');
  let doctorChecks = $state<DoctorCheckResult[] | null>(null);

  const health = $derived(dashboard.health);

  const spendPct = $derived.by(() => {
    const cap = health.daily_soft_cap_usd || 0;

    if (cap <= 0) {
      return 0;
    }

    return Math.min(100, Math.max(0, (health.daily_spend_usd / cap) * 100));
  });

  const spendBarFill = $derived(
    spendPct >= 100 ? 'var(--danger-text)' : spendPct >= 80 ? 'var(--warn-text)' : 'var(--accent)'
  );

  const bannerVariant = $derived(
    health.status === 'unhealthy'
      ? ('danger' as const)
      : health.status === 'degraded'
        ? ('warn' as const)
        : ('ok' as const)
  );

  function doctorVariant(status: string) {
    if (status === 'pass' || status === 'ok') {
      return 'ok' satisfies BadgeVariant;
    }

    if (status === 'warn' || status === 'warning') {
      return 'warn' satisfies BadgeVariant;
    }

    return 'danger' satisfies BadgeVariant;
  }

  async function runDoctor() {
    doctorRunning = true;
    doctorError = '';

    try {
      const rep = await api<DoctorReport>('GET', '/v1/assistant/doctor');
      doctorChecks = Array.isArray(rep.checks) ? rep.checks : [];
    } catch (err) {
      doctorError = err instanceof Error ? err.message : String(err);
    } finally {
      doctorRunning = false;
    }
  }
</script>

<div class="mb-4 flex flex-wrap items-center justify-between gap-2">
  <span class="text-[12.5px] font-medium text-text-soft">Operational Window</span>
  <FilterChips
    items={windowItems}
    active={win}
    ariaLabel="Operational health window"
    onSelect={onSelectWindow}
  />
</div>

<AlertBanner variant={bannerVariant} className="mb-4">
  <div class="flex flex-wrap items-center justify-between gap-3">
    <div class="flex flex-wrap items-center gap-2">
      <Badge text={health.status} variant={healthBadgeVariant(health.status)} />
      <span class="text-[13px] font-semibold text-text">{health.summary}</span>
      {#if health.assistant_error}
        <span class="font-mono text-[12px] text-danger-text">{health.assistant_error}</span>
      {/if}
    </div>

    <div class="flex flex-wrap items-center gap-3 font-mono text-[12px] text-text-muted">
      <span>Daily Spend {formatUsd(health.daily_spend_usd)}</span>
      {#if health.daily_soft_cap_usd > 0}
        <span>Cap {formatUsd(health.daily_soft_cap_usd)} ({formatPct(spendPct)})</span>
      {/if}
      <span>Active Runs {health.active_runs}</span>
    </div>
  </div>

  {#if health.daily_soft_cap_usd > 0}
    <svg
      viewBox="0 0 100 4"
      preserveAspectRatio="none"
      class="mt-2 h-1.5 w-full overflow-hidden rounded-full bg-surface-alt"
      role="img"
      aria-label={`Daily spend cap usage ${formatPct(spendPct)}`}
    >
      <rect x="0" y="0" width={spendPct} height="4" rx="2" fill={spendBarFill} />
    </svg>
  {/if}
</AlertBanner>

<Section title="Subsystem Health" subtitle="Live status reported across assistant, nodes, storage, and background pipelines">
  {#if health.subsystems.length === 0}
    <EmptyState description="No subsystem health metrics recorded yet." />
  {:else}
    <div class="grid grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))] gap-3">
      {#each health.subsystems as sub (sub.name)}
        <Card>
          <div class="flex items-start justify-between gap-2">
            <strong class="text-[13.5px] font-semibold text-text">{sub.name}</strong>
            <Badge text={sub.status} variant={healthBadgeVariant(sub.status)} />
          </div>
          <p class="m-0 mt-1.5 text-[12.5px] text-text-muted">{sub.detail}</p>
          {#if sub.metric}
            <div class="mt-2 font-mono text-[11.5px] text-text-soft">{sub.metric}</div>
          {/if}
        </Card>
      {/each}
    </div>
  {/if}
</Section>

<OpsTrendsChart timeline={dashboard.timeline} />

<Section title="Assistant Doctor" subtitle="On-demand diagnostic checks across database, gateway, plugins, and config">
  {#snippet actions()}
    <button
      type="button"
      class="btn btn-sm"
      disabled={doctorRunning}
      onclick={() => void runDoctor()}
    >
      {doctorRunning ? 'Running…' : 'Run Doctor Checks'}
    </button>
  {/snippet}

  {#if doctorError}
    <AlertBanner variant="danger" className="mb-3">{doctorError}</AlertBanner>
  {/if}

  {#if doctorChecks === null}
    <EmptyState description="Click Run Doctor Checks to run live subsystem diagnostics." />
  {:else if doctorChecks.length === 0}
    <EmptyState description="Doctor completed with no checks returned." />
  {:else}
    <div class="grid grid-cols-[repeat(auto-fit,minmax(min(240px,100%),1fr))] gap-3">
      {#each doctorChecks as chk (chk.name)}
        <Card>
          <div class="flex items-center justify-between gap-2">
            <strong class="text-[13px] text-text">{chk.name}</strong>
            <Badge text={chk.status} variant={doctorVariant(chk.status)} />
          </div>
          {#if chk.detail}
            <p class="m-0 mt-1.5 text-[12px] text-text-muted">{chk.detail}</p>
          {/if}
        </Card>
      {/each}
    </div>
  {/if}
</Section>

<Section title="Recent Failed Calls" subtitle="Inference requests that failed, timed out, or were canceled in this window">
  {#if dashboard.failed_calls.length === 0}
    <EmptyState description="No failed inference calls recorded in this window." />
  {:else}
    <div class={TABLE_WRAP_CLS}>
      <table class={TABLE_CLS}>
        <thead class={THEAD_CLS}>
          <tr>
            <th class={TABLE_TH_CLS}>When</th>
            <th class={TABLE_TH_CLS}>Module / Stream</th>
            <th class={TABLE_TH_CLS}>Model</th>
            <th class={TABLE_TH_CLS}>Status</th>
            <th class={TABLE_TH_CLS}>Latency</th>
            <th class={TABLE_TH_CLS}>Tokens</th>
            <th class={TABLE_TH_CLS}>Error</th>
          </tr>
        </thead>
        <tbody class={TBODY_CLS}>
          {#each dashboard.failed_calls as call (`${call.created_at}-${call.module}-${call.stream}-${call.model}`)}
            <tr class={TABLE_TR_CLS}>
              <td class={`${TABLE_TD_CLS} font-mono text-[12px] whitespace-nowrap`}>
                {relTime(call.created_at)}
              </td>
              <td class={`${TABLE_TD_CLS} font-mono text-[12px]`}>
                {call.module}/{call.stream}
              </td>
              <td class={`${TABLE_TD_CLS} font-mono text-[12px]`}>{call.model}</td>
              <td class={TABLE_TD_CLS}>
                <Badge text={call.status} variant={callStatusBadgeVariant(call.status)} />
              </td>
              <td class={`${TABLE_TD_CLS} font-mono text-[12px] whitespace-nowrap`}>
                {formatMs(call.duration_ms)}
              </td>
              <td class={`${TABLE_TD_CLS} font-mono text-[12px] whitespace-nowrap`}>
                {formatTokens(call.prompt_tokens)}/{formatTokens(call.completion_tokens)}
              </td>
              <td class={`${TABLE_TD_CLS} max-w-[320px] truncate font-mono text-[12px] text-danger-text`}>
                {call.error_text || '—'}
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}
</Section>
