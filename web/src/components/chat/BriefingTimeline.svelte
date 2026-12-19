<script lang="ts">
  import { relTime } from "../../lib/api";
  import { readErrorMessage } from "../../lib/decode";
  import { fetchBriefingDigests } from "../../lib/triageRulesApi";
  import type { BriefingDigestLink } from "../../lib/triageTypes";
  import Badge from "../Badge.svelte";

  interface Props {
    briefingId: string;
    count: number;
    showAll?: boolean;
  }

  let { briefingId, count, showAll = false }: Props = $props();

  let open = $state(false);
  let loading = $state(false);
  let loaded = $state(false);
  let error = $state("");
  let digests = $state<BriefingDigestLink[]>([]);
  let expandedIds = $state<Record<string, boolean>>({});

  async function load() {
    if (loaded || loading) {
      return;
    }

    loading = true;
    error = "";

    try {
      const res = await fetchBriefingDigests(briefingId);
      digests = Array.isArray(res?.digests) ? res.digests : [];
      loaded = true;
    } catch (err) {
      error = readErrorMessage(err);
    } finally {
      loading = false;
    }
  }

  function toggleOpen() {
    open = !open;

    if (open) {
      void load();
    }
  }

  function entryKey(link: BriefingDigestLink) {
    return `${link.digest_id}:${link.linked_at}`;
  }

  function sourceFacts(link: BriefingDigestLink) {
    return link.packet_summary?.facts ?? [];
  }

  function hasSourceText(link: BriefingDigestLink) {
    return Boolean(link.summary?.trim() || link.packet_summary?.headline || sourceFacts(link).length > 0);
  }

  $effect(() => {
    if (showAll) {
      void load();
    }
  });
</script>

<div class="flex flex-col gap-1">
  {#if !showAll}
    <button
      type="button"
      class="self-start bg-transparent border-0 p-0 text-[11px] font-medium text-accent-text hover:underline cursor-pointer"
      aria-expanded={open ? "true" : "false"}
      onclick={toggleOpen}
    >
      {open ? "▾" : "▸"} Timeline ({count} Digest{count === 1 ? "" : "s"})
    </button>
  {/if}

  {#if open || showAll}
    <div class="rounded-[6px] border border-border-subtle bg-surface-alt/50 px-2 py-1.5 flex flex-col gap-1.5 text-[11px] min-w-0">
      {#if loading}
        <span class="text-text-soft">Loading linked Digests…</span>
      {:else if error}
        <span class="text-danger-text">{error}</span>
      {:else if loaded && digests.length === 0}
        <span class="text-text-soft">No linked Digest packets recorded.</span>
      {:else}
        {#each digests as link (entryKey(link))}
          {@const key = entryKey(link)}
          {@const textOpen = showAll || Boolean(expandedIds[key])}
          <div class="flex flex-col gap-1 min-w-0">
            <div class="flex items-start justify-between gap-1.5 min-w-0">
              <div class="flex flex-wrap items-center gap-1 min-w-0 flex-1">
                <Badge text={link.role} variant="neutral" />
                {#if link.category}
                  <Badge text={link.category} variant="neutral" />
                {/if}
                {#if link.trusted === false}
                  <Badge text="untrusted" variant="warn" />
                {/if}
                <span class="text-text min-w-0 wrap-anywhere break-words">{link.title || link.digest_id}</span>
                {#if link.triage_outcome}
                  <span class="text-text-soft">({link.triage_outcome})</span>
                {/if}
              </div>
              <span class="font-mono text-[10.5px] text-text-soft shrink-0">{relTime(link.linked_at)}</span>
            </div>

            {#if hasSourceText(link)}
              {#if !showAll}
                <button
                  type="button"
                  class="self-start bg-transparent border-0 p-0 text-[10.5px] text-text-soft hover:text-text cursor-pointer"
                  aria-expanded={textOpen ? "true" : "false"}
                  onclick={() => {
                    expandedIds = { ...expandedIds, [key]: !textOpen };
                  }}
                >
                  {textOpen ? "Hide source text" : "Show source text"}
                </button>
              {/if}
              {#if textOpen}
                <div class="pl-2 border-l-2 border-border-subtle flex flex-col gap-1 text-text-muted min-w-0">
                  {#if link.packet_summary?.headline && link.packet_summary.headline !== link.title}
                    <div class="font-medium text-text wrap-anywhere">{link.packet_summary.headline}</div>
                  {/if}
                  {#if link.summary?.trim()}
                    <div class="whitespace-pre-wrap wrap-anywhere break-words">{link.summary}</div>
                  {/if}
                  {#if sourceFacts(link).length > 0}
                    <ul class="m-0 pl-4 list-disc flex flex-col gap-0.5 wrap-anywhere">
                      {#each sourceFacts(link) as fact, idx (`${idx}:${fact}`)}
                        <li>{fact}</li>
                      {/each}
                    </ul>
                  {/if}
                </div>
              {/if}
            {/if}
          </div>
        {/each}
      {/if}
    </div>
  {/if}
</div>
