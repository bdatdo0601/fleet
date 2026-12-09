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
    chipActive:
      "px-3 py-[5px] rounded-full border text-xs font-medium cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-150 bg-accent border-accent text-accent-fg shadow-btn",
    chipInactive:
      "px-3 py-[5px] rounded-full border text-xs font-medium cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-150 border-border-subtle bg-surface text-text-muted hover:bg-surface-alt hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))] hover:text-text",
    subTabActive:
      "inline-flex items-center gap-1.5 px-3 py-1.5 rounded-[8px] border cursor-pointer font-[inherit] transition-colors duration-150 max-md:flex-none max-md:whitespace-nowrap bg-accent-soft text-accent-text border-accent/28 font-semibold",
    subTabInactive:
      "inline-flex items-center gap-1.5 px-3 py-1.5 rounded-[8px] border cursor-pointer font-[inherit] transition-colors duration-150 max-md:flex-none max-md:whitespace-nowrap border-transparent bg-transparent text-text-muted font-medium hover:bg-surface-alt hover:text-text",
    card: "bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3",
    codeBlock:
      "font-mono text-xs leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-2.5 whitespace-pre-wrap wrap-anywhere break-words overflow-x-auto min-w-0 max-w-full m-0",
    emptyState:
      "px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]",
    alertDanger:
      "flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-current/24 text-[13px] bg-danger-bg text-danger-text",
    toolbarSelect: "max-md:flex-[1_1_calc(50%-4px)] max-md:min-w-0",
    checkbox: "w-[17px] h-[17px] flex-none accent-accent cursor-pointer",
    formRow2:
      "grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0",
  };
</script>

{#snippet pendingBatchActions()}
  <div class="flex flex-wrap items-center gap-1.5">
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

<header class="flex flex-wrap items-center justify-between gap-x-[14px] gap-y-[10px] mb-4 max-md:items-start">
  <div>
    <h1 class="m-0 text-[20px] font-bold tracking-[-0.02em]">Shared Agent Memory</h1>
    <p class="mt-0.5 mb-0 text-text-soft text-[13px]">
      {ovMem
        ? `${ovMem.active ?? 0} active (${ovMem.always_count ?? 0} always, ${ovMem.searchable_count ?? 0} searchable) · ${ovMem.archived ?? 0} archived · ${ovMem.total_revisions ?? 0} revisions`
        : "Cross-harness memory store & curator"}
    </p>
  </div>
  <button
    type="button"
    class="btn btn-primary max-md:w-full"
    onclick={() => openNewMemoryModal(scopes, refreshCurrentTab, scopeFilter || "global")}
  >
    + New Memory
  </button>
</header>

<div
  class="flex flex-wrap gap-1.5 mb-4 border-b border-border-subtle pb-2 max-md:flex-nowrap max-md:overflow-x-auto max-md:gap-1 max-md:[scrollbar-width:none] max-md:[&::-webkit-scrollbar]:hidden"
  role="tablist"
  aria-label="Memory views"
>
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
      class={tab === id ? cls.subTabActive : cls.subTabInactive}
      onclick={() => switchTab(id, hash)}
    >
      {label}
    </button>
  {/each}
</div>

{#if tab === "entries"}
  {#if entriesError}
    <div class={cls.alertDanger}>{entriesError}</div>
  {:else}
    <Section title="Memory Entries">
      <div>
        {#if scopes.length <= 6}
          <div class="flex flex-wrap gap-1.5 items-center mb-2">
            <button
              type="button"
              class={scopeFilter === "" ? cls.chipActive : cls.chipInactive}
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
                class={scopeFilter === sc ? cls.chipActive : cls.chipInactive}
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

        <div class="flex flex-wrap items-center gap-2 mb-3">
          <input
            type="search"
            class="flex-[1_1_200px] min-w-0 max-md:flex-[1_1_100%]"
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
              class={cls.toolbarSelect}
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
            class={cls.toolbarSelect}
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
            class={cls.toolbarSelect}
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
            class={cls.toolbarSelect}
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
        <div class={cls.emptyState}>Loading memory entries…</div>
      {:else if entries.length === 0}
        <div class={cls.emptyState}>No memory entries match the current filter.</div>
      {:else}
        <div class={cls.tableWrap}>
          <table class={cls.table}>
            <thead class={cls.thead}>
              <tr>
                <th class={cls.th}>Memory</th>
                <th class={cls.th}>Tags</th>
                <th class={cls.th}>Summary</th>
                <th class={cls.th}>Updated</th>
              </tr>
            </thead>
            <tbody class={cls.tbody}>
              {#each entries as it (`${it.scope}/${it.key}`)}
                <tr
                  class={cls.trClickable}
                  tabindex="0"
                  onclick={() => void openMemoryDetailModal(it.scope, it.key, refreshCurrentTab)}
                  onkeydown={(ev) => {
                    if (ev.key === "Enter" || ev.key === " ") {
                      ev.preventDefault();
                      void openMemoryDetailModal(it.scope, it.key, refreshCurrentTab);
                    }
                  }}
                >
                  <td data-label="Memory" class={cls.tdPrimary}>
                    <div class="font-mono text-xs text-text-soft">{it.scope}</div>
                    <strong class="font-mono text-xs">{it.key}</strong>
                  </td>
                  <td data-label="Tags" class={cls.td}>
                    <div class="flex flex-wrap items-center gap-1.5 max-md:justify-end">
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
                  <td data-label="Summary" class={`${cls.td} text-xs`}>{it.summary}</td>
                  <td data-label="Updated" class={cls.td}>
                    <div>{relTime(it.updated_at)}</div>
                    <div class="text-xs text-text-soft">{`${it.source} r${it.revision}`}</div>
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
    <div class={cls.alertDanger}>{proposalsError}</div>
  {:else if propViewMode !== "list"}
    <Section title="Curator Proposals">
      {#snippet actions()}
        <div class="flex flex-wrap items-center gap-1.5">
          <ViewToggle mode={propViewMode} onChange={handlePropViewModeChange} />
        </div>
      {/snippet}

      {#if proposalsLoading && proposals.length === 0}
        <div class={cls.emptyState}>Loading proposals…</div>
      {:else}
        <KanbanBoard columns={proposalColumns}>
          {#snippet card(p, col)}
            {#if col.id === "pending"}
              <article
                class="flex flex-col gap-1.5 px-3 py-[11px] rounded-[10px] border border-border-subtle bg-surface shadow-btn min-w-0 transition-[border-color,box-shadow,transform] duration-150 hover:border-border-strong"
              >
                <div class="flex items-start justify-between gap-2 min-w-0">
                  <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
                    <input
                      type="checkbox"
                      class={cls.checkbox}
                      aria-label={`Select proposal #${p.id}`}
                      checked={isSelectedProp(p.id)}
                      onchange={(ev) => togglePropSelection(p.id, ev.currentTarget.checked)}
                    />
                    <strong class="font-mono text-xs">{proposalTargetLabel(p)}</strong>
                  </label>
                  <Badge text={p.action || "upsert"} variant="info" />
                </div>
                <div class="text-xs">{p.summary || ""}</div>
                {#if p.reason}
                  <div class="text-xs text-text-soft">{`Reason: ${p.reason}`}</div>
                {/if}
                <details class="border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 mt-1">
                  <summary class="cursor-pointer font-semibold text-[13px] text-text">Proposed Body</summary>
                  <pre class={`${cls.codeBlock} mt-2`}>{p.body || ""}</pre>
                </details>
                <div class="flex flex-wrap items-center justify-between gap-1.5 pt-1 border-t border-border mt-0.5">
                  <div class="flex flex-wrap items-center gap-1.5">
                    <Badge text={p.tier || "searchable"} variant="neutral" />
                    <span class="text-xs text-text-soft">{relTime(p.created_at)}</span>
                  </div>
                  <div class="flex flex-wrap items-center gap-1.5">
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
              <article
                class="flex flex-col gap-1.5 px-3 py-[11px] rounded-[10px] border border-border-subtle bg-surface shadow-btn min-w-0 transition-[border-color,box-shadow,transform] duration-150 hover:border-border-strong"
              >
                <div class="flex items-start justify-between gap-2 min-w-0">
                  <strong class="font-mono text-xs">{proposalTargetLabel(p)}</strong>
                  <Badge text={p.action || "upsert"} variant="info" />
                </div>
                <div class="text-xs text-text-muted line-clamp-2 wrap-anywhere">{p.summary || p.reason || "-"}</div>
                <div class="flex flex-wrap items-center justify-between gap-1.5 pt-1 border-t border-border mt-0.5">
                  <Badge text={p.tier || "searchable"} variant="neutral" />
                  <span class="text-xs text-text-soft">{relTime(p.created_at)}</span>
                </div>
              </article>
            {/if}
          {/snippet}
        </KanbanBoard>
      {/if}
    </Section>
  {:else}
    <Section title="Curator Proposals">
      <div class="flex flex-wrap items-center gap-2 mb-3">
        <ViewToggle mode={propViewMode} onChange={handlePropViewModeChange} />
        <select
          class={cls.toolbarSelect}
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
        <div class="flex-1"></div>
        {@render pendingBatchActions()}
      </div>

      <div>
        {#if proposalsLoading && proposals.length === 0}
          <div class={cls.emptyState}>Loading proposals…</div>
        {:else if proposals.length === 0}
          <div class={cls.emptyState}>No proposals found.</div>
        {:else}
          {#each proposals as p (p.id)}
            {@const isPending = p.status === "pending"}
            <article class={`${cls.card} mb-2`}>
              <div class="flex flex-wrap items-center justify-between gap-1.5 mb-2">
                <div class="flex flex-wrap items-center gap-1.5">
                  {#if isPending}
                    <input
                      type="checkbox"
                      class={cls.checkbox}
                      aria-label={`Select proposal #${p.id}`}
                      checked={isSelectedProp(p.id)}
                      onchange={(ev) => togglePropSelection(p.id, ev.currentTarget.checked)}
                    />
                  {/if}
                  <strong class="font-mono text-xs">{proposalTargetLabel(p)}</strong>
                  <Badge text={p.action || "upsert"} variant="info" />
                  <Badge text={p.tier || "searchable"} variant="neutral" />
                  <Badge text={p.status || "pending"} variant={proposalStatusVariant(p.status)} />
                </div>
                <span class="text-xs text-text-soft">{`${p.model || "curator"} · ${relTime(p.created_at)}`}</span>
              </div>
              <div class="text-xs mb-2">{p.summary || ""}</div>
              <div class="text-xs text-text-soft mb-2">{`Reason: ${p.reason || ""}`}</div>
              <details class="border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 mt-1">
                <summary class="cursor-pointer font-semibold text-[13px] text-text">Proposed Body</summary>
                <pre class={`${cls.codeBlock} mt-2`}>{p.body || ""}</pre>
              </details>
              {#if isPending}
                <div class="flex flex-wrap items-center justify-end gap-1.5 mt-2">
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
  <Section title="SessionStart Context Preview">
    <div class={`${cls.card} grid gap-3`}>
      <datalist id="ctx-repos">
        {#each repoChoices as r (r)}
          <option value={r}></option>
        {/each}
      </datalist>
      <div class={cls.formRow2}>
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
      <div class="flex flex-wrap items-center justify-end gap-1.5">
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
        <article class={cls.card}>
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
          <pre class={cls.codeBlock}>{ctxResult.rendered}</pre>
        </article>
      {/if}
    </div>
  </Section>
{:else if tab === "history"}
  {#if historyError}
    <div class={cls.alertDanger}>{historyError}</div>
  {:else if historyLoading && revisions.length === 0}
    <div class={cls.emptyState}>Loading audit history…</div>
  {:else if revisions.length === 0}
    <Section title="Audit History">
      <div class={cls.emptyState}>No memory revisions recorded yet.</div>
    </Section>
  {:else}
    <Section title="Audit History">
      <div class="grid gap-3 min-w-0">
        {#each revisions as r (`${r.scope}/${r.key}:${r.revision}`)}
          <details class="border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 m-0">
            <summary class="cursor-pointer font-semibold text-[13px] text-text flex flex-wrap items-center gap-1.5">
              <span class="font-mono text-xs">{`${r.scope}/${r.key} r${r.revision}`}</span>
              {" "}
              <Badge text={r.status} variant={r.status === "active" ? "ok" : "warn"} />
              {" "}
              <span class="text-xs text-text-soft">
                {`${r.source} · ${r.device || "-"} · ${relTime(r.created_at)} · ${r.reason}`}
              </span>
            </summary>
            <div class="mt-2 grid gap-3 min-w-0">
              <div class="text-xs text-text-soft">{r.summary}</div>
              <pre class={cls.codeBlock}>{r.body}</pre>
              <div class="flex flex-wrap items-center justify-end gap-1.5">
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
    <div class={cls.emptyState}>Loading curator status…</div>
  {:else if curatorError}
    <div class={cls.alertDanger}>{curatorError}</div>
  {:else if curatorStatus}
    {@const curBadge = curatorStateBadge(curatorStatus)}
    {#if !appStore.isAdmin}
      <Section title="Curator">
        <article class={cls.card}>
          <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
            <h3 class="m-0 text-[14px] font-semibold text-text">Status &amp; Manual Run</h3>
            <Badge text={curBadge.label} variant={curBadge.variant} />
          </div>
          <div class="text-xs text-text-soft mb-2">
            {`${curatorStatus.pending_jobs ?? 0} pending · ${curatorStatus.failed_jobs ?? 0} failed · ${curatorStatus.pending_proposals ?? 0} proposals · ${curatorStatus.processed_count ?? 0} processed · Last run: ${curatorStatus.last_run_at ? relTime(curatorStatus.last_run_at) : "never"}`}
          </div>
          {#if curatorStatus.last_error}
            <div class={`${cls.alertDanger} mb-2`}>{`Last error: ${curatorStatus.last_error}`}</div>
          {/if}
          <div class="text-xs text-text-soft">
            {`${curatorStatus.provider || "-"} · ${curatorStatus.model || "-"} · ${curatorStatus.review_global ? "Review queue (opt-in)" : "Auto-apply (opt-out)"} — Only admin devices can configure or manually trigger the curator.`}
          </div>
        </article>
      </Section>
    {:else}
      <Section title="Curator Runtime">
        <article class={cls.card}>
          <div class="flex flex-wrap items-center justify-between gap-2 mb-2.5">
            <h3 class="m-0 text-[14px] font-semibold text-text">Status &amp; Manual Run</h3>
            <Badge text={curBadge.label} variant={curBadge.variant} />
          </div>
          <div class="text-xs text-text-soft mb-2">
            {`${curatorStatus.pending_jobs ?? 0} pending · ${curatorStatus.failed_jobs ?? 0} failed · ${curatorStatus.pending_proposals ?? 0} proposals · ${curatorStatus.processed_count ?? 0} processed · Last run: ${curatorStatus.last_run_at ? relTime(curatorStatus.last_run_at) : "never"}`}
          </div>
          {#if curatorStatus.last_error}
            <div class={`${cls.alertDanger} mb-2`}>{`Last error: ${curatorStatus.last_error}`}</div>
          {/if}

          <div class="flex flex-wrap items-center gap-2 m-0">
            <Field label="Batch Limit">
              {#snippet children(controlId)}
                <input
                  id={controlId}
                  type="number"
                  min={1}
                  max={200}
                  class="max-w-[150px] max-md:max-w-none"
                  bind:value={runLimit}
                />
              {/snippet}
            </Field>
            <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
              <input type="checkbox" class={cls.checkbox} bind:checked={runDry} />
              Dry run
            </label>
            <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
              <input type="checkbox" class={cls.checkbox} bind:checked={runIncludeAll} />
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
                <div class="text-text-soft text-xs">No pending curation jobs processed.</div>
              {:else}
                <div class={cls.tableWrap}>
                  <table class={cls.table}>
                    <thead class={cls.thead}>
                      <tr>
                        <th class={cls.th}>Memory</th>
                        <th class={cls.th}>Action</th>
                        <th class={cls.th}>Target</th>
                        <th class={cls.th}>Applied</th>
                        <th class={cls.th}>Reason / Error</th>
                      </tr>
                    </thead>
                    <tbody class={cls.tbody}>
                      {#each curatorReports as r}
                        <tr class={cls.tr}>
                          <td data-label="Memory" class={`${cls.tdPrimary} font-mono text-xs`}>
                            {`${r.memory_scope}/${r.memory_key}`}
                          </td>
                          <td data-label="Action" class={cls.td}>
                            <Badge
                              text={r.action}
                              variant={r.error ? "danger" : r.applied ? "ok" : "info"}
                            />
                          </td>
                          <td data-label="Target" class={`${cls.td} font-mono text-xs`}>
                            {r.target_key ? `${r.target_scope || r.memory_scope}/${r.target_key}` : "-"}
                          </td>
                          <td data-label="Applied" class={cls.td}>
                            {r.applied ? "yes" : r.queued_proposal_id ? `#${r.queued_proposal_id}` : "no"}
                          </td>
                          <td data-label="Reason / Error" class={`${cls.td} text-xs`}>{r.error || r.reason || "-"}</td>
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

      <Section title="Curator Configuration">
        <form class={`${cls.card} grid gap-3`} onsubmit={handleSaveCurator}>
          <div class={cls.formRow2}>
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

          <div class={cls.formRow2}>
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

          <div class={cls.formRow2}>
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

          <div class="flex flex-wrap items-center gap-1.5">
            <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
              <input type="checkbox" class={cls.checkbox} bind:checked={cfgReviewGlobal} />
              Stage global promotions for manual review
            </label>
            <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
              <input type="checkbox" class={cls.checkbox} bind:checked={cfgZdr} />
              OpenRouter ZDR
            </label>
            <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
              <input type="checkbox" class={cls.checkbox} bind:checked={cfgTest} />
              Test connection before saving
            </label>
          </div>

          <div class="flex flex-wrap items-center justify-between gap-1.5">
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
