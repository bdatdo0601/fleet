<script lang="ts">
  import type { BriefingItem } from "../../lib/chat/briefingGroups";

  interface Props {
    item: BriefingItem;
    busy?: boolean;
    onDropItem: (opts: { itemText?: string; itemTitle?: string }) => Promise<void> | void;
  }

  let { item, busy = false, onDropItem }: Props = $props();
</script>

{#if item.facts && item.facts.length > 0}
  <ul class="m-0 pl-0 list-none flex flex-col gap-1 text-text-muted wrap-anywhere">
    {#each item.facts as fact, idx (`${idx}:${fact}`)}
      <li class="flex items-start justify-between gap-2 rounded-[5px] hover:bg-surface-alt/50 px-1 py-0.5">
        <span class="min-w-0 flex-1">· {fact}</span>
        <button
          type="button"
          class="shrink-0 bg-transparent border-0 px-1 py-0 text-[11px] leading-none text-text-soft hover:text-danger-text cursor-pointer"
          aria-label="Less like this"
          title="Remove from digest & teach triage"
          disabled={busy}
          onclick={() => void onDropItem({ itemText: fact, itemTitle: fact })}
        >
          ×
        </button>
      </li>
    {/each}
  </ul>
{/if}
