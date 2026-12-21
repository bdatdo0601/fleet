<script lang="ts">
  import type { BriefingGroup, BriefingItem } from "../../lib/chat/briefingGroups";
  import type { MergeTargetOption } from "../../lib/chat/briefingTracks";
  import type { DigestActionKind } from "../../lib/inboxDigestHelpers";
  import type { DigestIgnoreScope } from "../../lib/triageTypes";
  import Badge from "../Badge.svelte";
  import BriefingItemRow from "./BriefingItemRow.svelte";

  interface Props {
    group: BriefingGroup;
    expanded: boolean;
    clearing?: boolean;
    busyIds: Record<string, boolean>;
    timestampsById: Record<string, string>;
    nowMs: number;
    mergeTargets?: MergeTargetOption[];
    onToggleGroup: (key: string) => void;
    onClearGroup: (key: string) => Promise<void> | void;
    onFocusTopic?: (topicID: string, channelID?: string) => Promise<void> | void;
    onRefreshBoard?: () => Promise<void> | void;
    onAction: (
      item: BriefingItem,
      action: DigestActionKind,
      opts?: { hours?: number; scope?: DigestIgnoreScope; onTimeout?: string; forceNewTopic?: boolean },
    ) => Promise<void> | void;
  }

  let {
    group,
    expanded,
    clearing = false,
    busyIds,
    timestampsById,
    nowMs,
    mergeTargets = [],
    onToggleGroup,
    onClearGroup,
    onFocusTopic,
    onRefreshBoard,
    onAction,
  }: Props = $props();

  let showAll = $state(false);

  const visibleItems = $derived(showAll ? group.items : group.items.slice(0, 4));
  const hiddenCount = $derived(Math.max(0, group.items.length - visibleItems.length));
</script>

<section class="rounded-[10px] border border-border-subtle bg-surface-2/20 overflow-hidden shrink-0 min-w-0">
  <div class="flex items-center justify-between gap-2 px-2.5 py-1.5 bg-surface-alt/35 border-b border-border-subtle/60 min-w-0">
    <button
      type="button"
      class="flex items-center gap-1.5 min-w-0 flex-1 text-left bg-transparent border-0 p-0 cursor-pointer text-text font-semibold text-xs"
      aria-expanded={expanded ? "true" : "false"}
      onclick={() => onToggleGroup(group.key)}
    >
      <span class="text-[11px] text-text-soft shrink-0">{expanded ? "▾" : "▸"}</span>
      {#if group.actionCount > 0}
        <span class="w-1.5 h-1.5 rounded-full bg-warn-text shrink-0" aria-hidden="true"></span>
      {/if}
      <span class="truncate">{group.label}</span>
      <Badge
        text={`${group.items.length}`}
        variant={group.actionCount > 0 ? "warn" : "neutral"}
      />
    </button>

    <button
      type="button"
      class="bg-transparent border-0 px-1.5 py-0.5 rounded-[5px] text-[11px] font-medium text-text-soft hover:text-text hover:bg-surface-alt cursor-pointer shrink-0"
      disabled={clearing}
      onclick={() => void onClearGroup(group.key)}
    >
      Clear
    </button>
  </div>

  {#if expanded}
    <div class="flex flex-col divide-y divide-border-subtle/50 min-w-0">
      {#each visibleItems as item (item.digest_id)}
        <BriefingItemRow
          {item}
          timestamp={timestampsById[item.digest_id] || ""}
          {nowMs}
          busy={clearing || Boolean(busyIds[item.digest_id])}
          urgent={false}
          standalone={false}
          mergeTargets={mergeTargets.filter((target) => target.id !== item.digest_id)}
          {onFocusTopic}
          {onRefreshBoard}
          {onAction}
        />
      {/each}

      {#if hiddenCount > 0 || (showAll && group.items.length > 4)}
        <button
          type="button"
          class="text-left px-2.5 py-1.5 bg-transparent border-0 cursor-pointer text-[11px] font-medium text-text-soft hover:text-text hover:bg-surface-alt/40"
          onclick={() => {
            showAll = !showAll;
          }}
        >
          {showAll ? "Show fewer" : `+ ${hiddenCount} more`}
        </button>
      {/if}
    </div>
  {/if}
</section>
