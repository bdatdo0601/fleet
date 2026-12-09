<script lang="ts">
  import { onDestroy, onMount } from "svelte";
  import { api } from "../../lib/api";
  import { relTime } from "../../lib/chat/format";
  import {
    filterScheduleItems,
    formatAskAboutJobPrompt,
    formatFutureRelTime,
    formatNextRun,
    kindBadgeLabel,
    type NormalizedScheduleItem,
    normalizeScheduleItems,
    type RawTimerRecord,
    SCHEDULE_FILTER_CHIPS,
    type ScheduleKind,
    type SchedulesPayload,
    scheduleDotClass,
  } from "../../lib/chat/schedules";
  import type { TopicRecord } from "../../lib/chat/topics";
  import { getStringProp, isObjectLike, readErrorMessage, readJsonObject } from '../../lib/decode';
  import { appStore } from '../../lib/stores/app.svelte';
  import Badge from "../Badge.svelte";
  import { openTimerModal } from "./ScheduleEditorModal.svelte";

  interface Props {
    active?: boolean;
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
  let showInactive = $state(false);
  let nowMs = $state(Date.now());
  let expandedPrompts = $state<Record<string, boolean>>({});
  let busyItemKey = $state("");

  let scheduleData = $state<SchedulesPayload>({
    timers: [],
    notify_jobs: [],
    event_rules: [],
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
    notify_job: activeItems.filter((i) => i.kind === "notify_job").length,
    event_rule: activeItems.filter((i) => i.kind === "event_rule").length,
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
      if (destroyed) {
        return;
      }

      if (loadedOnce && active) {
        nowMs = Date.now();
      }
    }, 60_000);
  }

  function applySchedulePayload(res: SchedulesPayload | null | undefined) {
    const nextData: SchedulesPayload = isObjectLike(res)
      ? res
      : { timers: [], notify_jobs: [], event_rules: [], watches: [], builtin: [] };

    scheduleData = nextData;
    loadedOnce = true;
    nowMs = Date.now();
    startCountdownTicker();
    const { active: latestActive } = normalizeScheduleItems(nextData);
    onBadgeChange?.({ count: latestActive.length, data: nextData });
  }

  export async function refresh() {
    if (destroyed) {
      return;
    }

    activeCtrl?.abort();
    const ctrl = new AbortController();
    activeCtrl = ctrl;
    const seq = ++loadSeq;
    loading = true;
    loadError = '';

    try {
      const res = await api<SchedulesPayload>(
        'GET',
        '/v1/assistant/schedules?include_inactive=1',
        undefined,
        { signal: ctrl.signal }
      );

      if (destroyed || seq !== loadSeq || ctrl.signal.aborted) {
        return;
      }

      applySchedulePayload(res);
    } catch (err) {
      if (destroyed || ctrl.signal.aborted || (err instanceof Error && err.name === 'AbortError')) {
        return;
      }

      if (seq === loadSeq) {
        loadError = readErrorMessage(err, 'Failed to load scheduled jobs');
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
      defaultChannel: activeChannel && activeChannel !== 'events' ? activeChannel : 'general',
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
      type === 'timers_updated' ||
      type === 'notify_jobs_updated' ||
      type === 'watch_created' ||
      type === 'digest_updated' ||
      type === 'config_updated' ||
      type === 'ready'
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

  function buildMetaParts(item: NormalizedScheduleItem) {
    const parts: string[] = [];

    if (item.run_count > 0) {
      parts.push(
        item.max_runs > 0 ? `Runs ${item.run_count}/${item.max_runs}` : `Ran ${item.run_count}x`
      );
    } else if (item.max_runs > 0) {
      parts.push(`Max ${item.max_runs} runs`);
    }

    if (item.last_run_at) {
      parts.push(`Last ${relTime(item.last_run_at, nowMs)}`);
    }

    if (item.expires_at) {
      parts.push(`Expires ${formatFutureRelTime(item.expires_at, nowMs)}`);
    }

    if (item.model) {
      const short = String(item.model).split('/').pop();

      if (short) {
        parts.push(short);
      }
    }

    return parts;
  }

  function extractTimerRecord(item: NormalizedScheduleItem) {
    if ('cron_expr' in item.raw || 'schedule_kind' in item.raw) {
      return item.raw;
    }

    return {
      id: item.id,
      name: item.title,
      prompt: item.description,
      channel_id: item.channel_id,
      topic_id: item.topic_id,
      topic_slug: item.topic_slug,
      topic_title: item.topic_title,
      schedule_kind: item.subkind || 'cron',
      enabled: item.enabled,
      next_run_at: item.next_run_at,
      last_run_at: item.last_run_at,
      updated_at: item.updated_at,
      run_count: item.run_count,
      max_runs: item.max_runs,
      expires_at: item.expires_at,
      model: item.model,
      cron_expr: item.cron_expr,
      interval_seconds: item.interval_seconds,
      fire_at: item.fire_at,
    } satisfies RawTimerRecord;
  }

  async function togglePauseResume(item: NormalizedScheduleItem) {
    const key = itemKey(item);

    if (busyItemKey === key) {
      return;
    }

    busyItemKey = key;

    try {
      await api('PATCH', `/v1/assistant/timers/${encodeURIComponent(item.id)}`, {
        enabled: !item.enabled,
      });
      appStore.toast(item.enabled ? `Paused "${item.title}"` : `Resumed "${item.title}"`, 'ok');
      await refresh();
    } catch (err) {
      appStore.toast(readErrorMessage(err, 'Failed to update timer'), 'error');
    } finally {
      if (busyItemKey === key) {
        busyItemKey = '';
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
        busyItemKey = '';
      }
    }
  }

  async function handleDeleteTimer(item: NormalizedScheduleItem) {
    const ok = await appStore.confirmDialog(
      'Delete Timer',
      `Delete scheduled timer "${item.title}"?`,
      'Delete',
      true
    );

    if (!ok) {
      return;
    }

    try {
      await api('DELETE', `/v1/assistant/timers/${encodeURIComponent(item.id)}`);
      appStore.toast(`Deleted "${item.title}"`, 'ok');
      await refresh();
    } catch (err) {
      appStore.toast(readErrorMessage(err, 'Failed to delete timer'), 'error');
    }
  }

  async function handleRemoveNotifyRule(item: NormalizedScheduleItem) {
    const ok = await appStore.confirmDialog(
      'Remove Notify Rule',
      `Remove rule "${item.title}"?`,
      'Remove',
      true
    );

    if (!ok) {
      return;
    }

    try {
      await api('DELETE', `/v1/assistant/notify-jobs/${encodeURIComponent(item.id)}`);
      appStore.toast(`Removed "${item.title}"`, 'ok');
      await refresh();
    } catch (err) {
      appStore.toast(readErrorMessage(err, 'Failed to remove rule'), 'error');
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
      const sseType = getStringProp(detail, 'type');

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

{#snippet scheduleCard(item: NormalizedScheduleItem)}
  {@const key = itemKey(item)}
  {@const nextInfo = item.enabled
    ? formatNextRun(item.next_run_at, nowMs)
    : { primary: "Paused", countdown: "", overdue: false, exact: "" }}
  {@const isExpanded = Boolean(expandedPrompts[key])}
  {@const metaParts = buildMetaParts(item)}
  {@const isBusy = busyItemKey === key}
  <article
    class={`border border-border-subtle rounded-[10px] px-[11px] py-[9px] bg-bg flex flex-col gap-[6px] transition-[border-color,background-color] duration-140${item.enabled ? "" : " opacity-78"}`}
  >
    <div class="flex items-center gap-[6px] min-w-0">
      <span class={scheduleDotClass(item)}></span>
      <span class="flex-1 min-w-0 font-semibold text-[13px] truncate" title={item.title}>{item.title}</span>
      <Badge
        text={kindBadgeLabel(item)}
        variant={item.kind === "builtin" ? "neutral" : item.enabled ? "info" : "neutral"}
      />
    </div>

    {#if item.kind === "event_rule" || item.kind === "watch"}
      <div class="flex items-center flex-wrap gap-[6px] text-[12.5px]">
        <span class="text-xs text-text-soft">
          {item.enabled ? "Listening" : item.status === "completed" ? "Completed" : "Inactive"}
        </span>
        {#if item.match_query}
          <code class="font-mono text-[11px] px-[6px] py-[1px] rounded-[5px] bg-surface-alt border border-border-subtle text-text-muted">
            {item.match_query}
          </code>
        {/if}
      </div>
    {:else if item.enabled}
      <div class="flex items-center flex-wrap gap-[6px] text-[12.5px]" title={nextInfo.exact || undefined}>
        <span class="flex-none text-xs text-text-soft">Next:</span>
        <span class="font-semibold text-text">{nextInfo.primary}</span>
        {#if nextInfo.countdown}
          <Badge text={nextInfo.countdown} variant={nextInfo.overdue ? "warn" : "info"} />
        {/if}
      </div>
    {:else}
      <div class="flex items-center flex-wrap gap-[6px] text-[12.5px]">
        <span class="text-xs text-text-soft">
          {item.status === "expired"
            ? "Expired"
            : item.status === "completed"
              ? "Completed"
              : "Paused"}
        </span>
      </div>
    {/if}

    <div class="flex items-center flex-wrap gap-[6px] text-text-muted text-xs">
      <span>{item.cadence}</span>
      {#if item.cron_expr}
        <code class="font-mono text-[11px] px-[6px] py-[1px] rounded-[5px] bg-surface-alt border border-border-subtle text-text-muted">
          {item.cron_expr}
        </code>
      {/if}
    </div>

    <div class="flex items-center flex-wrap gap-0.5 text-xs text-text-soft">
      {#if item.topic_id}
        <button
          type="button"
          class="border-0 p-0 bg-transparent text-accent [font:inherit] text-[length:inherit] cursor-pointer hover:underline"
          title={item.topic_title ? `Open topic: ${item.topic_title}` : "Open bound topic"}
          onclick={() =>
            onNavigate?.(
              `#chat/${encodeURIComponent(item.channel_id)}?topic=${encodeURIComponent(item.topic_id)}`,
            )}
        >
          #{item.channel_id} · ${item.topic_slug || item.topic_id}
        </button>
      {:else}
        <button
          type="button"
          class="border-0 p-0 bg-transparent text-accent [font:inherit] text-[length:inherit] cursor-pointer hover:underline"
          title={`Open #${item.channel_id}`}
          onclick={() => onNavigate?.(`#chat/${encodeURIComponent(item.channel_id)}`)}
        >
          #{item.channel_id}
        </button>
      {/if}
      {#if metaParts.length > 0}
        <span> · {metaParts.join(" · ")}</span>
      {/if}
    </div>

    {#if item.description}
      <button
        type="button"
        class={`${isExpanded ? "block" : "line-clamp-2"} border-0 px-[6px] py-1 rounded-[6px] bg-surface-alt text-text-muted [font:inherit] text-xs leading-[1.4] text-left cursor-pointer w-full`}
        title={isExpanded ? "Click to collapse" : "Click to expand full prompt"}
        onclick={() => togglePrompt(item)}
      >
        {item.description}
      </button>
    {/if}

    {#if item.kind === "timer" || onPrefillChat || ((item.kind === "notify_job" || item.kind === "event_rule") && onNavigate) || (item.kind === "builtin" && onOpenSettings)}
      <div class="flex flex-wrap items-center gap-[6px]">
        {#if item.kind === "timer"}
          <button
            type="button"
            class="btn btn-sm"
            disabled={isBusy}
            onclick={() => void togglePauseResume(item)}
          >
            {item.enabled ? "Pause" : "Resume"}
          </button>
          {#if onRunNow}
            <button
              type="button"
              class="btn btn-sm"
              disabled={isBusy}
              onclick={() => void handleRunNow(item)}
            >
              Run now
            </button>
          {/if}
          <button
            type="button"
            class="btn btn-sm"
            onclick={() =>
              openTimerModal({
                timer: extractTimerRecord(item),
                defaultChannel: item.channel_id || activeChannel,
                topics,
                onSaved: refresh,
              })}
          >
            Edit
          </button>
        {/if}

        {#if onPrefillChat}
          <button
            type="button"
            class="btn btn-sm"
            title="Ask about this scheduled job in chat"
            onclick={() => onPrefillChat(formatAskAboutJobPrompt(item))}
          >
            Ask
          </button>
        {/if}

        {#if (item.kind === "notify_job" || item.kind === "event_rule") && onNavigate}
          <button type="button" class="btn btn-sm" onclick={() => onNavigate("#inbox")}>
            Inbox
          </button>
        {/if}

        {#if item.kind === "builtin" && onOpenSettings}
          <button
            type="button"
            class="btn btn-sm"
            onclick={() => onOpenSettings(item.settings_tab || "general")}
          >
            Configure
          </button>
        {/if}

        {#if item.kind === "timer"}
          <button
            type="button"
            class="btn btn-sm btn-danger"
            onclick={() => void handleDeleteTimer(item)}
          >
            Delete
          </button>
        {:else if item.kind === "notify_job" || item.kind === "event_rule"}
          <button
            type="button"
            class="btn btn-sm btn-danger"
            onclick={() => void handleRemoveNotifyRule(item)}
          >
            Remove
          </button>
        {/if}
      </div>
    {/if}
  </article>
{/snippet}

<div class={active ? "flex-1 basis-0 min-h-0 flex flex-col" : "hidden"}>
  <div class="px-3 py-2 border-b border-border flex flex-col gap-[6px]">
    <input
      type="search"
      class="w-full px-[10px] py-[6px] rounded-[6px] border border-border-strong bg-bg text-text [font:inherit] text-[13px] max-[768px]:text-[16px]"
      bind:value={query}
      placeholder="Filter scheduled jobs…"
      aria-label="Filter scheduled jobs"
    />
    <div class="flex flex-wrap items-center gap-1">
      {#each SCHEDULE_FILTER_CHIPS as chip (chip.id)}
        {@const isAct = kindFilter === chip.id}
        {@const cnt = kindCounts[chip.id] || 0}
        <button
          type="button"
          class={`px-3 py-[5px] rounded-full border text-xs font-medium cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-140 ${isAct ? "bg-accent border-accent text-accent-fg shadow-btn" : "border-border-subtle bg-surface text-text-muted hover:bg-surface-alt hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))] hover:text-text"}`}
          onclick={() => {
            kindFilter = chip.id;
          }}
        >
          {cnt > 0 ? `${chip.label} (${cnt})` : chip.label}
        </button>
      {/each}
    </div>
  </div>

  <div class="flex-1 basis-0 overflow-y-auto px-3 pt-[10px] pb-[18px] flex flex-col gap-2">
    {#if loadError}
      <div
        class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-[14px] py-[10px] rounded-[10px] border border-[color-mix(in_srgb,currentColor_24%,transparent)] text-xs bg-danger-bg text-danger-text"
      >
        {loadError}
      </div>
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
          {@render scheduleCard(item)}
        {/each}
      {/if}

      {#if filteredInactive.length > 0}
        <button
          type="button"
          class="border-0 bg-transparent text-left px-0.5 py-[6px] cursor-pointer [font:inherit] text-xs text-text-soft"
          onclick={() => {
            showInactive = !showInactive;
          }}
        >
          {showInactive || query.trim() ? "▾" : "▸"} Paused &amp; completed ({filteredInactive.length})
        </button>
        {#if showInactive || query.trim()}
          {#each filteredInactive as item (itemKey(item))}
            {@render scheduleCard(item)}
          {/each}
        {/if}
      {/if}
    {/if}
  </div>
</div>
