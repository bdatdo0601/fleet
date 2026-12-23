<script lang="ts">
  import type { BriefingActionOptions } from "../../lib/chat/briefingActions";
  import type { BriefingItem } from "../../lib/chat/briefingGroups";
  import type { MergeTargetOption } from "../../lib/chat/briefingTracks";
  import type { DigestActionKind } from "../../lib/inboxDigestHelpers";
  import { appStore } from "../../lib/stores/app.svelte";

  interface Props {
    item: BriefingItem;
    mergeTargets: MergeTargetOption[];
    onClose: () => void;
    onAction: (
      item: BriefingItem,
      action: DigestActionKind,
      opts?: BriefingActionOptions,
    ) => Promise<void> | void;
    onMergeInto: (target: MergeTargetOption) => Promise<void> | void;
    onMoveWorkstream: () => void;
    onOpenRank: () => void;
    onOpenRule: () => void;
    onRegenerateVisual?: () => void;
  }

  let {
    item,
    mergeTargets,
    onClose,
    onAction,
    onMergeInto,
    onMoveWorkstream,
    onOpenRank,
    onOpenRule,
    onRegenerateVisual,
  }: Props = $props();

  const itemCls =
    "text-left max-md:min-h-10 px-2 py-1 rounded-[6px] bg-transparent border-0 text-text hover:bg-surface-alt cursor-pointer";

  const headingCls = "px-2 py-0.5 text-[10px] font-semibold uppercase tracking-[0.04em] text-text-soft";
</script>

<div
  class="basis-full min-w-0 p-1 rounded-[8px] border border-border-strong bg-surface shadow-overlay flex flex-col gap-0.5 text-xs"
  role="menu"
  aria-label="Briefing item actions"
>
  <div class={headingCls}>Later / Watch</div>
  <button
    type="button"
    class={itemCls}
    role="menuitem"
    onclick={() => {
      onClose();
      void onAction(item, "defer", { hours: 2 });
    }}
  >
    Snooze 2h
  </button>
  <button
    type="button"
    class={itemCls}
    role="menuitem"
    onclick={() => {
      onClose();
      void onAction(item, "defer", { untilPreset: "tomorrow_morning" });
    }}
  >
    Tomorrow morning
  </button>
  <button
    type="button"
    class={itemCls}
    role="menuitem"
    onclick={() => {
      onClose();
      void onAction(item, "watch", { waitFor: "Next update" });
    }}
  >
    Watch until next update
  </button>

  <div class="h-px bg-border my-0.5"></div>
  <div class={headingCls}>Close</div>
  <button
    type="button"
    class={itemCls}
    role="menuitem"
    onclick={() => {
      onClose();
      void onAction(item, "resolve");
    }}
  >
    Finish & close
  </button>

  <div class="h-px bg-border my-0.5"></div>
  <div class={headingCls}>Organize</div>
  <button type="button" class={itemCls} role="menuitem" onclick={onMoveWorkstream}>
    Move to workstream…
  </button>
  {#if onRegenerateVisual}
    <button type="button" class={itemCls} role="menuitem" onclick={onRegenerateVisual}>
      Regenerate visual
    </button>
  {/if}
  {#if mergeTargets.length > 0}
    {#each mergeTargets.slice(0, 4) as target (target.id)}
      <button
        type="button"
        class={`${itemCls} truncate text-text-muted`}
        role="menuitem"
        title={`Merge into ${target.title} (${target.groupLabel})`}
        onclick={() => void onMergeInto(target)}
      >
        Merge → {target.title}
      </button>
    {/each}
  {/if}

  <div class="h-px bg-border my-0.5"></div>
  <div class={headingCls}>Mute / Priority</div>
  <button
    type="button"
    class={itemCls}
    role="menuitem"
    onclick={() => {
      onClose();
      void onAction(item, "mute_thread");
    }}
  >
    Mute this thread
  </button>
  <button type="button" class={itemCls} role="menuitem" onclick={onOpenRank}>Tune priority (Rank)…</button>
  <button type="button" class={itemCls} role="menuitem" onclick={onOpenRule}>Add rule…</button>
  <button
    type="button"
    class={`${itemCls} text-text-muted`}
    role="menuitem"
    onclick={() => {
      onClose();
      appStore.navigate("#agent/triage/rules");
    }}
  >
    Manage Triage Rules →
  </button>
</div>
