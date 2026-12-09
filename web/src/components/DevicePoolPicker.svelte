<script lang="ts">
  import { formatDefaultPoolHint } from "../lib/api";

  interface Props {
    pool: string[];
    selected: string[];
    defaultDevices?: string[];
    labelForDevice?: (devName: string) => string;
    onChange: (next: string[]) => void;
  }

  let {
    pool = [],
    selected = [],
    defaultDevices = [],
    labelForDevice = (d) => d,
    onChange,
  }: Props = $props();

  const currentSelected = $derived(pool.filter((d) => selected.includes(d)));

  function toggleDevice(devName: string) {
    const cur = new Set(currentSelected);

    if (cur.has(devName)) {
      cur.delete(devName);
    } else {
      cur.add(devName);
    }

    onChange(pool.filter((d) => cur.has(d)));
  }
</script>

<div class="flex flex-wrap items-center gap-1.5">
  {#each pool as devName (devName)}
    {@const active = currentSelected.includes(devName)}
    <button
      type="button"
      class={`cursor-pointer rounded-full border px-3 py-[5px] text-xs font-medium transition-[background-color,border-color,color,box-shadow] duration-150 ${active ? "border-accent bg-accent text-accent-fg shadow-btn" : "border-border-subtle bg-surface text-text-muted hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))] hover:bg-surface-alt hover:text-text"}`}
      onclick={() => toggleDevice(devName)}
    >
      {labelForDevice(devName)}
    </button>
  {/each}
  {#if currentSelected.length === 0}
    <span class="text-xs text-text-soft">{formatDefaultPoolHint(defaultDevices)}</span>
  {/if}
</div>
