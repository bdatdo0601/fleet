<script lang="ts" generics="T extends string">
  import { chipCls } from "../../lib/uiClasses";

  interface FilterChipItem<K extends string> {
    id: K;
    label: string;
    count?: number | null;
  }

  interface Props {
    items: readonly FilterChipItem<T>[];
    active: T;
    ariaLabel?: string;
    onSelect: (id: T) => void;
    className?: string;
  }

  let { items, active, ariaLabel = "", onSelect, className = "" }: Props = $props();
</script>

<fieldset
  class={`border-0 m-0 p-0 flex flex-wrap items-center gap-1.5${className ? ` ${className}` : ""}`}
  aria-label={ariaLabel || "Filters"}
>
  {#each items as item (item.id)}
    <button
      type="button"
      class={`${chipCls(item.id === active)} min-h-[34px] max-md:min-h-[38px] inline-flex items-center gap-1.5`}
      aria-pressed={item.id === active}
      onclick={() => onSelect(item.id)}
    >
      <span>{item.label}</span>
      {#if item.count !== undefined && item.count !== null}
        <span class="font-mono text-[11px] opacity-80">{item.count}</span>
      {/if}
    </button>
  {/each}
</fieldset>
