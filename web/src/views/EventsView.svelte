<script lang="ts">
  import { untrack } from "svelte";
  import EventRowCard, { type EventEscalationResult } from "../components/events/EventRowCard.svelte";
  import AlertBanner from "../components/ui/AlertBanner.svelte";
  import EmptyState from "../components/ui/EmptyState.svelte";
  import FilterChips from "../components/ui/FilterChips.svelte";
  import { openAgentInspectModal } from "../lib/agentsModals";
  import { api } from "../lib/api";
  import type { ChannelInfo } from "../lib/chat/chatHelpers";
  import { readString } from "../lib/decode";
  import {
    decodeFleetEvent,
    EVENT_SEVERITY_CHIPS,
    EVENT_TYPE_PREFIX_OPTIONS,
    type EventSeverityFilter,
    filterEvents,
    MAX_STREAM_EVENTS,
    mergeLiveEvents,
  } from "../lib/eventsStream";
  import { appStore } from "../lib/stores/app.svelte";
  import type { EventsListResponse, FleetEvent, NavContext } from "../lib/types";

  interface Props {
    ctx?: Partial<NavContext>;
    sub?: string;
  }

  let { ctx, sub = "" }: Props = $props();

  let events = $state<FleetEvent[]>([]);
  let bufferedEvents = $state<FleetEvent[]>([]);
  let channels = $state<ChannelInfo[]>([]);
  let loading = $state(true);
  let loadError = $state("");
  let paused = $state(false);
  let streamState = $state<"connecting" | "live" | "reconnecting" | "offline">("connecting");

  let severityFilter = $state<EventSeverityFilter>("all");
  let typePrefix = $state("");
  let query = $state(untrack(() => (sub ? decodeURIComponent(sub) : "")));
  let busyIds = $state<Record<number, boolean>>({});
  let escalatedById = $state<Record<number, EventEscalationResult>>({});
  let loadSeq = 0;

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

  function doNavigate(hash: string) {
    if (ctx?.navigate) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  function setBusy(id: number, on: boolean) {
    const next = { ...busyIds };

    if (on) {
      next[id] = true;
    } else {
      delete next[id];
    }

    busyIds = next;
  }

  const emptyChannels: ChannelInfo[] = [];

  function fetchEventsAndChannels(signal?: AbortSignal) {
    return Promise.all([
      api<EventsListResponse>("GET", "/v1/events?limit=150", undefined, { signal }),
      api<{ channels?: ChannelInfo[] }>("GET", "/v1/assistant/channels", undefined, { signal })
        .then((r) => r.channels || emptyChannels)
        .catch(() => emptyChannels),
    ]);
  }

  function applyInitialResponse(evRes: EventsListResponse, chList: ChannelInfo[]) {
    const incoming = Array.isArray(evRes?.events) ? evRes.events : [];
    events = mergeLiveEvents(events, incoming, MAX_STREAM_EVENTS);
    channels = Array.isArray(chList) ? chList.filter((c) => c.id && c.id !== "events") : [];
    loadError = "";
  }

  async function loadInitial(showLoading = true) {
    const seq = ++loadSeq;

    if (showLoading && events.length === 0) {
      loading = true;
    }

    try {
      const [evRes, chList] = await fetchEventsAndChannels(ctx?.signal);

      if (seq === loadSeq && !ctx?.signal?.aborted) {
        applyInitialResponse(evRes, chList);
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
    if (busyIds[ev.id]) {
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

  $effect(() => {
    const sig = ctx?.signal;
    untrack(() => {
      void loadInitial(true);
    });

    if (typeof EventSource === "undefined") {
      streamState = "offline";

      return () => undefined;
    }

    const es = new EventSource("/v1/events/stream");
    streamState = "connecting";

    const onReady = () => {
      streamState = "live";
    };

    const onEvent = (msg: MessageEvent) => {
      streamState = "live";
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
    };

    const onError = () => {
      streamState = es.readyState === EventSource.CLOSED ? "offline" : "reconnecting";
    };

    es.addEventListener("ready", onReady);
    es.addEventListener("event", onEvent);
    es.addEventListener("error", onError);

    const cleanup = () => {
      es.removeEventListener("ready", onReady);
      es.removeEventListener("event", onEvent);
      es.removeEventListener("error", onError);
      es.close();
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

<div>
  <div class="flex flex-col gap-2.5 mb-4">
    <div class="flex flex-wrap items-center justify-between gap-2.5">
      <div class="flex flex-wrap items-center gap-2.5">
        <h2 class="m-0 text-[20px] font-bold tracking-[-0.02em]">Event Stream</h2>
        <span class={streamBadgeCls} role="status">{streamLabel}</span>
      </div>
      <div class="flex flex-wrap gap-2">
        <button type="button" class="btn btn-sm" onclick={togglePause}>
          {paused
            ? bufferedEvents.length > 0
              ? `Resume (+${bufferedEvents.length} new)`
              : "Resume"
            : "Pause"}
        </button>
        <button type="button" class="btn btn-sm" onclick={() => void loadInitial(true)}>
          Refresh
        </button>
        <button type="button" class="btn btn-sm" onclick={() => doNavigate("#inbox")}>
          Inbox
        </button>
      </div>
    </div>

    <div class="flex flex-wrap items-center gap-2">
      <input
        type="search"
        class="flex-1 min-w-[200px] px-2.5 py-1.5 rounded-[8px] border border-border-strong bg-surface text-text [font:inherit] text-[13px] max-[768px]:text-[16px]"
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
    </div>

    <FilterChips
      items={severityChipItems}
      active={severityFilter}
      ariaLabel="Filter events by severity"
      onSelect={(id) => {
        severityFilter = id;
      }}
    />
  </div>

  {#if loadError}
    <AlertBanner variant="danger" role="alert">Unable to load Event Stream: {loadError}</AlertBanner>
  {:else if loading && events.length === 0}
    <EmptyState description="Loading Event Stream…" />
  {:else if filteredEvents.length === 0}
    <EmptyState>
      {events.length === 0
        ? "No events recorded on the bus yet."
        : "No events match the current filters."}
    </EmptyState>
  {:else}
    <div class="flex flex-col gap-2.5">
      {#each filteredEvents as ev (ev.id)}
        <EventRowCard
          event={ev}
          {channels}
          busy={Boolean(busyIds[ev.id])}
          escalated={escalatedById[ev.id] || null}
          onEscalate={handleEscalate}
          onInspectSession={(sid) => openAgentInspectModal(sid, () => void loadInitial(false))}
          onNavigate={doNavigate}
        />
      {/each}
    </div>
  {/if}
</div>
