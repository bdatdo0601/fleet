import { api } from '../../../lib/api';
import type { NormalizedScheduleItem, RawTimerRecord } from '../../../lib/chat/schedules';
import { readErrorMessage } from '../../../lib/decode';
import { appStore } from '../../../lib/stores/app.svelte';

export function extractTimerRecord(item: NormalizedScheduleItem) {
  if ('cron_expr' in item.raw || 'schedule_kind' in item.raw) {
    return item.raw;
  }

  return {
    id: item.id,
    name: item.title,
    prompt: item.description,
    channel_id: item.channel_id,
    topic_id: item.topic_id,
    topic_slug: item.topic_slug,
    topic_title: item.topic_title,
    schedule_kind: item.subkind || 'cron',
    enabled: item.enabled,
    next_run_at: item.next_run_at,
    last_run_at: item.last_run_at,
    updated_at: item.updated_at,
    run_count: item.run_count,
    max_runs: item.max_runs,
    expires_at: item.expires_at,
    model: item.model,
    cron_expr: item.cron_expr,
    interval_seconds: item.interval_seconds,
    fire_at: item.fire_at,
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

export async function deleteTimerItem(item: NormalizedScheduleItem) {
  const ok = await appStore.confirmDialog(
    'Delete Timer',
    `Delete scheduled timer "${item.title}"?`,
    'Delete',
    true
  );

  if (!ok) {
    return false;
  }

  try {
    await api('DELETE', `/v1/assistant/timers/${encodeURIComponent(item.id)}`);
    appStore.toast(`Deleted "${item.title}"`, 'ok');

    return true;
  } catch (err) {
    appStore.toast(readErrorMessage(err, 'Failed to delete timer'), 'error');

    return false;
  }
}

export async function removeNotifyRuleItem(item: NormalizedScheduleItem) {
  const ok = await appStore.confirmDialog(
    'Remove Notify Rule',
    `Remove rule "${item.title}"?`,
    'Remove',
    true
  );

  if (!ok) {
    return false;
  }

  try {
    await api('DELETE', `/v1/assistant/notify-jobs/${encodeURIComponent(item.id)}`);
    appStore.toast(`Removed "${item.title}"`, 'ok');

    return true;
  } catch (err) {
    appStore.toast(readErrorMessage(err, 'Failed to remove rule'), 'error');

    return false;
  }
}

export async function deleteWatchItem(item: NormalizedScheduleItem) {
  const ok = await appStore.confirmDialog(
    'Delete Watch',
    `Delete session watch "${item.title}"?`,
    'Delete',
    true
  );

  if (!ok) {
    return false;
  }

  try {
    await api('DELETE', `/v1/assistant/watches/${encodeURIComponent(item.id)}`);
    appStore.toast(`Deleted "${item.title}"`, 'ok');

    return true;
  } catch (err) {
    appStore.toast(readErrorMessage(err, 'Failed to delete watch'), 'error');

    return false;
  }
}
