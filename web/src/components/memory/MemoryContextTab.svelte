<script lang="ts">
  import type { MemoryContextResponse } from "../../lib/memory";
  import { CODE_PRE_CLS, chipCls } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import CopyButton from "../CopyButton.svelte";
  import Field from "../Field.svelte";
  import Section from "../Section.svelte";
  import Card from "../ui/Card.svelte";

  interface Props {
    repoChoices: string[];
    ctxMode: "coding" | "assistant";
    ctxChannel: string;
    ctxRepo: string;
    ctxDevice: string;
    ctxResult: MemoryContextResponse | null;
    ctxLoading: boolean;
    onPreview: () => void;
  }

  let {
    repoChoices,
    ctxMode = $bindable(),
    ctxChannel = $bindable(),
    ctxRepo = $bindable(),
    ctxDevice = $bindable(),
    ctxResult,
    ctxLoading,
    onPreview,
  }: Props = $props();

  const budgetBytes = $derived(ctxMode === "assistant" ? 6144 : 3500);
  const usedBytes = $derived(ctxResult?.rendered.length ?? 0);
</script>

<Section title="Context Preview">
  <Card className="grid gap-3">
    <fieldset class="flex flex-wrap items-center gap-1.5 border-0 p-0 m-0" aria-label="Context preview mode">
      <button type="button" class={chipCls(ctxMode === "assistant")} onclick={() => { ctxMode = "assistant"; onPreview(); }}>
        Assistant (#channel)
      </button>
      <button type="button" class={chipCls(ctxMode === "coding")} onclick={() => { ctxMode = "coding"; onPreview(); }}>
        Coding Agent (repo + device)
      </button>
    </fieldset>

    {#if ctxMode === "assistant"}
      <Field label="Channel">
        {#snippet children(controlId)}
          <input id={controlId} type="text" placeholder="general" bind:value={ctxChannel} />
        {/snippet}
      </Field>
    {:else}
      <datalist id="ctx-repos">
        {#each repoChoices as r (r)}
          <option value={r}></option>
        {/each}
      </datalist>
      <div class="grid grid-cols-[repeat(auto-fit,minmax(min(200px,100%),1fr))] gap-3 [&>*]:min-w-0">
        <Field label="Repo">
          {#snippet children(controlId)}
            <input id={controlId} type="text" list="ctx-repos" placeholder="repo slug (e.g. fleet)" bind:value={ctxRepo} />
          {/snippet}
        </Field>
        <Field label="Device">
          {#snippet children(controlId)}
            <input id={controlId} type="text" placeholder="device name" bind:value={ctxDevice} />
          {/snippet}
        </Field>
      </div>
    {/if}

    <div class="flex flex-wrap items-center justify-end gap-1.5">
      <button type="button" class="btn btn-primary" disabled={ctxLoading} onclick={onPreview}>
        Preview Context
      </button>
    </div>
  </Card>

  <div class="mt-3">
    {#if ctxResult}
      <Card as="article">
        <div class="flex flex-wrap items-center justify-between gap-1.5 mb-2">
          <div class="flex flex-wrap items-center gap-1.5">
            <Badge text={`always: ${ctxResult.always_count}`} variant="info" />
            <Badge text={`searchable: ${ctxResult.searchable_count}`} variant="neutral" />
            <Badge
              text={`${usedBytes} / ${budgetBytes} B`}
              variant={usedBytes > budgetBytes * 0.9 ? "warn" : "ok"}
            />
          </div>
          <CopyButton text={ctxResult.rendered} label="Copy Context" />
        </div>
        <div class="text-xs text-text-soft mb-2 font-mono">{`scopes: ${(ctxResult.scopes || []).join(", ")}`}</div>
        <pre class={CODE_PRE_CLS}>{ctxResult.rendered}</pre>
      </Card>
    {/if}
  </div>
</Section>
