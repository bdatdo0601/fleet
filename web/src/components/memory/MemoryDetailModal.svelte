<script module lang="ts">
  export { type MemoryDetailResponse, openMemoryDetailModal } from "../../lib/memoryModals";
</script>

<script lang="ts">
  import { untrack } from "svelte";
  import { api, relTime } from "../../lib/api";
  import type { MemoryEntry, MemoryRevision } from "../../lib/memory";
  import type { MemoryDetailResponse } from "../../lib/memoryModals";
  import { appStore } from "../../lib/stores/app.svelte";
  import Badge from "../Badge.svelte";
  import Field from "../Field.svelte";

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

  $effect(() => {
    if (!initialDetail) {
      void reloadDetail();
    }
  });

  async function handleSave(ev: SubmitEvent) {
    ev.preventDefault();

    if (!entry) {
      return;
    }

    saving = true;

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
        reason: reason.trim() || "web_edit",
        enqueue_curate: enqueueCurate,
      });

      appStore.toast(`${res.action} ${entry.scope}/${entry.key} (rev ${res.memory.revision})`, "ok");
      await onDone?.();
      await reloadDetail();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to save changes", "error");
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
  <div class="loading-box">Loading memory…</div>
{:else if loadError && !entry}
  <div class="alert-banner alert-danger">{loadError}</div>
{:else if entry}
  <div class="form-grid">
    <form class="form-grid" onsubmit={handleSave}>
      <div class="actions-row flex-between">
        <div class="actions-row">
          <Badge text={`rev ${entry.revision}`} variant="info" />
          <Badge text={`source: ${entry.source}`} variant="neutral" />
          {#if entry.device}
            <Badge text={entry.device} variant="neutral" />
          {/if}
        </div>
        <span class="small muted">{`Updated ${relTime(entry.updated_at)}`}</span>
      </div>

      <div class="form-row-2">
        <Field label="Kind">
          {#snippet children(controlId)}
            <select id={controlId} bind:value={kind}>
              {#each ["preference", "feedback", "project", "reference"] as k (k)}
                <option value={k}>{k}</option>
              {/each}
            </select>
          {/snippet}
        </Field>

        <Field label="Tier">
          {#snippet children(controlId)}
            <select id={controlId} bind:value={tier}>
              {#each ["always", "searchable"] as t (t)}
                <option value={t}>{t}</option>
              {/each}
            </select>
          {/snippet}
        </Field>
      </div>

      <div class="form-row-2">
        <Field label="Status">
          {#snippet children(controlId)}
            <select id={controlId} bind:value={status}>
              {#each ["active", "archived", "superseded"] as s (s)}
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

      <Field label="Summary">
        {#snippet children(controlId)}
          <input id={controlId} type="text" bind:value={summary} />
        {/snippet}
      </Field>

      <Field label="Body">
        {#snippet children(controlId)}
          <textarea id={controlId} rows={8} bind:value={body}></textarea>
        {/snippet}
      </Field>

      <div class="actions-row">
        <label class="checkbox-row">
          <input type="checkbox" bind:checked={locked} />
          Locked
        </label>
        <label class="checkbox-row">
          <input type="checkbox" bind:checked={enqueueCurate} />
          Enqueue curate
        </label>
      </div>

      <div class="actions-row flex-between">
        <div class="actions-row">
          <button type="button" class="btn btn-sm" onclick={() => (showPromote = !showPromote)}>
            Promote…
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

    <div class={showPromote ? "card mt-2" : "card hidden mt-2"}>
      <div class="form-grid">
        <h3 class="card-title m-0">Promote / Copy Entry</h3>
        <div class="form-row-2">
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

        <label class="checkbox-row">
          <input type="checkbox" bind:checked={toLock} />
          Lock destination
        </label>

        <div class="actions-row flex-end">
          <button type="button" class="btn btn-sm" onclick={() => (showPromote = false)}>Hide</button>
          <button type="button" class="btn btn-sm btn-primary" disabled={promoting} onclick={handlePromote}>
            Promote
          </button>
        </div>
      </div>
    </div>

    <div class="card mt-3">
      <h3 class="card-title mb-2">{`Revision History (${history.length})`}</h3>
      {#each history as r (r.revision)}
        <details class="details-box mt-2">
          <summary>
            {`r${r.revision} · ${r.status} · ${r.source} · ${relTime(r.created_at)} · ${r.reason}`}
          </summary>
          <div class="mt-2 form-grid">
            <pre class="code-block">{r.body}</pre>
            <div class="actions-row flex-end">
              <button type="button" class="btn btn-sm" onclick={() => handleRevert(r)}>
                {`Revert to r${r.revision}`}
              </button>
            </div>
          </div>
        </details>
      {/each}
    </div>
  </div>
{/if}
