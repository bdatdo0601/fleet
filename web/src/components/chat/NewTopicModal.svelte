<script lang="ts">
  import { api } from "../../lib/api";
  import { appStore } from "../../lib/stores/app.svelte";
  import Field from "../Field.svelte";

  interface ChannelChoice {
    id: string;
    title?: string;
  }

  interface Props {
    channelChoices: ChannelChoice[];
    defaultChannel: string;
    onCreated?: (channelId: string, topicId: string) => Promise<void> | void;
  }

  let { channelChoices, defaultChannel, onCreated }: Props = $props();
  let selectedChannel = $state("");
  let title = $state("");
  let incognito = $state(false);
  let creating = $state(false);

  $effect(() => {
    if (!selectedChannel) {
      selectedChannel = defaultChannel || channelChoices[0]?.id || "general";
    }
  });

  async function submit(ev: SubmitEvent) {
    ev.preventDefault();
    const targetCh = selectedChannel || defaultChannel || "general";
    creating = true;

    try {
      const base = {
        channel: targetCh,
        title: title.trim(),
      };

      const payload = incognito ? { ...base, incognito: true } : base;

      const res = await api<{ topic?: { id?: string } }>("POST", "/v1/assistant/topics", payload);

      appStore.closeModal();
      await onCreated?.(targetCh, res?.topic?.id || "");
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to create topic", "error");
    } finally {
      creating = false;
    }
  }
</script>

<form class="flex flex-col gap-3 min-w-0" onsubmit={submit}>
  <Field label="Channel">
    {#snippet children(id)}
      <select {id} aria-label="Channel" bind:value={selectedChannel}>
        {#each channelChoices as ch (ch.id)}
          <option value={ch.id}>#{ch.id}</option>
        {/each}
      </select>
    {/snippet}
  </Field>
  <Field label="Topic Title">
    {#snippet children(id)}
      <input {id} type="text" placeholder="e.g. TLS cert renewal" bind:value={title} />
    {/snippet}
  </Field>
  <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
    <input
      type="checkbox"
      class="w-[16px] h-[16px] accent-accent cursor-pointer"
      bind:checked={incognito}
    />
    <span>Incognito (immutable — excluded from memory extraction &amp; cross-topic recall)</span>
  </label>
  <div class="flex flex-wrap items-center gap-1.5 justify-end">
    <button type="button" class="btn" onclick={() => appStore.closeModal()}>Cancel</button>
    <button type="submit" class="btn btn-primary" disabled={creating}>Create &amp; Focus</button>
  </div>
</form>
