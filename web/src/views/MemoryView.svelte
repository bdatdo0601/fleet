<script lang="ts">
  import { onDestroy, untrack } from "svelte";
  import Badge from "../components/Badge.svelte";
  import CopyButton from "../components/CopyButton.svelte";
  import Field from "../components/Field.svelte";
  import MemoryEntriesTab from "../components/memory/MemoryEntriesTab.svelte";
  import MemoryHistoryCuratorTab from "../components/memory/MemoryHistoryCuratorTab.svelte";
  import MemoryProposalsTab from "../components/memory/MemoryProposalsTab.svelte";
  import { openNewMemoryModal } from "../components/memory/NewMemoryModal.svelte";
  import Section from "../components/Section.svelte";
  import Card from "../components/ui/Card.svelte";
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
  import { reconcileKeyedArray, reconcileValue } from "../lib/reconcile";
  import { appStore } from "../lib/stores/app.svelte";
  import type { NavContext } from "../lib/types";
  import { CODE_PRE_CLS } from "../lib/uiClasses";

  interface Props {
    subRoute?: string;
    ctx?: NavContext;
    embedded?: boolean;
    hashPrefix?: string;
  }

  let { subRoute = "", ctx, embedded = false, hashPrefix = "#memory" }: Props = $props();

  let tab = $state<MemoryTab>(persistedMem.tab);
  let scopes = $state<string[]>(["global"]);
  let scopesLoadedOnce = $state(false);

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

  let scopesSeq = 0;
  let entriesSeq = 0;
  let proposalsSeq = 0;
  let contextSeq = 0;
  let historySeq = 0;
  let curatorSeq = 0;
  const manualCtrls = new Map<string, AbortController>();

  function nextManualSignal(key: string, base?: AbortSignal) {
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

  async function loadScopes(signal?: AbortSignal) {
    const seq = ++scopesSeq;

    try {
      const next = await fetchMemoryScopes(signal);

      if (signal?.aborted || seq !== scopesSeq) {
        return false;
      }

      scopes = reconcileValue(scopes, next);
      scopesLoadedOnce = true;

      return true;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted || seq !== scopesSeq) {
        return false;
      }

      if (scopes.length === 0) {
        scopes = ["global"];
      }

      if (scopesLoadedOnce) {
        appStore.toast(err instanceof Error ? err.message : "Failed to refresh scopes", "error");
      }

      return false;
    }
  }

  async function loadEntries(signal?: AbortSignal) {
    const seq = ++entriesSeq;
    entriesLoading = !entriesLoadedOnce;
    entriesError = "";

    try {
      const next = await fetchMemoryEntries(
        {
          q: searchQ,
          scope: scopeFilter,
          kind: kindFilter,
          tier: tierFilter,
          status: statusFilter,
          limit: persistedMem.limit,
        },
        signal
      );

      if (!signal?.aborted && seq === entriesSeq) {
        entries = reconcileKeyedArray(entries, next, (e) => `${e.scope}/${e.key}`);
        entriesError = "";
        entriesLoadedOnce = true;
      }
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted || seq !== entriesSeq) {
        return;
      }

      entriesError = err instanceof Error ? err.message : "Failed to load memories";
    } finally {
      if (!signal?.aborted && seq === entriesSeq) {
        entriesLoading = false;
      }
    }
  }

  async function loadProposals(signal?: AbortSignal) {
    const seq = ++proposalsSeq;
    proposalsLoading = !proposalsLoadedOnce;
    proposalsError = "";

    try {
      const next = await fetchMemoryProposals(propViewMode, propStatus, signal);

      if (signal?.aborted || seq !== proposalsSeq) {
        return;
      }

      proposals = reconcileKeyedArray(proposals, next, (p) => p.id);
      proposalsError = "";
      proposalsLoadedOnce = true;
      const validPending = new Set(next.filter((p) => p.status === "pending").map((p) => p.id));
      const nextSelected = selectedPropIds.filter((id) => validPending.has(id));

      if (nextSelected.length !== selectedPropIds.length) {
        selectedPropIds = nextSelected;
        syncPersisted();
      }
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted || seq !== proposalsSeq) {
        return;
      }

      proposalsError = err instanceof Error ? err.message : "Failed to load proposals";
    } finally {
      if (!signal?.aborted && seq === proposalsSeq) {
        proposalsLoading = false;
      }
    }
  }

  async function loadContext(signal?: AbortSignal, silent = false) {
    const seq = ++contextSeq;
    ctxRepo = ctxRepo.trim();
    ctxDevice = ctxDevice.trim();
    syncPersisted();

    if (!silent || ctxResult === null) {
      ctxLoading = true;
    }

    try {
      const res = await fetchMemoryContext(ctxRepo, ctxDevice, signal);

      if (!signal?.aborted && seq === contextSeq) {
        ctxResult = reconcileValue(ctxResult, res);
      }
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted || seq !== contextSeq) {
        return;
      }

      appStore.toast(err instanceof Error ? err.message : "Failed to preview context", "error");
    } finally {
      if (!signal?.aborted && seq === contextSeq) {
        ctxLoading = false;
      }
    }
  }

  async function loadHistory(signal?: AbortSignal) {
    const seq = ++historySeq;
    historyLoading = !historyLoadedOnce;
    historyError = "";

    try {
      const next = await fetchMemoryHistory(signal);

      if (!signal?.aborted && seq === historySeq) {
        revisions = reconcileKeyedArray(revisions, next, (r) => `${r.scope}/${r.key}:${r.revision}`);
        historyError = "";
        historyLoadedOnce = true;
      }
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted || seq !== historySeq) {
        return;
      }

      historyError = err instanceof Error ? err.message : "Failed to load history";
    } finally {
      if (!signal?.aborted && seq === historySeq) {
        historyLoading = false;
      }
    }
  }

  async function loadCurator(signal?: AbortSignal) {
    const seq = ++curatorSeq;
    curatorLoading = !curatorLoadedOnce;
    curatorError = "";

    try {
      const st = await fetchCuratorStatus(signal);

      if (!signal?.aborted && seq === curatorSeq) {
        curatorStatus = reconcileValue(curatorStatus, st);
        curatorError = "";
        curatorLoadedOnce = true;
      }
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted || seq !== curatorSeq) {
        return;
      }

      curatorError = err instanceof Error ? err.message : "Failed to load curator status";
    } finally {
      if (!signal?.aborted && seq === curatorSeq) {
        curatorLoading = false;
      }
    }
  }

  async function loadActiveTab(activeTab: MemoryTab, signal?: AbortSignal, silent = false) {
    switch (activeTab) {
      case "proposals":
        await loadProposals(signal);
        break;
      case "context":
        await loadContext(signal, silent);
        break;
      case "history":
        await loadHistory(signal);
        break;
      case "curator":
        await loadCurator(signal);
        break;
      default:
        await loadEntries(signal);
        break;
    }
  }

  async function refreshCurrentTab() {
    const signal = nextManualSignal("refresh", ctx?.signal ?? appStore.currentSignal);
    await loadScopes(signal);

    if (!signal.aborted) {
      await loadActiveTab(tab, signal, true);
    }
  }

  let lastScopesRefreshKey = "";
  let lastLoadedTab: MemoryTab | "" = "";

  $effect(() => {
    const sr = effectiveSubRoute;
    const _epoch = appStore.routeEpoch;
    void _epoch;
    const callerName = appStore.caller?.name;

    if (sr === "entries" || sr === "proposals" || sr === "context" || sr === "history" || sr === "curator") {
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

    const silent = lastLoadedTab === activeTab;
    lastLoadedTab = activeTab;

    void (async () => {
      if (lastScopesRefreshKey !== refreshKey) {
        const ok = await loadScopes(ac.signal);

        if (ac.signal.aborted) {
          return;
        }

        if (ok) {
          lastScopesRefreshKey = refreshKey;
        }
      }

      await loadActiveTab(activeTab, ac.signal, silent);
    })();

    return () => {
      ac.abort();
      externalSig?.removeEventListener("abort", onExternalAbort);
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

  function handlePropViewModeChange(next: "board" | "list") {
    propViewMode = next;
    syncPersisted();

    if (typeof localStorage !== "undefined") {
      localStorage.setItem("fleet_proposals_view", next);
    }

    void loadProposals(nextManualSignal("proposals", ctx?.signal ?? appStore.currentSignal));
  }

  const memoryTabs = $derived<Array<{ id: MemoryTab; label: string }>>([
    { id: "entries", label: "Entries" },
    { id: "proposals", label: `Proposals (${pendingCount})` },
    { id: "context", label: "Context Preview" },
    { id: "history", label: "Audit History" },
    { id: "curator", label: "Curator" },
  ]);

  const memoryTabHash = $derived<Record<MemoryTab, string>>({
    entries: hashPrefix,
    proposals: `${hashPrefix}/proposals`,
    context: `${hashPrefix}/context`,
    history: `${hashPrefix}/history`,
    curator: `${hashPrefix}/curator`,
  });

  const memSummary = $derived(
    ovMem
      ? `${ovMem.active ?? 0} active (${ovMem.always_count ?? 0} always, ${ovMem.searchable_count ?? 0} searchable) · ${ovMem.archived ?? 0} archived · ${ovMem.total_revisions ?? 0} revisions`
      : "Cross-harness memory store & curator"
  );
</script>

<div class={embedded ? "mb-3 flex flex-wrap items-center justify-between gap-2" : "flex flex-wrap items-center justify-between gap-x-[14px] gap-y-[10px] mb-4 max-md:items-start"}>
  <div>
    {#if !embedded}
      <h1 class="fn-heading m-0 text-[20px] font-bold">Shared Agent Memory</h1>
    {/if}
    <p class={embedded ? "m-0 text-[13px] text-text-soft" : "mt-0.5 mb-0 text-text-soft text-[13px]"}>
      {memSummary}
    </p>
  </div>
  <button
    type="button"
    class={embedded ? "btn btn-sm btn-primary max-md:w-full" : "btn btn-primary max-md:w-full"}
    onclick={() => openNewMemoryModal(scopes, refreshCurrentTab, scopeFilter || "global")}
  >
    + New Memory
  </button>
</div>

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
    bind:tierFilter
    bind:statusFilter
    onSearch={() => {
      syncPersisted();
      void loadEntries(nextManualSignal("entries", ctx?.signal ?? appStore.currentSignal));
    }}
    onRefresh={refreshCurrentTab}
  />
{:else if tab === "proposals"}
  <MemoryProposalsTab
    {proposals}
    {proposalsLoading}
    {proposalsError}
    {propViewMode}
    bind:propStatus
    bind:selectedPropIds
    onViewModeChange={handlePropViewModeChange}
    onStatusChange={() => {
      selectedPropIds = [];
      syncPersisted();
      void loadProposals(nextManualSignal("proposals", ctx?.signal ?? appStore.currentSignal));
    }}
    onSelectionChange={(ids) => {
      selectedPropIds = ids;
      syncPersisted();
    }}
    onRefresh={refreshCurrentTab}
  />
{:else if tab === "context"}
  <Section title="SessionStart Context Preview">
    <Card className="grid gap-3">
      <datalist id="ctx-repos">
        {#each repoChoices as r (r)}
          <option value={r}></option>
        {/each}
      </datalist>
      <div class="grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0">
        <Field label="Repo">
          {#snippet children(controlId)}
            <input id={controlId} type="text" list="ctx-repos" placeholder="repo slug (e.g. fleet)" bind:value={ctxRepo} />
          {/snippet}
        </Field>
        <Field label="Device">
          {#snippet children(controlId)}
            <input id={controlId} type="text" placeholder="device name" bind:value={ctxDevice} />
          {/snippet}
        </Field>
      </div>
      <div class="flex flex-wrap items-center justify-end gap-1.5">
        <button type="button" class="btn btn-primary" disabled={ctxLoading} onclick={() => void loadContext(nextManualSignal("context", ctx?.signal ?? appStore.currentSignal))}>
          Preview SessionStart Context
        </button>
      </div>
    </Card>

    <div class="mt-3">
      {#if ctxResult}
        <Card as="article">
          <div class="flex flex-wrap items-center justify-between gap-1.5 mb-2">
            <div class="flex flex-wrap items-center gap-1.5">
              <Badge text={`always: ${ctxResult.always_count}`} variant="info" />
              <Badge text={`searchable: ${ctxResult.searchable_count}`} variant="neutral" />
              <Badge
                text={`${ctxResult.rendered.length} / 3500 B`}
                variant={ctxResult.rendered.length > 3300 ? "warn" : "ok"}
              />
            </div>
            <CopyButton text={ctxResult.rendered} label="Copy Context" />
          </div>
          <div class="text-xs text-text-soft mb-2 font-mono">{`scopes: ${(ctxResult.scopes || []).join(", ")}`}</div>
          <pre class={CODE_PRE_CLS}>{ctxResult.rendered}</pre>
        </Card>
      {/if}
    </div>
  </Section>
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
    onReloadCurator={() => loadCurator(nextManualSignal("curator", ctx?.signal ?? appStore.currentSignal))}
    onReportsChange={(reports) => {
      curatorReports = reports;
      syncPersisted();
    }}
  />
{/if}
