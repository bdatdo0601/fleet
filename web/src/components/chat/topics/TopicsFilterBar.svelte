<script lang="ts">
  import type { DrawerChannelChip } from "../../../lib/chat/topics";

  interface Props {
    visible: boolean;
    channelChips: DrawerChannelChip[];
    effectiveChannelFilter: string;
    totalChipOngoing: number;
    filterText: string;
    onSelectChannel: (channel: string) => void;
  }

  let {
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
  <input
    type="search"
    class="w-full px-[10px] py-[6px] rounded-[6px] border border-border-strong bg-bg text-text [font:inherit] text-[13px] max-[768px]:text-[16px]"
    bind:value={filterText}
    placeholder="Filter topics…"
    aria-label="Filter topics"
  />
</div>
