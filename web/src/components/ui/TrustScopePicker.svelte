<script lang="ts">
  interface Props {
    actorLabel: string;
    categoryLabel: string;
    promptText?: string;
    compact?: boolean;
    busy?: boolean;
    onSelect: (scope: 'actor' | 'category') => void | Promise<void>;
    onCancel: () => void;
  }

  let {
    actorLabel,
    categoryLabel,
    promptText = '',
    compact = false,
    busy = false,
    onSelect,
    onCancel,
  }: Props = $props();
</script>

<div
  class={compact
    ? 'flex flex-wrap items-center gap-1 shrink-0'
    : 'mt-0.5 px-3 py-2 border border-border-subtle rounded-[10px] bg-surface flex flex-wrap items-center gap-2 text-xs'}
>
  {#if promptText}
    <span class="text-text-soft">{promptText}</span>
  {/if}
  <button
    type="button"
    class={compact ? 'btn btn-sm' : 'btn btn-sm btn-primary'}
    disabled={busy}
    onclick={() => void onSelect('actor')}
  >
    {actorLabel}
  </button>
  <button
    type="button"
    class="btn btn-sm"
    disabled={busy}
    onclick={() => void onSelect('category')}
  >
    {categoryLabel}
  </button>
  <button type="button" class="btn btn-sm" disabled={busy} onclick={onCancel}>
    Cancel
  </button>
</div>
