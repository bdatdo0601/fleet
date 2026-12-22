<script lang="ts">
  import { relTime } from "../../lib/api";
  import { openCreateBriefingRuleModal } from "../../lib/chat/briefingActions";
  import {
    type BriefingItem,
    briefLineForItem,
    formatBriefingExpiryHint,
    formatBriefingNextCheckHint,
  } from "../../lib/chat/briefingGroups";
  import { priorityBadgeForScore } from "../../lib/chat/briefingPriority";
  import {
    briefingSummaryAddsDetail,
    distinctBriefingFacts,
    distinctOpenLoops,
    textOverlaps,
  } from "../../lib/chat/briefingText";
  import { type MergeTargetOption, mergeBriefings } from "../../lib/chat/briefingTracks";
  import { readErrorMessage } from "../../lib/decode";
  import type { ExternalLink } from "../../lib/externalLinks";
  import type { DigestActionKind } from "../../lib/inboxDigestHelpers";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { DigestIgnoreScope } from "../../lib/triageTypes";
  import Badge from "../Badge.svelte";
  import ExternalLinkChips from "../ui/ExternalLinkChips.svelte";
  import BriefingFullTextModal from "./BriefingFullTextModal.svelte";
  import BriefingItemMenu from "./BriefingItemMenu.svelte";
  import BriefingLinkedChips from "./BriefingLinkedChips.svelte";
  import BriefingLinkGroups from "./BriefingLinkGroups.svelte";
  import BriefingRankModal from "./BriefingRankModal.svelte";
  import BriefingRollingItems from "./BriefingRollingItems.svelte";
  import BriefingTimeline from "./BriefingTimeline.svelte";
  import BriefingTracksSection from "./BriefingTracksSection.svelte";

  interface Props {
    item: BriefingItem;
    timestamp?: string;
    nowMs: number;
    busy?: boolean;
    urgent?: boolean;
    standalone?: boolean;
    mergeTargets?: MergeTargetOption[];
    onFocusTopic?: (topicID: string, channelID?: string) => Promise<void> | void;
    onRefreshBoard?: () => Promise<void> | void;
    onAction: (
      item: BriefingItem,
      action: DigestActionKind,
      opts?: {
        hours?: number;
        scope?: DigestIgnoreScope;
        onTimeout?: string;
        forceNewTopic?: boolean;
        itemText?: string;
        itemUrl?: string;
        itemTitle?: string;
      },
    ) => Promise<void> | void;
  }

  let {
    item,
    timestamp = "",
    nowMs,
    busy = false,
    urgent = false,
    standalone = false,
    mergeTargets = [],
    onFocusTopic,
    onRefreshBoard,
    onAction,
  }: Props = $props();

  let expanded = $state(false);
  let showAllLoops = $state(false);
  let menuOpen = $state(false);
  let wrapEl = $state<HTMLDivElement | null>(null);

  function openRuleModal() {
    closeMenu();
    openCreateBriefingRuleModal(
      item,
      `Filter ${item.group_label || item.category || item.subject}`,
    );
  }

  const line = $derived(briefLineForItem(item));
  const sevLower = $derived(item.severity.trim().toLowerCase());
  const isNeedsInput = $derived(item.briefing_state.trim().toLowerCase() === "needs_input");

  const isActionItem = $derived(
    urgent || item.urgency.trim().toLowerCase() === "action" || sevLower === "warn" || isNeedsInput,
  );

  const recheckHint = $derived(formatBriefingNextCheckHint(item.next_check_at, nowMs));
  const priorityBadge = $derived(priorityBadgeForScore(item.priority_score, item.priority_reason));

  const ongoingLinkedTopics = $derived(
    (item.linked_topics ?? []).filter((lt) => lt.status === "ongoing"),
  );

  const expiryHint = $derived(
    !isActionItem && ongoingLinkedTopics.length === 0
      ? formatBriefingExpiryHint(item.expires_at, nowMs)
      : "",
  );

  const isRolling = $derived(item.archetype === "rolling_digest");
  const showFullSummary = $derived(briefingSummaryAddsDetail(item.summary, line));

  const facts = $derived(
    distinctBriefingFacts(item.facts, line, showFullSummary ? item.summary : ""),
  );

  const visibleFacts = $derived(isRolling ? facts : facts.slice(0, 3));

  const openLoops = $derived(
    distinctOpenLoops(item.open_loops, { suggestedAction: item.suggested_action }),
  );

  const visibleLoops = $derived(showAllLoops ? openLoops : openLoops.slice(0, 3));
  const hiddenLoopCount = $derived(Math.max(0, openLoops.length - visibleLoops.length));

  const allExpandedLinks = $derived([
    ...(item.external_links ?? []),
    ...(item.tracks ?? []).flatMap((t) => t.external_links ?? []),
  ]);

  const hasLinks = $derived((item.external_links?.length ?? 0) > 0);
  const hasExpandedLinks = $derived(allExpandedLinks.length > 0);
  const showTopAction = $derived(isNeedsInput || (isActionItem && Boolean(item.suggested_action)));

  const showBottomNextStep = $derived(
    Boolean(
      !showTopAction &&
        item.suggested_action &&
        !(showFullSummary && textOverlaps(item.suggested_action, item.summary, 0.75)),
    ),
  );

  const metaGroupLabel = $derived(standalone ? item.group_label : "");
  const metaPriorityScore = $derived(!priorityBadge && item.priority_score > 0 ? item.priority_score : 0);

  const showMetaRow = $derived(
    Boolean(
      isRolling ||
        metaGroupLabel ||
        metaPriorityScore > 0 ||
        item.priority_reason ||
        item.expiry_condition ||
        recheckHint ||
        item.watch_condition ||
        item.check_count > 0,
    ),
  );

  const dotCls = $derived(
    sevLower === "critical" || sevLower === "error"
      ? "bg-danger-text"
      : isActionItem
        ? "bg-warn-text"
        : "bg-info-text",
  );

  const containerCls = $derived(
    standalone
      ? "rounded-[8px] border border-border-subtle bg-surface-2/40 px-2.5 py-2 flex flex-col gap-1.5 shrink-0 min-w-0"
      : "px-2.5 py-2 flex flex-col gap-1.5 shrink-0 min-w-0 hover:bg-surface-alt/35 transition-colors",
  );

  function closeMenu() {
    menuOpen = false;
  }

  function openFullText() {
    closeMenu();
    appStore.openModal("Briefing", BriefingFullTextModal, { item, timestamp }, { wide: true });
  }

  function dropLink(link: ExternalLink, fullLabel: string) {
    return onAction(item, "drop_item", { itemUrl: link.url, itemTitle: fullLabel });
  }

  function openRankModal() {
    closeMenu();
    appStore.openModal("Rank & Teach Triage", BriefingRankModal, {
      item,
      onDone: onRefreshBoard,
    });
  }

  function openLoopLabel(owner?: string) {
    const clean = (owner || "").trim().toLowerCase();

    if (clean === "user") {
      return "You";
    }

    if (clean === "other") {
      return "Waiting";
    }

    return "Open";
  }

  async function handleMergeInto(target: MergeTargetOption) {
    closeMenu();

    try {
      await mergeBriefings(target.id, item.digest_id, "Merged from briefing card menu");
      appStore.toast(`Merged into "${target.title}"`, "ok");
      await onRefreshBoard?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    }
  }

  $effect(() => {
    if (!menuOpen || typeof document === "undefined") {
      return;
    }

    const onDocClick = (ev: MouseEvent) => {
      if (wrapEl && ev.target instanceof Node && !wrapEl.contains(ev.target)) {
        menuOpen = false;
      }
    };

    const onDocKey = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") {
        menuOpen = false;
      }
    };

    document.addEventListener("click", onDocClick);
    document.addEventListener("keydown", onDocKey);

    return () => {
      document.removeEventListener("click", onDocClick);
      document.removeEventListener("keydown", onDocKey);
    };
  });
</script>

<article class={containerCls}>
  <div class="flex items-start justify-between gap-2 min-w-0">
    <button
      type="button"
      class="flex items-start gap-2 min-w-0 flex-1 text-left bg-transparent border-0 p-0 cursor-pointer"
      aria-expanded={expanded ? "true" : "false"}
      onclick={() => {
        expanded = !expanded;
      }}
    >
      <span class={`w-2 h-2 rounded-full mt-[5px] shrink-0 ${dotCls}`} aria-hidden="true"></span>
      <span
        class={`text-[12.5px] font-medium leading-[1.35] text-text min-w-0 wrap-anywhere break-words ${
          expanded ? "" : "line-clamp-2"
        }`}
        title={line}
      >
        {line}
      </span>
    </button>

    <div class="flex items-center gap-1 shrink-0 pt-0.5">
      {#if priorityBadge}
        <Badge text={priorityBadge.label} variant={priorityBadge.variant} title={priorityBadge.title} />
      {/if}
      {#if item.live_status}
        <span
          class="px-1.5 py-[1px] rounded-[5px] bg-surface-alt border border-border-subtle text-[10px] text-text-muted shrink-0 max-w-[120px] truncate"
          title={item.watch_condition ? `${item.live_status} — ${item.watch_condition}` : item.live_status}
        >
          {item.live_status}
        </span>
      {/if}
      {#if expiryHint}
        <span
          class="text-[10.5px] text-text-soft shrink-0 font-mono tabular-nums"
          title={item.expiry_condition ? `Auto-clears: ${item.expiry_condition}` : "Auto-clears automatically"}
        >
          {expiryHint}
        </span>
      {/if}
      {#if timestamp}
        <span class="text-[10.5px] text-text-soft shrink-0 font-mono tabular-nums">
          {relTime(timestamp)}
        </span>
      {/if}

      {#if urgent}
        <button
          type="button"
          class="btn px-2 py-[2px] text-[11px] btn-primary"
          disabled={busy}
          onclick={() => void onAction(item, "investigate")}
        >
          Investigate
        </button>
      {/if}

      <button
        type="button"
        class="inline-flex items-center justify-center w-6 h-6 rounded-[6px] border-0 bg-transparent text-[11.5px] text-text-soft hover:text-text hover:bg-surface-alt cursor-pointer"
        aria-label="Done"
        title="Mark done (acknowledge read; future updates will resurface)"
        disabled={busy}
        onclick={() => void onAction(item, "done")}
      >
        ✓
      </button>
    </div>
  </div>

  <BriefingLinkedChips {item} {busy} showAttach={expanded} {onFocusTopic} onChanged={onRefreshBoard} />

  <BriefingTracksSection
    briefingId={item.digest_id}
    tracks={item.tracks ?? []}
    suggestedLinks={item.suggested_links ?? []}
    mode="collapsed"
    showTrackPills={!expanded}
    {busy}
    onChanged={onRefreshBoard}
  />

  {#if hasLinks && !expanded}
    <div class="pl-4">
      <ExternalLinkChips links={item.external_links} compact={true} max={3} />
    </div>
  {/if}

  {#if expanded}
    <div class="flex flex-col gap-2 pl-4 pt-1 text-[11.5px] leading-[1.4] min-w-0">
      {#if showTopAction}
        <div class="flex flex-wrap items-center gap-1.5 rounded-[6px] bg-surface-alt/70 border border-border-subtle px-2 py-1 min-w-0">
          {#if isNeedsInput}
            <Badge text="Needs input" variant="warn" />
          {/if}
          {#if item.suggested_action}
            <span class="text-text min-w-0 wrap-anywhere break-words">{item.suggested_action}</span>
          {/if}
        </div>
      {/if}

      {#if showFullSummary}
        <div class="text-text-muted whitespace-pre-wrap min-w-0 wrap-anywhere break-words">{item.summary}</div>
      {/if}

      {#if isRolling}
        <BriefingRollingItems
          {item}
          {busy}
          onDropItem={(opts) => void onAction(item, "drop_item", opts)}
        />
      {:else if visibleFacts.length > 0}
        <ul class="m-0 pl-4 list-disc flex flex-col gap-0.5 text-text-muted wrap-anywhere">
          {#each visibleFacts as fact, idx (`${idx}:${fact}`)}
            <li>{fact}</li>
          {/each}
        </ul>
      {/if}

      {#if openLoops.length > 0}
        <div class="flex flex-col gap-1">
          {#each visibleLoops as loop, idx (`${idx}:${loop.ask}`)}
            <div class="flex flex-wrap items-center gap-1.5 text-[11px]">
              <Badge
                text={openLoopLabel(loop.owner)}
                variant={loop.owner === "user" ? "warn" : loop.owner === "other" ? "info" : "neutral"}
              />
              <span class="text-text wrap-anywhere">{loop.ask}</span>
              {#if loop.by}
                <span class="text-text-soft">· {loop.by}</span>
              {/if}
            </div>
          {/each}
          {#if hiddenLoopCount > 0}
            <button
              type="button"
              class="self-start bg-transparent border-0 p-0 text-[10.5px] font-medium text-text-soft hover:text-text cursor-pointer"
              onclick={() => {
                showAllLoops = true;
              }}
            >
              +{hiddenLoopCount} more
            </button>
          {/if}
        </div>
      {/if}

      {#if showBottomNextStep}
        <div class="text-[11px] text-text-soft wrap-anywhere break-words">
          Next: <span class="text-text">{item.suggested_action}</span>
        </div>
      {/if}

      {#if isRolling ? hasLinks : hasExpandedLinks}
        <BriefingLinkGroups
          links={isRolling ? item.external_links : allExpandedLinks}
          compact={!isRolling}
          {busy}
          onDropLink={isRolling ? dropLink : undefined}
        />
      {/if}

      <BriefingTracksSection
        briefingId={item.digest_id}
        tracks={item.tracks ?? []}
        suggestedLinks={[]}
        mode="expanded"
        {busy}
        onChanged={onRefreshBoard}
      />

      {#if (item.digest_count ?? 0) > 0}
        <BriefingTimeline briefingId={item.digest_id} count={item.digest_count ?? 0} />
      {/if}

      {#if showMetaRow}
        <div class="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[10.5px] text-text-soft min-w-0">
          {#if isRolling}
            <Badge text="Rolling digest" variant="info" />
          {/if}
          {#if metaGroupLabel}
            <span>{metaGroupLabel}</span>
          {/if}
          {#if metaPriorityScore > 0}
            <span class="font-mono tabular-nums">· P{Math.round(metaPriorityScore)}</span>
          {/if}
          {#if item.priority_reason}
            <span class="truncate max-w-full" title={item.priority_reason}>· Why: {item.priority_reason}</span>
          {/if}
          {#if item.expiry_condition}
            <span>· auto-clears: {item.expiry_condition}</span>
          {/if}
          {#if recheckHint}
            <span>· {recheckHint}</span>
          {/if}
          {#if item.watch_condition}
            <span class="truncate max-w-full" title={item.watch_condition}>· watching: {item.watch_condition}</span>
          {/if}
          {#if item.check_count > 0}
            <span>· checked {item.check_count}x</span>
          {/if}
        </div>
      {/if}

      <div bind:this={wrapEl} class="relative flex flex-wrap items-center gap-1.5 pt-0.5">
        <button
          type="button"
          class={`btn px-2 py-[2px] text-[11px] ${urgent ? "" : "btn-primary"}`}
          disabled={busy}
          onclick={() => void onAction(item, "open_thread")}
        >
          {urgent ? "Open Thread" : "Thread"}
        </button>

        {#if ongoingLinkedTopics.length > 0}
          <button
            type="button"
            class="btn px-2 py-[2px] text-[11px]"
            disabled={busy}
            onclick={() => void onAction(item, "open_thread", { forceNewTopic: true })}
          >
            New thread
          </button>
        {/if}

        {#if !urgent}
          <button
            type="button"
            class="btn px-2 py-[2px] text-[11px]"
            disabled={busy}
            onclick={() => void onAction(item, "investigate")}
          >
            Investigate
          </button>
        {/if}

        <button type="button" class="btn px-2 py-[2px] text-[11px]" onclick={openFullText}>
          Full text
        </button>

        <button
          type="button"
          class="btn px-2 py-[2px] text-[11px]"
          disabled={busy}
          onclick={openRankModal}
        >
          Rank
        </button>

        <button
          type="button"
          class={`btn px-1.5 py-[2px] text-[11px]${menuOpen ? " bg-accent-soft text-accent-text" : ""}`}
          aria-label="More briefing actions"
          aria-haspopup="menu"
          aria-expanded={menuOpen ? "true" : "false"}
          disabled={busy}
          onclick={(ev) => {
            ev.stopPropagation();
            menuOpen = !menuOpen;
          }}
        >
          ⋯
        </button>

        {#if menuOpen}
          <BriefingItemMenu
            {item}
            {mergeTargets}
            onClose={closeMenu}
            {onAction}
            onMergeInto={handleMergeInto}
            onOpenRank={openRankModal}
            onOpenRule={openRuleModal}
          />
        {/if}
      </div>
    </div>
  {/if}
</article>
