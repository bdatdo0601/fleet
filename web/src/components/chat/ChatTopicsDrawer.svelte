<script lang="ts">
  import { onMount, type Snippet, tick } from "svelte";
  import { relTime } from "../../lib/chat/format";
  import type { NormalizedScheduleItem, SchedulesPayload } from "../../lib/chat/schedules";
  import {
    type ChatDrawerTab,
    canMergeTopics,
    collectDrawerChannelChips,
    formatTopicStatusText,
    loadTopicToneOverride,
    resolveTopicTone,
    saveTopicToneOverride,
    sortTopicsForDrawer,
    TOPIC_COLOR_PALETTE,
    type TopicRecord,
    topicDotClass,
  } from "../../lib/chat/topics";
  import Badge from "../Badge.svelte";
  import ChatSchedulesDrawer from "./ChatSchedulesDrawer.svelte";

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
    channel?: string;
    topics?: readonly TopicRecord[];
    focusedTopicId?: string;
    hideTopicsTab?: boolean;
    showSessionsTab?: boolean;
    showJobsTab?: boolean;
    sessionsBadge?: SessionsBadgeState;
    schedulesBadge?: SchedulesBadgeState;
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
    onRenameTopic?: (topic: TopicRecord, nextTitle: string) => void;
    onToneChange?: (topicId: string, toneIndex: number | null) => void;
    onClose?: () => void;
    onTabChange?: (tab: ChatDrawerTab) => void;
    onOpenChange?: (open: boolean) => void;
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
    channel = "general",
    topics = [],
    focusedTopicId = "",
    hideTopicsTab = false,
    showSessionsTab = undefined,
    showJobsTab = true,
    sessionsBadge = { count: 0, tone: "none" },
    schedulesBadge = undefined,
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
    onRenameTopic,
    onToneChange,
    onClose,
    onTabChange,
    onOpenChange,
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
  let renameTopicId = $state("");
  let renameValue = $state("");
  let colorPopoverTopicId = $state("");
  let draggingTopicId = $state("");
  let dropTargetTopicId = $state("");
  let toneRevision = $state(0);
  let internalSchedulesCount = $state(0);

  let drawerEl = $state<HTMLElement | null>(null);
  let closeBtnEl = $state<HTMLButtonElement | null>(null);
  let renameInputEl = $state<HTMLInputElement | null>(null);
  let topicsTabBtn = $state<HTMLButtonElement | null>(null);
  let sessionsTabBtn = $state<HTMLButtonElement | null>(null);
  let jobsTabBtn = $state<HTMLButtonElement | null>(null);

  let schedulesDrawerRef = $state<{
    refresh: () => Promise<void>;
    onActivate: () => void;
    onRefresh: () => void;
    onOpenCreate: () => void;
    handleSSE: (type: string) => void;
  } | null>(null);

  let lastFocusedBeforeOpen: HTMLElement | null = null;
  let initializedOpenState = false;
  let prevOpen = false;

  const hasSessions = $derived(
    showSessionsTab !== undefined ? showSessionsTab : Boolean(sessionsPane),
  );

  const hasJobs = $derived(showJobsTab || Boolean(schedulesPane));
  const hasTabs = $derived(hasSessions || hasJobs);

  const effectiveTab = $derived.by<ChatDrawerTab>(() => {
    if (!hasTabs) {
      return "topics";
    }

    if (activeTab === "sessions" && hasSessions) {
      return "sessions";
    }

    if (activeTab === "jobs" && hasJobs) {
      return "jobs";
    }

    if (hideTopicsTab) {
      return hasSessions ? "sessions" : hasJobs ? "jobs" : "topics";
    }

    return "topics";
  });

  const onSessions = $derived(hasSessions && effectiveTab === "sessions");
  const onJobs = $derived(hasJobs && effectiveTab === "jobs");
  const onTopics = $derived(!(onSessions || onJobs));

  const visibleTabs = $derived.by<ChatDrawerTab[]>(() => {
    const tabs: ChatDrawerTab[] = [];

    if (!hideTopicsTab) {
      tabs.push('topics');
    }

    if (hasSessions) {
      tabs.push('sessions');
    }

    if (hasJobs) {
      tabs.push('jobs');
    }

    return tabs;
  });

  const channelChips = $derived(collectDrawerChannelChips(topics, channel));
  const hasMultipleChannels = $derived(channelChips.length > 1);

  const effectiveChannelFilter = $derived(
    channelFilter !== "all" && !channelChips.some((c) => c.channel === channelFilter)
      ? "all"
      : channelFilter,
  );

  const totalChipOngoing = $derived(
    channelChips.reduce((sum, c) => sum + c.ongoingCount, 0),
  );

  const headerTitle = $derived(
    effectiveChannelFilter !== "all"
      ? `Topics · #${effectiveChannelFilter}`
      : hasMultipleChannels
        ? "Topics · All channels"
        : `Topics · #${channel}`,
  );

  const filteredTopics = $derived.by(() => {
    const q = filterText.trim().toLowerCase();

    const byChannel =
      effectiveChannelFilter !== "all"
        ? topics.filter((t) => String(t?.channel_id || "").trim() === effectiveChannelFilter)
        : topics;

    if (!q) {
      return byChannel;
    }

    return byChannel.filter(
      (t) =>
        String(t.title || "").toLowerCase().includes(q) ||
        String(t.slug || "").toLowerCase().includes(q) ||
        String(t.last_preview || "").toLowerCase().includes(q) ||
        String(t.channel_id || "").toLowerCase().includes(q) ||
        `#${String(t.channel_id || "").toLowerCase()}`.includes(q),
    );
  });

  const sortedAllTopics = $derived(sortTopicsForDrawer(topics));
  const sortedFilteredTopics = $derived(sortTopicsForDrawer(filteredTopics));

  const ongoingTopicsCount = $derived(sortedAllTopics.ongoing.length);

  const topicsTabDotClass = $derived.by(() => {
    const hasNeeds = sortedAllTopics.ongoing.some((t) => t.attention_state === 'needs_user');

    const hasRunning = sortedAllTopics.ongoing.some(
      (t) => t.attention_state === 'running' || t.attention_state === 'queued'
    );

    if (hasNeeds) {
      return 'topic-dot topic-dot-needs';
    }

    if (hasRunning) {
      return 'topic-dot topic-dot-running';
    }

    if (ongoingTopicsCount > 0) {
      return 'topic-dot topic-dot-open';
    }

    return 'hidden';
  });

  const sessionsTabDotClass = $derived.by(() => {
    if (sessionsBadge.tone === 'needs') {
      return 'topic-dot topic-dot-needs';
    }

    if (sessionsBadge.tone === 'running') {
      return 'topic-dot topic-dot-running';
    }

    if (sessionsBadge.tone === 'open') {
      return 'topic-dot topic-dot-open';
    }

    return 'hidden';
  });

  const effectiveJobsCount = $derived(
    schedulesBadge !== undefined ? Number(schedulesBadge.count || 0) : internalSchedulesCount,
  );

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
      mergePickerTopicId = '';
      renameTopicId = '';
      colorPopoverTopicId = '';
      onClose?.();

      if (
        lastFocusedBeforeOpen?.isConnected &&
        drawerEl?.contains(document.activeElement)
      ) {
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
    if (!hasTabs) {
      activeTab = 'topics';

      return 'topics' satisfies ChatDrawerTab;
    }

    const norm = String(nextTab || '').toLowerCase();
    let target: ChatDrawerTab = 'topics';

    if (norm === 'jobs' && hasJobs) {
      target = 'jobs';
    } else if (norm === 'sessions' && hasSessions) {
      target = 'sessions';
    } else if (hideTopicsTab) {
      target = hasSessions ? 'sessions' : hasJobs ? 'jobs' : 'topics';
    }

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
    return effectiveChannelFilter;
  }

  export function refreshJobs() {
    schedulesDrawerRef?.onRefresh();
  }

  function startRename(t: TopicRecord) {
    renameTopicId = renameTopicId === t.id ? '' : t.id;
    renameValue = t.title || '';
    mergePickerTopicId = '';
    colorPopoverTopicId = '';

    if (renameTopicId) {
      void tick().then(() => {
        renameInputEl?.focus();
        renameInputEl?.select();
      });
    }
  }

  function submitRename(t: TopicRecord) {
    const nextTitle = renameValue.trim();
    renameTopicId = '';

    if (nextTitle && nextTitle !== t.title) {
      onRenameTopic?.(t, nextTitle);
    }
  }

  function getTopicTone(id: string, _rev: number) {
    return resolveTopicTone(id);
  }

  function getTopicOverrideTone(id: string, _rev: number) {
    return loadTopicToneOverride(id);
  }

  function applyTone(t: TopicRecord, toneOrNull: number | null) {
    saveTopicToneOverride(t.id, toneOrNull);
    toneRevision += 1;
    colorPopoverTopicId = '';
    onToneChange?.(t.id, toneOrNull);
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

    if (ev.key === 'ArrowRight') {
      nextIdx = (curIdx + 1) % visibleTabs.length;
    } else if (ev.key === 'ArrowLeft') {
      nextIdx = (curIdx - 1 + visibleTabs.length) % visibleTabs.length;
    } else if (ev.key === 'Home') {
      nextIdx = 0;
    } else if (ev.key === 'End') {
      nextIdx = visibleTabs.length - 1;
    }

    if (nextIdx >= 0) {
      ev.preventDefault();
      const targetTab = visibleTabs[nextIdx];
      setActiveTab(targetTab);
      void tick().then(() => {
        if (targetTab === 'topics') {
          topicsTabBtn?.focus();
        } else if (targetTab === 'sessions') {
          sessionsTabBtn?.focus();
        } else if (targetTab === 'jobs') {
          jobsTabBtn?.focus();
        }
      });
    }
  }

  function handleDrawerKeydown(ev: KeyboardEvent) {
    if (ev.key === 'Escape') {
      if (colorPopoverTopicId) {
        ev.preventDefault();
        ev.stopPropagation();
        colorPopoverTopicId = '';

        return;
      }

      if (mergePickerTopicId) {
        ev.preventDefault();
        ev.stopPropagation();
        mergePickerTopicId = '';

        return;
      }

      if (renameTopicId) {
        ev.preventDefault();
        ev.stopPropagation();
        renameTopicId = '';

        return;
      }

      if (open) {
        ev.preventDefault();
        ev.stopPropagation();
        setOpen(false);
      }
    }
  }

  function handleCreateJobClick() {
    if (onOpenCreateSchedule) {
      onOpenCreateSchedule();
    } else {
      schedulesDrawerRef?.onOpenCreate();
    }
  }

  function handleRefreshJobsClick() {
    if (onRefreshSchedules) {
      onRefreshSchedules();
    } else {
      schedulesDrawerRef?.onRefresh();
    }
  }

  function pickDrawerFocusTarget() {
    if (onTopics && topicsTabBtn) {
      return topicsTabBtn;
    }

    if (onSessions && sessionsTabBtn) {
      return sessionsTabBtn;
    }

    if (onJobs && jobsTabBtn) {
      return jobsTabBtn;
    }

    return closeBtnEl || drawerEl;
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
          pickDrawerFocusTarget()?.focus();
        }
      });
    }

    prevOpen = isOpenNow;
  });

  onMount(() => {
    const onDocClick = (ev: MouseEvent) => {
      if (!(colorPopoverTopicId && (ev.target instanceof Element))) {
        return;
      }

      if (!(ev.target.closest('[data-topic-popover]') || ev.target.closest('[data-topic-color-btn]'))) {
        colorPopoverTopicId = '';
      }
    };

    document.addEventListener('click', onDocClick);

    return () => {
      document.removeEventListener('click', onDocClick);
    };
  });
</script>

{#snippet topicCard(t: TopicRecord)}
  {@const _rev = toneRevision}
  {@const topicChannel = String(t.channel_id || "").trim()}
  {@const isOtherChannel = Boolean(topicChannel && channel && topicChannel !== channel)}
  {@const isFocused = Boolean(focusedTopicId && focusedTopicId === t.id && !isOtherChannel)}
  {@const isArchived = t.status === "archived" || t.status === "done"}
  {@const statusText = formatTopicStatusText(t)}
  {@const modelText = t.model
    ? t.model === "auto"
      ? "Auto"
      : String(t.model).split("/").pop()
    : ""}
  {@const preview = t.last_preview || ""}
  {@const mergeTargets = topics.filter((other) => canMergeTopics(t, other))}
  {@const sortedMergeTargets =
    mergePickerTopicId === t.id ? sortTopicsForDrawer(mergeTargets) : null}
  {@const orderedMergeTargets = sortedMergeTargets
    ? [...sortedMergeTargets.ongoing, ...sortedMergeTargets.archived]
    : []}
  {@const canDrag = Boolean(onMergeTopic && mergeTargets.length > 0)}
  {@const tone = getTopicTone(t.id, toneRevision)}
  {@const overrideTone = getTopicOverrideTone(t.id, toneRevision)}
  <article
    class={`border rounded-[10px] px-[11px] py-[9px] flex flex-col gap-[6px] transition-[border-color,background-color] duration-140 [&[data-topic-tone]]:border-l-[3.5px] [&[data-topic-tone]]:border-l-topic-accent ${
      dropTargetTopicId === t.id
        ? "border-accent border-dashed bg-accent-soft"
        : isFocused
          ? "border-accent bg-accent-soft [&[data-topic-tone]]:border-topic-accent [&[data-topic-tone]]:border-l-[3.5px] [&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_12%,var(--surface))]"
          : "border-border-subtle bg-bg"
    }${draggingTopicId === t.id ? " opacity-45" : ""}`}
    data-topic-tone={tone >= 0 ? String(tone) : undefined}
    draggable={canDrag}
    title={canDrag ? 'Drag onto another topic to merge' : undefined}
    ondragstart={(ev) => {
      if (!canDrag) {
        return;
      }
      draggingTopicId = t.id;
      if (ev.dataTransfer) {
        ev.dataTransfer.effectAllowed = 'move';
        ev.dataTransfer.setData('text/plain', t.id);
      }
    }}
    ondragend={() => {
      draggingTopicId = '';
      dropTargetTopicId = '';
    }}
    ondragover={(ev) => {
      if (!onMergeTopic) {
        return;
      }
      const src = topics.find((item) => item.id === draggingTopicId);
      if (!(src && canMergeTopics(src, t))) {
        return;
      }
      ev.preventDefault();
      if (ev.dataTransfer) {
        ev.dataTransfer.dropEffect = 'move';
      }
      dropTargetTopicId = t.id;
    }}
    ondragleave={() => {
      if (dropTargetTopicId === t.id) {
        dropTargetTopicId = '';
      }
    }}
    ondrop={(ev) => {
      dropTargetTopicId = '';
      if (!onMergeTopic) {
        return;
      }
      const srcId = draggingTopicId || ev.dataTransfer?.getData('text/plain') || '';
      draggingTopicId = '';
      const src = topics.find((item) => item.id === srcId);
      if (!(src && canMergeTopics(src, t))) {
        return;
      }
      ev.preventDefault();
      mergePickerTopicId = '';
      onMergeTopic(src, t);
    }}
  >
    <button
      type="button"
      class="bg-transparent border-0 p-0 text-left w-full text-inherit [font:inherit] cursor-pointer flex flex-col gap-[3px]"
      onclick={() => onFocusTopic?.(t.id, t)}
    >
      <div class="flex items-center gap-[6px] min-w-0">
        <span class={topicDotClass(t.attention_state)}></span>
        <span class="flex-1 min-w-0 font-semibold text-[13px] truncate">{t.title || t.slug}</span>
        {#if t.pinned}
          <Badge text="pinned" variant="info" />
        {/if}
        <span class="flex-none text-[11px] text-text-soft">{relTime(t.updated_at)}</span>
      </div>
      <div class="text-xs text-text-soft">
        {#if topicChannel && (hasMultipleChannels || isOtherChannel)}
          <span
            class={`inline-flex items-center px-[6px] py-[1px] mr-[5px] rounded-full border font-mono text-[11px] leading-[1.4] ${isOtherChannel ? "border-[color-mix(in_srgb,var(--accent)_32%,var(--border))] bg-accent-soft text-accent-text" : "border-border bg-surface text-text-muted"}`}
          >
            #{topicChannel}
          </span>
        {/if}
        <code class="inline-code">${t.slug}</code>
        {#if statusText}
          <span> · {statusText}</span>
        {/if}
        {#if modelText}
          <span class="font-mono text-xs"> · {modelText}</span>
        {/if}
      </div>
      {#if preview}
        <div class="truncate text-xs text-text-soft">{preview}</div>
      {/if}
    </button>

    <div class="flex flex-wrap items-center gap-[6px]">
      <button
        type="button"
        class="btn btn-sm"
        class:btn-primary={isFocused}
        title={isOtherChannel ? `Switch to #${topicChannel} and focus this topic` : undefined}
        onclick={() => onFocusTopic?.(isFocused ? "" : t.id, isFocused ? null : t)}
      >
        {isOtherChannel ? "Open" : isFocused ? "Focused" : "Focus"}
      </button>

      {#if t.attention_state === "running" || t.attention_state === "queued"}
        <button
          type="button"
          class="btn btn-sm btn-danger"
          onclick={() => onStopTopic?.(t.id, t)}
        >
          Stop
        </button>
      {/if}

      <button
        type="button"
        class="btn btn-sm"
        title={t.pinned ? "Unpin topic" : "Pin topic (prevents auto-archive)"}
        onclick={() => onTogglePin?.(t)}
      >
        {t.pinned ? "Unpin" : "Pin"}
      </button>

      <button
        type="button"
        class="btn btn-sm"
        onclick={() => onToggleStatus?.(t, isArchived ? "ongoing" : "done")}
      >
        {isArchived ? "Reopen" : "✓ Done"}
      </button>

      {#if onMergeTopic && mergeTargets.length > 0}
        <button
          type="button"
          class="btn btn-sm"
          class:btn-primary={mergePickerTopicId === t.id}
          title="Merge this topic into another topic (or drag onto another card)"
          onclick={(ev) => {
            ev.stopPropagation();
            mergePickerTopicId = mergePickerTopicId === t.id ? "" : t.id;
            renameTopicId = "";
            colorPopoverTopicId = "";
          }}
        >
          Merge ▾
        </button>
      {/if}

      {#if onRenameTopic}
        <button
          type="button"
          class="btn btn-sm"
          class:btn-primary={renameTopicId === t.id}
          title="Rename topic (locks title from auto-updates)"
          onclick={(ev) => {
            ev.stopPropagation();
            startRename(t);
          }}
        >
          Rename
        </button>
      {/if}

      <button
        type="button"
        data-topic-color-btn=""
        class="btn btn-sm"
        class:btn-primary={colorPopoverTopicId === t.id}
        title="Pick topic accent color"
        aria-label="Topic color"
        aria-expanded={colorPopoverTopicId === t.id ? "true" : "false"}
        onclick={(ev) => {
          ev.stopPropagation();
          colorPopoverTopicId = colorPopoverTopicId === t.id ? "" : t.id;
          mergePickerTopicId = "";
          renameTopicId = "";
        }}
      >
        Color
      </button>
    </div>

    {#if colorPopoverTopicId === t.id}
      <div
        data-topic-popover=""
        class="static mt-1 z-[var(--z-popover)] min-w-[180px] max-w-[min(256px,calc(100vw-24px))] bg-surface border border-border-strong rounded-[8px] shadow-[0_8px_24px_rgba(0,0,0,0.2)] p-1 flex flex-col"
      >
        <div class="border-t-0 mt-0 pt-[6px] px-[6px] pb-1 flex flex-col gap-[6px]">
          <div class="flex items-center justify-between gap-2">
            <span class="text-xs text-text-soft">Topic color</span>
            <button
              type="button"
              class={`btn btn-sm px-2 py-0.5 min-h-6 text-[11px] max-[768px]:min-h-9 max-[768px]:px-[10px] max-[768px]:py-1${overrideTone < 0 ? " border-accent bg-accent-soft text-accent-text" : ""}`}
              aria-pressed={overrideTone < 0 ? 'true' : 'false'}
              title="Use deterministic automatic color"
              onclick={() => applyTone(t, null)}
            >
              Auto
            </button>
          </div>
          <fieldset
            class="border-0 m-0 p-0 grid grid-cols-5 gap-[6px]"
            aria-label="Topic color swatches"
          >
            {#each TOPIC_COLOR_PALETTE as pal (pal.id)}
              <button
                type="button"
                class={`w-[26px] h-[26px] p-0 rounded-full border-2 border-[color-mix(in_srgb,var(--surface)_75%,transparent)] bg-topic-accent cursor-pointer justify-self-center transition-[transform,box-shadow] duration-120 hover:scale-[1.08] max-[768px]:w-10 max-[768px]:h-10${tone === pal.id ? " shadow-[0_0_0_2px_var(--surface),0_0_0_4px_var(--topic-accent)]" : ""}`}
                data-topic-tone={String(pal.id)}
                title={pal.label}
                aria-label={`Topic color: ${pal.label}`}
                aria-pressed={overrideTone === pal.id ? 'true' : 'false'}
                onclick={() => applyTone(t, pal.id)}
              ></button>
            {/each}
          </fieldset>
        </div>
      </div>
    {/if}

    {#if renameTopicId === t.id && onRenameTopic}
      <div class="flex items-center gap-[6px] mt-1">
        <input
          bind:this={renameInputEl}
          type="text"
          class="flex-1 min-w-0 px-2 py-1 text-xs max-[768px]:text-[16px]"
          bind:value={renameValue}
          aria-label="New topic title"
          onkeydown={(ev) => {
            ev.stopPropagation();
            if (ev.key === "Enter") {
              ev.preventDefault();
              submitRename(t);
            } else if (ev.key === "Escape") {
              ev.preventDefault();
              renameTopicId = "";
            }
          }}
        />
        <button type="button" class="btn btn-sm btn-primary" onclick={() => submitRename(t)}>
          Save
        </button>
        <button type="button" class="btn btn-sm" onclick={() => (renameTopicId = "")}>Cancel</button>
      </div>
    {/if}

    {#if mergePickerTopicId === t.id && orderedMergeTargets.length > 0 && onMergeTopic}
      <div class="mt-1 p-[6px] border border-border rounded-[6px] bg-surface flex flex-col gap-1">
        <div class="text-xs text-text-soft">Merge "{t.title || t.slug}" into:</div>
        {#each orderedMergeTargets.slice(0, 8) as dst (dst.id)}
          {@const dstTone = resolveTopicTone(dst.id)}
          <button
            type="button"
            class="flex items-center gap-[6px] w-full border-0 rounded-[4px] px-[6px] py-1 bg-transparent text-text [font:inherit] text-xs cursor-pointer text-left hover:bg-accent-soft [&[data-topic-tone]]:border-l-[3px] [&[data-topic-tone]]:border-l-topic-accent"
            data-topic-tone={dstTone >= 0 ? String(dstTone) : undefined}
            onclick={(ev) => {
              ev.stopPropagation();
              mergePickerTopicId = "";
              onMergeTopic(t, dst);
            }}
          >
            <span class={topicDotClass(dst.attention_state)}></span>
            <code class="inline-code text-xs">${dst.slug}</code>
            <span class="flex-1 min-w-0 truncate text-[13px]">{dst.title || ""}</span>
          </button>
        {/each}
      </div>
    {/if}
  </article>
{/snippet}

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
  class={`absolute right-0 w-[min(360px,92vw)] bg-surface border-l border-border-strong shadow-[-8px_0_28px_rgba(0,0,0,0.2)] z-[var(--z-drawer)] flex flex-col max-[768px]:w-full max-[768px]:border-l-0 max-[768px]:border-t max-[768px]:border-t-border-strong ${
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
  <div class="flex items-center justify-between gap-2 px-[14px] py-3 border-b border-border">
    {#if hasTabs}
      <div
        class="inline-flex items-center gap-0.5 p-0.5 rounded-[8px] bg-bg border border-border min-w-0 flex-1 overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
        role="tablist"
        aria-label="Drawer sections"
        tabindex={-1}
        onkeydown={handleTabKeydown}
      >
        <button
          bind:this={topicsTabBtn}
          type="button"
          role="tab"
          class={hideTopicsTab
            ? "hidden"
            : `inline-flex items-center gap-1 border-0 rounded-[6px] px-[7px] py-1 [font:inherit] text-xs whitespace-nowrap cursor-pointer max-[768px]:min-h-9 max-[768px]:px-[10px] ${onTopics ? "bg-surface text-text font-semibold shadow-[0_1px_2px_rgba(0,0,0,0.12)]" : "bg-transparent text-text-muted font-medium"}`}
          aria-selected={onTopics ? "true" : "false"}
          tabindex={onTopics ? 0 : -1}
          onclick={() => setActiveTab("topics")}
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
            onclick={() => setActiveTab("sessions")}
          >
            <span class={sessionsTabDotClass}></span>
            <span>Sessions</span>
            <span class={sessionsBadge.count <= 0 ? "hidden" : "text-[11px] text-text-muted"}>
              {sessionsBadge.count > 0 ? String(sessionsBadge.count) : ""}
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
            onclick={() => setActiveTab("jobs")}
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
          class={onSessions ? `btn btn-sm${sessionsSpawnOpen ? " active" : ""}` : "hidden"}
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
          onclick={handleCreateJobClick}
        >
          + New
        </button>
        <button
          type="button"
          class={onJobs ? "btn btn-sm" : "hidden"}
          title="Refresh scheduled jobs"
          aria-label="Refresh scheduled jobs"
          onclick={handleRefreshJobsClick}
        >
          ↻
        </button>
      {/if}

      <button
        bind:this={closeBtnEl}
        type="button"
        class="btn btn-sm"
        aria-label="Close drawer"
        onclick={() => setOpen(false)}
      >
        ×
      </button>
    </div>
  </div>

  <div class={onTopics ? "px-3 py-2 border-b border-border flex flex-col gap-[6px]" : "hidden"}>
    {#if channelChips.length > 1}
      <div class="flex flex-wrap items-center gap-1">
        <button
          type="button"
          class={`inline-flex items-center gap-[5px] px-[9px] py-[3px] text-[11.5px] rounded-full border font-medium cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-140 ${effectiveChannelFilter === "all" ? "bg-accent border-accent text-accent-fg shadow-btn" : "border-border-subtle bg-surface text-text-muted hover:bg-surface-alt hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))] hover:text-text"}`}
          onclick={() => {
            channelFilter = "all";
          }}
        >
          {totalChipOngoing > 0 ? `All (${totalChipOngoing})` : "All"}
        </button>
        {#each channelChips as c (c.channel)}
          {@const dotClass = c.hasNeeds
            ? "topic-dot topic-dot-needs"
            : c.hasRunning
              ? "topic-dot topic-dot-running"
              : ""}
          <button
            type="button"
            class={`inline-flex items-center gap-[5px] px-[9px] py-[3px] text-[11.5px] rounded-full border font-medium cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-140 ${effectiveChannelFilter === c.channel ? "bg-accent border-accent text-accent-fg shadow-btn" : "border-border-subtle bg-surface text-text-muted hover:bg-surface-alt hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))] hover:text-text"}`}
            onclick={() => {
              channelFilter = effectiveChannelFilter === c.channel ? "all" : c.channel;
            }}
          >
            {#if dotClass}
              <span class={dotClass}></span>
            {/if}
            <span>{c.ongoingCount > 0 ? `#${c.channel} (${c.ongoingCount})` : `#${c.channel}`}</span>
          </button>
        {/each}
      </div>
    {/if}
    <input
      type="search"
      class="w-full px-[10px] py-[6px] rounded-[6px] border border-border-strong bg-bg text-text [font:inherit] text-[13px] max-[768px]:text-[16px]"
      bind:value={filterText}
      placeholder="Filter topics…"
      aria-label="Filter topics"
    />
  </div>

  <div class={onTopics ? "flex-1 basis-0 overflow-y-auto px-3 pt-[10px] pb-[18px] flex flex-col gap-2" : "hidden"}>
    {#if channel !== "events"}
      <button
        type="button"
        class={`flex items-center justify-between w-full px-[10px] py-2 rounded-[8px] border text-text [font:inherit] text-[13px] cursor-pointer ${focusedTopicId === "" ? "border-accent bg-accent-soft" : "border-border bg-bg"}`}
        onclick={() => onFocusTopic?.("", null)}
      >
        <span>◉ All messages in #{channel}</span>
        {#if focusedTopicId === ""}
          <Badge text="active" variant="ok" />
        {/if}
      </button>
    {/if}

    <div class="text-[11px] font-semibold tracking-[0.04em] mt-1 text-text-soft">
      ONGOING ({sortedFilteredTopics.ongoing.length})
    </div>
    {#if sortedFilteredTopics.ongoing.length === 0}
      <div class="text-xs text-text-soft">
        {filterText.trim()
          ? "No matching ongoing topics."
          : "No ongoing topics yet. Send a message in chat to start one."}
      </div>
    {:else}
      {#each sortedFilteredTopics.ongoing as t (t.id)}
        {@render topicCard(t)}
      {/each}
    {/if}

    {#if sortedFilteredTopics.archived.length > 0}
      <button
        type="button"
        class="border-0 bg-transparent text-left px-0.5 py-[6px] cursor-pointer [font:inherit] text-xs text-text-soft"
        onclick={() => {
          showArchived = !showArchived;
        }}
      >
        {showArchived || filterText.trim() ? "▾" : "▸"} Archived &amp; done ({sortedFilteredTopics.archived.length})
      </button>
      {#if showArchived || filterText.trim()}
        {#each sortedFilteredTopics.archived as t (t.id)}
          {@render topicCard(t)}
        {/each}
      {/if}
    {/if}
  </div>

  {#if hasSessions && sessionsPane}
    <div class={onSessions ? "flex-1 basis-0 min-h-0 flex flex-col" : "hidden"}>
      {@render sessionsPane()}
    </div>
  {/if}

  {#if hasJobs}
    {#if schedulesPane}
      <div class={onJobs ? "flex-1 basis-0 min-h-0 flex flex-col" : "hidden"}>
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
