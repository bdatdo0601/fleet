import {
  getArrayProp,
  getStringProp,
  isJsonObject,
  isString,
  type JsonObject,
  type JsonValue,
} from '../decode';
import type { ChatMessage } from '../types';
import { formatMessageTime } from './messages';
import { parseWidgetData } from './widgetPartition';

export interface DigestSummaryItem {
  digest_id?: string;
  briefing_id?: string;
  category?: string;
  title: string;
  subject?: string;
  outcome: string;
  reason?: string;
}

export type ChatListEntry =
  | { kind: 'message'; message: ChatMessage; index: number }
  | { kind: 'activity_group'; id: string; messages: ChatMessage[]; startIndex: number };

const GROUPABLE_ACTIVITY_SOURCES = new Set(['digest_summary', 'bg_worker']);

export function isGroupableBackgroundActivity(msg: ChatMessage) {
  if (msg.role === 'user') {
    return false;
  }

  return GROUPABLE_ACTIVITY_SOURCES.has((msg.source ?? '').trim().toLowerCase());
}

export function extractTraceRefFromMessage(msg: ChatMessage) {
  const ext = isString(msg.external_id) ? msg.external_id : '';
  const brMatch = ext.match(/briefing:(br-[a-z0-9-]+)/i);

  if (brMatch?.[1]) {
    return { type: 'briefing' as const, id: brMatch[1] };
  }

  const dgMatch = ext.match(/digest:(dg-[a-z0-9-]+)/i);

  if (dgMatch?.[1]) {
    return { type: 'digest' as const, id: dgMatch[1] };
  }

  return null;
}

function decodeDigestSummaryItem(raw: JsonObject) {
  const digestId = getStringProp(raw, 'digest_id') || undefined;
  const briefingId = getStringProp(raw, 'briefing_id') || undefined;

  const title =
    getStringProp(raw, 'title') || getStringProp(raw, 'subject') || digestId || briefingId || '';

  if (!title) {
    return null;
  }

  return {
    digest_id: digestId,
    briefing_id: briefingId,
    category: getStringProp(raw, 'category') || undefined,
    title,
    subject: getStringProp(raw, 'subject') || undefined,
    outcome: getStringProp(raw, 'outcome') || 'triaged',
    reason: getStringProp(raw, 'reason') || undefined,
  } satisfies DigestSummaryItem;
}

function collectItemsFromWidgetData(rawData: JsonValue, out: DigestSummaryItem[]) {
  if (!isJsonObject(rawData)) {
    return;
  }

  for (const raw of getArrayProp(rawData, 'items')) {
    if (!isJsonObject(raw)) {
      continue;
    }

    const decoded = decodeDigestSummaryItem(raw);

    if (decoded) {
      out.push(decoded);
    }
  }
}

export function extractDigestSummaryItems(msg: ChatMessage) {
  const out: DigestSummaryItem[] = [];

  if (!Array.isArray(msg.widgets)) {
    return out;
  }

  for (const w of msg.widgets) {
    if ((w.kind ?? '').toLowerCase() !== 'digest_summary_items') {
      continue;
    }

    collectItemsFromWidgetData(parseWidgetData(w.data, w.kind ?? ''), out);
  }

  return out;
}

export function groupChatMessages(messages: readonly ChatMessage[]) {
  const out: ChatListEntry[] = [];
  let i = 0;

  while (i < messages.length) {
    const current = messages[i];

    if (!isGroupableBackgroundActivity(current)) {
      out.push({ kind: 'message', message: current, index: i });
      i += 1;
      continue;
    }

    let j = i + 1;

    while (j < messages.length && isGroupableBackgroundActivity(messages[j])) {
      j += 1;
    }

    if (j - i === 1) {
      out.push({ kind: 'message', message: current, index: i });
    } else {
      const firstId = current.id ?? current.external_id ?? current.created_at ?? String(i);
      out.push({
        kind: 'activity_group',
        id: `act-grp-${String(firstId)}-${j - i}`,
        messages: messages.slice(i, j),
        startIndex: i,
      });
    }

    i = j;
  }

  return out;
}

export function digestOutcomeBadgeVariant(outcome: string) {
  const clean = outcome.trim().toLowerCase();

  if (clean === 'resolved' || clean === 'briefed' || clean === 'checked') {
    return 'ok' as const;
  }

  if (clean === 'deferred') {
    return 'warn' as const;
  }

  if (clean === 'escalated') {
    return 'danger' as const;
  }

  if (clean === 'enriching' || clean === 'rechecking') {
    return 'info' as const;
  }

  return 'neutral' as const;
}

function addOutcomeCount(counts: Map<string, number>, key: string, delta: number) {
  if (delta <= 0) {
    return;
  }

  counts.set(key, (counts.get(key) ?? 0) + delta);
}

function countMessageOutcomes(msg: ChatMessage, outcomeCounts: Map<string, number>) {
  const src = (msg.source ?? '').trim().toLowerCase();

  if (src === 'bg_worker') {
    return { digestDelta: 0, workerDelta: 1 };
  }

  const structured = extractDigestSummaryItems(msg);

  if (structured.length > 0) {
    for (const item of structured) {
      const outcome = item.outcome === 'rechecking' ? 'enriching' : item.outcome;
      addOutcomeCount(outcomeCounts, outcome, 1);
    }

    return { digestDelta: structured.length, workerDelta: 0 };
  }

  const firstLine = (msg.content ?? '').split('\n')[0] ?? '';
  const totalMatch = firstLine.match(/Triaged\s+(\d+)\s+digest/i);
  const digestDelta = totalMatch ? Number(totalMatch[1]) : 1;

  for (const m of firstLine.matchAll(
    /(\d+)\s+(briefed|enriching|deferred|escalated|auto-handled)/gi
  )) {
    addOutcomeCount(outcomeCounts, m[2].toLowerCase(), Number(m[1]));
  }

  return { digestDelta, workerDelta: 0 };
}

function formatGroupLabel(total: number, digestCount: number, workerCount: number) {
  if (workerCount === 0) {
    return `Digest · ${total}`;
  }

  if (digestCount === 0) {
    return `Workers · ${total}`;
  }

  return `Activity · ${total}`;
}

function formatGroupSummaryText(
  digestCount: number,
  workerCount: number,
  outcomeCounts: Map<string, number>
) {
  const headlineParts: string[] = [];

  if (digestCount > 0) {
    headlineParts.push(`${digestCount} digest${digestCount === 1 ? '' : 's'}`);
  }

  if (workerCount > 0) {
    headlineParts.push(`${workerCount} worker check${workerCount === 1 ? '' : 's'}`);
  }

  const detailParts: string[] = [];

  for (const key of [
    'briefed',
    'enriching',
    'deferred',
    'escalated',
    'resolved',
    'auto-handled',
    'digest_only',
  ]) {
    const n = outcomeCounts.get(key) ?? 0;

    if (n > 0) {
      detailParts.push(`${n} ${key.replace('_', ' ')}`);
    }
  }

  return detailParts.length > 0
    ? `${headlineParts.join(', ')} · ${detailParts.join(', ')}`
    : headlineParts.join(', ');
}

export function summarizeActivityGroup(messages: readonly ChatMessage[]) {
  let digestCount = 0;
  let workerCount = 0;
  const outcomeCounts = new Map<string, number>();

  for (const msg of messages) {
    const delta = countMessageOutcomes(msg, outcomeCounts);
    digestCount += delta.digestDelta;
    workerCount += delta.workerDelta;
  }

  const label = formatGroupLabel(messages.length, digestCount, workerCount);
  const summary = formatGroupSummaryText(digestCount, workerCount, outcomeCounts);
  const firstTime = formatMessageTime(messages[0]?.created_at);
  const lastTime = formatMessageTime(messages[messages.length - 1]?.created_at);

  const timeRange =
    firstTime && lastTime && firstTime !== lastTime
      ? `${firstTime} – ${lastTime}`
      : lastTime || firstTime;

  return { label, summary, timeRange };
}

export function firstLineSummary(content?: string | null) {
  const first = (content || '').split('\n').find((l) => l.trim().length > 0) ?? '';

  return first
    .replace(/^#{1,6}\s*/, '')
    .trim()
    .slice(0, 110);
}
