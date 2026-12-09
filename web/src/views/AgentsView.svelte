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

  const cls = {
    tableWrap:
      "w-full overflow-x-auto bg-surface border border-border-subtle rounded-[12px] shadow-card max-md:bg-transparent max-md:border-0 max-md:shadow-none max-md:overflow-x-visible",
    table: "w-full border-collapse text-left text-[13px] max-md:block max-md:w-full",
    thead: "max-md:hidden",
    tbody: "max-md:flex max-md:flex-col max-md:gap-2.5 max-md:w-full",
    tr: "max-md:block max-md:bg-surface max-md:border max-md:border-border max-md:rounded-[10px] max-md:px-3 max-md:py-2.5",
    trClickable:
      "max-md:block max-md:bg-surface max-md:border max-md:border-border max-md:rounded-[10px] max-md:px-3 max-md:py-2.5 cursor-pointer hover:[&_td]:bg-surface-alt",
    th: "px-3 py-2.5 border-b border-border-subtle align-top text-[11px] uppercase tracking-[0.04em] text-text-soft bg-surface-alt font-semibold whitespace-nowrap",
    td: "px-3 py-2.5 border-b border-border-subtle align-top max-md:flex max-md:items-start max-md:justify-between max-md:gap-2.5 max-md:px-0 max-md:py-1.5 max-md:border-b max-md:border-border max-md:last:border-b-0 max-md:last:pb-0.5 max-md:text-right max-md:text-[12.5px] max-md:break-words max-md:before:content-[attr(data-label)] max-md:before:text-[11px] max-md:before:font-semibold max-md:before:uppercase max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:text-left max-md:before:flex-none max-md:before:pt-0.5",
    tdPrimary:
      "px-3 py-2.5 border-b border-border-subtle align-top max-md:block max-md:text-left max-md:px-0 max-md:pt-0.5 max-md:pb-2 max-md:border-b max-md:border-border max-md:text-[12.5px] max-md:break-words max-md:before:hidden",
    tdActions:
      "px-3 py-2.5 border-b border-border-subtle align-top max-md:flex max-md:flex-col max-md:items-stretch max-md:gap-2.5 max-md:text-left max-md:px-0 max-md:pt-2 max-md:pb-0.5 max-md:border-b-0 max-md:text-[12.5px] max-md:before:content-[attr(data-label)] max-md:before:text-[11px] max-md:before:font-semibold max-md:before:uppercase max-md:before:tracking-[0.03em] max-md:before:text-text-soft max-md:before:text-left max-md:before:mb-0.5",
    chipActive:
      "px-3 py-[5px] rounded-full border text-xs font-medium cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-150 bg-accent border-accent text-accent-fg shadow-btn",
    chipInactive:
      "px-3 py-[5px] rounded-full border text-xs font-medium cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-150 border-border-subtle bg-surface text-text-muted hover:bg-surface-alt hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))] hover:text-text",
    subTabActive:
      "inline-flex items-center gap-1.5 px-3 py-1.5 rounded-[8px] border cursor-pointer font-[inherit] transition-colors duration-150 max-md:flex-none max-md:whitespace-nowrap bg-accent-soft text-accent-text border-accent/28 font-semibold",
    subTabInactive:
      "inline-flex items-center gap-1.5 px-3 py-1.5 rounded-[8px] border cursor-pointer font-[inherit] transition-colors duration-150 max-md:flex-none max-md:whitespace-nowrap border-transparent bg-transparent text-text-muted font-medium hover:bg-surface-alt hover:text-text",
    toolbarSelect: "max-md:flex-[1_1_calc(50%-4px)] max-md:min-w-0",
  };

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
  <div
    class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-current/24 text-[13px] bg-danger-bg text-danger-text"
  >
    {loadError}
  </div>
{:else}
  <header class="flex flex-wrap items-center justify-between gap-x-[14px] gap-y-[10px] mb-4 max-md:items-start">
    <div>
      <h1 class="m-0 text-[20px] font-bold tracking-[-0.02em]">AI Agents</h1>
      <p class="mt-0.5 mb-0 text-text-soft text-[13px]">{`${liveCount} live · ${waitCount} waiting · ${sessions.length} retained`}</p>
    </div>
    <div class="flex flex-wrap items-center gap-1.5 max-md:w-full max-md:[&>.btn]:flex-auto">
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

  <div
    class="flex flex-wrap gap-1.5 mb-4 border-b border-border-subtle pb-2 max-md:flex-nowrap max-md:overflow-x-auto max-md:gap-1 max-md:[scrollbar-width:none] max-md:[&::-webkit-scrollbar]:hidden"
    role="tablist"
    aria-label="Agent views"
  >
    <button
      type="button"
      role="tab"
      aria-selected={tab === "sessions" ? "true" : "false"}
      class={tab === "sessions" ? cls.subTabActive : cls.subTabInactive}
      onclick={() => switchTab("sessions", "#agents")}
    >
      {`Sessions (${liveCount})`}
    </button>
    <button
      type="button"
      role="tab"
      aria-selected={tab === "nodes" ? "true" : "false"}
      class={tab === "nodes" ? cls.subTabActive : cls.subTabInactive}
      onclick={() => switchTab("nodes", "#agents/nodes")}
    >
      Nodes &amp; Providers
    </button>
    <button
      type="button"
      role="tab"
      aria-selected={tab === "paths" ? "true" : "false"}
      class={tab === "paths" ? cls.subTabActive : cls.subTabInactive}
      onclick={() => switchTab("paths", "#agents/paths")}
    >
      Directories
    </button>
    {#if appStore.isAdmin}
      <button
        type="button"
        role="tab"
        aria-selected={tab === "routing" ? "true" : "false"}
        class={tab === "routing" ? cls.subTabActive : cls.subTabInactive}
        onclick={() => switchTab("routing", "#agents/routing")}
      >
        Routing &amp; Workspaces
      </button>
    {/if}
  </div>

  {#if tab === "sessions"}
    <Section title="Agent Sessions">
      <div class="flex flex-wrap items-center gap-2 mb-3">
        <div>
          <ViewToggle mode={viewMode} onChange={handleViewModeChange} />
        </div>

        {#if devices.length > 1 || deviceFilter}
          <select
            class={cls.toolbarSelect}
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
            class={cls.toolbarSelect}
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
            class={cls.toolbarSelect}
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
          class="flex-[1_1_200px] min-w-0 max-md:flex-[1_1_100%]"
          aria-label="Search sessions"
          placeholder="Search name, title, repo, session…"
          bind:value={queryFilter}
          oninput={syncPersisted}
        />

        <div class="flex flex-wrap gap-1.5 items-center">
          {#if viewMode === "board"}
            <button
              type="button"
              class={showStale ? cls.chipActive : cls.chipInactive}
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
                class={stateChip === val ? cls.chipActive : cls.chipInactive}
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
        <div
          class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]"
        >
          Loading sessions…
        </div>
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
            <article
              class="flex flex-col gap-1.5 px-3 py-[11px] rounded-[10px] border border-border-subtle bg-surface shadow-btn min-w-0 transition-[border-color,box-shadow,transform] duration-150 hover:border-border-strong"
            >
              <button
                type="button"
                class="w-full text-left flex flex-col gap-1.5 border-0 bg-transparent p-0 cursor-pointer"
                onclick={() => void openAgentInspectModal(ag.session_id, refreshAll)}
              >
                <div class="flex items-start justify-between gap-2 min-w-0">
                  <strong class="text-[13px] leading-[1.3] min-w-0 wrap-anywhere break-words">{ag.name || ag.session_id}</strong>
                  <Badge text={`${ag.harness}:${ag.backend || "rex"}`} variant="neutral" />
                </div>
                <div class="flex flex-wrap gap-1 text-[11.5px] text-text-soft wrap-anywhere break-words font-mono">
                  <span>{ag.device || ""}</span>
                  {#if repoLabel}
                    <span>{`· ${repoLabel}`}</span>
                  {/if}
                </div>
                {#if summaryText}
                  <div class="text-xs text-text-muted line-clamp-2 wrap-anywhere">{summaryText}</div>
                {/if}
                {#if showCallout}
                  <div class="px-2 py-[5px] rounded-[6px] bg-warn-bg text-warn-text text-[11.5px] leading-[1.35] wrap-anywhere break-words font-mono">
                    {[waitStr ? `${ag.state} (${waitStr})` : ag.state, pendingText].filter(Boolean).join(" — ")}
                  </div>
                {/if}
              </button>
              <div class="flex flex-wrap items-center justify-between gap-1.5 pt-1 border-t border-border mt-0.5">
                <div class="flex flex-wrap items-center gap-1.5">
                  <span class="text-xs text-text-soft">{relTime(ag.updated_at)}</span>
                  {#if idleFU?.ok}
                    <Badge text={`idle:${idleFU.via || "ok"}`} variant="ok" />
                  {:else}
                    <Badge text="no idle FU" variant="neutral" />
                  {/if}
                </div>
                <div class="flex flex-wrap items-center gap-1.5">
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
        <div
          class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]"
        >
          No agent sessions match the current filters.
        </div>
      {:else}
        <div class={cls.tableWrap}>
          <table class={cls.table}>
            <thead class={cls.thead}>
              <tr>
                <th class={cls.th}>Session</th>
                <th class={cls.th}>State</th>
                <th class={cls.th}>Follow-Up Idle</th>
                <th class={cls.th}>Updated</th>
                <th class={cls.th}>Actions</th>
              </tr>
            </thead>
            <tbody class={cls.tbody}>
              {#each listFiltered as ag (ag.session_id)}
                {@const repoLabel = formatRepoLabel(ag, "-")}
                {@const idleFU = sessionCaps(ag).follow_up_idle}
                <tr
                  class={cls.trClickable}
                  tabindex="0"
                  onclick={() => void openAgentInspectModal(ag.session_id, refreshAll)}
                  onkeydown={(ev) => {
                    if (ev.key === "Enter" || ev.key === " ") {
                      ev.preventDefault();
                      void openAgentInspectModal(ag.session_id, refreshAll);
                    }
                  }}
                >
                  <td data-label="Session" class={cls.tdPrimary}>
                    <div class="font-semibold">{ag.name || ag.session_id}</div>
                    <div class="text-xs text-text-soft font-mono">
                      {`${ag.device || ""} · ${ag.harness || ""}:${ag.backend || "rex"} · ${repoLabel}`}
                    </div>
                  </td>
                  <td data-label="State" class={cls.td}>
                    <Badge text={ag.state} variant={agentStateVariant(ag.state, ag.live)} />
                  </td>
                  <td data-label="Follow-Up Idle" class={cls.td}>
                    {#if idleFU?.ok}
                      <Badge text={idleFU.via || "ok"} variant="ok" />
                    {:else}
                      <Badge text="no" variant="neutral" />
                    {/if}
                  </td>
                  <td data-label="Updated" class={`${cls.td} text-xs text-text-soft`}>{relTime(ag.updated_at)}</td>
                  <td data-label="Actions" class={cls.tdActions}>
                    <div class="flex flex-wrap items-center gap-1.5 max-md:justify-start">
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
      <div
        class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]"
      >
        Loading nodes &amp; providers…
      </div>
    {:else if providersError}
      <div
        class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-current/24 text-[13px] bg-danger-bg text-danger-text"
      >
        {providersError}
      </div>
    {:else}
      <Section title="Connected Mac Nodes (`fleet node`)">
        {#if providerNodes.length === 0}
          <div
            class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]"
          >
            No fleet node daemons registered yet.
          </div>
        {:else}
          <div class={cls.tableWrap}>
            <table class={cls.table}>
              <thead class={cls.thead}>
                <tr>
                  <th class={cls.th}>Device</th>
                  <th class={cls.th}>Status</th>
                  <th class={cls.th}>Health</th>
                  <th class={cls.th}>Backend</th>
                  <th class={cls.th}>Sessions</th>
                  <th class={cls.th}>Version</th>
                  <th class={cls.th}>Providers</th>
                </tr>
              </thead>
              <tbody class={cls.tbody}>
                {#each providerNodes as n (n.device)}
                  {@const issues = n.health_issues || []}
                  {@const detail = issues.map((it) => `${it.code}: ${it.summary}`).join("; ")}
                  <tr class={cls.tr}>
                    <td data-label="Device" class={`${cls.tdPrimary} font-mono text-xs`}>{n.device}</td>
                    <td data-label="Status" class={cls.td}>
                      <Badge text={n.online ? "online" : "offline"} variant={n.online ? "ok" : "danger"} />
                    </td>
                    <td data-label="Health" class={cls.td}>
                      {#if n.health_status === "ok"}
                        <Badge text="ok" variant="ok" />
                      {:else if n.health_status === "degraded"}
                        <div class="flex flex-col gap-1.5">
                          <Badge text={`degraded (${issues.length || 1})`} variant="warn" />
                          {#if detail}
                            <div class="text-xs text-text-soft" title={detail}>{detail}</div>
                          {/if}
                        </div>
                      {:else}
                        <Badge text={n.health_status || "unknown"} variant="neutral" />
                      {/if}
                    </td>
                    <td data-label="Default Backend" class={`${cls.td} font-mono text-xs`}>{n.default_backend || "auto"}</td>
                    <td data-label="Live Sessions" class={`${cls.td} font-mono text-xs`}>{String(n.live_sessions || 0)}</td>
                    <td data-label="Version" class={`${cls.td} font-mono text-xs`}>{n.version || "-"}</td>
                    <td data-label="Available Providers" class={cls.td}>
                      <div class="flex flex-wrap items-center gap-1.5 max-md:justify-end">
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

      <Section title="Provider Capability Matrix">
        <div class={cls.tableWrap}>
          <table class={cls.table}>
            <thead class={cls.thead}>
              <tr>
                <th class={cls.th}>Provider:Backend</th>
                <th class={cls.th}>Idle Follow-Up</th>
                <th class={cls.th}>Queue Busy</th>
                <th class={cls.th}>Steer</th>
                <th class={cls.th}>Ask</th>
                <th class={cls.th}>Archive Sync</th>
              </tr>
            </thead>
            <tbody class={cls.tbody}>
              {#each providerProfiles as p (`${p.provider}:${p.backend}`)}
                {@const bFollow = providerRuleBadge(p.follow_up_idle)}
                {@const bQueue = providerRuleBadge(p.queue_while_busy)}
                {@const bSteer = providerRuleBadge(p.steer_mid_turn)}
                {@const bAsk = providerRuleBadge(p.turn_reply_capture)}
                {@const bArch = providerRuleBadge(p.archive_reconcile)}
                <tr class={cls.tr}>
                  <td data-label="Provider / Backend" class={`${cls.tdPrimary} font-mono text-xs`}>{`${p.provider}:${p.backend}`}</td>
                  <td data-label="Follow-Up Idle" class={cls.td}><Badge text={bFollow.text} variant={bFollow.variant} /></td>
                  <td data-label="Queue Busy" class={cls.td}><Badge text={bQueue.text} variant={bQueue.variant} /></td>
                  <td data-label="Steer" class={cls.td}><Badge text={bSteer.text} variant={bSteer.variant} /></td>
                  <td data-label="Ask / Reply" class={cls.td}><Badge text={bAsk.text} variant={bAsk.variant} /></td>
                  <td data-label="Archive Reconcile" class={cls.td}><Badge text={bArch.text} variant={bArch.variant} /></td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      </Section>
    {/if}
  {:else if tab === "paths"}
    <div
      class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-current/24 text-[13px] bg-accent-soft text-accent-text mb-3"
    >
      <span>Harness quotas and usage tiles are tracked on Overview.</span>
      <a href="#overview" class="btn btn-sm">View Quotas →</a>
    </div>
    <Section
      title="Known Directories & Repos"
      subtitle="Captured automatically from active sessions, spawns, and routing configs"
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
      <div
        class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]"
      >
        Admin privileges required to configure agent routing.
      </div>
    {:else if routingLoading && routingRows.length === 0}
      <div
        class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]"
      >
        Loading routing configuration…
      </div>
    {:else if routingError}
      <div
        class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-current/24 text-[13px] bg-danger-bg text-danger-text"
      >
        {routingError}
      </div>
    {:else}
      <Section
        title="Machine Workspaces & Default Pool"
        subtitle="Global spawn routing defaults shared by UI, CLI, MCP, Assistant, and Slacker"
      >
        <form
          class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3 grid gap-3"
          onsubmit={saveRoutingConfig}
        >
          <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
            <h3 class="m-0 text-[14px] font-semibold text-text">Active Mac &amp; Desktop Pool</h3>
            <Badge text={`${defaultPoolCount} in default pool`} variant="info" />
          </div>

          {#if routingRows.length === 0}
            <div class="text-text-soft text-xs">No active Mac/desktop devices registered yet.</div>
          {:else}
            <div class={cls.tableWrap}>
              <table class={cls.table}>
                <thead class={cls.thead}>
                  <tr>
                    <th class={cls.th}>Default Pool / Machine</th>
                    <th class={cls.th}>Node &amp; Load</th>
                    <th class={cls.th}>Default Workspace Dir</th>
                  </tr>
                </thead>
                <tbody class={cls.tbody}>
                  {#each routingRows as row (row.name)}
                    {@const online = isNodeOnline(routingNodes, row.name)}
                    {@const node = routingNodes.find((n) => n.device === row.name)}
                    {@const liveN = node ? node.live_sessions || 0 : 0}
                    {@const wsListId = `agent-ws-list-${row.name}`}
                    <tr class={cls.tr}>
                      <td data-label="Default Pool / Machine" class={cls.tdPrimary}>
                        <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
                          <input
                            type="checkbox"
                            class="w-[17px] h-[17px] flex-none accent-accent cursor-pointer"
                            bind:checked={row.inDefault}
                          />
                          <span class="font-mono text-xs">{row.name}</span>
                        </label>
                      </td>
                      <td data-label="Node & Load" class={cls.td}>
                        <div class="flex flex-wrap items-center gap-1.5 max-md:justify-end">
                          <Badge text={online ? "node online" : "node offline"} variant={online ? "ok" : "neutral"} />
                          <Badge
                            text={`${liveN} session${liveN === 1 ? "" : "s"}`}
                            variant={liveN > 0 ? "info" : "neutral"}
                          />
                        </div>
                      </td>
                      <td data-label="Workspace Dir" class={cls.td}>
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

          <div class="grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0">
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

          <div class="flex flex-wrap items-center justify-end gap-1.5">
            <button type="submit" class="btn btn-primary" disabled={savingRouting}>
              Save Machines &amp; Defaults
            </button>
          </div>
        </form>
      </Section>
    {/if}
  {/if}
{/if}
