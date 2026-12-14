<script lang="ts">
  import {
    formatMs,
    formatPct,
    formatUsd,
    type ModelProfile,
  } from '../../lib/telemetry';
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
  import EmptyState from '../ui/EmptyState.svelte';

  interface Props {
    models: ModelProfile[];
    onFilterModel?: (model: string) => void;
  }

  let { models, onFilterModel }: Props = $props();
</script>

<Section title="Models & Providers" subtitle="Spend, throughput, prompt cache efficiency, and reliability by model">
  {#if models.length === 0}
    <EmptyState description="No model calls recorded for this filter." />
  {:else}
    <div class={TABLE_WRAP_CLS}>
      <table class={TABLE_CLS}>
        <thead class={THEAD_CLS}>
          <tr>
            <th class={TABLE_TH_CLS}>Model / Provider</th>
            <th class={TABLE_TH_CLS}>Calls</th>
            <th class={TABLE_TH_CLS}>Spend</th>
            <th class={TABLE_TH_CLS}>Latency</th>
            <th class={TABLE_TH_CLS}>TTFT p95</th>
            <th class={TABLE_TH_CLS}>Speed</th>
            <th class={TABLE_TH_CLS}>Cache</th>
            <th class={TABLE_TH_CLS}>Reliability</th>
          </tr>
        </thead>
        <tbody class={TBODY_CLS}>
          {#each models as m (m.model)}
            {@const errCount = m.error_calls + m.timeout_calls}
            <tr class={TABLE_TR_CLS}>
              <td class={TABLE_TD_CLS} data-label="Model">
                <div class="flex flex-wrap items-center gap-1.5 max-md:justify-end">
                  {#if onFilterModel}
                    <button
                      type="button"
                      class="cursor-pointer border-0 bg-transparent p-0 text-left font-mono font-semibold text-accent-text hover:underline"
                      onclick={() => onFilterModel(m.model)}
                    >
                      {m.model}
                    </button>
                  {:else}
                    <span class="font-mono font-semibold text-text">{m.model}</span>
                  {/if}
                  {#if m.is_local}
                    <Badge text="local" variant="info" />
                  {/if}
                </div>
                <div class="mt-0.5 text-[11.5px] text-text-soft">
                  {m.provider}{m.upstream_providers.length > 0 ? ` · ${m.upstream_providers.join(', ')}` : ''}
                </div>
              </td>
              <td class={TABLE_TD_CLS} data-label="Calls">
                <span class="font-mono">{m.calls}</span>
              </td>
              <td class={TABLE_TD_CLS} data-label="Spend">
                <div class="font-mono font-semibold">{formatUsd(m.cost_usd)}</div>
                <div class="text-[11px] text-text-soft">
                  {formatPct(m.cost_share_pct)} · avg {formatUsd(m.avg_cost_usd)}
                </div>
              </td>
              <td class={TABLE_TD_CLS} data-label="Latency">
                <div class="font-mono">p95 {formatMs(m.p95_ms)}</div>
                <div class="text-[11px] text-text-soft">p50 {formatMs(m.p50_ms)}</div>
              </td>
              <td class={TABLE_TD_CLS} data-label="TTFT p95">
                <span class="font-mono">{formatMs(m.ttft_p95_ms)}</span>
              </td>
              <td class={TABLE_TD_CLS} data-label="Speed">
                <span class="font-mono">{m.tokens_per_sec > 0 ? `${m.tokens_per_sec.toFixed(1)} tok/s` : '—'}</span>
              </td>
              <td class={TABLE_TD_CLS} data-label="Cache">
                <span class="font-mono">{formatPct(m.cache_hit_pct)}</span>
              </td>
              <td class={TABLE_TD_CLS} data-label="Reliability">
                <div class="flex flex-wrap items-center gap-1.5 max-md:justify-end">
                  {#if errCount > 0}
                    <Badge text={`${errCount} err`} variant={m.error_rate_pct >= 10 ? 'danger' : 'warn'} />
                  {:else}
                    <Badge text="100% ok" variant="ok" />
                  {/if}
                  {#if m.fallback_calls > 0}
                    <Badge text={`${m.fallback_calls} fb`} variant="neutral" />
                  {/if}
                </div>
              </td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
  {/if}
</Section>
