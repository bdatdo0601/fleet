<script lang="ts">
  import { type BriefingLinkEntry, groupBriefingLinks } from "../../lib/chat/briefingLinks";
  import type { ExternalLink } from "../../lib/externalLinks";

  interface Props {
    links?: readonly ExternalLink[];
    busy?: boolean;
    compact?: boolean;
    onDropLink?: (link: ExternalLink, fullLabel: string) => Promise<void> | void;
  }

  let { links = [], busy = false, compact = false, onDropLink }: Props = $props();

  let showAll = $state(false);

  const groups = $derived(groupBriefingLinks(links));
  const flatEntries = $derived(groups.flatMap((g) => g.entries));
  const visibleFlat = $derived(showAll ? flatEntries : flatEntries.slice(0, 4));
  const hiddenFlatCount = $derived(Math.max(0, flatEntries.length - visibleFlat.length));
  const showHeadings = $derived(groups.length > 1 || (groups[0]?.entries.length ?? 0) > 1);

  function entryKey(entry: BriefingLinkEntry) {
    return entry.resolved.webHref || entry.resolved.appHref;
  }
</script>

{#if groups.length > 0}
  {#if compact && !onDropLink}
    <section class="flex flex-wrap items-center gap-1.5 min-w-0" aria-label="Briefing links">
      {#each visibleFlat as entry (entryKey(entry))}
        <a
          href={entry.resolved.primaryHref}
          target={entry.resolved.isNativeApp ? undefined : "_blank"}
          rel={entry.resolved.isNativeApp ? undefined : "noopener noreferrer"}
          title={entry.resolved.webHref || entry.resolved.title}
          class="inline-flex items-center gap-1 px-2 py-0.5 rounded-full border border-border-subtle bg-surface-alt/70 text-[11px] font-medium text-text hover:text-accent-text no-underline max-w-full min-w-0"
        >
          <span class="truncate max-w-[180px]">{entry.fullLabel}</span>{#if entry.count > 1}<span class="text-[10px] text-text-soft shrink-0">· {entry.count}</span>{/if}
          <span class="text-[10px] text-text-soft shrink-0" aria-hidden="true">↗</span>
        </a>
      {/each}
      {#if hiddenFlatCount > 0}
        <button
          type="button"
          class="px-2 py-0.5 rounded-full border border-border-subtle bg-surface text-[11px] font-medium text-text-muted hover:text-text cursor-pointer"
          onclick={() => {
            showAll = true;
          }}
        >
          +{hiddenFlatCount}
        </button>
      {/if}
    </section>
  {:else}
    <section class="flex flex-col gap-1.5 min-w-0" aria-label="Briefing links">
      {#each groups as group (group.key)}
        <div class="flex flex-col gap-0.5 min-w-0">
          {#if showHeadings}
            <h4 class="m-0 text-[10.5px] font-semibold uppercase tracking-[0.04em] text-text-soft">
              {group.label}{group.entries.length > 1 ? ` · ${group.entries.length}` : ""}
            </h4>
          {/if}
          <ul class="m-0 p-0 list-none flex flex-col gap-0.5 min-w-0">
            {#each group.entries as entry (entryKey(entry))}
              <li class="flex items-start justify-between gap-2 rounded-[5px] hover:bg-surface-alt/50 px-1 py-0.5 min-w-0">
                <a
                  href={entry.resolved.primaryHref}
                  target={entry.resolved.isNativeApp ? undefined : "_blank"}
                  rel={entry.resolved.isNativeApp ? undefined : "noopener noreferrer"}
                  title={entry.resolved.webHref || entry.resolved.title}
                  class="min-w-0 flex-1 text-accent-text hover:underline wrap-anywhere break-words"
                >
                  {entry.fullLabel}{#if entry.count > 1}<span class="text-[10px] text-text-soft"> · {entry.count}</span>{/if}<span class="text-[10px] text-text-soft" aria-hidden="true"> ↗</span>
                </a>
                {#if onDropLink}
                  <button
                    type="button"
                    class="shrink-0 bg-transparent border-0 px-1 py-0 text-[11px] leading-none text-text-soft hover:text-danger-text cursor-pointer"
                    aria-label={`Remove link ${entry.fullLabel}`}
                    title="Remove link from digest & teach triage"
                    disabled={busy}
                    onclick={() => void onDropLink(entry.link, entry.fullLabel)}
                  >
                    ×
                  </button>
                {/if}
              </li>
            {/each}
          </ul>
        </div>
      {/each}
    </section>
  {/if}
{/if}
