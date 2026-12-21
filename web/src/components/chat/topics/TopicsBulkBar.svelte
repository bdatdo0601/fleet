<script lang="ts">
  import { resolveTopicTone, topicDotClass } from "../../../lib/chat/topics";
  import { getTopicsDrawerContext } from "./topicsDrawerHelpers";

  const ctx = getTopicsDrawerContext();

  let mergeOpen = $state(false);
  let targetTopicId = $state("");
  let mergedTitle = $state("");
  let busy = $state(false);

  const effectiveTargetId = $derived(
    ctx.selectedTopics.some((t) => t.id === targetTopicId)
      ? targetTopicId
      : ctx.selectedTopics[0]?.id || "",
  );

  const canMerge = $derived(ctx.selectedTopics.length >= 2 && Boolean(ctx.onMergeTopicsBatch));

  async function submitMerge() {
    if (!(ctx.onMergeTopicsBatch && canMerge && effectiveTargetId) || busy) {
      return;
    }

    const sourceIDs = ctx.selectedTopics.flatMap((t) =>
      t.id !== effectiveTargetId ? [t.id] : [],
    );

    if (sourceIDs.length === 0) {
      return;
    }

    busy = true;

    try {
      await ctx.onMergeTopicsBatch(sourceIDs, effectiveTargetId, mergedTitle.trim());
      mergeOpen = false;
      mergedTitle = "";
      ctx.clearSelection();
    } finally {
      busy = false;
    }
  }

  async function submitStatus(status: "done" | "archived") {
    if (!ctx.onBatchStatus || ctx.selectedTopics.length === 0 || busy) {
      return;
    }

    busy = true;

    try {
      await ctx.onBatchStatus(
        ctx.selectedTopics.map((t) => t.id),
        status,
      );
      mergeOpen = false;
      ctx.clearSelection();
    } finally {
      busy = false;
    }
  }
</script>

{#if ctx.selectedTopics.length > 0}
  <div class="border-t border-border bg-surface px-3 py-2 flex flex-col gap-2">
    {#if mergeOpen && canMerge}
      <div class="p-2 rounded-[8px] border border-border bg-bg flex flex-col gap-1.5">
        <div class="text-xs font-medium text-text-muted">Merge {ctx.selectedTopics.length} topics into:</div>
        <div class="max-h-36 overflow-y-auto flex flex-col gap-1">
          {#each ctx.selectedTopics as cand (cand.id)}
            {@const tone = resolveTopicTone(cand.id)}
            <button
              type="button"
              class={`flex items-center gap-[6px] w-full border rounded-[5px] px-2 py-1 text-left text-xs cursor-pointer [font:inherit] [&[data-topic-tone]]:border-l-[3px] [&[data-topic-tone]]:border-l-topic-accent ${
                effectiveTargetId === cand.id
                  ? "border-accent bg-accent-soft text-text"
                  : "border-border-subtle bg-surface text-text hover:bg-surface-alt"
              }`}
              data-topic-tone={tone >= 0 ? String(tone) : undefined}
              onclick={() => (targetTopicId = cand.id)}
            >
              <span class={topicDotClass(cand.attention_state)}></span>
              {#if cand.channel_id}
                <span class="px-1.5 py-[1px] rounded-full border border-border font-mono text-[10.5px] text-text-muted">
                  #{cand.channel_id}
                </span>
              {/if}
              <span class="flex-1 min-w-0 truncate">{cand.title || cand.slug}</span>
            </button>
          {/each}
        </div>
        <input
          type="text"
          class="w-full px-2 py-1 text-xs rounded-[6px] border border-border-strong bg-surface text-text max-[768px]:text-[16px]"
          bind:value={mergedTitle}
          placeholder="Optional merged title (keep target title if empty)"
          aria-label="Merged topic title"
        />
        <div class="flex items-center justify-end gap-1.5">
          <button type="button" class="btn btn-sm max-[768px]:min-h-9" disabled={busy} onclick={() => (mergeOpen = false)}>
            Cancel
          </button>
          <button type="button" class="btn btn-sm btn-primary max-[768px]:min-h-9" disabled={busy} onclick={() => void submitMerge()}>
            Confirm Merge
          </button>
        </div>
      </div>
    {/if}

    <div class="flex flex-wrap items-center justify-between gap-1.5">
      <span class="text-xs font-medium text-text-muted">{ctx.selectedTopics.length} selected</span>
      <div class="flex flex-wrap items-center gap-1.5">
        {#if ctx.onMergeTopicsBatch}
          <button
            type="button"
            class="btn btn-sm btn-primary max-[768px]:min-h-9"
            disabled={!canMerge || busy}
            title={canMerge ? "Merge selected topics into one" : "Select at least 2 topics to merge"}
            onclick={() => (mergeOpen = !mergeOpen)}
          >
            Merge ({ctx.selectedTopics.length})
          </button>
        {/if}
        {#if ctx.onBatchStatus}
          <button type="button" class="btn btn-sm max-[768px]:min-h-9" disabled={busy} onclick={() => void submitStatus("done")}>
            ✓ Done ({ctx.selectedTopics.length})
          </button>
          <button type="button" class="btn btn-sm max-[768px]:min-h-9" disabled={busy} onclick={() => void submitStatus("archived")}>
            Archive ({ctx.selectedTopics.length})
          </button>
        {/if}
        <button
          type="button"
          class="btn btn-sm max-[768px]:min-h-9"
          disabled={busy}
          onclick={() => {
            mergeOpen = false;
            ctx.clearSelection();
          }}
        >
          Clear
        </button>
      </div>
    </div>
  </div>
{/if}
