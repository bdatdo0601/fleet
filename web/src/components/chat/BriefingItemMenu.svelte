<script lang="ts">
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
      opts?: { hours?: number; onTimeout?: string },
    ) => Promise<void> | void;
    onMergeInto: (target: MergeTargetOption) => Promise<void> | void;
    onOpenNoise: () => void;
    onOpenRule: () => void;
  }

  let { item, mergeTargets, onClose, onAction, onMergeInto, onOpenNoise, onOpenRule }: Props = $props();

  const itemCls =
    "text-left max-md:min-h-10 px-2 py-1 rounded-[6px] bg-transparent border-0 text-text hover:bg-surface-alt cursor-pointer";

  const headingCls = "px-2 py-0.5 text-[10px] font-semibold uppercase tracking-[0.04em] text-text-soft";

  const deferOptions = [
    { label: "Defer 4h", opts: { hours: 4 } },
    { label: "Defer to next briefing", opts: { onTimeout: "briefing" } },
    { label: "Defer 24h", opts: { hours: 24 } },
  ] as const;
</script>

<div
  class="basis-full min-w-0 p-1 rounded-[8px] border border-border-strong bg-surface shadow-overlay flex flex-col gap-0.5 text-xs"
  role="menu"
  aria-label="Briefing item actions"
>
  <div class={headingCls}>Defer</div>
  {#each deferOptions as opt (opt.label)}
    <button
      type="button"
      class={itemCls}
      role="menuitem"
      onclick={() => {
        onClose();
        void onAction(item, "defer", opt.opts);
      }}
    >
      {opt.label}
    </button>
  {/each}

  {#if mergeTargets.length > 0}
    <div class="h-px bg-border my-0.5"></div>
    <div class={headingCls}>Merge into Briefing</div>
    {#each mergeTargets.slice(0, 6) as target (target.id)}
      <button
        type="button"
        class={`${itemCls} truncate`}
        role="menuitem"
        title={`${target.title} (${target.groupLabel})`}
        onclick={() => void onMergeInto(target)}
      >
        {target.title}
      </button>
    {/each}
  {/if}

  <div class="h-px bg-border my-0.5"></div>
  <button type="button" class={itemCls} role="menuitem" onclick={onOpenNoise}>Noise / Teach…</button>
  <button type="button" class={itemCls} role="menuitem" onclick={onOpenRule}>Control / Add Rule…</button>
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
