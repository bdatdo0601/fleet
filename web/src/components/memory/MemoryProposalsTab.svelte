<script lang="ts">
  import { api, relTime } from "../../lib/api";
  import {
    bucketProposals,
    type MemoryProposal,
    proposalStatusVariant,
    proposalTargetLabel,
  } from "../../lib/memory";
  import { appStore } from "../../lib/stores/app.svelte";
  import { CODE_PRE_CLS } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import KanbanBoard, { type KanbanColumn } from "../KanbanBoard.svelte";
  import Section from "../Section.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";
  import EmptyState from "../ui/EmptyState.svelte";
  import ViewToggle from "../ViewToggle.svelte";

  interface Props {
    proposals: MemoryProposal[];
    proposalsLoading: boolean;
    proposalsError: string;
    propViewMode: "board" | "list";
    propStatus: string;
    selectedPropIds: Array<string | number>;
    onViewModeChange: (next: "board" | "list") => void;
    onStatusChange: () => void;
    onSelectionChange: (ids: Array<string | number>) => void;
    onRefresh: () => Promise<void>;
  }

  let {
    proposals,
    proposalsLoading,
    proposalsError,
    propViewMode,
    propStatus = $bindable(),
    selectedPropIds = $bindable(),
    onViewModeChange,
    onStatusChange,
    onSelectionChange,
    onRefresh,
  }: Props = $props();

  const pendingProps = $derived(proposals.filter((p) => p.status === "pending"));
  const proposalBuckets = $derived(bucketProposals(proposals));

  function isSelectedProp(id: string | number) {
    return selectedPropIds.includes(id);
  }

  function toggleProp(id: string | number, checked: boolean) {
    const next = checked
      ? selectedPropIds.includes(id)
        ? selectedPropIds
        : [...selectedPropIds, id]
      : selectedPropIds.filter((x) => x !== id);

    selectedPropIds = next;
    onSelectionChange(next);
  }

  type BatchProposalsBody =
    | { ids: (string | number)[]; decision: "approve" | "reject" }
    | { all_pending: boolean; decision: "approve" | "reject" };

  async function runBatchProposals(body: BatchProposalsBody, label: string) {
    try {
      const res = await api<{ count: number }>("POST", "/v1/memory/proposals/batch", body);
      selectedPropIds = [];
      onSelectionChange([]);
      appStore.toast(`${label}: ${res.count} proposal(s)`, "ok");
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Batch action failed", "error");
    }
  }

  async function resolveOne(p: MemoryProposal, decision: "approve" | "reject") {
    try {
      await api("POST", "/v1/memory/proposals/resolve", { id: p.id, decision });
      const next = selectedPropIds.filter((x) => x !== p.id);
      selectedPropIds = next;
      onSelectionChange(next);
      appStore.toast(`Proposal #${p.id} ${decision}d`, "ok");
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to resolve proposal", "error");
    }
  }

  function handleBatchDecision(decision: "approve" | "reject") {
    const label = decision === "approve" ? "Approved" : "Rejected";

    if (selectedPropIds.length > 0) {
      void runBatchProposals({ ids: [...selectedPropIds], decision }, label);

      return;
    }

    const title = decision === "approve" ? "Approve All Pending?" : "Reject All Pending?";
    const msg = decision === "approve" ? "Approve all pending proposals?" : "Reject all pending proposals?";
    const btnLabel = decision === "approve" ? "Approve All" : "Reject All";

    void appStore.confirmDialog(title, msg, btnLabel, decision === "reject").then((ok) => {
      if (ok) {
        void runBatchProposals({ all_pending: true, decision }, label);
      }
    });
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

  const checkboxCls = "w-[17px] h-[17px] flex-none accent-accent cursor-pointer";

  const kanbanCardCls =
    "flex flex-col gap-1.5 px-3 py-[11px] rounded-[10px] border border-border-subtle bg-surface shadow-btn min-w-0 transition-[border-color,box-shadow,transform] duration-150 hover:border-border-strong";
</script>

{#snippet pendingBatchActions()}
  <div class="flex flex-wrap items-center gap-1.5">
    <button
      type="button"
      class="btn btn-sm btn-primary"
      disabled={pendingProps.length === 0}
      onclick={() => handleBatchDecision("approve")}
    >
      {selectedPropIds.length > 0 ? `Approve (${selectedPropIds.length})` : "Approve All"}
    </button>
    <button
      type="button"
      class="btn btn-sm btn-danger"
      disabled={pendingProps.length === 0}
      onclick={() => handleBatchDecision("reject")}
    >
      {selectedPropIds.length > 0 ? `Reject (${selectedPropIds.length})` : "Reject All"}
    </button>
  </div>
{/snippet}

{#if proposalsError && proposals.length === 0}
  <AlertBanner variant="danger" role="alert">{proposalsError}</AlertBanner>
{:else if propViewMode !== "list"}
  <Section title="Curator Proposals">
    {#snippet actions()}
      <div class="flex flex-wrap items-center gap-1.5">
        <ViewToggle mode={propViewMode} onChange={onViewModeChange} />
      </div>
    {/snippet}

    {#if proposalsError}
      <AlertBanner variant="danger" role="alert" className="mb-3">{proposalsError}</AlertBanner>
    {/if}

    {#if proposalsLoading && proposals.length === 0}
      <EmptyState description="Loading proposals…" />
    {:else}
      <KanbanBoard columns={proposalColumns} getItemKey={(p) => p.id}>
        {#snippet card(p, col)}
          {#if col.id === "pending"}
            <article class={kanbanCardCls}>
              <div class="flex items-start justify-between gap-2 min-w-0">
                <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
                  <input
                    type="checkbox"
                    class={checkboxCls}
                    aria-label={`Select proposal #${p.id}`}
                    checked={isSelectedProp(p.id)}
                    onchange={(ev) => toggleProp(p.id, ev.currentTarget.checked)}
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
                <pre class={`${CODE_PRE_CLS} mt-2`}>{p.body || ""}</pre>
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
                    onclick={() => void resolveOne(p, "reject")}
                  >
                    Reject
                  </button>
                  <button
                    type="button"
                    class="btn btn-sm btn-primary"
                    onclick={() => void resolveOne(p, "approve")}
                  >
                    Approve
                  </button>
                </div>
              </div>
            </article>
          {:else}
            <article class={kanbanCardCls}>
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
    {#if proposalsError}
      <AlertBanner variant="danger" role="alert" className="mb-3">{proposalsError}</AlertBanner>
    {/if}
    <div class="flex flex-wrap items-center gap-2 mb-3">
      <ViewToggle mode={propViewMode} onChange={onViewModeChange} />
      <select
        class="max-md:flex-[1_1_calc(50%-4px)] max-md:min-w-0"
        aria-label="Proposal status filter"
        bind:value={propStatus}
        onchange={onStatusChange}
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
        onclick={() => {
          const next = pendingProps.map((p) => p.id);
          selectedPropIds = next;
          onSelectionChange(next);
        }}
      >
        Select All Pending
      </button>
      <div class="flex-1"></div>
      {@render pendingBatchActions()}
    </div>

    <div>
      {#if proposalsLoading && proposals.length === 0}
        <EmptyState description="Loading proposals…" />
      {:else if proposals.length === 0}
        <EmptyState description="No proposals found." />
      {:else}
        {#each proposals as p (p.id)}
          {@const isPending = p.status === "pending"}
          <Card as="article" className="mb-2">
            <div class="flex flex-wrap items-center justify-between gap-1.5 mb-2">
              <div class="flex flex-wrap items-center gap-1.5">
                {#if isPending}
                  <input
                    type="checkbox"
                    class={checkboxCls}
                    aria-label={`Select proposal #${p.id}`}
                    checked={isSelectedProp(p.id)}
                    onchange={(ev) => toggleProp(p.id, ev.currentTarget.checked)}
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
              <pre class={`${CODE_PRE_CLS} mt-2`}>{p.body || ""}</pre>
            </details>
            {#if isPending}
              <div class="flex flex-wrap items-center justify-end gap-1.5 mt-2">
                <button
                  type="button"
                  class="btn btn-sm btn-danger"
                  onclick={() => void resolveOne(p, "reject")}
                >
                  Reject
                </button>
                <button
                  type="button"
                  class="btn btn-sm btn-primary"
                  onclick={() => void resolveOne(p, "approve")}
                >
                  Approve
                </button>
              </div>
            {/if}
          </Card>
        {/each}
      {/if}
    </div>
  </Section>
{/if}
