<script lang="ts">
  import { relTime } from '../../lib/api';
  import { getStringProp, type JsonObject } from '../../lib/decode';
  import { healthBadgeVariant, type LogsExplorer, type LogsWindow } from '../../lib/telemetry';
  import {
    CODE_PRE_CLS,
    INPUT_CLS,
    SELECT_CLS,
  } from '../../lib/uiClasses';
  import Badge from '../Badge.svelte';
  import CopyButton from '../CopyButton.svelte';
  import Section from '../Section.svelte';
  import Card from '../ui/Card.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import FilterChips from '../ui/FilterChips.svelte';

  interface Props {
    logs: LogsExplorer;
    win: LogsWindow;
    level: string;
    source: string;
    service: string;
    plugin: string;
    queryText: string;
    loading: boolean;
    onSelectWindow: (next: LogsWindow) => void;
    onSelectLevel: (next: string) => void;
    onSelectSource: (next: string) => void;
    onSelectService: (next: string) => void;
    onSelectPlugin: (next: string) => void;
    onSubmitQuery: (next: string) => void;
  }

  let {
    logs,
    win,
    level,
    source,
    service,
    plugin,
    queryText,
    loading,
    onSelectWindow,
    onSelectLevel,
    onSelectSource,
    onSelectService,
    onSelectPlugin,
    onSubmitQuery,
  }: Props = $props();

  const windowOptions: readonly { id: LogsWindow; label: string }[] = [
    { id: '15m', label: '15m' },
    { id: '1h', label: '1h' },
    { id: '6h', label: '6h' },
    { id: '24h', label: '24h' },
    { id: '7d', label: '7d' },
  ];

  const levelOptions: readonly { id: string; label: string }[] = [
    { id: '', label: 'All levels' },
    { id: 'error', label: 'Error' },
    { id: 'warn', label: 'Warn' },
    { id: 'info', label: 'Info' },
  ];

  let draftQuery = $state('');
  let lastSyncedQuery = $state('');
  let expandedKey = $state<string | null>(null);

  $effect(() => {
    if (queryText !== lastSyncedQuery) {
      draftQuery = queryText;
      lastSyncedQuery = queryText;
    }
  });

  const sourceOptions = $derived.by(() => {
    const out: { id: string; label: string }[] = [{ id: '', label: 'All sources' }];

    for (const src of logs.filters.sources) {
      if (src) {
        out.push({ id: src, label: src });
      }
    }

    return out;
  });

  function rowTime(row: JsonObject) {
    return (
      getStringProp(row, '_time') ||
      getStringProp(row, 'timestamp') ||
      getStringProp(row, 'created_at')
    );
  }

  function rowLevel(row: JsonObject) {
    return getStringProp(row, 'level') || getStringProp(row, 'status') || 'info';
  }

  function rowService(row: JsonObject) {
    return getStringProp(row, 'service') || getStringProp(row, 'source') || 'fleet';
  }

  function rowMessage(row: JsonObject) {
    return (
      getStringProp(row, '_msg') ||
      getStringProp(row, 'message') ||
      getStringProp(row, 'msg') ||
      getStringProp(row, 'error') ||
      JSON.stringify(row)
    );
  }

  function rowKey(row: JsonObject, idx: number) {
    return `${idx}-${rowTime(row)}-${rowService(row)}`;
  }

  function prettyJson(row: JsonObject) {
    return JSON.stringify(row, null, 2);
  }

  function handleSubmit(ev: SubmitEvent) {
    ev.preventDefault();
    onSubmitQuery(draftQuery.trim());
  }
</script>

<Card as="section" className="mb-4">
  <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
    <FilterChips
      items={windowOptions}
      active={win}
      ariaLabel="Log search window"
      onSelect={onSelectWindow}
    />

    <FilterChips
      items={levelOptions}
      active={level}
      ariaLabel="Log level filter"
      onSelect={onSelectLevel}
    />
  </div>

  {#if sourceOptions.length > 1}
    <div class="mb-3">
      <FilterChips
        items={sourceOptions}
        active={source}
        ariaLabel="Log source filter"
        onSelect={onSelectSource}
      />
    </div>
  {/if}

  <form class="flex flex-wrap items-center gap-2" onsubmit={handleSubmit}>
    <select
      class={`${SELECT_CLS} max-w-[180px]`}
      aria-label="Filter logs by service"
      value={service}
      onchange={(e) => onSelectService(e.currentTarget.value)}
    >
      <option value="">All services</option>
      {#each logs.filters.services as svc (svc)}
        <option value={svc}>{svc}</option>
      {/each}
    </select>

    <select
      class={`${SELECT_CLS} max-w-[180px]`}
      aria-label="Filter logs by plugin"
      value={plugin}
      onchange={(e) => onSelectPlugin(e.currentTarget.value)}
    >
      <option value="">All plugins</option>
      {#each logs.filters.plugins as plg (plg)}
        <option value={plg}>{plg}</option>
      {/each}
    </select>

    <input
      type="search"
      class={`${INPUT_CLS} min-w-[220px] flex-1 font-mono`}
      aria-label="LogsQL or text search"
      placeholder="Search logs or enter LogsQL filter…"
      bind:value={draftQuery}
    />

    <button type="submit" class="btn btn-sm btn-primary" disabled={loading}>
      {loading ? 'Searching…' : 'Search'}
    </button>

    {#if queryText || level || source || service || plugin}
      <button
        type="button"
        class="btn btn-sm"
        onclick={() => {
          draftQuery = '';
          onSelectLevel('');
          onSelectSource('');
          onSelectService('');
          onSelectPlugin('');
          onSubmitQuery('');
        }}
      >
        Clear
      </button>
    {/if}
  </form>

  {#if logs.query}
    <div class="mt-2 font-mono text-[11.5px] text-text-soft">
      Query: {logs.query}
    </div>
  {/if}
</Card>

{#if logs.stats.length > 0}
  <Section title="Log Volume Breakdown" subtitle="Top stream counts by service, plugin, and severity in this window">
    <div class="flex flex-wrap gap-2">
      {#each logs.stats as bucket (`${bucket.service}-${bucket.plugin || ''}-${bucket.level}`)}
        <button
          type="button"
          class="inline-flex cursor-pointer items-center gap-2 rounded-[8px] border border-border bg-surface px-2.5 py-1.5 text-[12px] text-text transition-colors hover:border-accent"
          onclick={() => {
            onSelectService(bucket.service);
            if (bucket.plugin) {
              onSelectPlugin(bucket.plugin);
            }
            if (bucket.level) {
              onSelectLevel(bucket.level);
            }
          }}
        >
          <span class="font-mono font-semibold">{bucket.service}</span>
          {#if bucket.plugin}
            <span class="font-mono text-text-soft">/{bucket.plugin}</span>
          {/if}
          <Badge text={bucket.level || 'info'} variant={healthBadgeVariant(bucket.level || 'info')} />
          <span class="font-mono text-text-muted">{bucket.rows.toLocaleString()}</span>
        </button>
      {/each}
    </div>
  </Section>
{/if}

<Section title="Log Events" subtitle={`${logs.rows.length} matching records in VictoriaLogs`}>
  {#if logs.rows.length === 0}
    <EmptyState description="No matching log records found for this query and time window." />
  {:else}
    <div class="flex flex-col gap-2">
      {#each logs.rows as row, idx (rowKey(row, idx))}
        {@const key = rowKey(row, idx)}
        {@const expanded = expandedKey === key}
        {@const ts = rowTime(row)}
        {@const lvl = rowLevel(row)}
        {@const svc = rowService(row)}
        {@const plg = getStringProp(row, 'plugin')}
        {@const src = getStringProp(row, 'source')}
        <Card padding="compact">
          <div class="flex flex-wrap items-start justify-between gap-2">
            <button
              type="button"
              class="flex min-w-0 flex-1 cursor-pointer flex-wrap items-center gap-2 border-0 bg-transparent p-0 text-left"
              aria-expanded={expanded}
              onclick={() => {
                expandedKey = expanded ? null : key;
              }}
            >
              <span class="font-mono text-[11.5px] text-text-soft whitespace-nowrap">
                {ts ? relTime(ts) : '—'}
              </span>
              <Badge text={lvl} variant={healthBadgeVariant(lvl)} />
              <span class="font-mono text-[12px] font-semibold text-text">{svc}</span>
              {#if plg}
                <Badge text={plg} variant="neutral" />
              {/if}
              {#if src}
                <span class="font-mono text-[11.5px] text-text-soft">{src}</span>
              {/if}
              <span class="min-w-0 flex-1 truncate font-mono text-[12px] text-text-muted">
                {rowMessage(row)}
              </span>
            </button>

            <button
              type="button"
              class="btn btn-sm"
              onclick={() => {
                expandedKey = expanded ? null : key;
              }}
            >
              {expanded ? 'Hide' : 'Inspect'}
            </button>
          </div>

          {#if expanded}
            {@const rawJson = prettyJson(row)}
            <div class="mt-2 border-t border-border-subtle pt-2">
              <div class="mb-1.5 flex items-center justify-between gap-2">
                <span class="font-mono text-[11.5px] text-text-soft">
                  {ts || 'Timestamp unavailable'}
                </span>
                <CopyButton text={rawJson} label="Copy JSON" />
              </div>
              <pre class={`${CODE_PRE_CLS} max-h-[320px] overflow-auto`}>{rawJson}</pre>
            </div>
          {/if}
        </Card>
      {/each}
    </div>
  {/if}
</Section>
