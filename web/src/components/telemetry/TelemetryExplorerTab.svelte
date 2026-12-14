<script lang="ts">
  import type { ObservabilityStatus } from '../../lib/observability';
  import Card from '../ui/Card.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import FilterChips from '../ui/FilterChips.svelte';

  interface Props {
    status: ObservabilityStatus;
  }

  let { status }: Props = $props();

  type ExplorerTarget = 'metrics' | 'logs';

  const targetItems: readonly { id: ExplorerTarget; label: string }[] = [
    { id: 'metrics', label: 'Metrics (VMUI)' },
    { id: 'logs', label: 'Logs (VMUI)' },
  ];

  let target = $state<ExplorerTarget>('metrics');
  let frameVersion = $state(0);

  function selectIframeBase(external: string | undefined, proxy: string | undefined) {
    const ext = (external || '').trim();
    const proxied = (proxy || '').trim();

    if (ext.startsWith('https://')) {
      try {
        const parsed = new URL(ext);

        if (typeof window === 'undefined' || parsed.origin !== window.location.origin) {
          return ext;
        }
      } catch {
        return proxied;
      }
    }

    return proxied;
  }

  const iframeUrl = $derived.by(() => {
    const base =
      target === 'logs'
        ? selectIframeBase(status.vlui_external_url, status.vlui_url)
        : selectIframeBase(status.vmui_external_url, status.vmui_url);

    if (!base) {
      return '';
    }

    if (frameVersion === 0) {
      return base;
    }

    const sep = base.includes('?') ? '&' : '?';

    return `${base}${sep}_reload=${frameVersion}`;
  });

  const externalUrl = $derived(
    target === 'logs'
      ? status.vlui_external_url || status.vlui_url || ''
      : status.vmui_external_url || status.vmui_url || ''
  );

  const targetDown = $derived(
    target === 'logs' ? status.installed && !status.vl_ok : status.installed && !status.vm_ok
  );
</script>

<Card as="section" className="mb-4">
  <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
    <div>
      <h2 class="m-0 text-[15px] font-semibold text-text">VMUI Explorer</h2>
      <p class="m-0 mt-0.5 text-[12px] text-text-soft">
        Query raw MetricsQL and LogsQL directly inside Fleet over a signed read-only proxy
      </p>
    </div>

    <div class="flex flex-wrap items-center gap-2">
      <FilterChips
        items={targetItems}
        active={target}
        ariaLabel="Explorer target"
        onSelect={(next) => {
          target = next;
        }}
      />

      {#if iframeUrl}
        <button
          type="button"
          class="btn btn-sm"
          onclick={() => {
            frameVersion += 1;
          }}
        >
          Reload
        </button>
      {/if}

      {#if externalUrl}
        <a
          href={externalUrl}
          target="_blank"
          rel="noopener noreferrer"
          class="btn btn-sm"
        >
          Open in New Tab
        </a>
      {/if}
    </div>
  </div>

  {#if !status.installed}
    <EmptyState
      title="Observability Plugin Not Installed"
      description="Install builtin:observability above to embed VictoriaMetrics VMUI and VictoriaLogs VMUI."
    />
  {:else if targetDown}
    <EmptyState
      title={target === 'logs' ? 'VictoriaLogs Unavailable' : 'VictoriaMetrics Unavailable'}
      description={status.error || 'Wait for the observability plugin to finish starting, then click Reload.'}
    />
  {:else if !iframeUrl}
    <EmptyState
      title="Explorer URL Missing"
      description="The backend did not advertise an embedded VMUI endpoint."
    />
  {:else}
    {#key `${target}-${frameVersion}`}
      <iframe
        src={iframeUrl}
        title={target === 'logs' ? 'VictoriaLogs VMUI Explorer' : 'VictoriaMetrics VMUI Explorer'}
        sandbox="allow-scripts allow-same-origin allow-forms allow-downloads"
        referrerpolicy="no-referrer"
        class="h-[74dvh] min-h-[540px] w-full rounded-[10px] border border-border bg-surface"
      ></iframe>
    {/key}
  {/if}
</Card>
