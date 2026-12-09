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

    return 'topic-dot hidden';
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

    return 'topic-dot hidden';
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

      if (!(ev.target.closest('.topic-popover') || ev.target.closest('.topic-color-btn'))) {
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
    class="topic-card"
    class:topic-card-active={isFocused}
    class:topic-card-dragging={draggingTopicId === t.id}
    class:topic-card-drop-target={dropTargetTopicId === t.id}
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
      class="topic-card-main"
      style="background: none; border: 0; padding: 0; text-align: left; width: 100%; color: inherit; font: inherit;"
      onclick={() => onFocusTopic?.(t.id, t)}
    >
      <div class="topic-card-head">
        <span class={topicDotClass(t.attention_state)}></span>
        <span class="topic-card-title">{t.title || t.slug}</span>
        {#if t.pinned}
          <Badge text="pinned" variant="info" />
        {/if}
        <span class="small muted topic-card-time">{relTime(t.updated_at)}</span>
      </div>
      <div class="topic-card-meta small muted">
        {#if topicChannel && (hasMultipleChannels || isOtherChannel)}
          <span class="topic-channel-tag" class:topic-channel-tag-other={isOtherChannel}>
            #{topicChannel}
          </span>
        {/if}
        <code class="inline-code">${t.slug}</code>
        {#if statusText}
          <span> · {statusText}</span>
        {/if}
        {#if modelText}
          <span class="mono"> · {modelText}</span>
        {/if}
      </div>
      {#if preview}
        <div class="topic-card-preview small muted">{preview}</div>
      {/if}
    </button>

    <div class="actions-row topic-card-actions">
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
        class="btn btn-sm topic-color-btn"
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
      <div class="topic-popover" style="position: static; margin-top: 4px;">
        <div class="topic-popover-colors" style="border-top: 0; margin-top: 0;">
          <div class="topic-popover-colors-head">
            <span class="small muted">Topic color</span>
            <button
              type="button"
              class="btn btn-sm topic-popover-auto"
              class:is-selected={overrideTone < 0}
              aria-pressed={overrideTone < 0 ? 'true' : 'false'}
              title="Use deterministic automatic color"
              onclick={() => applyTone(t, null)}
            >
              Auto
            </button>
          </div>
          <fieldset
            class="topic-popover-swatches"
            aria-label="Topic color swatches"
            style="border: 0; margin: 0; padding: 0;"
          >
            {#each TOPIC_COLOR_PALETTE as pal (pal.id)}
              <button
                type="button"
                class="topic-color-swatch"
                class:is-selected={tone === pal.id}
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
      <div class="topic-rename-row">
        <input
          bind:this={renameInputEl}
          type="text"
          class="topic-rename-input"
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
      <div class="topic-merge-picker">
        <div class="small muted">Merge "{t.title || t.slug}" into:</div>
        {#each orderedMergeTargets.slice(0, 8) as dst (dst.id)}
          {@const dstTone = resolveTopicTone(dst.id)}
          <button
            type="button"
            class="topic-merge-option"
            data-topic-tone={dstTone >= 0 ? String(dstTone) : undefined}
            onclick={(ev) => {
              ev.stopPropagation();
              mergePickerTopicId = "";
              onMergeTopic(t, dst);
            }}
          >
            <span class={topicDotClass(dst.attention_state)}></span>
            <code class="inline-code small">${dst.slug}</code>
            <span class="topic-ac-title">{dst.title || ""}</span>
          </button>
        {/each}
      </div>
    {/if}
  </article>
{/snippet}

<button
  type="button"
  class="topics-drawer-backdrop"
  class:hidden={!open}
  aria-label="Close topics drawer"
  tabindex={-1}
  style="border: 0; padding: 0;"
  onclick={() => setOpen(false)}
></button>

<!-- svelte-ignore a11y_no_noninteractive_element_interactions -->
<div
  bind:this={drawerEl}
  class="topics-drawer"
  class:open
  class:drawer-kb-active={keyboardActive}
  role="dialog"
  aria-label={hasSessions ? "Topics and sessions drawer" : "Channel topics"}
  aria-hidden={open ? "false" : "true"}
  inert={!open}
  tabindex={-1}
  onkeydown={handleDrawerKeydown}
>
  <div class="topics-drawer-head">
    {#if hasTabs}
      <div
        class="drawer-tab-bar"
        role="tablist"
        aria-label="Drawer sections"
        tabindex={-1}
        onkeydown={handleTabKeydown}
      >
        <button
          bind:this={topicsTabBtn}
          type="button"
          role="tab"
          class="drawer-tab"
          class:hidden={hideTopicsTab}
          class:active={onTopics}
          aria-selected={onTopics ? "true" : "false"}
          tabindex={onTopics ? 0 : -1}
          onclick={() => setActiveTab("topics")}
        >
          <span class={topicsTabDotClass}></span>
          <span>Topics</span>
          <span class="drawer-tab-count" class:hidden={ongoingTopicsCount === 0}>
            {ongoingTopicsCount > 0 ? String(ongoingTopicsCount) : ""}
          </span>
        </button>

        {#if hasSessions}
          <button
            bind:this={sessionsTabBtn}
            type="button"
            role="tab"
            class="drawer-tab"
            class:active={onSessions}
            aria-selected={onSessions ? "true" : "false"}
            tabindex={onSessions ? 0 : -1}
            onclick={() => setActiveTab("sessions")}
          >
            <span class={sessionsTabDotClass}></span>
            <span>Sessions</span>
            <span class="drawer-tab-count" class:hidden={sessionsBadge.count <= 0}>
              {sessionsBadge.count > 0 ? String(sessionsBadge.count) : ""}
            </span>
          </button>
        {/if}

        {#if hasJobs}
          <button
            bind:this={jobsTabBtn}
            type="button"
            role="tab"
            class="drawer-tab"
            class:active={onJobs}
            aria-selected={onJobs ? "true" : "false"}
            tabindex={onJobs ? 0 : -1}
            onclick={() => setActiveTab("jobs")}
          >
            <span>Jobs</span>
            <span class="drawer-tab-count" class:hidden={effectiveJobsCount <= 0}>
              {effectiveJobsCount > 0 ? String(effectiveJobsCount) : ""}
            </span>
          </button>
        {/if}
      </div>
    {:else}
      <div class="actions-row">
        <strong>{headerTitle}</strong>
      </div>
    {/if}

    <div class="actions-row drawer-head-actions">
      <button
        type="button"
        class="btn btn-sm"
        class:hidden={!onTopics}
        title="Create a new topic in this channel"
        onclick={() => onCreateTopic?.()}
      >
        + New
      </button>

      {#if hasSessions}
        <button
          type="button"
          class="btn btn-sm"
          class:hidden={!onSessions}
          class:active={sessionsSpawnOpen}
          title="Spawn a Fleet agent session"
          onclick={() => onToggleSpawnSession?.()}
        >
          + Spawn
        </button>
        <button
          type="button"
          class="btn btn-sm"
          class:hidden={!onSessions}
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
          class="btn btn-sm"
          class:hidden={!onJobs}
          title="Create a new scheduled timer"
          onclick={handleCreateJobClick}
        >
          + New
        </button>
        <button
          type="button"
          class="btn btn-sm"
          class:hidden={!onJobs}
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

  <div class="topics-drawer-filter" class:hidden={!onTopics}>
    {#if channelChips.length > 1}
      <div class="chips-row topics-channel-chips">
        <button
          type="button"
          class="chip"
          class:active={effectiveChannelFilter === "all"}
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
            class="chip"
            class:active={effectiveChannelFilter === c.channel}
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
      class="topics-search"
      bind:value={filterText}
      placeholder="Filter topics…"
      aria-label="Filter topics"
    />
  </div>

  <div class="topics-drawer-body" class:hidden={!onTopics}>
    {#if channel !== "events"}
      <button
        type="button"
        class="topic-all-btn"
        class:active={focusedTopicId === ""}
        onclick={() => onFocusTopic?.("", null)}
      >
        <span>◉ All messages in #{channel}</span>
        {#if focusedTopicId === ""}
          <Badge text="active" variant="ok" />
        {/if}
      </button>
    {/if}

    <div class="topic-section-label small muted">
      ONGOING ({sortedFilteredTopics.ongoing.length})
    </div>
    {#if sortedFilteredTopics.ongoing.length === 0}
      <div class="small muted topic-empty-note">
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
        class="topic-archive-toggle small muted"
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
    <div class="sessions-drawer-pane" class:hidden={!onSessions}>
      {@render sessionsPane()}
    </div>
  {/if}

  {#if hasJobs}
    {#if schedulesPane}
      <div class="schedules-drawer-pane" class:hidden={!onJobs}>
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
