import { api } from '../api';
import {
  isNumber,
  type JsonObject,
  type JsonValue,
  readErrorMessage,
  toJsonValue,
} from '../decode';
import { appStore } from '../stores/app.svelte';
import type { ChatMessage } from '../types';
import { isSlashRevoke, parseSlashGrant } from './composer';
import type { ComposerDraftState } from './composerMedia';
import { buildClientContextPayload, loadLocationOptIn, type RawClientLocation } from './location';
import { maxRecentServerID } from './messageSync';
import type { TopicRecord } from './topics';

export function applyDraftPayloadOptions(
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

export async function resolveBaseClientContext(opts: {
  baseContext: JsonValue | undefined;
  needsLocation: boolean;
  hasComposer: boolean;
  precision: string;
  acquireQuickLocation: () => Promise<RawClientLocation | null>;
}) {
  if (!(opts.needsLocation && opts.hasComposer)) {
    return opts.baseContext ?? null;
  }

  const tz = globalThis.Intl.DateTimeFormat().resolvedOptions().timeZone || '';

  try {
    const locFix = await opts.acquireQuickLocation();

    return toJsonValue(
      buildClientContextPayload({
        optIn: loadLocationOptIn(),
        cached: locFix,
        precision: opts.precision || 'coarse',
        timezone: tz,
      })
    );
  } catch {
    return toJsonValue(buildClientContextPayload({ optIn: false, timezone: tz }));
  }
}

export async function runGrantSlashCommand(opts: {
  text: string;
  isComposer: boolean;
  focusedTopicID: string;
  replyTopicId: string;
  activeChannel: string;
  clearComposerReplyAndInput: () => void;
  onLoadChannelData: () => Promise<void>;
  onToast: (msg: string, level: 'ok' | 'info' | 'warn' | 'error') => void;
}) {
  const grantCmd = parseSlashGrant(opts.text);
  const revoke = isSlashRevoke(opts.text);

  if (!(grantCmd || revoke)) {
    return false;
  }

  if (opts.isComposer) {
    opts.clearComposerReplyAndInput();
  }

  const tid = opts.focusedTopicID || opts.replyTopicId || '';
  const ch = encodeURIComponent(opts.activeChannel);

  try {
    if (grantCmd) {
      await api('POST', `/v1/assistant/channels/${ch}/auth-grant`, {
        topic_id: tid,
        domain: 'vault',
        mode: grantCmd.mode,
        purpose: grantCmd.purpose || 'manual slash grant',
      });
      opts.onToast(`Domain authorization granted (vault · ${grantCmd.mode})`, 'ok');
    } else {
      const q = tid ? `?topic_id=${encodeURIComponent(tid)}` : '';
      await api('DELETE', `/v1/assistant/channels/${ch}/auth-grant${q}`);
      opts.onToast('Domain authorization grant revoked', 'info');
    }

    await opts.onLoadChannelData();
  } catch (err) {
    const fallback = grantCmd ? 'Failed to activate grant' : 'Failed to revoke grant';
    opts.onToast(readErrorMessage(err, fallback), 'error');
  }

  return true;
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

export function resolveActiveTopicForSlash(
  topicByID: ReadonlyMap<string, TopicRecord>,
  focusedTopicID: string,
  replyTopicId: string
) {
  return topicByID.get(focusedTopicID || replyTopicId || '') || null;
}
