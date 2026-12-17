<script lang="ts">
  import { tick, untrack } from "svelte";
  import { relTime } from "../../lib/api";
  import { priorityBadgeForScore } from "../../lib/chat/briefingPriority";
  import {
    type DigestIgnoreScope,
    describeBriefState,
    describeDigestDisposition,
    formatSettleRemaining,
    isDigestBurstSettling,
    isDigestSettling,
  } from "../../lib/digest";
  import { sourceBadgeVariant } from "../../lib/inbox";
  import type { DigestActionKind } from "../../lib/inboxDigestHelpers";
  import { handleTextareaSubmitKeydown } from "../../lib/textareaSubmit";
  import type { DigestItem } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import EventTraceTimeline from "../events/EventTraceTimeline.svelte";
  import ActionSplitButton, { type ActionSplitItem } from "../ui/ActionSplitButton.svelte";
  import ExternalLinkChips from "../ui/ExternalLinkChips.svelte";
  import DigestRawEventsPanel from "./DigestRawEventsPanel.svelte";
  import DigestStarBrief from "./DigestStarBrief.svelte";
  import DigestTrustStrip from "./DigestTrustStrip.svelte";
  import IgnoreEventsButton from "./IgnoreEventsButton.svelte";

  interface Props {
    item: DigestItem;
    isRead: boolean;
    busy: boolean;
    canManageTrust?: boolean;
    defaultExpanded?: boolean;
    expanded?: boolean;
    onToggleExpanded?: () => void;
    onTrustUpdated?: () => Promise<void> | void;
    onEscalate: (item: DigestItem, channel: string, note: string) => Promise<void>;
    onMuteSimilar?: (item: DigestItem) => Promise<void>;
    onMarkUnread: (item: DigestItem) => Promise<void>;
    onDigestAction?: (
      item: DigestItem,
      action: DigestActionKind,
      opts?: { hours?: number; scope?: DigestIgnoreScope; onTimeout?: string; waitFor?: string }
    ) => Promise<void>;
    onNavigate: (hash: string) => void;
  }

  let {
    item,
    isRead,
    busy,
    canManageTrust = false,
    defaultExpanded,
    expanded: controlledExpanded = undefined,
    onToggleExpanded = undefined,
    onTrustUpdated = undefined,
    onEscalate,
    onMuteSimilar,
    onMarkUnread,
    onDigestAction,
    onNavigate,
  }: Props = $props();

  const initialExpanded = untrack(
    () => defaultExpanded ?? (!isRead && (!item.status || item.status === "open")),
  );

  let localExpanded = $state(initialExpanded);
  let escalateOpen = $state(false);
  let traceOpen = $state(false);
  let escalateChannel = $state("");
  let escalateNote = $state("");
  let noteInputEl = $state<HTMLTextAreaElement | null>(null);
  let nowMs = $state(Date.now());

  $effect(() => {
    const settleUntil = item.settle_until;
    const status = (item.status || "").toLowerCase();

    if (isRead || (status && status !== "open") || !settleUntil) {
      return;
    }

    const targetMs = Date.parse(settleUntil);

    if (!Number.isFinite(targetMs) || targetMs <= Date.now()) {
      return;
    }

    nowMs = Date.now();

    const timer = setInterval(() => {
      const current = Date.now();
      nowMs = current;

      if (current >= targetMs) {
        clearInterval(timer);
      }
    }, 5000);

    return () => {
      clearInterval(timer);
    };
  });

  const expanded = $derived(
    controlledExpanded === undefined ? localExpanded : controlledExpanded,
  );

  const isUnreadStatus = $derived(!isRead && (!item.status || item.status === "open"));
  const isTrustedDigest = $derived(item.trusted !== false);
  const isSettling = $derived(isDigestSettling(item, isRead, nowMs));
  const isBurstSettling = $derived(isDigestBurstSettling(item, isRead, nowMs));
  const settleRemaining = $derived(isSettling ? formatSettleRemaining(item.settle_until, nowMs) : "");
  const briefStateBadge = $derived(describeBriefState(item.brief?.current_state));
  const priorityBadge = $derived(priorityBadgeForScore(item.priority_score, item.priority_reason));

  const showLiveStatusPill = $derived.by(() => {
    const clean = (item.live_status || "").trim();

    if (!clean) {
      return "";
    }

    const low = clean.toLowerCase();

    if (
      low === (briefStateBadge?.label || "").trim().toLowerCase() ||
      low === (item.brief?.state_detail || "").trim().toLowerCase()
    ) {
      return "";
    }

    return clean;
  });

  const collapsedPreview = $derived(item.brief?.state_detail || item.summary);
  const isHandled = $derived((item.status || "").toLowerCase() === "handled");
  const isNoiseStatus = $derived((item.status || "").toLowerCase() === "noise");

  const canMarkUnread = $derived(
    isRead && (item.status === "handled" || item.status === "open"),
  );

  const disposition = $derived(describeDigestDisposition(item, isRead));

  const defaultChannel = $derived(
    (item.suggested_channel || item.target_channel) === "work" ? "work" : "general"
  );

  const selectedChannel = $derived(escalateChannel || defaultChannel);

  const metaParts = $derived(
    [item.source || "", relTime(item.updated_at || item.created_at)].filter(Boolean)
  );

  const cardCls = $derived.by(() => {
    const base =
      "flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle shadow-card min-w-0 overflow-hidden transition-opacity";

    if (isUnreadStatus) {
      const borderTone = !isTrustedDigest
        ? "border-l-warn"
        : isBurstSettling
          ? "border-l-info"
          : "border-l-accent";

      return `${base} border-l-[3px] ${borderTone} bg-surface opacity-100`;
    }

    if (expanded) {
      return `${base} bg-surface opacity-100`;
    }

    if (isNoiseStatus) {
      return `${base} bg-surface-alt opacity-60 hover:opacity-100`;
    }

    return `${base} bg-surface-alt opacity-75 hover:opacity-100`;
  });

  function toggleCardExpanded() {
    if (onToggleExpanded) {
      onToggleExpanded();

      return;
    }

    localExpanded = !localExpanded;
  }

  function toggleEscalate() {
    escalateOpen = !escalateOpen;

    if (escalateOpen) {
      if (!expanded) {
        toggleCardExpanded();
      }

      if (!escalateChannel) {
        escalateChannel = defaultChannel;
      }

      void tick().then(() => {
        noteInputEl?.focus();
      });
    }
  }

  async function submitEscalate() {
    await onEscalate(item, selectedChannel, escalateNote.trim());
    escalateOpen = false;
    escalateNote = "";
  }

  const openActionConfig = $derived.by(() => {
    const actionHandler = onDigestAction;
    const emptyItems: ActionSplitItem[] = [];

    if (!actionHandler) {
      const variant: "default" | "primary" = isUnreadStatus ? "primary" : "default";

      return {
        label: "Escalate",
        variant,
        items: emptyItems,
        onPrimary: () => {
          toggleEscalate();
        },
      };
    }

    const variant: "default" | "primary" = "primary";

    const items: ActionSplitItem[] = [
      {
        id: "investigate",
        label: "Investigate",
        description: "Queue an assistant investigation run",
        onSelect: () => actionHandler(item, "investigate"),
      },
      {
        id: "escalate",
        label: "Escalate with note…",
        description: "Send to a specific channel with prompt instructions",
        onSelect: () => {
          toggleEscalate();
        },
      },
    ];

    return {
      label: "Open thread",
      variant,
      items,
      onPrimary: () => actionHandler(item, "open_thread"),
    };
  });

  const resolveActionConfig = $derived.by(() => {
    const actionHandler = onDigestAction;

    if (canMarkUnread && (isHandled || isRead)) {
      const items: ActionSplitItem[] = [];

      if (actionHandler && !isHandled) {
        items.push(
          {
            id: "done",
            label: "Done",
            onSelect: () => actionHandler(item, "done"),
          },
          {
            id: "defer-4h",
            label: "Defer 4h",
            description: "Hide for 4h unless matching events arrive",
            onSelect: () => actionHandler(item, "defer", { hours: 4 }),
          },
          {
            id: "defer-briefing",
            label: "Defer to next briefing",
            description: "Hold until the next scheduled briefing",
            onSelect: () => actionHandler(item, "defer", { onTimeout: "briefing" }),
          },
        );
      }

      return {
        label: "Mark unread",
        items,
        onPrimary: () => onMarkUnread(item),
      };
    }

    if (actionHandler && !isHandled) {
      const items: ActionSplitItem[] = [
        {
          id: "defer-4h",
          label: "Defer 4h",
          description: "Hide for 4h unless matching events arrive",
          onSelect: () => actionHandler(item, "defer", { hours: 4 }),
        },
        {
          id: "defer-briefing",
          label: "Defer to next briefing",
          description: "Hold until the next scheduled briefing",
          onSelect: () => actionHandler(item, "defer", { onTimeout: "briefing" }),
        },
      ];

      if (canMarkUnread) {
        items.push({
          id: "mark-unread",
          label: "Mark unread",
          onSelect: () => onMarkUnread(item),
        });
      }

      return {
        label: "Done",
        items,
        onPrimary: () => actionHandler(item, "done"),
      };
    }

    return null;
  });

  function handleIgnoreEvents(hours: number, scope?: DigestIgnoreScope) {
    if (onDigestAction) {
      return onDigestAction(item, "ignore_events", { hours, scope });
    }

    return onMuteSimilar?.(item);
  }

</script>

<article class={cardCls}>
  <div class="flex flex-wrap items-center justify-between gap-2 min-w-0">
    <div class="flex flex-wrap items-center gap-2 min-w-0 flex-1">
      <Badge
        text={item.category || item.source || "digest"}
        variant={sourceBadgeVariant(item.source || item.category)}
      />
      <Badge
        text={isTrustedDigest ? "Trusted" : "Untrusted"}
        variant={isTrustedDigest ? "ok" : "warn"}
      />
      {#if !expanded && briefStateBadge}
        <Badge text={briefStateBadge.label} variant={briefStateBadge.variant} />
      {/if}
      {#if priorityBadge}
        <Badge text={priorityBadge.label} variant={priorityBadge.variant} title={priorityBadge.title} />
      {/if}
      {#if showLiveStatusPill}
        <span
          class="px-1.5 py-[1px] rounded-[5px] bg-surface-alt border border-border-subtle text-[10px] text-text-muted shrink-0 max-w-[140px] truncate"
          title={item.watch_condition
            ? `${showLiveStatusPill} — ${item.watch_condition}`
            : showLiveStatusPill}
        >
          {showLiveStatusPill}
        </span>
      {/if}
      {#if (item.event_count || 0) > 1}
        <Badge text={`${item.event_count} events`} variant="neutral" />
      {/if}
      {#if disposition}
        {@const targetHash = disposition.targetHash}
        {#if targetHash}
          <button
            type="button"
            class={`badge badge-${disposition.variant} cursor-pointer border-0`}
            onclick={() => onNavigate(targetHash)}
          >
            {disposition.label}
          </button>
        {:else}
          <Badge text={disposition.label} variant={disposition.variant} />
        {/if}
      {/if}
      {#if settleRemaining}
        <span class="font-mono text-[11px] text-text-soft shrink-0">settles in {settleRemaining}</span>
      {/if}
      <button
        type="button"
        class="flex items-center gap-1.5 min-w-0 max-w-full text-left bg-transparent border-0 p-0 cursor-pointer text-text font-semibold"
        aria-expanded={expanded}
        onclick={toggleCardExpanded}
      >
        <span class="text-[11px] text-text-soft shrink-0">{expanded ? "▾" : "▸"}</span>
        <span class={expanded ? "min-w-0 wrap-anywhere break-words" : "min-w-0 truncate"}>{item.title || item.id}</span>
      </button>
    </div>
    <span class="text-xs text-text-soft min-w-0 max-w-full wrap-anywhere break-words">{metaParts.join(" · ")}</span>
  </div>

  {#if expanded}
    {#if isSettling}
      <div class="rounded-[8px] border border-info/35 bg-info/10 px-2.5 py-1.5 text-xs text-text-muted flex flex-wrap items-center justify-between gap-2">
        <span>
          {#if isBurstSettling}
            Burst settling: coalescing rapid updates into one digest before STAR synthesis and Triage.
          {:else}
            Settling: waiting briefly for follow-up events before STAR synthesis and Triage.
          {/if}
        </span>
        {#if settleRemaining}
          <span class="font-mono text-[11px] text-text-soft shrink-0">settles in {settleRemaining}</span>
        {/if}
      </div>
    {/if}

    {#if item.brief}
      <DigestStarBrief brief={item.brief} summary={item.summary} />
    {:else if item.summary}
      <div
        class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap min-w-0 wrap-anywhere break-words line-clamp-4"
      >
        {item.summary}
      </div>
    {/if}

    {#if !item.brief && (!item.raw_events || item.raw_events.length === 0) && Array.isArray(item.bullets) && item.bullets.length > 0}
      <ul
        class="mt-1.5 mr-0 mb-2 ml-[18px] p-0 list-disc text-[13px] text-text-muted min-w-0 wrap-anywhere break-words [&_li]:mb-[3px]"
      >
        {#each item.bullets as bullet, idx (`${idx}:${String(bullet)}`)}
          <li class="min-w-0 wrap-anywhere break-words">{String(bullet)}</li>
        {/each}
      </ul>
    {/if}

    {#if item.external_links && item.external_links.length > 0}
      <ExternalLinkChips links={item.external_links} max={5} />
    {/if}

    <DigestTrustStrip {item} {canManageTrust} {onTrustUpdated} />

    {#if Array.isArray(item.raw_events) && item.raw_events.length > 0}
      <DigestRawEventsPanel events={item.raw_events} {canManageTrust} {onTrustUpdated} />
    {/if}

    {#if item.triage_note || item.defer_wait_for}
      <div
        class="text-xs text-text-soft bg-surface-2/60 border border-border-subtle rounded-[8px] px-2.5 py-1.5 flex flex-col gap-0.5 min-w-0 wrap-anywhere break-words"
      >
        {#if item.triage_note}
          <div>Triage: {item.triage_note}</div>
        {/if}
        {#if item.defer_wait_for}
          <div>Waiting for: {item.defer_wait_for}</div>
        {/if}
      </div>
    {/if}

    <div class="flex flex-wrap items-center gap-2 mt-0.5">
      <ActionSplitButton
        label={openActionConfig.label}
        variant={openActionConfig.variant}
        disabled={busy}
        items={openActionConfig.items}
        onPrimary={openActionConfig.onPrimary}
      />
      {#if resolveActionConfig}
        <ActionSplitButton
          label={resolveActionConfig.label}
          disabled={busy}
          items={resolveActionConfig.items}
          onPrimary={resolveActionConfig.onPrimary}
        />
      {/if}
      <IgnoreEventsButton
        disabled={busy}
        itemTarget={item.ignore_item_target}
        sourceTarget={item.ignore_source_target}
        streamTarget={onDigestAction ? item.ignore_stream_target : undefined}
        onIgnore={handleIgnoreEvents}
      />
      <button
        type="button"
        class="btn btn-sm"
        aria-expanded={traceOpen}
        onclick={() => {
          traceOpen = !traceOpen;
        }}
      >
        {traceOpen ? "Hide Trace" : "Trace"}
      </button>
    </div>

    {#if traceOpen}
      <EventTraceTimeline mode="digest" targetId={item.id} {onNavigate} />
    {/if}

    <div
      class={`${escalateOpen ? "" : "hidden "}mt-2.5 px-3 py-2.5 border border-border-subtle rounded-[10px] bg-surface-alt flex flex-col gap-2`}
    >
      <div class="flex items-center gap-2 flex-wrap">
        <span class="text-xs text-text-soft">Escalate to:</span>
        <select
          class="px-2 py-1 text-xs"
          aria-label="Target channel"
          value={selectedChannel}
          onchange={(e) => {
            escalateChannel = e.currentTarget.value;
          }}
        >
          <option value="general">#general</option>
          <option value="work">#work</option>
        </select>
      </div>
      <textarea
        bind:this={noteInputEl}
        class="w-full resize-y min-h-[54px]"
        placeholder="Optional prompt/instructions (e.g., focus only on one item or ask assistant to investigate)..."
        value={escalateNote}
        oninput={(e) => {
          escalateNote = e.currentTarget.value;
        }}
        onkeydown={(ev) => handleTextareaSubmitKeydown(ev, () => void submitEscalate())}
      ></textarea>
      <div class="flex items-center gap-2 flex-wrap">
        <button
          type="button"
          class="btn btn-sm btn-primary"
          disabled={busy}
          onclick={() => void submitEscalate()}
        >
          Send to Assistant
        </button>
        <button
          type="button"
          class="btn btn-sm"
          disabled={busy}
          onclick={() => {
            escalateOpen = false;
          }}
        >
          Cancel
        </button>
      </div>
    </div>
  {:else if collapsedPreview}
    <div class="text-xs text-text-soft min-w-0 truncate">{collapsedPreview}</div>
  {/if}
</article>
