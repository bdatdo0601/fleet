<script lang="ts">
  import type { Snippet } from 'svelte';
  import { MEMORY_KINDS } from '../../lib/memoryV2';
  import { handleFormTextareaKeydown } from '../../lib/textareaSubmit';
  import Field from '../Field.svelte';

  interface Props {
    kind: string;
    tier: string;
    summary: string;
    body: string;
    locked: boolean;
    enqueueCurate: boolean;
    includeAutoTier?: boolean;
    summaryPlaceholder?: string;
    bodyPlaceholder?: string;
    bodyRows?: number;
    lockedLabel?: string;
    enqueueLabel?: string;
    inlineCheckboxes?: boolean;
    extraAfterKindTier?: Snippet;
  }

  let {
    kind = $bindable(),
    tier = $bindable(),
    summary = $bindable(),
    body = $bindable(),
    locked = $bindable(),
    enqueueCurate = $bindable(),
    includeAutoTier = false,
    summaryPlaceholder = '',
    bodyPlaceholder = '',
    bodyRows = 8,
    lockedLabel = 'Locked',
    enqueueLabel = 'Enqueue curate',
    inlineCheckboxes = false,
    extraAfterKindTier,
  }: Props = $props();

  const checkboxCls = 'w-[17px] h-[17px] flex-none accent-accent cursor-pointer';
</script>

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
        {#if includeAutoTier}
          <option value="">(auto: always for global pref/feedback)</option>
        {/if}
        <option value="always">always</option>
        <option value="searchable">searchable</option>
      </select>
    {/snippet}
  </Field>
</div>

{#if extraAfterKindTier}
  {@render extraAfterKindTier()}
{/if}

<Field label="Summary">
  {#snippet children(controlId)}
    <input
      id={controlId}
      type="text"
      placeholder={summaryPlaceholder || undefined}
      bind:value={summary}
    />
  {/snippet}
</Field>

<Field label="Body">
  {#snippet children(controlId)}
    <textarea
      id={controlId}
      rows={bodyRows}
      placeholder={bodyPlaceholder || undefined}
      bind:value={body}
      onkeydown={handleFormTextareaKeydown}
    ></textarea>
  {/snippet}
</Field>

{#if inlineCheckboxes}
  <div class="flex flex-wrap items-center gap-1.5">
    <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
      <input type="checkbox" class={checkboxCls} bind:checked={locked} />
      {lockedLabel}
    </label>
    <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
      <input type="checkbox" class={checkboxCls} bind:checked={enqueueCurate} />
      {enqueueLabel}
    </label>
  </div>
{:else}
  <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
    <input type="checkbox" class={checkboxCls} bind:checked={locked} />
    {lockedLabel}
  </label>
  <label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
    <input type="checkbox" class={checkboxCls} bind:checked={enqueueCurate} />
    {enqueueLabel}
  </label>
{/if}
