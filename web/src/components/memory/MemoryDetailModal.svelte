<script module lang="ts">
  export { type MemoryDetailResponse, openMemoryDetailModal } from "../../lib/memoryModals";
</script>

<script lang="ts">
  import { untrack } from "svelte";
  import { ApiError, api, relTime } from "../../lib/api";
  import type { MemoryEntry, MemoryRevision } from "../../lib/memory";
  import type { MemoryDetailResponse } from "../../lib/memoryModals";
  import {
    extractRevisionConflict,
    fetchMemoryEvidence,
    type MemoryEvidence,
    suppressMemory,
    unsuppressMemory,
  } from "../../lib/memoryV2";
  import { appStore } from "../../lib/stores/app.svelte";
  import { CODE_PRE_CLS } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import Field from "../Field.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";
  import EmptyState from "../ui/EmptyState.svelte";
  import MemoryEntryFields from "./MemoryEntryFields.svelte";
  import MemoryEvidenceList from "./MemoryEvidenceList.svelte";

  interface Props {
    scope: string;
    key: string;
    initialDetail?: MemoryDetailResponse | null;
    onDone?: () => void | Promise<void>;
  }

  let { scope, key, initialDetail = null, onDone }: Props = $props();

  let entry = $state<MemoryEntry | null>(untrack(() => initialDetail?.memory ?? null));
  let history = $state<MemoryRevision[]>(untrack(() => initialDetail?.history || []));
  let loading = $state(untrack(() => !initialDetail));
  let loadError = $state("");

  let kind = $state(untrack(() => initialDetail?.memory.kind || "preference"));
  let tier = $state(untrack(() => initialDetail?.memory.tier || "searchable"));
  let status = $state(untrack(() => initialDetail?.memory.status || "active"));
  let summary = $state(untrack(() => initialDetail?.memory.summary || ""));
  let body = $state(untrack(() => initialDetail?.memory.body || ""));
  let reason = $state("");
  let locked = $state(untrack(() => Boolean(initialDetail?.memory.locked)));
  let enqueueCurate = $state(false);
  let saving = $state(false);

  let showPromote = $state(false);
  let toScope = $state("global");
  let toKey = $state(untrack(() => initialDetail?.memory.key || key));
  let toTier = $state("always");
  let toLock = $state(false);
  let promoting = $state(false);
  let evidence = $state<MemoryEvidence[]>([]);
  let evidenceLoading = $state(false);
  let conflictMsg = $state("");

  function syncFormFromEntry(it: MemoryEntry) {
    kind = it.kind;
    tier = it.tier;
    status = it.status;
    summary = it.summary || "";
    body = it.body || "";
    reason = "";
    locked = Boolean(it.locked);
    enqueueCurate = false;
    toKey = it.key;
  }

  async function reloadDetail() {
    try {
      const res = await api<MemoryDetailResponse>(
        "GET",
        `/v1/memory/item?scope=${encodeURIComponent(scope)}&key=${encodeURIComponent(key)}&history=true`,
      );

      entry = res.memory;
      history = res.history || [];
      syncFormFromEntry(res.memory);
      loadError = "";
    } catch (err) {
      loadError = err instanceof Error ? err.message : "Failed to load memory";
    } finally {
      loading = false;
    }
  }

  async function loadEvidenceList() {
    evidenceLoading = true;

    try {
      evidence = await fetchMemoryEvidence(scope, key);
    } catch {
      evidence = [];
    } finally {
      evidenceLoading = false;
    }
  }

  $effect(() => {
    if (!initialDetail) {
      void reloadDetail();
    }

    void loadEvidenceList();
  });

  function reportWriteError(err: Error | null, fallback: string) {
    const conflict = err instanceof ApiError ? extractRevisionConflict(err) : null;

    if (conflict) {
      conflictMsg = `${conflict.message}${conflict.currentRevision ? ` (server rev ${conflict.currentRevision})` : ""} Reload to merge changes.`;

      return;
    }

    appStore.toast(err ? err.message : fallback, "error");
  }

  async function handleSave(ev: SubmitEvent) {
    ev.preventDefault();

    if (!entry || saving) {
      return;
    }

    saving = true;
    conflictMsg = "";

    try {
      const res = await api<{ action: string; memory: MemoryEntry }>("POST", "/v1/memory", {
        scope: entry.scope,
        key: entry.key,
        kind,
        tier,
        status,
        summary: summary.trim(),
        body,
        source: "human",
        locked,
        expected_revision: entry.revision,
        reason: reason.trim() || "web_edit",
        enqueue_curate: enqueueCurate,
      });

      appStore.toast(`${res.action} ${entry.scope}/${entry.key} (rev ${res.memory.revision})`, "ok");
      await onDone?.();
      await reloadDetail();
    } catch (err) {
      reportWriteError(err instanceof Error ? err : null, "Failed to save changes");
    } finally {
      saving = false;
    }
  }

  async function handleToggleSuppress() {
    if (!entry || saving) {
      return;
    }

    saving = true;
    conflictMsg = "";

    try {
      if (entry.status === "suppressed") {
        await unsuppressMemory(entry.scope, entry.key, entry.revision);
        appStore.toast(`Restored ${entry.scope}/${entry.key}`, "ok");
      } else {
        await suppressMemory(entry.scope, entry.key, entry.revision);
        appStore.toast(`Suppressed ${entry.scope}/${entry.key}`, "ok");
      }

      await onDone?.();
      await reloadDetail();
    } catch (err) {
      reportWriteError(err instanceof Error ? err : null, "Action failed");
    } finally {
      saving = false;
    }
  }

  async function handlePromote() {
    if (!entry || promoting) {
      return;
    }

    promoting = true;

    try {
      const res = await api<{ memory: MemoryEntry }>("POST", "/v1/memory/promote", {
        from_scope: entry.scope,
        from_key: entry.key,
        to_scope: toScope.trim(),
        to_key: toKey.trim(),
        tier: toTier,
        summary: summary.trim(),
        lock: toLock,
      });

      appStore.toast(`Promoted -> ${res.memory.scope}/${res.memory.key}`, "ok");
      showPromote = false;
      await onDone?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to promote memory", "error");
    } finally {
      promoting = false;
    }
  }

  async function handleArchive() {
    if (!entry) {
      return;
    }

    const ok = await appStore.confirmDialog(
      "Archive Memory?",
      `Archive ${entry.scope}/${entry.key}? Human archives are locked against curator re-application.`,
      "Archive",
      false,
    );

    if (!ok) {
      return;
    }

    try {
      await api(
        "DELETE",
        `/v1/memory/item?scope=${encodeURIComponent(entry.scope)}&key=${encodeURIComponent(entry.key)}`,
      );
      appStore.toast(`Archived ${entry.scope}/${entry.key}`, "ok");
      appStore.closeModal();
      await onDone?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to archive memory", "error");
    }
  }

  async function handleHardDelete() {
    if (!entry) {
      return;
    }

    const ok = await appStore.confirmDialog(
      "Hard Delete Memory?",
      `Permanently delete ${entry.scope}/${entry.key}? Revision history is retained.`,
      "Delete Permanently",
      true,
    );

    if (!ok) {
      return;
    }

    try {
      await api(
        "DELETE",
        `/v1/memory/item?scope=${encodeURIComponent(entry.scope)}&key=${encodeURIComponent(entry.key)}&hard=true`,
      );
      appStore.toast(`Deleted ${entry.scope}/${entry.key}`, "ok");
      appStore.closeModal();
      await onDone?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to delete memory", "error");
    }
  }

  async function handleRevert(rev: MemoryRevision) {
    if (!entry) {
      return;
    }

    const ok = await appStore.confirmDialog(
      "Revert Memory?",
      `Restore ${entry.scope}/${entry.key} to revision r${rev.revision}?`,
      "Revert",
      false,
    );

    if (!ok) {
      return;
    }

    try {
      await api("POST", "/v1/memory/revert", {
        scope: entry.scope,
        key: entry.key,
        revision: rev.revision,
      });
      appStore.toast(`Reverted ${entry.scope}/${entry.key} -> r${rev.revision}`, "ok");
      await onDone?.();
      await reloadDetail();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to revert memory", "error");
    }
  }
</script>

{#if loading}
  <EmptyState description="Loading memory…" />
{:else if loadError && !entry}
  <AlertBanner variant="danger" role="alert">{loadError}</AlertBanner>
{:else if entry}
  <div class="grid gap-3 min-w-0">
    <form class="grid gap-3 min-w-0" onsubmit={handleSave}>
      {#if conflictMsg}
        <AlertBanner variant="warn" role="alert">
          <div class="flex flex-wrap items-center justify-between gap-2 w-full">
            <span>{conflictMsg}</span>
            <button type="button" class="btn btn-sm" onclick={() => { conflictMsg = ""; void reloadDetail(); }}>
              Reload Latest
            </button>
          </div>
        </AlertBanner>
      {/if}
      <div class="flex flex-wrap items-center justify-between gap-1.5">
        <div class="flex flex-wrap items-center gap-1.5">
          <Badge text={`rev ${entry.revision}`} variant="info" />
          <Badge text={`source: ${entry.source}`} variant="neutral" />
          {#if entry.device}
            <Badge text={entry.device} variant="neutral" />
          {/if}
        </div>
        <span class="text-xs text-text-soft">{`Updated ${relTime(entry.updated_at)}`}</span>
      </div>

      <MemoryEntryFields
        bind:kind
        bind:tier
        bind:summary
        bind:body
        bind:locked
        bind:enqueueCurate
        bodyRows={8}
        lockedLabel="Locked"
        enqueueLabel="Enqueue curate"
        inlineCheckboxes={true}
      >
        {#snippet extraAfterKindTier()}
          <div class="grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0">
            <Field label="Status">
              {#snippet children(controlId)}
                <select id={controlId} bind:value={status}>
                  {#each ["active", "suppressed", "archived", "superseded"] as s (s)}
                    <option value={s}>{s}</option>
                  {/each}
                </select>
              {/snippet}
            </Field>

            <Field label="Edit Reason">
              {#snippet children(controlId)}
                <input id={controlId} type="text" placeholder="web_edit" bind:value={reason} />
              {/snippet}
            </Field>
          </div>
        {/snippet}
      </MemoryEntryFields>

      <div class="flex flex-wrap items-center justify-between gap-1.5">
        <div class="flex flex-wrap items-center gap-1.5">
          <button type="button" class="btn btn-sm" onclick={() => (showPromote = !showPromote)}>
            Promote…
          </button>
          <button type="button" class="btn btn-sm" disabled={saving} onclick={() => void handleToggleSuppress()}>
            {entry.status === "suppressed" ? "Restore" : "Suppress"}
          </button>
          <button type="button" class="btn btn-sm" onclick={() => (locked = !locked)}>
            {locked ? "Unlock" : "Lock"}
          </button>
          {#if entry.status !== "archived"}
            <button type="button" class="btn btn-sm" onclick={handleArchive}>
              Archive (Opt-out)
            </button>
          {/if}
          <button type="button" class="btn btn-sm btn-danger" onclick={handleHardDelete}>
            Hard Delete
          </button>
        </div>
        <button type="submit" class="btn btn-primary" disabled={saving}>Save Changes</button>
      </div>
    </form>

    <Card className={`${showPromote ? "" : "hidden "}mt-2`}>
      <div class="grid gap-3 min-w-0">
        <h3 class="m-0 text-[14px] font-semibold text-text">Promote / Copy Entry</h3>
        <div class="grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0">
          <Field label="To Scope">
            {#snippet children(controlId)}
              <input id={controlId} type="text" bind:value={toScope} />
            {/snippet}
          </Field>
          <Field label="To Key">
            {#snippet children(controlId)}
              <input id={controlId} type="text" bind:value={toKey} />
            {/snippet}
          </Field>
        </div>

        <Field label="Destination Tier">
          {#snippet children(controlId)}
            <select id={controlId} bind:value={toTier}>
              <option value="always">always</option>
              <option value="searchable">searchable</option>
            </select>
          {/snippet}
        </Field>

        <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
          <input
            type="checkbox"
            class="w-[17px] h-[17px] flex-none accent-accent cursor-pointer"
            bind:checked={toLock}
          />
          Lock destination
        </label>

        <div class="flex flex-wrap items-center justify-end gap-1.5">
          <button type="button" class="btn btn-sm" onclick={() => (showPromote = false)}>Hide</button>
          <button type="button" class="btn btn-sm btn-primary" disabled={promoting} onclick={handlePromote}>
            Promote
          </button>
        </div>
      </div>
    </Card>

    <MemoryEvidenceList {evidence} loading={evidenceLoading} />

    <Card className="mt-3">
      <h3 class="mt-0 mb-2 text-[14px] font-semibold text-text">{`Revision History (${history.length})`}</h3>
      {#each history as r (r.revision)}
        <details class="border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-3 mt-2">
          <summary class="cursor-pointer font-semibold text-[13px] text-text">
            {`r${r.revision} · ${r.status} · ${r.source} · ${relTime(r.created_at)} · ${r.reason}`}
          </summary>
          <div class="mt-2 grid gap-3 min-w-0">
            <pre class={CODE_PRE_CLS}>{r.body}</pre>
            <div class="flex flex-wrap items-center justify-end gap-1.5">
              <button type="button" class="btn btn-sm" onclick={() => handleRevert(r)}>
                {`Revert to r${r.revision}`}
              </button>
            </div>
          </div>
        </details>
      {/each}
    </Card>
  </div>
{/if}
