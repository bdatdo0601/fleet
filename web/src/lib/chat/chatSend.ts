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
import { appStore } from '../stores/app.svelte';
import type { ChatMessage } from '../types';
import type { ChatViewState } from './chatActions';
import type { ChatRuntimeMaps } from './chatHelpers';
import { isSlashRevoke, parseSlashGrant } from './composer';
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
import { buildClientContextPayload, loadLocationOptIn, type RawClientLocation } from './location';
import { maxRecentServerID, upsertLoadedMessage } from './messageSync';
import { executeTopicSlashCommand } from './topicSlash';
import type { TopicRecord } from './topics';
import type { WidgetActionSelection } from './widgetActionState';

interface ChatSendHooks {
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

export async function retryFrontierAction(
  activeChannel: string,
  replaceMsgID: number | undefined,
  prompt: string,
  grantTopic: boolean
) {
  if (!prompt) {
    return;
  }

  try {
    const ch = encodeURIComponent(activeChannel);
    await api('POST', `/v1/assistant/channels/${ch}/retry-frontier`, {
      replace_message_id: isNumber(replaceMsgID) ? replaceMsgID : 0,
      prompt,
      grant_topic: grantTopic,
    });
  } catch (err) {
    appStore.toast(readErrorMessage(err, 'Failed retry'), 'error');
  }
}

export async function callWidgetMCPToolAction(
  activeChannel: string,
  meta: { channelID?: string; msgID?: number; widgetIndex?: number },
  toolName: string,
  toolArgs: JsonObject
) {
  const resp = await api<{ result?: JsonValue }>('POST', '/v1/assistant/widget/mcp-call', {
    channel_id: meta.channelID || activeChannel,
    message_id: meta.msgID || 0,
    widget_index: meta.widgetIndex || 0,
    tool_name: toolName,
    arguments: toJsonValue(toolArgs) ?? {},
  });

  return resp.result;
}

export function createChatSendController(
  s: ChatViewState,
  maps: ChatRuntimeMaps,
  hooks: ChatSendHooks
) {
  let optimisticSeq = 0;

  const resolveClientContextForSend = async (
    baseContext: JsonValue | undefined,
    needsLocation: boolean
  ) => {
    let ctx: JsonValue | null = baseContext ?? null;

    if (needsLocation && hooks.hasComposer()) {
      const timezone = globalThis.Intl.DateTimeFormat().resolvedOptions().timeZone || '';

      try {
        const cached = await hooks.acquireQuickLocation();
        const precision = s.cfgView.location?.precision || 'coarse';
        ctx = toJsonValue(
          buildClientContextPayload({ optIn: loadLocationOptIn(), cached, precision, timezone })
        );
      } catch {
        ctx = toJsonValue(buildClientContextPayload({ optIn: false, timezone }));
      }
    }

    const embed = hooks.getEmbedContext?.();

    if (!embed) {
      return ctx;
    }

    const embedVal = toJsonValue(embed);

    return ctx && isJsonObject(ctx)
      ? ({ ...ctx, embed: embedVal } satisfies JsonObject)
      : ({ embed: embedVal } satisfies JsonObject);
  };

  const handleSendFailure = (
    optMsg: ChatMessage,
    msgPayload: JsonObject,
    isWidgetAction: boolean,
    isConflict: boolean,
    errMsg: string
  ) => {
    const cid = optMsg._clientID;

    if (isWidgetAction && isConflict) {
      if (cid) {
        maps.retryInfoByClientID.delete(cid);
      }

      s.optimisticMsgs = s.optimisticMsgs.filter((m) => m._clientID !== cid);
      hooks.onToast(errMsg, 'warn');
      void hooks.onLoadChannelData({ skipScroll: true });

      return;
    }

    if (cid) {
      const prev = maps.retryInfoByClientID.get(cid);
      maps.retryInfoByClientID.set(cid, {
        payload: msgPayload,
        model: prev?.model || s.selectedModel,
        fileIDs: prev?.fileIDs || [],
      });
    }

    s.optimisticMsgs = s.optimisticMsgs.map((m) =>
      m._clientID === cid ? { ...m, _sendState: 'failed', _sendError: errMsg } : m
    );
    hooks.onToast(errMsg, 'error');
  };

  const commitSendResponse = async (
    optMsg: ChatMessage,
    res: { message?: ChatMessage; event_seq?: number },
    isStale: () => boolean
  ) => {
    const clientID = optMsg._clientID || '';
    maps.retryInfoByClientID.delete(clientID);
    s.optimisticMsgs = s.optimisticMsgs.filter((m) => m._clientID !== clientID);

    if (res.message && isNumber(res.message.id) && res.message.id > 0) {
      upsertLoadedMessage(s, maps, res.message, isNumber(res.event_seq) ? res.event_seq : 0);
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
        await commitSendResponse(optMsg, res, isStale);
      }
    } catch (err) {
      if ((err instanceof Error && err.name === 'AbortError') || isStale()) {
        return;
      }

      handleSendFailure(
        optMsg,
        msgPayload,
        isWidgetAction,
        err instanceof ApiError && err.status === 409,
        readErrorMessage(err, 'Failed to send')
      );
    }
  };

  const tryHandleGrantSlash = async (text: string, isComposer: boolean, replyTopicId: string) => {
    const grantCmd = parseSlashGrant(text);

    if (!(grantCmd || isSlashRevoke(text))) {
      return false;
    }

    if (isComposer) {
      hooks.clearComposerReplyAndInput();
    }

    const tid = s.focusedTopicID || replyTopicId || '';
    const url = `/v1/assistant/channels/${encodeURIComponent(s.activeChannel)}/auth-grant`;
    const deleteUrl = tid ? `${url}?topic_id=${encodeURIComponent(tid)}` : url;
    const fallback = grantCmd ? 'Failed to activate grant' : 'Failed to revoke grant';

    try {
      if (grantCmd) {
        await api('POST', url, {
          topic_id: tid,
          domain: 'vault',
          mode: grantCmd.mode,
          purpose: grantCmd.purpose || 'manual slash grant',
        });
        hooks.onToast(`Domain authorization granted (vault · ${grantCmd.mode})`, 'ok');
      } else {
        await api('DELETE', deleteUrl);
        hooks.onToast('Domain authorization grant revoked', 'info');
      }

      await hooks.onLoadChannelData();
    } catch (err) {
      hooks.onToast(readErrorMessage(err, fallback), 'error');
    }

    return true;
  };

  const tryHandleSlashCommand = async (
    text: string,
    isComposer: boolean,
    prevReply: ComposerReplyTarget | null
  ) => {
    const activeTopic =
      hooks.getTopicByID().get(s.focusedTopicID || prevReply?.topicId || '') || null;

    const handled = await executeTopicSlashCommand(text, {
      allTopics: s.allTopics,
      channelTopics: s.channelTopics,
      activeTopic,
      clearInput: () => {
        if (isComposer) {
          hooks.clearComposerReplyAndInput();
        }
      },
      onMerge: (sourceIDs, targetID) =>
        hooks.onMergeTopicsBatch
          ? hooks.onMergeTopicsBatch(sourceIDs, targetID)
          : hooks.onMergeTopics(sourceIDs[0], targetID),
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

    return handled || tryHandleGrantSlash(text, isComposer, prevReply?.topicId || '');
  };

  const applyPayloadExtras = (
    payload: JsonObject,
    composerDraft: ComposerDraftState | null,
    widgetAction?: WidgetActionSelection
  ) => {
    const widgetPayload = buildWidgetActionPayload(widgetAction);

    if (widgetPayload) {
      payload.widget_action = widgetPayload;
    }

    if (composerDraft?.sandboxMode && composerDraft.sandboxMode !== 'auto') {
      payload.sandbox_mode = composerDraft.sandboxMode;
    }

    if (composerDraft?.deliveryMode === 'steer') {
      payload.delivery_mode = 'steer';
    }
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
      _afterMaxServerID: maxRecentServerID(s.lastLoadedMsgs, maps.recentMessageUpserts),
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

    applyPayloadExtras(payload, composerDraft, widgetAction);
    applyAssistToPayload(payload, optMsg, composerDraft?.assist);

    return { optMsg, payload };
  };

  const buildFastPathHooks = (
    isComposer: boolean,
    text: string,
    replyTarget: ComposerReplyTarget | null,
    draft: ComposerDraftState | null
  ) => {
    const channel = s.activeChannel;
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

  const tryHandlePreSendShortcut = async (
    draft: ComposerDraftState | null,
    isComposer: boolean,
    text: string,
    widgetAction?: WidgetActionSelection,
    widgetOrigin?: boolean
  ) => {
    if (!isComposer || widgetAction || widgetOrigin) {
      return false;
    }

    const replyTarget = draft?.replyTarget ?? null;

    if (await tryHandleSlashCommand(text, true, replyTarget)) {
      return true;
    }

    const autoFp = draft?.assist?.fastPath;

    return Boolean(
      autoFp?.auto_execute &&
        (await dispatchComposerFastPath(autoFp, buildFastPathHooks(true, text, replyTarget, draft)))
    );
  };

  const sendChatDraft = async (
    draft: ComposerDraftState | null,
    overrideText?: string,
    widgetAction?: WidgetActionSelection,
    opts?: { widgetOrigin?: boolean }
  ) => {
    const isComposer = draft !== null && overrideText === undefined;
    const composerDraft = isComposer ? draft : null;
    const text = (composerDraft ? composerDraft.rawText : (overrideText ?? '')).trim();

    if (!(text || composerDraft?.pendingFiles.length)) {
      return;
    }

    if (draft?.assist?.cancelBeforeSend) {
      await hooks.onCancelRun?.();
    }

    if (await tryHandlePreSendShortcut(draft, isComposer, text, widgetAction, opts?.widgetOrigin)) {
      return;
    }

    if (isComposer) {
      hooks.clearComposerAfterSend();
    }

    const { optMsg, payload } = buildOptimisticMsgAndPayload(text, draft, isComposer, widgetAction);
    s.optimisticMsgs = [...s.optimisticMsgs, optMsg];
    await hooks.onTick();
    hooks.onScrollToBottom();
    await dispatchOptimisticSend(optMsg, payload, true, Boolean(widgetAction));
  };

  const sendWithoutFastPath = (draft: ComposerDraftState) =>
    sendChatDraft({
      ...draft,
      assist: draft.assist ? { ...draft.assist, fastPath: undefined } : undefined,
    });

  const runComposerFastPath = async (draft: ComposerDraftState, fp: ComposerFastPathHint) => {
    const text = draft.rawText.trim();

    if (!(text || draft.pendingFiles.length > 0)) {
      return;
    }

    const handled = await dispatchComposerFastPath(
      fp,
      buildFastPathHooks(true, text, draft.replyTarget, draft)
    );

    if (!handled) {
      await sendWithoutFastPath(draft);
    }
  };

  const submitComposerActionForm = async (
    popover: ComposerActionPopoverState,
    submittedData: JsonObject
  ) => {
    const res = await dispatchComposerActionFormSubmit(
      popover,
      submittedData,
      buildFastPathHooks(true, popover.draft.rawText, popover.draft.replyTarget, popover.draft)
    );

    if (res.fallbackToChat) {
      await sendWithoutFastPath(popover.draft);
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
      _afterMaxServerID: maxRecentServerID(s.lastLoadedMsgs, maps.recentMessageUpserts),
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

  return {
    sendChatDraft,
    runComposerFastPath,
    submitComposerActionForm,
    retryOptimisticMessage,
    removeOptimisticMessage: (clientId: string) => {
      maps.retryInfoByClientID.delete(clientId);
      s.optimisticMsgs = s.optimisticMsgs.filter((m) => m._clientID !== clientId);
    },
  };
}
