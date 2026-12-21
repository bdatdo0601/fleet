export type JsonPrimitive = string | number | boolean | null;

export type JsonValue = JsonPrimitive | JsonObject | JsonValue[];

export type JsonObject = { [key: string]: JsonValue };

export function isString(raw: unknown): raw is string {
  return typeof raw === 'string';
}

export function isNumber(raw: unknown): raw is number {
  return typeof raw === 'number' && Number.isFinite(raw);
}

export function isBoolean(raw: unknown): raw is boolean {
  return typeof raw === 'boolean';
}

export function isJsonArray(value: unknown): value is JsonValue[] {
  return Array.isArray(value);
}

export function isObjectLike(raw: unknown): raw is { [key: string]: JsonValue | undefined } {
  return typeof raw === 'object' && raw !== null && !Array.isArray(raw);
}

export function isJsonObject(value: JsonValue | undefined): value is JsonObject {
  return (
    value !== undefined && value !== null && !Array.isArray(value) && typeof value === 'object'
  );
}

function isPlainRecordValue(raw: unknown): raw is JsonObject {
  return typeof raw === 'object' && raw !== null && !Array.isArray(raw);
}

const FORBIDDEN_KEYS = new Set(['__proto__', 'constructor', 'prototype']);

function recordToJsonObject(raw: JsonObject) {
  const out: JsonObject = {};

  for (const [key, val] of Object.entries(raw)) {
    if (!FORBIDDEN_KEYS.has(key)) {
      out[key] = toJsonValue(val);
    }
  }

  return out;
}

export function toJsonValue(raw: unknown): JsonValue {
  if (isString(raw) || isBoolean(raw) || isNumber(raw)) {
    return raw;
  }

  if (Array.isArray(raw)) {
    return raw.map((item) => toJsonValue(item));
  }

  if (isPlainRecordValue(raw)) {
    return recordToJsonObject(raw);
  }

  return null;
}

export function parseJsonValue(raw: string) {
  const parsed: unknown = JSON.parse(raw);

  return toJsonValue(parsed);
}

export function parseJsonObject(raw: string) {
  const value = parseJsonValue(raw);

  return isJsonObject(value) ? value : null;
}

export function safeParseJsonObject(raw: string) {
  try {
    return parseJsonObject(raw);
  } catch {
    return null;
  }
}

export function parseJsonArray(raw: string) {
  const value = parseJsonValue(raw);

  return isJsonArray(value) ? value : null;
}

export function isArrayOf<T>(value: unknown, guard: (item: unknown) => item is T): value is T[] {
  if (!Array.isArray(value)) {
    return false;
  }

  for (const item of value) {
    if (!guard(item)) {
      return false;
    }
  }

  return true;
}

export function readString(raw: unknown, fallback = '') {
  return isString(raw) ? raw : fallback;
}

export function readNumber(raw: unknown, fallback = 0) {
  return isNumber(raw) ? raw : fallback;
}

export function readBoolean(raw: unknown, fallback = false) {
  return isBoolean(raw) ? raw : fallback;
}

export function readJsonObject(raw: unknown) {
  const value = toJsonValue(raw);

  return isJsonObject(value) ? value : null;
}

export function readErrorMessage(raw: unknown, fallback = 'unknown error') {
  if (raw instanceof Error) {
    return raw.message;
  }

  return isString(raw) ? raw : fallback;
}

export function getStringProp(obj: JsonObject | null | undefined, key: string, fallback = '') {
  const val = obj?.[key];

  return isString(val) ? val : fallback;
}

export function getNumberProp(obj: JsonObject | null | undefined, key: string, fallback = 0) {
  const val = obj?.[key];

  return isNumber(val) ? val : fallback;
}

export function getBooleanProp(obj: JsonObject | null | undefined, key: string, fallback = false) {
  const val = obj?.[key];

  return isBoolean(val) ? val : fallback;
}

export function getObjectProp(obj: JsonObject | null | undefined, key: string) {
  const val = obj?.[key];

  return isJsonObject(val) ? val : null;
}

export function getArrayProp(obj: JsonObject | null | undefined, key: string) {
  const val = obj?.[key];

  return isJsonArray(val) ? val : [];
}

export function readStringArrayProp(obj: JsonObject | null | undefined, key: string) {
  const out: string[] = [];

  for (const item of getArrayProp(obj, key)) {
    if (isString(item)) {
      out.push(item);
    }
  }

  return out;
}
