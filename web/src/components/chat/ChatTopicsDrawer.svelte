<script lang="ts">
  import { onMount, type Snippet, tick } from "svelte";
  import {
    type ChatDrawerTab,
    DEFAULT_CHAT_DRAWER_WIDTH,
    type TopicRecord,
  } from "../../lib/chat/topics";
  import Badge from "../Badge.svelte";
  import ChatBriefingDrawer from "./ChatBriefingDrawer.svelte";
  import TopicItemRow from "./topics/TopicItemRow.svelte";
  import TopicsBulkBar from "./topics/TopicsBulkBar.svelte";
  import TopicsDrawerHeader from "./topics/TopicsDrawerHeader.svelte";
  import TopicsFilterBar from "./topics/TopicsFilterBar.svelte";
  import {
    computeBriefingTabDotClass,
    computeSessionsTabDotClass,
    computeTopicsDrawerState,
    createDrawerResizeController,
    resolveDrawerEffectiveTab,
    setTopicsDrawerContext,
    type TopicPanel,
  } from "./topics/topicsDrawerHelpers";

  export interface BriefingBadgeState {
    count: number;
    actionCount: number;
  }

  export interface SessionsBadgeState {
    count: number;
    tone: "none" | "open" | "running" | "needs";
  }

  export interface SchedulesBadgeState {
    count: number;
  }

  interface Props {
    open?: boolean;
    activeTab?: ChatDrawerTab;
    width?: number;
    drawerEl?: HTMLElement | null;
    channel?: string;
    topics?: readonly TopicRecord[];
    writableChannels?: readonly { id: string; title?: string }[];
    focusedTopicId?: string;
    hideTopicsTab?: boolean;
    showBriefingTab?: boolean;
    showSessionsTab?: boolean;
    briefingBadge?: BriefingBadgeState;
    sessionsBadge?: SessionsBadgeState;
    onOpenInbox?: () => void;
    onBriefingBadgeChange?: (info: BriefingBadgeState) => void;
    keyboardActive?: boolean;
    sessionsPane?: Snippet;
    onFocusTopic?: (topicId: string, topic: TopicRecord | null) => void;
    onCreateTopic?: () => void;
    onToggleStatus?: (topic: TopicRecord, nextStatus: string) => void;
    onTogglePin?: (topic: TopicRecord) => void;
    onStopTopic?: (topicId: string, topic: TopicRecord) => void;
    onMergeTopic?: (source: TopicRecord, target: TopicRecord) => void;
    onMergeTopicsBatch?: (sourceIDs: string[], targetID: string, title: string) => Promise<void> | void;
    onBatchStatus?: (topicIDs: string[], status: "done" | "archived") => Promise<void> | void;
    onMoveTopicChannel?: (topic: TopicRecord, targetChannel: string) => void;
    onTidyTopics?: () => Promise<void> | void;
    onRenameTopic?: (topic: TopicRecord, nextTitle: string) => void;
    onToneChange?: (topicId: string, toneIndex: number | null) => void;
    onClose?: () => void;
    onTabChange?: (tab: ChatDrawerTab) => void;
    onOpenChange?: (open: boolean) => void;
    onWidthCommit?: (width: number) => void;
    onNavigate?: (hash: string) => void;
  }

  let {
    open = $bindable(false),
    activeTab = $bindable<ChatDrawerTab>("briefing"),
    width = $bindable(DEFAULT_CHAT_DRAWER_WIDTH),
    drawerEl = $bindable<HTMLElement | null>(null),
    channel = "general",
    topics = [],
    writableChannels = [],
    focusedTopicId = "",
    hideTopicsTab = false,
    showBriefingTab = true,
    showSessionsTab = undefined,
    briefingBadge = undefined,
    sessionsBadge = { count: 0, tone: "none" },
    onOpenInbox,
    onBriefingBadgeChange,
    keyboardActive = false,
    sessionsPane,
    onFocusTopic,
    onCreateTopic,
    onToggleStatus,
    onTogglePin,
    onStopTopic,
    onMergeTopic,
    onMergeTopicsBatch,
    onBatchStatus,
    onMoveTopicChannel,
    onTidyTopics,
    onRenameTopic,
    onToneChange,
    onClose,
    onTabChange,
    onOpenChange,
    onWidthCommit,
    onNavigate,
  }: Props = $props();

  let showArchived = $state(false);
  let filterText = $state("");
  let channelFilter = $state("all");
  let panel = $state<TopicPanel>(null);
  let draggingTopicId = $state("");
  let dropTargetTopicId = $state("");
  let selectMode = $state(false);
  let selectedTopicIds = $state<string[]>([]);
  let tidying = $state(false);
  let toneRevision = $state(0);
  let internalBriefingBadge = $state<BriefingBadgeState>({ count: 0, actionCount: 0 });
  let resizing = $state(false);
  let headerRef = $state<{ pickFocusTarget: () => HTMLElement | null } | null>(null);
  let briefingDrawerRef = $state<{ refresh: () => Promise<void>; handleSSE: (type: string) => void } | null>(null);

  let lastFocusedBeforeOpen: HTMLElement | null = null;
  let initializedOpenState = false;
  let prevOpen = false;

  const resizeCtrl = createDrawerResizeController({
    getWidth: () => width,
    onWidthChange: (next) => {
      width = next;
    },
    onWidthCommit: (next) => {
      width = next;
      onWidthCommit?.(next);
    },
    onDraggingChange: (dragging) => {
      resizing = dragging;
    },
  });

  const hasBriefing = $derived(showBriefingTab);
  const hasSessions = $derived(showSessionsTab !== undefined ? showSessionsTab : Boolean(sessionsPane));
  const hasTabs = $derived(hasBriefing || hasSessions);

  const effectiveTab = $derived(
    resolveDrawerEffectiveTab(activeTab, hasTabs, hasBriefing, hasSessions, hideTopicsTab),
  );

  const onBriefing = $derived(hasBriefing && effectiveTab === "briefing");
  const onSessions = $derived(hasSessions && effectiveTab === "sessions");
  const onTopics = $derived(!(onBriefing || onSessions));

  const visibleTabs = $derived.by<ChatDrawerTab[]>(() => [
    ...(hasBriefing ? (["briefing"] as const) : []),
    ...(hideTopicsTab ? [] : (["topics"] as const)),
    ...(hasSessions ? (["sessions"] as const) : []),
  ]);

  const viewState = $derived(computeTopicsDrawerState(topics, channel, channelFilter, filterText));
  const selectedSet = $derived(new Set(selectedTopicIds));
  const selectedTopics = $derived(topics.filter((t) => selectedSet.has(t.id)));
  const effectiveBriefing = $derived(briefingBadge ?? internalBriefingBadge);
  const briefingTabDotClass = $derived(computeBriefingTabDotClass(effectiveBriefing.count, effectiveBriefing.actionCount));
  const sessionsTabDotClass = $derived(computeSessionsTabDotClass(sessionsBadge.tone));

  setTopicsDrawerContext({
    get channel() { return channel; },
    get topics() { return topics; },
    get writableChannels() { return writableChannels; },
    get focusedTopicId() { return focusedTopicId; },
    get hasMultipleChannels() { return viewState.hasMultipleChannels; },
    get toneRevision() { return toneRevision; },
    get selectMode() { return selectMode; },
    get selectedSet() { return selectedSet; },
    get selectedTopics() { return selectedTopics; },
    get tidying() { return tidying; },
    get channelChips() { return viewState.channelChips; },
    get effectiveChannelFilter() { return viewState.effectiveChannelFilter; },
    get totalChipOngoing() { return viewState.totalChipOngoing; },
    get panel() { return panel; },
    set panel(v) { panel = v; },
    get draggingTopicId() { return draggingTopicId; },
    set draggingTopicId(v) { draggingTopicId = v; },
    get dropTargetTopicId() { return dropTargetTopicId; },
    set dropTargetTopicId(v) { dropTargetTopicId = v; },
    get filterText() { return filterText; },
    set filterText(v) { filterText = v; },
    toggleSelect(tid) {
      selectedTopicIds = selectedTopicIds.includes(tid)
        ? selectedTopicIds.filter((id) => id !== tid)
        : [...selectedTopicIds, tid];
    },
    clearSelection() {
      selectedTopicIds = [];
      selectMode = false;
    },
    toggleSelectMode() {
      selectMode = !selectMode;
      selectedTopicIds = [];
      panel = null;
    },
    selectChannel(ch) {
      channelFilter = ch;
    },
    get runTidyTopics() {
      if (!onTidyTopics) {
        return undefined;
      }

      const fn = onTidyTopics;

      return async () => {
        if (tidying) {
          return;
        }

        tidying = true;

        try {
          await fn();
        } finally {
          tidying = false;
        }
      };
    },
    notifyToneChanged(id, toneOrNull) {
      toneRevision += 1;
      onToneChange?.(id, toneOrNull);
    },
    get onCreateTopic() { return onCreateTopic; },
    get onFocusTopic() { return onFocusTopic; },
    get onToggleStatus() { return onToggleStatus; },
    get onTogglePin() { return onTogglePin; },
    get onStopTopic() { return onStopTopic; },
    get onMergeTopic() { return onMergeTopic; },
    get onMergeTopicsBatch() { return onMergeTopicsBatch; },
    get onBatchStatus() { return onBatchStatus; },
    get onMoveTopicChannel() { return onMoveTopicChannel; },
    get onRenameTopic() { return onRenameTopic; },
  });

  export function setOpen(next: boolean) {
    const nextBool = Boolean(next);

    if (open === nextBool) {
      return;
    }

    if (nextBool && globalThis.document !== undefined && document.activeElement instanceof HTMLElement) {
      lastFocusedBeforeOpen = document.activeElement;
    }

    open = nextBool;

    if (!nextBool) {
      panel = null;
      selectMode = false;
      selectedTopicIds = [];
      onClose?.();

      if (lastFocusedBeforeOpen?.isConnected && drawerEl?.contains(document.activeElement)) {
        lastFocusedBeforeOpen.focus();
      }

      lastFocusedBeforeOpen = null;
    }

    onOpenChange?.(nextBool);
  }

  export function toggle() { setOpen(!open); }

  export function setActiveTab(nextTab: string) {
    const target = resolveDrawerEffectiveTab(nextTab, hasTabs, hasBriefing, hasSessions, hideTopicsTab);
    const changed = activeTab !== target;
    activeTab = target;

    if (changed) {
      panel = null;
      onTabChange?.(target);
    }

    return target;
  }

  export function getActiveTab() {
    return effectiveTab;
  }

  export function getChannelFilter() {
    return viewState.effectiveChannelFilter;
  }

  export function handleBriefingSSE(type: string) {
    briefingDrawerRef?.handleSSE(type);
  }

  export function refreshBriefing() {
    return briefingDrawerRef?.refresh();
  }

  function handleDrawerKeydown(ev: KeyboardEvent) {
    if (ev.key !== "Escape") {
      return;
    }

    if (panel) {
      ev.preventDefault();
      ev.stopPropagation();
      drawerEl?.querySelector<HTMLButtonElement>("[data-topic-trigger][aria-expanded=true]")?.focus();
      panel = null;

      return;
    }

    if (open) {
      ev.preventDefault();
      ev.stopPropagation();
      setOpen(false);
    }
  }

  $effect(() => {
    const isOpenNow = open;

    if (!initializedOpenState) {
      initializedOpenState = true;
      prevOpen = isOpenNow;

      return;
    }

    if (isOpenNow && !prevOpen) {
      void tick().then(() => {
        if (open && drawerEl && !drawerEl.contains(document.activeElement)) {
          (headerRef?.pickFocusTarget() || drawerEl)?.focus();
        }
      });
    }

    prevOpen = isOpenNow;
  });

  onMount(() => {
    const dismissPanel = (ev: MouseEvent) => {
      if (panel && ev.target instanceof Element && !ev.target.closest("[data-topic-panel], [data-topic-trigger]")) {
        panel = null;
      }
    };

    document.addEventListener("click", dismissPanel, true);

    return () => {
      document.removeEventListener("click", dismissPanel, true);
      resizeCtrl.destroy();
    };
  });
</script>

<button
  type="button"
  class={open ? "border-0 p-0 absolute inset-0 bg-black/25 z-[var(--z-drawer-backdrop)] min-[1100px]:hidden" : "hidden"}
  aria-label="Close topics drawer"
  tabindex={-1}
  onclick={() => setOpen(false)}
></button>

<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
<div
  bind:this={drawerEl}
  class={`absolute right-0 w-[min(var(--chat-drawer-w,360px),92vw)] min-w-0 bg-surface border-l border-border-strong shadow-[-8px_0_28px_rgba(0,0,0,0.2)] z-[var(--z-drawer)] flex flex-col max-[768px]:w-full max-[768px]:border-l-0 max-[768px]:border-t max-[768px]:border-t-border-strong ${
    open && keyboardActive
      ? "top-0 bottom-0 max-[768px]:kb-open:top-[max(8px,env(safe-area-inset-top))] max-[768px]:kb-open:h-[calc(var(--vvh,100dvh)-max(8px,env(safe-area-inset-top)))] max-[768px]:kb-open:bottom-auto max-[768px]:kb-open:rounded-t-[12px] max-[768px]:top-[18%] max-[768px]:rounded-t-[14px]"
      : "top-0 bottom-0 max-[768px]:top-[18%] max-[768px]:rounded-t-[14px]"
  } ${
    open
      ? "visible translate-x-0 max-[768px]:translate-y-0 [transition:transform_0.18s_ease-out,visibility_0s_linear_0s] pointer-events-auto"
      : "invisible translate-x-full max-[768px]:translate-x-0 max-[768px]:translate-y-full [transition:transform_0.18s_ease-out,visibility_0s_linear_0.18s] pointer-events-none"
  }`}
  role="dialog"
  aria-label={hasSessions ? "Topics and sessions drawer" : "Channel topics"}
  aria-hidden={open ? "false" : "true"}
  inert={!open}
  tabindex={-1}
  onkeydown={handleDrawerKeydown}
>
  <button
    type="button"
    class="group absolute inset-y-0 -left-[5px] w-[10px] z-[calc(var(--z-drawer)+1)] border-0 bg-transparent p-0 cursor-col-resize touch-none flex items-center justify-center max-[768px]:hidden focus:outline-none"
    aria-label="Resize drawer"
    title="Drag to resize drawer (double-click to reset)"
    onpointerdown={resizeCtrl.startPointerResize}
    onkeydown={resizeCtrl.handleResizeKeydown}
    ondblclick={resizeCtrl.resetWidth}
  >
    <span
      class={`w-[3px] h-10 rounded-full transition-colors duration-150 ${
        resizing ? "bg-accent" : "bg-transparent group-hover:bg-accent/70 group-focus-visible:bg-accent"
      }`}
    ></span>
  </button>

  <TopicsDrawerHeader
    bind:this={headerRef}
    {hasTabs}
    {visibleTabs}
    {effectiveTab}
    headerTitle={viewState.headerTitle}
    {briefingTabDotClass}
    topicsTabDotClass={viewState.topicsTabDotClass}
    {sessionsTabDotClass}
    briefingCount={effectiveBriefing.count}
    ongoingTopicsCount={viewState.ongoingTopicsCount}
    sessionsCount={sessionsBadge.count}
    onSelectTab={(tab) => {
      if (tab !== "topics") {
        selectMode = false;
        selectedTopicIds = [];
      }
      setActiveTab(tab);
    }}
    onCloseDrawer={() => setOpen(false)}
  />

  <TopicsFilterBar visible={onTopics} />

  <div class={onTopics ? "flex-1 basis-0 min-h-0 min-w-0 flex flex-col" : "hidden"}>
    <div class="flex-1 basis-0 min-h-0 min-w-0 overflow-y-auto overflow-x-hidden px-3 pt-[10px] pb-[18px] flex flex-col gap-2">
      {#if channel !== "events"}
        <button
          type="button"
          class={`shrink-0 flex items-center justify-between w-full px-[10px] py-2 rounded-[8px] border text-text [font:inherit] text-[13px] cursor-pointer ${focusedTopicId === "" ? "border-accent bg-accent-soft" : "border-border bg-bg"}`}
          onclick={() => onFocusTopic?.("", null)}
        >
          <span>◉ All messages in #{channel}</span>
          {#if focusedTopicId === ""}<Badge text="active" variant="ok" />{/if}
        </button>
      {/if}

      <div class="text-[11px] font-semibold tracking-[0.04em] mt-1 text-text-soft">
        ONGOING ({viewState.sortedFilteredTopics.ongoing.length})
      </div>
      {#if viewState.sortedFilteredTopics.ongoing.length === 0}
        <div class="text-xs text-text-soft">
          {filterText.trim()
            ? "No matching ongoing topics."
            : "No ongoing topics yet. Send a message in chat to start one."}
        </div>
      {:else}
        {#each viewState.sortedFilteredTopics.ongoing as t (t.id)}
          <TopicItemRow topic={t} />
        {/each}
      {/if}

      {#if viewState.sortedFilteredTopics.archived.length > 0}
        <button
          type="button"
          class="border-0 bg-transparent text-left px-0.5 py-[6px] cursor-pointer [font:inherit] text-xs text-text-soft"
          onclick={() => (showArchived = !showArchived)}
        >
          {showArchived || filterText.trim() ? "▾" : "▸"} Archived &amp; done ({viewState.sortedFilteredTopics.archived.length})
        </button>
        {#if showArchived || filterText.trim()}
          {#each viewState.sortedFilteredTopics.archived as t (t.id)}
            <TopicItemRow topic={t} />
          {/each}
        {/if}
      {/if}
    </div>

    {#if selectMode && selectedTopics.length > 0}
      <TopicsBulkBar />
    {/if}
  </div>

  {#if hasSessions && sessionsPane}
    <div class={onSessions ? "flex-1 basis-0 min-h-0 min-w-0 flex flex-col" : "hidden"}>
      {@render sessionsPane()}
    </div>
  {/if}

  {#if hasBriefing}
    <ChatBriefingDrawer
      bind:this={briefingDrawerRef}
      active={open && onBriefing}
      {onOpenInbox}
      onFocusTopic={(tid, ch) => {
        if ("window" in globalThis && window.innerWidth <= 900) {
          setOpen(false);
        }
        if (ch && ch !== channel && onNavigate) {
          onNavigate(`#chat/${encodeURIComponent(ch)}?topic=${encodeURIComponent(tid)}`);
          return;
        }
        onFocusTopic?.(tid, null);
      }}
      onBadgeChange={(info) => {
        internalBriefingBadge = info;
        onBriefingBadgeChange?.(info);
      }}
    />
  {/if}
</div>
