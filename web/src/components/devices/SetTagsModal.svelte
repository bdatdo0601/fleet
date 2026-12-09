<script lang="ts">
  import type { DeviceRecord } from "../../lib/adminViews";
  import { api } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import Field from "../Field.svelte";

  interface Props {
    dev: DeviceRecord;
    onDone?: () => void;
  }

  let { dev, onDone }: Props = $props();

  let tagsInput = $state("");
  let submitting = $state(false);

  $effect(() => {
    tagsInput = (dev.tags || []).join(", ");
  });

  async function handleSubmit(ev: SubmitEvent) {
    ev.preventDefault();

    const tags = tagsInput
      .split(",")
      .map((t) => t.trim().toLowerCase())
      .filter(Boolean);

    submitting = true;

    try {
      const resp = await api<{ name?: string; tags?: string[] }>("POST", "/v1/set-tags", {
        name: dev.name,
        tags,
      });

      const updated = Array.isArray(resp.tags) ? resp.tags : tags;

      appStore.toast(
        updated.length > 0
          ? `${dev.name} tags set to ${updated.join(", ")}`
          : `${dev.name} tags cleared`,
        "ok",
      );
      appStore.closeModal();
      onDone?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : String(err), "error");
    } finally {
      submitting = false;
    }
  }
</script>

<form class="grid gap-3 min-w-0" onsubmit={handleSubmit}>
  <p class="m-0 text-text-soft text-[12px]">
    Assign explicit node tags for {dev.name} ({dev.ip}, {dev.kind}). Matching skills and tagged MCP
    tools push immediately to online fleet nodes.
  </p>

  <Field
    label="Node Tags (comma-separated)"
    hint="Lowercase alphanumeric tokens with - or _. Leave blank to clear all tags."
  >
    {#snippet children(id)}
      <input
        {id}
        type="text"
        autocomplete="off"
        placeholder="e.g. laptop, home, gpu"
        bind:value={tagsInput}
      />
    {/snippet}
  </Field>

  <div class="flex flex-wrap items-center justify-end gap-1.5">
    <button type="button" class="btn" onclick={() => appStore.closeModal()}>Cancel</button>
    <button type="submit" class="btn btn-primary" disabled={submitting}>Save Tags</button>
  </div>
</form>
