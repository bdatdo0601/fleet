<script lang="ts">
  import { relTime } from "../../lib/api";
  import type { BriefingItem } from "../../lib/chat/briefingGroups";
  import { groupBriefingLinks } from "../../lib/chat/briefingLinks";
  import {
    briefingSummaryAddsDetail,
    briefLineForItem,
    distinctBriefingFacts,
    distinctOpenLoops,
    formatBriefingPlainText,
  } from "../../lib/chat/briefingText";
  import { appStore } from "../../lib/stores/app.svelte";
  import Badge from "../Badge.svelte";
  import BriefingLinkGroups from "./BriefingLinkGroups.svelte";
  import BriefingTimeline from "./BriefingTimeline.svelte";
  import ItemTracePanel from "./ItemTracePanel.svelte";

  interface Props {
    item: BriefingItem;
    timestamp?: string;
    initialTab?: "details" | "trace";
  }

  let { item, timestamp = "", initialTab = "details" }: Props = $props();
  let activeTab = $state<"details" | "trace">("details");

  $effect(() => {
    activeTab = initialTab;
  });

  const line = $derived(briefLineForItem(item));
  const showSummary = $derived(briefingSummaryAddsDetail(item.summary, line));

  const facts = $derived(
    distinctBriefingFacts(item.facts, line, showSummary ? item.summary : ""),
  );

  const openLoops = $derived(distinctOpenLoops(item.open_loops));
  const sectionCls = "flex flex-col gap-1 min-w-0";
  const headingCls = "m-0 text-[11px] font-semibold uppercase tracking-[0.04em] text-text-soft";
</script>

<div class="flex flex-col gap-3 text-[13px] leading-[1.5] text-text min-w-0">
  <div class="flex flex-col gap-1 min-w-0">
    <h3 class="m-0 text-[15px] font-semibold leading-[1.35] wrap-anywhere break-words">{line}</h3>
    <div class="flex flex-wrap items-center gap-1.5 text-[11px] text-text-soft">
      {#if item.group_label}
        <span>{item.group_label}</span>
      {/if}
      {#if item.live_status}
        <Badge text={item.live_status} variant="neutral" />
      {/if}
      {#if item.priority_reason}
        <span class="wrap-anywhere">· {item.priority_reason}</span>
      {/if}
      {#if timestamp}
        <span class="font-mono tabular-nums">· {relTime(timestamp)}</span>
      {/if}
    </div>
    {#if item.title && item.title !== line}
      <div class="text-[12px] text-text-muted wrap-anywhere break-words">Source title: {item.title}</div>
    {/if}
  </div>

  <div class="flex items-center gap-1 border-b border-border-subtle pb-1.5">
    <button
      type="button"
      class={`btn btn-sm ${activeTab === "details" ? "btn-primary" : ""}`}
      onclick={() => {
        activeTab = "details";
      }}
    >
      Details
    </button>
    <button
      type="button"
      class={`btn btn-sm ${activeTab === "trace" ? "btn-primary" : ""}`}
      onclick={() => {
        activeTab = "trace";
      }}
    >
      Trace
    </button>
  </div>

  {#if activeTab === "trace"}
    <ItemTracePanel targetType="briefing" targetId={item.digest_id} />
  {:else}
  {#if showSummary}
    <p class="m-0 text-text-muted whitespace-pre-wrap wrap-anywhere break-words">{item.summary}</p>
  {/if}

  {#if facts.length > 0}
    <section class={sectionCls}>
      <h4 class={headingCls}>Key points</h4>
      <ul class="m-0 pl-4 list-disc flex flex-col gap-0.5 text-text-muted wrap-anywhere">
        {#each facts as fact, idx (`${idx}:${fact}`)}
          <li>{fact}</li>
        {/each}
      </ul>
    </section>
  {/if}

  {#if openLoops.length > 0}
    <section class={sectionCls}>
      <h4 class={headingCls}>Open loops</h4>
      {#each openLoops as loop, idx (`${idx}:${loop.ask}`)}
        <div class="flex flex-wrap items-center gap-1.5 text-[12px]">
          <Badge
            text={loop.owner || "unclear"}
            variant={loop.owner === "user" ? "warn" : loop.owner === "other" ? "info" : "neutral"}
          />
          <span class="wrap-anywhere">{loop.ask}</span>
          {#if loop.by}
            <span class="text-text-soft">· {loop.by}</span>
          {/if}
        </div>
      {/each}
    </section>
  {/if}

  {#if item.suggested_action}
    <div class="rounded-[6px] bg-surface-alt/70 border border-border-subtle px-2 py-1 wrap-anywhere">
      <span class="text-text-soft">Next:</span> {item.suggested_action}
    </div>
  {/if}

  {#if item.external_links && item.external_links.length > 0}
    <section class={sectionCls}>
      <h4 class={headingCls}>Links</h4>
      <BriefingLinkGroups groups={groupBriefingLinks(item.external_links)} />
    </section>
  {/if}

  {#if (item.digest_count ?? 0) > 0}
    <section class={sectionCls}>
      <h4 class={headingCls}>Source digests ({item.digest_count})</h4>
      <BriefingTimeline briefingId={item.digest_id} count={item.digest_count ?? 0} showAll={true} />
    </section>
  {/if}
  {/if}

  <div class="flex justify-end gap-2 pt-1">
    <button type="button" class="btn btn-sm" onclick={() => void appStore.copyText(formatBriefingPlainText(item))}>
      Copy text
    </button>
    <button type="button" class="btn btn-sm" onclick={() => appStore.closeModal()}>Close</button>
  </div>
</div>
