import { ApiError, api } from '../api';
import {
  isJsonObject,
  isNumber,
  type JsonObject,
  type JsonValue,
  readErrorMessage,
  toJsonValue,
} from '../decode';
import { reconcileKeyedArray, reconcileValue } from '../reconcile';
import { appStore } from '../stores/app.svelte';
import type { ChatMessage } from '../types';
import type { ChatViewState } from './chatActions';
import { type ChatRuntimeMaps, decodeChannelList, trimApprovalSet } from './chatHelpers';
import { isSlashRevoke, parseSlashGrant } from './composer';
import type { ComposerDraftState, ComposerReplyTarget } from './composerMedia';
import type { EmbedContextPayload } from './embedContext';
import { buildClientContextPayload, loadLocationOptIn, type RawClientLocation } from './location';
import {
  type ConfirmedMessageEntry,
  createChatStreamController,
  type SSEEventPayload,
} from './stream';
import { executeTopicSlashCommand } from './topicSlash';
import type { TopicRecord } from './topics';
import type { WidgetActionSelection } from './widgetActionState';

export interface ChatSendHooks {
  getTopicByID: () => ReadonlyMap<string, TopicRecord>;
  clearComposerAfterSend: () => void;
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
  onToast: (msg: string, level: 'ok' | 'info' | 'warn' | 'error') => void;
  getEmbedContext?: () => EmbedContextPayload | null;
}

export function maxLoadedServerID(
  lastLoadedMsgs: readonly ChatMessage[],
  confirmedSentMsgs: ReadonlyMap<number, ConfirmedMessageEntry>
) {
  let maxID = 0;

  for (const m of lastLoadedMsgs) {
    if (isNumber(m.id) && m.id > maxID) {
      maxID = m.id;
    }
  }

  for (const cid of confirmedSentMsgs.keys()) {
    if (cid > maxID) {
      maxID = cid;
    }
  }

  return maxID;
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

  const dispatchOptimisticSend = async (
    optMsg: ChatMessage,
    msgPayloadBase: JsonObject,
    needsLocation: boolean,
    isWidgetAction = false
  ) => {
    const clientContext = await resolveClientContextForSend(
      msgPayloadBase.client_context,
      needsLocation
    );

    const msgPayload: JsonObject = { ...msgPayloadBase };

    if (clientContext) {
      msgPayload.client_context = toJsonValue(clientContext);
    }

    try {
      const res = await api<{ message?: ChatMessage }>(
        'POST',
        '/v1/assistant/messages',
        msgPayload
      );

      const serverMsg = res.message;

      if (serverMsg && isNumber(serverMsg.id) && serverMsg.id > 0) {
        maps.confirmedChatMsgs.set(serverMsg.id, serverMsg);
        maps.confirmedSentMsgs.set(serverMsg.id, {
          msg: serverMsg,
          addedAtLoadSeq: maps.channelLoadSeq,
        });
        maps.retryInfoByClientID.delete(optMsg._clientID || '');
        s.optimisticMsgs = s.optimisticMsgs.filter((m) => m._clientID !== optMsg._clientID);

        await hooks.onTick();
        hooks.onScrollToBottom();

        return;
      }

      maps.retryInfoByClientID.delete(optMsg._clientID || '');
      s.optimisticMsgs = s.optimisticMsgs.filter((m) => m._clientID !== optMsg._clientID);
      await hooks.onLoadChannelData({ forceScrollBottom: true });
    } catch (err) {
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

  const buildWidgetActionPayload = (widgetAction?: WidgetActionSelection) => {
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
  };

  const buildOptimisticMsgAndPayload = (
    text: string,
    draft: ComposerDraftState | null,
    isComposer: boolean,
    widgetAction?: WidgetActionSelection
  ) => {
    const prevFiles = isComposer && draft ? draft.pendingFiles : [];
    const prevReply = isComposer && draft ? draft.replyTarget : null;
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
      _afterMaxServerID: maxLoadedServerID(s.lastLoadedMsgs, maps.confirmedSentMsgs),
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

    const widgetActionPayload = buildWidgetActionPayload(widgetAction);

    if (widgetActionPayload) {
      payload.widget_action = widgetActionPayload;
    }

    if (isComposer && draft && draft.sandboxMode !== 'auto') {
      payload.sandbox_mode = draft.sandboxMode;
    }

    return { optMsg, payload };
  };

  const sendChatDraft = async (
    draft: ComposerDraftState | null,
    overrideText?: string,
    widgetAction?: WidgetActionSelection
  ) => {
    const isComposer = draft !== null && overrideText === undefined;
    const prevFiles = isComposer ? draft.pendingFiles : [];
    const prevReply = isComposer ? draft.replyTarget : null;
    const text = (isComposer ? draft.rawText : overrideText || '').trim();

    if (!text && prevFiles.length === 0) {
      return;
    }

    if (await tryHandleSlashCommand(text, isComposer, prevReply)) {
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

  const retryOptimisticMessage = async (optMsg: ChatMessage) => {
    if (optMsg._sendState === 'pending') {
      return;
    }

    const updated: ChatMessage = {
      ...optMsg,
      _sendState: 'pending',
      _sendError: '',
      _afterMaxServerID: maxLoadedServerID(s.lastLoadedMsgs, maps.confirmedSentMsgs),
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

  return { sendChatDraft, retryOptimisticMessage, removeOptimisticMessage };
}

export function buildChannelStreamController(
  s: ChatViewState,
  maps: ChatRuntimeMaps,
  deps: {
    signal: AbortSignal;
    channel: string;
    initialStreamStatus: string;
    getTopicByID: () => ReadonlyMap<string, TopicRecord>;
    shouldFollow: () => boolean;
    followIfSticky: () => void;
    onTick: () => Promise<void>;
    loadChannelData: () => Promise<void>;
    loadAllTopics: () => Promise<void>;
    onToast: (msg: string, level?: 'ok' | 'info' | 'warn' | 'error') => void;
    onSessionsSSE: (type: string, payload: SSEEventPayload) => void;
    onSchedulesSSE: (type: string) => void;
    onDismissPendingApproval: (id: string) => boolean;
  }
) {
  return createChatStreamController({
    signal: deps.signal,
    activeChannel: deps.channel,
    isEventsFeed: deps.channel === 'events',
    initialStreamStatus: deps.initialStreamStatus,
    api: (m, p, b, o) => api<JsonObject | null>(m, p, b, { signal: o?.signal ?? undefined }),
    listenWindow: true,
    getFocusedTopicID: () => s.focusedTopicID,
    getTopicByID: deps.getTopicByID,
    isNearBottom: () => deps.shouldFollow(),
    scrollMessagesToBottom: () => {
      void deps.onTick().then(() => deps.followIfSticky());
    },
    loadChannelData: deps.loadChannelData,
    refreshAllTopics: deps.loadAllTopics,
    onChannelsUpdated: (list) => {
      s.channels = reconcileKeyedArray(s.channels, decodeChannelList(list), (c) => c.id);
    },
    onAutoApproveUpdated: (enabled) => {
      if (s.cfgView.auto_approve !== enabled) {
        s.cfgView.auto_approve = enabled;
      }
    },
    onStatusChange: (_s, cls) => {
      s.streamStatus = reconcileValue(s.streamStatus, cls);
    },
    onStreamsChange: (nextStreams, nextQueued) => {
      s.streams = reconcileKeyedArray(s.streams, nextStreams, (st) => st.key);
      s.queuedCount = nextQueued;
    },
    onToast: (msg, level) => deps.onToast(msg, level || 'info'),
    onSessionsSSE: deps.onSessionsSSE,
    onSchedulesSSE: deps.onSchedulesSSE,
    onDismissPendingApproval: deps.onDismissPendingApproval,
    onMessageUpdated: (msgID, widgets) => {
      let patched = false;

      s.lastLoadedMsgs = s.lastLoadedMsgs.map((m) => {
        if (m.id === msgID) {
          patched = true;

          return { ...m, widgets };
        }

        return m;
      });

      const cached = maps.confirmedChatMsgs.get(msgID);

      if (cached) {
        maps.confirmedChatMsgs.set(msgID, { ...cached, widgets });
        patched = true;
      }

      return patched;
    },
    onChannelReset: () => {
      for (const apr of s.pendingApprovals) {
        if (apr.id) {
          maps.decidedApprovalIDs.add(apr.id);
        }
      }

      trimApprovalSet(maps.decidedApprovalIDs);
      maps.inFlightApprovalIDs.clear();
      s.pendingApprovals = [];
      s.optimisticMsgs = [];
      maps.confirmedSentMsgs.clear();
      maps.confirmedChatMsgs.clear();
      maps.retryInfoByClientID.clear();
    },
  });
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
