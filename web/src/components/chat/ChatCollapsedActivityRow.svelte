<script lang="ts">
  import type { partitionMessageWidgets } from '../../lib/chat/widgetPartition';
  import type { DetailVisibility } from '../../lib/chat/work';
  import { appStore } from '../../lib/stores/app.svelte';
  import ChatMarkdown from './ChatMarkdown.svelte';
  import ChatWorkTimeline from './ChatWorkTimeline.svelte';
  import ItemTracePanel from './ItemTracePanel.svelte';

  interface Props {
    label: string;
    summary: string;
    timeLabel: string;
    displayContent: string;
    hasCopyText: boolean;
    traceRef: { type: 'briefing' | 'digest'; id: string } | null;
    widgetPartition: ReturnType<typeof partitionMessageWidgets>;
    detailVisibility: DetailVisibility | string;
  }

  let {
    label,
    summary,
    timeLabel,
    displayContent,
    hasCopyText,
    traceRef,
    widgetPartition,
    detailVisibility,
  }: Props = $props();

  let open = $state(false);
</script>

<div class="rounded-[8px] border border-border-subtle bg-surface-alt/40 px-2.5 py-1.5 flex flex-col gap-1.5 min-w-0">
  <div class="flex items-center justify-between gap-2 min-w-0">
    <button
      type="button"
      class="flex items-center gap-1.5 min-w-0 flex-1 text-left bg-transparent border-0 p-0 cursor-pointer"
      aria-expanded={open ? 'true' : 'false'}
      onclick={() => {
        open = !open;
      }}
    >
      <span class="text-[11px] text-text-soft shrink-0">{open ? '▾' : '▸'}</span>
      <span class="font-mono text-[10.5px] font-medium text-text-soft px-[6px] py-[1px] rounded-[5px] bg-surface border border-border-subtle shrink-0">
        {label}
      </span>
      <span class="text-[12px] text-text-muted truncate min-w-0">{summary || label}</span>
    </button>
    <div class="flex items-center gap-1.5 shrink-0">
      {#if traceRef}
        <button
          type="button"
          class="btn px-1.5 py-[1px] text-[10.5px]"
          onclick={() =>
            appStore.openModal(
              `Trace · ${traceRef.id}`,
              ItemTracePanel,
              { targetType: traceRef.type, targetId: traceRef.id },
              { wide: true }
            )}
        >
          Trace
        </button>
      {/if}
      {#if timeLabel}
        <span class="text-[10.5px] whitespace-nowrap text-text-soft">{timeLabel}</span>
      {/if}
    </div>
  </div>
  {#if open}
    {#if widgetPartition.hasWork}
      <ChatWorkTimeline
        steps={widgetPartition.workSteps}
        sandboxRuns={widgetPartition.workSandboxRuns}
        toolCalls={widgetPartition.workTopCalls}
        innerToolCalls={widgetPartition.workInnerCalls}
        reasoning={widgetPartition.workReasoning}
        notes={widgetPartition.workNotes}
        visibility={detailVisibility}
        open={true}
      />
    {/if}
    {#if hasCopyText}
      <ChatMarkdown content={displayContent} />
    {/if}
  {/if}
</div>
