<script lang="ts">
  import { tick, untrack } from "svelte";
  import { relTime } from "../../lib/api";
  import { describeDigestDisposition } from "../../lib/digest";
  import type { DigestReadObserver } from "../../lib/digestVisibility";
  import { sourceBadgeVariant } from "../../lib/inbox";
  import { handleTextareaSubmitKeydown } from "../../lib/textareaSubmit";
  import type { DigestItem } from "../../lib/types";
  import Badge from "../Badge.svelte";

  interface Props {
    item: DigestItem;
    isRead: boolean;
    busy: boolean;
    defaultExpanded?: boolean;
    onEscalate: (item: DigestItem, channel: string, note: string) => Promise<void>;
    onMuteSimilar: (item: DigestItem) => Promise<void>;
    onMarkUnread: (item: DigestItem) => Promise<void>;
    onDigestAction?: (
      item: DigestItem,
      action: "open_thread" | "investigate" | "done" | "snooze",
      opts?: { snoozeHours?: number }
    ) => Promise<void>;
    onNavigate: (hash: string) => void;
    readObserver?: DigestReadObserver | null;
  }

  let {
    item,
    isRead,
    busy,
    defaultExpanded,
    onEscalate,
    onMuteSimilar,
    onMarkUnread,
    onDigestAction,
    onNavigate,
    readObserver = null,
  }: Props = $props();

  const initialExpanded = untrack(
    () => defaultExpanded ?? (!isRead && (!item.status || item.status === "unread"))
  );

  let expanded = $state(initialExpanded);
  let escalateOpen = $state(false);
  let escalateChannel = $state("");
  let escalateNote = $state("");
  let noteInputEl = $state<HTMLTextAreaElement | null>(null);

  const isUnreadStatus = $derived(!isRead && (!item.status || item.status === "unread"));
  const isNoiseStatus = $derived((item.status || "").toLowerCase() === "noise");

  const canMarkUnread = $derived(
    isRead && (item.status === "read" || item.status === "dismissed")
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
      "flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle shadow-card min-w-0 transition-opacity";

    if (isUnreadStatus) {
      return `${base} border-l-[3px] border-l-accent bg-surface opacity-100`;
    }

    if (expanded) {
      return `${base} bg-surface opacity-100`;
    }

    if (isNoiseStatus) {
      return `${base} bg-surface-alt opacity-60 hover:opacity-100`;
    }

    return `${base} bg-surface-alt opacity-75 hover:opacity-100`;
  });

  function toggleEscalate() {
    escalateOpen = !escalateOpen;

    if (escalateOpen) {
      expanded = true;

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

  function trackVisibility(
    node: HTMLElement,
    params: { id: string; track: boolean; observer: DigestReadObserver | null }
  ) {
    let cleanup =
      params.track && params.observer ? params.observer.observe(node, params.id) : undefined;

    return {
      update(next: { id: string; track: boolean; observer: DigestReadObserver | null }) {
        cleanup?.();
        cleanup = next.track && next.observer ? next.observer.observe(node, next.id) : undefined;
      },
      destroy() {
        cleanup?.();
      },
    };
  }
</script>

<article
  class={cardCls}
  use:trackVisibility={{ id: item.id, track: isUnreadStatus, observer: readObserver }}
>
  <div class="flex flex-wrap items-center justify-between gap-2">
    <div class="flex flex-wrap items-center gap-2 min-w-0 flex-1">
      <Badge
        text={item.category || item.source || "digest"}
        variant={sourceBadgeVariant(item.source || item.category)}
      />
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
      <button
        type="button"
        class="flex items-center gap-1.5 min-w-0 text-left bg-transparent border-0 p-0 cursor-pointer text-text font-semibold"
        aria-expanded={expanded}
        onclick={() => {
          expanded = !expanded;
        }}
      >
        <span class="text-[11px] text-text-soft shrink-0">{expanded ? "▾" : "▸"}</span>
        <span class={expanded ? "break-words" : "truncate"}>{item.title || item.id}</span>
      </button>
    </div>
    <span class="text-xs text-text-soft shrink-0">{metaParts.join(" · ")}</span>
  </div>

  {#if expanded}
    {#if item.summary}
      <div
        class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap break-words line-clamp-4"
      >
        {item.summary}
      </div>
    {/if}

    {#if Array.isArray(item.bullets) && item.bullets.length > 0}
      <ul
        class="mt-1.5 mr-0 mb-2 ml-[18px] p-0 list-disc text-[13px] text-text-muted [&_li]:mb-[3px]"
      >
        {#each item.bullets as bullet, idx (`${idx}:${String(bullet)}`)}
          <li>{String(bullet)}</li>
        {/each}
      </ul>
    {/if}

    {#if item.triage_note}
      <div
        class="text-xs text-text-soft bg-surface-2/60 border border-border-subtle rounded-[8px] px-2.5 py-1.5"
      >
        Triage: {item.triage_note}
      </div>
    {/if}

    <div class="flex flex-wrap gap-2 mt-0.5">
      {#if onDigestAction}
        <button
          type="button"
          class="btn btn-sm btn-primary"
          disabled={busy}
          onclick={() => void onDigestAction(item, "open_thread")}
        >
          Open thread
        </button>
        <button
          type="button"
          class="btn btn-sm"
          disabled={busy}
          onclick={() => void onDigestAction(item, "investigate")}
        >
          Investigate
        </button>
        {#if (item.status || "").toLowerCase() !== "handled"}
          <button
            type="button"
            class="btn btn-sm"
            disabled={busy}
            onclick={() => void onDigestAction(item, "snooze", { snoozeHours: 4 })}
          >
            Snooze 4h
          </button>
          <button
            type="button"
            class="btn btn-sm"
            disabled={busy}
            onclick={() => void onDigestAction(item, "done")}
          >
            Done
          </button>
        {/if}
      {/if}
      <button
        type="button"
        class={!onDigestAction && isUnreadStatus ? "btn btn-sm btn-primary" : "btn btn-sm"}
        disabled={busy}
        onclick={toggleEscalate}
      >
        Escalate
      </button>
      <button
        type="button"
        class="btn btn-sm"
        disabled={busy}
        onclick={() => void onMuteSimilar(item)}
      >
        Mute similar
      </button>
      {#if canMarkUnread}
        <button
          type="button"
          class="btn btn-sm"
          disabled={busy}
          onclick={() => void onMarkUnread(item)}
        >
          Mark unread
        </button>
      {/if}
    </div>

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
  {/if}
</article>
