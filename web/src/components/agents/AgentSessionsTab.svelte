<script lang="ts">
  import {
    type AgentStateChip,
    bucketAgentSessions,
    closeAllAgents,
    computeScopeLiveStats,
    filterSessionsByFacets,
    filterSessionsByStateChip,
    type RespondPayload,
    respondToPendingSession,
  } from "../../lib/agents";
  import { filterDrawerSessions } from "../../lib/chat/sessions";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { SessionOwnerSummary } from "../../lib/triageTypes";
  import type { AgentSession, PathsCatalog } from "../../lib/types";
  import { ALERT_DANGER_CLS, chipCls, EMPTY_BOX_CLS } from "../../lib/uiClasses";
  import KanbanBoard, { type KanbanColumn } from "../KanbanBoard.svelte";
  import Section from "../Section.svelte";
  import FilterChips from "../ui/FilterChips.svelte";
  import ViewToggle from "../ViewToggle.svelte";
  import AgentSessionCard from "./AgentSessionCard.svelte";
  import AgentSessionsTable from "./AgentSessionsTable.svelte";
  import SessionActivitySummary from "./SessionActivitySummary.svelte";

  interface Props {
    layout?: "page" | "drawer";
    sessions: AgentSession[];
    sessionOwners?: Record<string, SessionOwnerSummary>;
    deviceIPMap?: Record<string, string>;
    pathsCatalog?: PathsCatalog;
    devices?: string[];
    loading: boolean;
    loadedOnce?: boolean;
    loadError?: string;
    highlightWaiting?: boolean;
    viewMode?: "board" | "list";
    showStale?: boolean;
    stateChip?: AgentStateChip;
    deviceFilter?: string;
    harnessFilter?: string;
    repoFilter?: string;
    queryFilter?: string;
    onPersistedChange?: () => void;
    onViewModeChange?: (next: "board" | "list") => void;
    onSpawn?: () => void;
    onAskInChat?: (session: AgentSession) => Promise<void> | void;
    onOpenFleet?: () => void;
    onRefresh: () => Promise<void>;
  }

  let {
    layout = "page",
    sessions,
    sessionOwners = {},
    deviceIPMap = {},
    pathsCatalog = { paths: [], repos: [], workspaces: {} },
    devices = [],
    loading,
    loadedOnce = false,
    loadError = "",
    highlightWaiting = false,
    viewMode = "board",
    showStale = $bindable(false),
    stateChip = $bindable<AgentStateChip>("live"),
    deviceFilter = $bindable(""),
    harnessFilter = $bindable(""),
    repoFilter = $bindable(""),
    queryFilter = $bindable(""),
    onPersistedChange = () => undefined,
    onViewModeChange = () => undefined,
    onSpawn,
    onAskInChat,
    onOpenFleet,
    onRefresh,
  }: Props = $props();

  let activeAttachID = $state("");
  let respondBusyByID = $state<Record<string, boolean>>({});
  let drawerStateFilter = $state<"all" | "waiting" | "working" | "idle">("all");
  let drawerQuery = $state("");
  let drawerShowClosed = $state(false);
  let pageListEl = $state<HTMLDivElement | null>(null);
  let drawerListEl = $state<HTMLDivElement | null>(null);

  function omitRecordKey(record: Record<string, boolean>, key: string) {
    const next = { ...record };
    delete next[key];

    return next;
  }

  function toggleAttach(sid: string) {
    activeAttachID = activeAttachID === sid ? "" : sid;
  }

  async function handleRespond(ag: AgentSession, payload: Omit<RespondPayload, "action_id">) {
    const sid = ag.session_id;
    respondBusyByID = { ...respondBusyByID, [sid]: true };

    try {
      await respondToPendingSession(
        sid,
        { action_id: ag.pending_action?.action_id || "", ...payload },
        () => onRefresh()
      );
    } finally {
      respondBusyByID = omitRecordKey(respondBusyByID, sid);
    }
  }

  function jumpToSessionCard(container: HTMLElement | null, id: string) {
    if (!container) {
      return;
    }

    const card = Array.from(container.querySelectorAll<HTMLElement>("[data-session-id]")).find(
      (el) => el.dataset.sessionId === id
    );

    card?.scrollIntoView({ block: "start" });
    card?.focus({ preventScroll: true });
  }

  const harnesses = $derived(
    [...new Set(sessions.map((s) => s.harness).filter((h): h is string => Boolean(h)))].sort()
  );

  const repos = $derived(
    [
      ...new Set(
        [...sessions.map((s) => s.repo), ...pathsCatalog.repos].filter((r): r is string =>
          Boolean(r)
        )
      ),
    ].sort()
  );

  const facetMatched = $derived(
    filterSessionsByFacets(sessions, {
      device: deviceFilter,
      harness: harnessFilter,
      repo: repoFilter,
      query: queryFilter,
    })
  );

  const buckets = $derived(bucketAgentSessions(facetMatched));
  const listFiltered = $derived(filterSessionsByStateChip(facetMatched, stateChip));

  const pageLiveFiltered = $derived(
    viewMode === "board"
      ? [...buckets.waiting, ...buckets.working, ...buckets.waitingProcess, ...buckets.idle]
      : listFiltered.filter((s) => s.live && s.state !== "closed" && s.state !== "exited")
  );

  const scopeStats = $derived(
    computeScopeLiveStats(sessions, appStore.isAdmin, deviceFilter, appStore.caller?.name)
  );

  const stateChipItems = [
    { id: "live", label: "Live" },
    { id: "waiting", label: "Waiting" },
    { id: "working", label: "Working" },
    { id: "waiting_process", label: "Waiting on Process" },
    { id: "idle", label: "Idle" },
    { id: "all", label: "All (incl. closed)" },
  ] as const;

  const boardColumns = $derived.by(() => {
    const cols: KanbanColumn<AgentSession>[] = [
      {
        id: "waiting",
        title: "Needs Attention",
        variant: "warn",
        items: buckets.waiting,
        emptyText: "No sessions waiting",
        highlight: highlightWaiting,
      },
      {
        id: "working",
        title: "Working",
        variant: "info",
        items: buckets.working,
        emptyText: "No sessions working",
      },
      {
        id: "waiting_process",
        title: "Waiting on Process",
        variant: "info",
        items: buckets.waitingProcess,
        emptyText: "No sessions waiting on processes",
      },
      {
        id: "idle",
        title: "Idle",
        variant: "ok",
        items: buckets.idle,
        emptyText: "No idle sessions",
      },
    ];

    if (showStale) {
      cols.push({
        id: "stale",
        title: "Closed",
        variant: "neutral",
        items: buckets.stale,
        emptyText: "No closed sessions",
      });
    }

    return cols;
  });

  const drawerAllBuckets = $derived(bucketAgentSessions(sessions));

  const drawerLiveAll = $derived([
    ...drawerAllBuckets.waiting,
    ...drawerAllBuckets.working,
    ...drawerAllBuckets.waitingProcess,
    ...drawerAllBuckets.idle,
  ]);

  const drawerFilterCounts = $derived({
    all: drawerLiveAll.length,
    waiting: drawerAllBuckets.waiting.length,
    working: drawerAllBuckets.working.length + drawerAllBuckets.waitingProcess.length,
    idle: drawerAllBuckets.idle.length,
  });

  const drawerFilteredLive = $derived(
    filterDrawerSessions(drawerLiveAll, {
      stateFilter: drawerStateFilter,
      query: drawerQuery,
    })
  );

  const drawerFilteredBuckets = $derived(bucketAgentSessions(drawerFilteredLive));

  const drawerSections = $derived(
    [
      { heading: "NEEDS ATTENTION", items: drawerFilteredBuckets.waiting },
      {
        heading: "WORKING",
        items: [...drawerFilteredBuckets.working, ...drawerFilteredBuckets.waitingProcess],
      },
      { heading: "IDLE", items: drawerFilteredBuckets.idle },
    ].filter((sec) => sec.items.length > 0)
  );

  const drawerClosedFiltered = $derived(
    drawerShowClosed
      ? filterDrawerSessions(drawerAllBuckets.stale, {
          stateFilter: "all",
          query: drawerQuery,
        }).slice(0, 20)
      : []
  );

  const toolbarSelectCls = "max-md:flex-[1_1_calc(50%-4px)] max-md:min-w-0";
</script>

{#snippet renderCard(ag: AgentSession, cardLayout: "board" | "drawer")}
  {@const sid = ag.session_id}
  <AgentSessionCard
    {ag}
    owner={sessionOwners[sid]}
    {deviceIPMap}
    layout={cardLayout}
    attachOpen={activeAttachID === sid}
    respondBusy={Boolean(respondBusyByID[sid])}
    onToggleAttach={() => toggleAttach(sid)}
    onRespond={(payload) => void handleRespond(ag, payload)}
    {onRefresh}
    {onAskInChat}
  />
{/snippet}

{#if layout === "drawer"}
  <div class="px-3 py-2 border-b border-border flex flex-col gap-[6px]">
    <div class="flex flex-wrap items-center gap-1">
      {#each [
        ["all", `All (${drawerFilterCounts.all})`],
        ["waiting", `Waiting (${drawerFilterCounts.waiting})`],
        ["working", `Working (${drawerFilterCounts.working})`],
        ["idle", `Idle (${drawerFilterCounts.idle})`],
      ] as const as [id, label] (id)}
        <button
          type="button"
          class={chipCls(drawerStateFilter === id)}
          onclick={() => {
            drawerStateFilter = id;
          }}
        >
          {label}
        </button>
      {/each}
    </div>
    <div class="flex items-center gap-1.5">
      <input
        type="search"
        class="flex-1 min-w-0 px-2.5 py-1.5 rounded-md border border-border-strong bg-bg text-text text-[13px] max-md:text-base max-md:min-h-[42px]"
        bind:value={drawerQuery}
        placeholder="Filter sessions…"
        aria-label="Filter sessions"
      />
      {#if onSpawn}
        <button
          type="button"
          class="btn btn-sm max-md:min-h-10"
          title="Spawn a Fleet agent session"
          onclick={onSpawn}
        >
          + Spawn
        </button>
      {/if}
      <button
        type="button"
        class="grid place-items-center size-8 shrink-0 rounded-lg text-text-muted hover:bg-surface-alt cursor-pointer max-md:size-10"
        title="Refresh agent sessions"
        aria-label="Refresh agent sessions"
        onclick={() => void onRefresh()}
      >↻</button>
      {#if onOpenFleet}
        <button
          type="button"
          class="grid place-items-center size-8 shrink-0 rounded-lg text-text-muted hover:bg-surface-alt cursor-pointer max-md:size-10"
          title="Open Fleet Sessions"
          aria-label="Open Fleet Sessions"
          onclick={onOpenFleet}
        >↗</button>
      {/if}
    </div>
  </div>

  <div
    bind:this={drawerListEl}
    class="flex-1 basis-0 min-h-0 min-w-0 overflow-y-auto overflow-x-hidden [overflow-anchor:none] px-3 pt-[10px] pb-[18px] flex flex-col gap-2"
  >
    {#if loading && !loadedOnce}
      <div class="text-xs text-text-soft">Loading sessions…</div>
    {:else}
      {#if loadError}
        <div class={ALERT_DANGER_CLS}>{loadError}</div>
      {/if}

      {#if appStore.isAdmin && drawerSections.length > 0}
        {#key JSON.stringify([drawerStateFilter, drawerQuery])}
          <SessionActivitySummary
            sessions={drawerSections.flatMap((section) => section.items)}
            onJump={(id) => jumpToSessionCard(drawerListEl, id)}
          />
        {/key}
      {/if}

      {#each drawerSections as sec (sec.heading)}
        <div class="text-[11px] font-semibold tracking-[0.04em] mt-1 text-text-soft">
          {sec.heading} ({sec.items.length})
        </div>
        {#each sec.items as ag (ag.session_id)}
          {@render renderCard(ag, "drawer")}
        {/each}
      {/each}

      {#if drawerSections.length === 0 && loadedOnce}
        <div class="text-xs text-text-soft">
          {drawerQuery || drawerStateFilter !== "all"
            ? "No matching live sessions."
            : "No live agent sessions. Click + Spawn to launch one."}
        </div>
      {/if}

      <button
        type="button"
        class="border-0 bg-transparent text-left px-0.5 py-[6px] cursor-pointer [font:inherit] text-xs text-text-soft"
        onclick={() => {
          drawerShowClosed = !drawerShowClosed;
        }}
      >
        {drawerShowClosed ? "▾" : "▸"} Closed{loadedOnce ? ` (${drawerAllBuckets.stale.length})` : ""}
      </button>

      {#if drawerShowClosed}
        {#each drawerClosedFiltered as ag (ag.session_id)}
          {@render renderCard(ag, "drawer")}
        {/each}
      {/if}
    {/if}
  </div>
{:else}
  <div bind:this={pageListEl}>
    <Section title="Agent Sessions">
      <div class="flex flex-wrap items-center gap-2 mb-3">
        <div>
          <ViewToggle mode={viewMode} onChange={onViewModeChange} />
        </div>

        {#if devices.length > 1 || deviceFilter}
          <select
            class={toolbarSelectCls}
            aria-label="Filter by device"
            bind:value={deviceFilter}
            onchange={onPersistedChange}
          >
            <option value="">All devices</option>
            {#each devices as d (d)}
              <option value={d}>{d}</option>
            {/each}
          </select>
        {/if}

        {#if harnesses.length > 1 || harnessFilter}
          <select
            class={toolbarSelectCls}
            aria-label="Filter by harness"
            bind:value={harnessFilter}
            onchange={onPersistedChange}
          >
            <option value="">All harnesses</option>
            {#each harnesses as h (h)}
              <option value={h}>{h}</option>
            {/each}
          </select>
        {/if}

        {#if repos.length > 1 || repoFilter}
          <select
            class={toolbarSelectCls}
            aria-label="Filter by repo"
            bind:value={repoFilter}
            onchange={onPersistedChange}
          >
            <option value="">All repos</option>
            {#each repos as r (r)}
              <option value={r}>{r}</option>
            {/each}
          </select>
        {/if}

        <input
          type="search"
          class="flex-[1_1_200px] min-w-0 max-md:flex-[1_1_100%]"
          aria-label="Search sessions"
          placeholder="Search name, title, repo, session…"
          bind:value={queryFilter}
          oninput={onPersistedChange}
        />

        <div class="flex flex-wrap gap-1.5 items-center">
          {#if viewMode === "board"}
            <button
              type="button"
              class={chipCls(showStale)}
              onclick={() => {
                showStale = !showStale;
                onPersistedChange();
              }}
            >
              {`Show closed (${buckets.stale.length})`}
            </button>
          {:else}
            <FilterChips
              items={stateChipItems}
              active={stateChip}
              ariaLabel="Filter sessions by state"
              onSelect={(val) => {
                stateChip = val;
                onPersistedChange();
              }}
            />
          {/if}
        </div>
      </div>

      {#if appStore.isAdmin && pageLiveFiltered.length > 0}
        <div class="mb-3">
          {#key JSON.stringify([deviceFilter, harnessFilter, repoFilter, queryFilter, stateChip, viewMode])}
            <SessionActivitySummary
              sessions={pageLiveFiltered}
              onJump={(id) => jumpToSessionCard(pageListEl, id)}
            />
          {/key}
        </div>
      {/if}

      {#if loading && sessions.length === 0}
        <div class={EMPTY_BOX_CLS}>Loading sessions…</div>
      {:else if viewMode === "board"}
        <KanbanBoard columns={boardColumns} getItemKey={(ag) => ag.session_id}>
          {#snippet card(ag)}
            {@render renderCard(ag, "board")}
          {/snippet}
        </KanbanBoard>
      {:else if listFiltered.length === 0}
        <div class={EMPTY_BOX_CLS}>No agent sessions match the current filters.</div>
      {:else}
        <AgentSessionsTable
          sessions={listFiltered}
          {deviceIPMap}
          {respondBusyByID}
          onRespond={(ag, payload) => void handleRespond(ag, payload)}
          {onRefresh}
        />
      {/if}
    </Section>

    <Section ariaLabel="Bulk session controls">
      <details class="border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 m-0">
        <summary class="cursor-pointer font-semibold text-[13px] text-text">
          {scopeStats.scopeDevice
            ? `Bulk Session Controls (${scopeStats.scopeDevice})`
            : "Bulk Session Controls (all devices)"}
        </summary>
        <div class="flex flex-wrap items-center gap-1.5 mt-2">
          {#each [
            ["claude", "Claude"],
            ["codex", "Codex"],
            ["antigravity", "Antigravity"],
          ] as const as [h, label] (h)}
            {@const cnt = scopeStats.liveByHarness[h]}
            <button
              type="button"
              class="btn btn-sm"
              onclick={() =>
                void closeAllAgents(h, `${label} Sessions`, scopeStats.scopeDevice, cnt, onRefresh)}
            >
              {cnt > 0 ? `Close ${label} (${cnt})` : `Close ${label}`}
            </button>
          {/each}
          <button
            type="button"
            class="btn btn-sm btn-danger"
            onclick={() =>
              void closeAllAgents(
                "all",
                "All Sessions",
                scopeStats.scopeDevice,
                scopeStats.totalLiveForScope,
                onRefresh
              )}
          >
            {scopeStats.totalLiveForScope > 0
              ? `Close All (${scopeStats.totalLiveForScope})`
              : "Close All"}
          </button>
        </div>
      </details>
    </Section>
  </div>
{/if}
