<script lang="ts">
  import { relTime } from "../../lib/api";
  import type { MemoryEvidence } from "../../lib/memoryV2";
  import { appStore } from "../../lib/stores/app.svelte";
  import Badge from "../Badge.svelte";

  interface Props {
    evidence: MemoryEvidence[];
    loading?: boolean;
  }

  let { evidence, loading = false }: Props = $props();

  function openSource(ev: MemoryEvidence) {
    if (ev.channel_id) {
      const hash = ev.topic_id
        ? `#chat/${encodeURIComponent(ev.channel_id)}?topic=${encodeURIComponent(ev.topic_id)}`
        : `#chat/${encodeURIComponent(ev.channel_id)}`;

      appStore.closeModal();
      appStore.navigate(hash);
    }
  }
</script>

<div class="bg-surface border border-border-subtle rounded-[12px] px-4 py-3.5 min-w-0 shadow-card max-md:p-3 mt-1">
  <h3 class="mt-0 mb-2 text-[14px] font-semibold text-text">{`Evidence Spans (${evidence.length})`}</h3>
  {#if loading}
    <div class="text-xs text-text-soft">Loading evidence…</div>
  {:else if evidence.length === 0}
    <div class="text-xs text-text-soft">No linked evidence spans recorded for this entry.</div>
  {:else}
    <div class="grid gap-2">
      {#each evidence as ev (ev.id)}
        <div class="border border-border-subtle rounded-[8px] px-3 py-2 bg-surface-alt grid gap-1">
          <div class="flex flex-wrap items-center justify-between gap-1.5">
            <div class="flex flex-wrap items-center gap-1.5">
              <Badge text={ev.source_kind} variant="info" />
              <Badge text={`r${ev.revision}`} variant="neutral" />
              {#if ev.observation_id}
                <Badge text={`obs #${ev.observation_id}`} variant="neutral" />
              {/if}
              {#if ev.session_id}
                <span class="font-mono text-[11px] text-text-soft">{ev.session_id}</span>
              {/if}
            </div>
            <div class="flex items-center gap-2">
              <span class="text-[11px] text-text-soft">{relTime(ev.created_at)}</span>
              {#if ev.channel_id}
                <button
                  type="button"
                  class="btn btn-sm btn-ghost"
                  onclick={() => openSource(ev)}
                >
                  Open in #chat
                </button>
              {/if}
            </div>
          </div>
          {#if ev.excerpt}
            <p class="m-0 text-xs text-text whitespace-pre-wrap break-words">{ev.excerpt}</p>
          {/if}
        </div>
      {/each}
    </div>
  {/if}
</div>
