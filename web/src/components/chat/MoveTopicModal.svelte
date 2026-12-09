<script lang="ts">
  import type { TopicRecord } from "../../lib/chat/topics";
  import { appStore } from "../../lib/stores/app.svelte";
  import Field from "../Field.svelte";

  interface Props {
    choices: TopicRecord[];
    onMove: (targetTopicId: string) => Promise<void> | void;
  }

  let { choices, onMove }: Props = $props();
  let selectedTopicId = $state("");
  let moving = $state(false);

  $effect(() => {
    if (!selectedTopicId && choices.length > 0) {
      selectedTopicId = choices[0].id;
    }
  });

  async function submit(ev: SubmitEvent) {
    ev.preventDefault();

    if (!selectedTopicId) {
      return;
    }

    moving = true;

    try {
      appStore.closeModal();
      await onMove(selectedTopicId);
    } finally {
      moving = false;
    }
  }
</script>

<form class="flex flex-col gap-3 min-w-0" onsubmit={submit}>
  <Field label="Destination Topic">
    {#snippet children(id)}
      <select {id} bind:value={selectedTopicId}>
        {#each choices as t (t.id)}
          <option value={t.id}>
            {t.channel_id ? `[#${t.channel_id}] ` : ''}{t.title} (${t.slug})
          </option>
        {/each}
      </select>
    {/snippet}
  </Field>
  <div class="flex flex-wrap items-center gap-1.5 justify-end">
    <button type="button" class="btn" onclick={() => appStore.closeModal()}>Cancel</button>
    <button type="submit" class="btn btn-primary" disabled={moving}>Move</button>
  </div>
</form>
