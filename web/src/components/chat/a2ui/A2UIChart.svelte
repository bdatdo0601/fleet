<script lang="ts">
  import type { A2UITone } from "../../../lib/chat/a2ui";
  import { A2UI_EMPTY_CLS, toneText } from "../../../lib/chat/a2uiStyle";
  import { isNumber, isString, type JsonValue } from "../../../lib/decode";

  interface Props {
    title: string;
    values: JsonValue;
    labels: JsonValue;
    variant: string;
    tone: A2UITone;
  }

  let { title, values, labels, variant, tone }: Props = $props();

  const compact = $derived(variant === "sparkline");

  const bars = $derived(variant === "bar");

  const series = $derived(
    Array.isArray(values) && values.length <= 120 &&
    values.every((v): v is number => isNumber(v) && Number.isFinite(v)) ? values : [],
  );

  const high = $derived(Math.max(0, ...series));

  const low = $derived(Math.min(0, ...series));

  const scale = $derived(Math.max(high, -low) || 1);

  const height = $derived(compact ? 44 : 124);

  const step = $derived(400 / (series.length || 1));

  const width = $derived(Math.min(48, step * 0.68));

  function y(value: number) {
    const span = high / scale - low / scale;

    return span ? 5 + (height - 10) * ((high / scale - value / scale) / span) : height / 2;
  }

  const baseline = $derived(y(0));

  const points = $derived(series.map((value, i) => ({
    x: bars || series.length === 1 ? (i + 0.5) * step : 5 + (390 * i) / (series.length - 1),
    y: y(value),
    value,
    label: Array.isArray(labels) && isString(labels[i]) ? labels[i] : String(i + 1),
  })));

  const description = $derived(points.map((p) => `${p.label}: ${p.value}`).join(", "));
</script>

{#if points.length === 0}
  <div class={A2UI_EMPTY_CLS}>{title} — No chart data</div>
{:else}
  <figure class="min-w-0 flex-[1_1_auto] rounded-[12px] border border-border-subtle bg-surface/75 p-3">
    <figcaption class="mb-2 flex flex-wrap items-baseline justify-between gap-2 text-[13px] font-semibold">
      {title}
      <span class={["font-mono text-sm", toneText[tone]]}>
        <span class="font-sans text-xs font-normal text-text-muted">Latest</span>
        {series.at(-1)}
      </span>
    </figcaption>
    <svg
      class={["block w-full", compact ? "h-12" : "h-36", toneText[tone]]}
      viewBox={`0 0 400 ${height}`}
      preserveAspectRatio="none"
      role="img"
      aria-label={`${title} ${variant} chart. ${description}`}
    >
      {#if !compact}
        {#each [5, height / 2, height - 5] as tick (tick)}
          <line x1="0" x2="400" y1={tick} y2={tick} class="stroke-border-subtle" stroke-dasharray="3 4" />
        {/each}
        <line x1="0" x2="400" y1={baseline} y2={baseline} class="stroke-border-strong" />
      {/if}
      {#if bars}
        {#each points as p, i (i)}
          <rect x={p.x - width/2} y={Math.min(baseline,p.y)} {width} height={Math.abs(baseline-p.y)}
            rx={Math.min(4,width/4)} class="fill-current opacity-80 hover:opacity-100">
            <title>{p.label} · {p.value}</title>
          </rect>
        {/each}
      {:else}
        <polyline points={points.map((p) => `${p.x},${p.y}`).join(" ")} fill="none" stroke="currentColor"
          stroke-width="2.5" vector-effect="non-scaling-stroke" stroke-linecap="round" stroke-linejoin="round" />
        {#each points as p, i (i)}
          {#if (!compact && points.length <= 32) || i === points.length - 1}
            <circle cx={p.x} cy={p.y} r="3.5" class="fill-current stroke-surface" stroke-width="1.5">
              <title>{p.label} · {p.value}</title>
            </circle>
          {/if}
        {/each}
      {/if}
    </svg>
    {#if !compact}
      <div class="mt-1 flex justify-between gap-1 text-center text-xs text-text-muted">
        {#each points as p, i (i)}
          {#if points.length <= 6 || i === 0 || i === points.length - 1}
            <div class={["min-w-0", bars && points.length <= 6 && "flex-1"]}>
              <div class="truncate" title={p.label}>{p.label}</div>
              <div class="font-mono text-text">{p.value}</div>
            </div>
          {/if}
        {/each}
      </div>
    {/if}
    {#if points.length > 6 && !compact}
      <details class="mt-1 text-xs">
        <summary class="cursor-pointer py-2 font-medium text-accent-text max-md:min-h-[42px]">All {points.length} values</summary>
        <dl class="max-h-44 divide-y divide-border-subtle overflow-auto">
          {#each points as p, i (i)}
            <div class="flex justify-between gap-2 py-1">
              <dt class="text-text-muted">{p.label}</dt>
              <dd class="font-mono">{p.value}</dd>
            </div>
          {/each}
        </dl>
      </details>
    {/if}
  </figure>
{/if}
