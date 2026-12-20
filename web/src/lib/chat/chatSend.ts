import { ApiError, api } from '../api';
import {
  getStringProp,
  isJsonObject,
  isNumber,
  type JsonObject,
  type JsonValue,
  readErrorMessage,
  toJsonValue,
} from '../decode';
import { compactTopicNow } from '../memoryV2';
import type { ChatMessage } from '../types';
import type { ChatViewState } from './chatActions';
import type { ChatRuntimeMaps } from './chatHelpers';
import {
  applyDraftPayloadOptions,
  callWidgetMCPToolAction,
  maxLoadedServerID,
  resolveActiveTopicForSlash,
  resolveBaseClientContext,
  retryFrontierAction,
  runGrantSlashCommand,
} from './chatSendHelpers';
import {
  actionPopoverFromExecuteResponse,
  type ComposerActionPopoverState,
} from './composerActionTypes';
import {
  buildWidgetActionPayload,
  dispatchComposerActionFormSubmit,
  dispatchComposerFastPath,
} from './composerAssistFastPath';
import {
  applyAssistToPayload,
  type ComposerFastPathHint,
  type ComposerSpawnPrefill,
} from './composerAssistTypes';
import type { ComposerDraftState, ComposerReplyTarget } from './composerMedia';
import type { EmbedContextPayload } from './embedContext';
import type { RawClientLocation } from './location';
import { upsertLoadedMessage } from './messageSync';
import { executeTopicSlashCommand } from './topicSlash';
import type { TopicRecord } from './topics';
import type { WidgetActionSelection } from './widgetActionState';

export { buildChannelStreamController } from './chatStreamController';

export { callWidgetMCPToolAction, retryFrontierAction };

export interface ChatSendHooks {
  getTopicByID: () => ReadonlyMap<string, TopicRecord>;
  clearComposerAfterSend: (expected?: ComposerDraftState) => void;
  clearComposerReplyAndInput: () => void;
  acquireQuickLocation: () => Promise<RawClientLocation | null>;
  hasComposer: () => boolean;
  onScrollToBottom: () => void;
  onTick: () => Promise<void>;
  onLoadChannelData: (opts?: {
    skipScroll?: boolean;
    forceScrollBottom?: boolean;
  }) => Promise<void>;
  onMergeTopics: (sourceID: string, targetID: string) => Promise<void>;
  onMergeTopicsBatch?: (sourceIDs: string[], targetID: string) => Promise<void>;
  onMoveTopicChannel?: (topic: TopicRecord, targetChannel: string) => Promise<void>;
  onPatchTopicStatus?: (topic: TopicRecord, status: string) => Promise<void>;
  onTidyTopics?: () => Promise<void>;
  onCancelRun?: () => Promise<void> | void;
  onOpenSchedules?: () => void;
  onOpenSpawnModal?: (
    onSpawned: () => void,
    prefill?: ComposerSpawnPrefill
  ) => Promise<void> | void;
  onOpenActionPopover?: (popover: ComposerActionPopoverState) => void;
  onClearTopicFocus?: () => Promise<void> | void;
  onToast: (msg: string, level: 'ok' | 'info' | 'warn' | 'error') => void;
  getEmbedContext?: () => EmbedContextPayload | null;
  getTimezone?: () => string;
}

export function createChatSendController(
  s: ChatViewState,
  maps: ChatRuntimeMaps,
  hooks: ChatSendHooks
) {
  let optimisticSeq = 0;

  const attachEmbedContext = (ctx: JsonValue | null | undefined) => {
    const embed = hooks.getEmbedContext?.();

    if (!embed) {
      return ctx ?? null;
    }

    const baseObj = ctx && isJsonObject(ctx) ? { ...ctx } : {};

    return { ...baseObj, embed: toJsonValue(embed) } satisfies JsonObject;
  };

  const resolveClientContextForSend = async (
    baseContext: JsonValue | undefined,
    needsLocation: boolean
  ) =>
    attachEmbedContext(
      await resolveBaseClientContext({
        baseContext,
        needsLocation,
        hasComposer: hooks.hasComposer(),
        precision: s.cfgView.location?.precision || 'coarse',
        acquireQuickLocation: hooks.acquireQuickLocation,
      })
    );

  const handleSendFailure = (
    optMsg: ChatMessage,
    msgPayload: JsonObject,
    isWidgetAction: boolean,
    isConflict: boolean,
    errMsg: string
  ) => {
    if (isWidgetAction && isConflict) {
      if (optMsg._clientID) {
        maps.retryInfoByClientID.delete(optMsg._clientID);
      }

      s.optimisticMsgs = s.optimisticMsgs.filter((m) => m._clientID !== optMsg._clientID);
      hooks.onToast(errMsg, 'warn');
      void hooks.onLoadChannelData({ skipScroll: true });

      return;
    }

    if (optMsg._clientID) {
      const prevRetry = maps.retryInfoByClientID.get(optMsg._clientID);
      maps.retryInfoByClientID.set(optMsg._clientID, {
        payload: msgPayload,
        model: prevRetry?.model || s.selectedModel,
        fileIDs: prevRetry?.fileIDs || [],
      });
    }

    s.optimisticMsgs = s.optimisticMsgs.map((m) =>
      m._clientID === optMsg._clientID ? { ...m, _sendState: 'failed', _sendError: errMsg } : m
    );
    hooks.onToast(errMsg, 'error');
  };

  const commitServerSendResult = async (
    optMsg: ChatMessage,
    res: { message?: ChatMessage; event_seq?: number },
    isStale: () => boolean
  ) => {
    const clientID = optMsg._clientID || '';
    maps.retryInfoByClientID.delete(clientID);
    s.optimisticMsgs = s.optimisticMsgs.filter((m) => m._clientID !== clientID);
    const serverMsg = res.message;

    if (serverMsg && isNumber(serverMsg.id) && serverMsg.id > 0) {
      upsertLoadedMessage(s, maps, serverMsg, isNumber(res.event_seq) ? res.event_seq : 0);
      await hooks.onTick();

      if (!isStale()) {
        hooks.onScrollToBottom();
      }

      return;
    }

    await hooks.onLoadChannelData({ forceScrollBottom: true });
  };

  const dispatchOptimisticSend = async (
    optMsg: ChatMessage,
    msgPayloadBase: JsonObject,
    needsLocation: boolean,
    isWidgetAction = false
  ) => {
    const routeSignal = maps.routeAbort?.signal;
    const targetChannel = getStringProp(msgPayloadBase, 'channel', s.activeChannel);
    const isStale = () => (routeSignal?.aborted ?? false) || s.activeChannel !== targetChannel;

    const clientContext = await resolveClientContextForSend(
      msgPayloadBase.client_context,
      needsLocation
    );

    if (isStale()) {
      return;
    }

    const msgPayload: JsonObject = clientContext
      ? { ...msgPayloadBase, client_context: toJsonValue(clientContext) }
      : { ...msgPayloadBase };

    try {
      const res = await api<{ message?: ChatMessage; event_seq?: number }>(
        'POST',
        '/v1/assistant/messages',
        msgPayload,
        { signal: routeSignal }
      );

      if (!isStale()) {
        await commitServerSendResult(optMsg, res, isStale);
      }
    } catch (err) {
      if ((err instanceof Error && err.name === 'AbortError') || isStale()) {
        return;
      }

      const errMsg = readErrorMessage(err, 'Failed to send');
      const isConflict = err instanceof ApiError && err.status === 409;
      handleSendFailure(optMsg, msgPayload, isWidgetAction, isConflict, errMsg);
    }
  };

  const tryHandleSlashCommand = async (
    text: string,
    isComposer: boolean,
    prevReply: ComposerReplyTarget | null
  ) => {
    const activeTopic = resolveActiveTopicForSlash(
      hooks.getTopicByID(),
      s.focusedTopicID,
      prevReply?.topicId || ''
    );

    const handledTopicSlash = await executeTopicSlashCommand(text, {
      allTopics: s.allTopics,
      channelTopics: s.channelTopics,
      activeTopic,
      clearInput: () => {
        if (isComposer) {
          hooks.clearComposerReplyAndInput();
        }
      },
      onMerge: async (sourceIDs, targetID) => {
        if (hooks.onMergeTopicsBatch) {
          await hooks.onMergeTopicsBatch(sourceIDs, targetID);
        } else {
          await hooks.onMergeTopics(sourceIDs[0], targetID);
        }
      },
      onMoveChannel: hooks.onMoveTopicChannel,
      onPatchStatus: hooks.onPatchTopicStatus,
      onTidy: hooks.onTidyTopics,
      onCompact: async (top) => {
        try {
          await compactTopicNow(top.id);
          hooks.onToast(`Compacted topic ${top.title || top.slug}`, 'ok');
          await hooks.onLoadChannelData();
        } catch (err) {
          hooks.onToast(err instanceof Error ? err.message : 'Compaction failed', 'error');
        }
      },
      onToast: hooks.onToast,
    });

    if (handledTopicSlash) {
      return true;
    }

    return runGrantSlashCommand({
      text,
      isComposer,
      focusedTopicID: s.focusedTopicID,
      replyTopicId: prevReply?.topicId || '',
      activeChannel: s.activeChannel,
      clearComposerReplyAndInput: hooks.clearComposerReplyAndInput,
      onLoadChannelData: hooks.onLoadChannelData,
      onToast: hooks.onToast,
    });
  };

  const buildOptimisticMsgAndPayload = (
    text: string,
    draft: ComposerDraftState | null,
    isComposer: boolean,
    widgetAction?: WidgetActionSelection
  ) => {
    const composerDraft = isComposer ? draft : null;
    const prevFiles = composerDraft ? composerDraft.pendingFiles : [];
    const prevReply = composerDraft ? composerDraft.replyTarget : null;
    const fileIDs = prevFiles.map((f) => f.id);
    const targetTopicID = s.focusedTopicID || prevReply?.topicId || '';
    const targetReplyToID = prevReply?.msgId || widgetAction?.message_id || 0;
    const clientID = `opt-${++optimisticSeq}-${Date.now()}`;
    const optFiles = prevFiles.map((f) => ({ ...f, url: f.url || `/v1/assistant/files/${f.id}` }));

    maps.retryInfoByClientID.set(clientID, { model: s.selectedModel, fileIDs });

    const optMsg: ChatMessage = {
      _clientID: clientID,
      _sendState: 'pending',
      _sendError: '',
      _afterMaxServerID: maxLoadedServerID(s.lastLoadedMsgs, maps.recentMessageUpserts),
      role: 'user',
      channel_id: s.activeChannel,
      topic_id: targetTopicID,
      reply_to_id: targetReplyToID,
      content: text,
      source: 'web',
      created_at: new Date().toISOString(),
      widgets: optFiles.length > 0 ? [{ kind: 'files', data: { files: optFiles } }] : undefined,
    };

    const payload: JsonObject = {
      channel: s.activeChannel,
      content: text,
      model: s.selectedModel,
      file_ids: fileIDs,
      topic_id: targetTopicID,
      reply_to_id: targetReplyToID,
    };

    applyDraftPayloadOptions(payload, composerDraft, buildWidgetActionPayload(widgetAction));
    applyAssistToPayload(payload, optMsg, composerDraft?.assist);

    return { optMsg, payload };
  };

  const resolveSendOrigin = (
    draft: ComposerDraftState | null,
    overrideText?: string,
    widgetAction?: WidgetActionSelection,
    opts?: { widgetOrigin?: boolean }
  ) => {
    const isComposer = draft !== null && overrideText === undefined;
    const composerDraft = isComposer ? draft : null;
    const rawText = composerDraft ? composerDraft.rawText : overrideText || '';
    const text = rawText.trim();
    const hasFiles = Boolean(composerDraft && composerDraft.pendingFiles.length > 0);
    const isWidgetOrigin = Boolean(widgetAction) || Boolean(opts?.widgetOrigin) || !isComposer;

    return {
      isComposer,
      isWidgetOrigin,
      text,
      hasContent: Boolean(text) || hasFiles,
      replyTarget: composerDraft?.replyTarget ?? null,
    };
  };

  const buildFastPathHooks = (
    channel: string,
    isComposer: boolean,
    text: string,
    replyTarget: ComposerReplyTarget | null,
    draft: ComposerDraftState | null
  ) => {
    const signal = maps.routeAbort?.signal;
    const isStale = () => signal?.aborted || channel !== s.activeChannel;

    return {
      channel,
      isStale,
      focusedTopicId: s.focusedTopicID,
      isComposer,
      text,
      replyTarget,
      draft,
      timezone: hooks.getTimezone?.(),
      clearComposerAfterSend: () => {
        if (!isStale() && draft) {
          hooks.clearComposerAfterSend(draft);
        }
      },
      tryHandleSlashCommand,
      onLoadChannelData: hooks.onLoadChannelData,
      onCancelRun: hooks.onCancelRun,
      onOpenSchedules: hooks.onOpenSchedules,
      onOpenSpawnModal: hooks.onOpenSpawnModal,
      onOpenActionPopover: (res, popDraft, fp) => {
        const popover = actionPopoverFromExecuteResponse(res, popDraft, fp);

        if (popover) {
          hooks.onOpenActionPopover?.(popover);
        }
      },
      onClearTopicFocus: hooks.onClearTopicFocus,
      onToast: hooks.onToast,
    } satisfies Parameters<typeof dispatchComposerFastPath>[1];
  };

  const tryHandleFastPath = (
    meta: ReturnType<typeof resolveSendOrigin>,
    fp: ComposerFastPathHint,
    draft: ComposerDraftState | null
  ) =>
    dispatchComposerFastPath(
      fp,
      buildFastPathHooks(s.activeChannel, meta.isComposer, meta.text, meta.replyTarget, draft)
    );

  const sendChatDraft = async (
    draft: ComposerDraftState | null,
    overrideText?: string,
    widgetAction?: WidgetActionSelection,
    opts?: { widgetOrigin?: boolean }
  ) => {
    const meta = resolveSendOrigin(draft, overrideText, widgetAction, opts);

    if (!meta.hasContent) {
      return;
    }

    if (draft?.assist?.cancelBeforeSend && hooks.onCancelRun) {
      await hooks.onCancelRun();
    }

    if (
      !meta.isWidgetOrigin &&
      (await tryHandleSlashCommand(meta.text, meta.isComposer, meta.replyTarget))
    ) {
      return;
    }

    if (
      !meta.isWidgetOrigin &&
      draft?.assist?.fastPath?.auto_execute &&
      (await tryHandleFastPath(meta, draft.assist.fastPath, draft))
    ) {
      return;
    }

    if (meta.isComposer) {
      hooks.clearComposerAfterSend();
    }

    const { optMsg, payload } = buildOptimisticMsgAndPayload(
      meta.text,
      draft,
      meta.isComposer,
      widgetAction
    );

    s.optimisticMsgs = [...s.optimisticMsgs, optMsg];
    await hooks.onTick();
    hooks.onScrollToBottom();
    await dispatchOptimisticSend(optMsg, payload, true, Boolean(widgetAction));
  };

  const runComposerFastPath = async (draft: ComposerDraftState, fp: ComposerFastPathHint) => {
    const meta = resolveSendOrigin(draft);

    if (!meta.hasContent) {
      return;
    }

    if (await tryHandleFastPath(meta, fp, draft)) {
      return;
    }

    await sendChatDraft({
      ...draft,
      assist: draft.assist ? { ...draft.assist, fastPath: undefined } : undefined,
    });
  };

  const submitComposerActionForm = async (
    popover: ComposerActionPopoverState,
    submittedData: JsonObject
  ) => {
    const res = await dispatchComposerActionFormSubmit(
      popover,
      submittedData,
      buildFastPathHooks(
        s.activeChannel,
        true,
        popover.draft.rawText,
        popover.draft.replyTarget,
        popover.draft
      )
    );

    if (res.fallbackToChat) {
      await sendChatDraft({
        ...popover.draft,
        assist: popover.draft.assist ? { ...popover.draft.assist, fastPath: undefined } : undefined,
      });
    }

    return { close: res.close, updatedPopover: res.updatedPopover };
  };

  const retryOptimisticMessage = async (optMsg: ChatMessage) => {
    if (optMsg._sendState === 'pending') {
      return;
    }

    const updated: ChatMessage = {
      ...optMsg,
      _sendState: 'pending',
      _sendError: '',
      _afterMaxServerID: maxLoadedServerID(s.lastLoadedMsgs, maps.recentMessageUpserts),
    };

    s.optimisticMsgs = s.optimisticMsgs.map((m) =>
      m._clientID === optMsg._clientID ? updated : m
    );
    const retryInfo = optMsg._clientID ? maps.retryInfoByClientID.get(optMsg._clientID) : undefined;

    const payload: JsonObject = retryInfo?.payload || {
      channel: optMsg.channel_id || s.activeChannel,
      content: optMsg.content || '',
      model: retryInfo?.model || s.selectedModel,
      file_ids: retryInfo?.fileIDs || [],
      topic_id: optMsg.topic_id || '',
      reply_to_id: optMsg.reply_to_id || 0,
    };

    await dispatchOptimisticSend(updated, payload, !retryInfo?.payload);
  };

  const removeOptimisticMessage = (clientId: string) => {
    maps.retryInfoByClientID.delete(clientId);
    s.optimisticMsgs = s.optimisticMsgs.filter((m) => m._clientID !== clientId);
  };

  return {
    sendChatDraft,
    runComposerFastPath,
    submitComposerActionForm,
    retryOptimisticMessage,
    removeOptimisticMessage,
  };
}
