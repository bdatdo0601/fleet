<script module lang="ts">
  export interface ModalSidebarTab<K extends string = string> {
    readonly id: K;
    readonly label: string;
    readonly badge?: number;
  }
</script>

<script lang="ts" generics="T extends string">
  import type { Snippet } from "svelte";
  import { ALERT_DANGER_CLS } from "../../lib/uiClasses";

  interface Props {
    loading: boolean;
    loadingText?: string;
    loadError?: string;
    ready?: boolean;
    tabs: readonly ModalSidebarTab<T>[];
    activeTab: T;
    navLabel: string;
    rootEl?: HTMLDivElement | null;
    children: Snippet;
    footer: Snippet;
  }

  let {
    loading,
    loadingText = "Loading…",
    loadError = "",
    ready = true,
    tabs,
    activeTab = $bindable(),
    navLabel,
    rootEl = $bindable<HTMLDivElement | null>(null),
    children,
    footer,
  }: Props = $props();
</script>

<div bind:this={rootEl} class="flex flex-col flex-auto min-h-0">
  {#if loading}
    <div
      class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]"
    >
      {loadingText}
    </div>
  {:else if loadError}
    <div class="flex-auto min-w-0 min-h-0 p-4 max-md:p-3 overflow-y-auto [-webkit-overflow-scrolling:touch]">
      <div class={ALERT_DANGER_CLS}>{loadError}</div>
    </div>
  {:else if ready}
    <div class="flex flex-auto min-h-0 overflow-hidden max-md:flex-col">
      <div
        class="flex-[0_0_185px] max-md:flex-none flex flex-col max-md:flex-row max-md:flex-nowrap max-md:overflow-x-auto max-md:[scrollbar-width:none] max-md:[&::-webkit-scrollbar]:hidden gap-1 p-3 max-md:px-2.5 max-md:py-2 border-r max-md:border-r-0 max-md:border-b border-border-subtle max-md:border-border bg-surface-alt overflow-y-auto"
        role="tablist"
        aria-label={navLabel}
      >
        {#each tabs as tab (tab.id)}
          {@const selected = activeTab === tab.id}
          <button
            type="button"
            role="tab"
            class={`flex items-center justify-between w-full max-md:w-auto max-md:flex-none max-md:whitespace-nowrap text-left px-[11px] py-2 max-md:px-2.5 max-md:py-1.5 rounded-[8px] border font-[inherit] text-[13px] cursor-pointer transition-[background-color,color,border-color] duration-150 ${selected ? "bg-accent-soft border-[color-mix(in_srgb,var(--accent)_28%,transparent)] text-accent-text font-semibold" : "border-transparent bg-transparent text-text-muted font-medium hover:bg-surface hover:text-text"}`}
            data-modal-tab={tab.id}
            aria-selected={selected ? "true" : "false"}
            onclick={() => (activeTab = tab.id)}
          >
            <span>{tab.label}</span>
            {#if tab.badge !== undefined}
              <span class="badge badge-neutral">{tab.badge}</span>
            {/if}
          </button>
        {/each}
      </div>

      <div class="flex-auto min-w-0 min-h-0 p-4 max-md:p-3 overflow-y-auto [-webkit-overflow-scrolling:touch]">
        {@render children()}
      </div>
    </div>

    <div
      class="flex-none flex items-center justify-end gap-2 px-4 py-3 max-md:px-3.5 max-md:pt-2.5 max-md:pb-[calc(12px+env(safe-area-inset-bottom))] border-t border-border-subtle bg-surface"
    >
      {@render footer()}
    </div>
  {/if}
</div>
