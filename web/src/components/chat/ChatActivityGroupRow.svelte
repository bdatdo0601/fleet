<script lang="ts">
  import {
    type DigestSummaryItem,
    digestOutcomeBadgeVariant,
    extractDigestSummaryItems,
    extractTraceRefFromMessage,
    firstLineSummary,
    summarizeActivityGroup,
  } from '../../lib/chat/activityGroups';
  import { cleanUntrustedEventDisplay, formatMessageTime } from '../../lib/chat/messages';
  import { partitionMessageWidgets } from '../../lib/chat/widgetPartition';
  import type { DetailVisibility } from '../../lib/chat/work';
  import { appStore } from '../../lib/stores/app.svelte';
  import { fetchDigestTrace } from '../../lib/triageRulesApi';
  import type { ChatMessage } from '../../lib/types';
  import Badge from '../Badge.svelte';
  import ChatWorkTimeline from './ChatWorkTimeline.svelte';
  import ItemTracePanel from './ItemTracePanel.svelte';

  interface Props {
    messages: readonly ChatMessage[];
    detailVisibility: DetailVisibility | string;
  }

  let { messages, detailVisibility }: Props = $props();

  let open = $state(false);
  let legacyLoaded = $state<Record<string, DigestSummaryItem>>({});
  let legacyLoading = $state<Record<string, boolean>>({});
  let expandedWork = $state<Record<string, boolean>>({});

  const meta = $derived(summarizeActivityGroup(messages));

  function openTrace(targetType: 'briefing' | 'digest', targetId: string) {
    appStore.openModal(
      `Trace · ${targetId}`,
      ItemTracePanel,
      { targetType, targetId },
      { wide: true }
    );
  }

  async function hydrateLegacyDigest(digestId: string) {
    if (legacyLoaded[digestId] || legacyLoading[digestId]) {
      return;
    }

    legacyLoading = { ...legacyLoading, [digestId]: true };

    try {
      const res = await fetchDigestTrace(digestId);
      const dg = res.digest;

      legacyLoaded = {
        ...legacyLoaded,
        [digestId]: {
          digest_id: dg.id,
          briefing_id: res.briefing?.id ?? dg.briefing_id,
          category: dg.category,
          title: dg.title || dg.subject || dg.id,
          subject: dg.subject,
          outcome: dg.triage_outcome || dg.packet_state || 'triaged',
          reason: dg.triage_reason || dg.defer_wait_for || undefined,
        },
      };
    } catch {
      return;
    } finally {
      legacyLoading = { ...legacyLoading, [digestId]: false };
    }
  }

  function hydrateVisibleLegacyDigests() {
    let fetched = 0;

    for (const msg of messages) {
      if (fetched >= 12) {
        break;
      }

      if ((msg.source ?? '').trim().toLowerCase() !== 'digest_summary') {
        continue;
      }

      if (extractDigestSummaryItems(msg).length > 0) {
        continue;
      }

      const ref = extractTraceRefFromMessage(msg);

      if (ref?.type === 'digest' && !legacyLoaded[ref.id]) {
        fetched += 1;
        void hydrateLegacyDigest(ref.id);
      }
    }
  }

  function toggleOpen() {
    open = !open;

    if (open) {
      hydrateVisibleLegacyDigests();
    }
  }

  function rowKey(msg: ChatMessage, idx: number) {
    return `${msg.id ?? msg.external_id ?? msg.created_at ?? idx}:${idx}`;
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
        {meta.label}
      </span>
      <span class="text-[12px] text-text-muted truncate min-w-0">{meta.summary}</span>
    </button>
    {#if meta.timeRange}
      <span class="text-[10.5px] whitespace-nowrap text-text-soft shrink-0">{meta.timeRange}</span>
    {/if}
  </div>

  {#if open}
    <ul class="m-0 p-0 list-none flex flex-col gap-1 min-w-0">
      {#each messages as msg, idx (rowKey(msg, idx))}
        {@const key = rowKey(msg, idx)}
        {@const src = (msg.source ?? '').trim().toLowerCase()}
        {@const traceRef = extractTraceRefFromMessage(msg)}
        {@const structured = extractDigestSummaryItems(msg)}
        {@const legacyItem = traceRef?.type === 'digest' ? legacyLoaded[traceRef.id] : undefined}
        {@const items = structured.length > 0 ? structured : legacyItem ? [legacyItem] : []}
        {@const timeLabel = formatMessageTime(msg.created_at)}
        {@const part = partitionMessageWidgets(Array.isArray(msg.widgets) ? msg.widgets : [], false)}
        {@const cleaned = cleanUntrustedEventDisplay(msg.content ?? '')}

        {#if src === 'bg_worker'}
          <li class="rounded-[6px] bg-surface/60 border border-border-subtle/70 px-2 py-1 flex flex-col gap-1 min-w-0">
            <div class="flex items-start justify-between gap-2 min-w-0">
              <div class="min-w-0 flex-1 flex flex-wrap items-center gap-1.5">
                <Badge text="Worker" variant="info" />
                <span class="text-[12px] text-text wrap-anywhere">{firstLineSummary(cleaned) || 'Background worker completed'}</span>
              </div>
              <div class="flex items-center gap-1.5 shrink-0">
                {#if part.hasWork}
                  <button
                    type="button"
                    class="btn px-1.5 py-[1px] text-[10px]"
                    onclick={() => {
                      expandedWork = { ...expandedWork, [key]: !expandedWork[key] };
                    }}
                  >
                    {expandedWork[key] ? 'Hide steps' : 'Steps'}
                  </button>
                {/if}
                {#if traceRef}
                  <button
                    type="button"
                    class="btn px-1.5 py-[1px] text-[10px]"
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
            {#if items.length > 0}
              <div class="flex flex-wrap items-center gap-1.5 text-[11px] text-text-soft">
                {#each items as target (`${target.digest_id ?? ''}:${target.briefing_id ?? ''}:${target.title}`)}
                  <span class="truncate max-w-full">
                    {target.category ? `${target.category}: ` : ''}{target.title}
                  </span>
                {/each}
              </div>
            {/if}
            {#if expandedWork[key] && part.hasWork}
              <ChatWorkTimeline
                steps={part.workSteps}
                sandboxRuns={part.workSandboxRuns}
                toolCalls={part.workTopCalls}
                innerToolCalls={part.workInnerCalls}
                reasoning={part.workReasoning}
                notes={part.workNotes}
                visibility={detailVisibility}
                open={true}
              />
            {/if}
          </li>
        {:else if items.length > 0}
          {#each items as item (`${key}:${item.digest_id ?? ''}:${item.title}`)}
            {@const itemTrace = item.digest_id
              ? { type: 'digest' as const, id: item.digest_id }
              : item.briefing_id
                ? { type: 'briefing' as const, id: item.briefing_id }
                : traceRef}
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
              <div class="flex items-center gap-1.5 shrink-0">
                {#if itemTrace}
                  <button
                    type="button"
                    class="btn px-1.5 py-[1px] text-[10px]"
                    onclick={() => openTrace(itemTrace.type, itemTrace.id)}
                  >
                    Trace
                  </button>
                {/if}
                {#if timeLabel}
                  <span class="text-[10.5px] whitespace-nowrap text-text-soft">{timeLabel}</span>
                {/if}
              </div>
            </li>
          {/each}
        {:else}
          <li class="rounded-[6px] bg-surface/60 border border-border-subtle/70 px-2 py-1 flex items-center justify-between gap-2 min-w-0">
            <span class="text-[12px] text-text-muted truncate min-w-0">
              {traceRef?.type === 'digest' && legacyLoading[traceRef.id]
                ? 'Loading digest…'
                : firstLineSummary(cleaned) || 'Triaged digest'}
            </span>
            <div class="flex items-center gap-1.5 shrink-0">
              {#if traceRef}
                <button
                  type="button"
                  class="btn px-1.5 py-[1px] text-[10px]"
                  onclick={() => openTrace(traceRef.type, traceRef.id)}
                >
                  Trace
                </button>
              {/if}
              {#if timeLabel}
                <span class="text-[10.5px] whitespace-nowrap text-text-soft">{timeLabel}</span>
              {/if}
            </div>
          </li>
        {/if}
      {/each}
    </ul>
  {/if}
</div>
