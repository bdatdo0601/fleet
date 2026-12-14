<script lang="ts">
  import { relTime } from '../../lib/api';
  import {
    callStatusBadgeVariant,
    formatChartTime,
    formatMs,
    formatTokens,
    formatUsd,
    type InferenceCallEntry,
    laneBadgeVariant,
    laneShortLabel,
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
    recentCalls: InferenceCallEntry[];
    slowestCalls: InferenceCallEntry[];
    failedCalls: InferenceCallEntry[];
    fallbackCalls?: InferenceCallEntry[];
  }

  let { recentCalls, slowestCalls, failedCalls, fallbackCalls = [] }: Props = $props();

  type CallListMode = 'recent' | 'slowest' | 'failed' | 'fallbacks';

  let mode = $state<CallListMode>('recent');
  let expandedKey = $state<string | null>(null);

  const modeItems: readonly { id: CallListMode; label: string; count: number }[] = $derived([
    { id: 'recent', label: 'Recent', count: recentCalls.length },
    { id: 'slowest', label: 'Slowest', count: slowestCalls.length },
    { id: 'failed', label: 'Errors & Timeouts', count: failedCalls.length },
    { id: 'fallbacks', label: 'Fallbacks', count: fallbackCalls.length },
  ]);

  const activeCalls = $derived(
    mode === 'slowest'
      ? slowestCalls
      : mode === 'failed'
        ? failedCalls
        : mode === 'fallbacks'
          ? fallbackCalls
          : recentCalls
  );

  function callRowKey(c: InferenceCallEntry, idx: number) {
    return `${mode}:${c.source}:${c.id ?? idx}:${c.created_at}`;
  }
</script>

<Section title="Inference Call Log" subtitle="Individual request traces with latency, TTFT, tokens, cost, and full inspectable metadata">
  {#snippet actions()}
    <FilterChips
      items={modeItems}
      active={mode}
      ariaLabel="Call log mode"
      onSelect={(next) => {
        mode = next;
        expandedKey = null;
      }}
    />
  {/snippet}

  {#if activeCalls.length === 0}
    <EmptyState description="No inference calls match this view." />
  {:else}
    <div class={TABLE_WRAP_CLS}>
      <table class={TABLE_CLS}>
        <thead class={THEAD_CLS}>
          <tr>
            <th class={TABLE_TH_CLS}>Time</th>
            <th class={TABLE_TH_CLS}>Stream</th>
            <th class={TABLE_TH_CLS}>Model</th>
            <th class={TABLE_TH_CLS}>Status</th>
            <th class={TABLE_TH_CLS}>Duration</th>
            <th class={TABLE_TH_CLS}>Tokens</th>
            <th class={TABLE_TH_CLS}>Cost</th>
            <th class={TABLE_TH_CLS}>Inspect</th>
          </tr>
        </thead>
        <tbody class={TBODY_CLS}>
          {#each activeCalls as c, idx (callRowKey(c, idx))}
            {@const key = callRowKey(c, idx)}
            {@const expanded = expandedKey === key}
            <tr class={TABLE_TR_CLS}>
              <td class={TABLE_TD_CLS} data-label="Time">
                <span class="font-mono text-[12px] tabular-nums text-text-muted">{relTime(c.created_at)}</span>
              </td>
              <td class={TABLE_TD_CLS} data-label="Stream">
                <div class="flex flex-wrap items-center gap-1.5 max-md:justify-end">
                  <Badge text={laneShortLabel(c.lane)} variant={laneBadgeVariant(c.lane)} />
                  <span class="font-mono font-semibold text-text">{c.stream}</span>
                </div>
                <div class="mt-0.5 text-[11px] text-text-soft">{c.source} · {c.call_kind}</div>
              </td>
              <td class={TABLE_TD_CLS} data-label="Model">
                <div class="flex flex-wrap items-center gap-1.5 max-md:justify-end">
                  <span class="font-mono text-[12px]">{c.model}</span>
                  {#if c.is_local}
                    <Badge text="local" variant="info" />
                  {/if}
                  {#if c.is_fallback}
                    <Badge text="fallback" variant="warn" />
                  {/if}
                </div>
                <div class="text-[11px] text-text-soft">
                  {c.provider}{c.upstream_provider ? ` · ${c.upstream_provider}` : ''}
                </div>
              </td>
              <td class={TABLE_TD_CLS} data-label="Status">
                <Badge
                  text={c.http_status && c.status !== 'ok' ? `${c.status} ${c.http_status}` : c.status}
                  variant={callStatusBadgeVariant(c.status)}
                />
                {#if c.error_text && !expanded}
                  <div class="mt-1 max-w-[240px] truncate font-mono text-[11px] text-danger-text">{c.error_text}</div>
                {/if}
              </td>
              <td class={TABLE_TD_CLS} data-label="Duration">
                <div class="font-mono font-medium tabular-nums">{formatMs(c.duration_ms)}</div>
                {#if c.ttft_ms}
                  <div class="text-[11px] tabular-nums text-text-soft">TTFT {formatMs(c.ttft_ms)}</div>
                {/if}
              </td>
              <td class={TABLE_TD_CLS} data-label="Tokens">
                <div class="font-mono text-[12px] tabular-nums">{formatTokens(c.prompt_tokens)} / {formatTokens(c.completion_tokens)}</div>
                {#if c.cached_tokens > 0}
                  <div class="text-[11px] tabular-nums text-text-soft">{formatTokens(c.cached_tokens)} cached</div>
                {/if}
                {#if c.reasoning_tokens}
                  <div class="text-[11px] tabular-nums text-text-soft">{formatTokens(c.reasoning_tokens)} reasoning</div>
                {/if}
              </td>
              <td class={TABLE_TD_CLS} data-label="Cost">
                <span class="font-mono font-semibold tabular-nums">{formatUsd(c.cost_usd)}</span>
              </td>
              <td class={TABLE_TD_CLS} data-label="Inspect">
                <button
                  type="button"
                  class="btn btn-sm"
                  aria-expanded={expanded}
                  onclick={() => {
                    expandedKey = expanded ? null : key;
                  }}
                >
                  {expanded ? 'Hide' : 'Details'}
                </button>
              </td>
            </tr>
            {#if expanded}
              <tr class="border-b border-border-subtle bg-surface-alt/50">
                <td colspan="8" class="px-3.5 py-2.5">
                  <div class="flex flex-wrap items-center gap-x-4 gap-y-1 font-mono text-[11.5px] text-text-muted">
                    <span>at {formatChartTime(c.created_at)} ({c.created_at})</span>
                    <span>module {c.module}</span>
                    <span>provider {c.provider}{c.upstream_provider ? `/${c.upstream_provider}` : ''}</span>
                    {#if c.finish_reason}
                      <span>finish {c.finish_reason}</span>
                    {/if}
                    {#if c.channel_id || c.topic_id || c.round_num}
                      <span>context {c.channel_id ? `#${c.channel_id}` : ''}{c.topic_id ? `/${c.topic_id}` : ''}{c.round_num ? ` round ${c.round_num}` : ''}</span>
                    {/if}
                    <span>tokens in={c.prompt_tokens} cached={c.cached_tokens} out={c.completion_tokens} reasoning={c.reasoning_tokens || 0}</span>
                  </div>
                  {#if c.error_text}
                    <div class="mt-2 rounded-[8px] border border-danger-text/30 bg-danger-bg px-2.5 py-1.5 font-mono text-[11.5px] break-words text-danger-text">
                      {c.error_text}
                    </div>
                  {/if}
                </td>
              </tr>
            {/if}
          {/each}
        </tbody>
      </table>
    </div>
  {/if}
</Section>
