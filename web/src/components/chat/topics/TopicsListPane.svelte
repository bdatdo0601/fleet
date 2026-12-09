<script lang="ts">
  import type { TopicRecord } from "../../../lib/chat/topics";
  import Badge from "../../Badge.svelte";
  import TopicItemRow from "./TopicItemRow.svelte";

  interface Props {
    visible: boolean;
    channel: string;
    topics: readonly TopicRecord[];
    focusedTopicId: string;
    hasMultipleChannels: boolean;
    toneRevision: number;
    filterText: string;
    ongoingTopics: TopicRecord[];
    archivedTopics: TopicRecord[];
    showArchived: boolean;
    mergePickerTopicId: string;
    renameTopicId: string;
    colorPopoverTopicId: string;
    draggingTopicId: string;
    dropTargetTopicId: string;
    onFocusTopic?: (topicId: string, topic: TopicRecord | null) => void;
    onToggleStatus?: (topic: TopicRecord, nextStatus: string) => void;
    onTogglePin?: (topic: TopicRecord) => void;
    onStopTopic?: (topicId: string, topic: TopicRecord) => void;
    onMergeTopic?: (source: TopicRecord, target: TopicRecord) => void;
    onRenameTopic?: (topic: TopicRecord, nextTitle: string) => void;
    onToneChanged: (topicId: string, toneIndex: number | null) => void;
  }

  let {
    visible,
    channel,
    topics,
    focusedTopicId,
    hasMultipleChannels,
    toneRevision,
    filterText,
    ongoingTopics,
    archivedTopics,
    showArchived = $bindable(),
    mergePickerTopicId = $bindable(),
    renameTopicId = $bindable(),
    colorPopoverTopicId = $bindable(),
    draggingTopicId = $bindable(),
    dropTargetTopicId = $bindable(),
    onFocusTopic,
    onToggleStatus,
    onTogglePin,
    onStopTopic,
    onMergeTopic,
    onRenameTopic,
    onToneChanged,
  }: Props = $props();
</script>

{#snippet renderTopic(t: TopicRecord)}
  <TopicItemRow
    topic={t}
    {channel}
    {topics}
    {focusedTopicId}
    {hasMultipleChannels}
    {toneRevision}
    bind:mergePickerTopicId
    bind:renameTopicId
    bind:colorPopoverTopicId
    bind:draggingTopicId
    bind:dropTargetTopicId
    {onFocusTopic}
    {onToggleStatus}
    {onTogglePin}
    {onStopTopic}
    {onMergeTopic}
    {onRenameTopic}
    {onToneChanged}
  />
{/snippet}

<div class={visible ? "flex-1 basis-0 overflow-y-auto px-3 pt-[10px] pb-[18px] flex flex-col gap-2" : "hidden"}>
  {#if channel !== "events"}
    <button
      type="button"
      class={`flex items-center justify-between w-full px-[10px] py-2 rounded-[8px] border text-text [font:inherit] text-[13px] cursor-pointer ${focusedTopicId === "" ? "border-accent bg-accent-soft" : "border-border bg-bg"}`}
      onclick={() => onFocusTopic?.("", null)}
    >
      <span>◉ All messages in #{channel}</span>
      {#if focusedTopicId === ""}
        <Badge text="active" variant="ok" />
      {/if}
    </button>
  {/if}

  <div class="text-[11px] font-semibold tracking-[0.04em] mt-1 text-text-soft">
    ONGOING ({ongoingTopics.length})
  </div>
  {#if ongoingTopics.length === 0}
    <div class="text-xs text-text-soft">
      {filterText.trim()
        ? "No matching ongoing topics."
        : "No ongoing topics yet. Send a message in chat to start one."}
    </div>
  {:else}
    {#each ongoingTopics as t (t.id)}
      {@render renderTopic(t)}
    {/each}
  {/if}

  {#if archivedTopics.length > 0}
    <button
      type="button"
      class="border-0 bg-transparent text-left px-0.5 py-[6px] cursor-pointer [font:inherit] text-xs text-text-soft"
      onclick={() => {
        showArchived = !showArchived;
      }}
    >
      {showArchived || filterText.trim() ? "▾" : "▸"} Archived &amp; done ({archivedTopics.length})
    </button>
    {#if showArchived || filterText.trim()}
      {#each archivedTopics as t (t.id)}
        {@render renderTopic(t)}
      {/each}
    {/if}
  {/if}
</div>
