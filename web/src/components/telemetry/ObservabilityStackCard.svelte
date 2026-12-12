<script lang="ts">
  import { api, formatBytes, relTime } from '../../lib/api';
  import type { ObservabilityStatus, PersesStopResponse } from '../../lib/observability';
  import { appStore } from '../../lib/stores/app.svelte';
  import Badge from '../Badge.svelte';
  import Card from '../ui/Card.svelte';

  interface Props {
    status: ObservabilityStatus;
    onChanged?: () => void;
  }

  let { status, onChanged }: Props = $props();

  let installing = $state(false);
  let stopping = $state(false);

  async function installObservability() {
    installing = true;

    try {
      await api('POST', '/v1/plugins/install', { target: 'observability' });
      appStore.toast('Installed observability plugin (VictoriaMetrics + VictoriaLogs + Perses)', 'ok');
      onChanged?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), 'error');
    } finally {
      installing = false;
    }
  }

  async function sleepPerses() {
    stopping = true;

    try {
      await api<PersesStopResponse>('POST', '/v1/telemetry/observability/perses/stop', {});
      appStore.toast('Stopped Perses idle UI process', 'ok');
      onChanged?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), 'error');
    } finally {
      stopping = false;
    }
  }
</script>

{#if !status.installed}
  <Card as="section" className="mb-4">
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div class="max-w-2xl">
        <div class="mb-1 flex flex-wrap items-center gap-2">
          <h3 class="m-0 text-[15px] font-bold text-text">Observability Plugin Required</h3>
          <Badge text="builtin:observability" variant="info" />
          <Badge text="scale-to-zero" variant="neutral" />
        </div>
        <p class="m-0 text-[13px] text-text-muted">
          Install <span class="font-mono">builtin:observability</span> to enable host profiling,
          inference cost tracking, ingress/egress telemetry, centralized VictoriaLogs search,
          <span class="font-mono">10m</span> scale-to-zero Perses dashboards, and the assistant MCP skill.
        </p>
        {#if status.spool_path}
          <p class="mt-2 mb-0 text-[12px] text-text-soft">
            Debug telemetry hose is writing 1-day retained NDJSON logs to
            <span class="font-mono">{status.spool_path}</span>
            ({formatBytes(status.spool_bytes)}).
          </p>
        {/if}
      </div>

      <button
        type="button"
        class="btn btn-sm btn-primary"
        disabled={installing}
        onclick={() => void installObservability()}
      >
        {installing ? 'Installing…' : 'Install Observability Plugin'}
      </button>
    </div>
  </Card>
{:else}
  <Card as="section" className="mb-4">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div class="flex flex-wrap items-center gap-2">
        <strong class="text-[13.5px] text-text">Observability Stack</strong>
        <Badge text={status.vm_ok ? 'VictoriaMetrics · ok' : 'VictoriaMetrics · down'} variant={status.vm_ok ? 'ok' : 'warn'} />
        <Badge text={status.vl_ok ? 'VictoriaLogs · ok' : 'VictoriaLogs · down'} variant={status.vl_ok ? 'ok' : 'warn'} />
        <Badge
          text={status.perses_running ? 'Perses · awake' : `Perses · sleeping (${status.idle_timeout || '10m'})`}
          variant={status.perses_running ? 'info' : 'neutral'}
        />
        {#if (status.tailed_logs || []).length > 0}
          <span class="font-mono text-[11.5px] text-text-soft">
            {status.tailed_logs?.length} logs
          </span>
        {/if}
        {#if (status.scraped_plugins || []).length > 0}
          <span class="font-mono text-[11.5px] text-text-soft">
            · {status.scraped_plugins?.length} scraped plugins
          </span>
        {/if}
      </div>

      <div class="flex flex-wrap items-center gap-2">
        {#if status.last_activity}
          <span class="font-mono text-[11.5px] text-text-soft">
            ui {relTime(status.last_activity)}
          </span>
        {/if}
        {#if status.perses_running}
          <button
            type="button"
            class="btn btn-sm"
            disabled={stopping}
            onclick={() => void sleepPerses()}
          >
            {stopping ? 'Stopping…' : 'Sleep Perses'}
          </button>
        {/if}
      </div>
    </div>

    {#if (status.dashboards || []).length > 0}
      <div class="mt-2.5 flex flex-wrap items-center gap-2 border-t border-border-subtle pt-2.5">
        <span class="text-[11.5px] font-medium text-text-soft">Perses Dashboards:</span>
        {#each status.dashboards || [] as dash (dash.slug)}
          {#if dash.url}
            <a
              href={dash.url}
              target="_blank"
              rel="noopener noreferrer"
              class="btn btn-sm"
            >
              {dash.title}
            </a>
          {:else}
            <Badge text={dash.title} variant="neutral" />
          {/if}
        {/each}
      </div>
    {/if}
  </Card>
{/if}
