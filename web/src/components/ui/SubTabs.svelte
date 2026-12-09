<script lang="ts" generics="T extends string">
  import { SUBTAB_BAR_CLS, subtabCls } from "../../lib/uiClasses";

  interface TabItem<K extends string> {
    id: K;
    label: string;
    count?: number | null;
  }

  interface Props {
    tabs: readonly TabItem<T>[];
    active: T;
    ariaLabel: string;
    onSelect: (id: T) => void;
    className?: string;
  }

  let { tabs, active, ariaLabel, onSelect, className = "" }: Props = $props();
</script>

<div
  class={`${SUBTAB_BAR_CLS} max-md:snap-x max-md:[&::-webkit-scrollbar]:hidden${className ? ` ${className}` : ""}`}
  role="tablist"
  aria-label={ariaLabel}
>
  {#each tabs as tab (tab.id)}
    <button
      type="button"
      role="tab"
      aria-selected={tab.id === active}
      class={`${subtabCls(tab.id === active)} min-h-[36px] max-md:min-h-[40px] max-md:snap-start`}
      onclick={() => onSelect(tab.id)}
    >
      <span>{tab.label}</span>
      {#if tab.count !== undefined && tab.count !== null}
        <span class="font-mono text-[11px] opacity-80">{tab.count}</span>
      {/if}
    </button>
  {/each}
</div>
