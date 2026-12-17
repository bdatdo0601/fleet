<script lang="ts">
  import { describeBriefState } from "../../lib/digest";
  import type { DigestBrief } from "../../lib/types";
  import Badge from "../Badge.svelte";

  interface Props {
    brief: DigestBrief;
    summary?: string;
  }

  let { brief, summary = "" }: Props = $props();

  const stateBadge = $derived(describeBriefState(brief.current_state));

  const showSummary = $derived.by(() => {
    const cleanSummary = summary.trim();

    if (!cleanSummary) {
      return false;
    }

    const cleanDetail = (brief.state_detail || "").trim();

    return !cleanDetail || cleanSummary.toLowerCase() !== cleanDetail.toLowerCase();
  });

  const starRows = $derived.by(() => {
    const rows: { label: string; value: string }[] = [];

    if (brief.situation?.trim()) {
      rows.push({ label: "Situation", value: brief.situation.trim() });
    }

    if (brief.task?.trim()) {
      rows.push({ label: "Task", value: brief.task.trim() });
    }

    if (brief.action?.trim()) {
      rows.push({ label: "Action", value: brief.action.trim() });
    }

    if (brief.result?.trim()) {
      rows.push({ label: "Result", value: brief.result.trim() });
    }

    if (brief.addressed_to?.trim()) {
      rows.push({ label: "Asked", value: brief.addressed_to.trim() });
    }

    if (brief.open_question?.trim()) {
      rows.push({ label: "Unknown", value: brief.open_question.trim() });
    }

    return rows;
  });
</script>

<div class="rounded-[10px] border border-border-subtle bg-surface-alt/70 px-3 py-2.5 flex flex-col gap-2 min-w-0">
  <div class="flex flex-wrap items-center justify-between gap-2 min-w-0">
    <div class="flex flex-wrap items-center gap-2 min-w-0 flex-1">
      {#if stateBadge}
        <Badge text={stateBadge.label} variant={stateBadge.variant} />
      {/if}
      {#if brief.state_detail}
        <span class="text-xs font-medium text-text break-words min-w-0">{brief.state_detail}</span>
      {/if}
    </div>
    {#if brief.model}
      <span class="font-mono text-[11px] text-text-soft shrink-0">{brief.model}</span>
    {/if}
  </div>

  {#if showSummary}
    <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap break-words">
      {summary}
    </div>
  {/if}

  {#if starRows.length > 0}
    <dl class="m-0 grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1 text-xs min-w-0">
      {#each starRows as row (row.label)}
        <dt class="font-semibold text-text-soft shrink-0">{row.label}</dt>
        <dd class="m-0 text-text-muted break-words min-w-0">{row.value}</dd>
      {/each}
    </dl>
  {/if}
</div>
