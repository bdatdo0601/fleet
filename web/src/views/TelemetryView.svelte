<script lang="ts">
  import { untrack } from 'svelte';
  import Badge from '../components/Badge.svelte';
  import ObservabilityStackCard from '../components/telemetry/ObservabilityStackCard.svelte';
  import AlertBanner from '../components/ui/AlertBanner.svelte';
  import Card from '../components/ui/Card.svelte';
  import EmptyState from '../components/ui/EmptyState.svelte';
  import { api } from '../lib/api';
  import type { DoctorCheckResult, DoctorReport } from '../lib/chat/settingsTypes';
  import type { ObservabilityStatus } from '../lib/observability';
  import { reconcileValue } from '../lib/reconcile';
  import { appStore } from '../lib/stores/app.svelte';
  import type { BadgeVariant, NavContext } from '../lib/types';

  interface MachineSampleResponse {
    ok: boolean;
    sampled?: string[];
    errors?: Record<string, string>;
  }

  interface Props {
    ctx?: Partial<NavContext>;
    embedded?: boolean;
  }

  let { ctx, embedded = false }: Props = $props();

  let obsStatus = $state<ObservabilityStatus | null>(null);
  let obsLoading = $state(false);
  let obsError = $state('');
  let reloadSeq = $state(0);

  let sampling = $state(false);
  let doctorRunning = $state(false);
  let doctorError = $state('');
  let doctorChecks = $state<DoctorCheckResult[] | null>(null);

  function doctorVariant(status: string) {
    let variant: BadgeVariant = 'neutral';

    if (status === 'ok') {
      variant = 'ok';
    } else if (status === 'warn') {
      variant = 'warn';
    } else if (status === 'fail' || status === 'error') {
      variant = 'danger';
    }

    return variant;
  }

  async function loadStatus(signal: AbortSignal) {
    const firstLoad = untrack(() => obsStatus === null);

    if (firstLoad) {
      obsLoading = true;
    }

    try {
      const res = await api<ObservabilityStatus>('GET', '/v1/telemetry/observability/status', undefined, {
        signal,
      });

      if (signal.aborted) {
        return;
      }

      obsStatus = reconcileValue(
        untrack(() => obsStatus),
        res
      );
      obsError = '';
    } catch (err) {
      if (signal.aborted || (err instanceof Error && err.name === 'AbortError')) {
        return;
      }

      obsError = err instanceof Error ? err.message : String(err);
    } finally {
      if (!signal.aborted) {
        obsLoading = false;
      }
    }
  }

  async function sampleMachinesNow() {
    sampling = true;

    try {
      const res = await api<MachineSampleResponse>('POST', '/v1/telemetry/machines/sample', {});
      const sampled = res.sampled ?? [];
      const errCount = Object.keys(res.errors ?? {}).length;

      const summary =
        errCount > 0
          ? `Sampled ${sampled.length} machine(s) with ${errCount} error(s)`
          : `Sampled ${sampled.length} machine(s)`;

      appStore.toast(summary, errCount > 0 ? 'error' : 'ok');
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), 'error');
    } finally {
      sampling = false;
    }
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

  $effect(() => {
    void reloadSeq;
    void appStore.refreshEpoch;

    if (!appStore.isAdmin) {
      return;
    }

    const controller = new AbortController();
    const externalSig = ctx?.signal;

    const onExternalAbort = () => {
      controller.abort();
    };

    if (externalSig) {
      if (externalSig.aborted) {
        controller.abort();

        return;
      }

      externalSig.addEventListener('abort', onExternalAbort, { once: true });
    }

    void loadStatus(controller.signal);

    return () => {
      controller.abort();
      externalSig?.removeEventListener('abort', onExternalAbort);
    };
  });
</script>

{#if !appStore.isAdmin}
  <EmptyState description="Admin privileges required to inspect observability." />
{:else}
  <header class="mb-4 flex flex-wrap items-center justify-between gap-x-3.5 gap-y-2.5 max-md:items-start">
    <div>
      {#if embedded}
        <h2 class="fn-heading m-0 text-[18px] font-bold">Observability</h2>
      {:else}
        <h1 class="fn-heading m-0 text-[20px] font-bold">Observability</h1>
      {/if}
      <p class="m-0 mt-0.5 text-[13px] text-text-soft">
        Host profiling, inference cost, call traces, operational health, and unified logs
      </p>
    </div>

    <div class="flex flex-wrap items-center gap-2">
      {#if obsStatus?.installed}
        <button
          type="button"
          class="btn btn-sm"
          disabled={sampling}
          onclick={() => void sampleMachinesNow()}
        >
          {sampling ? 'Sampling…' : 'Sample Machines Now'}
        </button>
      {/if}
      <button
        type="button"
        class="btn btn-sm"
        onclick={() => {
          reloadSeq += 1;
        }}
      >
        Refresh
      </button>
    </div>
  </header>

  {#if obsError && !obsStatus}
    <AlertBanner variant="danger" role="alert">
      Failed to load observability status: {obsError}
    </AlertBanner>
  {:else if obsLoading && !obsStatus}
    <EmptyState description="Loading observability status…" />
  {:else if obsStatus}
    {#if obsError}
      <AlertBanner variant="danger" role="alert" className="mb-3">
        Failed to refresh observability status: {obsError}
      </AlertBanner>
    {/if}

    {#if obsStatus.error}
      <AlertBanner variant="warn" className="mb-3">
        {obsStatus.error}
      </AlertBanner>
    {/if}

    <ObservabilityStackCard
      status={obsStatus}
      onChanged={() => {
        reloadSeq += 1;
      }}
    />

    <Card as="section" className="mt-4">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <div>
          <h2 class="m-0 text-[15px] font-bold text-text">Assistant &amp; Host Diagnostics</h2>
          <p class="m-0 mt-0.5 text-[12.5px] text-text-soft">
            Run on-demand connectivity, vault, sandbox, and runtime readiness checks.
          </p>
        </div>

        <button
          type="button"
          class="btn btn-sm"
          disabled={doctorRunning}
          onclick={() => void runDoctor()}
        >
          {doctorRunning ? 'Running…' : 'Run Doctor Checks'}
        </button>
      </div>

      {#if doctorError}
        <AlertBanner variant="danger" role="alert" className="mt-3">
          {doctorError}
        </AlertBanner>
      {/if}

      {#if doctorChecks !== null}
        {#if doctorChecks.length === 0}
          <div class="mt-3">
            <EmptyState description="Doctor reported no checks." />
          </div>
        {:else}
          <div class="mt-3 divide-y divide-border-subtle border-t border-border-subtle">
            {#each doctorChecks as chk (chk.name)}
              <div class="flex flex-wrap items-start justify-between gap-2 py-2.5">
                <div class="min-w-0 flex-1">
                  <div class="flex flex-wrap items-center gap-2">
                    <Badge text={chk.status} variant={doctorVariant(chk.status)} />
                    <strong class="text-[13px] text-text">{chk.name}</strong>
                  </div>
                  {#if chk.detail}
                    <p class="m-0 mt-1 text-[12.5px] text-text-muted">{chk.detail}</p>
                  {/if}
                  {#if chk.hint && chk.status !== 'ok'}
                    <p class="m-0 mt-0.5 text-[12px] text-text-soft">Hint: {chk.hint}</p>
                  {/if}
                </div>
              </div>
            {/each}
          </div>
        {/if}
      {/if}
    </Card>
  {/if}
{/if}
