<script lang="ts">
  import type { Snippet } from 'svelte';
  import { formatBytes } from '../../lib/api';
  import { loadLocationOptIn } from '../../lib/chat/location';
  import { formatMessageFooter, formatMessageTime } from '../../lib/chat/messages';
  import type { MCPOAuthCardData } from '../../lib/chat/oauth';
  import { shortModelName } from '../../lib/chat/stream';
  import { resolveTopicTone, type TopicRecord, topicDotClass } from '../../lib/chat/topics';
  import type { WidgetBridgeDeps } from '../../lib/chat/widgetBridge';
  import type { DetailVisibility, SandboxRunEntry, ToolStep } from '../../lib/chat/work';
  import {
    getArrayProp,
    getBooleanProp,
    getStringProp,
    isJsonArray,
    isJsonObject,
    isNumber,
    isObjectLike,
    isString,
    type JsonObject,
    type JsonValue,
    parseJsonObject,
    parseJsonValue,
  } from '../../lib/decode';
  import { appStore } from '../../lib/stores/app.svelte';
  import type { ChatMessage, ChatTopic, ChatWidget } from '../../lib/types';
  import Badge from '../Badge.svelte';
  import SvgIcon from '../SvgIcon.svelte';
  import ChatA2UISurface from './ChatA2UISurface.svelte';
  import ChatMarkdown from './ChatMarkdown.svelte';
  import ChatMCPOAuthCard from './ChatMCPOAuthCard.svelte';
  import ChatSandboxRunCard, { type SandboxRunPayload } from './ChatSandboxRunCard.svelte';
  import ChatWidgetFrame from './ChatWidgetFrame.svelte';
  import ChatWorkTimeline from './ChatWorkTimeline.svelte';

  type TopicLike = TopicRecord | ChatTopic;

  interface WidgetEntry {
    widget: ChatWidget;
    index: number;
    kind: string;
    data: JsonValue;
  }

  interface Props {
    message: ChatMessage;
    isFirst?: boolean;
    isCont?: boolean;
    isTail?: boolean;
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
  }

  let {
    message,
    isFirst = true,
    isCont = false,
    isTail = true,
    activeChannel = "general",
    isEventsFeed = false,
    topicByID = undefined,
    msgByID = undefined,
    detailVisibility = "all",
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
  }: Props = $props();

  let frontierBusyByIndex = $state<Record<number, boolean>>({});

  function resolveToneAttr(topicId: string | undefined, _rev: number) {
    const id = String(topicId || '').trim();

    if (!id) {
      return undefined;
    }

    const tone = resolveTopicToneFn ? resolveTopicToneFn(id) : resolveTopicTone(id);

    return tone >= 0 ? String(tone) : undefined;
  }

  function topicIdOf(top: TopicLike | null | undefined) {
    if (!top) {
      return '';
    }

    const tid = 'topic_id' in top ? top.topic_id : '';

    return String(top.id || tid || '').trim();
  }

  function parseWidgetData(rawData: JsonValue | undefined, kind: string) {
    const initial = rawData ?? {};

    if (isString(initial) && kind !== 'markdown') {
      try {
        const parsed = parseJsonValue(initial);

        if (isJsonObject(parsed) || isJsonArray(parsed)) {
          return parsed;
        }
      } catch {
        if (kind === 'mcp_oauth') {
          return { server: initial } satisfies JsonValue;
        }
      }
    }

    return initial;
  }

  function decodeToolStep(item: JsonObject) {
    return {
      call_id: getStringProp(item, 'call_id') || undefined,
      name: getStringProp(item, 'name') || undefined,
      summary: getStringProp(item, 'summary') || undefined,
      args_preview: getStringProp(item, 'args_preview') || undefined,
      output_preview: getStringProp(item, 'output_preview') || undefined,
      status: getStringProp(item, 'status') || undefined,
      error: getStringProp(item, 'error') || undefined,
      duration_ms: isNumber(item.duration_ms) ? item.duration_ms : undefined,
      started_at: getStringProp(item, 'started_at') || undefined,
      inner: item.inner !== undefined ? getBooleanProp(item, 'inner') : undefined,
    } satisfies ToolStep;
  }

  function decodeToolSteps(rawSteps: JsonValue[]) {
    const out: ToolStep[] = [];

    for (const item of rawSteps) {
      if (isJsonObject(item)) {
        out.push(decodeToolStep(item));
      }
    }

    return out;
  }

  function readStringArrayProp(obj: JsonObject, key: string) {
    const out: string[] = [];

    for (const item of getArrayProp(obj, key)) {
      if (isString(item)) {
        out.push(item);
      }
    }

    return out;
  }

  function decodeSandboxRunPayload(obj: JsonObject) {
    return {
      lang: getStringProp(obj, 'lang') || undefined,
      exit_code: isNumber(obj.exit_code) ? obj.exit_code : undefined,
      duration_ms: isNumber(obj.duration_ms) ? obj.duration_ms : undefined,
      tool_calls: isNumber(obj.tool_calls) ? obj.tool_calls : undefined,
      code: getStringProp(obj, 'code') || undefined,
      stdout: getStringProp(obj, 'stdout') || undefined,
      stderr: getStringProp(obj, 'stderr') || undefined,
      new_files: readStringArrayProp(obj, 'new_files'),
      tools_used: readStringArrayProp(obj, 'tools_used'),
      contacted_hosts: readStringArrayProp(obj, 'contacted_hosts'),
      internet: getBooleanProp(obj, 'internet'),
    } satisfies SandboxRunPayload;
  }

  function decodeMCPOAuthData(obj: JsonObject) {
    return {
      server: getStringProp(obj, 'server') || undefined,
      name: getStringProp(obj, 'name') || undefined,
      server_name: getStringProp(obj, 'server_name') || undefined,
      provider: getStringProp(obj, 'provider') || undefined,
      scopes: readStringArrayProp(obj, 'scopes'),
      redirect_uri: getStringProp(obj, 'redirect_uri') || undefined,
      cli_command: getStringProp(obj, 'cli_command') || undefined,
      authorized: obj.authorized !== undefined ? getBooleanProp(obj, 'authorized') : undefined,
      url: getStringProp(obj, 'url') || undefined,
      expires_at: getStringProp(obj, 'expires_at') || undefined,
    } satisfies MCPOAuthCardData;
  }

  function asSafeHref(raw: JsonValue | undefined) {
    const s = String(raw || '').trim();

    if (!s) {
      return '';
    }

    if (s.startsWith('/') && !s.startsWith('//')) {
      return s;
    }

    try {
      const u = new URL(s);

      if (u.protocol === 'https:' || u.protocol === 'http:') {
        return u.toString();
      }
    } catch {
      return '';
    }

    return '';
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
  const hasCopyText = $derived(Boolean(message.content && String(message.content).trim().length > 0));
  const sourceStr = $derived(isString(message.source) ? message.source : '');

  interface WorkAccumulator {
    workSteps: ToolStep[];
    workTopCalls: number;
    workInnerCalls: number;
    hasWorkTopCalls: boolean;
    hasWorkInnerCalls: boolean;
    workSandboxRuns: SandboxRunEntry[];
    workReasoning: string;
    workNotes: string[];
    otherWidgets: WidgetEntry[];
  }

  interface WorkAggregation {
    workSteps: ToolStep[];
    workTopCalls: number | undefined;
    workInnerCalls: number | undefined;
    workSandboxRuns: SandboxRunEntry[];
    workReasoning: string;
    workNotes: string[];
    hasWork: boolean;
    otherWidgets: WidgetEntry[];
  }

  function decodeWidgetJson(rawData: JsonValue | undefined) {
    const val = rawData ?? {};

    if (isString(val)) {
      try {
        const parsed = parseJsonObject(val);

        if (parsed) {
          return parsed satisfies JsonValue;
        }
      } catch {
        return val satisfies JsonValue;
      }
    }

    return val;
  }

  function appendReasoning(acc: WorkAccumulator, text: string) {
    if (text.trim()) {
      acc.workReasoning = acc.workReasoning ? `${acc.workReasoning}\n\n${text}` : text;
    }
  }

  function collectToolStepsWidget(acc: WorkAccumulator, wData: JsonValue) {
    const rec = isJsonObject(wData) ? wData : null;

    if (!rec) {
      return;
    }

    const decodedSteps = decodeToolSteps(getArrayProp(rec, 'steps'));

    if (decodedSteps.length > 0) {
      acc.workSteps = acc.workSteps.concat(decodedSteps);
    }

    if (isNumber(rec.tool_calls)) {
      acc.workTopCalls += rec.tool_calls;
      acc.hasWorkTopCalls = true;
    } else {
      acc.workTopCalls += decodedSteps.filter((s) => !s.inner).length;
    }

    if (isNumber(rec.inner_tool_calls)) {
      acc.workInnerCalls += rec.inner_tool_calls;
      acc.hasWorkInnerCalls = true;
    } else {
      acc.workInnerCalls += decodedSteps.filter((s) => Boolean(s.inner)).length;
    }

    const reasoningStr = getStringProp(rec, 'reasoning');
    appendReasoning(acc, reasoningStr);

    const rawNotes = getArrayProp(rec, 'notes');

    if (rawNotes.length > 0) {
      acc.workNotes = acc.workNotes.concat(rawNotes.map((n) => String(n ?? '')));
    }
  }

  function collectReasoningWidget(acc: WorkAccumulator, wData: JsonValue) {
    const rText = isString(wData)
      ? wData
      : isJsonObject(wData)
        ? getStringProp(wData, 'text') || getStringProp(wData, 'reasoning')
        : '';

    appendReasoning(acc, rText);
  }

  function processWidgetItem(acc: WorkAccumulator, w: ChatWidget, wi: number, userMsg: boolean) {
    const wKind = String(w.kind || '').toLowerCase();
    const wData = decodeWidgetJson(w.data);

    if (!userMsg && wKind === 'tool_steps') {
      collectToolStepsWidget(acc, wData);

      return;
    }

    if (!userMsg && wKind === 'sandbox_run' && isJsonObject(wData)) {
      acc.workSandboxRuns.push({
        data: decodeSandboxRunPayload(wData),
        title: w.title || '',
      });

      return;
    }

    if (!userMsg && wKind === 'reasoning') {
      collectReasoningWidget(acc, wData);

      return;
    }

    acc.otherWidgets.push({
      widget: w,
      index: wi,
      kind: wKind,
      data: parseWidgetData(w.data, wKind),
    });
  }

  function partitionMessageWidgets(widgetsList: ChatWidget[], userMsg: boolean) {
    const acc: WorkAccumulator = {
      workSteps: [],
      workTopCalls: 0,
      workInnerCalls: 0,
      hasWorkTopCalls: false,
      hasWorkInnerCalls: false,
      workSandboxRuns: [],
      workReasoning: '',
      workNotes: [],
      otherWidgets: [],
    };

    for (let wi = 0; wi < widgetsList.length; wi++) {
      const w = widgetsList[wi];

      if (w) {
        processWidgetItem(acc, w, wi, userMsg);
      }
    }

    const hasWork =
      !userMsg &&
      (acc.workSteps.length > 0 ||
        acc.workSandboxRuns.length > 0 ||
        acc.workReasoning.trim().length > 0 ||
        acc.workNotes.length > 0);

    return {
      workSteps: acc.workSteps,
      workTopCalls: acc.hasWorkTopCalls ? acc.workTopCalls : undefined,
      workInnerCalls: acc.hasWorkInnerCalls ? acc.workInnerCalls : undefined,
      workSandboxRuns: acc.workSandboxRuns,
      workReasoning: acc.workReasoning,
      workNotes: acc.workNotes,
      hasWork,
      otherWidgets: acc.otherWidgets,
    } satisfies WorkAggregation;
  }

  const widgetPartition = $derived.by(() =>
    partitionMessageWidgets(Array.isArray(message.widgets) ? message.widgets : [], isUser)
  );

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

  const failLabel = $derived(
    message._sendError ? `Failed: ${message._sendError}` : 'Failed to send'
  );

  const bubbleContainerClass = $derived.by(() => {
    const base =
      'group/msg relative min-w-0 leading-[1.45] wrap-anywhere break-words has-[[data-topic-popover]]:z-[var(--z-nav)]';

    if (isUser) {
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

    return [
      base,
      'self-stretch w-full max-w-full pt-1 pb-[6px] px-0 rounded-none border-0 bg-transparent text-text leading-[1.6] shadow-none max-[768px]:[&_.chat-md]:text-[14.5px] max-[768px]:[&_.chat-md]:leading-[1.6]',
      '[&[data-topic-tone]]:pt-2 [&[data-topic-tone]]:pr-3 [&[data-topic-tone]]:pb-[9px] [&[data-topic-tone]]:pl-[13px] [&[data-topic-tone]]:border-l-[3px] [&[data-topic-tone]]:border-l-topic-accent [&[data-topic-tone]]:rounded-[3px_10px_10px_3px] [&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_6%,var(--surface))] dark:[&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_9%,var(--surface))] max-[768px]:[&[data-topic-tone]]:py-2 max-[768px]:[&[data-topic-tone]]:pr-[10px] max-[768px]:[&[data-topic-tone]]:pl-[11px]',
      isFirst ? 'not-first:mt-[14px]' : '',
      isCont ? 'mt-2' : '',
    ]
      .filter(Boolean)
      .join(' ');
  });

  function triggerWidgetAction(prompt: string) {
    void onWidgetAction?.(prompt);
  }

  async function triggerFrontierRetry(
    widgetIndex: number,
    prompt: string,
    unlockTopic: boolean
  ) {
    if (frontierBusyByIndex[widgetIndex]) {
      return;
    }

    frontierBusyByIndex = { ...frontierBusyByIndex, [widgetIndex]: true };

    try {
      if (onRetryFrontier) {
        await onRetryFrontier(message.id, prompt, unlockTopic);
      }
    } finally {
      const next = { ...frontierBusyByIndex };
      delete next[widgetIndex];
      frontierBusyByIndex = next;
    }
  }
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
      title="Reply to this message"
      aria-label="Reply to message"
      onclick={() => onSetReplyTarget?.(message)}
    >
      ↩
    </button>
  {/if}
{/snippet}

<div
  class={bubbleContainerClass}
  data-role={isUser ? "user" : "assistant"}
  data-client-msg-id={clientID || undefined}
  data-msg-id={!clientID ? String(message.id || "") : undefined}
  data-topic-tone={assistantToneAttr}
>
  {#if isUser}
    {#if !isEventsFeed && (showTopicPill || sourceStr === "split")}
      <div class="relative flex items-center justify-between gap-2 min-w-0 mb-1">
        {#if showTopicPill}
          {@render topicPill()}
        {:else}
          <span></span>
        {/if}
        {#if sourceStr === "split"}
          <span class="text-[11px] ml-auto mr-1 text-bubble-user-muted">↳ split</span>
        {/if}
      </div>
    {/if}
  {:else}
    <div class="relative flex items-center justify-between gap-2 mb-2 min-w-0">
      <div class="flex items-center flex-wrap gap-[7px] min-w-0">
        <span class="font-mono text-[11.5px] font-semibold text-text-muted px-[6px] py-[1px] rounded-[5px] bg-surface-alt border border-border">
          {modelLabel}
        </span>
        {@render topicPill()}
        {#if sourceStr === "split"}
          <span class="text-[11px] ml-auto mr-1 text-text-soft">↳ split</span>
        {/if}
      </div>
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
              void appStore.copyText(String(message.content || ""));
            }}
          >
            <SvgIcon
              paths={[
                "M8 8h10v12H8z",
                "M6 16H5a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1",
              ]}
              className="w-[14px] h-[14px]"
            />
          </button>
        {/if}
        {@render replyButton()}
      </div>
    </div>
  {/if}

  {#if replyParent}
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

  {#if isUser || String(message.content || "").trim().length > 0}
    <ChatMarkdown content={String(message.content || "")} />
  {/if}

  {#each widgetPartition.otherWidgets as entry (entry.index)}
    {@const w = entry.widget}
    {@const kind = entry.kind}
    {@const data = entry.data}
    {@const dataObj = isJsonObject(data) ? data : null}
    {#if kind === 'html'}
      <ChatWidgetFrame
        html={String(w.html || '')}
        title={String(w.title || '')}
        data={dataObj}
        channelID={activeChannel}
        msgID={isNumber(message.id) ? message.id : 0}
        widgetIndex={entry.index}
        onAction={onWidgetAction}
        {onCallMCPTool}
      />
    {:else if kind === 'a2ui' && dataObj}
      <ChatA2UISurface
        surfaceData={dataObj}
        title={String(w.title || '')}
        onAction={triggerWidgetAction}
      />
    {:else if kind === 'tool_steps'}
      {@const steps = decodeToolSteps(getArrayProp(dataObj, 'steps'))}
      {@const reasoning = getStringProp(dataObj, 'reasoning')}
      {@const notes = getArrayProp(dataObj, 'notes').map((n) => String(n ?? ''))}
      <ChatWorkTimeline
        {steps}
        toolCalls={dataObj && isNumber(dataObj.tool_calls) ? dataObj.tool_calls : undefined}
        innerToolCalls={dataObj && isNumber(dataObj.inner_tool_calls) ? dataObj.inner_tool_calls : undefined}
        {reasoning}
        {notes}
        title={String(w.title || '')}
      />
    {:else if kind === 'reasoning'}
      {@const rText = isString(data) ? data : dataObj ? getStringProp(dataObj, 'text') || getStringProp(dataObj, 'reasoning') : ''}
      <ChatWorkTimeline reasoning={rText} title={String(w.title || '')} />
    {:else if kind === 'sandbox_run' && dataObj}
      <ChatSandboxRunCard data={decodeSandboxRunPayload(dataObj)} title={String(w.title || '')} />
    {:else if kind === 'frontier_retry'}
      {@const modelSlug = getStringProp(dataObj, 'frontier_model', 'frontier')}
      {@const shortName = shortModelName(modelSlug)}
      {@const pct = dataObj && isNumber(dataObj.probability) ? `${Math.round(dataObj.probability * 100)}%` : ''}
      {@const retryPrompt = getStringProp(dataObj, 'prompt')}
      {@const busy = Boolean(frontierBusyByIndex[entry.index])}
      <div class="mt-2 pt-[6px] border-t border-dashed border-border flex items-center justify-between flex-wrap gap-[6px] min-w-0 max-w-full">
        <span class="text-xs text-text-soft group-data-[role=user]/msg:text-bubble-user-muted">
          {pct ? `Borderline complexity (${pct})` : "Borderline complexity"}
        </span>
        <div class="flex flex-wrap items-center gap-[6px]">
          <button
            type="button"
            class="btn btn-sm whitespace-normal max-w-full text-center leading-[1.3] wrap-anywhere max-[768px]:min-h-10 max-[768px]:px-[13px] max-[768px]:py-2 max-[768px]:text-[13.5px]"
            disabled={busy}
            onclick={() => void triggerFrontierRetry(entry.index, retryPrompt, false)}
          >
            Retry with {shortName}
          </button>
          <button
            type="button"
            class="btn btn-sm btn-primary whitespace-normal max-w-full text-center leading-[1.3] wrap-anywhere max-[768px]:min-h-10 max-[768px]:px-[13px] max-[768px]:py-2 max-[768px]:text-[13.5px]"
            disabled={busy}
            onclick={() => void triggerFrontierRetry(entry.index, retryPrompt, true)}
          >
            Retry + unlock topic
          </button>
        </div>
      </div>
    {:else if kind === 'topic_split' && dataObj && isJsonArray(dataObj.parts) && dataObj.parts.length > 0}
      {@const parts = dataObj.parts.filter((p): p is JsonObject => isJsonObject(p) && Boolean(p.topic_id))}
      <div class="flex flex-wrap items-center gap-[6px] mt-[6px] pt-[6px] border-t border-dashed border-border text-xs">
        <span class="text-text-soft group-data-[role=user]/msg:text-bubble-user-muted">Split into:</span>
        {#each parts as part}
          {@const tid = getStringProp(part, 'topic_id')}
          {@const slug = getStringProp(part, 'slug')}
          {@const titleText = getStringProp(part, 'title')}
          <button
            type="button"
            class="inline-flex items-center max-w-[min(240px,100%)] min-w-0 overflow-hidden border border-[color-mix(in_srgb,var(--border-strong)_75%,transparent)] rounded-full px-[10px] py-[3px] bg-surface text-text text-[11px] font-mono cursor-pointer shadow-btn transition-[border-color,color,background-color] duration-140 hover:border-accent hover:bg-accent-soft hover:text-accent-text max-[768px]:min-h-10 max-[768px]:px-3 max-[768px]:py-[6px] max-[768px]:text-xs [&[data-topic-tone]]:border-[color-mix(in_srgb,var(--topic-accent)_40%,var(--border-strong))] [&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_11%,var(--surface))] [&[data-topic-tone]]:text-topic-text [&[data-topic-tone]]:hover:border-topic-accent [&[data-topic-tone]]:hover:bg-[color-mix(in_srgb,var(--topic-accent)_20%,var(--surface))]"
            data-topic-tone={resolveToneAttr(tid, toneRevision)}
            title={titleText || slug}
            onclick={() => void onFocusTopic?.(tid)}
          >
            <span class="block flex-[0_1_auto] min-w-0 truncate">${slug || titleText || tid}</span>
          </button>
        {/each}
        {#if parts.length >= 2 && onMergeTopics}
          {@const first = parts[0]}
          {@const second = parts[1]}
          <button
            type="button"
            class="btn btn-sm"
            title={`Merge $${getStringProp(second, 'slug', 'second')} into $${getStringProp(first, 'slug', 'first')}`}
            onclick={() => void onMergeTopics(getStringProp(second, 'topic_id'), getStringProp(first, 'topic_id'))}
          >
            Merge
          </button>
        {/if}
      </div>
    {:else if kind === 'topic_refs' && dataObj && isJsonArray(dataObj.refs) && dataObj.refs.length > 0}
      {@const refs = dataObj.refs.filter((r): r is JsonObject => isJsonObject(r) && Boolean(r.topic_id))}
      <div class="flex flex-wrap items-center gap-[6px] mt-[6px] pt-[6px] border-t border-dashed border-border text-xs">
        <span class="text-text-soft group-data-[role=user]/msg:text-bubble-user-muted">Context:</span>
        {#each refs as ref}
          {@const tid = getStringProp(ref, 'topic_id')}
          {@const slug = getStringProp(ref, 'slug')}
          {@const titleText = getStringProp(ref, 'title')}
          <button
            type="button"
            class="inline-flex items-center max-w-[min(240px,100%)] min-w-0 overflow-hidden border border-[color-mix(in_srgb,var(--border-strong)_75%,transparent)] rounded-full px-[10px] py-[3px] bg-surface text-text text-[11px] font-mono cursor-pointer shadow-btn transition-[border-color,color,background-color] duration-140 hover:border-accent hover:bg-accent-soft hover:text-accent-text max-[768px]:min-h-10 max-[768px]:px-3 max-[768px]:py-[6px] max-[768px]:text-xs [&[data-topic-tone]]:border-[color-mix(in_srgb,var(--topic-accent)_40%,var(--border-strong))] [&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_11%,var(--surface))] [&[data-topic-tone]]:text-topic-text [&[data-topic-tone]]:hover:border-topic-accent [&[data-topic-tone]]:hover:bg-[color-mix(in_srgb,var(--topic-accent)_20%,var(--surface))]"
            data-topic-tone={resolveToneAttr(tid, toneRevision)}
            title={titleText || slug}
            onclick={() => void onFocusTopic?.(tid)}
          >
            <span class="block flex-[0_1_auto] min-w-0 truncate">${slug || titleText || tid}</span>
          </button>
        {/each}
      </div>
    {:else if kind === 'mcp_oauth' && dataObj}
      <ChatMCPOAuthCard
        data={decodeMCPOAuthData(dataObj)}
        onSendPrompt={triggerWidgetAction}
      />
    {:else}
      <div
        class={`mt-[10px] px-[17px] py-[15px] max-[640px]:p-3 rounded-[14px] max-[640px]:rounded-[12px] border bg-surface shadow-card min-w-0 max-w-full wrap-anywhere break-words group-data-[role=user]/msg:text-text ${kind === 'location_opt_in' && dataObj ? 'border-[color-mix(in_srgb,var(--accent)_45%,var(--border))]' : 'border-[color-mix(in_srgb,var(--border)_80%,transparent)]'}`}
      >
        {#if w.title}
          <div class="font-semibold text-[13.5px] leading-[1.35] tracking-[-0.01em] mb-[10px] pb-2 border-b border-border-subtle text-text wrap-anywhere break-words">
            {w.title}
          </div>
        {/if}
        {#if kind === 'markdown'}
          {@const md = isString(data) ? data : dataObj ? getStringProp(dataObj, 'markdown') || getStringProp(dataObj, 'content') || getStringProp(dataObj, 'text') : ''}
          {#if !md.trim()}
            <div class="px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center">
              No content
            </div>
          {:else}
            <ChatMarkdown content={md} />
          {/if}
        {:else if kind === 'choices' && dataObj && isJsonArray(dataObj.choices)}
          {#if dataObj.choices.length === 0 && !canDismissTopic}
            <div class="px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center">
              No options available
            </div>
          {:else}
            <div class="flex flex-wrap items-center gap-[6px]">
              {#each dataObj.choices as choice}
                {@const choiceObj = isJsonObject(choice) ? choice : null}
                {@const label = isString(choice) ? choice : choiceObj ? getStringProp(choiceObj, 'label') || getStringProp(choiceObj, 'value') || 'Option' : 'Option'}
                {@const val = isString(choice) ? choice : choiceObj ? getStringProp(choiceObj, 'value') || getStringProp(choiceObj, 'label') || label : label}
                {@const showVal = Boolean(choiceObj) && val !== label}
                <button
                  type="button"
                  class="btn btn-sm whitespace-normal max-w-full text-center leading-[1.3] wrap-anywhere max-[768px]:min-h-10 max-[768px]:px-[13px] max-[768px]:py-2 max-[768px]:text-[13.5px] max-[480px]:flex-1"
                  title={showVal ? val : undefined}
                  onclick={() => triggerWidgetAction(val)}
                >
                  {label}
                </button>
              {/each}
              {#if canDismissTopic && message.topic_id}
                <button
                  type="button"
                  class="btn btn-sm btn-ghost ml-auto max-[480px]:ml-0 text-text-muted whitespace-normal max-w-full text-center leading-[1.3] wrap-anywhere max-[768px]:min-h-10 max-[768px]:px-[13px] max-[768px]:py-2 max-[768px]:text-[13.5px] max-[480px]:flex-1"
                  title="Mark this item done and clear it from attention and briefing"
                  onclick={() => void onPatchTopic?.(message.topic_id || '', { status: 'done' })}
                >
                  ✓ Dismiss
                </button>
              {/if}
            </div>
          {/if}
        {:else if kind === 'key_value' && dataObj}
          {@const entries = Object.entries(dataObj)}
          {#if entries.length === 0}
            <div class="px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center">
              No details
            </div>
          {:else}
            <div class="grid grid-cols-[minmax(0,auto)_minmax(0,1fr)] gap-x-4 gap-y-2 py-0.5 text-[13px] m-0 max-[640px]:grid-cols-1 max-[640px]:gap-x-0 max-[640px]:gap-y-0.5">
              {#each entries as [k, v]}
                <div class="text-text-soft font-medium whitespace-normal wrap-anywhere max-w-[200px] text-[12.5px] max-[640px]:max-w-none max-[640px]:mt-2 max-[640px]:first:mt-0 max-[640px]:text-[11px] max-[640px]:uppercase max-[640px]:tracking-[0.03em]">
                  {k}
                </div>
                <div class="text-text min-w-0 wrap-anywhere break-words m-0 leading-[1.45]">
                  {isString(v) ? v : JSON.stringify(v)}
                </div>
              {/each}
            </div>
          {/if}
        {:else if kind === 'agents' && dataObj && isJsonArray(dataObj.agents)}
          {@const agents = dataObj.agents.filter((a): a is JsonObject => isJsonObject(a))}
          {#if agents.length === 0}
            <div class="px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center">
              No active agents
            </div>
          {:else}
            {#each agents as ag}
              {@const agName = getStringProp(ag, 'name') || getStringProp(ag, 'session_id') || 'agent'}
              {@const agDevice = getStringProp(ag, 'device', '?')}
              {@const agRepo = getStringProp(ag, 'repo')}
              {@const agState = getStringProp(ag, 'state', 'unknown')}
              {@const labelText = agRepo ? `${agName} (${agDevice} · ${agRepo})` : `${agName} (${agDevice})`}
              <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 py-[9px] border-b border-border-subtle last:border-b-0 min-w-0">
                <div class="flex flex-col gap-0.5 min-w-0 wrap-anywhere break-words">
                  <span class="font-mono text-xs">{labelText}</span>
                  {#if ag.summary}
                    <div class="text-xs text-text-soft">{String(ag.summary)}</div>
                  {/if}
                </div>
                <Badge
                  text={agState}
                  variant={agState === 'waiting_permission' || agState === 'waiting_question'
                    ? 'warn'
                    : agState === 'idle'
                      ? 'neutral'
                      : 'info'}
                />
              </div>
            {/each}
          {/if}
        {:else if kind === 'agenda' && dataObj && isJsonArray(dataObj.items)}
          {@const items = dataObj.items.filter((it): it is JsonObject => isJsonObject(it))}
          {#if items.length === 0}
            <div class="px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center">
              No agenda items
            </div>
          {:else}
            {#each items as it}
              <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 py-[9px] border-b border-border-subtle last:border-b-0 min-w-0">
                <span class="font-mono text-xs min-w-0 wrap-anywhere break-words">{getStringProp(it, 'time')}</span>
                <span class="min-w-0 wrap-anywhere break-words">{getStringProp(it, 'title')}</span>
              </div>
            {/each}
          {/if}
        {:else if kind === 'files' && dataObj && isJsonArray(dataObj.files)}
          {@const files = dataObj.files.filter((f): f is JsonObject => isJsonObject(f) && Boolean(asSafeHref(f.url)))}
          {#if files.length === 0}
            <div class="px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center">
              No files attached
            </div>
          {:else}
            <div class="flex flex-col gap-[6px]">
              {#each files as f}
                {@const safeUrl = asSafeHref(f.url)}
                {@const fileName = getStringProp(f, 'name', 'file')}
                <div class="flex flex-col gap-[6px]">
                  {#if f.is_image}
                    <a
                      class="block max-w-full rounded-[8px] overflow-hidden border border-border bg-bg"
                      href={`${safeUrl}?inline=1`}
                      target="_blank"
                      rel="noopener noreferrer"
                    >
                      <img
                        class="block max-w-full max-h-[360px] w-auto h-auto object-contain mx-auto"
                        src={`${safeUrl}?inline=1`}
                        alt={fileName}
                        loading="lazy"
                      />
                    </a>
                  {/if}
                  <div class="flex flex-wrap items-center justify-between gap-[10px] px-[11px] py-[9px] rounded-[10px] border border-border-subtle bg-surface-alt min-w-0 group-data-[role=user]/msg:text-text max-[640px]:flex-col max-[640px]:items-stretch max-[640px]:gap-2">
                    <div class="flex-1 min-w-0 wrap-anywhere break-words">
                      <div class="font-mono text-xs">{fileName}</div>
                      <div class="text-xs text-text-soft">
                        {formatBytes(isNumber(f.size_bytes) || isString(f.size_bytes) ? f.size_bytes : 0)} · {getStringProp(f, 'mime_type', 'file')}
                      </div>
                    </div>
                    <a
                      class="btn btn-sm max-[768px]:min-h-10 max-[768px]:px-[13px] max-[768px]:py-2 max-[768px]:text-[13.5px] max-[640px]:w-full max-[640px]:justify-center"
                      href={safeUrl}
                      download={fileName}
                    >
                      Download
                    </a>
                  </div>
                </div>
              {/each}
            </div>
          {/if}
        {:else if kind === 'location_opt_in' && dataObj}
          {@const reason = getStringProp(dataObj, 'reason', 'Enable approximate (~1 km) location sharing for maps, local search, and flights.')}
          {@const followUp = getStringProp(dataObj, 'follow_up').trim()}
          {@const optedIn = loadLocationOptIn()}
          <div class="text-xs">{reason}</div>
          <div class="flex flex-wrap items-center gap-[6px] mt-1">
            <button
              type="button"
              class={`${optedIn ? "btn btn-sm" : "btn btn-sm btn-primary"} whitespace-normal max-w-full text-center leading-[1.3] wrap-anywhere max-[768px]:min-h-10 max-[768px]:px-[13px] max-[768px]:py-2 max-[768px]:text-[13.5px] max-[480px]:flex-1`}
              onclick={() => onOpenLocationModal?.(followUp)}
            >
              {optedIn ? "📍 Location Enabled (Manage)" : "📍 Enable Approximate Location"}
            </button>
            {#if optedIn && followUp}
              <button
                type="button"
                class="btn btn-sm btn-primary whitespace-normal max-w-full text-center leading-[1.3] wrap-anywhere max-[768px]:min-h-10 max-[768px]:px-[13px] max-[768px]:py-2 max-[768px]:text-[13.5px] max-[480px]:flex-1"
                onclick={() => triggerWidgetAction(followUp)}
              >
                Retry with Location
              </button>
            {/if}
          </div>
        {:else}
          <pre
            class="font-mono text-xs leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-[10px] whitespace-pre-wrap wrap-anywhere break-words overflow-auto max-h-[220px] w-full min-w-0 max-w-full m-0"
          ><code>{JSON.stringify(data, null, 2)}</code></pre>
        {/if}
      </div>
    {/if}
  {/each}

  {#if isUser}
    {#if sendState === "pending"}
      <div class="flex items-center justify-end gap-[6px] mt-1 min-w-0">
        <div class="font-mono text-[11px] wrap-anywhere break-words text-bubble-user-text opacity-85">
          Sending…
        </div>
      </div>
    {:else if sendState === "failed"}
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
  {:else if footer}
    <div class="flex items-center justify-between gap-[6px] mt-1 min-w-0">
      <div class="font-mono text-[11px] text-text-soft wrap-anywhere break-words">{footer}</div>
    </div>
  {/if}
</div>
