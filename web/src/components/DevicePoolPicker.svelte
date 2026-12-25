<script lang="ts">
  import { formatDefaultPoolHint } from "../lib/api";

  export interface DevicePoolMeta {
    online: boolean;
    count: number;
  }

  interface Props {
    pool: string[];
    selected: string[];
    defaultDevices?: string[];
    labelForDevice?: (devName: string) => string;
    metaForDevice?: (devName: string) => DevicePoolMeta | null;
    onChange: (next: string[]) => void;
  }

  let {
    pool = [],
    selected = [],
    defaultDevices = [],
    labelForDevice = (d) => d,
    metaForDevice = undefined,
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

  function clearSelection() {
    onChange([]);
  }
</script>

<div class="flex flex-col gap-2 min-w-0">
  <div class="flex flex-wrap items-center gap-2">
    {#each pool as devName (devName)}
      {@const active = currentSelected.includes(devName)}
      {@const meta = metaForDevice ? metaForDevice(devName) : null}
      <button
        type="button"
        aria-pressed={active ? "true" : "false"}
        title={labelForDevice(devName)}
        class={`inline-flex min-h-[38px] max-md:min-h-[42px] max-w-full min-w-0 items-center gap-2 rounded-[10px] border px-3 py-1.5 text-xs font-medium cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-150 ${
          active
            ? "border-accent bg-accent text-accent-fg shadow-btn"
            : "border-border-subtle bg-surface text-text hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))] hover:bg-surface-alt"
        }`}
        onclick={() => toggleDevice(devName)}
      >
        {#if meta}
          <span
            aria-hidden="true"
            class={`size-2 flex-none rounded-full ${
              active
                ? meta.online
                  ? "bg-accent-fg"
                  : "bg-accent-fg/45"
                : meta.online
                  ? "bg-ok"
                  : "bg-text-soft/45"
            }`}
          ></span>
          <span class="truncate font-semibold">{devName}</span>
          <span
            class={`flex-none rounded-full px-1.5 py-0.25 font-mono text-[11px] leading-tight ${
              active ? "bg-accent-fg/18 text-accent-fg" : "bg-surface-alt text-text-muted"
            }`}
          >
            {meta.count}
          </span>
        {:else}
          <span class="truncate">{labelForDevice(devName)}</span>
        {/if}
      </button>
    {/each}
  </div>

  {#if currentSelected.length === 0}
    <div class="text-xs text-text-soft">
      Using {formatDefaultPoolHint(defaultDevices)}
    </div>
  {:else if defaultDevices.length > 0}
    <div class="flex items-center justify-between gap-2 text-xs text-text-soft">
      <span class="min-w-0 truncate">Targeting {currentSelected.join(", ")}</span>
      <button
        type="button"
        class="flex-none cursor-pointer border-0 bg-transparent p-0 text-xs font-medium text-accent-text hover:underline"
        onclick={clearSelection}
      >
        Use auto pool
      </button>
    </div>
  {/if}
</div>
