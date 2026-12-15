<script lang="ts">
  import { onMount, type Snippet, tick } from "svelte";
  import type { NormalizedScheduleItem, SchedulesPayload } from "../../lib/chat/schedules";
  import {
    type ChatDrawerTab,
    DEFAULT_CHAT_DRAWER_WIDTH,
    type TopicRecord,
  } from "../../lib/chat/topics";
  import ChatBriefingDrawer from "./ChatBriefingDrawer.svelte";
  import ChatSchedulesDrawer from "./ChatSchedulesDrawer.svelte";
  import TopicsDrawerHeader from "./topics/TopicsDrawerHeader.svelte";
  import TopicsFilterBar from "./topics/TopicsFilterBar.svelte";
  import TopicsListPane from "./topics/TopicsListPane.svelte";
  import {
    computeBriefingTabDotClass,
    computeSessionsTabDotClass,
    computeTopicsDrawerState,
    createDrawerResizeController,
    resolveDrawerEffectiveTab,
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
    showJobsTab?: boolean;
    briefingBadge?: BriefingBadgeState;
    sessionsBadge?: SessionsBadgeState;
    schedulesBadge?: SchedulesBadgeState;
    onOpenInbox?: () => void;
    onBriefingBadgeChange?: (info: BriefingBadgeState) => void;
    sessionsSpawnOpen?: boolean;
    keyboardActive?: boolean;
    sessionsPane?: Snippet;
    schedulesPane?: Snippet;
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
    onToggleSpawnSession?: () => void;
    onRefreshSessions?: () => void;
    onOpenCreateSchedule?: () => void;
    onRefreshSchedules?: () => void;
    onNavigate?: (hash: string) => void;
    onPrefillChat?: (promptText: string) => void;
    onOpenSettings?: (tab: string) => void;
    onSchedulesBadgeChange?: (info: { count: number; data: SchedulesPayload }) => void;
    onRunScheduleNow?: (item: NormalizedScheduleItem) => Promise<void> | void;
  }

  let {
    open = $bindable(false),
    activeTab = $bindable<ChatDrawerTab>("topics"),
    width = $bindable(DEFAULT_CHAT_DRAWER_WIDTH),
    drawerEl = $bindable<HTMLElement | null>(null),
    channel = "general",
    topics = [],
    writableChannels = [],
    focusedTopicId = "",
    hideTopicsTab = false,
    showBriefingTab = true,
    showSessionsTab = undefined,
    showJobsTab = true,
    briefingBadge = undefined,
    sessionsBadge = { count: 0, tone: "none" },
    schedulesBadge = undefined,
    onOpenInbox,
    onBriefingBadgeChange,
    sessionsSpawnOpen = false,
    keyboardActive = false,
    sessionsPane,
    schedulesPane,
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
    onToggleSpawnSession,
    onRefreshSessions,
    onOpenCreateSchedule,
    onRefreshSchedules,
    onNavigate,
    onPrefillChat,
    onOpenSettings,
    onSchedulesBadgeChange,
    onRunScheduleNow,
  }: Props = $props();

  let showArchived = $state(false);
  let filterText = $state("");
  let channelFilter = $state("all");
  let mergePickerTopicId = $state("");
  let movePickerTopicId = $state("");
  let renameTopicId = $state("");
  let colorPopoverTopicId = $state("");
  let draggingTopicId = $state("");
  let dropTargetTopicId = $state("");
  let selectMode = $state(false);
  let selectedTopicIds = $state<string[]>([]);
  let tidying = $state(false);
  let toneRevision = $state(0);
  let internalSchedulesCount = $state(0);
  let internalBriefingBadge = $state<BriefingBadgeState>({ count: 0, actionCount: 0 });
  let resizing = $state(false);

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

  let headerRef = $state<{ pickFocusTarget: () => HTMLElement | null } | null>(null);

  let schedulesDrawerRef = $state<{
    refresh: () => Promise<void>;
    onActivate: () => void;
    onRefresh: () => void;
    onOpenCreate: () => void;
    handleSSE: (type: string) => void;
  } | null>(null);

  let briefingDrawerRef = $state<{
    refresh: () => Promise<void>;
    handleSSE: (type: string) => void;
  } | null>(null);

  let lastFocusedBeforeOpen: HTMLElement | null = null;
  let initializedOpenState = false;
  let prevOpen = false;

  const hasBriefing = $derived(showBriefingTab);

  const hasSessions = $derived(
    showSessionsTab !== undefined ? showSessionsTab : Boolean(sessionsPane),
  );

  const hasJobs = $derived(showJobsTab || Boolean(schedulesPane));
  const hasTabs = $derived(hasBriefing || hasSessions || hasJobs);

  const effectiveTab = $derived(
    resolveDrawerEffectiveTab(activeTab, hasTabs, hasBriefing, hasSessions, hasJobs, hideTopicsTab),
  );

  const onBriefing = $derived(hasBriefing && effectiveTab === "briefing");
  const onSessions = $derived(hasSessions && effectiveTab === "sessions");
  const onJobs = $derived(hasJobs && effectiveTab === "jobs");
  const onTopics = $derived(!(onBriefing || onSessions || onJobs));

  const visibleTabs = $derived.by<ChatDrawerTab[]>(() => {
    const tabs: ChatDrawerTab[] = [];

    if (hasBriefing) {
      tabs.push("briefing");
    }

    if (!hideTopicsTab) {
      tabs.push("topics");
    }

    if (hasSessions) {
      tabs.push("sessions");
    }

    if (hasJobs) {
      tabs.push("jobs");
    }

    return tabs;
  });

  const viewState = $derived(
    computeTopicsDrawerState(topics, channel, channelFilter, filterText),
  );

  const effectiveBriefing = $derived(briefingBadge ?? internalBriefingBadge);

  const briefingTabDotClass = $derived(
    computeBriefingTabDotClass(effectiveBriefing.count, effectiveBriefing.actionCount),
  );

  const sessionsTabDotClass = $derived(computeSessionsTabDotClass(sessionsBadge.tone));

  const effectiveJobsCount = $derived(
    schedulesBadge !== undefined ? Number(schedulesBadge.count || 0) : internalSchedulesCount,
  );

  export function setOpen(next: boolean) {
    const nextBool = Boolean(next);

    if (open === nextBool) {
      return;
    }

    if (
      nextBool &&
      globalThis.document !== undefined &&
      document.activeElement instanceof HTMLElement
    ) {
      lastFocusedBeforeOpen = document.activeElement;
    }

    open = nextBool;

    if (!nextBool) {
      mergePickerTopicId = "";
      movePickerTopicId = "";
      renameTopicId = "";
      colorPopoverTopicId = "";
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

  export function toggle() {
    setOpen(!open);
  }

  export function setActiveTab(nextTab: string) {
    const target = resolveDrawerEffectiveTab(
      nextTab,
      hasTabs,
      hasBriefing,
      hasSessions,
      hasJobs,
      hideTopicsTab,
    );

    const changed = activeTab !== target;

    activeTab = target;

    if (changed) {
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

  export function refreshJobs() {
    schedulesDrawerRef?.onRefresh();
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

    if (colorPopoverTopicId || mergePickerTopicId || movePickerTopicId || renameTopicId) {
      ev.preventDefault();
      ev.stopPropagation();
      colorPopoverTopicId = "";
      mergePickerTopicId = "";
      movePickerTopicId = "";
      renameTopicId = "";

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
    const onDocClick = (ev: MouseEvent) => {
      if (!(colorPopoverTopicId && ev.target instanceof Element)) {
        return;
      }

      if (!(ev.target.closest("[data-topic-popover]") || ev.target.closest("[data-topic-color-btn]"))) {
        colorPopoverTopicId = "";
      }
    };

    document.addEventListener("click", onDocClick);

    return () => {
      document.removeEventListener("click", onDocClick);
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
        resizing
          ? "bg-accent"
          : "bg-transparent group-hover:bg-accent/70 group-focus-visible:bg-accent"
      }`}
    ></span>
  </button>
  <TopicsDrawerHeader
    bind:this={headerRef}
    {hasTabs}
    {hasBriefing}
    {hasSessions}
    {hasJobs}
    {hideTopicsTab}
    {visibleTabs}
    {effectiveTab}
    {onBriefing}
    {onTopics}
    {onSessions}
    {onJobs}
    headerTitle={viewState.headerTitle}
    {briefingTabDotClass}
    topicsTabDotClass={viewState.topicsTabDotClass}
    {sessionsTabDotClass}
    briefingCount={effectiveBriefing.count}
    ongoingTopicsCount={viewState.ongoingTopicsCount}
    sessionsCount={sessionsBadge.count}
    {effectiveJobsCount}
    {sessionsSpawnOpen}
    {selectMode}
    {tidying}
    onSelectTab={(tab) => {
      if (tab !== "topics") {
        selectMode = false;
        selectedTopicIds = [];
      }
      setActiveTab(tab);
    }}
    onRefreshBriefingClick={() => void briefingDrawerRef?.refresh()}
    {onCreateTopic}
    onToggleSelectMode={() => {
      selectMode = !selectMode;
      selectedTopicIds = [];
      mergePickerTopicId = "";
      movePickerTopicId = "";
      renameTopicId = "";
      colorPopoverTopicId = "";
    }}
    onTidyTopics={onTidyTopics
      ? async () => {
          if (tidying) {
            return;
          }
          tidying = true;
          try {
            await onTidyTopics();
          } finally {
            tidying = false;
          }
        }
      : undefined}
    {onToggleSpawnSession}
    {onRefreshSessions}
    onCreateJobClick={() => (onOpenCreateSchedule ? onOpenCreateSchedule() : schedulesDrawerRef?.onOpenCreate())}
    onRefreshJobsClick={() => (onRefreshSchedules ? onRefreshSchedules() : schedulesDrawerRef?.onRefresh())}
    onCloseDrawer={() => setOpen(false)}
  />

  <TopicsFilterBar
    visible={onTopics}
    channelChips={viewState.channelChips}
    effectiveChannelFilter={viewState.effectiveChannelFilter}
    totalChipOngoing={viewState.totalChipOngoing}
    bind:filterText
    onSelectChannel={(ch) => {
      channelFilter = ch;
    }}
  />

  <TopicsListPane
    visible={onTopics}
    {channel}
    {topics}
    {writableChannels}
    {focusedTopicId}
    hasMultipleChannels={viewState.hasMultipleChannels}
    {toneRevision}
    {filterText}
    ongoingTopics={viewState.sortedFilteredTopics.ongoing}
    archivedTopics={viewState.sortedFilteredTopics.archived}
    bind:showArchived
    {selectMode}
    {selectedTopicIds}
    bind:mergePickerTopicId
    bind:movePickerTopicId
    bind:renameTopicId
    bind:colorPopoverTopicId
    bind:draggingTopicId
    bind:dropTargetTopicId
    onToggleSelect={(tid) => {
      selectedTopicIds = selectedTopicIds.includes(tid)
        ? selectedTopicIds.filter((id) => id !== tid)
        : [...selectedTopicIds, tid];
    }}
    onClearSelection={() => {
      selectedTopicIds = [];
      selectMode = false;
    }}
    {onFocusTopic}
    {onToggleStatus}
    {onTogglePin}
    {onStopTopic}
    {onMergeTopic}
    {onMergeTopicsBatch}
    {onBatchStatus}
    {onMoveTopicChannel}
    {onRenameTopic}
    onToneChanged={(id, toneOrNull) => {
      toneRevision += 1;
      onToneChange?.(id, toneOrNull);
    }}
  />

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
        if ('window' in globalThis && window.innerWidth <= 900) {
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

  {#if hasJobs}
    {#if schedulesPane}
      <div class={onJobs ? "flex-1 basis-0 min-h-0 min-w-0 flex flex-col" : "hidden"}>
        {@render schedulesPane()}
      </div>
    {:else}
      <ChatSchedulesDrawer
        bind:this={schedulesDrawerRef}
        active={open && onJobs}
        activeChannel={channel}
        {topics}
        {onNavigate}
        {onPrefillChat}
        {onOpenSettings}
        onBadgeChange={(info) => {
          internalSchedulesCount = info.count;
          onSchedulesBadgeChange?.(info);
        }}
        onRunNow={onRunScheduleNow}
      />
    {/if}
  {/if}
</div>
