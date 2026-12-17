<script lang="ts">
  import {
    loadTopicToneOverride,
    resolveTopicTone,
    saveTopicToneOverride,
    TOPIC_COLOR_PALETTE,
    type TopicRecord,
  } from '../../lib/chat/topics';
  import { isNumber } from '../../lib/decode';
  import type { ChatMessage } from '../../lib/types';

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
  <div class="border-t border-border-subtle mt-1 pt-[6px] px-[6px] pb-1 flex flex-col gap-[6px]">
    <div class="flex items-center justify-between gap-2">
      <span class="text-xs text-text-soft">Topic color</span>
      <button
        type="button"
        class={`btn btn-sm px-2 py-0.5 min-h-6 text-[11px] max-[768px]:min-h-9 max-[768px]:px-[10px] max-[768px]:py-1${overrideTone < 0 ? ' border-accent bg-accent-soft text-accent-text' : ''}`}
        aria-pressed={overrideTone < 0 ? 'true' : 'false'}
        title="Use deterministic automatic color"
        onclick={(ev) => {
          ev.stopPropagation();
          saveTopicToneOverride(topic.id, null);
          onToneChanged();
          onClose();
        }}
      >
        Auto
      </button>
    </div>
    <fieldset class="border-0 m-0 p-0 grid grid-cols-5 gap-[6px]" aria-label="Topic color swatches">
      {#each TOPIC_COLOR_PALETTE as tone (tone.id)}
        <button
          type="button"
          class={`w-[26px] h-[26px] p-0 rounded-full border-2 border-[color-mix(in_srgb,var(--surface)_75%,transparent)] bg-topic-accent cursor-pointer justify-self-center transition-[transform,box-shadow] duration-120 hover:scale-[1.08] max-[768px]:w-10 max-[768px]:h-10${activeTone === tone.id ? ' shadow-[0_0_0_2px_var(--surface),0_0_0_4px_var(--topic-accent)]' : ''}`}
          data-topic-tone={String(tone.id)}
          title={tone.label}
          aria-label={`Topic color: ${tone.label}`}
          aria-pressed={overrideTone === tone.id ? 'true' : 'false'}
          onclick={(ev) => {
            ev.stopPropagation();
            saveTopicToneOverride(topic.id, tone.id);
            onToneChanged();
            onClose();
          }}
        ></button>
      {/each}
    </fieldset>
  </div>
</div>
