<script lang="ts">
  import { fetchTopicCompactions, type TopicCompaction } from "../../lib/memoryV2";

  interface Props {
    topicId: string;
  }

  let { topicId }: Props = $props();
  let adopted = $state<TopicCompaction | null>(null);
  let expanded = $state(false);

  $effect(() => {
    const tid = topicId.trim();

    if (!tid) {
      adopted = null;

      return;
    }

    const ac = new AbortController();

    void fetchTopicCompactions(tid, ac.signal)
      .then((rows) => {
        if (!ac.signal.aborted) {
          adopted = rows.find((r) => r.status === "adopted") ?? null;
        }
      })
      .catch(() => {
        if (!ac.signal.aborted) {
          adopted = null;
        }
      });

    return () => ac.abort();
  });
</script>

{#if adopted}
  <div class="my-2 px-3 py-2 rounded-[10px] border border-border-subtle bg-surface-alt text-xs">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <span class="text-text-soft font-mono">
        {`Compacted earlier messages (through msg #${adopted.through_msg_id} · ${adopted.source_tokens} -> ${adopted.summary_tokens} tok)`}
      </span>
      <button type="button" class="btn btn-sm btn-ghost" onclick={() => (expanded = !expanded)}>
        {expanded ? "Hide summary" : "View summary"}
      </button>
    </div>
    {#if expanded && adopted.summary_markdown}
      <pre class="mt-2 mb-0 font-mono text-[11px] whitespace-pre-wrap break-words text-text">{adopted.summary_markdown}</pre>
    {/if}
  </div>
{/if}
