<script lang="ts">
  import type { DrawerChannelChip } from "../../../lib/chat/topics";
  import type { TopicPanel } from "./topicsDrawerHelpers";

  interface Props {
    panel: TopicPanel;
    selectMode: boolean;
    tidying: boolean;
    onCreateTopic?: () => void;
    onToggleSelectMode: () => void;
    onTidyTopics?: () => void;
    visible: boolean;
    channelChips: DrawerChannelChip[];
    effectiveChannelFilter: string;
    totalChipOngoing: number;
    filterText: string;
    onSelectChannel: (channel: string) => void;
  }

  let {
    panel = $bindable(),
    selectMode,
    tidying,
    onCreateTopic,
    onToggleSelectMode,
    onTidyTopics,
    visible,
    channelChips,
    effectiveChannelFilter,
    totalChipOngoing,
    filterText = $bindable(),
    onSelectChannel,
  }: Props = $props();
</script>

<div class={visible ? "px-3 py-2 border-b border-border flex flex-col gap-[6px]" : "hidden"}>
  {#if channelChips.length > 1}
    <div class="flex flex-wrap items-center gap-1">
      <button
        type="button"
        class={`inline-flex items-center gap-[5px] px-[9px] py-[3px] text-[11.5px] rounded-full border font-medium cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-140 ${effectiveChannelFilter === "all" ? "bg-accent border-accent text-accent-fg shadow-btn" : "border-border-subtle bg-surface text-text-muted hover:bg-surface-alt hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))] hover:text-text"}`}
        onclick={() => onSelectChannel("all")}
      >
        {totalChipOngoing > 0 ? `All (${totalChipOngoing})` : "All"}
      </button>
      {#each channelChips as c (c.channel)}
        {@const dotClass = c.hasNeeds
          ? "topic-dot topic-dot-needs"
          : c.hasRunning
            ? "topic-dot topic-dot-running"
            : ""}
        <button
          type="button"
          class={`inline-flex items-center gap-[5px] px-[9px] py-[3px] text-[11.5px] rounded-full border font-medium cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-140 ${effectiveChannelFilter === c.channel ? "bg-accent border-accent text-accent-fg shadow-btn" : "border-border-subtle bg-surface text-text-muted hover:bg-surface-alt hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))] hover:text-text"}`}
          onclick={() => onSelectChannel(effectiveChannelFilter === c.channel ? "all" : c.channel)}
        >
          {#if dotClass}
            <span class={dotClass}></span>
          {/if}
          <span>{c.ongoingCount > 0 ? `#${c.channel} (${c.ongoingCount})` : `#${c.channel}`}</span>
        </button>
      {/each}
    </div>
  {/if}
  <div class="relative flex items-center gap-1.5">
    <input
      type="search"
      class="flex-1 min-w-0 px-2.5 py-1.5 rounded-md border border-border-strong bg-bg text-text text-[13px] max-md:text-base max-md:min-h-[42px]"
      bind:value={filterText}
      placeholder="Filter topics…"
      aria-label="Filter topics"
    />
    {#if selectMode}
      <button type="button" class="btn btn-sm max-md:min-h-10" onclick={onToggleSelectMode}>
        Exit selection
      </button>
    {:else}
      {#if onCreateTopic}
        <button type="button" class="btn btn-sm max-md:min-h-10" title="Create a new topic in this channel" onclick={onCreateTopic}>
          + New
        </button>
      {/if}
      <button
        type="button"
        data-topic-trigger
        class="grid place-items-center size-8 shrink-0 rounded-lg text-text-muted hover:bg-surface-alt aria-expanded:bg-surface-alt cursor-pointer max-md:size-10"
        aria-label="Topic list actions"
        aria-expanded={panel?.kind === "tools"}
        onclick={() => (panel = panel?.kind === "tools" ? null : { kind: "tools" })}
      >•••</button>
      {#if panel?.kind === "tools"}
        <div data-topic-panel class="absolute right-0 top-full mt-1 z-[var(--z-popover)] flex flex-col gap-0.5 rounded-lg border border-border bg-surface p-1 shadow-lg">
          <button
            type="button"
            class="text-left text-xs px-3 py-2 rounded-md cursor-pointer hover:bg-surface-alt max-md:min-h-10"
            title="Select multiple topics to merge or archive"
            onclick={onToggleSelectMode}
          >Select topics</button>
          {#if onTidyTopics}
            <button
              type="button"
              class="text-left text-xs px-3 py-2 rounded-md cursor-pointer hover:bg-surface-alt max-md:min-h-10"
              disabled={tidying}
              title="Reconcile, merge duplicates, and archive stale topics"
              onclick={() => {
                panel = null;
                onTidyTopics?.();
              }}
            >{tidying ? "Tidying…" : "Tidy topics"}</button>
          {/if}
        </div>
      {/if}
    {/if}
  </div>
</div>
