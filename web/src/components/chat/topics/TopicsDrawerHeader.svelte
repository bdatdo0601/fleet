<script lang="ts">
  import { tick } from "svelte";
  import type { ChatDrawerTab } from "../../../lib/chat/topics";
  import SvgIcon from "../../SvgIcon.svelte";

  interface Props {
    hasTabs: boolean;
    visibleTabs: ChatDrawerTab[];
    effectiveTab: ChatDrawerTab;
    headerTitle: string;
    briefingTabDotClass: string;
    topicsTabDotClass: string;
    sessionsTabDotClass: string;
    briefingCount: number;
    ongoingTopicsCount: number;
    sessionsCount: number;
    onSelectTab: (tab: ChatDrawerTab) => void;
    onCloseDrawer: () => void;
  }

  let {
    hasTabs,
    visibleTabs,
    effectiveTab,
    headerTitle,
    briefingTabDotClass,
    topicsTabDotClass,
    sessionsTabDotClass,
    briefingCount,
    ongoingTopicsCount,
    sessionsCount,
    onSelectTab,
    onCloseDrawer,
  }: Props = $props();

  const tabs = $derived({
    briefing: { label: "Briefing", dot: briefingTabDotClass, count: briefingCount },
    topics: { label: "Topics", dot: topicsTabDotClass, count: ongoingTopicsCount },
    sessions: { label: "Sessions", dot: sessionsTabDotClass, count: sessionsCount },
  });

  let tabList = $state<HTMLDivElement>();
  let closeBtn: HTMLButtonElement;

  export function pickFocusTarget() {
    return tabList?.querySelector<HTMLButtonElement>('[aria-selected="true"]') ?? closeBtn;
  }

  async function handleTabKeydown(ev: KeyboardEvent) {
    const index = visibleTabs.indexOf(effectiveTab);
    const count = visibleTabs.length;

    if (count <= 1 || index < 0) {
      return;
    }

    let next: number;

    if (ev.key === "ArrowRight") {
      next = (index + 1) % count;
    } else if (ev.key === "ArrowLeft") {
      next = (index - 1 + count) % count;
    } else if (ev.key === "Home") {
      next = 0;
    } else if (ev.key === "End") {
      next = count - 1;
    } else {
      return;
    }

    ev.preventDefault();
    onSelectTab(visibleTabs[next]);
    await tick();
    pickFocusTarget()?.focus();
  }
</script>

<div class="shrink-0 flex items-center justify-between gap-1 px-2 py-2 border-b border-border">
  {#if hasTabs}
    <div
      bind:this={tabList}
      class="@container grid grid-flow-col auto-cols-fr gap-0.5 p-0.5 rounded-lg bg-bg border border-border min-w-0 flex-1"
      role="tablist"
      aria-label="Drawer sections"
      tabindex={-1}
      onkeydown={handleTabKeydown}
    >
      {#each visibleTabs as id (id)}
        {@const tab = tabs[id]}
        {@const active = effectiveTab === id}
        <button
          type="button"
          role="tab"
          class={`flex flex-wrap items-center justify-center content-center gap-x-1 rounded-md py-1.5 text-xs cursor-pointer max-md:min-h-10 ${active ? "bg-surface text-text font-semibold shadow-sm" : "bg-transparent text-text-muted font-medium hover:text-text"}`}
          aria-selected={active}
          tabindex={active ? 0 : -1}
          onclick={() => onSelectTab(id)}
        >
          <span>{tab.label}</span>
          {#if tab.count > 0}
            <span class="inline-flex items-center justify-center gap-1 text-[11px] text-text-muted tabular-nums @max-[275px]:basis-full">
              <span class={tab.dot}></span>
              {tab.count}
            </span>
          {:else}
            <span class={tab.dot}></span>
          {/if}
        </button>
      {/each}
    </div>
  {:else}
    <strong class="pl-1 truncate">{headerTitle}</strong>
  {/if}
  <button
    bind:this={closeBtn}
    type="button"
    class="grid place-items-center size-8 shrink-0 rounded-lg text-text-muted hover:bg-surface-alt hover:text-text cursor-pointer max-md:size-10"
    aria-label="Close drawer"
    onclick={onCloseDrawer}
  >
    <SvgIcon paths="M6 6l12 12M18 6 6 18" className="size-4" />
  </button>
</div>
