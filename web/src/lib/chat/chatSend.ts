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
import { appStore } from '../stores/app.svelte';
import type { ChatMessage } from '../types';
import type { ChatViewState } from './chatActions';
import type { ChatRuntimeMaps } from './chatHelpers';
import { isSlashRevoke, parseSlashGrant } from './composer';
import { buildWidgetActionPayload, dispatchComposerFastPath } from './composerAssistFastPath';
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

export { buildChannelStreamController } from './chatStreamController';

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
  onClearTopicFocus?: () => Promise<void> | void;
  onToast: (msg: string, level: 'ok' | 'info' | 'warn' | 'error') => void;
  getEmbedContext?: () => EmbedContextPayload | null;
}

function applyDraftPayloadOptions(
  payload: JsonObject,
  composerDraft: ComposerDraftState | null,
  widgetActionPayload: JsonObject | null
) {
  if (widgetActionPayload) {
    payload.widget_action = widgetActionPayload;
  }

  if (!composerDraft) {
    return;
  }

  if (composerDraft.sandboxMode !== 'auto') {
    payload.sandbox_mode = composerDraft.sandboxMode;
  }

  if (composerDraft.deliveryMode === 'steer') {
    payload.delivery_mode = 'steer';
  }
}

export function maxLoadedServerID(
  lastLoadedMsgs: readonly ChatMessage[],
  recentUpserts: ReadonlyMap<number, { msg: ChatMessage; seq: number }>
) {
  return maxRecentServerID(lastLoadedMsgs, recentUpserts);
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

    const baseVal = ctx ?? undefined;
    const baseObj = isJsonObject(baseVal) ? { ...baseVal } : {};

    return { ...baseObj, embed: toJsonValue(embed) } satisfies JsonObject;
  };

  const resolveBaseClientContext = async (
    baseContext: JsonValue | undefined,
    needsLocation: boolean
  ) => {
    if (!(needsLocation && hooks.hasComposer())) {
      return baseContext ?? null;
    }

    const tz = globalThis.Intl.DateTimeFormat().resolvedOptions().timeZone || '';

    try {
      const locFix = await hooks.acquireQuickLocation();

      return toJsonValue(
        buildClientContextPayload({
          optIn: loadLocationOptIn(),
          cached: locFix,
          precision: s.cfgView.location?.precision || 'coarse',
          timezone: tz,
        })
      );
    } catch {
      return toJsonValue(buildClientContextPayload({ optIn: false, timezone: tz }));
    }
  };

  const resolveClientContextForSend = async (
    baseContext: JsonValue | undefined,
    needsLocation: boolean
  ) => attachEmbedContext(await resolveBaseClientContext(baseContext, needsLocation));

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

  const executeGrantMutation = async (
    ch: string,
    tid: string,
    grantCmd: ReturnType<typeof parseSlashGrant>
  ) => {
    if (grantCmd) {
      await api('POST', `/v1/assistant/channels/${ch}/auth-grant`, {
        topic_id: tid,
        domain: 'vault',
        mode: grantCmd.mode,
        purpose: grantCmd.purpose || 'manual slash grant',
      });
      hooks.onToast(`Domain authorization granted (vault · ${grantCmd.mode})`, 'ok');

      return;
    }

    const q = tid ? `?topic_id=${encodeURIComponent(tid)}` : '';
    await api('DELETE', `/v1/assistant/channels/${ch}/auth-grant${q}`);
    hooks.onToast('Domain authorization grant revoked', 'info');
  };

  const handleGrantSlash = async (
    text: string,
    isComposer: boolean,
    prevReply: ComposerReplyTarget | null
  ) => {
    const grantCmd = parseSlashGrant(text);
    const revoke = isSlashRevoke(text);

    if (!(grantCmd || revoke)) {
      return false;
    }

    if (isComposer) {
      hooks.clearComposerReplyAndInput();
    }

    const tid = s.focusedTopicID || prevReply?.topicId || '';
    const ch = encodeURIComponent(s.activeChannel);

    try {
      await executeGrantMutation(ch, tid, grantCmd);
      await hooks.onLoadChannelData();
    } catch (err) {
      const fallback = grantCmd ? 'Failed to activate grant' : 'Failed to revoke grant';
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
      onToast: hooks.onToast,
    });

    if (handledTopicSlash) {
      return true;
    }

    return handleGrantSlash(text, isComposer, prevReply);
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

    const optFiles = prevFiles.map((f) => ({
      ...f,
      url: f.url || `/v1/assistant/files/${f.id}`,
    }));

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

  const tryHandleFastPath = (
    meta: ReturnType<typeof resolveSendOrigin>,
    fp: ComposerFastPathHint,
    draft: ComposerDraftState | null
  ) => {
    const channel = s.activeChannel;
    const signal = maps.routeAbort?.signal;
    const isStale = () => signal?.aborted || channel !== s.activeChannel;

    return dispatchComposerFastPath(fp, {
      channel,
      isStale,
      focusedTopicId: s.focusedTopicID,
      isComposer: meta.isComposer,
      text: meta.text,
      replyTarget: meta.replyTarget,
      draft,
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
      onClearTopicFocus: hooks.onClearTopicFocus,
      onToast: hooks.onToast,
    });
  };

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

  return { sendChatDraft, runComposerFastPath, retryOptimisticMessage, removeOptimisticMessage };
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
    await api(
      'POST',
      `/v1/assistant/channels/${encodeURIComponent(activeChannel)}/retry-frontier`,
      {
        replace_message_id: isNumber(replaceMsgID) ? replaceMsgID : 0,
        prompt,
        grant_topic: grantTopic,
      }
    );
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
