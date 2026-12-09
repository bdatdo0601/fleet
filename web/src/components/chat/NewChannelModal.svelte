<script lang="ts">
  import { api } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import Field from "../Field.svelte";

  interface Props {
    onCreated?: (channelId: string) => void;
  }

  let { onCreated }: Props = $props();
  let channelSlug = $state("");
  let defaultModel = $state("");
  let creating = $state(false);

  async function submit(ev: SubmitEvent) {
    ev.preventDefault();
    creating = true;

    try {
      const res = await api<{ channel?: { id: string } }>("POST", "/v1/assistant/channels", {
        id: channelSlug.trim(),
        model: defaultModel.trim(),
      });

      const newId = res?.channel?.id || channelSlug.trim();
      appStore.closeModal();

      if (newId) {
        onCreated?.(newId);
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to create channel", "error");
    } finally {
      creating = false;
    }
  }
</script>

<form class="flex flex-col gap-3 min-w-0" onsubmit={submit}>
  <Field label="Channel Slug">
    {#snippet children(id)}
      <input {id} type="text" placeholder="e.g. research" bind:value={channelSlug} />
    {/snippet}
  </Field>
  <Field label="Default Model (optional)">
    {#snippet children(id)}
      <input {id} type="text" placeholder="optional model slug" bind:value={defaultModel} />
    {/snippet}
  </Field>
  <div class="flex flex-wrap items-center gap-1.5 justify-end">
    <button type="button" class="btn" onclick={() => appStore.closeModal()}>Cancel</button>
    <button type="submit" class="btn btn-primary" disabled={creating}>Create</button>
  </div>
</form>
