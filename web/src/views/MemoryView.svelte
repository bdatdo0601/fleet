<script module lang="ts">
  import type { CuratorReport, MemoryTab } from "../lib/memory";

  interface PersistedMemState {
    tab: MemoryTab;
    propViewMode: "board" | "list";
    q: string;
    scope: string;
    kind: string;
    tier: string;
    status: string;
    limit: number;
    propStatus: string;
    selectedProps: Array<string | number>;
    ctxRepo: string;
    ctxDevice: string;
    curatorReports: CuratorReport[] | null;
  }

  const savedPropView =
    typeof localStorage !== "undefined" && localStorage.getItem("fleet_proposals_view") === "list"
      ? "list"
      : "board";

  const persistedMem: PersistedMemState = {
    tab: "entries",
    propViewMode: savedPropView,
    q: "",
    scope: "",
    kind: "",
    tier: "",
    status: "active",
    limit: 50,
    propStatus: "pending",
    selectedProps: [],
    ctxRepo: "",
    ctxDevice: "",
    curatorReports: null,
  };
</script>

<script lang="ts">
  import { untrack } from "svelte";
  import Badge from "../components/Badge.svelte";
  import CopyButton from "../components/CopyButton.svelte";
  import Field from "../components/Field.svelte";
  import KanbanBoard, { type KanbanColumn } from "../components/KanbanBoard.svelte";
  import { openMemoryDetailModal } from "../components/memory/MemoryDetailModal.svelte";
  import { openNewMemoryModal } from "../components/memory/NewMemoryModal.svelte";
  import Section from "../components/Section.svelte";
  import ViewToggle from "../components/ViewToggle.svelte";
  import { api, fetchPathsCatalog, relTime } from "../lib/api";
  import {
    bucketProposals,
    buildMemoryQuery,
    type CuratorStatus,
    curatorStateBadge,
    type MemoryContextResponse,
    type MemoryEntry,
    type MemoryProposal,
    type MemoryRevision,
    mergeMemoryScopes,
    proposalStatusVariant,
    proposalTargetLabel,
  } from "../lib/memory";
  import { appStore } from "../lib/stores/app.svelte";
  import type { NavContext } from "../lib/types";

  interface Props {
    subRoute?: string;
    ctx?: NavContext;
  }

  let { subRoute = "", ctx }: Props = $props();

  let tab = $state<MemoryTab>(persistedMem.tab);
  let scopes = $state<string[]>(["global"]);

  let searchQ = $state(persistedMem.q);
  let scopeFilter = $state(persistedMem.scope);
  let kindFilter = $state(persistedMem.kind);
  let tierFilter = $state(persistedMem.tier);
  let statusFilter = $state(persistedMem.status);
  let entries = $state<MemoryEntry[]>([]);
  let entriesLoading = $state(false);
  let entriesError = $state("");

  let propViewMode = $state<"board" | "list">(persistedMem.propViewMode);
  let propStatus = $state(persistedMem.propStatus);
  let proposals = $state<MemoryProposal[]>([]);
  let selectedPropIds = $state<Array<string | number>>(persistedMem.selectedProps);
  let proposalsLoading = $state(false);
  let proposalsError = $state("");

  let ctxRepo = $state(persistedMem.ctxRepo);
  let ctxDevice = $state(persistedMem.ctxDevice || appStore.caller?.name || "");
  let ctxResult = $state<MemoryContextResponse | null>(null);
  let ctxLoading = $state(false);

  let revisions = $state<MemoryRevision[]>([]);
  let historyLoading = $state(false);
  let historyError = $state("");

  let curatorStatus = $state<CuratorStatus | null>(null);
  let curatorLoading = $state(false);
  let curatorError = $state("");
  let curatorReports = $state<CuratorReport[] | null>(persistedMem.curatorReports);
  let runLimit = $state(20);
  let runDry = $state(false);
  let runIncludeAll = $state(false);
  let runningCurator = $state(false);

  let cfgProvider = $state("openrouter");
  let cfgModel = $state("");
  let cfgBaseUrl = $state("");
  let cfgApiKey = $state("");
  let cfgReviewGlobal = $state(false);
  let cfgDataColl = $state("deny");
  let cfgZdr = $state(false);
  let cfgKeepAlive = $state("");
  let cfgNumCtx = $state("");
  let cfgTest = $state(true);
  let savingCfg = $state(false);

  const effectiveSubRoute = $derived(subRoute || appStore.subRoute || "");
  const ovMem = $derived(appStore.overview?.memory ?? null);
  const pendingCount = $derived(Number(ovMem?.pending_proposals ?? 0));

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

  function navigateTo(hash: string) {
    if (ctx) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  async function loadScopes(signal?: AbortSignal) {
    try {
      const [res, cat] = await Promise.all([
        api<{ scopes?: string[] }>("GET", "/v1/memory/scopes", undefined, { signal }),
        fetchPathsCatalog("", { signal }),
      ]);

      if (signal?.aborted) {
        return;
      }

      scopes = mergeMemoryScopes(res.scopes || [], cat.repos || []);
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted) {
        return;
      }

      scopes = ["global"];
    }
  }

  async function loadEntries(signal?: AbortSignal) {
    entriesLoading = true;
    entriesError = "";

    const qs = buildMemoryQuery({
      q: searchQ,
      scope: scopeFilter,
      kind: kindFilter,
      tier: tierFilter,
      status: statusFilter,
      limit: persistedMem.limit,
    });

    try {
      const res = await api<{ memories?: MemoryEntry[] }>("GET", `/v1/memory?${qs}`, undefined, { signal });

      if (signal?.aborted) {
        return;
      }

      entries = res.memories || [];
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted) {
        return;
      }

      entriesError = err instanceof Error ? err.message : "Failed to load memories";
    } finally {
      if (!signal?.aborted) {
        entriesLoading = false;
      }
    }
  }

  async function loadProposals(signal?: AbortSignal) {
    proposalsLoading = true;
    proposalsError = "";
    const isBoard = propViewMode !== "list";

    const qs = isBoard
      ? "?limit=200"
      : propStatus
        ? `?status=${encodeURIComponent(propStatus)}&limit=200`
        : "?limit=200";

    try {
      const res = await api<{ proposals?: MemoryProposal[] }>("GET", `/v1/memory/proposals${qs}`, undefined, { signal });

      if (signal?.aborted) {
        return;
      }

      const next = res.proposals || [];
      proposals = next;
      const validPending = new Set(next.filter((p) => p.status === "pending").map((p) => p.id));
      selectedPropIds = selectedPropIds.filter((id) => validPending.has(id));
      syncPersisted();
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted) {
        return;
      }

      proposalsError = err instanceof Error ? err.message : "Failed to load proposals";
    } finally {
      if (!signal?.aborted) {
        proposalsLoading = false;
      }
    }
  }

  async function loadContext(signal?: AbortSignal) {
    ctxRepo = ctxRepo.trim();
    ctxDevice = ctxDevice.trim();
    syncPersisted();
    const q = new URLSearchParams();

    if (ctxRepo) {
      q.set("repo", ctxRepo);
    }

    if (ctxDevice) {
      q.set("device", ctxDevice);
    }

    ctxLoading = true;

    try {
      const res = await api<MemoryContextResponse>("GET", `/v1/memory/context?${q.toString()}`, undefined, { signal });

      if (signal?.aborted) {
        return;
      }

      ctxResult = res;
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted) {
        return;
      }

      appStore.toast(err instanceof Error ? err.message : "Failed to preview context", "error");
    } finally {
      if (!signal?.aborted) {
        ctxLoading = false;
      }
    }
  }

  async function loadHistory(signal?: AbortSignal) {
    historyLoading = true;
    historyError = "";

    try {
      const res = await api<{ revisions?: MemoryRevision[] }>("GET", "/v1/memory/history?limit=100", undefined, {
        signal,
      });

      if (signal?.aborted) {
        return;
      }

      revisions = res.revisions || [];
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted) {
        return;
      }

      historyError = err instanceof Error ? err.message : "Failed to load history";
    } finally {
      if (!signal?.aborted) {
        historyLoading = false;
      }
    }
  }

  function syncCuratorForm(st: CuratorStatus) {
    cfgProvider = st.provider || "openrouter";
    cfgModel = st.model || "";
    cfgBaseUrl = st.base_url || "";
    cfgApiKey = "";
    cfgReviewGlobal = Boolean(st.review_global);
    cfgDataColl = st.data_collection || "deny";
    cfgZdr = Boolean(st.zdr);
    cfgKeepAlive = st.keep_alive || "";
    cfgNumCtx = st.num_ctx ? String(st.num_ctx) : "";
    cfgTest = true;
  }

  async function loadCurator(signal?: AbortSignal) {
    curatorLoading = true;
    curatorError = "";

    try {
      const st = await api<CuratorStatus>("GET", "/v1/memory/curator", undefined, { signal });

      if (signal?.aborted) {
        return;
      }

      curatorStatus = st;
      syncCuratorForm(st);
    } catch (err) {
      if ((err instanceof Error && err.name === "AbortError") || signal?.aborted) {
        return;
      }

      curatorError = err instanceof Error ? err.message : "Failed to load curator status";
    } finally {
      if (!signal?.aborted) {
        curatorLoading = false;
      }
    }
  }

  async function refreshCurrentTab() {
    const signal = ctx?.signal ?? appStore.currentSignal;
    await loadScopes(signal);

    switch (tab) {
      case "proposals":
        await loadProposals(signal);
        break;
      case "context":
        await loadContext(signal);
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

  let lastScopesEpoch = -1;

  $effect(() => {
    const sr = effectiveSubRoute;
    const _epoch = appStore.routeEpoch;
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
    const epoch = appStore.routeEpoch;
    const ac = new AbortController();
    const activeSignal = ctx?.signal ?? ac.signal;
    void (async () => {
      if (lastScopesEpoch !== epoch) {
        lastScopesEpoch = epoch;
        await loadScopes(activeSignal);

        if (activeSignal.aborted) {
          return;
        }
      }

      switch (activeTab) {
        case "proposals":
          await loadProposals(activeSignal);
          break;
        case "context":
          await loadContext(activeSignal);
          break;
        case "history":
          await loadHistory(activeSignal);
          break;
        case "curator":
          await loadCurator(activeSignal);
          break;
        default:
          await loadEntries(activeSignal);
          break;
      }
    })();

    return () => {
      ac.abort();
    };
  });

  function switchTab(nextTab: MemoryTab, hash: string) {
    tab = nextTab;
    syncPersisted();
    navigateTo(hash);
  }

  type BatchProposalsBody =
    | { ids: (string | number)[]; decision: "approve" | "reject" }
    | { all_pending: boolean; decision: "approve" | "reject" };

  const pendingProps = $derived(proposals.filter((p) => p.status === "pending"));
  const proposalBuckets = $derived(bucketProposals(proposals));

  function isSelectedProp(id: string | number) {
    return selectedPropIds.includes(id);
  }

  function togglePropSelection(id: string | number, checked: boolean) {
    if (checked) {
      if (!selectedPropIds.includes(id)) {
        selectedPropIds = [...selectedPropIds, id];
      }
    } else {
      selectedPropIds = selectedPropIds.filter((x) => x !== id);
    }

    syncPersisted();
  }

  function selectAllPendingProps() {
    selectedPropIds = pendingProps.map((p) => p.id);
    syncPersisted();
  }

  async function runBatchProposals(body: BatchProposalsBody, label: string) {
    try {
      const res = await api<{ count: number }>("POST", "/v1/memory/proposals/batch", body);
      selectedPropIds = [];
      syncPersisted();
      appStore.toast(`${label}: ${res.count} proposal(s)`, "ok");
      await refreshCurrentTab();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Batch action failed", "error");
    }
  }

  async function resolveOneProposal(p: MemoryProposal, decision: "approve" | "reject") {
    try {
      await api("POST", "/v1/memory/proposals/resolve", { id: p.id, decision });
      selectedPropIds = selectedPropIds.filter((x) => x !== p.id);
      syncPersisted();
      appStore.toast(`Proposal #${p.id} ${decision}d`, "ok");
      await refreshCurrentTab();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to resolve proposal", "error");
    }
  }

  function handleApproveBatch() {
    if (selectedPropIds.length > 0) {
      void runBatchProposals({ ids: [...selectedPropIds], decision: "approve" }, "Approved");
    } else {
      void appStore
        .confirmDialog("Approve All Pending?", "Approve all pending proposals?", "Approve All", false)
        .then((ok) => {
          if (ok) {
            void runBatchProposals({ all_pending: true, decision: "approve" }, "Approved");
          }
        });
    }
  }

  function handleRejectBatch() {
    if (selectedPropIds.length > 0) {
      void runBatchProposals({ ids: [...selectedPropIds], decision: "reject" }, "Rejected");
    } else {
      void appStore
        .confirmDialog("Reject All Pending?", "Reject all pending proposals?", "Reject All", true)
        .then((ok) => {
          if (ok) {
            void runBatchProposals({ all_pending: true, decision: "reject" }, "Rejected");
          }
        });
    }
  }

  function handlePropViewModeChange(next: "board" | "list") {
    propViewMode = next;
    syncPersisted();

    if (typeof localStorage !== "undefined") {
      localStorage.setItem("fleet_proposals_view", next);
    }

    void loadProposals();
  }

  const proposalColumns = $derived.by(() =>
    [
      {
        id: "pending",
        title: "Pending Review",
        variant: "warn",
        items: proposalBuckets.pending,
        emptyText: "No pending proposals",
        headerActions: proposalBuckets.pending.length > 0 ? pendingBatchActions : undefined,
      },
      {
        id: "approved",
        title: "Approved",
        variant: "ok",
        items: proposalBuckets.approved,
        emptyText: "None approved",
      },
      {
        id: "rejected",
        title: "Rejected",
        variant: "danger",
        items: proposalBuckets.rejected,
        emptyText: "None rejected",
      },
    ] satisfies KanbanColumn<MemoryProposal>[],
  );

  const repoChoices = $derived(scopes.filter((s) => s.startsWith("repo:")).map((s) => s.slice(5)));

  async function revertFromHistory(r: MemoryRevision) {
    const ok = await appStore.confirmDialog(
      "Revert Memory?",
      `Restore ${r.scope}/${r.key} to r${r.revision}?`,
      "Revert",
      false,
    );

    if (!ok) {
      return;
    }

    try {
      await api("POST", "/v1/memory/revert", { scope: r.scope, key: r.key, revision: r.revision });
      appStore.toast(`Reverted ${r.scope}/${r.key} -> r${r.revision}`, "ok");
      await refreshCurrentTab();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to revert memory", "error");
    }
  }

  async function handleRunCurator() {
    runningCurator = true;

    try {
      const res = await api<{ reports?: CuratorReport[] }>("POST", "/v1/memory/curator/run", {
        limit: Number.parseInt(String(runLimit), 10) || 20,
        dry_run: runDry,
        include_all: runIncludeAll,
      });

      curatorReports = res.reports || [];
      syncPersisted();
      appStore.toast(`Curator ran on ${curatorReports.length} item(s)`, "ok");
      await loadCurator();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Curator run failed", "error");
    } finally {
      runningCurator = false;
    }
  }

  async function handleSaveCurator(ev: SubmitEvent) {
    ev.preventDefault();
    appStore.editing = true;
    const apiKey = cfgApiKey;
    cfgApiKey = "";
    savingCfg = true;

    try {
      await api("POST", "/v1/memory/curator", {
        enabled: true,
        provider: cfgProvider,
        model: cfgModel.trim(),
        base_url: cfgBaseUrl.trim(),
        api_key: apiKey,
        review_global: cfgReviewGlobal,
        data_collection: cfgDataColl,
        zdr: cfgZdr,
        keep_alive: cfgKeepAlive.trim(),
        num_ctx: Number.parseInt(cfgNumCtx, 10) || 0,
        test: cfgTest,
      });
      appStore.toast("Curator saved and enabled", "ok");
      appStore.editing = false;
      await loadCurator();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to save curator configuration", "error");
    } finally {
      savingCfg = false;
      appStore.editing = false;
    }
  }

  async function handleDisableCurator() {
    try {
      await api("POST", "/v1/memory/curator", { disable: true });
      appStore.toast("Curator disabled", "ok");
      await loadCurator();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to disable curator", "error");
    }
  }
</script>

{#snippet pendingBatchActions()}
  <div class="actions-row">
    <button
      type="button"
      class="btn btn-sm btn-primary"
      disabled={pendingProps.length === 0}
      onclick={handleApproveBatch}
    >
      {selectedPropIds.length > 0 ? `Approve (${selectedPropIds.length})` : "Approve All"}
    </button>
    <button
      type="button"
      class="btn btn-sm btn-danger"
      disabled={pendingProps.length === 0}
      onclick={handleRejectBatch}
    >
      {selectedPropIds.length > 0 ? `Reject (${selectedPropIds.length})` : "Reject All"}
    </button>
  </div>
{/snippet}

<header class="page-header">
  <div>
    <h1 class="page-title">Shared Agent Memory</h1>
    <p class="page-subtitle">
      {ovMem
        ? `${ovMem.active ?? 0} active (${ovMem.always_count ?? 0} always, ${ovMem.searchable_count ?? 0} searchable) · ${ovMem.archived ?? 0} archived · ${ovMem.total_revisions ?? 0} revisions`
        : "Cross-harness memory store & curator"}
    </p>
  </div>
  <button
    type="button"
    class="btn btn-primary"
    onclick={() => openNewMemoryModal(scopes, refreshCurrentTab, scopeFilter || "global")}
  >
    + New Memory
  </button>
</header>

<div class="sub-tabs" role="tablist" aria-label="Memory views">
  {#each [
    ["entries", "Entries", "#memory"],
    ["proposals", `Proposals (${pendingCount})`, "#memory/proposals"],
    ["context", "Context Preview", "#memory/context"],
    ["history", "Audit History", "#memory/history"],
    ["curator", "Curator", "#memory/curator"],
  ] as const as [id, label, hash]}
    <button
      type="button"
      role="tab"
      aria-selected={tab === id ? "true" : "false"}
      class={`sub-tab${tab === id ? " active" : ""}`}
      onclick={() => switchTab(id, hash)}
    >
      {label}
    </button>
  {/each}
</div>

{#if tab === "entries"}
  {#if entriesError}
    <div class="alert-banner alert-danger">{entriesError}</div>
  {:else}
    <Section title="Memory Entries" className="ui-section">
      <div>
        {#if scopes.length <= 6}
          <div class="chips-row mb-2">
            <button
              type="button"
              class={`chip${scopeFilter === "" ? " active" : ""}`}
              onclick={() => {
                scopeFilter = "";
                syncPersisted();
                void loadEntries();
              }}
            >
              All scopes
            </button>
            {#each scopes as sc (sc)}
              <button
                type="button"
                class={`chip${scopeFilter === sc ? " active" : ""}`}
                onclick={() => {
                  scopeFilter = sc;
                  syncPersisted();
                  void loadEntries();
                }}
              >
                {sc}
              </button>
            {/each}
          </div>
        {/if}

        <div class="toolbar">
          <input
            type="search"
            class="grow"
            aria-label="Search memories"
            placeholder="FTS5 search memories…"
            bind:value={searchQ}
            onkeydown={(ev) => {
              if (ev.key === "Enter") {
                syncPersisted();
                void loadEntries();
              }
            }}
          />
          <button
            type="button"
            class="btn btn-sm btn-primary"
            onclick={() => {
              syncPersisted();
              void loadEntries();
            }}
          >
            Search
          </button>

          {#if scopes.length > 6}
            <select
              aria-label="Filter by scope"
              bind:value={scopeFilter}
              onchange={() => {
                syncPersisted();
                void loadEntries();
              }}
            >
              <option value="">All scopes</option>
              {#each scopes as sc (sc)}
                <option value={sc}>{sc}</option>
              {/each}
            </select>
          {/if}

          <select
            aria-label="Filter by kind"
            bind:value={kindFilter}
            onchange={() => {
              syncPersisted();
              void loadEntries();
            }}
          >
            <option value="">All kinds</option>
            {#each ["preference", "feedback", "project", "reference"] as k (k)}
              <option value={k}>{k}</option>
            {/each}
          </select>

          <select
            aria-label="Filter by tier"
            bind:value={tierFilter}
            onchange={() => {
              syncPersisted();
              void loadEntries();
            }}
          >
            <option value="">All tiers</option>
            {#each ["always", "searchable"] as t (t)}
              <option value={t}>{t}</option>
            {/each}
          </select>

          <select
            aria-label="Filter by status"
            bind:value={statusFilter}
            onchange={() => {
              syncPersisted();
              void loadEntries();
            }}
          >
            <option value="active">active</option>
            <option value="all">all statuses</option>
            <option value="archived">archived</option>
            <option value="superseded">superseded</option>
          </select>
        </div>
      </div>

      {#if entriesLoading && entries.length === 0}
        <div class="loading-box">Loading memory entries…</div>
      {:else if entries.length === 0}
        <div class="empty-state">No memory entries match the current filter.</div>
      {:else}
        <div class="table-wrap">
          <table class="responsive-table">
            <thead>
              <tr>
                <th>Memory</th>
                <th>Tags</th>
                <th>Summary</th>
                <th>Updated</th>
              </tr>
            </thead>
            <tbody>
              {#each entries as it (`${it.scope}/${it.key}`)}
                <tr
                  class="row-clickable"
                  tabindex="0"
                  onclick={() => void openMemoryDetailModal(it.scope, it.key, refreshCurrentTab)}
                  onkeydown={(ev) => {
                    if (ev.key === "Enter" || ev.key === " ") {
                      ev.preventDefault();
                      void openMemoryDetailModal(it.scope, it.key, refreshCurrentTab);
                    }
                  }}
                >
                  <td data-label="Memory" class="cell-primary">
                    <div class="mono small muted">{it.scope}</div>
                    <strong class="mono">{it.key}</strong>
                  </td>
                  <td data-label="Tags">
                    <div class="actions-row">
                      <Badge text={it.kind} variant="neutral" />
                      <Badge text={it.tier} variant={it.tier === "always" ? "info" : "neutral"} />
                      {#if it.status !== "active"}
                        <Badge text={it.status} variant="warn" />
                      {/if}
                      {#if it.locked}
                        <Badge text="locked" variant="info" />
                      {/if}
                    </div>
                  </td>
                  <td data-label="Summary" class="small">{it.summary}</td>
                  <td data-label="Updated">
                    <div>{relTime(it.updated_at)}</div>
                    <div class="small muted">{`${it.source} r${it.revision}`}</div>
                  </td>
                </tr>
              {/each}
            </tbody>
          </table>
        </div>
      {/if}
    </Section>
  {/if}
{:else if tab === "proposals"}
  {#if proposalsError}
    <div class="alert-banner alert-danger">{proposalsError}</div>
  {:else if propViewMode !== "list"}
    <Section title="Curator Proposals" className="ui-section">
      {#snippet actions()}
        <div class="actions-row">
          <ViewToggle mode={propViewMode} onChange={handlePropViewModeChange} />
        </div>
      {/snippet}

      {#if proposalsLoading && proposals.length === 0}
        <div class="loading-box">Loading proposals…</div>
      {:else}
        <KanbanBoard columns={proposalColumns}>
          {#snippet card(p, col)}
            {#if col.id === "pending"}
              <article class="kanban-card">
                <div class="kanban-card-head">
                  <label class="checkbox-row">
                    <input
                      type="checkbox"
                      aria-label={`Select proposal #${p.id}`}
                      checked={isSelectedProp(p.id)}
                      onchange={(ev) => togglePropSelection(p.id, ev.currentTarget.checked)}
                    />
                    <strong class="mono small">{proposalTargetLabel(p)}</strong>
                  </label>
                  <Badge text={p.action || "upsert"} variant="info" />
                </div>
                <div class="small">{p.summary || ""}</div>
                {#if p.reason}
                  <div class="small muted">{`Reason: ${p.reason}`}</div>
                {/if}
                <details class="details-box mt-1">
                  <summary>Proposed Body</summary>
                  <pre class="code-block mt-2">{p.body || ""}</pre>
                </details>
                <div class="kanban-card-foot">
                  <div class="actions-row">
                    <Badge text={p.tier || "searchable"} variant="neutral" />
                    <span class="small muted">{relTime(p.created_at)}</span>
                  </div>
                  <div class="actions-row">
                    <button
                      type="button"
                      class="btn btn-sm btn-danger"
                      onclick={() => void resolveOneProposal(p, "reject")}
                    >
                      Reject
                    </button>
                    <button
                      type="button"
                      class="btn btn-sm btn-primary"
                      onclick={() => void resolveOneProposal(p, "approve")}
                    >
                      Approve
                    </button>
                  </div>
                </div>
              </article>
            {:else}
              <article class="kanban-card">
                <div class="kanban-card-head">
                  <strong class="mono small">{proposalTargetLabel(p)}</strong>
                  <Badge text={p.action || "upsert"} variant="info" />
                </div>
                <div class="small muted kanban-card-summary">{p.summary || p.reason || "-"}</div>
                <div class="kanban-card-foot">
                  <Badge text={p.tier || "searchable"} variant="neutral" />
                  <span class="small muted">{relTime(p.created_at)}</span>
                </div>
              </article>
            {/if}
          {/snippet}
        </KanbanBoard>
      {/if}
    </Section>
  {:else}
    <Section title="Curator Proposals" className="ui-section">
      <div class="toolbar">
        <ViewToggle mode={propViewMode} onChange={handlePropViewModeChange} />
        <select
          aria-label="Proposal status filter"
          bind:value={propStatus}
          onchange={() => {
            selectedPropIds = [];
            syncPersisted();
            void loadProposals();
          }}
        >
          <option value="pending">pending</option>
          <option value="">all</option>
          <option value="approved">approved</option>
          <option value="rejected">rejected</option>
        </select>
        <button
          type="button"
          class="btn btn-sm"
          disabled={pendingProps.length === 0}
          onclick={selectAllPendingProps}
        >
          Select All Pending
        </button>
        <div class="toolbar-spacer"></div>
        {@render pendingBatchActions()}
      </div>

      <div>
        {#if proposalsLoading && proposals.length === 0}
          <div class="loading-box">Loading proposals…</div>
        {:else if proposals.length === 0}
          <div class="empty-state">No proposals found.</div>
        {:else}
          {#each proposals as p (p.id)}
            {@const isPending = p.status === "pending"}
            <article class="card mb-2">
              <div class="actions-row flex-between mb-2">
                <div class="actions-row">
                  {#if isPending}
                    <input
                      type="checkbox"
                      aria-label={`Select proposal #${p.id}`}
                      checked={isSelectedProp(p.id)}
                      onchange={(ev) => togglePropSelection(p.id, ev.currentTarget.checked)}
                    />
                  {/if}
                  <strong class="mono">{proposalTargetLabel(p)}</strong>
                  <Badge text={p.action || "upsert"} variant="info" />
                  <Badge text={p.tier || "searchable"} variant="neutral" />
                  <Badge text={p.status || "pending"} variant={proposalStatusVariant(p.status)} />
                </div>
                <span class="small muted">{`${p.model || "curator"} · ${relTime(p.created_at)}`}</span>
              </div>
              <div class="small mb-2">{p.summary || ""}</div>
              <div class="small muted mb-2">{`Reason: ${p.reason || ""}`}</div>
              <details class="details-box mt-1">
                <summary>Proposed Body</summary>
                <pre class="code-block mt-2">{p.body || ""}</pre>
              </details>
              {#if isPending}
                <div class="actions-row flex-end mt-2">
                  <button
                    type="button"
                    class="btn btn-sm btn-danger"
                    onclick={() => void resolveOneProposal(p, "reject")}
                  >
                    Reject
                  </button>
                  <button
                    type="button"
                    class="btn btn-sm btn-primary"
                    onclick={() => void resolveOneProposal(p, "approve")}
                  >
                    Approve
                  </button>
                </div>
              {/if}
            </article>
          {/each}
        {/if}
      </div>
    </Section>
  {/if}
{:else if tab === "context"}
  <Section title="SessionStart Context Preview" className="ui-section">
    <div class="card form-grid">
      <datalist id="ctx-repos">
        {#each repoChoices as r (r)}
          <option value={r}></option>
        {/each}
      </datalist>
      <div class="form-row-2">
        <Field label="Repo">
          {#snippet children(controlId)}
            <input
              id={controlId}
              type="text"
              list="ctx-repos"
              placeholder="repo slug (e.g. fleet)"
              bind:value={ctxRepo}
            />
          {/snippet}
        </Field>
        <Field label="Device">
          {#snippet children(controlId)}
            <input id={controlId} type="text" placeholder="device name" bind:value={ctxDevice} />
          {/snippet}
        </Field>
      </div>
      <div class="actions-row flex-end">
        <button
          type="button"
          class="btn btn-primary"
          disabled={ctxLoading}
          onclick={() => void loadContext()}
        >
          Preview SessionStart Context
        </button>
      </div>
    </div>

    <div class="mt-3">
      {#if ctxResult}
        <article class="card">
          <div class="actions-row flex-between mb-2">
            <div class="actions-row">
              <Badge text={`always: ${ctxResult.always_count}`} variant="info" />
              <Badge text={`searchable: ${ctxResult.searchable_count}`} variant="neutral" />
              <Badge
                text={`${ctxResult.rendered.length} / 3500 B`}
                variant={ctxResult.rendered.length > 3300 ? "warn" : "ok"}
              />
            </div>
            <CopyButton text={ctxResult.rendered} label="Copy Context" />
          </div>
          <div class="small muted mb-2 mono">{`scopes: ${(ctxResult.scopes || []).join(", ")}`}</div>
          <pre class="code-block">{ctxResult.rendered}</pre>
        </article>
      {/if}
    </div>
  </Section>
{:else if tab === "history"}
  {#if historyError}
    <div class="alert-banner alert-danger">{historyError}</div>
  {:else if historyLoading && revisions.length === 0}
    <div class="loading-box">Loading audit history…</div>
  {:else if revisions.length === 0}
    <Section title="Audit History" className="ui-section">
      <div class="empty-state">No memory revisions recorded yet.</div>
    </Section>
  {:else}
    <Section title="Audit History" className="ui-section">
      <div class="form-grid">
        {#each revisions as r (`${r.scope}/${r.key}:${r.revision}`)}
          <details class="details-box m-0">
            <summary class="history-summary">
              <span class="mono">{`${r.scope}/${r.key} r${r.revision}`}</span>
              {" "}
              <Badge text={r.status} variant={r.status === "active" ? "ok" : "warn"} />
              {" "}
              <span class="small muted">
                {`${r.source} · ${r.device || "-"} · ${relTime(r.created_at)} · ${r.reason}`}
              </span>
            </summary>
            <div class="mt-2 form-grid">
              <div class="small muted">{r.summary}</div>
              <pre class="code-block">{r.body}</pre>
              <div class="actions-row flex-end">
                <button
                  type="button"
                  class="btn btn-sm"
                  onclick={() => void openMemoryDetailModal(r.scope, r.key, refreshCurrentTab)}
                >
                  Inspect Current
                </button>
                <button
                  type="button"
                  class="btn btn-sm btn-primary"
                  onclick={() => void revertFromHistory(r)}
                >
                  {`Revert to r${r.revision}`}
                </button>
              </div>
            </div>
          </details>
        {/each}
      </div>
    </Section>
  {/if}
{:else if tab === "curator"}
  {#if curatorLoading && !curatorStatus}
    <div class="loading-box">Loading curator status…</div>
  {:else if curatorError}
    <div class="alert-banner alert-danger">{curatorError}</div>
  {:else if curatorStatus}
    {@const curBadge = curatorStateBadge(curatorStatus)}
    {#if !appStore.isAdmin}
      <Section title="Curator" className="ui-section">
        <article class="card">
          <div class="card-header">
            <h3 class="card-title">Status &amp; Manual Run</h3>
            <Badge text={curBadge.label} variant={curBadge.variant} />
          </div>
          <div class="small muted mb-2">
            {`${curatorStatus.pending_jobs ?? 0} pending · ${curatorStatus.failed_jobs ?? 0} failed · ${curatorStatus.pending_proposals ?? 0} proposals · ${curatorStatus.processed_count ?? 0} processed · Last run: ${curatorStatus.last_run_at ? relTime(curatorStatus.last_run_at) : "never"}`}
          </div>
          {#if curatorStatus.last_error}
            <div class="alert-banner alert-danger mb-2">{`Last error: ${curatorStatus.last_error}`}</div>
          {/if}
          <div class="small muted">
            {`${curatorStatus.provider || "-"} · ${curatorStatus.model || "-"} · ${curatorStatus.review_global ? "Review queue (opt-in)" : "Auto-apply (opt-out)"} — Only admin devices can configure or manually trigger the curator.`}
          </div>
        </article>
      </Section>
    {:else}
      <Section title="Curator Runtime" className="ui-section">
        <article class="card">
          <div class="card-header">
            <h3 class="card-title">Status &amp; Manual Run</h3>
            <Badge text={curBadge.label} variant={curBadge.variant} />
          </div>
          <div class="small muted mb-2">
            {`${curatorStatus.pending_jobs ?? 0} pending · ${curatorStatus.failed_jobs ?? 0} failed · ${curatorStatus.pending_proposals ?? 0} proposals · ${curatorStatus.processed_count ?? 0} processed · Last run: ${curatorStatus.last_run_at ? relTime(curatorStatus.last_run_at) : "never"}`}
          </div>
          {#if curatorStatus.last_error}
            <div class="alert-banner alert-danger mb-2">{`Last error: ${curatorStatus.last_error}`}</div>
          {/if}

          <div class="toolbar m-0">
            <Field label="Batch Limit">
              {#snippet children(controlId)}
                <input
                  id={controlId}
                  type="number"
                  min={1}
                  max={200}
                  class="max-w-sm"
                  bind:value={runLimit}
                />
              {/snippet}
            </Field>
            <label class="checkbox-row">
              <input type="checkbox" bind:checked={runDry} />
              Dry run
            </label>
            <label class="checkbox-row">
              <input type="checkbox" bind:checked={runIncludeAll} />
              Include all active
            </label>
            <button
              type="button"
              class="btn btn-primary"
              disabled={runningCurator}
              onclick={() => void handleRunCurator()}
            >
              Run Curator Now
            </button>
          </div>

          {#if curatorReports !== null}
            <div class="mt-2">
              {#if curatorReports.length === 0}
                <div class="muted small">No pending curation jobs processed.</div>
              {:else}
                <div class="table-wrap">
                  <table class="responsive-table">
                    <thead>
                      <tr>
                        <th>Memory</th>
                        <th>Action</th>
                        <th>Target</th>
                        <th>Applied</th>
                        <th>Reason / Error</th>
                      </tr>
                    </thead>
                    <tbody>
                      {#each curatorReports as r}
                        <tr>
                          <td data-label="Memory" class="mono small cell-primary">
                            {`${r.memory_scope}/${r.memory_key}`}
                          </td>
                          <td data-label="Action">
                            <Badge
                              text={r.action}
                              variant={r.error ? "danger" : r.applied ? "ok" : "info"}
                            />
                          </td>
                          <td data-label="Target" class="mono small">
                            {r.target_key ? `${r.target_scope || r.memory_scope}/${r.target_key}` : "-"}
                          </td>
                          <td data-label="Applied">
                            {r.applied ? "yes" : r.queued_proposal_id ? `#${r.queued_proposal_id}` : "no"}
                          </td>
                          <td data-label="Reason / Error" class="small">{r.error || r.reason || "-"}</td>
                        </tr>
                      {/each}
                    </tbody>
                  </table>
                </div>
              {/if}
            </div>
          {/if}
        </article>
      </Section>

      <Section title="Curator Configuration" className="ui-section">
        <form class="card form-grid" onsubmit={handleSaveCurator}>
          <div class="form-row-2">
            <Field label="Provider">
              {#snippet children(controlId)}
                <select id={controlId} bind:value={cfgProvider}>
                  {#each ["openrouter", "openai", "ollama", "custom"] as p (p)}
                    <option value={p}>{p}</option>
                  {/each}
                </select>
              {/snippet}
            </Field>
            <Field label="Model">
              {#snippet children(controlId)}
                <input id={controlId} type="text" bind:value={cfgModel} />
              {/snippet}
            </Field>
          </div>

          <div class="form-row-2">
            <Field label="Base URL">
              {#snippet children(controlId)}
                <input id={controlId} type="text" bind:value={cfgBaseUrl} />
              {/snippet}
            </Field>
            <Field label="API Key">
              {#snippet children(controlId)}
                <input
                  id={controlId}
                  type="password"
                  autocomplete="off"
                  placeholder={curatorStatus?.api_key_hint
                    ? `Leave blank to keep ${curatorStatus.api_key_hint}`
                    : "API key (optional for Ollama)"}
                  bind:value={cfgApiKey}
                />
              {/snippet}
            </Field>
          </div>

          <div class="form-row-2">
            <Field label="OpenRouter Data Collection">
              {#snippet children(controlId)}
                <select id={controlId} bind:value={cfgDataColl}>
                  <option value="deny">deny</option>
                  <option value="allow">allow</option>
                </select>
              {/snippet}
            </Field>
            <Field label="Ollama Keep Alive">
              {#snippet children(controlId)}
                <input id={controlId} type="text" placeholder="e.g. 2m" bind:value={cfgKeepAlive} />
              {/snippet}
            </Field>
          </div>

          <Field label="Ollama Num Ctx">
            {#snippet children(controlId)}
              <input id={controlId} type="number" placeholder="e.g. 8192" bind:value={cfgNumCtx} />
            {/snippet}
          </Field>

          <div class="actions-row">
            <label class="checkbox-row">
              <input type="checkbox" bind:checked={cfgReviewGlobal} />
              Stage global promotions for manual review
            </label>
            <label class="checkbox-row">
              <input type="checkbox" bind:checked={cfgZdr} />
              OpenRouter ZDR
            </label>
            <label class="checkbox-row">
              <input type="checkbox" bind:checked={cfgTest} />
              Test connection before saving
            </label>
          </div>

          <div class="actions-row flex-between">
            <button
              type="button"
              class="btn btn-danger"
              disabled={!curatorStatus.enabled}
              onclick={() => void handleDisableCurator()}
            >
              Disable Curator
            </button>
            <button type="submit" class="btn btn-primary" disabled={savingCfg}>
              Save &amp; Enable Curator
            </button>
          </div>
        </form>
      </Section>
    {/if}
  {/if}
{/if}
