<script lang="ts">
  import { api, formatBytes, relTime } from '../../lib/api';
  import type { ObservabilityStatus } from '../../lib/observability';
  import { appStore } from '../../lib/stores/app.svelte';
  import type { BadgeVariant } from '../../lib/types';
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
  let spoolBusy = $state<'replay' | 'clear' | null>(null);

  const hoseBadge = $derived.by(() => {
    if (status.hose_replaying) {
      const variant: BadgeVariant = 'info';

      return { text: 'Hose · replaying', variant };
    }

    if ((status.hose_consecutive_failures || 0) > 0) {
      const code = status.hose_last_status ? ` HTTP ${status.hose_last_status}` : '';
      const variant: BadgeVariant = 'danger';

      return { text: `Hose · failing${code}`, variant };
    }

    if (status.hose_ok) {
      const variant: BadgeVariant = 'ok';

      return { text: 'Hose · live', variant };
    }

    const variant: BadgeVariant = 'neutral';

    return { text: 'Hose · standby', variant };
  });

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

  async function runSpoolAction(action: 'replay' | 'clear') {
    spoolBusy = action;

    try {
      const path =
        action === 'replay'
          ? '/v1/telemetry/observability/spool/replay'
          : '/v1/telemetry/observability/spool/clear';

      await api('POST', path, {});
      appStore.toast(
        action === 'replay' ? 'Started background spool replay' : 'Cleared fallback spool files',
        'ok'
      );
      onChanged?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), 'error');
    } finally {
      spoolBusy = null;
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
        <Badge text={hoseBadge.text} variant={hoseBadge.variant} />
        {#if status.hose_last_push_at}
          <span class="font-mono text-[11px] text-text-soft">
            pushed {relTime(status.hose_last_push_at)}
          </span>
        {/if}
        {#if (status.tailed_logs || []).length > 0}
          <span class="font-mono text-[11.5px] text-text-soft">
            · {status.tailed_logs?.length} logs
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
        <div class="flex flex-wrap items-center justify-between gap-2.5">
          <div class="min-w-0 flex-1 text-[12.5px]">
            <span>
              Telemetry fallback spool has <strong>{formatBytes(status.spool_bytes)}</strong> across {status.spool_files} file(s)
              at <span class="font-mono">{status.spool_path}</span>.
            </span>
            {#if status.hose_last_error}
              <span class="ml-1 font-mono text-[11.5px] text-danger-text">
                Last push error: {status.hose_last_error}
              </span>
            {:else if status.hose_replaying}
              <span class="ml-1 text-text-muted">Replaying queued records into VictoriaMetrics/VictoriaLogs…</span>
            {:else if status.hose_ok}
              <span class="ml-1 text-text-muted">Live delivery recovered — replay or clear leftover spool.</span>
            {:else}
              <span class="ml-1 text-text-muted">Some earlier telemetry pushes failed to reach observability.</span>
            {/if}
          </div>

          <div class="flex flex-none flex-wrap items-center gap-1.5">
            <button
              type="button"
              class="btn btn-sm"
              disabled={spoolBusy !== null || Boolean(status.hose_replaying)}
              onclick={() => void runSpoolAction('replay')}
            >
              {spoolBusy === 'replay' || status.hose_replaying ? 'Replaying…' : 'Replay Spool'}
            </button>
            <button
              type="button"
              class="btn btn-sm"
              disabled={spoolBusy !== null}
              onclick={() => void runSpoolAction('clear')}
            >
              {spoolBusy === 'clear' ? 'Clearing…' : 'Clear Spool'}
            </button>
          </div>
        </div>
      </AlertBanner>
    {/if}
  </Card>
{/if}
