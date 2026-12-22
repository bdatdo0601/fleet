<script lang="ts">
  import { buildLogRowKey, LOG_TABLE_GRID_CLS } from '../../lib/logStream';
  import { healthBadgeVariant, type LogsExplorer, type LogsWindow } from '../../lib/telemetry';
  import { INPUT_CLS, SELECT_CLS } from '../../lib/uiClasses';
  import Badge from '../Badge.svelte';
  import Card from '../ui/Card.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import FilterChips from '../ui/FilterChips.svelte';
  import VirtualList from '../ui/VirtualList.svelte';
  import LogRowCard from './LogRowCard.svelte';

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
  let expandedKeys = $state<Set<string>>(new Set());
  let statsExpanded = $state(false);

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

  const visibleStats = $derived(statsExpanded ? logs.stats : logs.stats.slice(0, 8));

  function toggleRow(key: string) {
    const next = new Set(expandedKeys);

    if (next.has(key)) {
      next.delete(key);
    } else {
      next.add(key);
    }

    expandedKeys = next;
  }

  function handleSubmit(ev: SubmitEvent) {
    ev.preventDefault();
    onSubmitQuery(draftQuery.trim());
  }

  function appendFieldFilter(expr: string) {
    const base = draftQuery.trim();
    const next = base ? `${base} AND ${expr}` : expr;

    draftQuery = next;
    onSubmitQuery(next);
  }
</script>

<Card as="section" className="mb-3.5">
  <div class="mb-2.5 flex flex-wrap items-center justify-between gap-2">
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
    <div class="mb-2.5">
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

  {#if logs.stats.length > 0}
    <div class="mt-2.5 flex flex-wrap items-center gap-1.5 border-t border-border-subtle/70 pt-2.5">
      <span class="mr-1 text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">
        Streams
      </span>
      {#each visibleStats as bucket (`${bucket.service}-${bucket.plugin || ''}-${bucket.level}`)}
        <button
          type="button"
          class="inline-flex cursor-pointer items-center gap-1.5 rounded-[7px] border border-border-subtle bg-surface-alt px-2 py-0.5 text-[11.5px] text-text transition-colors hover:border-accent"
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
          <span class="font-mono tabular-nums text-text-muted">{bucket.rows.toLocaleString()}</span>
        </button>
      {/each}
      {#if logs.stats.length > 8}
        <button
          type="button"
          class="btn btn-sm"
          onclick={() => {
            statsExpanded = !statsExpanded;
          }}
        >
          {statsExpanded ? 'Show fewer' : `+${logs.stats.length - 8} more`}
        </button>
      {/if}
    </div>
  {/if}
</Card>

<section
  aria-label="VictoriaLogs event stream"
  class="relative flex min-h-0 flex-col overflow-hidden rounded-[12px] border border-border-subtle bg-surface shadow-card"
>
  <div class="flex flex-wrap items-center justify-between gap-2 border-b border-border-subtle bg-surface-alt/60 px-3 py-2 text-[11.5px]">
    <div class="flex flex-wrap items-center gap-2 font-mono text-text-soft">
      <span class="font-semibold text-text">Log Explorer</span>
      <span>·</span>
      <span class="tabular-nums">{logs.rows.length.toLocaleString()} rows</span>
      {#if logs.query}
        <span class="max-w-[420px] truncate text-text-soft" title={logs.query}>
          · {logs.query}
        </span>
      {/if}
    </div>
    {#if expandedKeys.size > 0}
      <button
        type="button"
        class="btn btn-sm"
        onclick={() => {
          expandedKeys = new Set();
        }}
      >
        Collapse all ({expandedKeys.size})
      </button>
    {/if}
  </div>

  <VirtualList
    items={logs.rows}
    getKey={buildLogRowKey}
    {expandedKeys}
    collapsedEstimateDesktop={34}
    collapsedEstimateMobile={56}
    expandedEstimateDesktop={164}
    expandedEstimateMobile={200}
    initialViewportHeight={560}
    scrollContainerClass="h-[62dvh] min-h-[380px] max-h-[760px]"
    dataContainer="logs"
  >
    {#snippet header()}
      <div
        class={`${LOG_TABLE_GRID_CLS} max-md:hidden sticky top-0 z-10 h-8 border-b border-border bg-surface-alt/95 backdrop-blur-[6px] text-[10.5px] font-semibold uppercase tracking-[0.05em] text-text-soft`}
      >
        <span aria-hidden="true"></span>
        <span>Time</span>
        <span>Level</span>
        <span>Service</span>
        <span>Source</span>
        <span>Message</span>
      </div>
    {/snippet}

    {#snippet empty()}
      <div class="p-4">
        <EmptyState description="No matching log records found for this query and time window." />
      </div>
    {/snippet}

    {#snippet row(item, key, measureRowHeight)}
      <LogRowCard
        row={item}
        rowKey={key}
        expanded={expandedKeys.has(key)}
        onToggle={toggleRow}
        onMeasure={measureRowHeight}
        onFilterField={appendFieldFilter}
      />
    {/snippet}

    {#snippet footer()}
      <div class="flex items-center justify-center gap-2 border-t border-border-subtle/60 bg-surface-alt/35 px-3 py-2 text-[11px] font-mono text-text-soft">
        Showing {logs.rows.length.toLocaleString()} newest records{logs.limit ? ` (limit ${logs.limit})` : ''}
      </div>
    {/snippet}
  </VirtualList>
</section>
