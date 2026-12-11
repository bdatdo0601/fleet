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
  let tablistEl = $state<HTMLDivElement | null>(null);

  function handleTabKeydown(ev: KeyboardEvent, idx: number) {
    if (tabs.length === 0) {
      return;
    }

    let nextIdx = -1;

    if (ev.key === "ArrowRight") {
      nextIdx = (idx + 1) % tabs.length;
    } else if (ev.key === "ArrowLeft") {
      nextIdx = (idx - 1 + tabs.length) % tabs.length;
    } else if (ev.key === "Home") {
      nextIdx = 0;
    } else if (ev.key === "End") {
      nextIdx = tabs.length - 1;
    }

    if (nextIdx < 0) {
      return;
    }

    ev.preventDefault();
    onSelect(tabs[nextIdx].id);
    const buttons = tablistEl?.querySelectorAll<HTMLButtonElement>('[role="tab"]');
    buttons?.[nextIdx]?.focus();
  }
</script>

<div
  bind:this={tablistEl}
  class={`${SUBTAB_BAR_CLS} max-md:snap-x max-md:[&::-webkit-scrollbar]:hidden${className ? ` ${className}` : ""}`}
  role="tablist"
  aria-label={ariaLabel}
>
  {#each tabs as tab, idx (tab.id)}
    <button
      type="button"
      role="tab"
      aria-selected={tab.id === active}
      tabindex={tab.id === active ? 0 : -1}
      class={`${subtabCls(tab.id === active)} min-h-[36px] max-md:min-h-[40px] max-md:snap-start`}
      onclick={() => onSelect(tab.id)}
      onkeydown={(ev) => handleTabKeydown(ev, idx)}
    >
      <span>{tab.label}</span>
      {#if tab.count !== undefined && tab.count !== null}
        <span class="font-mono text-[11px] opacity-80">{tab.count}</span>
      {/if}
    </button>
  {/each}
</div>
