<script lang="ts">
  import { groupChatMessages } from '../../lib/chat/activityGroups';
  import type { ChatViewState } from '../../lib/chat/chatActions';
  import { scrollToMessageElement } from '../../lib/chat/chatHelpers';
  import {
    ASSISTANT_BUBBLE_TONE_CLS,
    MODEL_CHIP_CLS,
    TOPIC_PILL_BASE_CLS,
  } from '../../lib/chat/messages';
  import type { createChatScrollFollow } from '../../lib/chat/scrollFollow';
  import {
    formatActivityHeadline,
    formatStreamTriggerInfo,
    messageDOMKey,
    type StreamEntrySnapshot,
    shortModelName,
  } from '../../lib/chat/stream';
  import { resolveTopicTone, type TopicRecord, topicDotClass } from '../../lib/chat/topics';
  import type { WidgetBridgeDeps } from '../../lib/chat/widgetBridge';
  import { isNumber, type JsonObject, type JsonValue } from '../../lib/decode';
  import type { ChatMessage, ChatTopic } from '../../lib/types';
  import { ALERT_DANGER_CLS } from '../../lib/uiClasses';
  import Badge from '../Badge.svelte';
  import SvgIcon from '../SvgIcon.svelte';
  import EmptyState from '../ui/EmptyState.svelte';
  import ChatActivityGroupRow from './ChatActivityGroupRow.svelte';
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

  const LIST_COL_CLS = 'max-w-[960px] w-full min-w-0 mx-auto flex flex-col gap-[3px]';
  const STREAM_BUBBLE_CLS = `relative min-w-0 wrap-anywhere break-words ${ASSISTANT_BUBBLE_TONE_CLS}`;

  let popoverTarget = $state<{ key: string; message: ChatMessage; topic: TopicRecord } | null>(null);

  const listEntries = $derived(groupChatMessages(mergedMessages));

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
            <button type="button" class="btn btn-sm" onclick={onRetryLoad}>Retry</button>
          {/if}
        </div>
      {:else if mergedMessages.length === 0 && s.pendingApprovals.length === 0}
        <EmptyState>
          {s.cfgView.configured
            ? `Short-term thread in #${s.activeChannel} is empty. New Chat clears this thread while keeping Unified Fleet Memory.`
            : 'Configure your OpenRouter API key in Settings to start chatting.'}
        </EmptyState>
      {/if}

      <div class={mergedMessages.length === 0 ? 'hidden' : LIST_COL_CLS}>
        {#if s.focusedTopicID}
          <CompactionDivider topicId={s.focusedTopicID} />
        {/if}
        {#each listEntries as entry (entry.kind === 'activity_group' ? entry.id : messageDOMKey(entry.message, entry.index))}
          {#if entry.kind === 'activity_group'}
            <ChatActivityGroupRow messages={entry.messages} detailVisibility={s.detailVisibility} />
          {:else}
            {@const m = entry.message}
            {@const i = entry.index}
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
          {/if}
        {/each}
      </div>

      <div class={s.pendingApprovals.length === 0 ? 'hidden' : LIST_COL_CLS}>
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

      <div class={visibleStreams.length === 0 ? 'hidden' : LIST_COL_CLS}>
        {#each visibleStreams as st (st.key)}
          {@const top = st.run.topic_id ? topicByID.get(st.run.topic_id) : null}
          {@const pillTitle = top ? top.title || top.slug : st.run.topic_title || ''}
          {@const triggerInfo = formatStreamTriggerInfo(st.run)}
          {@const tone = st.run.topic_id ? resolveTopicTone(st.run.topic_id) : -1}
          {@const hasTimeline = Boolean(st.run.steps?.length || st.run.active_tools?.length || st.reasoning || st.notes.length)}
          <div class={STREAM_BUBBLE_CLS} data-topic-tone={tone >= 0 ? String(tone) : undefined}>
            <div class="flex flex-wrap items-center justify-between gap-2 mb-2">
              <span class={MODEL_CHIP_CLS}>
                {st.run.model ? shortModelName(st.run.model) : 'Assistant'}
              </span>
              {#if pillTitle}
                <span class={TOPIC_PILL_BASE_CLS} data-topic-tone={tone >= 0 ? String(tone) : undefined}>
                  <span class={topicDotClass(top?.attention_state)}></span>
                  <span class="block flex-[0_1_auto] min-w-0 truncate">{pillTitle}</span>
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
            {#if triggerInfo}
              <div
                data-stream-trigger
                class="flex flex-wrap items-center gap-1.5 mb-2 text-xs text-text-muted min-w-0"
              >
                <Badge text={triggerInfo.label} variant="neutral" />
                {#if triggerInfo.preview}
                  <span class="min-w-0 truncate">{triggerInfo.preview}</span>
                {/if}
              </div>
            {/if}
            {#if hasTimeline}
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
                onToolToggle={(stepKey, isOpen) => onToggleToolOpen(st.key, stepKey, isOpen)}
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
