<script lang="ts">
  import { onDestroy, untrack } from "svelte";
  import MemoryContextTab from "../components/memory/MemoryContextTab.svelte";
  import MemoryControlStrip from "../components/memory/MemoryControlStrip.svelte";
  import MemoryEntriesTab from "../components/memory/MemoryEntriesTab.svelte";
  import MemoryHistoryCuratorTab from "../components/memory/MemoryHistoryCuratorTab.svelte";
  import MemoryProposalsTab from "../components/memory/MemoryProposalsTab.svelte";
  import MemoryShortTermTab from "../components/memory/MemoryShortTermTab.svelte";
  import { openNewMemoryModal } from "../components/memory/NewMemoryModal.svelte";
  import SubTabs from "../components/ui/SubTabs.svelte";
  import {
    type CuratorReport,
    type CuratorStatus,
    fetchCuratorStatus,
    fetchMemoryContext,
    fetchMemoryEntries,
    fetchMemoryHistory,
    fetchMemoryProposals,
    fetchMemoryScopes,
    type MemoryContextResponse,
    type MemoryEntry,
    type MemoryProposal,
    type MemoryRevision,
    type MemoryTab,
    persistedMem,
  } from "../lib/memory";
  import { fetchMemoryExtractions, fetchMemoryPolicy, type MemoryPolicy } from "../lib/memoryV2";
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
  let pendingExtractions = $state(0);

  let searchQ = $state(persistedMem.q);
  let scopeFilter = $state(persistedMem.scope);
  let kindFilter = $state(persistedMem.kind);
  let tierFilter = $state(persistedMem.tier);
  let statusFilter = $state(persistedMem.status);
  let entries = $state<MemoryEntry[]>([]);
  let entriesLoadedOnce = $state(false);
  let entriesLoading = $state(false);
  let entriesError = $state("");

  let propViewMode = $state<"board" | "list">(persistedMem.propViewMode);
  let propStatus = $state(persistedMem.propStatus);
  let proposals = $state<MemoryProposal[]>([]);
  let selectedPropIds = $state<Array<string | number>>(persistedMem.selectedProps);
  let proposalsLoadedOnce = $state(false);
  let proposalsLoading = $state(false);
  let proposalsError = $state("");

  let ctxMode = $state<"coding" | "assistant">("assistant");
  let ctxChannel = $state("general");
  let ctxRepo = $state(persistedMem.ctxRepo);
  let ctxDevice = $state(persistedMem.ctxDevice || appStore.caller?.name || "");
  let ctxResult = $state<MemoryContextResponse | null>(null);
  let ctxLoading = $state(false);

  let revisions = $state<MemoryRevision[]>([]);
  let historyLoadedOnce = $state(false);
  let historyLoading = $state(false);
  let historyError = $state("");

  let curatorStatus = $state<CuratorStatus | null>(null);
  let curatorLoadedOnce = $state(false);
  let curatorLoading = $state(false);
  let curatorError = $state("");
  let curatorReports = $state<CuratorReport[] | null>(persistedMem.curatorReports);

  const effectiveSubRoute = $derived(
    (subRoute || appStore.subRoute || "").trim().replace(/^memory(?:\/|$)/, "")
  );

  const ovMem = $derived(appStore.overview?.memory ?? null);
  const activeCount = $derived(Number(ovMem?.active ?? entries.filter((e) => e.status === "active").length));
  const suppressedCount = $derived(entries.filter((e) => e.status === "suppressed").length);
  const pendingCount = $derived(Number(ovMem?.pending_proposals ?? 0));
  const repoChoices = $derived(scopes.filter((s) => s.startsWith("repo:")).map((s) => s.slice(5)));

  function syncPersisted() {
    persistedMem.tab = tab;
    persistedMem.propViewMode = propViewMode;
    persistedMem.q = searchQ;
    persistedMem.scope = scopeFilter;
    persistedMem.kind = kindFilter;
    persistedMem.tier = tierFilter;
    persistedMem.status = statusFilter;
    persistedMem.propStatus = propStatus;
    persistedMem.selectedProps = selectedPropIds;
    persistedMem.ctxRepo = ctxRepo;
    persistedMem.ctxDevice = ctxDevice;
    persistedMem.curatorReports = curatorReports;
  }

  let seqs = { scopes: 0, entries: 0, proposals: 0, context: 0, history: 0, curator: 0 };
  const manualCtrls = new Map<string, AbortController>();

  function nextSignal(key: string, base?: AbortSignal) {
    manualCtrls.get(key)?.abort();
    const ac = new AbortController();
    manualCtrls.set(key, ac);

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
    for (const ac of manualCtrls.values()) {
      ac.abort();
    }

    manualCtrls.clear();
  });

  async function loadMeta(signal?: AbortSignal) {
    const seq = ++seqs.scopes;

    try {
      const [nextScopes, nextPolicy, extRes] = await Promise.all([
        fetchMemoryScopes(signal),
        fetchMemoryPolicy(signal).catch(() => policy),
        fetchMemoryExtractions("", signal).catch(() => ({ extractions: [], pending: pendingExtractions })),
      ]);

      if (signal?.aborted || seq !== seqs.scopes) {
        return false;
      }

      scopes = reconcileValue(scopes, nextScopes);
      policy = reconcileValue(policy, nextPolicy);
      pendingExtractions = extRes.pending;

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
        { q: searchQ, scope: scopeFilter, kind: kindFilter, tier: tierFilter, status: statusFilter, limit: persistedMem.limit },
        signal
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

  async function loadProposals(signal?: AbortSignal) {
    const seq = ++seqs.proposals;
    proposalsLoading = !proposalsLoadedOnce;
    proposalsError = "";

    try {
      const next = await fetchMemoryProposals(propViewMode, propStatus, signal);

      if (!signal?.aborted && seq === seqs.proposals) {
        proposals = reconcileKeyedArray(proposals, next, (p) => p.id);
        proposalsLoadedOnce = true;
      }
    } catch (err) {
      const aborted = (err instanceof Error && err.name === "AbortError") || Boolean(signal?.aborted);

      if (!aborted && seq === seqs.proposals) {
        proposalsError = err instanceof Error ? err.message : "Failed to load proposals";
      }
    } finally {
      if (!signal?.aborted && seq === seqs.proposals) {
        proposalsLoading = false;
      }
    }
  }

  async function loadContext(signal?: AbortSignal) {
    const seq = ++seqs.context;
    ctxLoading = true;

    try {
      const res = await fetchMemoryContext(ctxRepo.trim(), ctxDevice.trim(), signal, {
        mode: ctxMode,
        channel: ctxChannel.trim() || "general",
      });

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

  async function loadHistory(signal?: AbortSignal) {
    const seq = ++seqs.history;
    historyLoading = !historyLoadedOnce;
    historyError = "";

    try {
      const next = await fetchMemoryHistory(signal);

      if (!signal?.aborted && seq === seqs.history) {
        revisions = reconcileKeyedArray(revisions, next, (r) => `${r.scope}/${r.key}:${r.revision}`);
        historyLoadedOnce = true;
      }
    } catch (err) {
      const aborted = (err instanceof Error && err.name === "AbortError") || Boolean(signal?.aborted);

      if (!aborted && seq === seqs.history) {
        historyError = err instanceof Error ? err.message : "Failed to load history";
      }
    } finally {
      if (!signal?.aborted && seq === seqs.history) {
        historyLoading = false;
      }
    }
  }

  async function loadCurator(signal?: AbortSignal) {
    const seq = ++seqs.curator;
    curatorLoading = !curatorLoadedOnce;
    curatorError = "";

    try {
      const st = await fetchCuratorStatus(signal);

      if (!signal?.aborted && seq === seqs.curator) {
        curatorStatus = reconcileValue(curatorStatus, st);
        curatorLoadedOnce = true;
      }
    } catch (err) {
      const aborted = (err instanceof Error && err.name === "AbortError") || Boolean(signal?.aborted);

      if (!aborted && seq === seqs.curator) {
        curatorError = err instanceof Error ? err.message : "Failed to load curator status";
      }
    } finally {
      if (!signal?.aborted && seq === seqs.curator) {
        curatorLoading = false;
      }
    }
  }

  async function loadActiveTab(activeTab: MemoryTab, signal?: AbortSignal) {
    if (activeTab === "proposals") {
      await loadProposals(signal);
    } else if (activeTab === "context") {
      await loadContext(signal);
    } else if (activeTab === "history") {
      await loadHistory(signal);
    } else if (activeTab === "curator") {
      await loadCurator(signal);
    } else if (activeTab === "entries") {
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

    if (sr === "entries" || sr === "shortterm" || sr === "proposals" || sr === "context" || sr === "history" || sr === "curator") {
      tab = sr;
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
    const ac = new AbortController();
    const ext = ctx?.signal;
    const onAbort = () => ac.abort();

    if (ext) {
      if (ext.aborted) {
        return;
      }

      ext.addEventListener("abort", onAbort, { once: true });
    }

    void (async () => {
      await loadMeta(ac.signal);

      if (!ac.signal.aborted) {
        await loadActiveTab(activeTab, ac.signal);
      }
    })();

    return () => {
      ac.abort();
      ext?.removeEventListener("abort", onAbort);
    };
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
    { id: "entries", label: "Entries" },
    { id: "shortterm", label: `Short-Term (${pendingExtractions})` },
    { id: "proposals", label: `Proposals (${pendingCount})` },
    { id: "context", label: "Context Preview" },
    { id: "history", label: "Audit History" },
    { id: "curator", label: "Curator" },
  ]);

  const memoryTabHash = $derived<Record<MemoryTab, string>>({
    entries: hashPrefix,
    shortterm: `${hashPrefix}/shortterm`,
    proposals: `${hashPrefix}/proposals`,
    context: `${hashPrefix}/context`,
    history: `${hashPrefix}/history`,
    curator: `${hashPrefix}/curator`,
  });
</script>

{#if !embedded}
  <div class="mb-3">
    <h1 class="fn-heading m-0 text-[20px] font-bold">Unified Memory</h1>
    <p class="mt-0.5 mb-0 text-text-soft text-[13px]">Shared long-term memory, compaction queue, and transcript recall</p>
  </div>
{/if}

<MemoryControlStrip
  {policy}
  {activeCount}
  {suppressedCount}
  {pendingExtractions}
  pendingProposals={pendingCount}
  onPolicyChange={(next) => { policy = next; }}
  onNewMemory={() => openNewMemoryModal(scopes, refreshCurrentTab, scopeFilter || "global")}
  onRefresh={refreshCurrentTab}
/>

<SubTabs tabs={memoryTabs} active={tab} ariaLabel="Memory views" className="mb-4" onSelect={(id) => switchTab(id, memoryTabHash[id])} />

{#if tab === "entries"}
  <MemoryEntriesTab
    {scopes}
    {entries}
    {entriesLoading}
    {entriesError}
    bind:searchQ
    bind:scopeFilter
    bind:kindFilter
    bind:tierFilter
    bind:statusFilter
    onSearch={() => { syncPersisted(); void loadEntries(nextSignal("entries", ctx?.signal ?? appStore.currentSignal)); }}
    onRefresh={refreshCurrentTab}
  />
{:else if tab === "shortterm"}
  <MemoryShortTermTab onPendingChange={(n) => { pendingExtractions = n; }} onRefresh={refreshCurrentTab} />
{:else if tab === "proposals"}
  <MemoryProposalsTab
    {proposals}
    {proposalsLoading}
    {proposalsError}
    {propViewMode}
    bind:propStatus
    bind:selectedPropIds
    onViewModeChange={(next) => { propViewMode = next; syncPersisted(); void loadProposals(nextSignal("proposals", ctx?.signal ?? appStore.currentSignal)); }}
    onStatusChange={() => { selectedPropIds = []; syncPersisted(); void loadProposals(nextSignal("proposals", ctx?.signal ?? appStore.currentSignal)); }}
    onSelectionChange={(ids) => { selectedPropIds = ids; syncPersisted(); }}
    onRefresh={refreshCurrentTab}
  />
{:else if tab === "context"}
  <MemoryContextTab
    {repoChoices}
    bind:ctxMode
    bind:ctxChannel
    bind:ctxRepo
    bind:ctxDevice
    {ctxResult}
    {ctxLoading}
    onPreview={() => void loadContext(nextSignal("context", ctx?.signal ?? appStore.currentSignal))}
  />
{:else}
  <MemoryHistoryCuratorTab
    tab={tab === "curator" ? "curator" : "history"}
    {revisions}
    {historyLoading}
    {historyError}
    {curatorStatus}
    {curatorLoading}
    {curatorError}
    {curatorReports}
    onRefresh={refreshCurrentTab}
    onReloadCurator={() => loadCurator(nextSignal("curator", ctx?.signal ?? appStore.currentSignal))}
    onReportsChange={(reports) => { curatorReports = reports; syncPersisted(); }}
  />
{/if}
