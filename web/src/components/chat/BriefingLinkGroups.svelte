<script lang="ts">
  import type { BriefingLinkGroup } from "../../lib/chat/briefingLinks";
  import type { ExternalLink } from "../../lib/externalLinks";

  interface Props {
    groups: BriefingLinkGroup[];
    busy?: boolean;
    onDropLink?: (link: ExternalLink, fullLabel: string) => Promise<void> | void;
  }

  let { groups, busy = false, onDropLink }: Props = $props();
</script>

{#if groups.length > 0}
  <section class="flex flex-col gap-2 min-w-0" aria-label="Briefing links">
    {#each groups as group (group.key)}
      <div class="min-w-0">
        <h4 class="m-0 text-[10.5px] font-semibold uppercase tracking-[0.04em] text-text-soft wrap-anywhere">
          {group.label}{group.entries.length > 1 ? ` · ${group.entries.length}` : ""}
        </h4>
        <ul class="m-0 p-0 list-none divide-y divide-border-subtle">
          {#each group.entries as entry (entry.resolved.webHref || entry.resolved.appHref)}
            {@const target = entry.resolved}
            {@const alternate = target.isNativeApp ? target.webHref : target.appHref}
            <li class="flex items-center gap-2 min-w-0 hover:bg-surface-alt/50">
              <a
                href={target.primaryHref}
                target={target.isNativeApp ? undefined : "_blank"}
                rel={target.isNativeApp ? undefined : "noopener noreferrer"}
                title={target.webHref || target.title}
                class="flex items-center gap-1.5 py-1 max-md:min-h-10 min-w-0 flex-1 text-accent-text hover:underline"
              >
                <span aria-hidden="true">↗</span>
                <span class="min-w-0 wrap-anywhere">{entry.fullLabel}</span>
              </a>
              {#if alternate}
                <a
                  href={alternate}
                  target={target.isNativeApp ? "_blank" : undefined}
                  rel={target.isNativeApp ? "noopener noreferrer" : undefined}
                  aria-label={`${entry.fullLabel} (${target.isNativeApp ? "Open in browser" : "Open in app"})`}
                  class="inline-flex items-center justify-center max-md:size-10 text-[11px] text-text-muted hover:underline shrink-0"
                >
                  {target.isNativeApp ? "Web" : "App"}
                </a>
              {/if}
              {#if onDropLink}
                <button
                  type="button"
                  class="shrink-0 bg-transparent border-0 size-6 max-md:size-10 text-text-soft hover:text-danger-text cursor-pointer"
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
