<script lang="ts">
  import { onDestroy, untrack } from "svelte";
  import MemoryActivityTab from "../components/memory/MemoryActivityTab.svelte";
  import MemoryControlStrip from "../components/memory/MemoryControlStrip.svelte";
  import MemoryEntriesTab from "../components/memory/MemoryEntriesTab.svelte";
  import MemoryGraphTab from "../components/memory/MemoryGraphTab.svelte";
  import MemoryObservationsTab from "../components/memory/MemoryObservationsTab.svelte";
  import { openNewMemoryModal } from "../components/memory/NewMemoryModal.svelte";
  import SubTabs from "../components/ui/SubTabs.svelte";
  import { type AbortScope, createAbortScope } from "../lib/api";
  import {
    type DecayConfig,
    fetchDecayConfig,
    fetchMemoryActivity,
    fetchMemoryContext,
    fetchMemoryEntries,
    fetchMemoryGraph,
    fetchMemoryJobs,
    fetchMemoryObservations,
    fetchMemoryScopes,
    fetchReflectorStatus,
    type MemoryContextResponse,
    type MemoryEntry,
    type MemoryJob,
    type MemoryObservation,
    type MemoryRevision,
    type MemorySubgraph,
    type MemoryTab,
    persistedMem,
    type ReflectorStatus,
    type ReflectReport,
    type ScopeObservationStats,
  } from "../lib/memory";
  import { fetchMemoryPolicy, type MemoryPolicy } from "../lib/memoryV2";
  import { reconcileKeyedArray, reconcileValue } from "../lib/reconcile";
  import { appStore } from "../lib/stores/app.svelte";
  import type { NavContext } from "../lib/types";

  interface Props {
    subRoute?: string;
    ctx?: NavContext;
    embedded?: boolean;
    hashPrefix?: string;
  }

  let { subRoute = "", ctx, embedded = false, hashPrefix = "#memory" }: Props = $props();

  let tab = $state<MemoryTab>(persistedMem.tab);
  let scopes = $state<string[]>(["global", "assistant"]);
  let policy = $state<MemoryPolicy>({ enabled: true, agent_read_enabled: true });

  let searchQ = $state(persistedMem.q);
  let scopeFilter = $state(persistedMem.scope);
  let kindFilter = $state(persistedMem.kind);
  let pinnedOnly = $state(persistedMem.pinnedOnly);
  let statusFilter = $state(persistedMem.status);
  let entries = $state<MemoryEntry[]>([]);
  let entriesLoadedOnce = $state(false);
  let entriesLoading = $state(false);
  let entriesError = $state("");

  let graphScope = $state("");
  let graphKind = $state("");
  let graphRel = $state("");
  let graphIncludeDormant = $state(true);
  let graphData = $state<MemorySubgraph | null>(null);
  let graphLoading = $state(false);
  let graphError = $state("");

  let obsSource = $state("");
  let obsScope = $state("");
  let obsUnreflectedOnly = $state(false);
  let obsSearchQ = $state("");
  let observations = $state<MemoryObservation[]>([]);
  let unreflectedScopes = $state<ScopeObservationStats[]>([]);
  let failedJobs = $state<MemoryJob[]>([]);
  let obsLoading = $state(false);
  let obsError = $state("");

  let revisions = $state<MemoryRevision[]>([]);
  let activityLoadedOnce = $state(false);
  let activityLoading = $state(false);
  let activityError = $state("");
  let reflectorStatus = $state<ReflectorStatus | null>(null);
  let reflectorLoading = $state(false);
  let reflectorError = $state("");
  let reflectReports = $state<ReflectReport[] | null>(persistedMem.reflectReports);
  let decayConfig = $state<DecayConfig | null>(null);

  let ctxMode = $state<"coding" | "assistant">("assistant");
  let ctxChannel = $state("general");
  let ctxRepo = $state(persistedMem.ctxRepo);
  let ctxDevice = $state(persistedMem.ctxDevice || appStore.caller?.name || "");
  let ctxResult = $state<MemoryContextResponse | null>(null);
  let ctxLoading = $state(false);

  const effectiveSubRoute = $derived(
    (subRoute || appStore.subRoute || "").trim().replace(/^memory(?:\/|$)/, ""),
  );

  const ovMem = $derived(appStore.overview?.memory ?? null);

  const activeCount = $derived(
    Number(ovMem?.active ?? entries.filter((e) => e.status === "active").length),
  );

  const dormantCount = $derived(
    Number(ovMem?.dormant ?? entries.filter((e) => e.status === "dormant").length),
  );

  const pinnedCount = $derived(
    Number(ovMem?.pinned_count ?? entries.filter((e) => Boolean(e.pinned)).length),
  );

  const edgeCount = $derived(Number(ovMem?.edge_count ?? graphData?.edges.length ?? 0));

  const unreflectedCount = $derived(
    Number(
      ovMem?.unreflected_observations ??
        unreflectedScopes.reduce((acc, s) => acc + (s.count || 0), 0),
    ),
  );

  const contradictionCount = $derived(
    Number(ovMem?.contradiction_count ?? graphData?.contradictions.length ?? 0),
  );

  const repoChoices = $derived(scopes.filter((s) => s.startsWith("repo:")).map((s) => s.slice(5)));

  function syncPersisted() {
    persistedMem.tab = tab;
    persistedMem.q = searchQ;
    persistedMem.scope = scopeFilter;
    persistedMem.kind = kindFilter;
    persistedMem.pinnedOnly = pinnedOnly;
    persistedMem.status = statusFilter;
    persistedMem.ctxRepo = ctxRepo;
    persistedMem.ctxDevice = ctxDevice;
    persistedMem.reflectReports = reflectReports;
  }

  const seqs = { scopes: 0, entries: 0, graph: 0, obs: 0, activity: 0, context: 0 };
  const manualScopes = new Map<string, AbortScope>();

  function nextSignal(key: string, base?: AbortSignal) {
    manualScopes.get(key)?.dispose();
    const scope = createAbortScope(base);
    manualScopes.set(key, scope);

    return scope.signal;
  }

  onDestroy(() => {
    for (const scope of manualScopes.values()) {
      scope.dispose();
    }

    manualScopes.clear();
  });

  async function loadMeta(signal?: AbortSignal) {
    const seq = ++seqs.scopes;

    try {
      const [nextScopes, nextPolicy] = await Promise.all([
        fetchMemoryScopes(signal),
        fetchMemoryPolicy(signal).catch(() => policy),
      ]);

      if (signal?.aborted || seq !== seqs.scopes) {
        return false;
      }

      scopes = reconcileValue(scopes, nextScopes);
      policy = reconcileValue(policy, nextPolicy);

      return true;
    } catch {
      return false;
    }
  }

  async function loadEntries(signal?: AbortSignal) {
    const seq = ++seqs.entries;
    entriesLoading = !entriesLoadedOnce;
    entriesError = "";

    try {
      const next = await fetchMemoryEntries(
        {
          q: searchQ,
          scope: scopeFilter,
          kind: kindFilter,
          pinnedOnly,
          status: statusFilter,
          limit: 200,
        },
        signal,
      );

      if (!signal?.aborted && seq === seqs.entries) {
        entries = reconcileKeyedArray(entries, next, (e) => `${e.scope}/${e.key}`);
        entriesLoadedOnce = true;
      }
    } catch (err) {
      const aborted = (err instanceof Error && err.name === "AbortError") || Boolean(signal?.aborted);

      if (!aborted && seq === seqs.entries) {
        entriesError = err instanceof Error ? err.message : "Failed to load memories";
      }
    } finally {
      if (!signal?.aborted && seq === seqs.entries) {
        entriesLoading = false;
      }
    }
  }

  async function loadGraph(signal?: AbortSignal) {
    const seq = ++seqs.graph;
    graphLoading = !graphData;
    graphError = "";

    try {
      const next = await fetchMemoryGraph(
        {
          scope: graphScope,
          kind: graphKind,
          rel: graphRel,
          includeDormant: graphIncludeDormant,
          limit: 120,
        },
        signal,
      );

      if (!signal?.aborted && seq === seqs.graph) {
        graphData = reconcileValue(graphData, next);
      }
    } catch (err) {
      const aborted = (err instanceof Error && err.name === "AbortError") || Boolean(signal?.aborted);

      if (!aborted && seq === seqs.graph) {
        graphError = err instanceof Error ? err.message : "Failed to load memory graph";
      }
    } finally {
      if (!signal?.aborted && seq === seqs.graph) {
        graphLoading = false;
      }
    }
  }

  function fetchObservationsBundle(signal?: AbortSignal) {
    const emptyJobs: MemoryJob[] = [];

    return Promise.all([
      fetchMemoryObservations(
        {
          scope: obsScope,
          sourceKind: obsSource,
          unreflected: obsUnreflectedOnly ? true : undefined,
          q: obsSearchQ,
          limit: 60,
        },
        signal,
      ),
      fetchMemoryJobs("failed", 20, signal).catch(() => ({ jobs: emptyJobs })),
      fetchReflectorStatus(signal).catch(() => reflectorStatus),
    ]);
  }

  async function loadObservations(signal?: AbortSignal) {
    const seq = ++seqs.obs;
    obsLoading = observations.length === 0;
    obsError = "";

    try {
      const [obsRes, jobsRes, refSt] = await fetchObservationsBundle(signal);

      if (signal?.aborted || seq !== seqs.obs) {
        return;
      }

      observations = reconcileKeyedArray(observations, obsRes.observations || [], (o) => o.id);
      unreflectedScopes = reconcileValue(unreflectedScopes, obsRes.unreflected || []);
      failedJobs = reconcileKeyedArray(failedJobs, jobsRes.jobs || [], (j) => j.id);
      reflectorStatus = reconcileValue(reflectorStatus, refSt);
    } catch (err) {
      if (!signal?.aborted && seq === seqs.obs) {
        obsError = err instanceof Error ? err.message : "Failed to load observations";
      }
    } finally {
      if (!signal?.aborted && seq === seqs.obs) {
        obsLoading = false;
      }
    }
  }

  async function loadActivity(signal?: AbortSignal) {
    const seq = ++seqs.activity;
    activityLoading = !activityLoadedOnce;
    reflectorLoading = !reflectorStatus;
    activityError = "";
    reflectorError = "";

    const [actRes, refRes, decRes] = await Promise.allSettled([
      fetchMemoryActivity(60, signal),
      fetchReflectorStatus(signal),
      fetchDecayConfig(signal),
    ]);

    if (signal?.aborted || seq !== seqs.activity) {
      return;
    }

    if (actRes.status === "fulfilled") {
      revisions = reconcileKeyedArray(revisions, actRes.value, (r) => `${r.scope}/${r.key}:${r.revision}`);
      activityLoadedOnce = true;
    } else {
      activityError = actRes.reason instanceof Error ? actRes.reason.message : "Failed to load activity";
    }

    if (refRes.status === "fulfilled") {
      reflectorStatus = reconcileValue(reflectorStatus, refRes.value);
    } else {
      reflectorError = refRes.reason instanceof Error ? refRes.reason.message : "Failed to load reflector";
    }

    if (decRes.status === "fulfilled") {
      decayConfig = reconcileValue(decayConfig, decRes.value);
    }

    activityLoading = false;
    reflectorLoading = false;
  }

  async function loadContext(signal?: AbortSignal) {
    const seq = ++seqs.context;
    ctxLoading = true;

    try {
      const res = await fetchMemoryContext(
        {
          mode: ctxMode,
          channel: ctxChannel.trim() || "general",
          repo: ctxRepo.trim(),
          device: ctxDevice.trim(),
        },
        signal,
      );

      if (!signal?.aborted && seq === seqs.context) {
        ctxResult = reconcileValue(ctxResult, res);
      }
    } catch (err) {
      const aborted = (err instanceof Error && err.name === "AbortError") || Boolean(signal?.aborted);

      if (!aborted && seq === seqs.context) {
        appStore.toast(err instanceof Error ? err.message : "Failed to preview context", "error");
      }
    } finally {
      if (!signal?.aborted && seq === seqs.context) {
        ctxLoading = false;
      }
    }
  }

  async function loadActiveTab(activeTab: MemoryTab, signal?: AbortSignal) {
    if (activeTab === "graph") {
      await loadGraph(signal);
    } else if (activeTab === "observations") {
      await loadObservations(signal);
    } else if (activeTab === "activity") {
      await loadActivity(signal);
    } else {
      await loadEntries(signal);
    }
  }

  async function refreshCurrentTab() {
    const signal = nextSignal("refresh", ctx?.signal ?? appStore.currentSignal);
    await loadMeta(signal);

    if (!signal.aborted) {
      await loadActiveTab(tab, signal);
    }
  }

  $effect(() => {
    const sr = effectiveSubRoute;
    const callerName = appStore.caller?.name;

    if (sr === "entries" || sr === "graph" || sr === "observations" || sr === "activity") {
      tab = sr;
    } else if (sr === "history" || sr === "curator" || sr === "context") {
      tab = "activity";
    } else if (sr === "shortterm") {
      tab = "observations";
    }

    untrack(() => {
      if (!ctxDevice && callerName) {
        ctxDevice = callerName;
      }

      syncPersisted();
    });
  });

  $effect(() => {
    const activeTab = tab;
    const _key = `${appStore.routeEpoch}:${appStore.refreshEpoch}`;
    void _key;
    const scope = createAbortScope(ctx?.signal);

    if (scope.signal.aborted) {
      return scope.dispose;
    }

    void (async () => {
      await loadMeta(scope.signal);

      if (!scope.signal.aborted) {
        await loadActiveTab(activeTab, scope.signal);
      }
    })();

    return scope.dispose;
  });

  function switchTab(nextTab: MemoryTab, hash: string) {
    tab = nextTab;
    syncPersisted();

    if (ctx) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  const memoryTabs = $derived<Array<{ id: MemoryTab; label: string }>>([
    { id: "entries", label: "Memories" },
    { id: "graph", label: contradictionCount > 0 ? `Graph (${contradictionCount})` : "Graph" },
    { id: "observations", label: `Observations (${unreflectedCount})` },
    { id: "activity", label: "Activity & Engine" },
  ]);

  const memoryTabHash = $derived<Record<MemoryTab, string>>({
    entries: hashPrefix,
    graph: `${hashPrefix}/graph`,
    observations: `${hashPrefix}/observations`,
    activity: `${hashPrefix}/activity`,
  });
</script>

{#if !embedded}
  <div class="mb-3">
    <h1 class="fn-heading m-0 text-[20px] font-bold">Memory Graph</h1>
    <p class="mt-0.5 mb-0 text-text-soft text-[13px]">
      Fluid cross-harness knowledge graph, observational memory, and activation decay
    </p>
  </div>
{/if}

<MemoryControlStrip
  {policy}
  {activeCount}
  {dormantCount}
  {pinnedCount}
  {edgeCount}
  {unreflectedCount}
  {contradictionCount}
  onPolicyChange={(next) => { policy = next; }}
  onNewMemory={() => openNewMemoryModal(scopes, refreshCurrentTab, scopeFilter || "global")}
  onRefresh={refreshCurrentTab}
/>

<SubTabs
  tabs={memoryTabs}
  active={tab}
  ariaLabel="Memory views"
  className="mb-4"
  onSelect={(id) => switchTab(id, memoryTabHash[id])}
/>

{#if tab === "entries"}
  <MemoryEntriesTab
    {scopes}
    {entries}
    {entriesLoading}
    {entriesError}
    bind:searchQ
    bind:scopeFilter
    bind:kindFilter
    bind:pinnedOnly
    bind:statusFilter
    onSearch={() => { syncPersisted(); void loadEntries(nextSignal("entries", ctx?.signal ?? appStore.currentSignal)); }}
    onRefresh={refreshCurrentTab}
  />
{:else if tab === "graph"}
  <MemoryGraphTab
    {scopes}
    graph={graphData}
    loading={graphLoading}
    error={graphError}
    bind:scopeFilter={graphScope}
    bind:kindFilter={graphKind}
    bind:relFilter={graphRel}
    bind:includeDormant={graphIncludeDormant}
    onFilterChange={() => void loadGraph(nextSignal("graph", ctx?.signal ?? appStore.currentSignal))}
    onRefresh={refreshCurrentTab}
  />
{:else if tab === "observations"}
  <MemoryObservationsTab
    {scopes}
    {observations}
    {unreflectedScopes}
    {failedJobs}
    reflectTokenThreshold={reflectorStatus?.reflect_token_threshold || 6000}
    loading={obsLoading}
    error={obsError}
    bind:sourceFilter={obsSource}
    bind:scopeFilter={obsScope}
    bind:unreflectedOnly={obsUnreflectedOnly}
    bind:searchQ={obsSearchQ}
    onFilterChange={() => void loadObservations(nextSignal("obs", ctx?.signal ?? appStore.currentSignal))}
    onRefresh={refreshCurrentTab}
  />
{:else}
  <MemoryActivityTab
    {revisions}
    {activityLoading}
    {activityError}
    {reflectorStatus}
    {reflectorLoading}
    {reflectorError}
    {reflectReports}
    {decayConfig}
    {repoChoices}
    bind:ctxMode
    bind:ctxChannel
    bind:ctxRepo
    bind:ctxDevice
    {ctxResult}
    {ctxLoading}
    onPreviewContext={() => void loadContext(nextSignal("context", ctx?.signal ?? appStore.currentSignal))}
    onRefresh={refreshCurrentTab}
    onReportsChange={(reports) => { reflectReports = reports; syncPersisted(); }}
  />
{/if}
