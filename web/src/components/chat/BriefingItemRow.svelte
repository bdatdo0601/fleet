<script lang="ts">
  import { relTime } from "../../lib/api";
  import {
    type BriefingItem,
    briefLineForItem,
    formatBriefingExpiryHint,
    formatBriefingNextCheckHint,
  } from "../../lib/chat/briefingGroups";
  import { priorityBadgeForScore } from "../../lib/chat/briefingPriority";
  import { type MergeTargetOption, mergeBriefings } from "../../lib/chat/briefingTracks";
  import { readErrorMessage } from "../../lib/decode";
  import type { DigestIgnoreScope } from "../../lib/digest";
  import type { DigestActionKind } from "../../lib/inboxDigestHelpers";
  import { appStore } from "../../lib/stores/app.svelte";
  import { fetchBriefingDigests } from "../../lib/triageRulesApi";
  import type { BriefingDigestLink } from "../../lib/triageTypes";
  import Badge from "../Badge.svelte";
  import CreateTriageRuleModal from "../triage/CreateTriageRuleModal.svelte";
  import ExternalLinkChips from "../ui/ExternalLinkChips.svelte";
  import BriefingLinkedChips from "./BriefingLinkedChips.svelte";
  import BriefingNoiseModal from "./BriefingNoiseModal.svelte";
  import BriefingRollingItems from "./BriefingRollingItems.svelte";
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
  let timelineOpen = $state(false);
  let timelineLoading = $state(false);
  let timelineError = $state("");
  let timelineDigests = $state<BriefingDigestLink[]>([]);
  let timelineLoaded = $state(false);
  let menuOpen = $state(false);
  let wrapEl = $state<HTMLDivElement | null>(null);

  async function toggleTimeline() {
    timelineOpen = !timelineOpen;

    if (timelineOpen && !timelineLoaded && !timelineLoading) {
      timelineLoading = true;
      timelineError = "";

      try {
        const res = await fetchBriefingDigests(item.digest_id);
        timelineDigests = Array.isArray(res?.digests) ? res.digests : [];
        timelineLoaded = true;
      } catch (err) {
        timelineError = readErrorMessage(err);
      } finally {
        timelineLoading = false;
      }
    }
  }

  function openRuleModal() {
    closeMenu();
    appStore.openModal(
      "Create Triage Rule",
      CreateTriageRuleModal,
      {
        briefingId: item.digest_id,
        category: item.category,
        subject: item.subject,
        traceKey: item.trace_key,
        initialName: `Filter ${item.group_label || item.category || item.subject}`,
      },
      { wide: true },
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

  const showFullSummary = $derived(
    Boolean(item.summary && item.summary.replace(/\s+/g, " ").trim() !== line),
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

  function openNoiseModal() {
    closeMenu();
    appStore.openModal("Mark Noise & Teach Triage", BriefingNoiseModal, {
      item,
      onDone: onRefreshBoard,
    });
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
        title="Mark done"
        disabled={busy}
        onclick={() => void onAction(item, "done")}
      >
        ✓
      </button>
    </div>
  </div>

  <BriefingLinkedChips {item} {busy} {onFocusTopic} onChanged={onRefreshBoard} />

  <BriefingTracksSection
    briefingId={item.digest_id}
    tracks={item.tracks ?? []}
    suggestedLinks={item.suggested_links ?? []}
    mode="collapsed"
    {busy}
    onChanged={onRefreshBoard}
  />

  {#if item.external_links && item.external_links.length > 0 && !(expanded && item.archetype === "rolling_digest")}
    <div class="pl-4">
      <ExternalLinkChips links={item.external_links} compact={true} max={3} />
    </div>
  {/if}

  {#if expanded}
    <div class="flex flex-col gap-2 pl-4 pt-1 text-[11.5px] leading-[1.4] min-w-0">
      <BriefingTracksSection
        briefingId={item.digest_id}
        tracks={item.tracks ?? []}
        suggestedLinks={[]}
        mode="expanded"
        {busy}
        onChanged={onRefreshBoard}
      />

      {#if showFullSummary}
        <div class="text-text-muted whitespace-pre-wrap min-w-0 wrap-anywhere break-words">{item.summary}</div>
      {/if}

      {#if item.archetype === "rolling_digest"}
        <BriefingRollingItems
          {item}
          {busy}
          onDropItem={(opts) => void onAction(item, "drop_item", opts)}
        />
      {:else if item.facts && item.facts.length > 0}
        <ul class="m-0 pl-4 list-disc flex flex-col gap-0.5 text-text-muted wrap-anywhere">
          {#each item.facts as fact, idx (`${idx}:${fact}`)}
            <li>{fact}</li>
          {/each}
        </ul>
      {/if}

      {#if item.open_loops && item.open_loops.length > 0}
        <div class="flex flex-col gap-1">
          {#each item.open_loops as loop, idx (`${idx}:${loop.ask}`)}
            <div class="flex flex-wrap items-center gap-1.5 text-[11px]">
              <Badge
                text={loop.owner || "unclear"}
                variant={loop.owner === "user" ? "warn" : loop.owner === "other" ? "info" : "neutral"}
              />
              <span class="text-text wrap-anywhere">{loop.ask}</span>
              {#if loop.by}
                <span class="text-text-soft">· {loop.by}</span>
              {/if}
            </div>
          {/each}
        </div>
      {/if}

      {#if (item.digest_count ?? 0) > 0}
        <div class="flex flex-col gap-1">
          <button
            type="button"
            class="self-start bg-transparent border-0 p-0 text-[11px] font-medium text-accent-text hover:underline cursor-pointer"
            onclick={() => void toggleTimeline()}
          >
            {timelineOpen ? "▾" : "▸"} Timeline ({item.digest_count} Digest{item.digest_count === 1 ? "" : "s"})
          </button>

          {#if timelineOpen}
            <div class="rounded-[6px] border border-border-subtle bg-surface-alt/50 px-2 py-1.5 flex flex-col gap-1 text-[11px]">
              {#if timelineLoading}
                <span class="text-text-soft">Loading linked Digests…</span>
              {:else if timelineError}
                <span class="text-danger-text">{timelineError}</span>
              {:else if timelineDigests.length === 0}
                <span class="text-text-soft">No linked Digest packets recorded.</span>
              {:else}
                {#each timelineDigests as link (`${link.digest_id}:${link.linked_at}`)}
                  <div class="flex flex-wrap items-center justify-between gap-1.5">
                    <div class="flex flex-wrap items-center gap-1 min-w-0">
                      <Badge text={link.role} variant="neutral" />
                      {#if link.category}
                        <Badge text={link.category} variant="neutral" />
                      {/if}
                      {#if link.trusted === false}
                        <Badge text="untrusted" variant="warn" />
                      {/if}
                      <span class="text-text truncate max-w-[200px]">{link.digest?.title || link.digest_id}</span>
                      {#if link.digest?.triage_outcome}
                        <span class="text-text-soft">({link.digest.triage_outcome})</span>
                      {/if}
                    </div>
                    <span class="font-mono text-[10.5px] text-text-soft">{relTime(link.linked_at)}</span>
                  </div>
                {/each}
              {/if}
            </div>
          {/if}
        </div>
      {/if}

      {#if item.suggested_action || isNeedsInput}
        <div class="flex flex-wrap items-center gap-1.5 rounded-[6px] bg-surface-alt/70 border border-border-subtle px-2 py-1 min-w-0">
          {#if isNeedsInput}
            <Badge text="Needs input" variant="warn" />
          {/if}
          {#if item.suggested_action}
            <span class="text-text min-w-0 wrap-anywhere break-words">{item.suggested_action}</span>
          {/if}
        </div>
      {/if}

      {#if recheckHint || expiryHint || item.expiry_condition || item.check_count > 0 || item.group_label || item.priority_score > 0 || item.priority_reason || item.watch_condition || item.archetype === "rolling_digest"}
        <div class="flex flex-wrap items-center gap-2 text-[10.5px] text-text-soft">
          {#if item.archetype === "rolling_digest"}
            <Badge text="Rolling digest" variant="info" />
          {/if}
          {#if item.group_label}
            <span>{item.group_label}</span>
          {/if}
          {#if item.priority_score > 0}
            <span class="font-mono tabular-nums">· P{Math.round(item.priority_score)}</span>
          {/if}
          {#if item.priority_reason}
            <span>· Why: {item.priority_reason}</span>
          {/if}
          {#if expiryHint}
            <span>· {expiryHint}</span>
          {/if}
          {#if item.expiry_condition}
            <span>· auto-clears: {item.expiry_condition}</span>
          {/if}
          {#if recheckHint}
            <span>· {recheckHint}</span>
          {/if}
          {#if item.watch_condition}
            <span>· watching: {item.watch_condition}</span>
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

        <button
          type="button"
          class="btn px-2 py-[2px] text-[11px]"
          disabled={busy}
          onclick={openNoiseModal}
        >
          Noise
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
          <div
            class="basis-full min-w-0 p-1 rounded-[8px] border border-border-strong bg-surface shadow-overlay flex flex-col gap-0.5 text-xs"
            role="menu"
            aria-label="Briefing item actions"
          >
            <div class="px-2 py-0.5 text-[10px] font-semibold uppercase tracking-[0.04em] text-text-soft">
              Defer
            </div>
            <button
              type="button"
              class="text-left max-md:min-h-10 px-2 py-1 rounded-[6px] bg-transparent border-0 text-text hover:bg-surface-alt cursor-pointer"
              role="menuitem"
              onclick={() => {
                closeMenu();
                void onAction(item, "defer", { hours: 4 });
              }}
            >
              Defer 4h
            </button>
            <button
              type="button"
              class="text-left max-md:min-h-10 px-2 py-1 rounded-[6px] bg-transparent border-0 text-text hover:bg-surface-alt cursor-pointer"
              role="menuitem"
              onclick={() => {
                closeMenu();
                void onAction(item, "defer", { onTimeout: "briefing" });
              }}
            >
              Defer to next briefing
            </button>
            <button
              type="button"
              class="text-left max-md:min-h-10 px-2 py-1 rounded-[6px] bg-transparent border-0 text-text hover:bg-surface-alt cursor-pointer"
              role="menuitem"
              onclick={() => {
                closeMenu();
                void onAction(item, "defer", { hours: 24 });
              }}
            >
              Defer 24h
            </button>

            {#if mergeTargets.length > 0}
              <div class="h-px bg-border my-0.5"></div>
              <div class="px-2 py-0.5 text-[10px] font-semibold uppercase tracking-[0.04em] text-text-soft">
                Merge into Briefing
              </div>
              {#each mergeTargets.slice(0, 6) as target (target.id)}
                <button
                  type="button"
                  class="text-left max-md:min-h-10 px-2 py-1 rounded-[6px] bg-transparent border-0 text-text hover:bg-surface-alt cursor-pointer truncate"
                  role="menuitem"
                  title={`${target.title} (${target.groupLabel})`}
                  onclick={() => void handleMergeInto(target)}
                >
                  {target.title}
                </button>
              {/each}
            {/if}

            <div class="h-px bg-border my-0.5"></div>
            <button
              type="button"
              class="text-left max-md:min-h-10 px-2 py-1 rounded-[6px] bg-transparent border-0 text-text hover:bg-surface-alt cursor-pointer"
              role="menuitem"
              onclick={openNoiseModal}
            >
              Noise / Teach…
            </button>
            <button
              type="button"
              class="text-left max-md:min-h-10 px-2 py-1 rounded-[6px] bg-transparent border-0 text-text hover:bg-surface-alt cursor-pointer"
              role="menuitem"
              onclick={openRuleModal}
            >
              Control / Add Rule…
            </button>
            <button
              type="button"
              class="text-left max-md:min-h-10 px-2 py-1 rounded-[6px] bg-transparent border-0 text-text-muted hover:bg-surface-alt cursor-pointer"
              role="menuitem"
              onclick={() => {
                closeMenu();
                appStore.navigate("#agent/triage/rules");
              }}
            >
              Manage Triage Rules →
            </button>
          </div>
        {/if}
      </div>
    </div>
  {/if}
</article>
