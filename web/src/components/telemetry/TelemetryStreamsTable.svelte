<script lang="ts">
  import {
    formatMs,
    formatPct,
    formatTokens,
    formatUsd,
    laneBadgeVariant,
    laneShortLabel,
    type ModuleProfile,
    type ProfileSortKey,
    type StreamProfile,
    sortMetricRows,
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
  import FilterChips from '../ui/FilterChips.svelte';

  interface Props {
    streams: StreamProfile[];
    modules: ModuleProfile[];
    onInspectStream: (moduleName: string, streamName?: string) => void;
  }

  let { streams, modules, onInspectStream }: Props = $props();

  type GroupMode = 'stream' | 'module';

  const modeItems: readonly { id: GroupMode; label: string }[] = [
    { id: 'stream', label: 'By Stream' },
    { id: 'module', label: 'By Module' },
  ];

  let mode = $state<GroupMode>('stream');
  let sortKey = $state<ProfileSortKey>('cost');
  let sortAsc = $state(false);

  const sortedStreams = $derived(sortMetricRows(streams, sortKey, sortAsc));
  const sortedModules = $derived(sortMetricRows(modules, sortKey, sortAsc));

  function toggleSort(key: ProfileSortKey) {
    if (sortKey === key) {
      sortAsc = !sortAsc;
    } else {
      sortKey = key;
      sortAsc = false;
    }
  }

  function sortIndicator(key: ProfileSortKey) {
    if (sortKey !== key) {
      return '';
    }

    return sortAsc ? ' ↑' : ' ↓';
  }
</script>

<Section title="Profiling Breakdown" subtitle="Spend, latency percentiles, prompt caching, and error rate per module or stream">
  {#snippet actions()}
    <FilterChips
      items={modeItems}
      active={mode}
      ariaLabel="Breakdown grouping"
      onSelect={(next) => {
        mode = next;
      }}
    />
  {/snippet}

  {#if (mode === 'stream' && sortedStreams.length === 0) || (mode === 'module' && sortedModules.length === 0)}
    <EmptyState description="No inference calls match the active filters in this window." />
  {:else}
    <div class={TABLE_WRAP_CLS}>
      <table class={TABLE_CLS}>
        <thead class={THEAD_CLS}>
          <tr>
            <th class={TABLE_TH_CLS}>{mode === 'stream' ? 'Module / Stream' : 'Module'}</th>
            <th class={TABLE_TH_CLS}>
              <button type="button" class="cursor-pointer border-0 bg-transparent p-0 font-inherit text-inherit uppercase" onclick={() => toggleSort('calls')}>
                Calls{sortIndicator('calls')}
              </button>
            </th>
            <th class={TABLE_TH_CLS}>
              <button type="button" class="cursor-pointer border-0 bg-transparent p-0 font-inherit text-inherit uppercase" onclick={() => toggleSort('cost')}>
                Spend{sortIndicator('cost')}
              </button>
            </th>
            <th class={TABLE_TH_CLS}>
              <button type="button" class="cursor-pointer border-0 bg-transparent p-0 font-inherit text-inherit uppercase" onclick={() => toggleSort('p95')}>
                Latency{sortIndicator('p95')}
              </button>
            </th>
            <th class={TABLE_TH_CLS}>
              <button type="button" class="cursor-pointer border-0 bg-transparent p-0 font-inherit text-inherit uppercase" onclick={() => toggleSort('ttft')}>
                TTFT p95{sortIndicator('ttft')}
              </button>
            </th>
            <th class={TABLE_TH_CLS}>
              <button type="button" class="cursor-pointer border-0 bg-transparent p-0 font-inherit text-inherit uppercase" onclick={() => toggleSort('tokens')}>
                Tokens{sortIndicator('tokens')}
              </button>
            </th>
            <th class={TABLE_TH_CLS}>
              <button type="button" class="cursor-pointer border-0 bg-transparent p-0 font-inherit text-inherit uppercase" onclick={() => toggleSort('cache')}>
                Cache{sortIndicator('cache')}
              </button>
            </th>
            <th class={TABLE_TH_CLS}>
              <button type="button" class="cursor-pointer border-0 bg-transparent p-0 font-inherit text-inherit uppercase" onclick={() => toggleSort('errors')}>
                Errors{sortIndicator('errors')}
              </button>
            </th>
            <th class={TABLE_TH_CLS}>Top Model</th>
            <th class={TABLE_TH_CLS}>Action</th>
          </tr>
        </thead>
        <tbody class={TBODY_CLS}>
          {#if mode === 'stream'}
            {#each sortedStreams as row (`${row.module}:${row.stream}`)}
              {@const errCount = row.error_calls + row.timeout_calls}
              <tr class={TABLE_TR_CLS}>
                <td class={TABLE_TD_CLS} data-label="Stream">
                  <div class="flex flex-wrap items-center gap-1.5 max-md:justify-end">
                    <Badge text={laneShortLabel(row.lane)} variant={laneBadgeVariant(row.lane)} />
                    <span class="font-mono font-semibold text-text">{row.stream}</span>
                  </div>
                  <div class="mt-0.5 text-[11.5px] text-text-soft">{row.module} · {row.call_kind}</div>
                </td>
                <td class={TABLE_TD_CLS} data-label="Calls">
                  <span class="font-mono font-medium">{row.calls}</span>
                  {#if row.local_calls > 0}
                    <div class="text-[11px] text-text-soft">{row.local_calls} local</div>
                  {/if}
                </td>
                <td class={TABLE_TD_CLS} data-label="Spend">
                  <div class="font-mono font-semibold">{formatUsd(row.cost_usd)}</div>
                  <div class="mt-1 flex items-center gap-1.5 text-[11px] text-text-soft max-md:justify-end">
                    <svg viewBox="0 0 64 6" class="h-1.5 w-14 flex-none rounded-full bg-surface-alt" aria-hidden="true">
                      <rect x="0" y="0" width={Math.max(1, Math.round((row.cost_share_pct / 100) * 64))} height="6" rx="3" fill="var(--accent)" />
                    </svg>
                    <span>{formatPct(row.cost_share_pct)}</span>
                  </div>
                </td>
                <td class={TABLE_TD_CLS} data-label="Latency">
                  <div class="font-mono">p95 {formatMs(row.p95_ms)}</div>
                  <div class="text-[11px] text-text-soft">p50 {formatMs(row.p50_ms)} · max {formatMs(row.max_ms)}</div>
                </td>
                <td class={TABLE_TD_CLS} data-label="TTFT p95">
                  <span class="font-mono">{formatMs(row.ttft_p95_ms)}</span>
                </td>
                <td class={TABLE_TD_CLS} data-label="Tokens">
                  <div class="font-mono">{formatTokens(row.prompt_tokens)} in</div>
                  <div class="text-[11px] text-text-soft">{formatTokens(row.completion_tokens)} out</div>
                </td>
                <td class={TABLE_TD_CLS} data-label="Cache">
                  <span class="font-mono">{formatPct(row.cache_hit_pct)}</span>
                </td>
                <td class={TABLE_TD_CLS} data-label="Errors">
                  {#if errCount > 0}
                    <Badge text={`${errCount} (${formatPct(row.error_rate_pct)})`} variant={row.error_rate_pct >= 10 ? 'danger' : 'warn'} />
                  {:else}
                    <span class="font-mono text-text-soft">0</span>
                  {/if}
                </td>
                <td class={TABLE_TD_CLS} data-label="Top Model">
                  <span class="font-mono text-[12px] text-text-muted">{row.top_model}</span>
                </td>
                <td class={TABLE_TD_CLS} data-label="Action">
                  <button
                    type="button"
                    class="btn btn-sm"
                    onclick={() => onInspectStream(row.module, row.stream)}
                  >
                    Inspect
                  </button>
                </td>
              </tr>
            {/each}
          {:else}
            {#each sortedModules as row (row.module)}
              {@const errCount = row.error_calls + row.timeout_calls}
              <tr class={TABLE_TR_CLS}>
                <td class={TABLE_TD_CLS} data-label="Module">
                  <div class="font-mono font-semibold text-text">{row.module}</div>
                  <div class="mt-0.5 text-[11.5px] text-text-soft">{row.stream_count} stream(s)</div>
                </td>
                <td class={TABLE_TD_CLS} data-label="Calls">
                  <span class="font-mono font-medium">{row.calls}</span>
                </td>
                <td class={TABLE_TD_CLS} data-label="Spend">
                  <div class="font-mono font-semibold">{formatUsd(row.cost_usd)}</div>
                  <div class="mt-1 flex items-center gap-1.5 text-[11px] text-text-soft max-md:justify-end">
                    <svg viewBox="0 0 64 6" class="h-1.5 w-14 flex-none rounded-full bg-surface-alt" aria-hidden="true">
                      <rect x="0" y="0" width={Math.max(1, Math.round((row.cost_share_pct / 100) * 64))} height="6" rx="3" fill="var(--accent)" />
                    </svg>
                    <span>{formatPct(row.cost_share_pct)}</span>
                  </div>
                </td>
                <td class={TABLE_TD_CLS} data-label="Latency">
                  <div class="font-mono">p95 {formatMs(row.p95_ms)}</div>
                  <div class="text-[11px] text-text-soft">p50 {formatMs(row.p50_ms)} · max {formatMs(row.max_ms)}</div>
                </td>
                <td class={TABLE_TD_CLS} data-label="TTFT p95">
                  <span class="font-mono">{formatMs(row.ttft_p95_ms)}</span>
                </td>
                <td class={TABLE_TD_CLS} data-label="Tokens">
                  <div class="font-mono">{formatTokens(row.prompt_tokens)} in</div>
                  <div class="text-[11px] text-text-soft">{formatTokens(row.completion_tokens)} out</div>
                </td>
                <td class={TABLE_TD_CLS} data-label="Cache">
                  <span class="font-mono">{formatPct(row.cache_hit_pct)}</span>
                </td>
                <td class={TABLE_TD_CLS} data-label="Errors">
                  {#if errCount > 0}
                    <Badge text={`${errCount} (${formatPct(row.error_rate_pct)})`} variant={row.error_rate_pct >= 10 ? 'danger' : 'warn'} />
                  {:else}
                    <span class="font-mono text-text-soft">0</span>
                  {/if}
                </td>
                <td class={TABLE_TD_CLS} data-label="Top Model">
                  <span class="font-mono text-[12px] text-text-muted">{row.top_model}</span>
                </td>
                <td class={TABLE_TD_CLS} data-label="Action">
                  <button
                    type="button"
                    class="btn btn-sm"
                    onclick={() => onInspectStream(row.module)}
                  >
                    Inspect
                  </button>
                </td>
              </tr>
            {/each}
          {/if}
        </tbody>
      </table>
    </div>
  {/if}
</Section>
