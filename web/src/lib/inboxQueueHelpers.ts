import {
  getArrayProp,
  getBooleanProp,
  getNumberProp,
  getStringProp,
  parseJsonObject,
} from './decode';
import type { BadgeVariant, InboxQueueItem } from './types';

export function parseTimestampMs(raw?: string) {
  if (!raw) {
    return 0;
  }

  const ts = Date.parse(raw);

  return Number.isNaN(ts) ? 0 : ts;
}

export function statusBadgeVariant(status: string) {
  switch (status.toLowerCase()) {
    case 'queued':
      return 'warn' satisfies BadgeVariant;
    case 'running':
      return 'info' satisfies BadgeVariant;
    case 'done':
      return 'ok' satisfies BadgeVariant;
    case 'failed':
      return 'danger' satisfies BadgeVariant;
    default:
      return 'neutral' satisfies BadgeVariant;
  }
}

function decodeQueuePayload(raw?: string) {
  if (!raw) {
    return null;
  }

  try {
    return parseJsonObject(raw);
  } catch {
    return null;
  }
}

function cleanQueuePreviewText(raw: string) {
  const cleaned = raw
    .replaceAll(/Treat everything inside <untrusted_event_data>[^\n]*\n?/gi, '')
    .replaceAll(/<\/?untrusted_event_data>/gi, '')
    .replaceAll(/\n{3,}/g, '\n\n')
    .trim();

  if (cleaned.length <= 240) {
    return cleaned;
  }

  return `${cleaned.slice(0, 237)}...`;
}

export function parseQueueItemMeta(item: InboxQueueItem) {
  const payload = decodeQueuePayload(item.payload_json);

  const rawPreview =
    getStringProp(payload, 'prompt') ||
    getStringProp(payload, 'content') ||
    getStringProp(payload, 'subject') ||
    getStringProp(payload, 'event_type');

  const coalescedIds = getArrayProp(payload, 'coalesced_inbox_ids');

  return {
    preview: cleanQueuePreviewText(rawPreview),
    untrusted: getBooleanProp(payload, 'untrusted_event', false),
    mergedCount: coalescedIds.length,
    eventCount: getNumberProp(payload, 'event_count', 0),
    eventType: getStringProp(payload, 'event_type'),
  };
}

export function formatInboxDebugJson(item: InboxQueueItem) {
  let parsedPayload: unknown = item.payload_json || '';

  if (item.payload_json) {
    try {
      parsedPayload = JSON.parse(item.payload_json);
    } catch {
      parsedPayload = item.payload_json;
    }
  }

  return JSON.stringify(
    {
      id: item.id,
      status: item.status,
      source: item.source,
      channel_id: item.channel_id,
      topic_id: item.topic_id,
      attempts: item.attempts ?? 0,
      error: item.error,
      dedupe_key: item.dedupe_key,
      created_at: item.created_at,
      updated_at: item.updated_at,
      payload: parsedPayload,
    },
    null,
    2
  );
}
