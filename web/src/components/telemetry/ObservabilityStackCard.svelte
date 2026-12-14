<script lang="ts">
  import { api, formatBytes } from '../../lib/api';
  import type { ObservabilityStatus } from '../../lib/observability';
  import { appStore } from '../../lib/stores/app.svelte';
  import Badge from '../Badge.svelte';
  import AlertBanner from '../ui/AlertBanner.svelte';
  import Card from '../ui/Card.svelte';

  interface Props {
    status: ObservabilityStatus;
    onChanged?: () => void;
    onOpenExplorer?: () => void;
  }

  let { status, onChanged, onOpenExplorer }: Props = $props();

  let installing = $state(false);

  async function installObservability() {
    installing = true;

    try {
      await api('POST', '/v1/plugins/install', { target: 'observability' });
      appStore.toast('Installed observability plugin (VictoriaMetrics + VictoriaLogs)', 'ok');
      onChanged?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), 'error');
    } finally {
      installing = false;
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
        </div>
        <p class="m-0 text-[13px] text-text-muted">
          Install <span class="font-mono">builtin:observability</span> to enable host profiling,
          inference cost tracking, ingress/egress telemetry, centralized VictoriaLogs search,
          embedded VMUI explorers, and the assistant MCP skill.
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
        {#if onOpenExplorer}
          <button type="button" class="btn btn-sm" onclick={onOpenExplorer}>
            Open Explorer
          </button>
        {/if}
        {#if status.vmui_external_url}
          <a
            href={status.vmui_external_url}
            target="_blank"
            rel="noopener noreferrer"
            class="btn btn-sm"
          >
            VMUI Metrics
          </a>
        {/if}
        {#if status.vlui_external_url}
          <a
            href={status.vlui_external_url}
            target="_blank"
            rel="noopener noreferrer"
            class="btn btn-sm"
          >
            VMUI Logs
          </a>
        {/if}
      </div>
    </div>

    {#if status.spool_bytes > 0}
      <AlertBanner variant="warn" className="mt-2.5">
        Telemetry fallback spool has {formatBytes(status.spool_bytes)} across {status.spool_files} file(s) at
        <span class="font-mono">{status.spool_path}</span> — some telemetry pushes failed to reach observability.
      </AlertBanner>
    {/if}
  </Card>
{/if}
