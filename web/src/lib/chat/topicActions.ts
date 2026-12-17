import { api, syncWebPresence } from '../api';
import { type JsonObject, readErrorMessage } from '../decode';
import { appStore } from '../stores/app.svelte';
import { type ChatActionCallbacks, type ChatViewState, saveTopicStorage } from './chatActions';
import type { TopicRecord } from './topics';

export interface TopicLifecycleReport {
  trigger: string;
  reconciled: number;
  orphans_pruned: number;
  archived: number;
  decayed: number;
  merged: number;
  merged_slugs?: string[];
  archived_slugs?: string[];
  ran_at: string;
}

async function withTopicToastError(fn: () => Promise<void>, fallback: string) {
  try {
    await fn();
  } catch (err) {
    appStore.toast(readErrorMessage(err, fallback), 'error');
  }
}

function collectDistinctTopicIDs(ids: readonly string[], excludeID = '') {
  const seen = new Set<string>();
  const out: string[] = [];

  for (const raw of ids) {
    const clean = raw.trim();

    if (clean && clean !== excludeID && !seen.has(clean)) {
      seen.add(clean);
      out.push(clean);
    }
  }

  return out;
}

export async function mergeTopicsBatchAction(
  s: ChatViewState,
  cb: ChatActionCallbacks,
  sourceIDs: readonly string[],
  targetID: string,
  title = ''
) {
  const uniqueSources = collectDistinctTopicIDs(sourceIDs, targetID);

  if (uniqueSources.length === 0 || !targetID) {
    return;
  }

  await withTopicToastError(async () => {
    const body: JsonObject = {
      source_topic_ids: uniqueSources,
      target_topic_id: targetID,
    };

    if (title.trim()) {
      body.title = title.trim();
    }

    const res = await api<{ topic?: TopicRecord; merged_count?: number }>(
      'POST',
      '/v1/assistant/topics/merge',
      body
    );

    const merged = res.topic;
    const count = res.merged_count || uniqueSources.length;

    if (s.focusedTopicID && uniqueSources.includes(s.focusedTopicID)) {
      const nextID = merged?.id || targetID;
      const targetCh = merged?.channel_id || s.activeChannel;

      if (targetCh && targetCh !== s.activeChannel) {
        cb.onNavigate(`#chat/${encodeURIComponent(targetCh)}?topic=${encodeURIComponent(nextID)}`);
      } else {
        s.focusedTopicID = nextID;
        saveTopicStorage(s.activeChannel, nextID);
        appStore.activeChatTopic = nextID;
        syncWebPresence();
      }
    }

    appStore.toast(`Merged ${count} topic(s) into "${merged?.title || targetID}"`, 'ok');
    await cb.onLoadChannelData();
    void cb.onLoadAllTopics();
    cb.onRefreshChannels();
  }, 'Failed to merge topics');
}

export async function batchUpdateTopicsAction(
  s: ChatViewState,
  cb: ChatActionCallbacks,
  topicIDs: readonly string[],
  patch: { status?: string; pinned?: boolean; needs_user?: boolean }
) {
  const cleanIDs = collectDistinctTopicIDs(topicIDs);

  if (cleanIDs.length === 0) {
    return;
  }

  await withTopicToastError(async () => {
    const body: JsonObject = { topic_ids: cleanIDs };

    if (patch.status !== undefined) {
      body.status = patch.status;
    }

    if (patch.pinned !== undefined) {
      body.pinned = patch.pinned;
    }

    if (patch.needs_user !== undefined) {
      body.needs_user = patch.needs_user;
    }

    await api('POST', '/v1/assistant/topics/batch', body);

    if (patch.status && patch.status !== 'ongoing' && cleanIDs.includes(s.focusedTopicID)) {
      s.focusedTopicID = '';
      saveTopicStorage(s.activeChannel, '');
      appStore.activeChatTopic = '';
      syncWebPresence();
    }

    const label =
      patch.status === 'done'
        ? `Marked ${cleanIDs.length} topic(s) done`
        : patch.status === 'archived'
          ? `Archived ${cleanIDs.length} topic(s)`
          : `Updated ${cleanIDs.length} topic(s)`;

    appStore.toast(label, 'ok');
    await cb.onLoadChannelData();
    void cb.onLoadAllTopics();
    cb.onRefreshChannels();
  }, 'Failed to update topics');
}

export async function moveTopicChannelAction(
  s: ChatViewState,
  cb: ChatActionCallbacks,
  topic: TopicRecord,
  targetChannel: string
) {
  const cleanCh = targetChannel.trim().toLowerCase();

  if (!(topic.id && cleanCh) || cleanCh === topic.channel_id) {
    return;
  }

  await withTopicToastError(async () => {
    await api('PATCH', `/v1/assistant/topics/${encodeURIComponent(topic.id)}`, {
      channel_id: cleanCh,
    });

    if (s.focusedTopicID === topic.id && s.activeChannel !== cleanCh) {
      cb.onNavigate(`#chat/${encodeURIComponent(cleanCh)}?topic=${encodeURIComponent(topic.id)}`);
    } else {
      await cb.onLoadChannelData();
    }

    void cb.onLoadAllTopics();
    cb.onRefreshChannels();
    appStore.toast(`Moved "${topic.title || topic.slug}" to #${cleanCh}`, 'ok');
  }, 'Failed to move topic');
}

function formatTidyToast(r: TopicLifecycleReport) {
  const parts: string[] = [];

  if (r.merged > 0) {
    parts.push(`${r.merged} merged`);
  }

  if (r.archived + r.decayed > 0) {
    parts.push(`${r.archived + r.decayed} archived`);
  }

  if (r.reconciled > 0) {
    parts.push(`${r.reconciled} resolved`);
  }

  if (r.orphans_pruned > 0) {
    parts.push(`${r.orphans_pruned} pruned`);
  }

  return parts.length > 0
    ? { msg: `Tidied topics: ${parts.join(', ')}`, level: 'ok' as const }
    : { msg: 'Topics are already tidy', level: 'info' as const };
}

export async function tidyTopicsAction(cb: ChatActionCallbacks) {
  let out: TopicLifecycleReport | null = null;

  await withTopicToastError(async () => {
    const res = await api<{ ok?: boolean; report?: TopicLifecycleReport }>(
      'POST',
      '/v1/assistant/topics/tidy',
      {}
    );

    const r = res.report || null;
    out = r;

    if (r) {
      const toast = formatTidyToast(r);
      appStore.toast(toast.msg, toast.level);
    }

    await cb.onLoadChannelData();
    void cb.onLoadAllTopics();
    cb.onRefreshChannels();
  }, 'Failed to tidy topics');

  return out;
}

export async function escalateMessageAction(msgID: number, cb: ChatActionCallbacks) {
  await withTopicToastError(async () => {
    const res = await api<{ topic?: TopicRecord }>(
      'POST',
      `/v1/assistant/messages/${encodeURIComponent(String(msgID))}/topic`,
      { topic_id: '', split: true }
    );

    appStore.toast(`Escalated to "${res.topic?.title || 'new topic'}"`, 'ok');

    if (res.topic?.id) {
      await cb.onFocusTopic(res.topic.id);
      void cb.onLoadAllTopics();

      return;
    }

    await cb.onLoadChannelData();
    void cb.onLoadAllTopics();
  }, 'Failed to escalate message');
}
