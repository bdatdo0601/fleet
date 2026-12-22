import {
  isBoolean,
  isJsonArray,
  isJsonObject,
  isNumber,
  isObjectLike,
  isString,
  type JsonObject,
  type JsonValue,
  toJsonValue,
} from '../decode';

export type A2UITone = 'ok' | 'warn' | 'danger' | 'info' | 'neutral';

export interface A2UIPointerRef<T = JsonValue> {
  path: string;
  literalString?: string;
  literal?: T;
}

export type A2UIBoundValue<T = JsonValue> = T | A2UIPointerRef<T>;

export interface A2UIActionEvent {
  name?: string;
  prompt?: A2UIBoundValue<string>;
  context?: JsonObject;
}

export interface A2UIActionObject {
  prompt?: A2UIBoundValue<string>;
  event?: A2UIActionEvent;
  name?: string;
  context?: JsonObject;
}

export type A2UIAction = string | A2UIActionObject;

export interface A2UIListTemplateBinding {
  componentId?: string;
  component_id?: string;
  path?: string;
  dataBinding?: string;
}

export interface A2UITabItem {
  title?: A2UIBoundValue<string>;
  label?: A2UIBoundValue<string>;
  child?: string;
}

export interface A2UITableColumn {
  key?: string;
  label?: string;
}

export interface A2UIChoiceOption {
  value?: string | number | boolean;
  label?: A2UIBoundValue<string>;
}

export interface A2UIKeyValueRow {
  key: string;
  value: string;
}

export type A2UIComponentKind =
  | 'Column'
  | 'Row'
  | 'Card'
  | 'List'
  | 'Tabs'
  | 'Divider'
  | 'Modal'
  | 'Text'
  | 'Icon'
  | 'Image'
  | 'Badge'
  | 'Chart'
  | 'Progress'
  | 'Callout'
  | 'CodeBlock'
  | 'Accordion'
  | 'Metric'
  | 'KeyValue'
  | 'Table'
  | 'Button'
  | 'TextField'
  | 'TextArea'
  | 'Select'
  | 'CheckBox'
  | 'ChoicePicker'
  | 'Slider'
  | 'DateTimeInput'
  | 'Heading'
  | 'Grid';

export interface A2UIComponent {
  id: string;
  component?: A2UIComponentKind | (string & {});
  type?: A2UIComponentKind | (string & {});
  children?: string[] | A2UIListTemplateBinding;
  child?: string;
  align?: string;
  justify?: string;
  tone?: A2UIBoundValue<string>;
  values?: A2UIBoundValue<number[]>;
  labels?: A2UIBoundValue<string[]>;
  code?: A2UIBoundValue<string>;
  language?: string;
  sections?: A2UITabItem[];
  tabItems?: A2UITabItem[];
  tabs?: A2UITabItem[];
  title?: A2UIBoundValue<string>;
  contentChild?: string;
  entryPointChild?: string;
  text?: A2UIBoundValue<string>;
  variant?: string;
  usageHint?: string;
  markdown?: boolean;
  level?: number | string;
  name?: A2UIBoundValue<string>;
  url?: A2UIBoundValue<string>;
  src?: A2UIBoundValue<string>;
  alt?: A2UIBoundValue<string>;
  description?: A2UIBoundValue<string>;
  label?: A2UIBoundValue<string>;
  value?: A2UIBoundValue;
  delta?: A2UIBoundValue<string>;
  items?: A2UIBoundValue;
  columns?: number | (string | A2UITableColumn)[];
  rows?: A2UIBoundValue<JsonValue[]> | number;
  rowAction?: A2UIAction;
  action?: A2UIAction;
  placeholder?: A2UIBoundValue<string>;
  multiple?: boolean;
  options?: (string | A2UIChoiceOption)[];
  min?: number;
  max?: number;
  step?: number;
  enableDate?: boolean;
  enableTime?: boolean;
}

export interface A2UISurface {
  version?: string;
  root?: string;
  dataModel?: JsonObject;
  data_model?: JsonObject;
  components?: A2UIComponent[];
}

export type A2UIDataInput =
  | A2UIBoundValue
  | A2UIAction
  | A2UIComponent['children']
  | JsonValue
  | undefined;

export type A2UIRecordLike = { [key: string]: JsonValue | undefined };

const UNSAFE_SEGMENTS = new Set(['__proto__', 'constructor', 'prototype']);

export function readScalarInput(raw: A2UIDataInput) {
  return isString(raw) ? raw : isNumber(raw) || isBoolean(raw) ? String(raw) : '';
}

function stripAtPrefix(raw: string) {
  return raw.startsWith('@') ? raw.slice(1).trim() : raw;
}

function parsePointerSegments(pointer: JsonValue | undefined) {
  const clean = stripAtPrefix(readScalarInput(pointer).trim());

  if (!clean.startsWith('/')) {
    return null;
  }

  return clean
    .slice(1)
    .split('/')
    .filter((s) => s.length > 0)
    .map((s) => s.replace(/~1/g, '/').replace(/~0/g, '~'));
}

function resolveDottedKey(obj: A2UIRecordLike, path: string) {
  let cur: JsonValue | undefined = toJsonValue(obj);

  for (const seg of path.split('.').filter(Boolean)) {
    if (UNSAFE_SEGMENTS.has(seg) || !isObjectLike(cur) || !Object.hasOwn(cur, seg)) {
      return undefined;
    }

    cur = cur[seg];
  }

  return cur;
}

function resolveRelativePointer(
  dataModel: JsonValue | undefined,
  clean: string,
  scopeItem: JsonValue | undefined
) {
  if (scopeItem !== undefined && scopeItem !== null) {
    if (clean === '.' || clean === 'item') {
      return scopeItem;
    }

    if (isObjectLike(scopeItem)) {
      const scoped = resolveDottedKey(scopeItem, clean);

      if (scoped !== undefined) {
        return scoped;
      }
    }
  }

  return isObjectLike(dataModel) && !UNSAFE_SEGMENTS.has(clean) && Object.hasOwn(dataModel, clean)
    ? dataModel[clean]
    : undefined;
}

function walkPointerSegments(dataModel: JsonValue | undefined, segs: string[]) {
  let cur: JsonValue | undefined = dataModel;

  for (const seg of segs) {
    if (UNSAFE_SEGMENTS.has(seg) || cur === null || cur === undefined) {
      return undefined;
    }

    if (isJsonArray(cur)) {
      const idx = Number.parseInt(seg, 10);

      if (Number.isNaN(idx) || idx < 0 || idx >= cur.length) {
        return undefined;
      }

      cur = cur[idx];
    } else if (isObjectLike(cur) && Object.hasOwn(cur, seg)) {
      cur = cur[seg];
    } else {
      return undefined;
    }
  }

  return cur;
}

/**
 * Resolve an RFC 6901 JSON Pointer (or @/path, or relative scope key) against dataModel/scopeItem.
 */
export function resolveA2UIPointer(
  dataModel: JsonValue | undefined,
  pointer: JsonValue | undefined,
  scopeItem?: JsonValue
) {
  const clean = stripAtPrefix(readScalarInput(pointer).trim());

  if (!clean) {
    return undefined;
  }

  if (!clean.startsWith('/')) {
    return resolveRelativePointer(dataModel, clean, scopeItem);
  }

  const segs = parsePointerSegments(clean);

  return segs ? walkPointerSegments(dataModel, segs) : undefined;
}

/**
 * Mutate a JSON Pointer path in dataModel, creating intermediate objects as needed.
 * Rejects __proto__, constructor, and prototype segments to prevent prototype pollution.
 */
export function setA2UIPointer(
  dataModel: JsonValue | undefined,
  pointer: JsonValue | undefined,
  value: JsonValue | undefined
) {
  if (!isJsonObject(dataModel)) {
    return false;
  }

  const segs = parsePointerSegments(pointer);

  if (!segs || segs.length === 0 || segs.some((seg) => UNSAFE_SEGMENTS.has(seg))) {
    return false;
  }

  let cur = dataModel;

  for (let i = 0; i < segs.length - 1; i++) {
    const seg = segs[i];
    const existing = Object.hasOwn(cur, seg) ? cur[seg] : undefined;

    if (isJsonObject(existing)) {
      cur = existing;
    } else {
      const nextObj: JsonObject = {};
      cur[seg] = nextObj;
      cur = nextObj;
    }
  }

  cur[segs[segs.length - 1]] = value ?? null;

  return true;
}

export function scalarText(val: A2UIDataInput) {
  if (val === null || val === undefined) {
    return '';
  }

  if (isString(val) || isNumber(val) || isBoolean(val)) {
    return String(val);
  }

  try {
    return JSON.stringify(val);
  } catch {
    return Object.prototype.toString.call(val);
  }
}

function interpolateString(
  str: string,
  dataModel: JsonValue | undefined,
  scopeItem: JsonValue | undefined
) {
  if (!str.includes('{{')) {
    return str;
  }

  return str.replace(/\{\{\s*([^}]+?)\s*\}\}/g, (_, expr: string) => {
    const resolved = resolveA2UIPointer(dataModel, expr, scopeItem);

    return resolved === undefined ? '' : scalarText(resolved);
  });
}

function resolveObjectValue(
  val: A2UIRecordLike,
  dataModel: JsonValue | undefined,
  scopeItem: JsonValue | undefined
) {
  const hasPath = isString(val.path) && val.path.trim().length > 0;

  if (hasPath) {
    const resolved = resolveA2UIPointer(dataModel, val.path, scopeItem);

    if (resolved !== undefined) {
      return resolved;
    }
  }

  if (val.literalString !== undefined) {
    return val.literalString;
  }

  if (val.literal !== undefined) {
    return val.literal;
  }

  return hasPath ? undefined : toJsonValue(val);
}

/**
 * Resolve literal values, {"path": "/a/b"}, "@ /a/b", relative scope keys, and {{ /path }} interpolation.
 */
export function resolveA2UIValue(
  val: A2UIDataInput,
  dataModel: JsonValue | undefined,
  scopeItem?: JsonValue
) {
  if (val === null || val === undefined) {
    return undefined;
  }

  if (isString(val)) {
    const trimmed = val.trim();

    if (trimmed.startsWith('@')) {
      const rest = trimmed.slice(1).trim();

      if (rest.startsWith('/') || scopeItem !== undefined) {
        return resolveA2UIPointer(dataModel, rest, scopeItem);
      }
    }

    return interpolateString(val, dataModel, scopeItem);
  }

  return isObjectLike(val) ? resolveObjectValue(val, dataModel, scopeItem) : toJsonValue(val);
}

export function resolveBindingPath(prop: A2UIDataInput) {
  if (isString(prop)) {
    const clean = stripAtPrefix(prop.trim());

    return clean.startsWith('/') ? clean : '';
  }

  return isObjectLike(prop) && isString(prop.path) ? prop.path.trim() : '';
}
