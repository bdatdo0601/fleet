<script lang="ts">
  let { stat }: { stat?: string } = $props();

  const summary = $derived(stat?.trim().split("\n").at(-1)?.trim());
  const files = $derived(summary?.match(/^(\d+ files?) changed\b/)?.[1]);
  const added = $derived(summary?.match(/(\d+) insertions?\(\+\)/)?.[1]);
  const removed = $derived(summary?.match(/(\d+) deletions?\(-\)/)?.[1]);
</script>

{#if summary}
  <span
    class="inline-flex max-w-full flex-wrap items-center gap-x-1.5 font-mono text-[11px] tabular-nums text-text-soft"
    role="img"
    aria-label={summary}
    title={stat}
  >
    <span>{files || "Diff"}</span>
    {#if added}
      <span class="font-semibold text-ok-text">+{added}</span>
    {/if}
    {#if removed}
      <span class="font-semibold text-danger-text">-{removed}</span>
    {/if}
  </span>
{/if}
