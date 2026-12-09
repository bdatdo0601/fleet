<script lang="ts">
  import { tick } from "svelte";
  import { relTime } from "../../lib/api";
  import {
    eventSeverityBorderClass,
    eventSeverityVariant,
    extractEventAssistantExcerpt,
    extractEventSessionID,
  } from "../../lib/eventsStream";
  import { handleTextareaSubmitKeydown } from "../../lib/textareaSubmit";
  import type { FleetEvent } from "../../lib/types";
  import Badge from "../Badge.svelte";

  export interface EventEscalationResult {
    channel_id: string;
    topic_id: string;
  }

  interface Props {
    event: FleetEvent;
    channels: readonly { id: string; title?: string }[];
    busy: boolean;
    escalated?: EventEscalationResult | null;
    onEscalate: (event: FleetEvent, channel: string, note: string) => Promise<void>;
    onInspectSession?: (sessionId: string) => void;
    onNavigate: (hash: string) => void;
  }

  let {
    event,
    channels,
    busy,
    escalated = null,
    onEscalate,
    onInspectSession,
    onNavigate,
  }: Props = $props();

  let escalateOpen = $state(false);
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
  const borderClass = $derived(eventSeverityBorderClass(event.severity));

  const metaParts = $derived(
    [
      event.source ? `src:${event.source}` : "",
      event.actor ? `actor:${event.actor}` : "",
      event.subject || "",
      `#${event.id}`,
      relTime(event.created_at),
    ].filter(Boolean)
  );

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
</script>

<article
  class={`flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card shrink-0 min-w-0 overflow-hidden ${borderClass}`}
  data-event-id={String(event.id)}
>
  <div class="flex flex-wrap items-baseline justify-between gap-2 min-w-0">
    <div class="inline-flex flex-wrap items-center gap-2 min-w-0">
      <Badge text={event.severity || "info"} variant={eventSeverityVariant(event.severity)} />
      <code class="font-mono text-xs px-[6px] py-[1px] rounded-[5px] bg-surface-alt border border-border-subtle text-text-muted">
        {event.type}
      </code>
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
      <strong class="min-w-0 wrap-anywhere break-words">{event.title || event.type}</strong>
    </div>
    <span class="text-xs text-text-soft min-w-0 wrap-anywhere break-words" title={event.created_at}>
      {metaParts.join(" · ")}
    </span>
  </div>

  {#if event.summary && event.summary !== event.title}
    <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap wrap-anywhere break-words line-clamp-4">
      {event.summary}
    </div>
  {/if}

  {#if assistantExcerpt && !event.summary?.includes(assistantExcerpt)}
    <blockquote class="m-0 pl-2.5 border-l-2 border-border text-xs text-text-soft whitespace-pre-wrap wrap-anywhere break-words line-clamp-3">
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

  <div class="flex flex-wrap items-center gap-2 mt-0.5">
    <button
      type="button"
      class="btn btn-sm btn-primary"
      disabled={busy}
      onclick={toggleEscalate}
    >
      Escalate
    </button>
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
  </div>

  <div
    class={`${escalateOpen ? "" : "hidden "}mt-1.5 px-3 py-2.5 border border-border-subtle rounded-[10px] bg-surface-alt flex flex-col gap-2`}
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
</article>
