import {
  getNumberProp,
  getStringProp,
  isBoolean,
  isNumber,
  isString,
  type JsonObject,
} from './decode';
import { formatEventFullTime, formatEventShortTime } from './eventsStream';
import { formatMs, formatUsd } from './telemetry';
import type { BadgeVariant } from './types';

export const LOG_TABLE_GRID_CLS =
  'grid grid-cols-[18px_72px_58px_minmax(108px,155px)_minmax(96px,145px)_minmax(0,1fr)] items-center gap-x-2.5 px-3 max-md:grid-cols-[18px_auto_minmax(0,1fr)_auto] max-md:gap-x-2 max-md:gap-y-0.5 max-md:px-2.5';

const HIDDEN_LOG_KEYS = new Set(['_time', '_msg', '_stream', '_stream_id', 'message', 'msg']);

export interface StructuredLogField {
  key: string;
  value: string;
}

export function extractLogTimestamp(row: JsonObject) {
  return (
    getStringProp(row, '_time') ||
    getStringProp(row, 'timestamp') ||
    getStringProp(row, 'created_at')
  );
}

export function extractLogLevel(row: JsonObject) {
  return (getStringProp(row, 'level') || getStringProp(row, 'status') || 'info').toLowerCase();
}

export function extractLogService(row: JsonObject) {
  return getStringProp(row, 'service') || getStringProp(row, 'source') || 'fleet';
}

export function extractLogOrigin(row: JsonObject) {
  const src = getStringProp(row, 'source');
  const plg = getStringProp(row, 'plugin');

  if (plg && src) {
    return `${plg}/${src}`;
  }

  return plg || src || getStringProp(row, 'module') || '—';
}

export function extractLogMessage(row: JsonObject) {
  return (
    getStringProp(row, '_msg') ||
    getStringProp(row, 'message') ||
    getStringProp(row, 'msg') ||
    getStringProp(row, 'error') ||
    JSON.stringify(row)
  );
}

export function formatLogShortTime(isoStr: string) {
  return formatEventShortTime(isoStr);
}

export function formatLogFullTime(isoStr: string) {
  return formatEventFullTime(isoStr);
}

export function logSeverityShortLabel(level: string) {
  switch (level.toLowerCase()) {
    case 'critical':
    case 'fatal':
      return 'CRIT';
    case 'error':
    case 'err':
    case 'timeout':
      return 'ERR';
    case 'warn':
    case 'warning':
      return 'WARN';
    default:
      return 'INFO';
  }
}

export function logSeverityVariant(level: string) {
  switch (level.toLowerCase()) {
    case 'critical':
    case 'fatal':
    case 'error':
    case 'err':
    case 'timeout':
      return 'danger' satisfies BadgeVariant;
    case 'warn':
    case 'warning':
      return 'warn' satisfies BadgeVariant;
    default:
      return 'neutral' satisfies BadgeVariant;
  }
}

export function logSeverityBorderClass(level: string) {
  switch (level.toLowerCase()) {
    case 'critical':
    case 'fatal':
    case 'error':
    case 'err':
    case 'timeout':
      return 'border-l-[3px] border-l-danger-text';
    case 'warn':
    case 'warning':
      return 'border-l-[3px] border-l-warn-text';
    default:
      return 'border-l-[3px] border-l-transparent';
  }
}

export function extractLogHighlights(row: JsonObject) {
  const out: string[] = [];
  const model = getStringProp(row, 'model');
  const cost = getNumberProp(row, 'cost_usd');
  const dur = getNumberProp(row, 'duration_ms');
  const httpStatus = getNumberProp(row, 'http_status');
  const device = getStringProp(row, 'device');

  if (model) {
    out.push(model);
  }

  if (cost > 0) {
    out.push(formatUsd(cost));
  }

  if (dur > 0) {
    out.push(formatMs(dur));
  }

  if (httpStatus >= 400) {
    out.push(`HTTP ${httpStatus}`);
  }

  if (device) {
    out.push(device);
  }

  return out;
}

export function extractStructuredFields(row: JsonObject) {
  const out: StructuredLogField[] = [];
  const keys = Object.keys(row).sort();

  for (const key of keys) {
    if (HIDDEN_LOG_KEYS.has(key)) {
      continue;
    }

    const raw = row[key];

    if (isString(raw) && raw !== '') {
      out.push({ key, value: raw });
    } else if (isNumber(raw)) {
      out.push({ key, value: String(raw) });
    } else if (isBoolean(raw)) {
      out.push({ key, value: raw ? 'true' : 'false' });
    }
  }

  return out;
}

export function buildLogRowKey(row: JsonObject, idx: number) {
  return `${idx}:${extractLogTimestamp(row)}:${extractLogService(row)}`;
}
