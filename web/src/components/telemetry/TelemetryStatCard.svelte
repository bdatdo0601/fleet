<script lang="ts">
  import type { Snippet } from 'svelte';
  import Card from '../ui/Card.svelte';

  interface Props {
    label: string;
    value?: string;
    detail?: string;
    compactValue?: boolean;
    accentClass?: string;
    detailClass?: string;
    valueContent?: Snippet;
    detailContent?: Snippet;
    children?: Snippet;
  }

  let {
    label,
    value = '',
    detail = '',
    compactValue = false,
    accentClass = '',
    detailClass = 'mt-2 text-[11.5px] tabular-nums text-text-soft',
    valueContent,
    detailContent,
    children,
  }: Props = $props();
</script>

<Card className={accentClass}>
  <div class="text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft">{label}</div>

  {#if valueContent}
    {@render valueContent()}
  {:else}
    <div
      class={`mt-1 font-mono font-bold tabular-nums text-text ${compactValue ? 'text-[18px] tracking-[-0.01em]' : 'text-[24px] tracking-[-0.02em]'}`}
    >
      {value}
    </div>
  {/if}

  {#if children}
    {@render children()}
  {/if}

  {#if detailContent}
    <div class={detailClass}>
      {@render detailContent()}
    </div>
  {:else if detail}
    <div class={detailClass}>{detail}</div>
  {/if}
</Card>
