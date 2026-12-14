<script lang="ts">
  import type { JsonObject } from '../../lib/decode';
  import {
    extractLogHighlights,
    extractLogLevel,
    extractLogMessage,
    extractLogOrigin,
    extractLogService,
    extractLogTimestamp,
    extractStructuredFields,
    formatLogFullTime,
    formatLogShortTime,
    LOG_TABLE_GRID_CLS,
    logSeverityBorderClass,
    logSeverityShortLabel,
    logSeverityVariant,
  } from '../../lib/logStream';
  import { CODE_PRE_CLS } from '../../lib/uiClasses';
  import Badge from '../Badge.svelte';
  import CopyButton from '../CopyButton.svelte';
  import SvgIcon from '../SvgIcon.svelte';

  interface Props {
    row: JsonObject;
    rowKey: string;
    expanded: boolean;
    onToggle: (key: string) => void;
    onMeasure: (key: string, node: HTMLElement) => (() => void) | undefined;
    onFilterField: (expr: string) => void;
  }

  let { row, rowKey, expanded, onToggle, onMeasure, onFilterField }: Props = $props();

  let rowEl = $state<HTMLLIElement | null>(null);
  let showRawJson = $state(false);

  const ts = $derived(extractLogTimestamp(row));
  const level = $derived(extractLogLevel(row));
  const service = $derived(extractLogService(row));
  const origin = $derived(extractLogOrigin(row));
  const message = $derived(extractLogMessage(row));
  const shortTime = $derived(formatLogShortTime(ts));
  const fullTime = $derived(formatLogFullTime(ts));
  const highlights = $derived(extractLogHighlights(row));
  const structuredFields = $derived(expanded ? extractStructuredFields(row) : []);
  const rawJson = $derived(expanded ? JSON.stringify(row, null, 2) : '');

  const rowStripeClass = $derived.by(() => {
    if (expanded) {
      return 'bg-surface-alt/40 border-l-[3px] border-l-accent';
    }

    return logSeverityBorderClass(level);
  });

  $effect(() => {
    if (!expanded) {
      showRawJson = false;
    }
  });

  $effect(() => {
    if (!rowEl) {
      return;
    }

    return onMeasure(rowKey, rowEl);
  });

  function quoteFieldValue(val: string) {
    const escaped = val.replaceAll('\\', '\\\\').replaceAll('"', '\\"');

    return `"${escaped}"`;
  }
</script>

<li
  bind:this={rowEl}
  data-log-row
  data-expanded={expanded ? 'true' : undefined}
  class={`list-none border-b border-border-subtle/75 transition-colors duration-100 min-w-0 ${rowStripeClass}`}
>
  <button
    type="button"
    aria-expanded={expanded ? 'true' : 'false'}
    class={`${LOG_TABLE_GRID_CLS} w-full min-h-[34px] max-md:min-h-[42px] py-[6px] max-md:py-2 bg-transparent border-0 text-left text-text [font:inherit] cursor-pointer hover:bg-surface-alt/70 focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent`}
    onclick={() => onToggle(rowKey)}
  >
    <span class="inline-flex items-center justify-center text-text-soft md:col-start-1 md:row-start-1 max-md:col-start-1 max-md:row-start-1">
      <SvgIcon
        paths={['M9 6l6 6-6 6']}
        className={`w-[13px] h-[13px] transition-transform duration-150 ${expanded ? 'rotate-90 text-accent-text' : ''}`}
      />
    </span>

    <span
      class="font-mono text-[11px] tabular-nums text-text-soft whitespace-nowrap md:col-start-2 md:row-start-1 max-md:col-start-4 max-md:row-start-1 max-md:justify-self-end"
      title={fullTime || ts}
    >
      {shortTime}
    </span>

    <span class="inline-flex items-center md:col-start-3 md:row-start-1 max-md:col-start-2 max-md:row-start-1">
      <Badge
        text={logSeverityShortLabel(level)}
        variant={logSeverityVariant(level)}
        className="font-mono text-[10px] px-[6px] py-0 h-[18px] leading-none"
      />
    </span>

    <span
      class="font-mono text-[11.5px] font-medium text-text min-w-0 truncate md:col-start-4 md:row-start-1 max-md:col-start-3 max-md:row-start-1"
      title={service}
    >
      {service}
    </span>

    <span
      class="font-mono text-[11px] text-text-muted min-w-0 truncate md:col-start-5 md:row-start-1 max-md:col-start-4 max-md:row-start-2 max-md:justify-self-end max-md:max-w-[120px]"
      title={origin}
    >
      {origin}
    </span>

    <span class="flex items-center gap-1.5 min-w-0 md:col-start-6 md:row-start-1 max-md:col-start-2 max-md:col-span-2 max-md:row-start-2">
      <span
        class={`font-mono text-[12px] leading-[1.35] min-w-0 flex-1 ${expanded ? 'font-semibold text-text whitespace-pre-wrap break-words' : 'text-text-muted truncate'}`}
      >
        {message}
      </span>
      {#if !expanded && highlights.length > 0}
        <span class="flex flex-none items-center gap-1 max-md:hidden">
          {#each highlights.slice(0, 3) as pill, idx (idx)}
            <span class="font-mono text-[10px] text-text-soft bg-surface-alt border border-border-subtle rounded px-1.5 py-[1px] leading-none whitespace-nowrap">
              {pill}
            </span>
          {/each}
        </span>
      {/if}
    </span>
  </button>

  {#if expanded}
    <section
      aria-label={`Log record details for ${service}`}
      class="border-t border-border-subtle/70 bg-surface-alt/55 pl-[38px] max-md:pl-3 pr-3 py-2.5 flex flex-col gap-2 min-w-0"
    >
      <div class="flex flex-wrap items-center justify-between gap-2 text-[11px] font-mono text-text-soft">
        <span>{fullTime || ts || 'Timestamp unavailable'}</span>
        <div class="flex flex-wrap items-center gap-1.5">
          <button
            type="button"
            class="btn btn-sm"
            onclick={() => {
              showRawJson = !showRawJson;
            }}
          >
            {showRawJson ? 'Hide JSON' : 'View JSON'}
          </button>
          <CopyButton text={rawJson} label="Copy JSON" />
        </div>
      </div>

      {#if structuredFields.length > 0}
        <div class="flex flex-wrap gap-1.5">
          {#each structuredFields as field (field.key)}
            <button
              type="button"
              class="inline-flex cursor-pointer items-center gap-1 rounded-[6px] border border-border-subtle bg-surface px-2 py-0.5 text-[11px] font-mono text-text-muted transition-colors hover:border-accent hover:text-text"
              title={`Filter by ${field.key}`}
              onclick={() => onFilterField(`${field.key}:${quoteFieldValue(field.value)}`)}
            >
              <span class="text-text-soft">{field.key}=</span>
              <span class="max-w-[220px] truncate text-text">{field.value}</span>
            </button>
          {/each}
        </div>
      {/if}

      {#if showRawJson}
        <pre class={`${CODE_PRE_CLS} max-h-[300px] overflow-auto`}>{rawJson}</pre>
      {/if}
    </section>
  {/if}
</li>
