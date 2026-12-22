<script lang="ts">
  import {
    loadTopicToneOverride,
    resolveTopicTone,
    saveTopicToneOverride,
    type TopicRecord,
  } from '../../lib/chat/topics';
  import { isNumber } from '../../lib/decode';
  import type { ChatMessage } from '../../lib/types';
  import TopicColorPicker from './topics/TopicColorPicker.svelte';

  interface Props {
    topic: TopicRecord;
    message: ChatMessage;
    focusedTopicID: string;
    onClose: () => void;
    onToggleFocus: (topicId: string) => void;
    onReply: (message: ChatMessage) => void;
    onMoveTopic: (message: ChatMessage) => void;
    onSplitTopic: (messageId: number) => void;
    onSetTopicStatus?: (topicId: string, nextStatus: 'done' | 'ongoing') => void;
    onToneChanged: () => void;
  }

  let {
    topic,
    message,
    focusedTopicID,
    onClose,
    onToggleFocus,
    onReply,
    onMoveTopic,
    onSplitTopic,
    onSetTopicStatus = undefined,
    onToneChanged,
  }: Props = $props();

  const isClosed = $derived(topic.status === 'done' || topic.status === 'archived');

  const overrideTone = $derived(loadTopicToneOverride(topic.id));
  const activeTone = $derived(resolveTopicTone(topic.id));

  // WARNING: `topic` can be a getter over parent popover state that `onClose()` nulls; read it before closing.
  const ITEM_BTN_CLS =
    'border-0 bg-transparent text-text text-left px-[10px] py-[6px] rounded-[6px] text-[12.5px] cursor-pointer hover:bg-accent-soft max-[768px]:min-h-10 max-[768px]:flex max-[768px]:items-center';
</script>

<div
  data-topic-popover=""
  class="absolute top-6 left-0 group-data-[role=user]/msg:left-auto group-data-[role=user]/msg:right-0 z-[var(--z-popover)] min-w-[180px] max-w-[min(256px,calc(100vw-24px))] bg-surface border border-border-strong rounded-[8px] shadow-[0_8px_24px_rgba(0,0,0,0.2)] p-1 flex flex-col"
>
  <button
    type="button"
    class={ITEM_BTN_CLS}
    onclick={() => {
      const nextFocus = focusedTopicID === topic.id ? '' : topic.id;
      onClose();
      onToggleFocus(nextFocus);
    }}
  >
    {focusedTopicID === topic.id ? 'Show all messages' : 'Focus this topic'}
  </button>
  <button
    type="button"
    class={ITEM_BTN_CLS}
    onclick={() => {
      onClose();
      onReply(message);
    }}
  >
    ↩ Reply to message
  </button>
  <button
    type="button"
    class={ITEM_BTN_CLS}
    onclick={() => {
      onClose();
      onMoveTopic(message);
    }}
  >
    Move to another topic…
  </button>
  <button
    type="button"
    class={ITEM_BTN_CLS}
    onclick={() => {
      onClose();

      if (isNumber(message.id)) {
        onSplitTopic(message.id);
      }
    }}
  >
    Split into new topic
  </button>
  {#if onSetTopicStatus && topic.id}
    <button
      type="button"
      class={ITEM_BTN_CLS}
      title={isClosed ? 'Mark this topic as ongoing again' : 'Mark this topic as done'}
      onclick={() => {
        const topicId = topic.id;
        const nextStatus = isClosed ? 'ongoing' : 'done';
        onClose();
        onSetTopicStatus(topicId, nextStatus);
      }}
    >
      {isClosed ? 'Reopen topic' : '✓ Close topic'}
    </button>
  {/if}
  <TopicColorPicker
    {activeTone}
    {overrideTone}
    bordered={true}
    onSelect={(tone) => {
      saveTopicToneOverride(topic.id, tone);
      onToneChanged();
      onClose();
    }}
  />
</div>
