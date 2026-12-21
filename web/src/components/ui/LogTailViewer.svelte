<script lang="ts">
  import { tick, untrack } from 'svelte';
  import { filterLogText, type LogTailResponse } from '../../lib/adminViews';
  import { api, createAbortScope, formatBytes, relTime } from '../../lib/api';
  import { reconcileValue } from '../../lib/reconcile';
  import { appStore } from '../../lib/stores/app.svelte';
  import { CODE_PRE_CLS, INPUT_CLS, SELECT_CLS } from '../../lib/uiClasses';
  import CopyButton from '../CopyButton.svelte';
  import AlertBanner from './AlertBanner.svelte';
  import Card from './Card.svelte';
  import EmptyState from './EmptyState.svelte';
  import FilterChips from './FilterChips.svelte';

  interface LogSourceOption {
    id: string;
    label: string;
  }

  interface Props {
    sourceName: string;
    sources?: readonly LogSourceOption[];
    onSelectSource?: (id: string) => void;
    title?: string;
    signal?: AbortSignal;
    refreshLabel?: string;
    loadingText?: string;
    filterAriaLabel?: string;
    lineCountAriaLabel?: string;
    autoScrollBottom?: boolean;
    copyFiltered?: boolean;
    preClassName?: string;
  }

  let {
    sourceName,
    sources,
    onSelectSource,
    title = '',
    signal,
    refreshLabel = 'Refresh',
    loadingText = 'Loading logs…',
    filterAriaLabel = 'Filter log lines',
    lineCountAriaLabel = 'Log line count',
    autoScrollBottom = false,
    copyFiltered = false,
    preClassName = CODE_PRE_CLS,
  }: Props = $props();

  const LOG_LINE_COUNTS = [100, 150, 300, 500] as const;

  let lines = $state(150);
  let filterText = $state('');
  let logRes = $state<LogTailResponse | null>(null);
  let loadedOnce = $state(false);
  let loading = $state(false);
  let errorMsg = $state('');
  let reloadSeq = $state(0);
  let preEl = $state<HTMLPreElement | null>(null);

  const renderedText = $derived(filterLogText(logRes, filterText));
  const copyText = $derived(copyFiltered ? renderedText : (logRes?.lines || []).join('\n'));

  async function loadLogs(name: string, count: number, reqSignal: AbortSignal) {
    loading = !loadedOnce;
    errorMsg = '';

    try {
      const res = await api<LogTailResponse>(
        'GET',
        `/v1/logs?name=${encodeURIComponent(name)}&lines=${count}`,
        undefined,
        { signal: reqSignal }
      );

      if (reqSignal.aborted) {
        return;
      }

      logRes = reconcileValue(logRes, res);
      errorMsg = '';
      loadedOnce = true;
    } catch (err) {
      if ((err instanceof Error && err.name === 'AbortError') || reqSignal.aborted) {
        return;
      }

      errorMsg = err instanceof Error ? err.message : String(err);
    } finally {
      if (!reqSignal.aborted) {
        loading = false;
      }
    }
  }

  $effect(() => {
    const name = sourceName;
    const count = lines;
    const _seq = reloadSeq;
    const _epoch = appStore.routeEpoch;
    const _refresh = appStore.refreshEpoch;
    void _seq;
    void _epoch;
    void _refresh;

    const scope = createAbortScope(signal);

    if (!scope.signal.aborted) {
      untrack(() => {
        void loadLogs(name, count, scope.signal);
      });
    }

    return scope.dispose;
  });

  $effect(() => {
    const _text = renderedText;
    void _text;

    if (autoScrollBottom && preEl) {
      void tick().then(() => {
        if (preEl) {
          preEl.scrollTop = preEl.scrollHeight;
        }
      });
    }
  });
</script>

{#if errorMsg && !logRes}
  <AlertBanner variant="danger" role="alert">{errorMsg}</AlertBanner>
{:else if loading && !logRes}
  <EmptyState description={loadingText} />
{:else}
  {#if errorMsg}
    <AlertBanner variant="danger" role="alert" className="mb-3">{errorMsg}</AlertBanner>
  {/if}
  <Card as="article">
    {#if title || logRes?.path}
      <div class="mb-2.5 flex flex-wrap items-center justify-between gap-2">
        {#if title}
          <h3 class="m-0 text-[14px] font-semibold text-text">{title}</h3>
        {/if}
        {#if logRes?.path}
          <span class="font-mono text-[12px] text-text-soft">
            {logRes.path} ({formatBytes(logRes.size || 0)}{logRes.updated_at
              ? `, ${relTime(logRes.updated_at)}`
              : ''})
          </span>
        {/if}
      </div>
    {/if}

    <div class="mb-3 flex flex-wrap items-center gap-2">
      {#if sources && sources.length > 0 && onSelectSource}
        <FilterChips
          items={sources}
          active={sourceName}
          ariaLabel="Log source"
          onSelect={onSelectSource}
        />
      {/if}

      <select
        class={`${SELECT_CLS} max-md:flex-[1_1_calc(50%-4px)] max-md:min-w-0`}
        aria-label={lineCountAriaLabel}
        value={String(lines)}
        onchange={(ev) => {
          lines = Number.parseInt(ev.currentTarget.value, 10) || 150;
        }}
      >
        {#each LOG_LINE_COUNTS as count (count)}
          <option value={String(count)}>Last {count} lines</option>
        {/each}
      </select>

      <input
        type="search"
        class={`${INPUT_CLS} flex-[1_1_200px] max-md:flex-[1_1_100%]`}
        placeholder="Filter log lines…"
        aria-label={filterAriaLabel}
        bind:value={filterText}
      />

      <button
        type="button"
        class="btn btn-sm"
        onclick={() => {
          reloadSeq += 1;
        }}
      >
        {refreshLabel}
      </button>
      <CopyButton text={copyText} label="Copy" />
    </div>

    {#if logRes?.error}
      <AlertBanner variant="warn" className="mb-2">{logRes.error}</AlertBanner>
    {/if}

    <pre bind:this={preEl} class={preClassName}>{renderedText}</pre>
  </Card>
{/if}
