<script lang="ts">
  import { relTime } from "../../lib/api";
  import {
    type BriefingItem,
    briefLineForItem,
    formatBriefingNextCheckHint,
  } from "../../lib/chat/briefingGroups";
  import type { DigestIgnoreScope } from "../../lib/digest";
  import type { DigestActionKind } from "../../lib/inboxDigestHelpers";
  import Badge from "../Badge.svelte";

  interface Props {
    item: BriefingItem;
    timestamp?: string;
    nowMs: number;
    busy?: boolean;
    urgent?: boolean;
    onAction: (
      item: BriefingItem,
      action: DigestActionKind,
      opts?: { hours?: number; scope?: DigestIgnoreScope; onTimeout?: string },
    ) => Promise<void> | void;
  }

  let {
    item,
    timestamp = "",
    nowMs,
    busy = false,
    urgent = false,
    onAction,
  }: Props = $props();

  let expanded = $state(false);
  let menuOpen = $state(false);
  let wrapEl = $state<HTMLDivElement | null>(null);

  const line = $derived(briefLineForItem(item));
  const sevLower = $derived(item.severity.trim().toLowerCase());
  const isNeedsInput = $derived(item.briefing_state.trim().toLowerCase() === "needs_input");

  const isActionItem = $derived(
    urgent || item.urgency.trim().toLowerCase() === "action" || sevLower === "warn" || isNeedsInput,
  );

  const recheckHint = $derived(formatBriefingNextCheckHint(item.next_check_at, nowMs));

  const hasDetail = $derived(
    Boolean(
      (item.summary && item.summary.trim() !== line) ||
        item.suggested_action ||
        recheckHint ||
        item.title !== line,
    ),
  );

  const dotCls = $derived(
    sevLower === "critical" || sevLower === "error"
      ? "bg-danger-text"
      : isActionItem
        ? "bg-warn-text"
        : "bg-info-text",
  );

  function closeMenu() {
    menuOpen = false;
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

<article class="rounded-[8px] border border-border-subtle bg-surface-2/40 px-2.5 py-1.5 flex flex-col gap-1 min-w-0">
  <div class="flex items-center justify-between gap-2 min-w-0">
    <button
      type="button"
      class="flex items-center gap-1.5 min-w-0 flex-1 text-left bg-transparent border-0 p-0 cursor-pointer"
      aria-expanded={expanded ? "true" : "false"}
      onclick={() => {
        expanded = !expanded;
      }}
    >
      <span class={`w-2 h-2 rounded-full shrink-0 ${dotCls}`} aria-hidden="true"></span>
      <span class="text-[12.5px] font-medium leading-[1.35] text-text truncate" title={line}>
        {line}
      </span>
      {#if timestamp}
        <span class="text-[10.5px] text-text-soft shrink-0 font-mono">
          {relTime(timestamp)}
        </span>
      {/if}
    </button>

    <div bind:this={wrapEl} class="relative flex items-center gap-1 shrink-0">
      {#if urgent}
        <button
          type="button"
          class="btn px-2 py-[2px] text-[11px] btn-primary"
          disabled={busy}
          onclick={() => void onAction(item, "investigate")}
        >
          Investigate
        </button>
      {:else}
        <button
          type="button"
          class="btn px-2 py-[2px] text-[11px]"
          disabled={busy}
          onclick={() => void onAction(item, "open_thread")}
        >
          Thread
        </button>
      {/if}

      <button
        type="button"
        class="btn px-1.5 py-[2px] text-[11px]"
        aria-label="Done"
        title="Mark done"
        disabled={busy}
        onclick={() => void onAction(item, "done")}
      >
        ✓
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
          class="absolute right-0 top-[calc(100%+4px)] z-[var(--z-overlay)] w-[210px] p-1 rounded-[8px] border border-border-strong bg-surface shadow-overlay flex flex-col gap-0.5 text-xs"
          role="menu"
          aria-label="Briefing item actions"
        >
          {#if urgent}
            <button
              type="button"
              class="text-left px-2 py-1.5 rounded-[6px] bg-transparent border-0 text-text hover:bg-surface-alt cursor-pointer"
              role="menuitem"
              onclick={() => {
                closeMenu();
                void onAction(item, "open_thread");
              }}
            >
              Open Thread
            </button>
          {:else}
            <button
              type="button"
              class="text-left px-2 py-1.5 rounded-[6px] bg-transparent border-0 text-text hover:bg-surface-alt cursor-pointer"
              role="menuitem"
              onclick={() => {
                closeMenu();
                void onAction(item, "investigate");
              }}
            >
              Investigate in Thread
            </button>
          {/if}

          <div class="h-px bg-border my-0.5"></div>
          <div class="px-2 py-0.5 text-[10px] font-semibold uppercase tracking-[0.04em] text-text-soft">
            Defer
          </div>
          <button
            type="button"
            class="text-left px-2 py-1 rounded-[6px] bg-transparent border-0 text-text hover:bg-surface-alt cursor-pointer"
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
            class="text-left px-2 py-1 rounded-[6px] bg-transparent border-0 text-text hover:bg-surface-alt cursor-pointer"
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
            class="text-left px-2 py-1 rounded-[6px] bg-transparent border-0 text-text hover:bg-surface-alt cursor-pointer"
            role="menuitem"
            onclick={() => {
              closeMenu();
              void onAction(item, "defer", { hours: 24 });
            }}
          >
            Defer 24h
          </button>

          <div class="h-px bg-border my-0.5"></div>
          <div class="px-2 py-0.5 text-[10px] font-semibold uppercase tracking-[0.04em] text-text-soft">
            Mute
          </div>
          <button
            type="button"
            class="text-left px-2 py-1 rounded-[6px] bg-transparent border-0 text-text hover:bg-surface-alt cursor-pointer"
            role="menuitem"
            onclick={() => {
              closeMenu();
              void onAction(item, "ignore_events", { hours: 24, scope: "item" });
            }}
          >
            Mute this item (24h)
          </button>
          {#if item.ignore_source_target}
            <button
              type="button"
              class="text-left px-2 py-1 rounded-[6px] bg-transparent border-0 text-text hover:bg-surface-alt cursor-pointer"
              role="menuitem"
              onclick={() => {
                closeMenu();
                void onAction(item, "ignore_events", { hours: 24, scope: "briefing_only" });
              }}
            >
              Keep source in briefings only
            </button>
            <button
              type="button"
              class="text-left px-2 py-1 rounded-[6px] bg-transparent border-0 text-danger-text hover:bg-surface-alt cursor-pointer"
              role="menuitem"
              onclick={() => {
                closeMenu();
                void onAction(item, "ignore_events", { hours: 24, scope: "source" });
              }}
            >
              Mute matching events (24h)
            </button>
          {/if}
        </div>
      {/if}
    </div>
  </div>

  {#if expanded}
    <div class="flex flex-col gap-1.5 pl-3.5 pt-1 border-t border-border-subtle/70 text-[11.5px] leading-[1.4]">
      {#if item.title && item.title !== line}
        <div class="font-semibold text-text break-words">{item.title}</div>
      {/if}

      {#if item.summary}
        <div class="text-text-muted whitespace-pre-wrap break-words">{item.summary}</div>
      {/if}

      {#if item.suggested_action || isNeedsInput}
        <div class="flex flex-wrap items-center gap-1.5 rounded-[6px] bg-surface-alt/70 border border-border-subtle px-2 py-1">
          {#if isNeedsInput}
            <Badge text="Needs input" variant="warn" />
          {/if}
          {#if item.suggested_action}
            <span class="text-text">{item.suggested_action}</span>
          {/if}
        </div>
      {/if}

      {#if hasDetail || item.group_label}
        <div class="flex flex-wrap items-center gap-2 text-[10.5px] text-text-soft">
          {#if item.group_label}
            <span>{item.group_label}</span>
          {/if}
          {#if recheckHint}
            <span>· {recheckHint}</span>
          {/if}
          {#if item.check_count > 0}
            <span>· checked {item.check_count}x</span>
          {/if}
        </div>
      {/if}
    </div>
  {/if}
</article>
