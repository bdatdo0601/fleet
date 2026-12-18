<script lang="ts">
  import type { Snippet } from 'svelte';
  import { createDoubleTapDetector, isInteractiveTapTarget } from '../../lib/chat/doubleTap';
  import {
  cleanUntrustedEventDisplay,
  formatMessageFooter,
  formatMessageTime,
  formatMessageUsageTitle,
  isSilentActivitySource,
  silentActivityMeta,
} from '../../lib/chat/messages';
  import { shortModelName } from '../../lib/chat/stream';
  import { resolveTopicTone, topicDotClass } from '../../lib/chat/topics';
  import type { WidgetBridgeDeps } from '../../lib/chat/widgetBridge';
  import {
    partitionMessageWidgets,
    type TopicLike,
    topicIdOf,
  } from '../../lib/chat/widgetPartition';
  import type { DetailVisibility } from '../../lib/chat/work';
  import { isNumber, isObjectLike, isString, type JsonObject } from '../../lib/decode';
  import { appStore } from '../../lib/stores/app.svelte';
  import type { ChatMessage, ChatWidget } from '../../lib/types';
  import SvgIcon from '../SvgIcon.svelte';
  import ChatMarkdown from './ChatMarkdown.svelte';
  import ChatMessageWidgets from './ChatMessageWidgets.svelte';
  import ChatWorkTimeline from './ChatWorkTimeline.svelte';

  interface Props {
    message: ChatMessage;
    isFirst?: boolean;
    isCont?: boolean;
    isTail?: boolean;
    highlighted?: boolean;
    activeChannel?: string;
    isEventsFeed?: boolean;
    topicByID?: ReadonlyMap<string, TopicLike>;
    msgByID?: ReadonlyMap<number, ChatMessage>;
    detailVisibility?: DetailVisibility | string;
    toneRevision?: number;
    resolveTopicToneFn?: (topicID: string) => number;
    onOpenTopicPopover?: (anchorEl: HTMLElement, message: ChatMessage, topic: TopicLike) => void;
    topicPopover?: Snippet;
    onSetReplyTarget?: (message: ChatMessage) => void;
    onScrollToMessage?: (messageId: number) => void;
    onPatchTopic?: (topicId: string, patch: JsonObject) => Promise<void> | void;
    onFocusTopic?: (topicId: string) => Promise<void> | void;
    onMergeTopics?: (sourceId: string, targetId: string) => Promise<void> | void;
    onWidgetAction?: WidgetBridgeDeps['handleWidgetAction'];
    onRetryFrontier?: (
      msgId: number | undefined,
      prompt: string,
      unlockTopic: boolean
    ) => Promise<void> | void;
    onOpenLocationModal?: (followUp: string) => void;
    onRetryOptimisticMessage?: (message: ChatMessage) => Promise<void> | void;
    onRemoveOptimisticMessage?: (clientId: string) => void;
    onCallMCPTool?: WidgetBridgeDeps['callWidgetMCPTool'];
    onEscalateMessage?: (messageId: number) => Promise<void> | void;
  }

  let {
    message,
    isFirst = true,
    isCont = false,
    isTail = true,
    highlighted = false,
    activeChannel = 'general',
    isEventsFeed = false,
    topicByID = undefined,
    msgByID = undefined,
    detailVisibility = 'all',
    toneRevision = 0,
    resolveTopicToneFn = undefined,
    onOpenTopicPopover = undefined,
    topicPopover = undefined,
    onSetReplyTarget = undefined,
    onScrollToMessage = undefined,
    onPatchTopic = undefined,
    onFocusTopic = undefined,
    onMergeTopics = undefined,
    onWidgetAction = undefined,
    onRetryFrontier = undefined,
    onOpenLocationModal = undefined,
    onRetryOptimisticMessage = undefined,
    onRemoveOptimisticMessage = undefined,
    onCallMCPTool = undefined,
    onEscalateMessage = undefined,
  }: Props = $props();

  let escalating = $state(false);

  function resolveToneAttr(topicId: string | undefined, _rev: number) {
    const id = String(topicId || '').trim();

    if (!id) {
      return undefined;
    }

    const tone = resolveTopicToneFn ? resolveTopicToneFn(id) : resolveTopicTone(id);

    return tone >= 0 ? String(tone) : undefined;
  }

  const isUser = $derived(message.role === 'user');
  const sendState = $derived(String(message._sendState || ''));
  const clientID = $derived(message._clientID ? String(message._clientID) : '');

  const rawWidgets = $derived<ChatWidget[]>(
    Array.isArray(message.widgets)
      ? message.widgets.filter((w) => isObjectLike(w))
      : []
  );

  const hasHTMLWidget = $derived(
    rawWidgets.some((w) => w.kind === 'html' || w.kind === 'a2ui')
  );

  const msgTopicID = $derived(
    !isEventsFeed && message.topic_id ? String(message.topic_id).trim() : ''
  );

  const assistantToneAttr = $derived(
    !isUser && msgTopicID ? resolveToneAttr(msgTopicID, toneRevision) : undefined
  );

  const topic = $derived<TopicLike | null>(
    message.topic_id && topicByID ? (topicByID.get(message.topic_id) ?? null) : null
  );

  const showTopicPill = $derived(!isEventsFeed && Boolean(topic));

  const pillToneAttr = $derived(
    topic ? resolveToneAttr(topicIdOf(topic) || message.topic_id, toneRevision) : undefined
  );

  const canReply = $derived(!(isEventsFeed || sendState) && isNumber(message.id) && message.id > 0);

  const replyToID = $derived(isNumber(message.reply_to_id) ? message.reply_to_id : 0);

  const replyParent = $derived(
    replyToID > 0 && msgByID ? (msgByID.get(replyToID) ?? null) : null
  );

  const replySnippet = $derived.by(() => {
    if (!replyParent) {
      return '';
    }

    const snippet = String(replyParent.content || '').replace(/\s+/g, ' ').trim().slice(0, 72);

    return `↩ "${snippet}${snippet.length >= 72 ? '…' : ''}"`;
  });

  const modelLabel = $derived(message.model ? shortModelName(message.model) : 'Assistant');
  const timeLabel = $derived(formatMessageTime(message.created_at));
  const sourceStr = $derived(isString(message.source) ? message.source : '');

  const isLegacyMatchedUpdate = $derived(
    !(isUser || message.model) &&
      /^\*\*Matched Event Update\*\*/i.test(String(message.content || '').trim())
  );

  const isSilentActivity = $derived(
    !isUser && (isSilentActivitySource(sourceStr) || isLegacyMatchedUpdate)
  );

  const activityMeta = $derived(
    isSilentActivity ? silentActivityMeta(sourceStr || 'event_context') : null
  );

  const displayContent = $derived(
    isUser
      ? String(message.content || '')
      : cleanUntrustedEventDisplay(String(message.content || ''), {
          stripMatchedHeading: isSilentActivity,
        })
  );

  const hasCopyText = $derived(displayContent.trim().length > 0);

  const hasTriageBriefing = $derived(
    !isUser &&
      Array.isArray(message.widgets) &&
      message.widgets.some((w) => w?.kind === 'triage_briefing')
  );

  const widgetPartition = $derived.by(() =>
    partitionMessageWidgets(Array.isArray(message.widgets) ? message.widgets : [], isUser)
  );

  const isDirectAction = $derived(!isUser && sourceStr.trim().toLowerCase() === 'fastpath');
  const activityHint = $derived(widgetPartition.directActionMeta?.label || activityMeta?.hint || '');

  const canEscalateDirectAction = $derived(
    Boolean(
      isDirectAction &&
        !isEventsFeed &&
        !msgTopicID &&
        !sendState &&
        isNumber(message.id) &&
        message.id > 0 &&
        onEscalateMessage
    )
  );

  const showReplyParent = $derived(Boolean(replyParent && !isDirectAction));

  async function handleEscalate() {
    if (!onEscalateMessage || escalating || !isNumber(message.id) || message.id <= 0) {
      return;
    }

    escalating = true;

    try {
      await onEscalateMessage(message.id);
    } finally {
      escalating = false;
    }
  }

  const canDismissTopic = $derived.by(() => {
    if (!message.topic_id) {
      return false;
    }

    const msgTopic = topicByID ? topicByID.get(message.topic_id) : null;
    const statusOk = !msgTopic || msgTopic.status === 'ongoing';

    const needsOrScoped =
      Boolean(msgTopic && 'needs_user' in msgTopic && msgTopic.needs_user) ||
      (activeChannel !== 'general' && activeChannel !== 'events');

    return Boolean(statusOk && needsOrScoped && onPatchTopic);
  });

  const footer = $derived(formatMessageFooter(message, { includeIdentity: isUser }));
  const usageTitle = $derived(formatMessageUsageTitle(message));
  const showFooterModel = $derived(!(isUser || isSilentActivity) && Boolean(message.model));

  const doubleTap = createDoubleTapDetector();

  function triggerReplyFromGesture(target: EventTarget | null, root: Element) {
    if (!(canReply && onSetReplyTarget) || isInteractiveTapTarget(target, root)) {
      return false;
    }

    globalThis.getSelection?.()?.removeAllRanges();
    onSetReplyTarget(message);

    return true;
  }

  function handleDblClick(ev: MouseEvent & { currentTarget: HTMLDivElement }) {
    if (!doubleTap.acceptDblClick(ev.timeStamp)) {
      return;
    }

    triggerReplyFromGesture(ev.target, ev.currentTarget);
  }

  function handlePointerUp(ev: PointerEvent & { currentTarget: HTMLDivElement }) {
    if (ev.pointerType !== 'touch' || !canReply) {
      return;
    }

    if (isInteractiveTapTarget(ev.target, ev.currentTarget)) {
      doubleTap.reset();

      return;
    }

    if (doubleTap.tap({ x: ev.clientX, y: ev.clientY, time: ev.timeStamp })) {
      triggerReplyFromGesture(ev.target, ev.currentTarget);
    }
  }

  const failLabel = $derived(
    message._sendError ? `Failed: ${message._sendError}` : 'Failed to send'
  );

  function buildUserContainerClass(base: string) {
    return [
      base,
      'self-end max-w-[min(600px,82%)] max-[768px]:max-w-[85%] px-[13px] py-[9px] rounded-[18px] border-0 bg-bubble-user text-bubble-user-text shadow-bubble',
      '[&_.chat-md_a]:text-bubble-user-text [&_.chat-md_a]:decoration-white/72 [&_.chat-md_a:hover]:bg-white/18 [&_.chat-link]:text-bubble-user-text [&_.chat-link]:decoration-white/72 [&_.chat-link:hover]:bg-white/18 [&_.inline-code]:bg-black/22 [&_.inline-code]:text-bubble-user-text [&_.inline-code]:border-white/18 [&_.chat-quote]:bg-black/14 [&_.chat-quote]:border-l-white/65 [&_.chat-quote]:text-bubble-user-muted [&_.chat-code-wrap]:text-text',
      isFirst ? 'not-first:mt-2' : '',
      isCont ? 'rounded-tr-[6px]' : '',
      isTail
        ? "rounded-br-[4px] before:content-[''] before:absolute before:bottom-0 before:-right-[6px] before:w-3 before:h-[14px] before:bg-bubble-user before:rounded-bl-[12px] before:pointer-events-none after:content-[''] after:absolute after:bottom-0 after:-right-[11px] after:w-[11px] after:h-[15px] after:bg-bg after:rounded-bl-[10px] after:pointer-events-none"
        : 'rounded-br-[6px]',
      hasHTMLWidget ? 'w-[min(680px,88%)] max-[768px]:w-[92%] max-[768px]:max-w-[92%]' : '',
      sendState === 'pending' ? 'opacity-78' : '',
      sendState === 'failed'
        ? 'shadow-[inset_0_0_0_1.5px_var(--danger),var(--bubble-shadow)]'
        : '',
    ]
      .filter(Boolean)
      .join(' ');
  }

  function buildAssistantContainerClass(base: string) {
    if (isSilentActivity) {
      return [
        base,
        'self-stretch w-full max-w-full rounded-[8px] border border-border-subtle bg-surface-alt/60 px-3 py-2 text-[12.5px] text-text-muted leading-[1.45] shadow-none',
        '[&[data-topic-tone]]:border-l-[3px] [&[data-topic-tone]]:border-l-topic-accent [&[data-topic-tone]]:rounded-[3px_8px_8px_3px] [&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_5%,var(--surface-alt))]',
        isFirst ? 'not-first:mt-2' : '',
        isCont ? 'mt-1.5' : '',
      ]
        .filter(Boolean)
        .join(' ');
    }

    return [
      base,
      'self-stretch w-full max-w-full pt-1 pb-[6px] px-0 rounded-none border-0 bg-transparent text-text leading-[1.6] shadow-none max-[768px]:[&_.chat-md]:text-[14.5px] max-[768px]:[&_.chat-md]:leading-[1.6]',
      '[&[data-topic-tone]]:pt-2 [&[data-topic-tone]]:pr-3 [&[data-topic-tone]]:pb-[9px] [&[data-topic-tone]]:pl-[13px] [&[data-topic-tone]]:border-l-[3px] [&[data-topic-tone]]:border-l-topic-accent [&[data-topic-tone]]:rounded-[3px_10px_10px_3px] [&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_6%,var(--surface))] dark:[&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_9%,var(--surface))] max-[768px]:[&[data-topic-tone]]:py-2 max-[768px]:[&[data-topic-tone]]:pr-[10px] max-[768px]:[&[data-topic-tone]]:pl-[11px]',
      isFirst ? 'not-first:mt-[14px]' : '',
      isCont ? 'mt-2' : '',
    ]
      .filter(Boolean)
      .join(' ');
  }

  const bubbleContainerClass = $derived.by(() => {
    const base = `group/msg relative min-w-0 leading-[1.45] wrap-anywhere break-words has-[[data-topic-popover]]:z-[var(--z-nav)]${canReply ? ' touch-manipulation' : ''}`;

    return isUser ? buildUserContainerClass(base) : buildAssistantContainerClass(base);
  });

  const highlightRingCls = $derived(
    highlighted
      ? `${isUser ? '' : 'rounded-[8px] '}outline-2 outline-offset-4 outline-accent transition-[outline-color] duration-300`
      : ''
  );
</script>

{#snippet topicPill()}
  {#if showTopicPill && topic}
    <button
      type="button"
      class="inline-flex items-center gap-[5px] max-w-[min(240px,100%)] max-[768px]:max-w-[min(180px,100%)] min-w-0 overflow-hidden px-[9px] py-[2px] rounded-full border border-border-subtle bg-surface-alt text-text text-[11px] cursor-pointer transition-[border-color,background-color] duration-140 hover:border-accent [&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_13%,var(--surface))] dark:[&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_15%,var(--surface-alt))] [&[data-topic-tone]]:border-[color-mix(in_srgb,var(--topic-accent)_38%,var(--border-subtle))] dark:[&[data-topic-tone]]:border-[color-mix(in_srgb,var(--topic-accent)_42%,var(--border-subtle))] [&[data-topic-tone]]:text-topic-text [&[data-topic-tone]]:hover:border-topic-accent [&[data-topic-tone]]:hover:bg-[color-mix(in_srgb,var(--topic-accent)_20%,var(--surface))] group-data-[role=user]/msg:bg-black/18 group-data-[role=user]/msg:border-white/28 group-data-[role=user]/msg:text-bubble-user-text group-data-[role=user]/msg:[&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_30%,rgba(18,16,22,0.45))] group-data-[role=user]/msg:[&[data-topic-tone]]:border-[color-mix(in_srgb,var(--topic-accent)_60%,rgba(255,255,255,0.45))] group-data-[role=user]/msg:[&[data-topic-tone]]:text-bubble-user-text group-data-[role=user]/msg:[&[data-topic-tone]]:hover:bg-[color-mix(in_srgb,var(--topic-accent)_42%,rgba(18,16,22,0.52))] group-data-[role=user]/msg:[&[data-topic-tone]]:hover:border-white/72"
      data-topic-tone={pillToneAttr}
      title={`${topic.title || topic.slug || ""} ($${topic.slug || ""}) — click for topic actions`}
      onclick={(ev) => {
        ev.stopPropagation();
        onOpenTopicPopover?.(ev.currentTarget, message, topic);
      }}
    >
      <span class={topicDotClass(topic.attention_state)}></span>
      <span class="block flex-[0_1_auto] min-w-0 truncate">{topic.title || topic.slug}</span>
    </button>
    {#if topicPopover}
      {@render topicPopover()}
    {/if}
  {/if}
{/snippet}

{#snippet replyButton()}
  {#if canReply}
    <button
      type="button"
      class="border-0 bg-transparent text-text-muted cursor-pointer px-[5px] py-[1px] rounded-[4px] text-xs opacity-70 hover:opacity-100 hover:bg-border group-data-[role=user]/msg:text-bubble-user-muted group-data-[role=user]/msg:hover:bg-white/18 group-data-[role=user]/msg:hover:text-bubble-user-text"
      title="Reply to this message (or double-tap the message)"
      aria-label="Reply to message"
      onclick={() => onSetReplyTarget?.(message)}
    >
      ↩
    </button>
  {/if}
{/snippet}

{#snippet headerActions()}
  <div class="flex items-center gap-[6px] flex-none">
    {#if timeLabel}
      <span class="text-[11px] whitespace-nowrap text-text-soft">{timeLabel}</span>
    {/if}
    {#if hasCopyText}
      <button
        type="button"
        class="inline-flex items-center justify-center w-[26px] h-[26px] p-0 border border-transparent rounded-[6px] bg-transparent text-text-soft cursor-pointer opacity-0 focus-visible:opacity-100 group-hover/msg:opacity-100 group-focus-within/msg:opacity-100 [@media(hover:none)]:opacity-85 hover:bg-surface-alt hover:border-border hover:text-text transition-[opacity,background-color,color,border-color] duration-150"
        title="Copy message"
        aria-label="Copy message"
        onclick={(ev) => {
          ev.stopPropagation();
          void appStore.copyText(displayContent);
        }}
      >
        <SvgIcon
          paths={[
            'M8 8h10v12H8z',
            'M6 16H5a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1',
          ]}
          className="w-[14px] h-[14px]"
        />
      </button>
    {/if}
    {@render replyButton()}
  </div>
{/snippet}

<!-- svelte-ignore a11y_no_static_element_interactions -->
<!-- biome-ignore lint/a11y/noStaticElementInteractions: double-tap reply is a pointer shortcut; the header reply button is the accessible path -->
<div
  class={highlightRingCls ? `${bubbleContainerClass} ${highlightRingCls}` : bubbleContainerClass}
  ondblclick={canReply ? handleDblClick : undefined}
  onpointerup={canReply ? handlePointerUp : undefined}
  data-role={isUser ? 'user' : 'assistant'}
  data-silent-activity={isSilentActivity ? (sourceStr || 'event_context') : undefined}
  data-client-msg-id={clientID || undefined}
  data-msg-id={!clientID ? String(message.id || '') : undefined}
  data-topic-tone={assistantToneAttr}
>
  {#if isUser}
    {#if !isEventsFeed && (showTopicPill || sourceStr === 'split')}
      <div class="relative flex items-center justify-between gap-2 min-w-0 mb-1">
        {#if showTopicPill}
          {@render topicPill()}
        {:else}
          <span></span>
        {/if}
        {#if sourceStr === 'split'}
          <span class="text-[11px] ml-auto mr-1 text-bubble-user-muted">↳ split</span>
        {/if}
      </div>
    {/if}
  {:else if isSilentActivity && activityMeta}
    <div class="relative flex items-center justify-between gap-2 mb-1.5 min-w-0">
      <div class="flex items-center flex-wrap gap-[6px] min-w-0">
        <span class="font-mono text-[11px] font-medium text-text-soft px-[6px] py-[1px] rounded-[5px] bg-surface border border-border-subtle">
          {activityMeta.label}
        </span>
        {#if activityHint}
          <span class="text-[11px] text-text-soft">{activityHint}</span>
        {/if}
        {@render topicPill()}
        {#if canEscalateDirectAction}
          <button
            type="button"
            class="btn btn-sm px-2 py-0.5 min-h-[22px] text-[11px] max-md:min-h-8"
            disabled={escalating}
            title="Create a topic from this direct action"
            onclick={() => void handleEscalate()}
          >
            {escalating ? 'Escalating…' : 'Escalate'}
          </button>
        {/if}
      </div>
      {@render headerActions()}
    </div>
  {:else}
    <div class="relative flex items-center justify-between gap-2 mb-2 min-w-0">
      <div class="flex items-center flex-wrap gap-[7px] min-w-0">
        {#if !message.model}
          <span class="font-mono text-[11.5px] font-semibold text-text-muted px-[6px] py-[1px] rounded-[5px] bg-surface-alt border border-border">
            {modelLabel}
          </span>
        {/if}
        {@render topicPill()}
        {#if sourceStr === 'split'}
          <span class="text-[11px] ml-auto mr-1 text-text-soft">↳ split</span>
        {/if}
      </div>
      {@render headerActions()}
    </div>
  {/if}

  {#if showReplyParent}
    <button
      type="button"
      class="block w-full text-left border-0 border-l-2 border-l-accent bg-[#7f7f7f]/8 text-text-muted text-[11.5px] px-2 py-[3px] mb-[6px] rounded-r-[4px] cursor-pointer truncate group-data-[role=user]/msg:bg-black/18 group-data-[role=user]/msg:border-l-white/78 group-data-[role=user]/msg:text-bubble-user-muted"
      onclick={() => onScrollToMessage?.(replyToID)}
    >
      {replySnippet}
    </button>
  {/if}

  {#if widgetPartition.hasWork}
    <ChatWorkTimeline
      steps={widgetPartition.workSteps}
      sandboxRuns={widgetPartition.workSandboxRuns}
      toolCalls={widgetPartition.workTopCalls}
      innerToolCalls={widgetPartition.workInnerCalls}
      reasoning={widgetPartition.workReasoning}
      notes={widgetPartition.workNotes}
      visibility={detailVisibility}
      open={false}
    />
  {/if}

  {#if isUser || (!hasTriageBriefing && displayContent.trim().length > 0)}
    <ChatMarkdown content={displayContent} />
  {/if}

  <ChatMessageWidgets
    {message}
    widgets={widgetPartition.otherWidgets}
    {activeChannel}
    {canDismissTopic}
    {toneRevision}
    {resolveToneAttr}
    {onPatchTopic}
    {onFocusTopic}
    {onMergeTopics}
    {onWidgetAction}
    {onRetryFrontier}
    {onOpenLocationModal}
    {onCallMCPTool}
  />

  {#if isUser}
    {#if sendState === 'pending'}
      <div class="flex items-center justify-end gap-[6px] mt-1 min-w-0">
        <div class="font-mono text-[11px] wrap-anywhere break-words text-bubble-user-text opacity-85">
          Sending…
        </div>
      </div>
    {:else if sendState === 'failed'}
      <div class="flex items-center flex-wrap justify-between gap-2 mt-1 min-w-0">
        <div
          class="font-mono text-[11px] wrap-anywhere break-words text-bubble-user-text opacity-100 font-semibold"
          title={failLabel}
        >
          {failLabel}
        </div>
        <div class="inline-flex items-center gap-[6px]">
          <button
            type="button"
            class="btn btn-sm min-h-7 px-[10px] py-0.5 text-xs text-bubble-user-text border-white/38 bg-black/18 hover:bg-black/30 max-[768px]:min-h-10 max-[768px]:px-[13px] max-[768px]:py-2 max-[768px]:text-[13.5px]"
            onclick={() => void onRetryOptimisticMessage?.(message)}
          >
            Retry
          </button>
          <button
            type="button"
            class="btn btn-sm btn-ghost min-h-7 px-[10px] py-0.5 text-xs text-bubble-user-text border-white/38 bg-black/18 hover:bg-black/30 max-[768px]:min-h-10 max-[768px]:px-[13px] max-[768px]:py-2 max-[768px]:text-[13.5px]"
            onclick={() => onRemoveOptimisticMessage?.(clientID)}
          >
            Remove
          </button>
        </div>
      </div>
    {:else if footer || canReply}
      <div class="flex items-center justify-end gap-[6px] mt-1 min-w-0">
        {#if footer}
          <div class="font-mono text-[11px] wrap-anywhere break-words text-bubble-user-muted">
            {footer}
          </div>
        {/if}
        {@render replyButton()}
      </div>
    {/if}
  {:else if footer || showFooterModel}
    <div
      class="flex items-center gap-[6px] mt-1 min-w-0 overflow-x-auto overscroll-x-contain whitespace-nowrap font-mono text-[11px] text-text-soft [scrollbar-width:none] [&::-webkit-scrollbar]:hidden [&>*]:shrink-0"
      data-msg-usage
      title={usageTitle || undefined}
    >
      {#if showFooterModel}
        <span class="font-semibold text-text-muted">{modelLabel}</span>
      {/if}
      {#if showFooterModel && footer}
        <span aria-hidden="true">·</span>
      {/if}
      {#if footer}
        <span>{footer}</span>
      {/if}
    </div>
  {/if}
</div>
