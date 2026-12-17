import { type JsonObject, readErrorMessage } from '../decode';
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
  onClearTopicFocus?: () => Promise<void> | void;
  onToast: (msg: string, level: 'ok' | 'info' | 'warn' | 'error') => void;
}

async function dispatchLocalFastPath(fp: ComposerFastPathHint, ctx: FastPathDispatchHooks) {
  if (fp.kind === 'slash_new') {
    if (ctx.isComposer) {
      ctx.clearComposerAfterSend();
    }

    await ctx.onClearTopicFocus?.();

    return true;
  }

  if (fp.kind.startsWith('slash_') && fp.slash_command) {
    return ctx.tryHandleSlashCommand(fp.slash_command, ctx.isComposer, ctx.replyTarget);
  }

  if (fp.kind === 'cancel_run') {
    if (ctx.isComposer) {
      ctx.clearComposerAfterSend();
    }

    await ctx.onCancelRun?.();

    return true;
  }

  if (fp.kind === 'open_schedules') {
    if (ctx.isComposer) {
      ctx.clearComposerAfterSend();
    }

    ctx.onOpenSchedules?.();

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

  if (fp.kind !== 'spawn_session' && fp.kind !== 'follow_up_peer') {
    return false;
  }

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
    if (ctx.isComposer) {
      ctx.clearComposerAfterSend();
    }

    if (res.summary) {
      ctx.onToast(res.summary, 'ok');
    }

    await ctx.onLoadChannelData({ forceScrollBottom: true });

    return true;
  }

  if (res.fallback === 'modal') {
    await ctx.onOpenSpawnModal?.(ctx.clearComposerAfterSend, res.modal_prefill);

    return true;
  }

  return false;
}
