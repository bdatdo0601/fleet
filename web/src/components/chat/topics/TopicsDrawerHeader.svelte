<script lang="ts">
  import { tick } from "svelte";
  import type { ChatDrawerTab } from "../../../lib/chat/topics";

  interface Props {
    hasTabs: boolean;
    hasBriefing: boolean;
    hasSessions: boolean;
    hasJobs: boolean;
    hideTopicsTab: boolean;
    visibleTabs: ChatDrawerTab[];
    effectiveTab: ChatDrawerTab;
    onBriefing: boolean;
    onTopics: boolean;
    onSessions: boolean;
    onJobs: boolean;
    headerTitle: string;
    briefingTabDotClass: string;
    topicsTabDotClass: string;
    sessionsTabDotClass: string;
    briefingCount: number;
    ongoingTopicsCount: number;
    sessionsCount: number;
    effectiveJobsCount: number;
    sessionsSpawnOpen: boolean;
    selectMode?: boolean;
    tidying?: boolean;
    onSelectTab: (tab: string) => void;
    onRefreshBriefingClick?: () => void;
    onCreateTopic?: () => void;
    onToggleSelectMode?: () => void;
    onTidyTopics?: () => void;
    onToggleSpawnSession?: () => void;
    onRefreshSessions?: () => void;
    onCreateJobClick: () => void;
    onRefreshJobsClick: () => void;
    onCloseDrawer: () => void;
  }

  let {
    hasTabs,
    hasBriefing,
    hasSessions,
    hasJobs,
    hideTopicsTab,
    visibleTabs,
    effectiveTab,
    onBriefing,
    onTopics,
    onSessions,
    onJobs,
    headerTitle,
    briefingTabDotClass,
    topicsTabDotClass,
    sessionsTabDotClass,
    briefingCount,
    ongoingTopicsCount,
    sessionsCount,
    effectiveJobsCount,
    sessionsSpawnOpen,
    selectMode = false,
    tidying = false,
    onSelectTab,
    onRefreshBriefingClick,
    onCreateTopic,
    onToggleSelectMode,
    onTidyTopics,
    onToggleSpawnSession,
    onRefreshSessions,
    onCreateJobClick,
    onRefreshJobsClick,
    onCloseDrawer,
  }: Props = $props();

  let briefingTabBtn = $state<HTMLButtonElement | null>(null);
  let topicsTabBtn = $state<HTMLButtonElement | null>(null);
  let sessionsTabBtn = $state<HTMLButtonElement | null>(null);
  let jobsTabBtn = $state<HTMLButtonElement | null>(null);
  let closeBtnEl = $state<HTMLButtonElement | null>(null);

  export function pickFocusTarget() {
    if (onBriefing && briefingTabBtn) {
      return briefingTabBtn;
    }

    if (onTopics && topicsTabBtn) {
      return topicsTabBtn;
    }

    if (onSessions && sessionsTabBtn) {
      return sessionsTabBtn;
    }

    if (onJobs && jobsTabBtn) {
      return jobsTabBtn;
    }

    return closeBtnEl;
  }

  function handleTabKeydown(ev: KeyboardEvent) {
    if (visibleTabs.length <= 1) {
      return;
    }

    const curIdx = visibleTabs.indexOf(effectiveTab);

    if (curIdx < 0) {
      return;
    }

    let nextIdx = -1;

    if (ev.key === "ArrowRight") {
      nextIdx = (curIdx + 1) % visibleTabs.length;
    } else if (ev.key === "ArrowLeft") {
      nextIdx = (curIdx - 1 + visibleTabs.length) % visibleTabs.length;
    } else if (ev.key === "Home") {
      nextIdx = 0;
    } else if (ev.key === "End") {
      nextIdx = visibleTabs.length - 1;
    }

    if (nextIdx >= 0) {
      ev.preventDefault();
      const targetTab = visibleTabs[nextIdx];
      onSelectTab(targetTab);
      void tick().then(() => {
        if (targetTab === "briefing") {
          briefingTabBtn?.focus();
        } else if (targetTab === "topics") {
          topicsTabBtn?.focus();
        } else if (targetTab === "sessions") {
          sessionsTabBtn?.focus();
        } else if (targetTab === "jobs") {
          jobsTabBtn?.focus();
        }
      });
    }
  }
</script>

<div class="flex items-center justify-between gap-2 px-[14px] py-3 border-b border-border">
  {#if hasTabs}
    <div
      class="inline-flex items-center gap-0.5 p-0.5 rounded-[8px] bg-bg border border-border min-w-0 flex-1 overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
      role="tablist"
      aria-label="Drawer sections"
      tabindex={-1}
      onkeydown={handleTabKeydown}
    >
      {#if hasBriefing}
        <button
          bind:this={briefingTabBtn}
          type="button"
          role="tab"
          class={`inline-flex items-center gap-1 border-0 rounded-[6px] px-[7px] py-1 [font:inherit] text-xs whitespace-nowrap cursor-pointer max-[768px]:min-h-9 max-[768px]:px-[10px] ${onBriefing ? "bg-surface text-text font-semibold shadow-[0_1px_2px_rgba(0,0,0,0.12)]" : "bg-transparent text-text-muted font-medium"}`}
          aria-selected={onBriefing ? "true" : "false"}
          tabindex={onBriefing ? 0 : -1}
          onclick={() => onSelectTab("briefing")}
        >
          <span class={briefingTabDotClass}></span>
          <span>Briefing</span>
          <span class={briefingCount <= 0 ? "hidden" : "text-[11px] text-text-muted"}>
            {briefingCount > 0 ? String(briefingCount) : ""}
          </span>
        </button>
      {/if}

      <button
        bind:this={topicsTabBtn}
        type="button"
        role="tab"
        class={hideTopicsTab
          ? "hidden"
          : `inline-flex items-center gap-1 border-0 rounded-[6px] px-[7px] py-1 [font:inherit] text-xs whitespace-nowrap cursor-pointer max-[768px]:min-h-9 max-[768px]:px-[10px] ${onTopics ? "bg-surface text-text font-semibold shadow-[0_1px_2px_rgba(0,0,0,0.12)]" : "bg-transparent text-text-muted font-medium"}`}
        aria-selected={onTopics ? "true" : "false"}
        tabindex={onTopics ? 0 : -1}
        onclick={() => onSelectTab("topics")}
      >
        <span class={topicsTabDotClass}></span>
        <span>Topics</span>
        <span class={ongoingTopicsCount === 0 ? "hidden" : "text-[11px] text-text-muted"}>
          {ongoingTopicsCount > 0 ? String(ongoingTopicsCount) : ""}
        </span>
      </button>

      {#if hasSessions}
        <button
          bind:this={sessionsTabBtn}
          type="button"
          role="tab"
          class={`inline-flex items-center gap-1 border-0 rounded-[6px] px-[7px] py-1 [font:inherit] text-xs whitespace-nowrap cursor-pointer max-[768px]:min-h-9 max-[768px]:px-[10px] ${onSessions ? "bg-surface text-text font-semibold shadow-[0_1px_2px_rgba(0,0,0,0.12)]" : "bg-transparent text-text-muted font-medium"}`}
          aria-selected={onSessions ? "true" : "false"}
          tabindex={onSessions ? 0 : -1}
          onclick={() => onSelectTab("sessions")}
        >
          <span class={sessionsTabDotClass}></span>
          <span>Sessions</span>
          <span class={sessionsCount <= 0 ? "hidden" : "text-[11px] text-text-muted"}>
            {sessionsCount > 0 ? String(sessionsCount) : ""}
          </span>
        </button>
      {/if}

      {#if hasJobs}
        <button
          bind:this={jobsTabBtn}
          type="button"
          role="tab"
          class={`inline-flex items-center gap-1 border-0 rounded-[6px] px-[7px] py-1 [font:inherit] text-xs whitespace-nowrap cursor-pointer max-[768px]:min-h-9 max-[768px]:px-[10px] ${onJobs ? "bg-surface text-text font-semibold shadow-[0_1px_2px_rgba(0,0,0,0.12)]" : "bg-transparent text-text-muted font-medium"}`}
          aria-selected={onJobs ? "true" : "false"}
          tabindex={onJobs ? 0 : -1}
          onclick={() => onSelectTab("jobs")}
        >
          <span>Jobs</span>
          <span class={effectiveJobsCount <= 0 ? "hidden" : "text-[11px] text-text-muted"}>
            {effectiveJobsCount > 0 ? String(effectiveJobsCount) : ""}
          </span>
        </button>
      {/if}
    </div>
  {:else}
    <div class="flex flex-wrap items-center gap-[6px]">
      <strong>{headerTitle}</strong>
    </div>
  {/if}

  <div class="flex flex-wrap items-center gap-1 flex-none">
    {#if onTopics && onToggleSelectMode}
      <button
        type="button"
        class={`btn btn-sm${selectMode ? " border-accent text-accent-text bg-accent-soft" : ""}`}
        aria-pressed={selectMode ? "true" : "false"}
        title="Select multiple topics to merge or archive"
        onclick={onToggleSelectMode}
      >
        {selectMode ? "Done" : "Select"}
      </button>
    {/if}
    {#if onTopics && onTidyTopics}
      <button
        type="button"
        class="btn btn-sm"
        disabled={tidying}
        title="Reconcile, merge duplicates, and archive stale topics"
        onclick={onTidyTopics}
      >
        {tidying ? "Tidying…" : "Tidy"}
      </button>
    {/if}
    <button
      type="button"
      class={onTopics ? "btn btn-sm" : "hidden"}
      title="Create a new topic in this channel"
      onclick={() => onCreateTopic?.()}
    >
      + New
    </button>

    {#if hasSessions}
      <button
        type="button"
        class={onSessions
          ? `btn btn-sm${sessionsSpawnOpen ? " border-accent text-accent-text bg-accent-soft" : ""}`
          : "hidden"}
        aria-pressed={sessionsSpawnOpen}
        title="Spawn a Fleet agent session"
        onclick={() => onToggleSpawnSession?.()}
      >
        + Spawn
      </button>
      <button
        type="button"
        class={onSessions ? "btn btn-sm" : "hidden"}
        title="Refresh agent sessions"
        aria-label="Refresh agent sessions"
        onclick={() => onRefreshSessions?.()}
      >
        ↻
      </button>
    {/if}

    {#if hasJobs}
      <button
        type="button"
        class={onJobs ? "btn btn-sm" : "hidden"}
        title="Create a new scheduled timer"
        onclick={onCreateJobClick}
      >
        + New
      </button>
      <button
        type="button"
        class={onJobs ? "btn btn-sm" : "hidden"}
        title="Refresh scheduled jobs"
        aria-label="Refresh scheduled jobs"
        onclick={onRefreshJobsClick}
      >
        ↻
      </button>
    {/if}

    {#if hasBriefing}
      <button
        type="button"
        class={onBriefing ? "btn btn-sm" : "hidden"}
        title="Refresh live briefing"
        aria-label="Refresh live briefing"
        onclick={() => onRefreshBriefingClick?.()}
      >
        ↻
      </button>
    {/if}

    <button
      bind:this={closeBtnEl}
      type="button"
      class="btn btn-sm"
      aria-label="Close drawer"
      onclick={onCloseDrawer}
    >
      ×
    </button>
  </div>
</div>
