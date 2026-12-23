<script module lang="ts">
  export { openMemoryDetailModal } from "../../lib/memoryModals";
</script>

<script lang="ts">
  import { untrack } from "svelte";
  import { ApiError, api, relTime } from "../../lib/api";
  import {
    activationLabel,
    activationVariant,
    addMemoryEdge,
    deleteMemoryEdge,
    type MemoryEdgeView,
    type MemoryEntry,
    type MemoryRevision,
    type MemoryUsageRecord,
    sendMemoryFeedback,
  } from "../../lib/memory";
  import { openMemoryDetailModal } from "../../lib/memoryModals";
  import {
    extractRevisionConflict,
    MEMORY_EDGE_RELS,
    type MemoryEvidence,
    suppressMemory,
    unsuppressMemory,
  } from "../../lib/memoryV2";
  import { appStore } from "../../lib/stores/app.svelte";
  import {
    TABLE_CLS,
    TABLE_TD_CLS,
    TABLE_TH_CLS,
    TABLE_TR_CLS,
    TABLE_WRAP_CLS,
    TBODY_CLS,
    THEAD_CLS,
  } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import MemoryEntryFields from "./MemoryEntryFields.svelte";
  import MemoryEvidenceList from "./MemoryEvidenceList.svelte";

  interface Props {
    item: MemoryEntry;
    edges?: MemoryEdgeView[];
    evidence?: MemoryEvidence[];
    recentUsage?: MemoryUsageRecord[];
    history?: MemoryRevision[];
    onDone?: () => void | Promise<void>;
  }

  let {
    item,
    edges = [],
    evidence = [],
    recentUsage = [],
    history = [],
    onDone,
  }: Props = $props();

  let currentItem = $state<MemoryEntry>(untrack(() => item));
  let currentEdges = $state<MemoryEdgeView[]>(untrack(() => edges));
  let currentEvidence = $state<MemoryEvidence[]>(untrack(() => evidence));
  let currentHistory = $state<MemoryRevision[]>(untrack(() => history));
  let currentUsage = $state<MemoryUsageRecord[]>(untrack(() => recentUsage));

  let kind = $state(untrack(() => item.kind || "project"));
  let validUntil = $state(untrack(() => item.valid_until || ""));
  let summary = $state(untrack(() => item.summary || ""));
  let body = $state(untrack(() => item.body || ""));
  let pinned = $state(untrack(() => Boolean(item.pinned)));
  let expectedRevision = $state(untrack(() => item.revision));
  let conflictMsg = $state("");
  let busy = $state(false);

  let linkRel = $state<string>("references");
  let linkTarget = $state("");
  let linkReason = $state("");

  async function reloadLatest() {
    const q = new URLSearchParams({ scope: currentItem.scope, key: currentItem.key, history: "true" });

    const fresh = await api<{
      memory: MemoryEntry;
      edges?: MemoryEdgeView[];
      evidence?: MemoryEvidence[];
      recent_usage?: MemoryUsageRecord[];
      history?: MemoryRevision[];
    }>("GET", `/v1/memory/item?${q.toString()}`);

    currentItem = fresh.memory;
    currentEdges = fresh.edges || [];
    currentEvidence = fresh.evidence || currentEvidence;
    currentUsage = fresh.recent_usage || [];
    currentHistory = fresh.history || [];
    kind = fresh.memory.kind || "project";
    validUntil = fresh.memory.valid_until || "";
    summary = fresh.memory.summary || "";
    body = fresh.memory.body || "";
    pinned = Boolean(fresh.memory.pinned);
    expectedRevision = fresh.memory.revision;
    conflictMsg = "";
  }

  async function handleSave(ev: SubmitEvent) {
    ev.preventDefault();

    if (busy) {
      return;
    }

    busy = true;
    conflictMsg = "";

    try {
      const res = await api<{ action: string; memory: MemoryEntry }>("POST", "/v1/memory", {
        scope: currentItem.scope,
        key: currentItem.key,
        kind,
        valid_until: validUntil.trim(),
        status: currentItem.status === "archived" ? "active" : currentItem.status,
        summary: summary.trim(),
        body,
        source: "human",
        pinned,
        reason: "web_edit",
        expected_revision: expectedRevision,
      });

      appStore.toast(`${res.action} ${res.memory.scope}/${res.memory.key}`, "ok");
      appStore.closeModal();
      await onDone?.();
    } catch (err) {
      if (err instanceof ApiError) {
        const conflict = extractRevisionConflict(err);

        if (conflict) {
          conflictMsg = conflict.currentRevision
            ? `${conflict.message} (server rev ${conflict.currentRevision})`
            : conflict.message;
          appStore.toast(conflictMsg, "warn");

          return;
        }
      }

      appStore.toast(err instanceof Error ? err.message : "Failed to save memory", "error");
    } finally {
      busy = false;
    }
  }

  async function handleFeedback(outcome: "helpful" | "corrected") {
    if (busy) {
      return;
    }

    busy = true;

    try {
      await sendMemoryFeedback({ scope: currentItem.scope, key: currentItem.key, outcome });
      appStore.toast(outcome === "helpful" ? "Boosted memory strength" : "Flagged memory (MeaCulpa decay applied)", "ok");
      await reloadLatest();
      await onDone?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Feedback failed", "error");
    } finally {
      busy = false;
    }
  }

  async function handleAddLink(ev: SubmitEvent) {
    ev.preventDefault();

    const raw = linkTarget.trim();

    if (!raw || busy) {
      return;
    }

    const slash = raw.indexOf("/");
    const dstScope = slash > 0 ? raw.slice(0, slash) : currentItem.scope;
    const dstKey = slash > 0 ? raw.slice(slash + 1) : raw;

    busy = true;

    try {
      await addMemoryEdge({
        src_scope: currentItem.scope,
        src_key: currentItem.key,
        rel: linkRel,
        dst_scope: dstScope,
        dst_key: dstKey,
        reason: linkReason.trim(),
      });
      linkTarget = "";
      linkReason = "";
      appStore.toast("Added graph edge", "ok");
      await reloadLatest();
      await onDone?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to add edge", "error");
    } finally {
      busy = false;
    }
  }

  async function handleRemoveEdge(id: number) {
    if (busy) {
      return;
    }

    busy = true;

    try {
      await deleteMemoryEdge(id);
      appStore.toast("Removed edge", "ok");
      await reloadLatest();
      await onDone?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to delete edge", "error");
    } finally {
      busy = false;
    }
  }

  async function handleSuppressToggle() {
    if (busy) {
      return;
    }

    busy = true;

    try {
      if (currentItem.status === "suppressed") {
        await unsuppressMemory(currentItem.scope, currentItem.key, expectedRevision, "web_unsuppress");
        appStore.toast("Restored memory", "ok");
      } else {
        await suppressMemory(currentItem.scope, currentItem.key, expectedRevision, "web_suppress");
        appStore.toast("Suppressed memory (won't re-extract)", "ok");
      }

      appStore.closeModal();
      await onDone?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to update suppression", "error");
    } finally {
      busy = false;
    }
  }

  async function handleArchive() {
    const ok = await appStore.confirmDialog(
      "Archive Memory?",
      `Soft-archive ${currentItem.scope}/${currentItem.key}? You can revert later from Activity.`,
      "Archive",
      true,
    );

    if (!ok) {
      return;
    }

    busy = true;

    try {
      const q = new URLSearchParams({ scope: currentItem.scope, key: currentItem.key, reason: "web_archive" });
      await api("DELETE", `/v1/memory/item?${q.toString()}`);
      appStore.toast(`Archived ${currentItem.scope}/${currentItem.key}`, "ok");
      appStore.closeModal();
      await onDone?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Archive failed", "error");
    } finally {
      busy = false;
    }
  }

  async function handleRevert(rev: number) {
    const ok = await appStore.confirmDialog(
      "Revert Memory?",
      `Restore ${currentItem.scope}/${currentItem.key} to revision r${rev}?`,
      "Revert",
    );

    if (!ok) {
      return;
    }

    busy = true;

    try {
      await api("POST", "/v1/memory/revert", { scope: currentItem.scope, key: currentItem.key, revision: rev });
      appStore.toast(`Reverted to r${rev}`, "ok");
      appStore.closeModal();
      await onDone?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Revert failed", "error");
    } finally {
      busy = false;
    }
  }
</script>

<div class="grid gap-3 min-w-0">
  <div class="flex flex-wrap items-center justify-between gap-2 text-xs text-text-soft">
    <div class="flex flex-wrap items-center gap-1.5">
      <Badge text={currentItem.kind} variant="neutral" />
      <Badge text={activationLabel(currentItem)} variant={activationVariant(currentItem)} />
      <Badge text={currentItem.status} variant={currentItem.status === "active" ? "ok" : currentItem.status === "suppressed" ? "danger" : "warn"} />
      <span class="font-mono">{`r${expectedRevision} · ${currentItem.access_count ?? 0} recalls · ${relTime(currentItem.updated_at)}`}</span>
    </div>
    <div class="flex flex-wrap items-center gap-1">
      <button type="button" class="btn btn-sm" disabled={busy} onclick={() => void handleFeedback("helpful")}>+ Helpful</button>
      <button type="button" class="btn btn-sm btn-danger" disabled={busy} onclick={() => void handleFeedback("corrected")}>Flag Wrong</button>
    </div>
  </div>

  {#if currentItem.origin_path}
    <div class="text-xs font-mono text-text-soft">
      Origin: {currentItem.origin_path}
    </div>
  {/if}

  {#if conflictMsg}
    <AlertBanner variant="warn" role="alert">
      {conflictMsg}
      {#snippet actions()}
        <button type="button" class="btn btn-sm" onclick={() => void reloadLatest()}>Reload Latest</button>
      {/snippet}
    </AlertBanner>
  {/if}

  <form class="grid gap-3 min-w-0" onsubmit={handleSave}>
    <MemoryEntryFields bind:kind bind:validUntil bind:summary bind:body bind:pinned bodyRows={7} />

    <div class="flex flex-wrap items-center justify-between gap-2">
      <div class="flex flex-wrap items-center gap-1.5">
        <button type="button" class="btn btn-sm" disabled={busy} onclick={() => void handleSuppressToggle()}>
          {currentItem.status === "suppressed" ? "Restore" : "Forget (Suppress)"}
        </button>
        <button type="button" class="btn btn-sm btn-danger" disabled={busy} onclick={() => void handleArchive()}>Archive</button>
      </div>
      <div class="flex flex-wrap items-center gap-1.5">
        <button type="button" class="btn" onclick={() => appStore.closeModal()}>Close</button>
        <button type="submit" class="btn btn-primary" disabled={busy}>Save Changes</button>
      </div>
    </div>
  </form>

  <div class="border-t border-border-subtle pt-3 grid gap-2">
    <h4 class="m-0 text-xs font-semibold uppercase tracking-[0.04em] text-text-muted">
      {`Graph Connections (${currentEdges.length})`}
    </h4>
    {#if currentEdges.length > 0}
      <div class="grid gap-1.5">
        {#each currentEdges as e (e.id)}
          <div class="flex flex-wrap items-center justify-between gap-2 px-2.5 py-1.5 rounded-[8px] border border-border-subtle bg-surface-alt text-xs">
            <div class="flex flex-wrap items-center gap-1.5 min-w-0">
              <span class="font-mono text-text-soft">{e.direction === "in" ? "←" : "→"}</span>
              <Badge text={e.rel} variant={e.rel === "contradicts" ? "danger" : "info"} />
              <button
                type="button"
                class="font-mono text-left text-accent-text hover:underline cursor-pointer bg-transparent border-0 p-0"
                onclick={() => void openMemoryDetailModal(e.neighbor_scope || e.dst_scope, e.neighbor_key || e.dst_key, onDone)}
              >
                {`${e.neighbor_scope || e.dst_scope}/${e.neighbor_key || e.dst_key}`}
              </button>
              {#if e.reason}
                <span class="text-text-soft truncate">{`· ${e.reason}`}</span>
              {/if}
            </div>
            <button type="button" class="btn btn-sm btn-ghost" disabled={busy} onclick={() => void handleRemoveEdge(e.id)}>×</button>
          </div>
        {/each}
      </div>
    {/if}
    <form class="flex flex-wrap items-center gap-1.5" onsubmit={handleAddLink}>
      <select class="w-[140px]" aria-label="Relation" bind:value={linkRel}>
        {#each MEMORY_EDGE_RELS as rel (rel)}
          <option value={rel}>{rel}</option>
        {/each}
      </select>
      <input type="text" class="flex-1 min-w-[160px]" aria-label="Target node" placeholder="scope/key or key" bind:value={linkTarget} />
      <input type="text" class="w-[140px]" aria-label="Reason" placeholder="reason (optional)" bind:value={linkReason} />
      <button type="submit" class="btn btn-sm" disabled={busy || !linkTarget.trim()}>+ Link</button>
    </form>
  </div>

  <MemoryEvidenceList evidence={currentEvidence} />

  {#if currentUsage.length > 0}
    <div class="border-t border-border-subtle pt-3 grid gap-1.5">
      <h4 class="m-0 text-xs font-semibold uppercase tracking-[0.04em] text-text-muted">Recent Recall & Feedback</h4>
      <div class="flex flex-wrap gap-1.5">
        {#each currentUsage.slice(0, 8) as u (u.id)}
          <Badge
            text={`${u.mode}:${u.outcome} · ${relTime(u.created_at)}`}
            variant={u.outcome === "helpful" ? "ok" : u.outcome === "corrected" ? "danger" : "neutral"}
          />
        {/each}
      </div>
    </div>
  {/if}

  {#if currentHistory.length > 0}
    <div class="border-t border-border-subtle pt-3 grid gap-2">
      <h4 class="m-0 text-xs font-semibold uppercase tracking-[0.04em] text-text-muted">Revision History (1-Click Undo)</h4>
      <div class={TABLE_WRAP_CLS}>
        <table class={TABLE_CLS}>
          <thead class={THEAD_CLS}>
            <tr>
              <th class={TABLE_TH_CLS}>Rev</th>
              <th class={TABLE_TH_CLS}>Status</th>
              <th class={TABLE_TH_CLS}>Source</th>
              <th class={TABLE_TH_CLS}>Reason</th>
              <th class={TABLE_TH_CLS}>When</th>
              <th class={TABLE_TH_CLS}></th>
            </tr>
          </thead>
          <tbody class={TBODY_CLS}>
            {#each currentHistory as r (`${r.revision}:${r.created_at}`)}
              <tr class={TABLE_TR_CLS}>
                <td class={`${TABLE_TD_CLS} font-mono text-xs`}>{`r${r.revision}`}</td>
                <td class={TABLE_TD_CLS}><Badge text={r.status} variant="neutral" /></td>
                <td class={`${TABLE_TD_CLS} text-xs`}>{r.source}</td>
                <td class={`${TABLE_TD_CLS} text-xs`}>{r.reason}</td>
                <td class={`${TABLE_TD_CLS} text-xs text-text-soft`}>{relTime(r.created_at)}</td>
                <td class={TABLE_TD_CLS}>
                  {#if r.revision !== expectedRevision}
                    <button type="button" class="btn btn-sm" disabled={busy} onclick={() => void handleRevert(r.revision)}>Revert</button>
                  {/if}
                </td>
              </tr>
            {/each}
          </tbody>
        </table>
      </div>
    </div>
  {/if}
</div>
