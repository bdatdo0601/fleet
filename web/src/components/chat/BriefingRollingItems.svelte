<script lang="ts">
  import type { BriefingItem } from "../../lib/chat/briefingGroups";
  import { sanitizeExternalWebUrl } from "../../lib/externalLinks";

  interface Props {
    item: BriefingItem;
    busy?: boolean;
    onDropItem: (opts: {
      itemText?: string;
      itemUrl?: string;
      itemTitle?: string;
    }) => Promise<void> | void;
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

{#if item.external_links && item.external_links.length > 0}
  <div class="flex flex-wrap items-center gap-1.5">
    {#each item.external_links as link (`${link.url}:${link.label || ""}`)}
      {@const safeUrl = sanitizeExternalWebUrl(link.url)}
      {#if safeUrl}
        <span class="inline-flex items-center gap-1 rounded-full border border-border-subtle bg-surface-alt/60 px-2 py-[1px] text-[10.5px] max-w-full">
          <a
            href={safeUrl}
            target="_blank"
            rel="noopener noreferrer"
            class="text-accent-text hover:underline truncate max-w-[200px]"
          >
            {link.label || safeUrl}
          </a>
          <button
            type="button"
            class="bg-transparent border-0 p-0 text-[11px] leading-none text-text-soft hover:text-danger-text cursor-pointer"
            aria-label="Remove link"
            title="Remove link from digest"
            disabled={busy}
            onclick={() => void onDropItem({ itemUrl: link.url, itemTitle: link.label || link.url })}
          >
            ×
          </button>
        </span>
      {/if}
    {/each}
  </div>
{/if}
