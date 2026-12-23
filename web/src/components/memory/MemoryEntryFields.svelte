<script lang="ts">
  import type { Snippet } from 'svelte';
  import { MEMORY_KINDS } from '../../lib/memoryV2';
  import { handleFormTextareaKeydown } from '../../lib/textareaSubmit';
  import Field from '../Field.svelte';

  interface Props {
    kind: string;
    validUntil: string;
    summary: string;
    body: string;
    pinned: boolean;
    summaryPlaceholder?: string;
    bodyPlaceholder?: string;
    bodyRows?: number;
    pinnedLabel?: string;
    extraAfterKind?: Snippet;
  }

  let {
    kind = $bindable(),
    validUntil = $bindable(),
    summary = $bindable(),
    body = $bindable(),
    pinned = $bindable(),
    summaryPlaceholder = '',
    bodyPlaceholder = '',
    bodyRows = 7,
    pinnedLabel = 'Pin in stable prefix (exempt from decay and silent overwrites)',
    extraAfterKind,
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

  <Field label="Valid Until (optional TTL)">
    {#snippet children(controlId)}
      <input
        id={controlId}
        type="text"
        placeholder="YYYY-MM-DD or RFC3339 (for commitments)"
        bind:value={validUntil}
      />
    {/snippet}
  </Field>
</div>

{#if extraAfterKind}
  {@render extraAfterKind()}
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

<label class="inline-flex items-center gap-2 text-[13px] cursor-pointer">
  <input type="checkbox" class={checkboxCls} bind:checked={pinned} />
  <span>{pinnedLabel}</span>
</label>
