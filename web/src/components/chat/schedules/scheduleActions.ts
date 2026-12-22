import { api } from '../../../lib/api';
import type { NormalizedScheduleItem, RawTimerRecord } from '../../../lib/chat/schedules';
import { readErrorMessage } from '../../../lib/decode';
import { appStore } from '../../../lib/stores/app.svelte';

export function extractTimerRecord(item: NormalizedScheduleItem) {
  if (item.rawTimer) {
    return item.rawTimer;
  }

  if ('cron_expr' in item.raw || 'schedule_kind' in item.raw) {
    return item.raw;
  }

  return {
    id: item.id,
    name: item.title,
    prompt: item.description,
    channel_id: item.channel_id,
    schedule_kind: item.subkind || 'cron',
  } satisfies RawTimerRecord;
}

export async function toggleTimerEnabled(item: NormalizedScheduleItem) {
  try {
    await api('PATCH', `/v1/assistant/timers/${encodeURIComponent(item.id)}`, {
      enabled: !item.enabled,
    });
    appStore.toast(item.enabled ? `Paused "${item.title}"` : `Resumed "${item.title}"`, 'ok');

    return true;
  } catch (err) {
    appStore.toast(readErrorMessage(err, 'Failed to update timer'), 'error');

    return false;
  }
}

async function confirmAndDelete(
  title: string,
  message: string,
  endpoint: string,
  itemTitle: string,
  failMsg: string
) {
  if (!(await appStore.confirmDialog(title, message, 'Delete', true))) {
    return false;
  }

  try {
    await api('DELETE', endpoint);
    appStore.toast(`Deleted "${itemTitle}"`, 'ok');

    return true;
  } catch (err) {
    appStore.toast(readErrorMessage(err, failMsg), 'error');

    return false;
  }
}

export const deleteTimerItem = (item: NormalizedScheduleItem) =>
  confirmAndDelete(
    'Delete Timer',
    `Delete scheduled timer "${item.title}"?`,
    `/v1/assistant/timers/${encodeURIComponent(item.id)}`,
    item.title,
    'Failed to delete timer'
  );

export const deleteWatchItem = (item: NormalizedScheduleItem) =>
  confirmAndDelete(
    'Delete Watch',
    `Delete session watch "${item.title}"?`,
    `/v1/assistant/watches/${encodeURIComponent(item.id)}`,
    item.title,
    'Failed to delete watch'
  );
