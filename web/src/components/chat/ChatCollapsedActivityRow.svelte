<script lang="ts">
  import {
    type DigestSummaryItem,
    digestOutcomeBadgeVariant,
  } from '../../lib/chat/activityGroups';
  import type { partitionMessageWidgets } from '../../lib/chat/widgetPartition';
  import type { DetailVisibility } from '../../lib/chat/work';
  import { appStore } from '../../lib/stores/app.svelte';
  import { fetchDigestTrace } from '../../lib/triageRulesApi';
  import type { DigestTraceResponse } from '../../lib/triageTypes';
  import Badge from '../Badge.svelte';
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
    digestItems?: DigestSummaryItem[];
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
    digestItems = [],
    widgetPartition,
    detailVisibility,
  }: Props = $props();

  let open = $state(false);
  let traceLoading = $state(false);
  let loadedDigest = $state<DigestSummaryItem | null>(null);
  let traceLoaded = $state(false);

  const visibleItems = $derived(
    digestItems.length > 0 ? digestItems : loadedDigest ? [loadedDigest] : []
  );

  const showMarkdownFallback = $derived(
    hasCopyText &&
      visibleItems.length === 0 &&
      displayContent.trim().length > 0 &&
      displayContent.trim() !== summary.trim()
  );

  function toSummaryItem(res: DigestTraceResponse) {
    const dg = res.digest;
    const outcome = dg.triage_outcome || dg.packet_state || 'triaged';

    return {
      digest_id: dg.id,
      briefing_id: res.briefing?.id ?? dg.briefing_id,
      category: dg.category,
      title: dg.title || dg.subject || dg.id,
      subject: dg.subject,
      outcome,
      reason: dg.triage_reason || dg.defer_wait_for || undefined,
    } satisfies DigestSummaryItem;
  }

  async function ensureLegacyDigestLoaded() {
    if (traceLoaded || digestItems.length > 0 || traceRef?.type !== 'digest') {
      return;
    }

    traceLoaded = true;
    traceLoading = true;

    try {
      const res = await fetchDigestTrace(traceRef.id);
      loadedDigest = toSummaryItem(res);
    } catch {
      loadedDigest = null;
    } finally {
      traceLoading = false;
    }
  }

  function toggleOpen() {
    open = !open;

    if (open) {
      void ensureLegacyDigestLoaded();
    }
  }

  function openTrace(targetType: 'briefing' | 'digest', targetId: string) {
    appStore.openModal(
      `Trace · ${targetId}`,
      ItemTracePanel,
      { targetType, targetId },
      { wide: true }
    );
  }
</script>

<div class="rounded-[8px] border border-border-subtle bg-surface-alt/40 px-2.5 py-1.5 flex flex-col gap-1.5 min-w-0">
  <div class="flex items-center justify-between gap-2 min-w-0">
    <button
      type="button"
      class="flex items-center gap-1.5 min-w-0 flex-1 text-left bg-transparent border-0 p-0 cursor-pointer"
      aria-expanded={open ? 'true' : 'false'}
      onclick={toggleOpen}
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
          onclick={() => openTrace(traceRef.type, traceRef.id)}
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
    {#if traceLoading}
      <div class="text-[11px] text-text-soft px-1 py-0.5">Loading digest details…</div>
    {:else if visibleItems.length > 0}
      <ul class="m-0 p-0 list-none flex flex-col gap-1 min-w-0">
        {#each visibleItems as item (`${item.digest_id ?? ''}:${item.briefing_id ?? ''}:${item.title}`)}
          {@const itemTrace = item.digest_id
            ? { type: 'digest' as const, id: item.digest_id }
            : item.briefing_id
              ? { type: 'briefing' as const, id: item.briefing_id }
              : null}
          <li class="rounded-[6px] bg-surface/60 border border-border-subtle/70 px-2 py-1 flex items-start justify-between gap-2 min-w-0">
            <div class="min-w-0 flex-1 flex flex-col gap-0.5">
              <div class="flex flex-wrap items-center gap-1.5 min-w-0">
                {#if item.category}
                  <Badge text={item.category} variant="neutral" />
                {/if}
                <span class="text-[12px] text-text wrap-anywhere min-w-0">{item.title}</span>
                <Badge text={item.outcome} variant={digestOutcomeBadgeVariant(item.outcome)} />
              </div>
              {#if item.reason}
                <span class="text-[11px] text-text-soft wrap-anywhere">{item.reason}</span>
              {/if}
            </div>
            {#if itemTrace}
              <button
                type="button"
                class="btn px-1.5 py-[1px] text-[10px] shrink-0"
                onclick={() => openTrace(itemTrace.type, itemTrace.id)}
              >
                Trace
              </button>
            {/if}
          </li>
        {/each}
      </ul>
    {/if}
    {#if showMarkdownFallback}
      <ChatMarkdown content={displayContent} />
    {/if}
  {/if}
</div>
