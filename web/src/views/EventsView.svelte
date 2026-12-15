<script lang="ts">
  import { untrack } from "svelte";
  import DeadEventsPanel from "../components/events/DeadEventsPanel.svelte";
  import type { EventEscalationResult } from "../components/events/EventRowCard.svelte";
  import EventsTable from "../components/events/EventsTable.svelte";
  import AlertBanner from "../components/ui/AlertBanner.svelte";
  import EmptyState from "../components/ui/EmptyState.svelte";
  import FilterChips from "../components/ui/FilterChips.svelte";
  import SubTabs from "../components/ui/SubTabs.svelte";
  import { openAgentInspectModal } from "../lib/agentsModals";
  import { api } from "../lib/api";
  import type { ChannelInfo } from "../lib/chat/chatHelpers";
  import { readString } from "../lib/decode";
  import {
    decodeFleetEvent,
    EVENT_SEVERITY_CHIPS,
    EVENT_TYPE_PREFIX_OPTIONS,
    EVENTS_PAGE_SIZE,
    type EventSeverityFilter,
    filterEvents,
    MAX_STREAM_EVENTS,
    mergeLiveEvents,
    resolveEventsNextBeforeID,
  } from "../lib/eventsStream";
  import { setEventTrustForEvent } from "../lib/eventsTrace";
  import { openInboxModal } from "../lib/openInboxModal";
  import { appStore } from "../lib/stores/app.svelte";
  import { createBackoffEventSource } from "../lib/stores/appSse";
  import type { EventsListResponse, FleetEvent, NavContext } from "../lib/types";

  interface Props {
    ctx?: Partial<NavContext>;
    sub?: string;
    embedded?: boolean;
  }

  let { ctx, sub = "", embedded = false }: Props = $props();

  let events = $state<FleetEvent[]>([]);
  let bufferedEvents = $state<FleetEvent[]>([]);
  let channels = $state<ChannelInfo[]>([]);
  let loading = $state(true);
  let loadingMore = $state(false);
  let hasMore = $state(false);
  let nextBeforeID = $state(0);
  let loadError = $state("");
  let paused = $state(false);
  let streamState = $state<"connecting" | "live" | "reconnecting" | "offline">("connecting");

  let severityFilter = $state<EventSeverityFilter>("all");
  let typePrefix = $state("");
  let query = $state(untrack(() => (sub ? decodeURIComponent(sub) : "")));
  let lastSub = untrack(() => sub);
  let busyIds = $state<Set<number>>(new Set());
  let expandedIds = $state<Set<number>>(new Set());
  let escalatedById = $state<Record<number, EventEscalationResult>>({});
  let tableRef = $state<EventsTable | null>(null);
  let activeTab = $state<"live" | "dead">("live");
  let deadCount = $state(0);
  let loadSeq = 0;
  let reconnectStreamFn: (() => void) | null = null;

  const severityCounts = $derived.by(() => {
    const counts: Record<EventSeverityFilter, number> = {
      all: events.length,
      critical: 0,
      error: 0,
      warn: 0,
      info: 0,
    };

    for (const ev of events) {
      const sev = ev.severity.toLowerCase();

      if (sev === "critical" || sev === "error" || sev === "warn" || sev === "info") {
        counts[sev] += 1;
      }
    }

    return counts;
  });

  const severityChipItems = $derived(
    EVENT_SEVERITY_CHIPS.map((c) => ({
      id: c.id,
      label: c.label,
      count: severityCounts[c.id] > 0 ? severityCounts[c.id] : null,
    }))
  );

  const filteredEvents = $derived(
    filterEvents(events, {
      severity: severityFilter,
      typePrefix,
      query,
    })
  );

  const hasActiveFilters = $derived(
    severityFilter !== "all" || typePrefix.length > 0 || query.trim().length > 0
  );

  const loadedCountText = $derived.by(() => {
    if (hasActiveFilters) {
      return `${filteredEvents.length} / ${events.length}`;
    }

    return hasMore ? `${events.length}+` : String(events.length);
  });

  function doNavigate(hash: string) {
    if (ctx?.navigate) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  function setBusy(id: number, on: boolean) {
    const next = new Set(busyIds);

    if (on) {
      next.add(id);
    } else {
      next.delete(id);
    }

    busyIds = next;
  }

  function toggleRow(id: number) {
    const next = new Set(expandedIds);

    if (next.has(id)) {
      next.delete(id);
    } else {
      next.add(id);
    }

    tableRef?.invalidateRowHeight(id);
    expandedIds = next;
  }

  function collapseAll() {
    if (expandedIds.size > 0) {
      tableRef?.invalidateRowHeight();
      expandedIds = new Set();
    }
  }

  function clearFilters() {
    severityFilter = "all";
    typePrefix = "";
    query = "";
  }

  const emptyChannels: ChannelInfo[] = [];

  function fetchEventsAndChannels(signal?: AbortSignal) {
    return Promise.all([
      api<EventsListResponse>("GET", `/v1/events?limit=${EVENTS_PAGE_SIZE}`, undefined, { signal }),
      api<{ channels?: ChannelInfo[] }>("GET", "/v1/assistant/channels", undefined, { signal })
        .then((r) => r.channels || emptyChannels)
        .catch(() => emptyChannels),
    ]);
  }

  function applyInitialResponse(evRes: EventsListResponse, chList: ChannelInfo[]) {
    const incoming = Array.isArray(evRes?.events) ? evRes.events : [];
    const hadEvents = events.length > 0;
    events = mergeLiveEvents(events, incoming, MAX_STREAM_EVENTS);

    if (!hadEvents) {
      hasMore = Boolean(evRes?.has_more);
      nextBeforeID = resolveEventsNextBeforeID(evRes, incoming);
    }

    channels = Array.isArray(chList) ? chList.filter((c) => c.id && c.id !== "events") : [];
    loadError = "";
  }

  function isRequestStale(seq: number) {
    return seq !== loadSeq || Boolean(ctx?.signal?.aborted);
  }

  function commitInitialResult(evRes: EventsListResponse, chList: ChannelInfo[], resetCursor: boolean) {
    if (resetCursor) {
      events = [];
    }

    applyInitialResponse(evRes, chList);
  }

  async function loadInitial(showLoading = true, resetCursor = false) {
    const seq = ++loadSeq;

    if (resetCursor) {
      hasMore = false;
      nextBeforeID = 0;
    }

    if (showLoading && events.length === 0) {
      loading = true;
    }

    try {
      const [evRes, chList] = await fetchEventsAndChannels(ctx?.signal);

      if (!isRequestStale(seq)) {
        commitInitialResult(evRes, chList, resetCursor);
      }
    } catch (err) {
      if (seq === loadSeq && !(err instanceof Error && err.name === "AbortError")) {
        loadError = err instanceof Error ? err.message : String(err);
      }
    } finally {
      if (seq === loadSeq) {
        loading = false;
      }
    }
  }

  function applyOlderPage(res: EventsListResponse, cursor: number) {
    const incoming = Array.isArray(res?.events) ? res.events : [];

    if (incoming.length === 0) {
      hasMore = false;
      nextBeforeID = 0;

      return;
    }

    events = mergeLiveEvents(events, incoming, MAX_STREAM_EVENTS);
    const nextCursor = resolveEventsNextBeforeID(res, incoming);
    hasMore = Boolean(res?.has_more) && nextCursor > 0 && nextCursor < cursor;
    nextBeforeID = hasMore ? nextCursor : 0;
  }

  async function loadOlder() {
    if (!hasMore || loadingMore || loading || nextBeforeID <= 0) {
      return;
    }

    const cursor = nextBeforeID;
    const seq = loadSeq;
    loadingMore = true;

    try {
      const res = await api<EventsListResponse>(
        "GET",
        `/v1/events?limit=${EVENTS_PAGE_SIZE}&before_id=${encodeURIComponent(String(cursor))}`,
        undefined,
        { signal: ctx?.signal }
      );

      if (!isRequestStale(seq)) {
        applyOlderPage(res, cursor);
      }
    } catch (err) {
      if (seq === loadSeq && !(err instanceof Error && err.name === "AbortError")) {
        appStore.toast(err instanceof Error ? err.message : "Failed to load older events", "error");
      }
    } finally {
      if (seq === loadSeq) {
        loadingMore = false;
      }
    }
  }

  function togglePause() {
    if (paused) {
      paused = false;

      if (bufferedEvents.length > 0) {
        events = mergeLiveEvents(events, bufferedEvents, MAX_STREAM_EVENTS);
        bufferedEvents = [];
      }
    } else {
      paused = true;
    }
  }

  async function handleEscalate(ev: FleetEvent, channelID: string, note: string) {
    if (busyIds.has(ev.id)) {
      return;
    }

    setBusy(ev.id, true);

    try {
      const res = await api<{ channel_id?: string; topic_id?: string }>(
        "POST",
        `/v1/assistant/events/${ev.id}/escalate`,
        { channel_id: channelID || "general", note }
      );

      const targetCh = res?.channel_id || channelID || "general";
      const topicID = res?.topic_id || "";

      if (topicID) {
        escalatedById = {
          ...escalatedById,
          [ev.id]: { channel_id: targetCh, topic_id: topicID },
        };
      }

      appStore.toast(`Escalated to #${targetCh}`, "ok");

      if (topicID) {
        doNavigate(`#chat/${encodeURIComponent(targetCh)}?topic=${encodeURIComponent(topicID)}`);
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to escalate event", "error");
    } finally {
      setBusy(ev.id, false);
    }
  }

  async function handleSetTrust(ev: FleetEvent, trust: "trusted" | "untrusted", scope: "actor" | "category") {
    if (busyIds.has(ev.id)) {
      return;
    }

    setBusy(ev.id, true);

    try {
      await setEventTrustForEvent(ev, trust, scope);
      appStore.toast(`Marked ${scope === "actor" && ev.actor ? ev.actor : `${ev.source} · ${ev.type}`} as ${trust}`, "ok");
      await loadInitial(false);
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to update event trust", "error");
    } finally {
      setBusy(ev.id, false);
    }
  }

  function handleStreamMessage(msg: MessageEvent) {
    const rawData = readString(msg.data);

    if (!rawData) {
      return;
    }

    const parsed = decodeFleetEvent(rawData);

    if (!parsed) {
      return;
    }

    if (paused) {
      bufferedEvents = mergeLiveEvents(bufferedEvents, [parsed], MAX_STREAM_EVENTS);
    } else {
      events = mergeLiveEvents(events, [parsed], MAX_STREAM_EVENTS);
    }
  }

  $effect(() => {
    if (sub !== lastSub) {
      lastSub = sub;
      query = sub ? decodeURIComponent(sub) : "";
    }
  });

  $effect(() => {
    void appStore.routeEpoch;
    void sub;
    const sig = ctx?.signal;
    untrack(() => {
      void loadInitial(true);
    });

    if (typeof EventSource === "undefined") {
      streamState = "offline";

      return () => undefined;
    }

    let disposed = false;

    const client = createBackoffEventSource({
      url: "/v1/events/stream",
      eventTypes: ["ready", "event"],
      canConnect: () => !(disposed || sig?.aborted),
      onStatus: (status) => {
        if (disposed) {
          streamState = "offline";

          return;
        }

        streamState = status === "disconnected" ? "offline" : status;
      },
      onOpen: () => {
        if (!disposed) {
          streamState = "live";
        }
      },
      onEvent: (evType, ev) => {
        if (disposed) {
          return;
        }

        streamState = "live";

        if (evType === "event" && ev instanceof MessageEvent) {
          handleStreamMessage(ev);
        }
      },
    });

    const onOnline = () => {
      if (!disposed && streamState !== "live") {
        client.reconnect();
      }
    };

    reconnectStreamFn = () => client.reconnect();
    client.connect(true);

    if (typeof window !== "undefined") {
      window.addEventListener("online", onOnline);
    }

    const cleanup = () => {
      disposed = true;
      reconnectStreamFn = null;
      client.disconnect();

      if (typeof window !== "undefined") {
        window.removeEventListener("online", onOnline);
      }
    };

    sig?.addEventListener("abort", cleanup, { once: true });

    return () => {
      sig?.removeEventListener("abort", cleanup);
      cleanup();
    };
  });

  const streamLabel = $derived(
    paused
      ? `Paused${bufferedEvents.length > 0 ? ` (+${bufferedEvents.length})` : ""}`
      : streamState === "live"
        ? "Live"
        : streamState === "reconnecting"
          ? "Reconnecting"
          : streamState === "connecting"
            ? "Connecting"
            : "Offline"
  );

  const streamBadgeCls = $derived(
    paused
      ? "badge badge-warn"
      : streamState === "live"
        ? "badge badge-ok"
        : streamState === "reconnecting"
          ? "badge badge-warn"
          : "badge"
  );
</script>

<div
  class={`flex flex-col min-h-[360px] min-w-0 ${embedded ? "h-[calc(100dvh-196px)] max-md:h-[calc(100dvh-236px-env(safe-area-inset-bottom))]" : "h-[calc(100dvh-96px)] max-md:h-[calc(100dvh-146px-env(safe-area-inset-bottom))]"}`}
>
  <div class="flex-none flex flex-col gap-2 mb-3">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div class="flex flex-wrap items-center gap-2">
        <h2 class="fn-heading m-0 text-[20px] font-bold" data-fn-args={events.length > 0 ? String(events.length) : undefined}>Event Stream</h2>
        <span class={streamBadgeCls} role="status">{streamLabel}</span>
        {#if events.length > 0}
          <span
            class="font-mono text-[11px] tabular-nums text-text-soft px-2 py-0.5 rounded-full bg-surface-alt border border-border-subtle"
            title="Loaded events"
          >
            {loadedCountText}
          </span>
        {/if}
      </div>
      <div class="flex flex-wrap items-center gap-1.5">
        {#if expandedIds.size > 0}
          <button type="button" class="btn btn-sm" onclick={collapseAll}>
            Collapse all
          </button>
        {/if}
        <button type="button" class="btn btn-sm" onclick={togglePause}>
          {paused
            ? bufferedEvents.length > 0
              ? `Resume (+${bufferedEvents.length} new)`
              : "Resume"
            : "Pause"}
        </button>
        <button
          type="button"
          class="btn btn-sm"
          onclick={() => {
            void loadInitial(true, true);
            reconnectStreamFn?.();
          }}
        >
          Refresh
        </button>
        <button type="button" class="btn btn-sm" onclick={() => openInboxModal(ctx)}>
          Inbox
        </button>
        <button
          type="button"
          class="btn btn-sm"
          onclick={() => doNavigate("#inbox/triage")}
        >
          Configure Triage
        </button>
      </div>
    </div>

    <div class="flex flex-wrap items-center gap-2">
      <input
        type="search"
        class="flex-[1_1_220px] min-w-[180px] h-8 min-h-8 px-2.5 py-1 rounded-[8px] border border-border-strong bg-surface text-text [font:inherit] text-[13px] max-[768px]:text-[16px] max-[768px]:min-h-[38px]"
        bind:value={query}
        placeholder="Filter events by type, source, actor, subject, or text…"
        aria-label="Filter events"
      />
      <select
        class="px-2 py-0 h-8 min-h-8 rounded-[8px] border border-border-strong bg-surface text-text [font:inherit] text-[13px] max-[768px]:text-[16px] max-[768px]:h-[38px]"
        aria-label="Filter by domain"
        bind:value={typePrefix}
      >
        {#each EVENT_TYPE_PREFIX_OPTIONS as opt (opt.value)}
          <option value={opt.value}>{opt.label}</option>
        {/each}
      </select>
      <FilterChips
        items={severityChipItems}
        active={severityFilter}
        ariaLabel="Filter events by severity"
        onSelect={(id) => {
          severityFilter = id;
          tableRef?.resetToTop();
        }}
      />
    </div>
    {#if appStore.isAdmin}
      <SubTabs
        tabs={[
          { id: "live", label: "Live Stream" },
          { id: "dead", label: "Dead Events", count: deadCount > 0 ? deadCount : null },
        ]}
        active={activeTab}
        ariaLabel="Event stream view mode"
        onSelect={(id) => {
          activeTab = id;
        }}
      />
    {/if}
  </div>

  {#if activeTab === "dead" && appStore.isAdmin}
    <div class="flex-1 min-h-0 overflow-y-auto pr-1">
      <DeadEventsPanel
        onDeadCountChange={(c) => {
          deadCount = c;
        }}
      />
    </div>
  {:else if loadError}
    <AlertBanner variant="danger" role="alert">Unable to load Event Stream: {loadError}</AlertBanner>
  {:else if loading && events.length === 0}
    <EmptyState description="Loading Event Stream…" />
  {:else if events.length === 0}
    <EmptyState>No events recorded on the bus yet.</EmptyState>
  {:else}
    <EventsTable
      bind:this={tableRef}
      events={filteredEvents}
      totalCount={events.length}
      {channels}
      {expandedIds}
      {busyIds}
      canManageTrust={appStore.isAdmin}
      {escalatedById}
      {hasMore}
      {loading}
      {loadingMore}
      onToggleRow={toggleRow}
      onClearFilters={clearFilters}
      onLoadOlder={loadOlder}
      onEscalate={handleEscalate}
      onSetTrust={handleSetTrust}
      onInspectSession={(sid) => openAgentInspectModal(sid, () => void loadInitial(false))}
      onNavigate={doNavigate}
    />
  {/if}
</div>
