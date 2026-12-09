<script module lang="ts">
  import type { AgentStateChip } from "../lib/agents";

  export type AgentsTab = "sessions" | "nodes" | "paths" | "routing";

  interface PersistedAgentsFilter {
    tab: AgentsTab;
    viewMode: "board" | "list";
    showStale: boolean;
    stateChip: AgentStateChip;
    device: string;
    harness: string;
    repo: string;
    query: string;
  }

  const savedView =
    typeof localStorage !== "undefined" && localStorage.getItem("fleet_agents_view") === "list" ? "list" : "board";

  const persistedFilter: PersistedAgentsFilter = {
    tab: "sessions",
    viewMode: savedView,
    showStale: false,
    stateChip: "live",
    device: "",
    harness: "",
    repo: "",
    query: "",
  };
</script>

<script lang="ts">
  import { untrack } from "svelte";
  import { openFollowUpModal } from "../components/agents/AgentFollowUpModal.svelte";
  import { openAgentInspectModal } from "../components/agents/AgentInspectModal.svelte";
  import { openSpawnSessionModal } from "../components/agents/AgentSpawnModal.svelte";
  import Badge from "../components/Badge.svelte";
  import Field from "../components/Field.svelte";
  import KanbanBoard, { type KanbanColumn } from "../components/KanbanBoard.svelte";
  import Section from "../components/Section.svelte";
  import TrackedPathsBox from "../components/TrackedPathsBox.svelte";
  import ViewToggle from "../components/ViewToggle.svelte";
  import {
    agentStateVariant,
    bucketAgentSessions,
    canControlSession,
    closeAllAgents,
    closeSession,
    computeScopeLiveStats,
    filterSessionsByFacets,
    filterSessionsByStateChip,
    formatLiveProgressSummary,
    formatRepoLabel,
    isNodeOnline,
    isUnsafeObjectKey,
    providerRuleBadge,
    sessionCaps,
  } from "../lib/agents";
  import { api, fetchPathsCatalog, formatDuration, relTime } from "../lib/api";
  import { isJsonArray, isString } from "../lib/decode";
  import { appStore } from "../lib/stores/app.svelte";
  import type {
    AgentRoutingConfig,
    AgentSession,
    DeviceRecord,
    NavContext,
    PathsCatalog,
    ProviderNode,
    ProviderProfile,
  } from "../lib/types";

  interface Props {
    subRoute?: string;
    ctx?: NavContext;
  }

  let { subRoute = "", ctx }: Props = $props();

  let tab = $state<AgentsTab>(persistedFilter.tab);
  let viewMode = $state<"board" | "list">(persistedFilter.viewMode);
  let showStale = $state(persistedFilter.showStale);
  let stateChip = $state<AgentStateChip>(persistedFilter.stateChip);
  let deviceFilter = $state(persistedFilter.device);
  let harnessFilter = $state(persistedFilter.harness);
  let repoFilter = $state(persistedFilter.repo);
  let queryFilter = $state(persistedFilter.query);

  let sessions = $state<AgentSession[]>([]);
  let pathsCatalog = $state<PathsCatalog>({ paths: [], repos: [], workspaces: {} });
  let loading = $state(true);
  let loadError = $state("");

  let providersLoading = $state(false);
  let providersError = $state("");
  let providerNodes = $state<ProviderNode[]>([]);
  let providerProfiles = $state<ProviderProfile[]>([]);

  interface RoutingRowState {
    name: string;
    inDefault: boolean;
    workspaceDir: string;
  }

  let routingLoading = $state(false);
  let routingError = $state("");
  let routingRows = $state<RoutingRowState[]>([]);
  let routingNodes = $state<ProviderNode[]>([]);
  let defaultStrategy = $state("least_agents");
  let defaultPolicy = $state("auto");
  let savingRouting = $state(false);

  const effectiveSubRoute = $derived(subRoute || appStore.subRoute || "");
  const highlightWaiting = $derived(effectiveSubRoute === "waiting");

  function syncPersisted() {
    persistedFilter.tab = tab;
    persistedFilter.viewMode = viewMode;
    persistedFilter.showStale = showStale;
    persistedFilter.stateChip = stateChip;
    persistedFilter.device = deviceFilter;
    persistedFilter.harness = harnessFilter;
    persistedFilter.repo = repoFilter;
    persistedFilter.query = queryFilter;
  }

  function navigateTo(hash: string) {
    if (ctx) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  async function loadSessionsAndPaths(signal?: AbortSignal) {
    loading = sessions.length === 0;
    loadError = "";

    try {
      const [res, cat] = await Promise.all([
        api<{ sessions?: AgentSession[] }>("GET", "/v1/sessions?include_closed=true", undefined, { signal }),
        fetchPathsCatalog("", { signal }),
      ]);

      if (signal?.aborted) {
        return;
      }

      sessions = res.sessions || [];
      pathsCatalog = cat;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted) {
        return;
      }

      loadError = err instanceof Error ? err.message : "Failed to load sessions";
    } finally {
      if (!signal?.aborted) {
        loading = false;
      }
    }
  }

  async function loadProviders(signal?: AbortSignal) {
    providersLoading = true;
    providersError = "";

    try {
      const provRes = await api<{ nodes?: ProviderNode[]; profiles?: ProviderProfile[] }>(
        "GET",
        "/v1/providers",
        undefined,
        { signal },
      );

      if (signal?.aborted) {
        return;
      }

      providerNodes = provRes.nodes || [];
      providerProfiles = provRes.profiles || [];
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted) {
        return;
      }

      providersError = err instanceof Error ? err.message : "Failed to load providers";
    } finally {
      if (!signal?.aborted) {
        providersLoading = false;
      }
    }
  }

  function buildRoutingRowsFromResponse(
    cfg: AgentRoutingConfig,
    devicesList: DeviceRecord[],
  ) {
    const knownDevices = devicesList.flatMap((d) =>
      !d.revoked_at && d.kind !== "mobile" ? [d.name] : [],
    );

    const deviceCfg = cfg.devices || {};
    const defaultDevices = Array.isArray(cfg.default_devices) ? cfg.default_devices : [];

    const allDevs = Array.from(
      new Set([...knownDevices, ...Object.keys(deviceCfg), ...defaultDevices]),
    ).sort();

    return allDevs.map((name) => ({
      name,
      inDefault: defaultDevices.includes(name),
      workspaceDir: deviceCfg[name]?.workspace_dir || "",
    }));
  }

  function applyRoutingResponse(
    provRes: { config?: AgentRoutingConfig; nodes?: ProviderNode[] },
    devicesRes: { devices?: DeviceRecord[] },
  ) {
    const cfg = provRes.config || {};
    routingNodes = provRes.nodes || [];
    routingRows = buildRoutingRowsFromResponse(cfg, devicesRes.devices || []);
    defaultStrategy = cfg.default_strategy || "least_agents";
    defaultPolicy = cfg.default_policy || "auto";
  }

  async function loadRouting(signal?: AbortSignal) {
    if (!appStore.isAdmin) {
      return;
    }

    routingLoading = true;
    routingError = "";

    try {
      const [provRes, devicesRes] = await Promise.all([
        api<{ config?: AgentRoutingConfig; nodes?: ProviderNode[] }>("GET", "/v1/providers", undefined, { signal }),
        api<{ devices?: DeviceRecord[] }>("GET", "/v1/devices", undefined, { signal }),
      ]);

      if (signal?.aborted) {
        return;
      }

      applyRoutingResponse(provRes, devicesRes);
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted) {
        return;
      }

      routingError = err instanceof Error ? err.message : "Failed to load routing configuration";
    } finally {
      if (!signal?.aborted) {
        routingLoading = false;
      }
    }
  }

  async function refreshAll() {
    const signal = ctx?.signal ?? appStore.currentSignal;
    await loadSessionsAndPaths(signal);

    if (tab === "nodes") {
      await loadProviders(signal);
    } else if (tab === "routing") {
      await loadRouting(signal);
    }
  }

  let lastSessionEpoch = -1;

  $effect(() => {
    const sr = effectiveSubRoute;
    const _epoch = appStore.routeEpoch;
    const isAdmin = appStore.isAdmin;

    if (sr === "waiting") {
      tab = "sessions";
      stateChip = "waiting";
    } else if (sr === "nodes" || sr === "providers") {
      tab = "nodes";
    } else if (sr === "paths" || sr === "usage") {
      tab = "paths";
    } else if (sr === "routing") {
      tab = isAdmin ? "routing" : "sessions";
    } else if (sr === "sessions") {
      tab = "sessions";
    }

    untrack(syncPersisted);
  });

  $effect(() => {
    const activeTab = tab;
    const epoch = appStore.routeEpoch;
    const ac = new AbortController();
    const activeSignal = ctx?.signal ?? ac.signal;

    if (lastSessionEpoch !== epoch) {
      lastSessionEpoch = epoch;
      void loadSessionsAndPaths(activeSignal);
    }

    if (activeTab === "nodes") {
      void loadProviders(activeSignal);
    } else if (activeTab === "routing") {
      void loadRouting(activeSignal);
    }

    return () => {
      ac.abort();
    };
  });

  $effect(() => {
    if (typeof window === "undefined") {
      return;
    }

    let sseTimer: ReturnType<typeof setTimeout> | null = null;
    let reloadSeq = 0;
    let needReload = false;

    const applySessionProgressUpdate = (updated: AgentSession | undefined) => {
      if (!updated?.session_id) {
        return false;
      }

      const idx = sessions.findIndex((s) => s.session_id === updated.session_id);

      if (idx < 0) {
        return false;
      }

      const copy = sessions.slice();
      copy[idx] = { ...copy[idx], ...updated };
      sessions = copy;

      return true;
    };

    const refreshSessionsAndDraw = async () => {
      if (!needReload) {
        return;
      }

      needReload = false;
      const seq = ++reloadSeq;

      try {
        const res = await api<{ sessions?: AgentSession[] }>("GET", "/v1/sessions?include_closed=true");

        if (seq !== reloadSeq) {
          return;
        }

        sessions = res.sessions || [];
      } catch {
        return;
      }
    };

    const onSSE = (ev: Event) => {
      if (!(ev instanceof CustomEvent)) {
        return;
      }

      // WARNING: fleet-sse dispatches CustomEvent with { type, payload } detail from appStore.dispatchSSE.
      const customEv = ev as CustomEvent<{ type?: string; payload?: { data?: AgentSession } }>;
      const t = customEv.detail?.type || "";

      if (t !== "session_progress" && t !== "attention_updated") {
        return;
      }

      if (tab !== "sessions" || appStore.modalOpen || appStore.editing) {
        return;
      }

      if (t !== "session_progress" || !applySessionProgressUpdate(customEv.detail?.payload?.data)) {
        needReload = true;
      }

      if (sseTimer) {
        clearTimeout(sseTimer);
      }

      sseTimer = setTimeout(() => {
        sseTimer = null;
        void refreshSessionsAndDraw();
      }, 350);
    };

    window.addEventListener("fleet-sse", onSSE);

    return () => {
      window.removeEventListener("fleet-sse", onSSE);

      if (sseTimer) {
        clearTimeout(sseTimer);
        sseTimer = null;
      }
    };
  });

  const liveCount = $derived(sessions.filter((s) => s.live).length);

  const waitCount = $derived(
    sessions.filter((s) => s.live && (s.state === "waiting_permission" || s.state === "waiting_question")).length,
  );

  const devices = $derived([...new Set(sessions.map((s) => s.device).filter((d): d is string => Boolean(d)))].sort());
  const harnesses = $derived([...new Set(sessions.map((s) => s.harness).filter((h): h is string => Boolean(h)))].sort());

  const repos = $derived(
    [...new Set([...sessions.map((s) => s.repo), ...(pathsCatalog.repos || [])].filter((r): r is string => Boolean(r)))].sort(),
  );

  const facetMatched = $derived(
    filterSessionsByFacets(sessions, {
      device: deviceFilter,
      harness: harnessFilter,
      repo: repoFilter,
      query: queryFilter,
    }),
  );

  const buckets = $derived(bucketAgentSessions(facetMatched));
  const listFiltered = $derived(filterSessionsByStateChip(facetMatched, stateChip));
  const scopeStats = $derived(computeScopeLiveStats(sessions, appStore.isAdmin, deviceFilter, appStore.caller?.name));
  const defaultPoolCount = $derived(routingRows.filter((r) => r.inDefault).length);

  function workspaceSuggestionsForDevice(device: string) {
    const rawList = pathsCatalog?.workspaces[device];

    if (!isJsonArray(rawList)) {
      return [] satisfies string[];
    }

    return rawList.filter((item): item is string => isString(item));
  }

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

  function switchTab(nextTab: AgentsTab, hash: string) {
    tab = nextTab;
    syncPersisted();
    navigateTo(hash);
  }

  function handleViewModeChange(next: "board" | "list") {
    viewMode = next;
    syncPersisted();

    if (typeof localStorage !== "undefined") {
      localStorage.setItem("fleet_agents_view", next);
    }
  }

  async function saveRoutingConfig(ev: SubmitEvent) {
    ev.preventDefault();
    savingRouting = true;

    try {
      const devicesPayload: Record<string, { workspace_dir: string }> = Object.create(null);
      const defaultList: string[] = [];

      for (const row of routingRows) {
        if (isUnsafeObjectKey(row.name)) {
          continue;
        }

        const ws = row.workspaceDir.trim();

        if (ws) {
          devicesPayload[row.name] = { workspace_dir: ws };
        }

        if (row.inDefault) {
          defaultList.push(row.name);
        }
      }

      await api("POST", "/v1/agents/config", {
        devices: devicesPayload,
        default_devices: defaultList,
        default_strategy: defaultStrategy,
        default_policy: defaultPolicy,
      });
      appStore.toast("Saved machine workspaces & defaults", "ok");
      await refreshAll();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to save routing configuration", "error");
    } finally {
      savingRouting = false;
    }
  }
</script>

{#if loadError && sessions.length === 0}
  <div class="alert-banner alert-danger">{loadError}</div>
{:else}
  <header class="page-header">
    <div>
      <h1 class="page-title">AI Agents</h1>
      <p class="page-subtitle">{`${liveCount} live · ${waitCount} waiting · ${sessions.length} retained`}</p>
    </div>
    <div class="actions-row">
      {#if appStore.isAdmin}
        <button
          type="button"
          class="btn btn-primary"
          onclick={() => void openSpawnSessionModal(() => void refreshAll())}
        >
          + Spawn Session
        </button>
      {/if}
    </div>
  </header>

  <div class="sub-tabs" role="tablist" aria-label="Agent views">
    <button
      type="button"
      role="tab"
      aria-selected={tab === "sessions" ? "true" : "false"}
      class={`sub-tab${tab === "sessions" ? " active" : ""}`}
      onclick={() => switchTab("sessions", "#agents")}
    >
      {`Sessions (${liveCount})`}
    </button>
    <button
      type="button"
      role="tab"
      aria-selected={tab === "nodes" ? "true" : "false"}
      class={`sub-tab${tab === "nodes" ? " active" : ""}`}
      onclick={() => switchTab("nodes", "#agents/nodes")}
    >
      Nodes &amp; Providers
    </button>
    <button
      type="button"
      role="tab"
      aria-selected={tab === "paths" ? "true" : "false"}
      class={`sub-tab${tab === "paths" ? " active" : ""}`}
      onclick={() => switchTab("paths", "#agents/paths")}
    >
      Directories
    </button>
    {#if appStore.isAdmin}
      <button
        type="button"
        role="tab"
        aria-selected={tab === "routing" ? "true" : "false"}
        class={`sub-tab${tab === "routing" ? " active" : ""}`}
        onclick={() => switchTab("routing", "#agents/routing")}
      >
        Routing &amp; Workspaces
      </button>
    {/if}
  </div>

  {#if tab === "sessions"}
    <Section title="Agent Sessions" className="ui-section">
      <div class="toolbar">
        <div>
          <ViewToggle mode={viewMode} onChange={handleViewModeChange} />
        </div>

        {#if devices.length > 1 || deviceFilter}
          <select
            aria-label="Filter by device"
            bind:value={deviceFilter}
            onchange={syncPersisted}
          >
            <option value="">All devices</option>
            {#each devices as d (d)}
              <option value={d}>{d}</option>
            {/each}
          </select>
        {/if}

        {#if harnesses.length > 1 || harnessFilter}
          <select
            aria-label="Filter by harness"
            bind:value={harnessFilter}
            onchange={syncPersisted}
          >
            <option value="">All harnesses</option>
            {#each harnesses as h (h)}
              <option value={h}>{h}</option>
            {/each}
          </select>
        {/if}

        {#if repos.length > 1 || repoFilter}
          <select
            aria-label="Filter by repo"
            bind:value={repoFilter}
            onchange={syncPersisted}
          >
            <option value="">All repos</option>
            {#each repos as r (r)}
              <option value={r}>{r}</option>
            {/each}
          </select>
        {/if}

        <input
          type="search"
          class="grow"
          aria-label="Search sessions"
          placeholder="Search name, title, repo, session…"
          bind:value={queryFilter}
          oninput={syncPersisted}
        />

        <div class="chips-row">
          {#if viewMode === "board"}
            <button
              type="button"
              class={`chip${showStale ? " active" : ""}`}
              onclick={() => {
                showStale = !showStale;
                syncPersisted();
              }}
            >
              {`Show closed (${buckets.stale.length})`}
            </button>
          {:else}
            {#each [
              ["live", "Live"],
              ["waiting", "Waiting"],
              ["working", "Working"],
              ["waiting_process", "Waiting on Process"],
              ["idle", "Idle"],
              ["all", "All (incl. closed)"],
            ] as const as [val, label]}
              <button
                type="button"
                data-state={val}
                class={`chip${stateChip === val ? " active" : ""}`}
                onclick={() => {
                  stateChip = val;
                  syncPersisted();
                }}
              >
                {label}
              </button>
            {/each}
          {/if}
        </div>
      </div>

      {#if loading && sessions.length === 0}
        <div class="loading-box">Loading sessions…</div>
      {:else if viewMode === "board"}
        <KanbanBoard columns={boardColumns}>
          {#snippet card(ag)}
            {@const pending = ag.pending_action || {}}
            {@const pendingText = [pending.tool, pending.detail].filter(Boolean).join(": ")}
            {@const repoLabel = formatRepoLabel(ag)}
            {@const waitStr = ag.waiting_seconds != null ? formatDuration(ag.waiting_seconds) : ""}
            {@const isWaiting = Boolean(ag.live && (ag.state === "waiting_permission" || ag.state === "waiting_question"))}
            {@const caps = sessionCaps(ag)}
            {@const idleFU = caps.follow_up_idle}
            {@const lpText = formatLiveProgressSummary(ag.live_progress)}
            {@const summaryText = lpText || ag.title || ag.summary}
            {@const showCallout = Boolean(isWaiting || (ag.live && ag.state === "waiting_process") || pendingText)}
            <article class="kanban-card">
              <button
                type="button"
                class="w-full text-left flex flex-col gap-1.5 border-0 bg-transparent p-0 cursor-pointer"
                onclick={() => void openAgentInspectModal(ag.session_id, refreshAll)}
              >
                <div class="kanban-card-head">
                  <strong class="kanban-card-title">{ag.name || ag.session_id}</strong>
                  <Badge text={`${ag.harness}:${ag.backend || "rex"}`} variant="neutral" />
                </div>
                <div class="kanban-card-meta mono">
                  <span>{ag.device || ""}</span>
                  {#if repoLabel}
                    <span>{`· ${repoLabel}`}</span>
                  {/if}
                </div>
                {#if summaryText}
                  <div class="kanban-card-summary">{summaryText}</div>
                {/if}
                {#if showCallout}
                  <div class="kanban-callout mono">
                    {[waitStr ? `${ag.state} (${waitStr})` : ag.state, pendingText].filter(Boolean).join(" — ")}
                  </div>
                {/if}
              </button>
              <div class="kanban-card-foot">
                <div class="actions-row">
                  <span class="small muted">{relTime(ag.updated_at)}</span>
                  {#if idleFU?.ok}
                    <Badge text={`idle:${idleFU.via || "ok"}`} variant="ok" />
                  {:else}
                    <Badge text="no idle FU" variant="neutral" />
                  {/if}
                </div>
                <div class="actions-row">
                  <button
                    type="button"
                    class="btn btn-sm"
                    onclick={(ev) => {
                      ev.stopPropagation();
                      openFollowUpModal(ag, () => void refreshAll());
                    }}
                  >
                    Follow-Up
                  </button>
                  {#if canControlSession(ag, appStore.isAdmin, appStore.caller?.name) && ag.state !== "closed" && ag.state !== "exited"}
                    <button
                      type="button"
                      class="btn btn-sm btn-danger"
                      onclick={(ev) => {
                        ev.stopPropagation();
                        void closeSession(ag, refreshAll);
                      }}
                    >
                      Close
                    </button>
                  {/if}
                </div>
              </div>
            </article>
          {/snippet}
        </KanbanBoard>
      {:else if listFiltered.length === 0}
        <div class="empty-state">No agent sessions match the current filters.</div>
      {:else}
        <div class="table-wrap">
          <table class="responsive-table">
            <thead>
              <tr>
                <th>Session</th>
                <th>State</th>
                <th>Follow-Up Idle</th>
                <th>Updated</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {#each listFiltered as ag (ag.session_id)}
                {@const repoLabel = formatRepoLabel(ag, "-")}
                {@const idleFU = sessionCaps(ag).follow_up_idle}
                <tr
                  class="row-clickable"
                  tabindex="0"
                  onclick={() => void openAgentInspectModal(ag.session_id, refreshAll)}
                  onkeydown={(ev) => {
                    if (ev.key === "Enter" || ev.key === " ") {
                      ev.preventDefault();
                      void openAgentInspectModal(ag.session_id, refreshAll);
                    }
                  }}
                >
                  <td data-label="Session" class="cell-primary">
                    <div class="strong">{ag.name || ag.session_id}</div>
                    <div class="small muted mono">
                      {`${ag.device || ""} · ${ag.harness || ""}:${ag.backend || "rex"} · ${repoLabel}`}
                    </div>
                  </td>
                  <td data-label="State">
                    <Badge text={ag.state} variant={agentStateVariant(ag.state, ag.live)} />
                  </td>
                  <td data-label="Follow-Up Idle">
                    {#if idleFU?.ok}
                      <Badge text={idleFU.via || "ok"} variant="ok" />
                    {:else}
                      <Badge text="no" variant="neutral" />
                    {/if}
                  </td>
                  <td data-label="Updated" class="small muted">{relTime(ag.updated_at)}</td>
                  <td data-label="Actions" class="cell-actions">
                    <div class="actions-row">
                      <button
                        type="button"
                        class="btn btn-sm"
                        onclick={(ev) => {
                          ev.stopPropagation();
                          openFollowUpModal(ag, () => void refreshAll());
                        }}
                      >
                        Follow-Up
                      </button>
                      {#if canControlSession(ag, appStore.isAdmin, appStore.caller?.name) && ag.state !== "closed" && ag.state !== "exited"}
                        <button
                          type="button"
                          class="btn btn-sm btn-danger"
                          onclick={(ev) => {
                            ev.stopPropagation();
                            void closeSession(ag, refreshAll);
                          }}
                        >
                          Close
                        </button>
                      {/if}
                    </div>
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
    </Section>

    <Section ariaLabel="Bulk session controls" className="ui-section">
      <details class="details-box m-0">
        <summary>
          {scopeStats.scopeDevice
            ? `Bulk Session Controls (${scopeStats.scopeDevice})`
            : "Bulk Session Controls (all devices)"}
        </summary>
        <div class="actions-row mt-2">
          {#each [
            ["claude", "Claude"],
            ["codex", "Codex"],
            ["antigravity", "Antigravity"],
          ] as const as [h, label]}
            {@const cnt = scopeStats.liveByHarness[h]}
            <button
              type="button"
              class="btn btn-sm"
              onclick={() =>
                void closeAllAgents(h, `${label} Sessions`, scopeStats.scopeDevice, cnt, refreshAll)}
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
                refreshAll,
              )}
          >
            {scopeStats.totalLiveForScope > 0
              ? `Close All (${scopeStats.totalLiveForScope})`
              : "Close All"}
          </button>
        </div>
      </details>
    </Section>
  {:else if tab === "nodes"}
    {#if providersLoading && providerNodes.length === 0 && providerProfiles.length === 0}
      <div class="loading-box">Loading nodes &amp; providers…</div>
    {:else if providersError}
      <div class="alert-banner alert-danger">{providersError}</div>
    {:else}
      <Section title="Connected Mac Nodes (`fleet node`)" className="ui-section">
        {#if providerNodes.length === 0}
          <div class="empty-state">No fleet node daemons registered yet.</div>
        {:else}
          <div class="table-wrap">
            <table class="responsive-table">
              <thead>
                <tr>
                  <th>Device</th>
                  <th>Status</th>
                  <th>Health</th>
                  <th>Backend</th>
                  <th>Sessions</th>
                  <th>Version</th>
                  <th>Providers</th>
                </tr>
              </thead>
              <tbody>
                {#each providerNodes as n (n.device)}
                  {@const issues = n.health_issues || []}
                  {@const detail = issues.map((it) => `${it.code}: ${it.summary}`).join("; ")}
                  <tr>
                    <td data-label="Device" class="cell-primary mono">{n.device}</td>
                    <td data-label="Status">
                      <Badge text={n.online ? "online" : "offline"} variant={n.online ? "ok" : "danger"} />
                    </td>
                    <td data-label="Health">
                      {#if n.health_status === "ok"}
                        <Badge text="ok" variant="ok" />
                      {:else if n.health_status === "degraded"}
                        <div class="stack-xs">
                          <Badge text={`degraded (${issues.length || 1})`} variant="warn" />
                          {#if detail}
                            <div class="small muted" title={detail}>{detail}</div>
                          {/if}
                        </div>
                      {:else}
                        <Badge text={n.health_status || "unknown"} variant="neutral" />
                      {/if}
                    </td>
                    <td data-label="Default Backend" class="mono small">{n.default_backend || "auto"}</td>
                    <td data-label="Live Sessions" class="mono small">{String(n.live_sessions || 0)}</td>
                    <td data-label="Version" class="mono small">{n.version || "-"}</td>
                    <td data-label="Available Providers">
                      <div class="actions-row">
                        {#each n.providers || [] as p (`${p.provider}:${p.backend}`)}
                          <Badge
                            text={`${p.provider}:${p.backend}${p.available ? "" : " (off)"}`}
                            variant={p.available ? "ok" : "neutral"}
                          />
                        {/each}
                      </div>
                    </td>
                  </tr>
                {/each}
              </tbody>
            </table>
          </div>
        {/if}
      </Section>

      <Section title="Provider Capability Matrix" className="ui-section">
        <div class="table-wrap">
          <table class="responsive-table">
            <thead>
              <tr>
                <th>Provider:Backend</th>
                <th>Idle Follow-Up</th>
                <th>Queue Busy</th>
                <th>Steer</th>
                <th>Ask</th>
                <th>Archive Sync</th>
              </tr>
            </thead>
            <tbody>
              {#each providerProfiles as p (`${p.provider}:${p.backend}`)}
                {@const bFollow = providerRuleBadge(p.follow_up_idle)}
                {@const bQueue = providerRuleBadge(p.queue_while_busy)}
                {@const bSteer = providerRuleBadge(p.steer_mid_turn)}
                {@const bAsk = providerRuleBadge(p.turn_reply_capture)}
                {@const bArch = providerRuleBadge(p.archive_reconcile)}
                <tr>
                  <td data-label="Provider / Backend" class="cell-primary mono">{`${p.provider}:${p.backend}`}</td>
                  <td data-label="Follow-Up Idle"><Badge text={bFollow.text} variant={bFollow.variant} /></td>
                  <td data-label="Queue Busy"><Badge text={bQueue.text} variant={bQueue.variant} /></td>
                  <td data-label="Steer"><Badge text={bSteer.text} variant={bSteer.variant} /></td>
                  <td data-label="Ask / Reply"><Badge text={bAsk.text} variant={bAsk.variant} /></td>
                  <td data-label="Archive Reconcile"><Badge text={bArch.text} variant={bArch.variant} /></td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      </Section>
    {/if}
  {:else if tab === "paths"}
    <div class="alert-banner alert-info mb-3">
      <span>Harness quotas and usage tiles are tracked on Overview.</span>
      <a href="#overview" class="btn btn-sm">View Quotas →</a>
    </div>
    <Section
      title="Known Directories & Repos"
      subtitle="Captured automatically from active sessions, spawns, and routing configs"
      className="ui-section"
    >
      <TrackedPathsBox
        catalog={pathsCatalog}
        open={true}
        {devices}
        useLabel="Spawn"
        onUse={appStore.isAdmin
          ? (p) =>
              void openSpawnSessionModal(() => void refreshAll(), {
                device: p.device,
                repo_path: p.subpath || p.tilde_path || p.path,
              })
          : undefined}
        onChanged={() => void refreshAll()}
      />
    </Section>
  {:else if tab === "routing"}
    {#if !appStore.isAdmin}
      <div class="empty-state">Admin privileges required to configure agent routing.</div>
    {:else if routingLoading && routingRows.length === 0}
      <div class="loading-box">Loading routing configuration…</div>
    {:else if routingError}
      <div class="alert-banner alert-danger">{routingError}</div>
    {:else}
      <Section
        title="Machine Workspaces & Default Pool"
        subtitle="Global spawn routing defaults shared by UI, CLI, MCP, Assistant, and Slacker"
        className="ui-section"
      >
        <form class="card form-grid" onsubmit={saveRoutingConfig}>
          <div class="card-header">
            <h3 class="card-title">Active Mac &amp; Desktop Pool</h3>
            <Badge text={`${defaultPoolCount} in default pool`} variant="info" />
          </div>

          {#if routingRows.length === 0}
            <div class="muted small">No active Mac/desktop devices registered yet.</div>
          {:else}
            <div class="table-wrap">
              <table class="responsive-table">
                <thead>
                  <tr>
                    <th>Default Pool / Machine</th>
                    <th>Node &amp; Load</th>
                    <th>Default Workspace Dir</th>
                  </tr>
                </thead>
                <tbody>
                  {#each routingRows as row (row.name)}
                    {@const online = isNodeOnline(routingNodes, row.name)}
                    {@const node = routingNodes.find((n) => n.device === row.name)}
                    {@const liveN = node ? node.live_sessions || 0 : 0}
                    {@const wsListId = `agent-ws-list-${row.name}`}
                    <tr>
                      <td data-label="Default Pool / Machine" class="cell-primary">
                        <label class="checkbox-row">
                          <input type="checkbox" bind:checked={row.inDefault} />
                          <span class="mono">{row.name}</span>
                        </label>
                      </td>
                      <td data-label="Node & Load">
                        <div class="actions-row">
                          <Badge text={online ? "node online" : "node offline"} variant={online ? "ok" : "neutral"} />
                          <Badge
                            text={`${liveN} session${liveN === 1 ? "" : "s"}`}
                            variant={liveN > 0 ? "info" : "neutral"}
                          />
                        </div>
                      </td>
                      <td data-label="Workspace Dir">
                        <input
                          type="text"
                          list={wsListId}
                          placeholder="~/workspace (required before repo spawns)"
                          bind:value={row.workspaceDir}
                        />
                        <datalist id={wsListId}>
                          {#each workspaceSuggestionsForDevice(row.name) as w (w)}
                            <option value={w}></option>
                          {/each}
                        </datalist>
                      </td>
                    </tr>
                  {/each}
                </tbody>
              </table>
            </div>
          {/if}

          <div class="form-row-2">
            <Field label="Default Routing Strategy">
              {#snippet children(controlId)}
                <select id={controlId} bind:value={defaultStrategy}>
                  <option value="least_agents">Least agents</option>
                  <option value="round_robin">Round-robin</option>
                </select>
              {/snippet}
            </Field>

            <Field label="Default Permission Policy">
              {#snippet children(controlId)}
                <select id={controlId} bind:value={defaultPolicy}>
                  <option value="auto">Auto (bypass for tmux, default otherwise)</option>
                  <option value="bypass">Bypass</option>
                  <option value="safe">Safe (manual / plan)</option>
                </select>
              {/snippet}
            </Field>
          </div>

          <div class="actions-row flex-end">
            <button type="submit" class="btn btn-primary" disabled={savingRouting}>
              Save Machines &amp; Defaults
            </button>
          </div>
        </form>
      </Section>
    {/if}
  {/if}
{/if}
