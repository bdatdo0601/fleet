<script lang="ts">
  import { onDestroy, onMount } from "svelte";
  import { api } from "../../lib/api";
  import {
    filterScheduleItems,
    type NormalizedScheduleItem,
    normalizeScheduleItems,
    SCHEDULE_FILTER_CHIPS,
    type ScheduleKind,
    type SchedulesPayload,
  } from "../../lib/chat/schedules";
  import type { TopicRecord } from "../../lib/chat/topics";
  import { getStringProp, isObjectLike, readErrorMessage, readJsonObject } from "../../lib/decode";
  import { deepEqual, reconcileValue } from "../../lib/reconcile";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import FilterChips from "../ui/FilterChips.svelte";
  import SubTabs from "../ui/SubTabs.svelte";
  import { openTimerModal } from "./ScheduleEditorModal.svelte";
  import DiscoveryTab from "./schedules/DiscoveryTab.svelte";
  import GoalsTab from "./schedules/GoalsTab.svelte";
  import ScheduleCard from "./schedules/ScheduleCard.svelte";
  import {
    deleteTimerItem,
    deleteWatchItem,
    extractTimerRecord,
    toggleTimerEnabled,
  } from "./schedules/scheduleActions";

  interface Props {
    active?: boolean;
    standalone?: boolean;
    activeChannel?: string;
    topics?: readonly TopicRecord[];
    onNavigate?: (hash: string) => void;
    onPrefillChat?: (promptText: string) => void;
    onOpenSettings?: (tab: string) => void;
    onBadgeChange?: (info: { count: number; data: SchedulesPayload }) => void;
    onRunNow?: (item: NormalizedScheduleItem) => Promise<void> | void;
  }

  let {
    active = true,
    standalone = false,
    activeChannel = "general",
    topics = [],
    onNavigate,
    onPrefillChat,
    onOpenSettings,
    onBadgeChange,
    onRunNow,
  }: Props = $props();

  let loadedOnce = $state(false);
  let loading = $state(false);
  let loadError = $state("");
  let kindFilter = $state<"all" | ScheduleKind>("all");
  let query = $state("");
  let drawerSubTab = $state<"schedules" | "goals" | "discovery">("schedules");
  let showInactive = $state(false);
  let nowMs = $state(Date.now());
  let expandedPrompts = $state<Record<string, boolean>>({});
  let busyItemKey = $state("");

  let scheduleData = $state<SchedulesPayload>({
    timers: [],
    watches: [],
    builtin: [],
    counts: { total_active: 0 },
  });

  let loadSeq = 0;
  let refreshTimer: ReturnType<typeof setTimeout> | null = null;
  let countdownTicker: ReturnType<typeof setInterval> | null = null;
  let activeCtrl: AbortController | null = null;
  let destroyed = false;
  let prevActive = false;

  const normalized = $derived(normalizeScheduleItems(scheduleData));
  const activeItems = $derived(normalized.active);
  const inactiveItems = $derived(normalized.inactive);

  const kindCounts = $derived<Record<"all" | ScheduleKind, number>>({
    all: activeItems.length,
    timer: activeItems.filter((i) => i.kind === "timer").length,
    watch: activeItems.filter((i) => i.kind === "watch").length,
    builtin: activeItems.filter((i) => i.kind === "builtin").length,
  });

  const filteredActive = $derived(filterScheduleItems(activeItems, { kindFilter, query }));
  const filteredInactive = $derived(filterScheduleItems(inactiveItems, { kindFilter, query }));

  const tzParts = $derived(
    scheduleData.server_timezone
      ? [
          scheduleData.server_timezone,
          scheduleData.server_tz_abbr,
          scheduleData.server_tz_offset,
        ].filter(Boolean)
      : [],
  );

  function startCountdownTicker() {
    if (destroyed || countdownTicker) {
      return;
    }

    countdownTicker = setInterval(() => {
      if (!destroyed && loadedOnce && active) {
        nowMs = Date.now();
      }
    }, 60_000);
  }

  function applySchedulePayload(res: SchedulesPayload | null | undefined) {
    const nextData: SchedulesPayload = isObjectLike(res)
      ? res
      : { timers: [], watches: [], builtin: [] };

    const changed = !(loadedOnce && deepEqual(scheduleData, nextData));
    scheduleData = reconcileValue(scheduleData, nextData);
    loadedOnce = true;
    startCountdownTicker();

    if (changed) {
      nowMs = Date.now();
      const { active: latestActive } = normalizeScheduleItems(scheduleData);
      onBadgeChange?.({ count: latestActive.length, data: scheduleData });
    }
  }

  export async function refresh() {
    if (destroyed) {
      return;
    }

    activeCtrl?.abort();
    const ctrl = new AbortController();
    activeCtrl = ctrl;
    const seq = ++loadSeq;
    loading = !loadedOnce;

    if (!loadedOnce) {
      loadError = "";
    }

    try {
      const res = await api<SchedulesPayload>(
        "GET",
        "/v1/assistant/schedules?include_inactive=1",
        undefined,
        { signal: ctrl.signal },
      );

      if (destroyed || seq !== loadSeq || ctrl.signal.aborted) {
        return;
      }

      loadError = "";
      applySchedulePayload(res);
    } catch (err) {
      if (destroyed || ctrl.signal.aborted || (err instanceof Error && err.name === "AbortError")) {
        return;
      }

      if (seq === loadSeq && !loadedOnce) {
        loadError = readErrorMessage(err, "Failed to load scheduled jobs");
      }
    } finally {
      if (seq === loadSeq) {
        loading = false;
      }

      if (activeCtrl === ctrl) {
        activeCtrl = null;
      }
    }
  }

  export function onActivate() {
    void refresh();
  }

  export function onRefresh() {
    void refresh();
  }

  export function onOpenCreate() {
    openTimerModal({
      defaultChannel: activeChannel && activeChannel !== "events" ? activeChannel : "general",
      topics,
      onSaved: refresh,
    });
  }

  function scheduleDebouncedRefresh() {
    if (destroyed || refreshTimer) {
      return;
    }

    refreshTimer = setTimeout(() => {
      refreshTimer = null;

      if (!destroyed) {
        void refresh();
      }
    }, 250);
  }

  export function handleSSE(type: string) {
    if (
      type === "timers_updated" ||
      type === "watch_created" ||
      type === "watch_deleted" ||
      type === "digest_updated" ||
      type === "config_updated" ||
      type === "ready"
    ) {
      if (loadedOnce) {
        scheduleDebouncedRefresh();
      }
    }
  }

  function itemKey(item: NormalizedScheduleItem) {
    return `${item.kind}:${item.id}`;
  }

  function togglePrompt(item: NormalizedScheduleItem) {
    const key = itemKey(item);
    expandedPrompts = { ...expandedPrompts, [key]: !expandedPrompts[key] };
  }

  async function togglePauseResume(item: NormalizedScheduleItem) {
    const key = itemKey(item);

    if (busyItemKey === key) {
      return;
    }

    busyItemKey = key;

    try {
      if (await toggleTimerEnabled(item)) {
        await refresh();
      }
    } finally {
      if (busyItemKey === key) {
        busyItemKey = "";
      }
    }
  }

  async function handleRunNow(item: NormalizedScheduleItem) {
    if (!onRunNow) {
      return;
    }

    const key = itemKey(item);

    if (busyItemKey === key) {
      return;
    }

    busyItemKey = key;

    try {
      await onRunNow(item);
    } finally {
      if (busyItemKey === key) {
        busyItemKey = "";
      }
    }
  }

  async function handleDeleteTimer(item: NormalizedScheduleItem) {
    if (await deleteTimerItem(item)) {
      await refresh();
    }
  }

  async function handleDeleteWatch(item: NormalizedScheduleItem) {
    const key = itemKey(item);

    if (busyItemKey === key) {
      return;
    }

    busyItemKey = key;

    try {
      if (await deleteWatchItem(item)) {
        await refresh();
      }
    } finally {
      if (busyItemKey === key) {
        busyItemKey = "";
      }
    }
  }

  $effect(() => {
    const isAct = active;

    if (isAct && !prevActive) {
      void refresh();
    }

    prevActive = isAct;
  });

  onMount(() => {
    const onSSE = (ev: Event) => {
      if (!(ev instanceof CustomEvent)) {
        return;
      }

      const detail = readJsonObject(ev.detail);
      const sseType = getStringProp(detail, "type");

      if (sseType) {
        handleSSE(sseType);
      }
    };

    window.addEventListener("fleet-sse", onSSE);

    return () => {
      window.removeEventListener("fleet-sse", onSSE);
    };
  });

  onDestroy(() => {
    destroyed = true;
    activeCtrl?.abort();

    if (refreshTimer) {
      clearTimeout(refreshTimer);
      refreshTimer = null;
    }

    if (countdownTicker) {
      clearInterval(countdownTicker);
      countdownTicker = null;
    }
  });
</script>

{#snippet renderCard(item: NormalizedScheduleItem)}
  {@const key = itemKey(item)}
  <ScheduleCard
    {item}
    {nowMs}
    isExpanded={Boolean(expandedPrompts[key])}
    isBusy={busyItemKey === key}
    hasRunNow={Boolean(onRunNow)}
    onTogglePrompt={() => togglePrompt(item)}
    onTogglePauseResume={() => void togglePauseResume(item)}
    onRunNow={() => void handleRunNow(item)}
    onEdit={() =>
      openTimerModal({
        timer: extractTimerRecord(item),
        defaultChannel: item.channel_id || activeChannel,
        topics,
        onSaved: refresh,
      })}
    {onPrefillChat}
    {onNavigate}
    {onOpenSettings}
    onDeleteTimer={() => void handleDeleteTimer(item)}
    onDeleteWatch={() => void handleDeleteWatch(item)}
  />
{/snippet}

<div class={active ? "flex-1 basis-0 min-h-0 min-w-0 flex flex-col" : "hidden"}>
  <SubTabs
    tabs={[
      { id: "schedules", label: "Schedules" },
      { id: "goals", label: "Goals" },
      { id: "discovery", label: "Discovery" },
    ]}
    active={drawerSubTab}
    ariaLabel="Automation views"
    className="px-3 pt-2"
    onSelect={(id) => { drawerSubTab = id; }}
  />
  {#if drawerSubTab === "goals"}
    <GoalsTab />
  {:else if drawerSubTab === "discovery"}
    <DiscoveryTab />
  {:else}
  {#if standalone}
    <div class="flex items-center justify-between gap-2 px-3 py-2 border-b border-border">
      <span class="text-xs text-text-soft">Timers, recurring monitors, and built-in cron jobs</span>
      <div class="flex items-center gap-1.5 shrink-0">
        <button
          type="button"
          class="btn btn-sm"
          title="Create a new scheduled timer"
          onclick={onOpenCreate}
        >
          + New
        </button>
        <button type="button" class="btn btn-sm" aria-label="Refresh scheduled jobs" onclick={onRefresh}>
          ↻
        </button>
      </div>
    </div>
  {/if}
  <div class="px-3 py-2 border-b border-border flex flex-col gap-[6px]">
    <input
      type="search"
      class="w-full px-[10px] py-[6px] rounded-[6px] border border-border-strong bg-bg text-text [font:inherit] text-[13px] max-[768px]:text-[16px]"
      bind:value={query}
      placeholder="Filter scheduled jobs…"
      aria-label="Filter scheduled jobs"
    />
    <FilterChips
      items={SCHEDULE_FILTER_CHIPS.map((chip) => ({
        id: chip.id,
        label: chip.label,
        count: kindCounts[chip.id] || null,
      }))}
      active={kindFilter}
      ariaLabel="Filter schedules by kind"
      onSelect={(id) => {
        kindFilter = id;
      }}
    />
  </div>

  <div class="flex-1 basis-0 min-h-0 min-w-0 overflow-y-auto overflow-x-hidden px-3 pt-[10px] pb-[18px] flex flex-col gap-2">
    {#if loadError}
      <AlertBanner variant="danger" role="alert">{loadError}</AlertBanner>
    {/if}
    {#if !loadedOnce && loading}
      <div class="text-xs text-text-soft">Loading scheduled jobs…</div>
    {:else}
      {#if tzParts.length > 0}
        <div class="text-[11.5px] leading-[1.35] pt-1 px-0.5 pb-0.5 text-text-soft">
          Cron runs on server time ({tzParts.join(" · ")}) · Next runs shown in local time
        </div>
      {/if}

      <div class="text-[11px] font-semibold tracking-[0.04em] mt-1 text-text-soft">
        ACTIVE ({filteredActive.length})
      </div>
      {#if filteredActive.length === 0}
        <div class="text-xs text-text-soft">
          {activeItems.length === 0
            ? "No scheduled or recurring jobs active. Click + New to schedule one."
            : "No active scheduled jobs match this filter."}
        </div>
      {:else}
        {#each filteredActive as item (itemKey(item))}
          {@render renderCard(item)}
        {/each}
      {/if}

      {#if filteredInactive.length > 0}
        <button
          type="button"
          class="border-0 bg-transparent text-left px-1.5 py-[6px] rounded-[6px] cursor-pointer [font:inherit] text-xs text-text-soft hover:text-text hover:bg-surface-alt transition-colors"
          onclick={() => {
            showInactive = !showInactive;
          }}
        >
          {showInactive || query.trim() ? "▾" : "▸"} Paused &amp; completed ({filteredInactive.length})
        </button>
        {#if showInactive || query.trim()}
          {#each filteredInactive as item (itemKey(item))}
            {@render renderCard(item)}
          {/each}
        {/if}
      {/if}
    {/if}
  </div>
  {/if}
</div>
