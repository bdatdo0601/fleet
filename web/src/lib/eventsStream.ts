import {
  getNumberProp,
  getStringProp,
  isJsonObject,
  isNumber,
  type JsonObject,
  parseJsonObject,
} from './decode';
import type { EventsListResponse, FleetEvent } from './types';

export type EventSeverityFilter = 'all' | 'critical' | 'error' | 'warn' | 'info';

export const EVENT_SEVERITY_CHIPS: { id: EventSeverityFilter; label: string }[] = [
  { id: 'all', label: 'All' },
  { id: 'critical', label: 'Critical' },
  { id: 'error', label: 'Error' },
  { id: 'warn', label: 'Warn' },
  { id: 'info', label: 'Info' },
];

export const EVENT_TYPE_PREFIX_OPTIONS = [
  { value: '', label: 'All domains' },
  { value: 'agent.', label: 'Agent (agent.*)' },
  { value: 'github.', label: 'GitHub (bigboi.github.*)' },
  { value: 'slack.', label: 'Slack (slack.*)' },
  { value: 'infra.', label: 'Infra (infra.*)' },
  { value: 'memory.', label: 'Memory (memory.*)' },
  { value: 'mcp.', label: 'MCP (mcp.*)' },
  { value: 'schedule.', label: 'Schedule (schedule.*)' },
  { value: 'external.', label: 'External (external.*)' },
] as const;

export const EVENTS_PAGE_SIZE = 100;

export const MAX_STREAM_EVENTS = 2000;

export const EVENT_TABLE_GRID_CLS =
  'grid grid-cols-[18px_72px_58px_minmax(120px,175px)_minmax(96px,150px)_minmax(0,1fr)] items-center gap-x-2.5 px-3 max-md:grid-cols-[18px_auto_minmax(0,1fr)_auto] max-md:gap-x-2 max-md:gap-y-0.5 max-md:px-2.5';

export function eventSeverityShortLabel(severity: string) {
  switch (severity.toLowerCase()) {
    case 'critical':
      return 'CRIT';
    case 'error':
      return 'ERR';
    case 'warn':
      return 'WARN';
    default:
      return 'INFO';
  }
}

export function formatEventShortTime(isoStr: string | undefined, nowMs = Date.now()) {
  if (!isoStr) {
    return '--:--';
  }

  const ts = Date.parse(isoStr);

  if (!Number.isFinite(ts)) {
    return isoStr;
  }

  const d = new Date(ts);
  const now = new Date(nowMs);
  const hh = String(d.getHours()).padStart(2, '0');
  const mm = String(d.getMinutes()).padStart(2, '0');
  const ss = String(d.getSeconds()).padStart(2, '0');

  const sameDay =
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate();

  return sameDay
    ? `${hh}:${mm}:${ss}`
    : `${d.toLocaleDateString([], { month: 'short', day: 'numeric' })} ${hh}:${mm}`;
}

export function formatEventFullTime(isoStr: string | undefined) {
  if (!isoStr) {
    return '';
  }

  const ts = Date.parse(isoStr);

  if (!Number.isFinite(ts)) {
    return isoStr;
  }

  return new Date(ts).toLocaleString([], {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
  });
}

export function resolveEventsNextBeforeID(
  res: EventsListResponse,
  incoming: readonly FleetEvent[]
) {
  if (!res.has_more) {
    return 0;
  }

  if (isNumber(res.next_before_id) && res.next_before_id > 0) {
    return res.next_before_id;
  }

  const oldest = incoming.length > 0 ? incoming[incoming.length - 1] : null;

  return oldest && isNumber(oldest.id) && oldest.id > 0 ? oldest.id : 0;
}

function tryParseEventObject(rawJson: string) {
  try {
    return parseJsonObject(rawJson);
  } catch {
    return null;
  }
}

export function decodeFleetEvent(rawJson: string) {
  const obj: JsonObject | null = tryParseEventObject(rawJson);

  if (!obj) {
    return null;
  }

  const id = getNumberProp(obj, 'id', 0);
  const type = getStringProp(obj, 'type').trim();

  if (id <= 0 || !type) {
    return null;
  }

  const rawPayload = obj.payload;

  return {
    id,
    type,
    severity: getStringProp(obj, 'severity', 'info'),
    source: getStringProp(obj, 'source', 'fleet'),
    actor: getStringProp(obj, 'actor') || undefined,
    subject: getStringProp(obj, 'subject') || undefined,
    channel_hint: getStringProp(obj, 'channel_hint') || undefined,
    dedupe_key: getStringProp(obj, 'dedupe_key') || undefined,
    title: getStringProp(obj, 'title') || undefined,
    summary: getStringProp(obj, 'summary') || undefined,
    payload: isJsonObject(rawPayload) ? rawPayload : undefined,
    created_at: getStringProp(obj, 'created_at'),
  } satisfies FleetEvent;
}

export function eventSeverityVariant(severity: string) {
  switch (severity.toLowerCase()) {
    case 'critical':
    case 'error':
      return 'danger' as const;
    case 'warn':
      return 'warn' as const;
    default:
      return 'neutral' as const;
  }
}

export function eventSeverityBorderClass(severity: string) {
  switch (severity.toLowerCase()) {
    case 'critical':
    case 'error':
      return 'border-l-[3px] border-l-danger';
    case 'warn':
      return 'border-l-[3px] border-l-warn';
    default:
      return '';
  }
}

export function extractEventSessionID(ev: FleetEvent) {
  const payloadSid = ev.payload ? getStringProp(ev.payload, 'session_id').trim() : '';

  if (payloadSid) {
    return payloadSid;
  }

  if (ev.type.toLowerCase().startsWith('agent.') && ev.subject?.trim()) {
    return ev.subject.trim();
  }

  return '';
}

export function extractEventAssistantExcerpt(ev: FleetEvent) {
  if (!ev.payload) {
    return '';
  }

  const raw = getStringProp(ev.payload, 'last_assistant').trim();

  if (!raw) {
    return '';
  }

  return raw.replace(/\s+/g, ' ');
}

export function mergeLiveEvents(
  existing: FleetEvent[],
  incoming: FleetEvent[],
  limit = MAX_STREAM_EVENTS
) {
  const byId = new Map<number, FleetEvent>();

  for (const ev of incoming) {
    if (ev.id > 0) {
      byId.set(ev.id, ev);
    }
  }

  for (const ev of existing) {
    if (ev.id > 0 && !byId.has(ev.id)) {
      byId.set(ev.id, ev);
    }
  }

  return [...byId.values()].sort((a, b) => b.id - a.id).slice(0, limit);
}

function matchesEventTypePrefix(rawType: string, prefix: string) {
  if (!prefix) {
    return true;
  }

  const evType = rawType.toLowerCase();

  if (prefix === 'github.') {
    return evType.startsWith('github.') || evType.startsWith('bigboi.github.');
  }

  return evType.startsWith(prefix);
}

export function filterEvents(
  events: readonly FleetEvent[],
  opts: {
    severity: EventSeverityFilter;
    typePrefix: string;
    query: string;
  }
) {
  const sev = opts.severity;
  const prefix = opts.typePrefix.trim().toLowerCase();
  const q = opts.query.trim().toLowerCase();

  return events.filter((ev) => {
    if (sev !== 'all' && ev.severity.toLowerCase() !== sev) {
      return false;
    }

    if (!matchesEventTypePrefix(ev.type, prefix)) {
      return false;
    }

    if (!q) {
      return true;
    }

    const haystack = [
      String(ev.id),
      ev.type,
      ev.source,
      ev.actor || '',
      ev.subject || '',
      ev.title || '',
      ev.summary || '',
    ]
      .join(' ')
      .toLowerCase();

    return haystack.includes(q);
  });
}
