<script lang="ts">
  import type {
    FilterOptions,
    TelemetryLaneFilter,
    TelemetryWindow,
  } from '../../lib/telemetry';
  import { SELECT_CLS } from '../../lib/uiClasses';
  import Card from '../ui/Card.svelte';
  import FilterChips from '../ui/FilterChips.svelte';

  interface Props {
    win: TelemetryWindow;
    lane: TelemetryLaneFilter;
    moduleName: string;
    streamName: string;
    modelName: string;
    filters: FilterOptions;
    onSelectWindow: (next: TelemetryWindow) => void;
    onSelectLane: (next: TelemetryLaneFilter) => void;
    onSelectModule: (next: string) => void;
    onSelectStream: (next: string) => void;
    onSelectModel: (next: string) => void;
    onClear: () => void;
  }

  let {
    win,
    lane,
    moduleName,
    streamName,
    modelName,
    filters,
    onSelectWindow,
    onSelectLane,
    onSelectModule,
    onSelectStream,
    onSelectModel,
    onClear,
  }: Props = $props();

  const windowOptions: readonly { id: TelemetryWindow; label: string }[] = [
    { id: '1h', label: '1h' },
    { id: '6h', label: '6h' },
    { id: '24h', label: '24h' },
    { id: '7d', label: '7d' },
    { id: '30d', label: '30d' },
  ];

  const laneOptions: readonly { id: TelemetryLaneFilter; label: string }[] = [
    { id: '', label: 'All lanes' },
    { id: 'foreground', label: 'Foreground' },
    { id: 'background', label: 'Background' },
    { id: 'probe', label: 'Probe' },
  ];
</script>

<Card as="section" className="mb-4">
  <div class="flex flex-wrap items-center justify-between gap-2">
    <FilterChips
      items={windowOptions}
      active={win}
      ariaLabel="Inference window"
      onSelect={onSelectWindow}
    />

    <FilterChips
      items={laneOptions}
      active={lane}
      ariaLabel="Inference lane filter"
      onSelect={onSelectLane}
    />
  </div>

  <div class="mt-2.5 flex flex-wrap items-center gap-2">
    <select
      class={`${SELECT_CLS} max-w-[180px]`}
      aria-label="Filter by module"
      value={moduleName}
      onchange={(e) => onSelectModule(e.currentTarget.value)}
    >
      <option value="">All modules</option>
      {#each filters.modules as mod (mod)}
        <option value={mod}>{mod}</option>
      {/each}
    </select>

    <select
      class={`${SELECT_CLS} max-w-[190px]`}
      aria-label="Filter by stream"
      value={streamName}
      onchange={(e) => onSelectStream(e.currentTarget.value)}
    >
      <option value="">All streams</option>
      {#each filters.streams as strm (strm)}
        <option value={strm}>{strm}</option>
      {/each}
    </select>

    <select
      class={`${SELECT_CLS} max-w-[230px]`}
      aria-label="Filter by model"
      value={modelName}
      onchange={(e) => onSelectModel(e.currentTarget.value)}
    >
      <option value="">All models</option>
      {#each filters.models as mdl (mdl)}
        <option value={mdl}>{mdl}</option>
      {/each}
    </select>

    {#if lane || moduleName || streamName || modelName}
      <button type="button" class="btn btn-sm" onclick={onClear}>
        Clear filters
      </button>
    {/if}
  </div>
</Card>
