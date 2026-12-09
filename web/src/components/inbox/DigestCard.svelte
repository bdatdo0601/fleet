<script lang="ts">
  import { tick } from "svelte";
  import { relTime } from "../../lib/api";
  import type { DigestReadObserver } from "../../lib/digestVisibility";
  import { sourceBadgeVariant } from "../../lib/inbox";
  import { handleTextareaSubmitKeydown } from "../../lib/textareaSubmit";
  import type { DigestItem } from "../../lib/types";
  import Badge from "../Badge.svelte";

  interface Props {
    item: DigestItem;
    isRead: boolean;
    busy: boolean;
    onEscalate: (item: DigestItem, channel: string, note: string) => Promise<void>;
    onMuteSimilar: (item: DigestItem) => Promise<void>;
    onMarkUnread: (item: DigestItem) => Promise<void>;
    onNavigate: (hash: string) => void;
    readObserver?: DigestReadObserver | null;
  }

  let {
    item,
    isRead,
    busy,
    onEscalate,
    onMuteSimilar,
    onMarkUnread,
    onNavigate,
    readObserver = null,
  }: Props = $props();

  let escalateOpen = $state(false);
  let escalateChannel = $state("");
  let escalateNote = $state("");
  let noteInputEl = $state<HTMLTextAreaElement | null>(null);

  const defaultChannel = $derived(
    (item.suggested_channel || item.target_channel) === "work" ? "work" : "general"
  );

  const selectedChannel = $derived(escalateChannel || defaultChannel);

  const metaParts = $derived(
    [item.source || "", relTime(item.updated_at || item.created_at)].filter(Boolean)
  );

  const cardCls = $derived(
    isRead
      ? "flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-[color-mix(in_srgb,var(--surface-alt)_60%,var(--surface))] shadow-card min-w-0 opacity-90"
      : "flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle border-l-[3px] border-l-accent bg-surface shadow-card min-w-0"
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
    await onEscalate(item, selectedChannel, escalateNote.trim());
    escalateOpen = false;
    escalateNote = "";
  }

  function navigateEscalatedTopic() {
    if (!item.escalated_topic_id) {
      return;
    }

    const ch = item.escalated_channel || "general";
    onNavigate(`#chat/${encodeURIComponent(ch)}?topic=${encodeURIComponent(item.escalated_topic_id)}`);
  }

  function trackVisibility(
    node: HTMLElement,
    params: { id: string; read: boolean; observer: DigestReadObserver | null }
  ) {
    let cleanup =
      !params.read && params.observer ? params.observer.observe(node, params.id) : undefined;

    return {
      update(next: { id: string; read: boolean; observer: DigestReadObserver | null }) {
        cleanup?.();
        cleanup = !next.read && next.observer ? next.observer.observe(node, next.id) : undefined;
      },
      destroy() {
        cleanup?.();
      },
    };
  }
</script>

<article class={cardCls} use:trackVisibility={{ id: item.id, read: isRead, observer: readObserver }}>
  <div class="flex flex-wrap items-baseline justify-between gap-2">
    <div class="inline-flex flex-wrap items-center gap-2 min-w-0">
      <Badge
        text={item.category || item.source || "digest"}
        variant={sourceBadgeVariant(item.source || item.category)}
      />
      {#if (item.event_count || 0) > 1}
        <Badge text={`${item.event_count} events`} variant="neutral" />
      {/if}
      {#if item.escalated_topic_id}
        <button
          type="button"
          class="badge badge-info cursor-pointer border-0"
          onclick={navigateEscalatedTopic}
        >
          Escalated → #{item.escalated_channel || "general"}
        </button>
      {:else if isRead}
        <Badge text="Read" variant="neutral" />
      {/if}
      <strong>{item.title || item.id}</strong>
    </div>
    <span class="text-xs text-text-soft">{metaParts.join(" · ")}</span>
  </div>

  {#if item.summary}
    <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap break-words line-clamp-4">
      {item.summary}
    </div>
  {/if}

  {#if Array.isArray(item.bullets) && item.bullets.length > 0}
    <ul class="mt-1.5 mr-0 mb-2 ml-[18px] p-0 list-disc text-[13px] text-text-muted [&_li]:mb-[3px]">
      {#each item.bullets as bullet, idx (`${idx}:${String(bullet)}`)}
        <li>{String(bullet)}</li>
      {/each}
    </ul>
  {/if}

  <div class="flex flex-wrap gap-2 mt-0.5">
    <button
      type="button"
      class={isRead ? "btn btn-sm" : "btn btn-sm btn-primary"}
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
    {#if isRead}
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
</article>
