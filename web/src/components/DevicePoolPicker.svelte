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

<div class="chips-row">
  {#each pool as devName (devName)}
    {@const active = currentSelected.includes(devName)}
    <button
      type="button"
      class={`chip${active ? " active" : ""}`}
      onclick={() => toggleDevice(devName)}
    >
      {labelForDevice(devName)}
    </button>
  {/each}
  {#if currentSelected.length === 0}
    <span class="small muted">{formatDefaultPoolHint(defaultDevices)}</span>
  {/if}
</div>
