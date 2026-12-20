<script lang="ts">
  import type { ChatViewState } from '../../lib/chat/chatActions';
  import { scrollToMessageElement } from '../../lib/chat/chatHelpers';
  import type { createChatScrollFollow } from '../../lib/chat/scrollFollow';
  import {
    formatActivityHeadline,
    messageDOMKey,
    type StreamEntrySnapshot,
    shortModelName,
  } from '../../lib/chat/stream';
  import { resolveTopicTone, type TopicRecord, topicDotClass } from '../../lib/chat/topics';
  import type { WidgetBridgeDeps } from '../../lib/chat/widgetBridge';
  import { isNumber, type JsonObject, type JsonValue } from '../../lib/decode';
  import type { ChatMessage, ChatTopic } from '../../lib/types';
  import { ALERT_DANGER_CLS } from '../../lib/uiClasses';
  import SvgIcon from '../SvgIcon.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import ChatApprovalCard from './ChatApprovalCard.svelte';
  import ChatMarkdown from './ChatMarkdown.svelte';
  import ChatMessageBubble from './ChatMessageBubble.svelte';
  import ChatTopicPopover from './ChatTopicPopover.svelte';
  import ChatWorkTimeline from './ChatWorkTimeline.svelte';
  import CompactionDivider from './CompactionDivider.svelte';

  type ScrollFollowController = ReturnType<typeof createChatScrollFollow>;

  type TopicLike = TopicRecord | ChatTopic;

  interface Props {
    viewState: ChatViewState;
    msgListEl?: HTMLDivElement | null;
    scrollFollow: ScrollFollowController;
    isEventsFeed: boolean;
    mergedMessages: readonly ChatMessage[];
    visibleStreams: readonly StreamEntrySnapshot[];
    topicByID: ReadonlyMap<string, TopicRecord>;
    inFlightApprovalIDs: Set<string>;
    onSetReplyTarget: (msg: ChatMessage) => void;
    onPatchTopic: (tid: string, patch: JsonObject) => Promise<void> | void;
    onFocusTopic: (tid: string) => Promise<void> | void;
    onMergeTopics: (src: string, dst: string) => Promise<void> | void;
    onMoveTopic: (msg: ChatMessage) => void;
    onSplitTopic: (msgId: number) => void;
    onWidgetAction: WidgetBridgeDeps['handleWidgetAction'];
    onRetryFrontier: (
      replaceMsgID: number | undefined,
      prompt: string,
      grantTopic: boolean
    ) => Promise<void> | void;
    onOpenLocationModal: (followUp: string) => void;
    onRetryOptimisticMessage: (msg: ChatMessage) => Promise<void> | void;
    onRemoveOptimisticMessage: (clientId: string) => void;
    onCallMCPTool: (
      meta: { channelID?: string; msgID?: number; widgetIndex?: number },
      toolName: string,
      toolArgs: JsonObject
    ) => Promise<JsonValue | undefined>;
    onDismissApproval: (id: string) => boolean;
    onApprovalDecided: () => Promise<void> | void;
    onCancelStreamRun: (runKey: string, topicId: string) => void;
    onToggleWorkOpen: (runKey: string, isOpen: boolean) => void;
    onToggleToolOpen: (runKey: string, stepKey: string, isOpen: boolean) => void;
    onRetryLoad?: () => void;
    onEscalateMessage?: (msgId: number) => Promise<void> | void;
  }

  let {
    viewState: s,
    msgListEl = $bindable<HTMLDivElement | null>(null),
    scrollFollow,
    isEventsFeed,
    mergedMessages,
    visibleStreams,
    topicByID,
    inFlightApprovalIDs,
    onSetReplyTarget,
    onPatchTopic,
    onFocusTopic,
    onMergeTopics,
    onMoveTopic,
    onSplitTopic,
    onWidgetAction,
    onRetryFrontier,
    onOpenLocationModal,
    onRetryOptimisticMessage,
    onRemoveOptimisticMessage,
    onCallMCPTool,
    onDismissApproval,
    onApprovalDecided,
    onCancelStreamRun,
    onToggleWorkOpen,
    onToggleToolOpen,
    onRetryLoad,
    onEscalateMessage = undefined,
  }: Props = $props();

  let popoverTarget = $state<{ key: string; message: ChatMessage; topic: TopicRecord } | null>(null);

  const msgByID = $derived.by(() => {
    const map = new Map<number, ChatMessage>();

    for (const m of mergedMessages) {
      if (isNumber(m.id) && m.id > 0) {
        map.set(m.id, m);
      }
    }

    return map;
  });

  export function closePopover() {
    popoverTarget = null;
  }

  export function hasPopover() {
    return Boolean(popoverTarget);
  }

  export function scrollToMessage(msgId: number | string, behavior: ScrollBehavior = 'smooth', duration = 1400) {
    if (!scrollToMessageElement(msgListEl, msgId, behavior)) {
      return false;
    }

    const idStr = String(msgId);
    s.highlightedMsgId = idStr;
    setTimeout(() => {
      if (s.highlightedMsgId === idStr) {
        s.highlightedMsgId = '';
      }
    }, duration);

    return true;
  }

  function handleOpenTopicPopover(domKey: string, msg: ChatMessage, top: TopicLike) {
    const tid = String(top.id || ('topic_id' in top ? top.topic_id : '') || '').trim();

    const topRecord: TopicRecord = (tid ? topicByID.get(tid) : undefined) ?? {
      id: tid,
      title: top.title || tid,
      slug: top.slug || tid,
      status: top.status,
    };

    popoverTarget = popoverTarget?.key === domKey ? null : { key: domKey, message: msg, topic: topRecord };
  }

  $effect(() => {
    if (!msgListEl) {
      return;
    }

    return scrollFollow.attach(msgListEl);
  });
</script>

<div
  class={`relative flex-1 basis-0 min-h-0 flex flex-col${s.drawerOpen ? ' min-[1100px]:mr-[var(--chat-drawer-w,360px)]' : ''}`}
>
  <div
    bind:this={msgListEl}
    data-chat-message-list
    class="flex-1 basis-0 min-h-0 overflow-y-auto [overflow-anchor:none] [-webkit-overflow-scrolling:touch] overscroll-contain pt-3 pr-[max(12px,env(safe-area-inset-right))] pb-4 pl-[max(12px,env(safe-area-inset-left))] max-[640px]:pt-[10px] max-[640px]:pr-[max(10px,env(safe-area-inset-right))] max-[640px]:pb-[14px] max-[640px]:pl-[max(10px,env(safe-area-inset-left))]"
  >
    <div class="max-w-[960px] w-full min-w-0 mx-auto p-0 flex flex-col gap-[6px]">
      {#if s.loading}
        <EmptyState description={`Loading #${s.activeChannel}…`} />
      {:else if s.channelLoadError && mergedMessages.length === 0}
        <div class={ALERT_DANGER_CLS}>
          <span>Failed to load #{s.activeChannel}: {s.channelLoadError}</span>
          {#if onRetryLoad}
            <button type="button" class="btn btn-sm" onclick={() => onRetryLoad()}>Retry</button>
          {/if}
        </div>
      {:else if mergedMessages.length === 0 && s.pendingApprovals.length === 0}
        <EmptyState>
          {s.cfgView.configured
            ? `Short-term thread in #${s.activeChannel} is empty. New Chat clears this thread while keeping Unified Fleet Memory.`
            : 'Configure your OpenRouter API key in Settings to start chatting.'}
        </EmptyState>
      {/if}

      <div
        class={mergedMessages.length === 0
          ? 'hidden'
          : 'max-w-[960px] w-full min-w-0 mx-auto flex flex-col gap-[3px]'}
      >
        {#if s.focusedTopicID}
          <CompactionDivider topicId={s.focusedTopicID} />
        {/if}
        {#each mergedMessages as m, i (messageDOMKey(m, i))}
          {@const domKey = messageDOMKey(m, i)}
          {@const prev = i > 0 ? mergedMessages[i - 1] : null}
          {@const next = i + 1 < mergedMessages.length ? mergedMessages[i + 1] : null}
          {@const samePrev = Boolean(prev && prev.role === m.role)}
          {@const sameNext = Boolean(next && next.role === m.role)}
          {@const isHighlighted = Boolean(s.highlightedMsgId && String(m.id || '') === s.highlightedMsgId)}
          <ChatMessageBubble
            message={m}
            isFirst={!samePrev}
            isCont={samePrev}
            isTail={!sameNext}
            highlighted={isHighlighted}
            activeChannel={s.activeChannel}
            {isEventsFeed}
            {topicByID}
            {msgByID}
            detailVisibility={s.detailVisibility}
            toneRevision={s.toneRevision}
            resolveTopicToneFn={resolveTopicTone}
            onOpenTopicPopover={(_anchor, msg, top) => handleOpenTopicPopover(domKey, msg, top)}
            {onSetReplyTarget}
            onScrollToMessage={(msgId) => void scrollToMessage(msgId)}
            {onPatchTopic}
            {onFocusTopic}
            {onMergeTopics}
            {onWidgetAction}
            {onRetryFrontier}
            {onOpenLocationModal}
            {onRetryOptimisticMessage}
            {onRemoveOptimisticMessage}
            {onCallMCPTool}
            {onEscalateMessage}
          >
            {#snippet topicPopover()}
              {#if popoverTarget?.key === domKey}
                <ChatTopicPopover
                  topic={popoverTarget.topic}
                  message={m}
                  focusedTopicID={s.focusedTopicID}
                  onClose={closePopover}
                  onToggleFocus={(tid) => void onFocusTopic(tid)}
                  onReply={onSetReplyTarget}
                  {onMoveTopic}
                  {onSplitTopic}
                  onSetTopicStatus={(tid, nextStatus) => void onPatchTopic(tid, { status: nextStatus })}
                  onToneChanged={() => {
                    s.toneRevision += 1;
                  }}
                />
              {/if}
            {/snippet}
          </ChatMessageBubble>
        {/each}
      </div>

      <div
        class={s.pendingApprovals.length === 0
          ? 'hidden'
          : 'max-w-[960px] w-full min-w-0 mx-auto flex flex-col gap-[3px]'}
      >
        {#each s.pendingApprovals as apr (apr.id)}
          <ChatApprovalCard
            approval={apr}
            isDeciding={inFlightApprovalIDs.has(apr.id)}
            onDecideStart={(id) => inFlightApprovalIDs.add(id)}
            onDecideCancel={(id) => inFlightApprovalIDs.delete(id)}
            onDismiss={onDismissApproval}
            onDecided={onApprovalDecided}
          />
        {/each}
      </div>

      <div
        class={visibleStreams.length === 0
          ? 'hidden'
          : 'max-w-[960px] w-full min-w-0 mx-auto flex flex-col gap-[3px]'}
      >
        {#each visibleStreams as st (st.key)}
          {@const top = st.run.topic_id ? topicByID.get(st.run.topic_id) : null}
          {@const tone = !isEventsFeed && st.run.topic_id ? resolveTopicTone(st.run.topic_id) : -1}
          <div
            class="relative min-w-0 leading-[1.6] wrap-anywhere break-words self-stretch w-full max-w-full pt-1 pb-[6px] px-0 rounded-none border-0 bg-transparent text-text shadow-none max-[768px]:[&_.chat-md]:text-[14.5px] max-[768px]:[&_.chat-md]:leading-[1.6] [&[data-topic-tone]]:pt-2 [&[data-topic-tone]]:pr-3 [&[data-topic-tone]]:pb-[9px] [&[data-topic-tone]]:pl-[13px] [&[data-topic-tone]]:border-l-[3px] [&[data-topic-tone]]:border-l-topic-accent [&[data-topic-tone]]:rounded-[3px_10px_10px_3px] [&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_6%,var(--surface))] dark:[&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_9%,var(--surface))] max-[768px]:[&[data-topic-tone]]:py-2 max-[768px]:[&[data-topic-tone]]:pr-[10px] max-[768px]:[&[data-topic-tone]]:pl-[11px]"
            data-topic-tone={tone >= 0 ? String(tone) : undefined}
          >
            <div class="flex flex-wrap items-center justify-between gap-2 mb-2">
              <span
                class="font-mono text-[11.5px] font-semibold text-text-muted px-[6px] py-[1px] rounded-[5px] bg-surface-alt border border-border"
              >
                {st.run.model ? shortModelName(st.run.model) : 'Assistant'}
              </span>
              {#if top}
                <span
                  class="inline-flex items-center gap-[5px] max-w-[min(240px,100%)] max-[768px]:max-w-[min(180px,100%)] min-w-0 overflow-hidden px-[9px] py-[2px] rounded-full border border-border-subtle bg-surface-alt text-text text-[11px] transition-[border-color,background-color] duration-140 [&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_13%,var(--surface))] dark:[&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_15%,var(--surface-alt))] [&[data-topic-tone]]:border-[color-mix(in_srgb,var(--topic-accent)_38%,var(--border-subtle))] dark:[&[data-topic-tone]]:border-[color-mix(in_srgb,var(--topic-accent)_42%,var(--border-subtle))] [&[data-topic-tone]]:text-topic-text"
                  data-topic-tone={tone >= 0 ? String(tone) : undefined}
                >
                  <span class={topicDotClass(top.attention_state)}></span>
                  <span class="block flex-[0_1_auto] min-w-0 truncate">{top.title || top.slug}</span>
                </span>
              {/if}
              <span class="text-xs text-text-soft">{formatActivityHeadline(st.run, 0)}</span>
              <button
                type="button"
                class="btn btn-sm btn-ghost"
                disabled={Boolean(st.run.stopping)}
                onclick={() => onCancelStreamRun(st.key, st.run.topic_id || '')}
              >
                {st.run.stopping ? 'Stopping…' : 'Stop'}
              </button>
            </div>
            {#if (st.run.steps && st.run.steps.length > 0) || (st.run.active_tools && st.run.active_tools.length > 0) || st.reasoning || st.notes.length > 0}
              <ChatWorkTimeline
                steps={st.run.steps || []}
                activeTools={st.run.active_tools || []}
                toolCalls={st.run.tool_calls ?? null}
                innerToolCalls={st.run.inner_tool_calls ?? null}
                reasoning={st.reasoning}
                notes={st.notes}
                isLive={true}
                headline={formatActivityHeadline(st.run, 0)}
                visibility={s.detailVisibility}
                open={st.userToggledWork ?? true}
                openToolIDs={new Set(st.openToolIDs)}
                onToggle={(isOpen) => onToggleWorkOpen(st.key, isOpen)}
                onToolToggle={(stepKey, isOpen) =>
                  onToggleToolOpen(st.key, stepKey, isOpen)}
              />
            {/if}
            {#if st.text}
              <ChatMarkdown content={st.text} streaming={true} />
            {/if}
          </div>
        {/each}
      </div>
    </div>
  </div>

  {#if s.showJumpToLatest}
    <button
      type="button"
      class="absolute bottom-3 left-1/2 -translate-x-1/2 z-[var(--z-floating)] inline-flex items-center gap-1.5 min-h-[36px] max-md:min-h-[40px] px-3.5 py-1.5 rounded-full border border-border-strong bg-surface/95 backdrop-blur-[8px] text-text text-xs font-medium shadow-overlay cursor-pointer hover:border-accent hover:text-accent-text transition-colors duration-150"
      aria-label="Jump to latest"
      onclick={() => scrollFollow.forceScrollToBottom(true)}
    >
      <SvgIcon paths={['M12 5v14', 'M5 12l7 7 7-7']} className="w-[14px] h-[14px] flex-none" />
      <span>Jump to latest</span>
    </button>
  {/if}
</div>
