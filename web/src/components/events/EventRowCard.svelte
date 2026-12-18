<script lang="ts">
  import { tick } from "svelte";
  import { relTime } from "../../lib/api";
  import {
    EVENT_TABLE_GRID_CLS,
    eventSeverityBorderClass,
    eventSeverityShortLabel,
    eventSeverityVariant,
    extractEventAssistantExcerpt,
    extractEventSessionID,
    formatEventFullTime,
    formatEventShortTime,
  } from "../../lib/eventsStream";
  import { appStore } from "../../lib/stores/app.svelte";
  import { handleTextareaSubmitKeydown } from "../../lib/textareaSubmit";
  import type { FleetEvent } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import SvgIcon from "../SvgIcon.svelte";
  import EventTraceTimeline from "./EventTraceTimeline.svelte";

  export interface EventEscalationResult {
    channel_id: string;
    topic_id: string;
  }

  interface Props {
    event: FleetEvent;
    expanded?: boolean;
    channels: readonly { id: string; title?: string }[];
    busy: boolean;
    canManageTrust?: boolean;
    escalated?: EventEscalationResult | null;
    onToggle?: (id: number) => void;
    onMeasure?: (key: string, node: HTMLElement) => (() => void) | undefined;
    onEscalate: (event: FleetEvent, channel: string, note: string) => Promise<void>;
    onSetTrust?: (
      event: FleetEvent,
      trust: 'trusted' | 'untrusted',
      scope: 'actor' | 'category'
    ) => Promise<void>;
    onInspectSession?: (sessionId: string) => void;
    onNavigate: (hash: string) => void;
  }

  let {
    event,
    expanded = false,
    channels,
    busy,
    canManageTrust = false,
    escalated = null,
    onToggle,
    onMeasure,
    onEscalate,
    onSetTrust,
    onInspectSession,
    onNavigate,
  }: Props = $props();

  let rowEl = $state<HTMLLIElement | null>(null);
  let escalateOpen = $state(false);
  let trustPickerOpen = $state(false);
  let traceOpen = $state(false);
  let escalateChannel = $state("");
  let escalateNote = $state("");
  let noteInputEl = $state<HTMLTextAreaElement | null>(null);

  const channelOptions = $derived.by(() => {
    const filtered = channels.filter((c) => c.id && c.id !== "events");

    if (filtered.length > 0) {
      return filtered;
    }

    return [
      { id: "general", title: "#general" },
      { id: "work", title: "#work" },
    ];
  });

  const defaultChannel = $derived.by(() => {
    const hint = (event.channel_hint || "").trim();

    if (hint && hint !== "events" && channelOptions.some((c) => c.id === hint)) {
      return hint;
    }

    return channelOptions[0]?.id || "general";
  });

  const selectedChannel = $derived(escalateChannel || defaultChannel);
  const sessionID = $derived(extractEventSessionID(event));
  const assistantExcerpt = $derived(extractEventAssistantExcerpt(event));
  const hasPayload = $derived(Boolean(event.payload && Object.keys(event.payload).length > 0));
  const payloadJson = $derived(hasPayload ? JSON.stringify(event.payload, null, 2) : "");
  const shortTime = $derived(formatEventShortTime(event.created_at));
  const fullTime = $derived(formatEventFullTime(event.created_at));
  const levelLabel = $derived(eventSeverityShortLabel(event.severity));
  const headline = $derived(event.title || event.type);
  const trustVerdict = $derived(event.trust?.verdict || "");
  const isTrusted = $derived(trustVerdict === "trusted");
  const isUntrusted = $derived(trustVerdict === "untrusted");
  const nextTrustTarget = $derived<"trusted" | "untrusted">(isTrusted ? "untrusted" : "trusted");
  const nextTrustLabel = $derived(isTrusted ? "Untrust" : "Trust");
  const hasActor = $derived(Boolean((event.actor || "").trim()));

  const rowStripeClass = $derived.by(() => {
    if (expanded) {
      return "bg-surface-alt/35 border-l-[3px] border-l-accent";
    }

    return eventSeverityBorderClass(event.severity) || "border-l-[3px] border-l-transparent";
  });

  const sourceTitle = $derived(
    [event.source ? `src:${event.source}` : "", event.actor ? `actor:${event.actor}` : ""]
      .filter(Boolean)
      .join(" · ")
  );

  const metaParts = $derived(
    [
      `#${event.id}`,
      fullTime || relTime(event.created_at),
      event.source ? `src:${event.source}` : "",
      event.actor ? `actor:${event.actor}` : "",
      event.subject || "",
    ].filter(Boolean)
  );

  $effect(() => {
    if (!(rowEl && onMeasure)) {
      return;
    }

    return onMeasure(`ev:${event.id}`, rowEl);
  });

  function toggleEscalate() {
    escalateOpen = !escalateOpen;

    if (escalateOpen) {
      if (!escalateChannel) {
        escalateChannel = defaultChannel;
      }

      void tick().then(() => {
        noteInputEl?.focus();
      });
    }
  }

  async function submitEscalate() {
    await onEscalate(event, selectedChannel, escalateNote.trim());
    escalateOpen = false;
    escalateNote = "";
  }

  function handleTrustButtonClick() {
    if (!onSetTrust) {
      return;
    }

    if (hasActor) {
      trustPickerOpen = !trustPickerOpen;

      return;
    }

    void onSetTrust(event, nextTrustTarget, "category");
  }

  async function submitTrust(scope: "actor" | "category") {
    if (!onSetTrust) {
      return;
    }

    trustPickerOpen = false;
    await onSetTrust(event, nextTrustTarget, scope);
  }
</script>

<li
  bind:this={rowEl}
  data-event-row
  data-event-id={String(event.id)}
  data-expanded={expanded ? "true" : undefined}
  class={`list-none border-b border-border-subtle/75 transition-colors duration-100 min-w-0 ${rowStripeClass}`}
>
  <button
    type="button"
    aria-expanded={expanded ? "true" : "false"}
    class={`${EVENT_TABLE_GRID_CLS} w-full min-h-[34px] max-md:min-h-[42px] py-[6px] max-md:py-2 bg-transparent border-0 text-left text-text [font:inherit] cursor-pointer hover:bg-surface-alt/70 focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-accent`}
    onclick={() => onToggle?.(event.id)}
  >
    <span class="inline-flex items-center justify-center text-text-soft md:col-start-1 md:row-start-1 max-md:col-start-1 max-md:row-start-1">
      <SvgIcon
        paths={["M9 6l6 6-6 6"]}
        className={`w-[13px] h-[13px] transition-transform duration-150 ${expanded ? "rotate-90 text-accent-text" : ""}`}
      />
    </span>

    <span
      class="font-mono text-[11px] tabular-nums text-text-soft whitespace-nowrap md:col-start-2 md:row-start-1 max-md:col-start-4 max-md:row-start-1 max-md:justify-self-end"
      title={fullTime || event.created_at}
    >
      {shortTime}
    </span>

    <span class="inline-flex items-center md:col-start-3 md:row-start-1 max-md:col-start-2 max-md:row-start-1">
      <Badge
        text={levelLabel}
        variant={eventSeverityVariant(event.severity)}
        className="font-mono text-[10px] px-[6px] py-0 h-[18px] leading-none"
      />
    </span>

    <span
      class="font-mono text-[11.5px] font-medium text-text min-w-0 truncate md:col-start-4 md:row-start-1 max-md:col-start-3 max-md:row-start-1"
      title={event.type}
    >
      {event.type}
    </span>

    <span
      class="font-mono text-[11px] text-text-muted min-w-0 truncate md:col-start-5 md:row-start-1 max-md:col-start-4 max-md:row-start-2 max-md:justify-self-end max-md:max-w-[120px]"
      title={sourceTitle}
    >
      {event.source || "fleet"}
    </span>

    <span class="flex items-center gap-1.5 min-w-0 md:col-start-6 md:row-start-1 max-md:col-start-2 max-md:col-span-2 max-md:row-start-2">
      <span
        class={`text-[12.5px] leading-[1.35] min-w-0 flex-1 ${expanded ? "font-semibold text-text whitespace-normal break-words" : "text-text truncate"}`}
      >
        {headline}
      </span>
      {#if !expanded && isUntrusted}
        <span
          class="flex-none font-mono text-[10px] text-warn-text bg-warn-soft border border-warn/25 rounded px-1 py-[1px] leading-none"
          title={event.trust?.source || "untrusted"}
        >
          untrusted
        </span>
      {:else if !expanded && isTrusted && event.trust?.source?.startsWith("rule:")}
        <span
          class="flex-none font-mono text-[10px] text-ok-text bg-ok-soft border border-ok/25 rounded px-1 py-[1px] leading-none"
          title={event.trust.source}
        >
          trusted
        </span>
      {/if}
      {#if !expanded && event.decision}
        <span
          class="flex-none font-mono text-[10px] text-text-muted bg-surface-alt border border-border-subtle rounded px-1 py-[1px] leading-none"
          title={event.decision.reason || `${event.decision.stage}: ${event.decision.outcome}`}
        >
          {event.decision.stage} · {event.decision.outcome}
        </span>
      {/if}
      {#if !expanded && escalated}
        <span class="flex-none font-mono text-[10px] text-accent-text bg-accent-soft border border-accent/25 rounded px-1 py-[1px] leading-none">
          → #{escalated.channel_id}
        </span>
      {/if}
      {#if !expanded && hasPayload}
        <span class="flex-none font-mono text-[10px] text-text-soft bg-surface-alt border border-border-subtle rounded px-1 py-[1px] leading-none">
          JSON
        </span>
      {/if}
    </span>
  </button>

  {#if expanded}
    <section
      aria-label={`Details for ${event.type}`}
      class="border-t border-border-subtle/70 bg-surface-alt/55 pl-[38px] max-md:pl-3 pr-3 py-2.5 flex flex-col gap-2 min-w-0"
    >
      <div class="flex flex-wrap items-center justify-between gap-2 text-[11px] font-mono text-text-soft">
        <div class="flex flex-wrap items-center gap-x-2.5 gap-y-1 min-w-0">
          {#each metaParts as part, idx (idx)}
            <span>{part}</span>
          {/each}
          {#if event.trust}
            <Badge
              text={isTrusted ? "Trusted" : "Untrusted"}
              variant={isTrusted ? "ok" : "warn"}
              title={`Trust source: ${event.trust.source || "default"}`}
            />
          {/if}
        </div>
        <button
          type="button"
          class="btn btn-sm btn-ghost h-6 min-h-6 px-2 text-[11px] font-mono"
          aria-label="Copy event JSON"
          onclick={(ev) => {
            ev.stopPropagation();
            void appStore.copyText(JSON.stringify(event, null, 2));
          }}
        >
          Copy
        </button>
      </div>

      {#if event.summary && event.summary !== event.title}
        <div class="text-[12.5px] leading-[1.45] text-text-muted whitespace-pre-wrap wrap-anywhere break-words">
          {event.summary}
        </div>
      {/if}

      {#if assistantExcerpt && !event.summary?.includes(assistantExcerpt)}
        <blockquote class="m-0 pl-2.5 border-l-2 border-border-strong text-xs text-text-soft whitespace-pre-wrap wrap-anywhere break-words">
          {assistantExcerpt}
        </blockquote>
      {/if}

      {#if hasPayload}
        <details class="text-xs">
          <summary class="cursor-pointer select-none text-text-soft hover:text-text">
            Payload
          </summary>
          <pre class="mt-1.5 mb-0 p-2.5 rounded-[8px] border border-border-subtle bg-code-bg font-mono text-[11.5px] leading-[1.4] overflow-x-auto max-h-[260px] overflow-y-auto">{payloadJson}</pre>
        </details>
      {/if}

      <div class="flex flex-wrap items-center gap-2">
        <button
          type="button"
          class="btn btn-sm btn-primary"
          disabled={busy}
          onclick={toggleEscalate}
        >
          Escalate
        </button>
        <button
          type="button"
          class="btn btn-sm"
          aria-expanded={traceOpen}
          onclick={() => {
            traceOpen = !traceOpen;
          }}
        >
          {traceOpen ? "Hide Trace" : "Trace Decision"}
        </button>
        {#if event.decision?.digest_id}
          <button
            type="button"
            class="btn btn-sm"
            onclick={() =>
              onNavigate(`#agent/triage/digests/${encodeURIComponent(event.decision?.digest_id || "")}`)}
          >
            Digest ↗
          </button>
        {/if}
        {#if canManageTrust && onSetTrust}
          <button
            type="button"
            class="btn btn-sm"
            disabled={busy}
            aria-expanded={hasActor ? trustPickerOpen : undefined}
            onclick={handleTrustButtonClick}
          >
            {nextTrustLabel}
          </button>
        {/if}
        {#if sessionID && onInspectSession}
          <button
            type="button"
            class="btn btn-sm"
            disabled={busy}
            onclick={() => onInspectSession(sessionID)}
          >
            Inspect session
          </button>
        {/if}
        {#if escalated}
          <button
            type="button"
            class="badge badge-info cursor-pointer border-0"
            onclick={() =>
              onNavigate(
                `#chat/${encodeURIComponent(escalated.channel_id)}?topic=${encodeURIComponent(escalated.topic_id)}`
              )}
          >
            Escalated → #{escalated.channel_id}
          </button>
        {/if}
      </div>

      {#if canManageTrust && onSetTrust && trustPickerOpen && hasActor}
        <div class="mt-0.5 px-3 py-2 border border-border-subtle rounded-[10px] bg-surface flex flex-wrap items-center gap-2 text-xs">
          <span class="text-text-soft">Apply {nextTrustLabel.toLowerCase()} rule:</span>
          <button
            type="button"
            class="btn btn-sm btn-primary"
            disabled={busy}
            onclick={() => void submitTrust("actor")}
          >
            {nextTrustLabel} actor ({event.actor})
          </button>
          <button
            type="button"
            class="btn btn-sm"
            disabled={busy}
            onclick={() => void submitTrust("category")}
          >
            {nextTrustLabel} all {event.source || "fleet"} · {event.type}
          </button>
          <button
            type="button"
            class="btn btn-sm"
            disabled={busy}
            onclick={() => {
              trustPickerOpen = false;
            }}
          >
            Cancel
          </button>
        </div>
      {/if}

      {#if traceOpen}
        <EventTraceTimeline mode="event" targetId={event.id} {onNavigate} />
      {/if}

      <div
        class={`${escalateOpen ? "" : "hidden "}mt-1 px-3 py-2.5 border border-border-subtle rounded-[10px] bg-surface flex flex-col gap-2`}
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
            {#each channelOptions as ch (ch.id)}
              <option value={ch.id}>{ch.title || `#${ch.id}`}</option>
            {/each}
          </select>
        </div>
        <textarea
          bind:this={noteInputEl}
          class="w-full resize-y min-h-[54px]"
          placeholder="Optional prompt/instructions (e.g., investigate why this fired or recommend next steps)..."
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
    </section>
  {/if}
</li>
