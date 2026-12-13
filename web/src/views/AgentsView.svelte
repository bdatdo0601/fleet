<script lang="ts">
  import { onDestroy, untrack } from "svelte";
  import AgentRoutingTab from "../components/agents/AgentRoutingTab.svelte";
  import AgentSessionsTab from "../components/agents/AgentSessionsTab.svelte";
  import { openSpawnSessionModal } from "../components/agents/AgentSpawnModal.svelte";
  import Badge from "../components/Badge.svelte";
  import Section from "../components/Section.svelte";
  import TrackedPathsBox from "../components/TrackedPathsBox.svelte";
  import AlertBanner from "../components/ui/AlertBanner.svelte";
  import EmptyState from "../components/ui/EmptyState.svelte";
  import SubTabs from "../components/ui/SubTabs.svelte";
  import { type AgentStateChip, providerRuleBadge } from "../lib/agents";
  import {
    type AgentsTab,
    persistedAgentFilter,
    subscribeAgentSessionsSSE,
  } from "../lib/agentsModals";
  import { api, fetchPathsCatalog } from "../lib/api";
import { reconcileKeyedArray, reconcileValue } from "../lib/reconcile";
  import { appStore } from "../lib/stores/app.svelte";
  import type {
    AgentSession,
    NavContext,
    PathsCatalog,
    ProviderNode,
    ProviderProfile,
  } from "../lib/types";
  import {
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_TR_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    THEAD_CLS,
  } from "../lib/uiClasses";
  import DevicesView from "./DevicesView.svelte";

  interface Props {
    subRoute?: string;
    ctx?: NavContext;
  }

  let { subRoute = "", ctx }: Props = $props();

  let tab = $state<AgentsTab>(persistedAgentFilter.tab);
  let viewMode = $state<"board" | "list">(persistedAgentFilter.viewMode);
  let showStale = $state(persistedAgentFilter.showStale);
  let stateChip = $state<AgentStateChip>(persistedAgentFilter.stateChip);
  let deviceFilter = $state(persistedAgentFilter.device);
  let harnessFilter = $state(persistedAgentFilter.harness);
  let repoFilter = $state(persistedAgentFilter.repo);
  let queryFilter = $state(persistedAgentFilter.query);

  let sessions = $state<AgentSession[]>([]);
  let pathsCatalog = $state<PathsCatalog>({ paths: [], repos: [], workspaces: {} });
  let sessionsLoadedOnce = $state(false);
  let loading = $state(true);
  let loadError = $state("");

  let providersLoadedOnce = $state(false);
  let providersLoading = $state(false);
  let providersError = $state("");
  let providerNodes = $state<ProviderNode[]>([]);
  let providerProfiles = $state<ProviderProfile[]>([]);

  const effectiveSubRoute = $derived(subRoute || appStore.subRoute || "");
  const highlightWaiting = $derived(effectiveSubRoute === "waiting");
  const liveCount = $derived(sessions.filter((s) => s.live).length);

  const waitCount = $derived(
    sessions.filter(
      (s) => s.live && (s.state === "waiting_permission" || s.state === "waiting_question")
    ).length
  );

  const devices = $derived(
    [...new Set(sessions.map((s) => s.device).filter((d): d is string => Boolean(d)))].sort()
  );

  function syncPersisted() {
    persistedAgentFilter.tab = tab;
    persistedAgentFilter.viewMode = viewMode;
    persistedAgentFilter.showStale = showStale;
    persistedAgentFilter.stateChip = stateChip;
    persistedAgentFilter.device = deviceFilter;
    persistedAgentFilter.harness = harnessFilter;
    persistedAgentFilter.repo = repoFilter;
    persistedAgentFilter.query = queryFilter;
  }

  let sessionsSeq = 0;
  let providersSeq = 0;
  let manualAbort: AbortController | null = null;

  function nextManualSignal(base?: AbortSignal) {
    manualAbort?.abort();
    const ac = new AbortController();
    manualAbort = ac;

    if (base) {
      if (base.aborted) {
        ac.abort();
      } else {
        base.addEventListener("abort", () => ac.abort(), { once: true });
      }
    }

    return ac.signal;
  }

  onDestroy(() => {
    manualAbort?.abort();
    manualAbort = null;
  });

  async function loadSessionsAndPaths(signal?: AbortSignal) {
    const seq = ++sessionsSeq;
    loading = !sessionsLoadedOnce;
    loadError = "";

    try {
      const [res, cat] = await Promise.all([
        api<{ sessions?: AgentSession[] }>("GET", "/v1/sessions?include_closed=true", undefined, {
          signal,
        }),
        fetchPathsCatalog("", { signal }),
      ]);

      if (signal?.aborted || seq !== sessionsSeq) {
        return false;
      }

      sessions = reconcileKeyedArray(sessions, res.sessions || [], (s) => s.session_id);
      pathsCatalog = reconcileValue(pathsCatalog, cat);
      loadError = "";
      sessionsLoadedOnce = true;

      return true;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted || seq !== sessionsSeq) {
        return false;
      }

      loadError = err instanceof Error ? err.message : "Failed to load sessions";

      return false;
    } finally {
      if (!signal?.aborted && seq === sessionsSeq) {
        loading = false;
      }
    }
  }

  function applyProvidersResult(provRes: { nodes?: ProviderNode[]; profiles?: ProviderProfile[] }) {
    providerNodes = reconcileKeyedArray(providerNodes, provRes.nodes || [], (n) => n.device);
    providerProfiles = reconcileKeyedArray(
      providerProfiles,
      provRes.profiles || [],
      (p) => `${p.provider}:${p.backend}`
    );
    providersError = "";
    providersLoadedOnce = true;
  }

  async function loadProviders(signal?: AbortSignal) {
    const seq = ++providersSeq;
    providersLoading = !providersLoadedOnce;
    providersError = "";

    try {
      const provRes = await api<{ nodes?: ProviderNode[]; profiles?: ProviderProfile[] }>(
        "GET",
        "/v1/providers",
        undefined,
        { signal }
      );

      if (!signal?.aborted && seq === providersSeq) {
        applyProvidersResult(provRes);
      }
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted || seq !== providersSeq) {
        return;
      }

      providersError = err instanceof Error ? err.message : "Failed to load providers";
    } finally {
      if (!signal?.aborted && seq === providersSeq) {
        providersLoading = false;
      }
    }
  }

  async function refreshAll() {
    const signal = nextManualSignal(ctx?.signal ?? appStore.currentSignal);
    await loadSessionsAndPaths(signal);

    if (tab === "nodes" && !signal.aborted) {
      await loadProviders(signal);
    }
  }

  let lastSessionRefreshKey = "";

  $effect(() => {
    const sr = effectiveSubRoute;
    const _epoch = appStore.routeEpoch;
    void _epoch;
    const isAdmin = appStore.isAdmin;

    if (sr === "waiting") {
      tab = "sessions";
      stateChip = "waiting";
    } else if (sr === "nodes" || sr === "providers") {
      tab = "nodes";
    } else if (sr === "devices") {
      tab = isAdmin ? "devices" : "sessions";
    } else if (sr === "paths" || sr === "usage") {
      tab = "paths";
    } else if (sr === "routing") {
      tab = isAdmin ? "routing" : "sessions";
    } else if (sr === "" || sr === "sessions") {
      tab = "sessions";
    }

    untrack(syncPersisted);
  });

  $effect(() => {
    const activeTab = tab;
    const refreshKey = `${appStore.routeEpoch}:${appStore.refreshEpoch}`;
    const ac = new AbortController();
    const externalSig = ctx?.signal;
    const onExternalAbort = () => ac.abort();

    if (externalSig) {
      if (externalSig.aborted) {
        ac.abort();

        return;
      }

      externalSig.addEventListener("abort", onExternalAbort, { once: true });
    }

    if (lastSessionRefreshKey !== refreshKey) {
      void loadSessionsAndPaths(ac.signal).then((ok) => {
        if (ok && !ac.signal.aborted) {
          lastSessionRefreshKey = refreshKey;
        }
      });
    }

    if (activeTab === "nodes") {
      void loadProviders(ac.signal);
    }

    return () => {
      ac.abort();
      externalSig?.removeEventListener("abort", onExternalAbort);
    };
  });

  $effect(() =>
    subscribeAgentSessionsSSE({
      getTab: () => tab,
      getSessions: () => sessions,
      setSessions: (next) => {
        sessions = next;
      },
    })
  );

  function switchTab(nextTab: AgentsTab, hash: string) {
    tab = nextTab;
    syncPersisted();

    if (ctx) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  function handleViewModeChange(next: "board" | "list") {
    viewMode = next;
    syncPersisted();

    if (typeof localStorage !== "undefined") {
      localStorage.setItem("fleet_agents_view", next);
    }
  }

  const tdPrimaryCls =
    "px-3 py-2.5 border-b border-border-subtle align-top max-md:block max-md:text-left max-md:px-0 max-md:pt-0.5 max-md:pb-2 max-md:border-b max-md:border-border max-md:text-[12.5px] max-md:break-words max-md:before:hidden";

  const agentTabs = $derived.by(() => {
    const base: Array<{ id: AgentsTab; label: string }> = [
      { id: "sessions", label: `Sessions (${liveCount})` },
      { id: "nodes", label: "Nodes & Providers" },
    ];

    if (appStore.isAdmin) {
      base.push({ id: "devices", label: "Devices" });
    }

    base.push({ id: "paths", label: "Directories" });

    if (appStore.isAdmin) {
      base.push({ id: "routing", label: "Routing & Workspaces" });
    }

    return base;
  });

  const agentTabHash: Record<AgentsTab, string> = {
    sessions: "#fleet",
    nodes: "#fleet/nodes",
    devices: "#fleet/devices",
    paths: "#fleet/paths",
    routing: "#fleet/routing",
  };

  function handleSelectAgentTab(id: AgentsTab) {
    switchTab(id, agentTabHash[id]);
  }
</script>

{#if loadError && sessions.length === 0}
  <AlertBanner variant="danger" role="alert">{loadError}</AlertBanner>
{:else}
  {#if loadError}
    <AlertBanner variant="danger" role="alert" className="mb-3">{loadError}</AlertBanner>
  {/if}
  <header class="flex flex-wrap items-center justify-between gap-x-[14px] gap-y-[10px] mb-4 max-md:items-start">
    <div>
      <h1 class="fn-heading m-0 text-[20px] font-bold" data-fn-args={sessions.length > 0 ? String(sessions.length) : undefined}>Fleet</h1>
      <p class="mt-0.5 mb-0 text-text-soft text-[13px]">
        {`${liveCount} live · ${waitCount} waiting · ${sessions.length} retained`}
      </p>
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

  <SubTabs
    tabs={agentTabs}
    active={tab}
    ariaLabel="Agent views"
    className="mb-4"
    onSelect={handleSelectAgentTab}
  />

  {#if tab === "sessions"}
    <AgentSessionsTab
      {sessions}
      {pathsCatalog}
      {devices}
      {loading}
      {highlightWaiting}
      {viewMode}
      bind:showStale
      bind:stateChip
      bind:deviceFilter
      bind:harnessFilter
      bind:repoFilter
      bind:queryFilter
      onPersistedChange={syncPersisted}
      onViewModeChange={handleViewModeChange}
      onRefresh={refreshAll}
    />
  {:else if tab === "nodes"}
    {#if providersLoading && providerNodes.length === 0 && providerProfiles.length === 0}
      <EmptyState description="Loading nodes & providers…" />
    {:else if providersError && providerNodes.length === 0 && providerProfiles.length === 0}
      <AlertBanner variant="danger" role="alert">{providersError}</AlertBanner>
    {:else}
      {#if providersError}
        <AlertBanner variant="danger" role="alert" className="mb-3">{providersError}</AlertBanner>
      {/if}
      <Section title="Connected Mac Nodes (`fleet node`)">
        {#if providerNodes.length === 0}
          <EmptyState description="No fleet node daemons registered yet." />
        {:else}
          <div class={TABLE_WRAP_CLS}>
            <table class={TABLE_CLS}>
              <thead class={THEAD_CLS}>
                <tr>
                  <th class={TABLE_TH_CLS}>Device</th>
                  <th class={TABLE_TH_CLS}>Status</th>
                  <th class={TABLE_TH_CLS}>Health</th>
                  <th class={TABLE_TH_CLS}>Backend</th>
                  <th class={TABLE_TH_CLS}>Sessions</th>
                  <th class={TABLE_TH_CLS}>Version</th>
                  <th class={TABLE_TH_CLS}>Providers</th>
                </tr>
              </thead>
              <tbody class={TBODY_CLS}>
                {#each providerNodes as n (n.device)}
                  {@const issues = n.health_issues || []}
                  {@const detail = issues.map((it) => `${it.code}: ${it.summary}`).join("; ")}
                  <tr class={TABLE_TR_CLS}>
                    <td data-label="Device" class={`${tdPrimaryCls} font-mono text-xs`}>{n.device}</td>
                    <td data-label="Status" class={TABLE_TD_CLS}>
                      <Badge text={n.online ? "online" : "offline"} variant={n.online ? "ok" : "danger"} />
                    </td>
                    <td data-label="Health" class={TABLE_TD_CLS}>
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
                    <td data-label="Default Backend" class={`${TABLE_TD_CLS} font-mono text-xs`}>
                      {n.default_backend || "auto"}
                    </td>
                    <td data-label="Live Sessions" class={`${TABLE_TD_CLS} font-mono text-xs`}>
                      {String(n.live_sessions || 0)}
                    </td>
                    <td data-label="Version" class={`${TABLE_TD_CLS} font-mono text-xs`}>{n.version || "-"}</td>
                    <td data-label="Available Providers" class={TABLE_TD_CLS}>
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
        <div class={TABLE_WRAP_CLS}>
          <table class={TABLE_CLS}>
            <thead class={THEAD_CLS}>
              <tr>
                <th class={TABLE_TH_CLS}>Provider:Backend</th>
                <th class={TABLE_TH_CLS}>Idle Follow-Up</th>
                <th class={TABLE_TH_CLS}>Queue Busy</th>
                <th class={TABLE_TH_CLS}>Steer</th>
                <th class={TABLE_TH_CLS}>Ask</th>
                <th class={TABLE_TH_CLS}>Archive Sync</th>
              </tr>
            </thead>
            <tbody class={TBODY_CLS}>
              {#each providerProfiles as p (`${p.provider}:${p.backend}`)}
                {@const bFollow = providerRuleBadge(p.follow_up_idle)}
                {@const bQueue = providerRuleBadge(p.queue_while_busy)}
                {@const bSteer = providerRuleBadge(p.steer_mid_turn)}
                {@const bAsk = providerRuleBadge(p.turn_reply_capture)}
                {@const bArch = providerRuleBadge(p.archive_reconcile)}
                <tr class={TABLE_TR_CLS}>
                  <td data-label="Provider / Backend" class={`${tdPrimaryCls} font-mono text-xs`}>
                    {`${p.provider}:${p.backend}`}
                  </td>
                  <td data-label="Follow-Up Idle" class={TABLE_TD_CLS}>
                    <Badge text={bFollow.text} variant={bFollow.variant} />
                  </td>
                  <td data-label="Queue Busy" class={TABLE_TD_CLS}>
                    <Badge text={bQueue.text} variant={bQueue.variant} />
                  </td>
                  <td data-label="Steer" class={TABLE_TD_CLS}>
                    <Badge text={bSteer.text} variant={bSteer.variant} />
                  </td>
                  <td data-label="Ask / Reply" class={TABLE_TD_CLS}>
                    <Badge text={bAsk.text} variant={bAsk.variant} />
                  </td>
                  <td data-label="Archive Reconcile" class={TABLE_TD_CLS}>
                    <Badge text={bArch.text} variant={bArch.variant} />
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      </Section>
    {/if}
  {:else if tab === "devices"}
    <DevicesView {ctx} embedded={true} />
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
    <AgentRoutingTab
      {pathsCatalog}
      signal={ctx?.signal}
      onSaved={refreshAll}
    />
  {/if}
{/if}
