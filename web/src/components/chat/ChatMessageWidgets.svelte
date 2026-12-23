<script lang="ts">
  import { formatBytes } from '../../lib/api';
  import { loadLocationOptIn } from '../../lib/chat/location';
  import { shortModelName } from '../../lib/chat/stream';
  import {
    earliestWidgetExpiryDelayMs,
    isWidgetActionChoiceSelected,
    resolveEffectiveWidgetActionState,
    type WidgetActionSelection,
  } from '../../lib/chat/widgetActionState';
  import type { WidgetBridgeDeps } from '../../lib/chat/widgetBridge';
  import { classifyWidgetAction } from '../../lib/chat/widgetBridgeTheme';
  import {
    asSafeHref,
    decodeMCPOAuthData,
    decodeSandboxRunPayload,
    decodeToolSteps,
    type WidgetEntry,
  } from '../../lib/chat/widgetPartition';
  import {
    getArrayProp,
    getStringProp,
    isJsonArray,
    isJsonObject,
    isNumber,
    isString,
    type JsonObject,
  } from '../../lib/decode';
  import type { ChatMessage } from '../../lib/types';
  import Badge from '../Badge.svelte';
  import KeyValueList from '../ui/KeyValueList.svelte';
  import ChatA2UISurface from './ChatA2UISurface.svelte';
  import ChatMarkdown from './ChatMarkdown.svelte';
  import ChatMCPOAuthCard from './ChatMCPOAuthCard.svelte';
  import ChatSandboxRunCard from './ChatSandboxRunCard.svelte';
  import ChatTriageBriefingCard from './ChatTriageBriefingCard.svelte';
  import ChatWidgetFrame from './ChatWidgetFrame.svelte';
  import ChatWorkTimeline from './ChatWorkTimeline.svelte';

  interface Props {
    message: ChatMessage;
    widgets: WidgetEntry[];
    activeChannel?: string;
    canDismissTopic?: boolean;
    toneRevision?: number;
    resolveToneAttr: (topicId: string | undefined, rev: number) => string | undefined;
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
    onCallMCPTool?: WidgetBridgeDeps['callWidgetMCPTool'];
  }

  let {
    message,
    widgets,
    activeChannel = 'general',
    canDismissTopic = false,
    toneRevision = 0,
    resolveToneAttr,
    onPatchTopic = undefined,
    onFocusTopic = undefined,
    onMergeTopics = undefined,
    onWidgetAction = undefined,
    onRetryFrontier = undefined,
    onOpenLocationModal = undefined,
    onCallMCPTool = undefined,
  }: Props = $props();

  let frontierBusyByIndex = $state<Record<number, boolean>>({});

  let pendingWidgetConfirm = $state<{
    prompt: string;
    meta?: WidgetActionSelection;
  } | null>(null);

  let widgetActionNotice = $state('');
  let nowMs = $state(Date.now());

  $effect(() => {
    const delayMs = earliestWidgetExpiryDelayMs(widgets, nowMs);

    if (delayMs === null) {
      return;
    }

    const timer = setTimeout(() => {
      nowMs = Date.now();
    }, delayMs + 25);

    return () => {
      clearTimeout(timer);
    };
  });

  const WIDGET_EMPTY_CLS =
    'px-3 py-[15px] rounded-[10px] border border-dashed border-border bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] text-text-soft text-[13px] text-center';

  const TOPIC_CHIP_CLS =
    'inline-flex items-center max-w-[min(240px,100%)] min-w-0 overflow-hidden border border-[color-mix(in_srgb,var(--border-strong)_75%,transparent)] rounded-full px-[10px] py-[3px] bg-surface text-text text-[11px] font-mono cursor-pointer shadow-btn transition-[border-color,color,background-color] duration-140 hover:border-accent hover:bg-accent-soft hover:text-accent-text max-[768px]:min-h-10 max-[768px]:px-3 max-[768px]:py-[6px] max-[768px]:text-xs [&[data-topic-tone]]:border-[color-mix(in_srgb,var(--topic-accent)_40%,var(--border-strong))] [&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_11%,var(--surface))] [&[data-topic-tone]]:text-topic-text [&[data-topic-tone]]:hover:border-topic-accent [&[data-topic-tone]]:hover:bg-[color-mix(in_srgb,var(--topic-accent)_20%,var(--surface))]';

  const ACTION_BTN_CLS =
    'whitespace-normal max-w-full text-center leading-[1.3] wrap-anywhere max-[768px]:min-h-10 max-[768px]:px-[13px] max-[768px]:py-2 max-[768px]:text-[13.5px]';

  const TOPIC_ROW_CLS =
    'flex flex-wrap items-center gap-[6px] mt-[6px] pt-[6px] border-t border-dashed border-border text-xs';

  function triggerWidgetAction(prompt: string, meta?: WidgetActionSelection) {
    void onWidgetAction?.(prompt, meta);
  }

  function forwardWidgetAction(
    widgetIndex: number,
    prompt: string,
    meta?: { label?: string; button_id?: string; choice_index?: number }
  ) {
    const verdict = classifyWidgetAction(prompt);

    if (verdict.kind === 'empty') {
      return;
    }

    if (verdict.kind === 'block') {
      widgetActionNotice = `Blocked privileged directive ${verdict.directive} from widget action.`;

      return;
    }

    widgetActionNotice = '';
    const msgId = isNumber(message.id) ? message.id : 0;

    const selection: WidgetActionSelection | undefined =
      msgId > 0
        ? {
            message_id: msgId,
            widget_index: widgetIndex,
            label: meta?.label,
            button_id: meta?.button_id,
            choice_index: meta?.choice_index,
          }
        : undefined;

    if (verdict.kind === 'confirm') {
      pendingWidgetConfirm = { prompt: verdict.action, meta: selection };

      return;
    }

    triggerWidgetAction(verdict.action, selection);
  }

  function confirmPendingWidgetAction() {
    if (!pendingWidgetConfirm) {
      return;
    }

    const { prompt, meta } = pendingWidgetConfirm;
    pendingWidgetConfirm = null;
    triggerWidgetAction(prompt, meta);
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

{#snippet topicChips(items: JsonObject[])}
  {#each items as item}
    {@const tid = getStringProp(item, 'topic_id')}
    {@const slug = getStringProp(item, 'slug')}
    {@const titleText = getStringProp(item, 'title')}
    <button
      type="button"
      class={TOPIC_CHIP_CLS}
      data-topic-tone={resolveToneAttr(tid, toneRevision)}
      title={titleText || slug}
      onclick={() => void onFocusTopic?.(tid)}
    >
      <span class="block flex-[0_1_auto] min-w-0 truncate">${slug || titleText || tid}</span>
    </button>
  {/each}
{/snippet}

{#each widgets as entry (entry.index)}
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
      actionState={w.action_state}
      {nowMs}
      onAction={triggerWidgetAction}
      {onCallMCPTool}
    />
  {:else if kind === 'a2ui' && dataObj}
    <ChatA2UISurface
      surfaceData={dataObj}
      title={String(w.title || '')}
      actionState={w.action_state}
      {nowMs}
      onAction={(prompt, meta) => forwardWidgetAction(entry.index, prompt, meta)}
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
          class={`btn btn-sm ${ACTION_BTN_CLS}`}
          disabled={busy}
          onclick={() => void triggerFrontierRetry(entry.index, retryPrompt, false)}
        >
          Retry with {shortName}
        </button>
        <button
          type="button"
          class={`btn btn-sm btn-primary ${ACTION_BTN_CLS}`}
          disabled={busy}
          onclick={() => void triggerFrontierRetry(entry.index, retryPrompt, true)}
        >
          Retry + unlock topic
        </button>
      </div>
    </div>
  {:else if kind === 'topic_split' && dataObj && isJsonArray(dataObj.parts) && dataObj.parts.length > 0}
    {@const parts = dataObj.parts.filter((p): p is JsonObject => isJsonObject(p) && Boolean(p.topic_id))}
    <div class={TOPIC_ROW_CLS}>
      <span class="text-text-soft group-data-[role=user]/msg:text-bubble-user-muted">Split into:</span>
      {@render topicChips(parts)}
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
    <div class={TOPIC_ROW_CLS}>
      <span class="text-text-soft group-data-[role=user]/msg:text-bubble-user-muted">Context:</span>
      {@render topicChips(refs)}
    </div>
  {:else if kind === 'topic_merge' && dataObj && isJsonArray(dataObj.sources) && dataObj.sources.length > 0}
    {@const sources = dataObj.sources.filter((s): s is JsonObject => isJsonObject(s))}
    <div class={TOPIC_ROW_CLS}>
      <span class="text-text-soft group-data-[role=user]/msg:text-bubble-user-muted">
        Merged {sources.length} topic{sources.length === 1 ? '' : 's'}:
      </span>
      {#each sources as src}
        {@const slug = getStringProp(src, 'slug')}
        {@const ch = getStringProp(src, 'channel_id')}
        {@const titleText = getStringProp(src, 'title')}
        <span class="inline-flex items-center gap-1 px-2 py-[1px] rounded-full border border-border bg-surface text-text-muted font-mono text-[11px]">
          {#if ch}<span>#{ch}/</span>{/if}${slug || titleText}
        </span>
      {/each}
    </div>
  {:else if kind === 'mcp_oauth' && dataObj}
    <ChatMCPOAuthCard
      data={decodeMCPOAuthData(dataObj)}
      onSendPrompt={triggerWidgetAction}
    />
  {:else if kind === 'triage_briefing' && dataObj}
    <ChatTriageBriefingCard
      title={w.title}
      data={dataObj}
      messageId={message.id}
      {onFocusTopic}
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
          <div class={WIDGET_EMPTY_CLS}>No content</div>
        {:else}
          <ChatMarkdown content={md} />
        {/if}
      {:else if kind === 'choices' && dataObj && isJsonArray(dataObj.choices)}
        {@const choiceView = resolveEffectiveWidgetActionState(w.action_state, nowMs)}
        {@const hideDismiss = choiceView.status === 'resolved'}
        {#if dataObj.choices.length === 0 && !(canDismissTopic && !hideDismiss)}
          <div class={WIDGET_EMPTY_CLS}>No options available</div>
        {:else}
          <div class="flex flex-col gap-1.5">
            <div class="flex flex-wrap items-center gap-[6px]">
              {#each dataObj.choices as choice, choiceIdx}
                {@const choiceObj = isJsonObject(choice) ? choice : null}
                {@const label = isString(choice) ? choice : choiceObj ? getStringProp(choiceObj, 'label') || getStringProp(choiceObj, 'value') || 'Option' : 'Option'}
                {@const val = isString(choice) ? choice : choiceObj ? getStringProp(choiceObj, 'value') || getStringProp(choiceObj, 'label') || label : label}
                {@const showVal = Boolean(choiceObj) && val !== label}
                {@const isSelected = isWidgetActionChoiceSelected(choiceView, choiceIdx, label)}
                <button
                  type="button"
                  disabled={!choiceView.interactive}
                  class={`btn btn-sm ${isSelected ? 'btn-primary' : ''} ${ACTION_BTN_CLS} max-[480px]:flex-1`}
                  title={choiceView.detailText || (showVal ? val : undefined)}
                  onclick={() =>
                    forwardWidgetAction(entry.index, val, {
                      label,
                      choice_index: choiceIdx,
                    })}
                >
                  {isSelected ? `✓ ${label}` : label}
                </button>
              {/each}
              {#if canDismissTopic && message.topic_id && !hideDismiss}
                <button
                  type="button"
                  class={`btn btn-sm btn-ghost ml-auto max-[480px]:ml-0 text-text-muted ${ACTION_BTN_CLS} max-[480px]:flex-1`}
                  title="Mark this item done and clear it from attention and briefing"
                  onclick={() => void onPatchTopic?.(message.topic_id || '', { status: 'done' })}
                >
                  ✓ Dismiss
                </button>
              {/if}
            </div>
            {#if !choiceView.interactive && choiceView.badgeText}
              <div class="flex items-center gap-1.5 text-[11px] text-text-muted">
                <Badge text={choiceView.badgeText} variant={choiceView.badgeVariant} />
                {#if choiceView.detailText}
                  <span>{choiceView.detailText}</span>
                {/if}
              </div>
            {/if}
          </div>
        {/if}
      {:else if kind === 'key_value' && dataObj}
        {@const entries = Object.entries(dataObj)}
        {#if entries.length === 0}
          <div class={WIDGET_EMPTY_CLS}>No details</div>
        {:else}
          <KeyValueList
            items={entries.map(([k, v]) => ({
              label: k,
              value: isString(v) ? v : JSON.stringify(v),
            }))}
          />
        {/if}
      {:else if kind === 'agents' && dataObj && isJsonArray(dataObj.agents)}
        {@const agents = dataObj.agents.filter((a): a is JsonObject => isJsonObject(a))}
        {#if agents.length === 0}
          <div class={WIDGET_EMPTY_CLS}>No active agents</div>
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
          <div class={WIDGET_EMPTY_CLS}>No agenda items</div>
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
          <div class={WIDGET_EMPTY_CLS}>No files attached</div>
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
                    class={`btn btn-sm ${ACTION_BTN_CLS} max-[640px]:w-full max-[640px]:justify-center`}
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
            class={`${optedIn ? 'btn btn-sm' : 'btn btn-sm btn-primary'} ${ACTION_BTN_CLS} max-[480px]:flex-1`}
            onclick={() => onOpenLocationModal?.(followUp)}
          >
            {optedIn ? '📍 Location Enabled (Manage)' : '📍 Enable Approximate Location'}
          </button>
          {#if optedIn && followUp}
            <button
              type="button"
              class={`btn btn-sm btn-primary ${ACTION_BTN_CLS} max-[480px]:flex-1`}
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
{#if widgetActionNotice}
  <div class="mt-2 px-3 py-2 rounded-[10px] border border-danger/40 bg-danger/10 text-xs text-text">
    {widgetActionNotice}
  </div>
{/if}
{#if pendingWidgetConfirm}
  <section
    class="mt-2 px-3 py-2 rounded-[10px] border border-border-subtle bg-surface-alt flex flex-col gap-2"
    aria-label="Confirm widget slash command"
  >
    <div class="text-xs text-text-soft">Confirm widget command before sending:</div>
    <pre class="m-0 font-mono text-xs whitespace-pre-wrap wrap-anywhere break-words max-h-[180px] overflow-auto bg-code-bg border border-border rounded-[6px] px-2.5 py-1.5 text-text">{pendingWidgetConfirm.prompt}</pre>
    <div class="flex items-center gap-2">
      <button type="button" class="btn btn-sm btn-primary" onclick={confirmPendingWidgetAction}>Send</button>
      <button type="button" class="btn btn-sm" onclick={() => { pendingWidgetConfirm = null; }}>Cancel</button>
    </div>
  </section>
{/if}
