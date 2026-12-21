<script module lang="ts">
  export { openNewMemoryModal } from "../../lib/memoryModals";
</script>

<script lang="ts">
  import { untrack } from "svelte";
  import { api } from "../../lib/api";
  import type { MemoryEntry } from "../../lib/memory";
  import { MEMORY_SCOPE_SUGGESTIONS } from "../../lib/memoryV2";
  import { appStore } from "../../lib/stores/app.svelte";
  import Field from "../Field.svelte";
  import MemoryEntryFields from "./MemoryEntryFields.svelte";

  interface Props {
    scopes?: string[];
    defaultScope?: string;
    onDone?: () => void | Promise<void>;
  }

  let { scopes = ["global"], defaultScope = "global", onDone }: Props = $props();

  let scope = $state(untrack(() => defaultScope || "global"));
  let key = $state("");
  let kind = $state("preference");
  let tier = $state("");
  let summary = $state("");
  let body = $state("");
  let locked = $state(false);
  let enqueueCurate = $state(false);
  let saving = $state(false);

  async function handleSubmit(ev: SubmitEvent) {
    ev.preventDefault();

    if (saving) {
      return;
    }

    if (!((scope.trim() && key.trim() ) && body.trim())) {
      appStore.toast("Scope, key, and body are required", "warn");

      return;
    }

    saving = true;

    try {
      const res = await api<{ action: string; memory: MemoryEntry }>("POST", "/v1/memory", {
        scope: scope.trim(),
        key: key.trim(),
        kind,
        tier,
        summary: summary.trim(),
        body,
        source: "human",
        locked,
        reason: "web_create",
        enqueue_curate: enqueueCurate,
      });

      appStore.toast(`${res.action} ${res.memory.scope}/${res.memory.key}`, "ok");
      appStore.closeModal();
      await onDone?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to create memory", "error");
    } finally {
      saving = false;
    }
  }
</script>

<form class="grid gap-3 min-w-0" onsubmit={handleSubmit}>
  <datalist id="mem-scopes-list">
    {#each Array.from(new Set([...MEMORY_SCOPE_SUGGESTIONS, ...scopes])) as s (s)}
      <option value={s}></option>
    {/each}
  </datalist>

  <div class="grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0">
    <Field label="Scope">
      {#snippet children(controlId)}
        <input
          id={controlId}
          type="text"
          list="mem-scopes-list"
          placeholder="global, assistant, channel:general, project:fleet, repo:fleet"
          bind:value={scope}
        />
      {/snippet}
    </Field>

    <Field label="Key">
      {#snippet children(controlId)}
        <input id={controlId} type="text" placeholder="short-slug-key" bind:value={key} />
      {/snippet}
    </Field>
  </div>

  <MemoryEntryFields
    bind:kind
    bind:tier
    bind:summary
    bind:body
    bind:locked
    bind:enqueueCurate
    includeAutoTier={true}
    summaryPlaceholder="Optional 1-line summary (derived if blank)"
    bodyPlaceholder="Memory body…"
    bodyRows={7}
    lockedLabel="Lock against automated edits"
    enqueueLabel="Enqueue for LLM curator"
  />

  <div class="flex flex-wrap items-center justify-end gap-1.5">
    <button type="button" class="btn" onclick={() => appStore.closeModal()}>Cancel</button>
    <button type="submit" class="btn btn-primary" disabled={saving}>Create Memory</button>
  </div>
</form>
