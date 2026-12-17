import { type JsonObject, readErrorMessage } from '../decode';
import {
  actionPopoverFromExecuteResponse,
  type ComposerActionExecuteResponse,
  type ComposerActionPopoverState,
  executeComposerAction,
  slotArgsFromFastPath,
} from './composerActionTypes';
import {
  type ComposerFastPathHint,
  type ComposerFastPathResult,
  type ComposerSpawnPrefill,
  executeComposerFastPath,
} from './composerAssistTypes';
import type { ComposerDraftState, ComposerReplyTarget } from './composerMedia';
import type { WidgetActionSelection } from './widgetActionState';

export function buildWidgetActionPayload(widgetAction?: WidgetActionSelection) {
  if (!widgetAction || widgetAction.message_id <= 0) {
    return null;
  }

  const actionMeta: JsonObject = {
    message_id: widgetAction.message_id,
    widget_index: widgetAction.widget_index,
  };

  if (widgetAction.label) {
    actionMeta.label = widgetAction.label;
  }

  if (widgetAction.button_id) {
    actionMeta.button_id = widgetAction.button_id;
  }

  if (widgetAction.choice_index !== undefined) {
    actionMeta.choice_index = widgetAction.choice_index;
  }

  return actionMeta;
}

export interface FastPathDispatchHooks {
  isStale?: () => boolean;
  channel: string;
  focusedTopicId: string;
  isComposer: boolean;
  text: string;
  replyTarget: ComposerReplyTarget | null;
  draft: ComposerDraftState | null;
  timezone?: string;
  clearComposerAfterSend: () => void;
  tryHandleSlashCommand: (
    text: string,
    isComposer: boolean,
    replyTarget: ComposerReplyTarget | null
  ) => Promise<boolean>;
  onLoadChannelData: (opts?: {
    skipScroll?: boolean;
    forceScrollBottom?: boolean;
  }) => Promise<void>;
  onCancelRun?: () => Promise<void> | void;
  onOpenSchedules?: () => void;
  onOpenSpawnModal?: (
    onSpawned: () => void,
    prefill?: ComposerSpawnPrefill
  ) => Promise<void> | void;
  onOpenActionPopover?: (
    res: ComposerActionExecuteResponse,
    draft: ComposerDraftState,
    fp?: ComposerFastPathHint
  ) => void;
  onClearTopicFocus?: () => Promise<void> | void;
  onToast: (msg: string, level: 'ok' | 'info' | 'warn' | 'error') => void;
}

export interface ActionFormDispatchResult {
  close: boolean;
  updatedPopover?: ComposerActionPopoverState;
  fallbackToChat?: boolean;
}

async function dispatchClientCommand(
  cmd: string,
  fp: ComposerFastPathHint | null,
  ctx: FastPathDispatchHooks
) {
  if (cmd === 'slash_new') {
    if (ctx.isComposer) {
      ctx.clearComposerAfterSend();
    }

    await ctx.onClearTopicFocus?.();

    return true;
  }

  if (cmd === 'cancel_run') {
    if (ctx.isComposer) {
      ctx.clearComposerAfterSend();
    }

    await ctx.onCancelRun?.();

    return true;
  }

  if (cmd === 'open_schedules') {
    if (ctx.isComposer) {
      ctx.clearComposerAfterSend();
    }

    ctx.onOpenSchedules?.();

    return true;
  }

  const slashText = cmd.startsWith('/') ? cmd : fp?.slash_command || '';

  return slashText ? ctx.tryHandleSlashCommand(slashText, ctx.isComposer, ctx.replyTarget) : false;
}

function dispatchLocalFastPath(fp: ComposerFastPathHint, ctx: FastPathDispatchHooks) {
  if (fp.target_kind && fp.target_kind !== 'client') {
    return Promise.resolve(false);
  }

  if (fp.kind === 'slash_new') {
    return dispatchClientCommand('slash_new', fp, ctx);
  }

  if (fp.kind.startsWith('slash_') && fp.slash_command) {
    return dispatchClientCommand(fp.slash_command, fp, ctx);
  }

  if (fp.kind === 'cancel_run' || fp.kind === 'open_schedules') {
    return dispatchClientCommand(fp.kind, fp, ctx);
  }

  return Promise.resolve(false);
}

function buildFallbackDraft(ctx: FastPathDispatchHooks) {
  return (ctx.draft ?? {
    rawText: ctx.text,
    pendingFiles: [],
    replyTarget: ctx.replyTarget,
    sandboxMode: 'auto',
  }) satisfies ComposerDraftState;
}

async function finishExecutedAction(
  summary: string | undefined,
  toastOnly: boolean,
  ctx: FastPathDispatchHooks
) {
  if (ctx.isComposer) {
    ctx.clearComposerAfterSend();
  }

  if (summary) {
    ctx.onToast(summary, 'ok');
  }

  await ctx.onLoadChannelData({ forceScrollBottom: !toastOnly });
}

async function handleExecuteActionResponse(
  res: ComposerActionExecuteResponse,
  fp: ComposerFastPathHint,
  ctx: FastPathDispatchHooks
) {
  if (ctx.isStale?.()) {
    return true;
  }

  if (res.status === 'executed' && res.handled) {
    await finishExecutedAction(res.summary, Boolean(res.toast_only), ctx);

    return true;
  }

  if (res.status === 'needs_input' || res.status === 'needs_confirm') {
    ctx.onOpenActionPopover?.(res, buildFallbackDraft(ctx), fp);

    return true;
  }

  if (res.status === 'client_action') {
    return dispatchClientCommand(res.client_command || fp.slash_command || fp.kind, fp, ctx);
  }

  if (res.fallback === 'modal' && res.modal_prefill) {
    await ctx.onOpenSpawnModal?.(ctx.clearComposerAfterSend, res.modal_prefill);

    return true;
  }

  return false;
}

export async function dispatchComposerFastPath(
  fp: ComposerFastPathHint,
  ctx: FastPathDispatchHooks
) {
  if (await dispatchLocalFastPath(fp, ctx)) {
    return true;
  }

  if (!fp.action_id && (fp.kind === 'spawn_session' || fp.kind === 'follow_up_peer')) {
    return dispatchLegacyServerFastPath(fp, ctx);
  }

  try {
    const res = await executeComposerAction({
      action_id: fp.action_id || fp.kind,
      channel: ctx.channel,
      topic_id: ctx.focusedTopicId || ctx.replyTarget?.topicId || ctx.draft?.assist?.topicId || '',
      focused_topic_id: ctx.focusedTopicId,
      force_new_topic: Boolean(ctx.draft?.assist?.forceNewTopic),
      content: ctx.text,
      args: slotArgsFromFastPath(fp),
      timezone: ctx.timezone,
    });

    return await handleExecuteActionResponse(res, fp, ctx);
  } catch (err) {
    if (ctx.isStale?.()) {
      return true;
    }

    ctx.onToast(readErrorMessage(err, 'Fast-path failed; sending to chat'), 'warn');

    return false;
  }
}

async function dispatchLegacyServerFastPath(fp: ComposerFastPathHint, ctx: FastPathDispatchHooks) {
  let res: ComposerFastPathResult;

  try {
    res = await executeComposerFastPath({
      channel: ctx.channel,
      topicId: ctx.focusedTopicId || ctx.replyTarget?.topicId || ctx.draft?.assist?.topicId || '',
      forceNewTopic: Boolean(ctx.draft?.assist?.forceNewTopic),
      content: ctx.text,
      kind: fp.kind,
      device: fp.device,
      harness: fp.harness,
      repoPath: fp.repo_path,
      peerSessionId: fp.peer_session_id,
    });
  } catch (err) {
    if (ctx.isStale?.()) {
      return true;
    }

    ctx.onToast(readErrorMessage(err, 'Fast-path failed; sending to chat'), 'warn');

    return false;
  }

  if (ctx.isStale?.()) {
    return true;
  }

  if (res.handled) {
    await finishExecutedAction(res.summary, false, ctx);

    return true;
  }

  if (res.fallback === 'modal') {
    await ctx.onOpenSpawnModal?.(ctx.clearComposerAfterSend, res.modal_prefill);

    return true;
  }

  return false;
}

async function handleFormExecuteOutcome(
  res: ComposerActionExecuteResponse,
  popover: ComposerActionPopoverState,
  ctx: FastPathDispatchHooks
) {
  if (ctx.isStale?.()) {
    return { close: true } satisfies ActionFormDispatchResult;
  }

  if (res.status === 'executed' && res.handled) {
    await finishExecutedAction(res.summary, Boolean(res.toast_only), ctx);

    return { close: true } satisfies ActionFormDispatchResult;
  }

  if (res.status === 'needs_input' || res.status === 'needs_confirm') {
    const updatedPopover = actionPopoverFromExecuteResponse(res, popover.draft, popover.fastPath);

    return {
      close: !updatedPopover,
      updatedPopover: updatedPopover ?? undefined,
    } satisfies ActionFormDispatchResult;
  }

  if (res.status === 'client_action') {
    await dispatchClientCommand(
      res.client_command || popover.fastPath?.slash_command || popover.actionId,
      popover.fastPath ?? null,
      ctx
    );

    return { close: true } satisfies ActionFormDispatchResult;
  }

  if (res.fallback === 'modal' && res.modal_prefill) {
    await ctx.onOpenSpawnModal?.(ctx.clearComposerAfterSend, res.modal_prefill);

    return { close: true } satisfies ActionFormDispatchResult;
  }

  return { close: true, fallbackToChat: true } satisfies ActionFormDispatchResult;
}

export async function dispatchComposerActionFormSubmit(
  popover: ComposerActionPopoverState,
  submittedData: JsonObject,
  ctx: FastPathDispatchHooks
) {
  const res = await executeComposerAction({
    action_id: popover.actionId,
    channel: ctx.channel,
    topic_id: ctx.focusedTopicId || ctx.replyTarget?.topicId || popover.draft.assist?.topicId || '',
    focused_topic_id: ctx.focusedTopicId,
    force_new_topic: Boolean(popover.draft.assist?.forceNewTopic),
    content: popover.draft.rawText,
    args: { ...popover.args, ...submittedData },
    skip_extract: true,
    confirmed: true,
    timezone: ctx.timezone,
  });

  return handleFormExecuteOutcome(res, popover, ctx);
}
