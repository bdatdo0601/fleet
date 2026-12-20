<script module lang="ts">
  export { openNewMemoryModal } from "../../lib/memoryModals";
</script>

<script lang="ts">
  import { untrack } from "svelte";
  import { api } from "../../lib/api";
  import type { MemoryEntry } from "../../lib/memory";
  import { MEMORY_KINDS, MEMORY_SCOPE_SUGGESTIONS } from "../../lib/memoryV2";
  import { appStore } from "../../lib/stores/app.svelte";
  import { handleFormTextareaKeydown } from "../../lib/textareaSubmit";
  import Field from "../Field.svelte";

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

  <div class="grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0">
    <Field label="Kind">
      {#snippet children(controlId)}
        <select id={controlId} bind:value={kind}>
          {#each MEMORY_KINDS as k (k)}
            <option value={k}>{k}</option>
          {/each}
        </select>
      {/snippet}
    </Field>

    <Field label="Tier">
      {#snippet children(controlId)}
        <select id={controlId} bind:value={tier}>
          <option value="">(auto: always for global pref/feedback)</option>
          <option value="always">always</option>
          <option value="searchable">searchable</option>
        </select>
      {/snippet}
    </Field>
  </div>

  <Field label="Summary">
    {#snippet children(controlId)}
      <input
        id={controlId}
        type="text"
        placeholder="Optional 1-line summary (derived if blank)"
        bind:value={summary}
      />
    {/snippet}
  </Field>

  <Field label="Body">
    {#snippet children(controlId)}
      <textarea
        id={controlId}
        rows={7}
        placeholder="Memory body…"
        bind:value={body}
        onkeydown={handleFormTextareaKeydown}
      ></textarea>
    {/snippet}
  </Field>

  <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
    <input
      type="checkbox"
      class="w-[17px] h-[17px] flex-none accent-accent cursor-pointer"
      bind:checked={locked}
    />
    Lock against automated edits
  </label>

  <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
    <input
      type="checkbox"
      class="w-[17px] h-[17px] flex-none accent-accent cursor-pointer"
      bind:checked={enqueueCurate}
    />
    Enqueue for LLM curator
  </label>

  <div class="flex flex-wrap items-center justify-end gap-1.5">
    <button type="button" class="btn" onclick={() => appStore.closeModal()}>Cancel</button>
    <button type="submit" class="btn btn-primary" disabled={saving}>Create Memory</button>
  </div>
</form>
