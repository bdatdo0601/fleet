<script lang="ts" generics="T extends { timestamp: string }, M extends string">
  import type { Snippet } from 'svelte';
  import {
    chartSlotGeometry,
    formatChartTime,
    TIMELINE_CHART_GEOMETRY,
  } from '../../lib/telemetry';
  import Card from '../ui/Card.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import FilterChips from '../ui/FilterChips.svelte';

  interface Props {
    title: string;
    subtitle: string;
    items: readonly T[];
    modes: readonly { id: M; label: string }[];
    activeMode: M;
    onSelectMode: (next: M) => void;
    modeAriaLabel: string;
    chartAriaLabel: string;
    emptyDescription: string;
    yMaxLabel?: string;
    inspectLabelPrefix?: string;
    clearOnLeave?: boolean;
    readout: Snippet<[T]>;
    series: Snippet;
    legend?: Snippet;
  }

  let {
    title,
    subtitle,
    items,
    modes,
    activeMode,
    onSelectMode,
    modeAriaLabel,
    chartAriaLabel,
    emptyDescription,
    yMaxLabel = '',
    inspectLabelPrefix = 'Inspect',
    clearOnLeave = false,
    readout,
    series,
    legend,
  }: Props = $props();

  const { svgW, svgH, padL, padR, padT, plotH } = TIMELINE_CHART_GEOMETRY;

  let hoveredIdx = $state<number | null>(null);

  const slots = $derived(chartSlotGeometry(items.length));

  const activeItem = $derived(
    hoveredIdx !== null && hoveredIdx >= 0 && hoveredIdx < items.length
      ? items[hoveredIdx]
      : items.length > 0
        ? items[items.length - 1]
        : null
  );

  const tickStep = $derived(Math.max(1, Math.floor(items.length / 5)));
</script>

<Card as="section" className="mb-4">
  <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
    <div>
      <h2 class="m-0 text-[15px] font-semibold text-text">{title}</h2>
      <p class="m-0 mt-0.5 text-[12px] text-text-soft">{subtitle}</p>
    </div>

    <FilterChips
      items={modes}
      active={activeMode}
      ariaLabel={modeAriaLabel}
      onSelect={onSelectMode}
    />
  </div>

  {#if items.length === 0}
    <EmptyState description={emptyDescription} />
  {:else}
    {#if activeItem}
      <div
        class="mb-2.5 flex flex-wrap items-center justify-between gap-2 rounded-[8px] border border-border-subtle bg-surface-alt px-3 py-1.5 text-[12px]"
      >
        <span class="font-mono font-semibold text-text">{formatChartTime(activeItem.timestamp)}</span>
        <div class="flex flex-wrap items-center gap-3 font-mono text-text-muted">
          {@render readout(activeItem)}
        </div>
      </div>
    {/if}

    <div class="relative w-full overflow-x-auto">
      <svg
        viewBox={`0 0 ${svgW} ${svgH}`}
        class="h-[190px] w-full min-w-[440px] select-none"
        role="img"
        aria-label={chartAriaLabel}
      >
        <line x1={padL} y1={padT + plotH} x2={svgW - padR} y2={padT + plotH} stroke="var(--border)" stroke-width="1" />
        <line
          x1={padL}
          y1={padT + plotH / 2}
          x2={svgW - padR}
          y2={padT + plotH / 2}
          stroke="var(--border-subtle)"
          stroke-dasharray="3 3"
          stroke-width="1"
        />
        {#if yMaxLabel}
          <text
            x={padL + 2}
            y={padT + 10}
            fill="var(--text-soft)"
            font-size="10"
            font-family="var(--font-mono)"
          >
            {yMaxLabel}
          </text>
        {/if}

        {@render series()}

        {#each items as item, idx (idx)}
          {#if idx === 0 || idx === items.length - 1 || idx % tickStep === 0}
            <text
              x={slots.cxAt(idx)}
              y={svgH - 6}
              text-anchor="middle"
              fill="var(--text-soft)"
              font-size="10"
              font-family="var(--font-mono)"
            >
              {formatChartTime(item.timestamp)}
            </text>
          {/if}
        {/each}
      </svg>

      <div class="pointer-events-auto absolute inset-x-2 top-[14px] bottom-[26px] flex min-w-[424px]">
        {#each items as item, idx (idx)}
          <button
            type="button"
            class="h-full flex-1 cursor-crosshair border-0 bg-transparent p-0 focus-visible:bg-accent-soft/30 focus-visible:outline-none"
            aria-label={`${inspectLabelPrefix} ${formatChartTime(item.timestamp)}`}
            onmouseenter={() => {
              hoveredIdx = idx;
            }}
            onfocus={() => {
              hoveredIdx = idx;
            }}
            onclick={() => {
              hoveredIdx = idx;
            }}
            onmouseleave={() => {
              if (clearOnLeave && hoveredIdx === idx) {
                hoveredIdx = null;
              }
            }}
          ></button>
        {/each}
      </div>
    </div>

    {#if legend}
      <div class="mt-2 flex flex-wrap items-center gap-4 text-[11.5px] text-text-soft">
        {@render legend()}
      </div>
    {/if}
  {/if}
</Card>
