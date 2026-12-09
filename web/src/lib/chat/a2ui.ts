import {
  isBoolean,
  isJsonArray,
  isJsonObject,
  isNumber,
  isObjectLike,
  isString,
  type JsonObject,
  type JsonValue,
  parseJsonObject,
  toJsonValue,
} from '../decode';

export interface IconGlyphMap {
  readonly [key: string]: string;
}

export const ICON_GLYPHS: IconGlyphMap = {
  check: '✓',
  ok: '✓',
  success: '✓',
  warn: '⚠',
  warning: '⚠',
  error: '✕',
  danger: '✕',
  info: 'ℹ',
  clock: '⏱',
  time: '⏱',
  rocket: '🚀',
  deploy: '🚀',
  git: '⎇',
  branch: '⎇',
  bolt: '⚡',
  search: '🔍',
  link: '↗',
  settings: '⚙',
  agent: '🤖',
  shield: '🛡',
  chart: '📊',
  file: '📄',
  bell: '🔔',
};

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
  columns?: number | Array<string | A2UITableColumn>;
  rows?: A2UIBoundValue<JsonValue[]> | number;
  rowAction?: A2UIAction;
  action?: A2UIAction;
  placeholder?: A2UIBoundValue<string>;
  multiple?: boolean;
  options?: Array<string | A2UIChoiceOption>;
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

type A2UIDataInput =
  | A2UIBoundValue
  | A2UIAction
  | A2UIComponent['children']
  | JsonValue
  | undefined;

type A2UIRecordLike = { [key: string]: JsonValue | undefined };

const UNSAFE_POINTER_SEGMENTS = new Set(['__proto__', 'constructor', 'prototype']);

function readScalarInput(raw: A2UIDataInput) {
  if (isString(raw)) {
    return raw;
  }

  if (isNumber(raw) || isBoolean(raw)) {
    return String(raw);
  }

  return '';
}

/**
 * Normalize an A2UI tone/status token into a Fleet badge/card tone.
 */
export function normalizeTone(raw: A2UIDataInput) {
  const t = readScalarInput(raw).trim().toLowerCase();

  if (t === 'ok' || t === 'success' || t === 'green') {
    return 'ok' satisfies A2UITone;
  }

  if (t === 'warn' || t === 'warning' || t === 'yellow' || t === 'amber') {
    return 'warn' satisfies A2UITone;
  }

  if (t === 'danger' || t === 'error' || t === 'err' || t === 'red' || t === 'fail') {
    return 'danger' satisfies A2UITone;
  }

  if (t === 'info' || t === 'accent' || t === 'blue') {
    return 'info' satisfies A2UITone;
  }

  return 'neutral' satisfies A2UITone;
}

function parsePointerSegments(pointer: JsonValue | undefined) {
  let clean = readScalarInput(pointer).trim();

  if (clean.startsWith('@')) {
    clean = clean.slice(1).trim();
  }

  if (!clean.startsWith('/')) {
    return null;
  }

  return clean
    .slice(1)
    .split('/')
    .filter((s) => s.length > 0)
    .map((s) => s.replace(/~1/g, '/').replace(/~0/g, '~'));
}

function resolveDottedScopeKey(scopeObj: A2UIRecordLike, clean: string) {
  const segs = clean.split('.').filter(Boolean);
  let cur: JsonValue | undefined = toJsonValue(scopeObj);

  for (const seg of segs) {
    if (UNSAFE_POINTER_SEGMENTS.has(seg) || !isObjectLike(cur) || !Object.hasOwn(cur, seg)) {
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
      const scoped = resolveDottedScopeKey(scopeItem, clean);

      if (scoped !== undefined) {
        return scoped;
      }
    }
  }

  if (
    isObjectLike(dataModel) &&
    !UNSAFE_POINTER_SEGMENTS.has(clean) &&
    Object.hasOwn(dataModel, clean)
  ) {
    return dataModel[clean];
  }

  return undefined;
}

function stepPointerSegment(cur: JsonValue | undefined, seg: string) {
  if (UNSAFE_POINTER_SEGMENTS.has(seg) || cur === null || cur === undefined) {
    return { ok: false, value: undefined };
  }

  if (isJsonArray(cur)) {
    const idx = Number.parseInt(seg, 10);

    if (Number.isNaN(idx) || idx < 0 || idx >= cur.length) {
      return { ok: false, value: undefined };
    }

    return { ok: true, value: cur[idx] };
  }

  if (isObjectLike(cur) && Object.hasOwn(cur, seg)) {
    return { ok: true, value: cur[seg] };
  }

  return { ok: false, value: undefined };
}

function walkPointerSegments(dataModel: JsonValue | undefined, segs: string[]) {
  if (segs.length === 0) {
    return dataModel;
  }

  let cur: JsonValue | undefined = dataModel;

  for (const seg of segs) {
    const step = stepPointerSegment(cur, seg);

    if (!step.ok) {
      return undefined;
    }

    cur = step.value;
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
  const raw = readScalarInput(pointer).trim();

  if (!raw) {
    return undefined;
  }

  const clean = raw.startsWith('@') ? raw.slice(1).trim() : raw;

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

  if (!segs || segs.length === 0) {
    return false;
  }

  if (segs.some((seg) => UNSAFE_POINTER_SEGMENTS.has(seg))) {
    return false;
  }

  let cur = dataModel;

  for (let i = 0; i < segs.length - 1; i++) {
    const seg = segs[i];
    const existing = Object.hasOwn(cur, seg) ? cur[seg] : undefined;

    if (!isJsonObject(existing)) {
      const nextObj: JsonObject = {};
      cur[seg] = nextObj;
      cur = nextObj;
    } else {
      cur = existing;
    }
  }

  cur[segs[segs.length - 1]] = value ?? null;

  return true;
}

export function scalarText(val: A2UIDataInput) {
  if (val === null || val === undefined) {
    return '';
  }

  if (isString(val)) {
    return val;
  }

  if (isNumber(val) || isBoolean(val)) {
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
  if (isString(val.path) && val.path.trim()) {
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

  return isString(val.path) && val.path.trim() ? undefined : toJsonValue(val);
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

  if (isObjectLike(val)) {
    return resolveObjectValue(val, dataModel, scopeItem);
  }

  return toJsonValue(val);
}

export function resolveBindingPath(prop: A2UIDataInput) {
  if (isString(prop)) {
    const t = prop.trim();

    if (t.startsWith('@')) {
      const rest = t.slice(1).trim();

      return rest.startsWith('/') ? rest : '';
    }

    return t.startsWith('/') ? t : '';
  }

  if (isObjectLike(prop) && isString(prop.path)) {
    return prop.path.trim();
  }

  return '';
}

function extractContextPrompt(
  ctx: A2UIRecordLike,
  dataModel: JsonValue | undefined,
  scopeItem: JsonValue | undefined
) {
  const keys = Object.keys(ctx);

  if (keys.length === 1 && (keys[0] === 'prompt' || keys[0] === 'value' || keys[0] === 'message')) {
    const single = scalarText(resolveA2UIValue(ctx[keys[0]], dataModel, scopeItem)).trim();

    if (single) {
      return single;
    }
  }

  if (ctx.prompt !== undefined) {
    const p = scalarText(resolveA2UIValue(ctx.prompt, dataModel, scopeItem)).trim();

    if (p) {
      return p;
    }
  }

  return '';
}

function formatActionContextPairs(
  ctx: A2UIRecordLike,
  dataModel: JsonValue | undefined,
  scopeItem: JsonValue | undefined
) {
  const pairs: string[] = [];

  for (const k of Object.keys(ctx).sort()) {
    const resolved = resolveA2UIValue(ctx[k], dataModel, scopeItem);
    const txt = scalarText(resolved).trim();

    if (txt !== '') {
      pairs.push(`${k}=${txt}`);
    }
  }

  return pairs;
}

function resolveDirectActionPrompt(
  record: A2UIRecordLike,
  dataModel: JsonValue | undefined,
  scopeItem: JsonValue | undefined
) {
  if (record.prompt === undefined) {
    return '';
  }

  return scalarText(resolveA2UIValue(record.prompt, dataModel, scopeItem)).trim();
}

/**
 * Format an A2UI button or row action into a follow-up chat prompt string.
 */
export function formatA2UIActionPrompt(
  action: A2UIDataInput,
  dataModel: JsonValue | undefined,
  scopeItem?: JsonValue
) {
  if (!action) {
    return '';
  }

  if (isString(action)) {
    return scalarText(resolveA2UIValue(action, dataModel, scopeItem)).trim();
  }

  if (!isObjectLike(action)) {
    return '';
  }

  const ev = isObjectLike(action.event) ? action.event : action;
  const ctx = isObjectLike(ev.context) ? ev.context : null;

  const direct =
    resolveDirectActionPrompt(action, dataModel, scopeItem) ||
    resolveDirectActionPrompt(ev, dataModel, scopeItem) ||
    (ctx ? extractContextPrompt(ctx, dataModel, scopeItem) : '');

  if (direct) {
    return direct;
  }

  const name = readScalarInput(ev.name).trim();

  if (!name) {
    return '';
  }

  const pairs = ctx ? formatActionContextPairs(ctx, dataModel, scopeItem) : [];

  return pairs.length > 0 ? `[A2UI: ${name}] ${pairs.join(', ')}` : `[A2UI: ${name}]`;
}

/**
 * Allow only inline data:image/... URIs or same-origin /v1/assistant/files/... paths.
 */
export function isSafeA2UIImageURL(url: JsonValue | undefined) {
  const s = readScalarInput(url).trim();

  if (!s) {
    return false;
  }

  const low = s.toLowerCase();

  if (low.startsWith('data:image/')) {
    return true;
  }

  return s.startsWith('/v1/assistant/files/') && !s.includes('..');
}

export function clonePlain(obj: JsonValue | undefined) {
  if (!isJsonObject(obj)) {
    return {} satisfies JsonObject;
  }

  try {
    const parsed = parseJsonObject(JSON.stringify(obj));

    return parsed ?? ({} satisfies JsonObject);
  } catch {
    const fallback = toJsonValue(obj);

    return isJsonObject(fallback) ? fallback : ({} satisfies JsonObject);
  }
}

export function buttonClassForVariant(variant: JsonValue | undefined) {
  const v = readScalarInput(variant).trim().toLowerCase();

  if (v === 'primary' || v === 'filled') {
    return 'btn btn-sm btn-primary';
  }

  if (v === 'danger' || v === 'destructive') {
    return 'btn btn-sm btn-danger';
  }

  if (v === 'ghost' || v === 'text') {
    return 'btn btn-sm btn-ghost';
  }

  return 'btn btn-sm';
}

export function getComponentKind(comp: A2UIComponent | undefined) {
  if (!comp) {
    return '';
  }

  return (comp.component || comp.type || '').trim();
}

function isA2UIComponentRecord(value: A2UIComponent | JsonValue): value is A2UIComponent {
  return isObjectLike(value) && (isString(value.id) || isNumber(value.id));
}

export function indexA2UIComponents(components: readonly A2UIComponent[] | JsonValue | undefined) {
  const byID = new Map<string, A2UIComponent>();

  if (!Array.isArray(components)) {
    return byID;
  }

  for (const c of components) {
    if (isA2UIComponentRecord(c)) {
      const id = readScalarInput(c.id);

      if (id) {
        byID.set(id, c);
      }
    }
  }

  return byID;
}

function findFirstCardChildID(byID: ReadonlyMap<string, A2UIComponent>, rootComp: A2UIComponent) {
  if (rootComp.child) {
    const inner = byID.get(rootComp.child);

    if (
      getComponentKind(inner) === 'Column' &&
      inner &&
      Array.isArray(inner.children) &&
      inner.children.length > 0
    ) {
      return inner.children[0] || '';
    }

    return rootComp.child;
  }

  if (Array.isArray(rootComp.children) && rootComp.children.length > 0) {
    return rootComp.children[0] || '';
  }

  return '';
}

function readCandidateText(cand: A2UIComponent) {
  if (isString(cand.text)) {
    return cand.text;
  }

  if (isObjectLike(cand.text)) {
    return readScalarInput(cand.text.literalString ?? cand.text.literal);
  }

  return '';
}

/**
 * Find a leading Text component inside a root Card whose text duplicates the outer widget title.
 */
export function findDuplicateTitleID(
  byID: ReadonlyMap<string, A2UIComponent>,
  rootCompID: string,
  title?: string
) {
  const normTitle = (title ?? '').trim().toLowerCase();

  if (!normTitle) {
    return '';
  }

  const rootComp = byID.get(rootCompID || '');

  if (!rootComp || getComponentKind(rootComp) !== 'Card') {
    return '';
  }

  const candidateID = findFirstCardChildID(byID, rootComp);

  if (!candidateID) {
    return '';
  }

  const cand = byID.get(candidateID);

  if (!cand || getComponentKind(cand) !== 'Text') {
    return '';
  }

  return readCandidateText(cand).trim().toLowerCase() === normTitle ? candidateID : '';
}

export function classifyRowKind(
  children: A2UIComponent['children'] | JsonValue | undefined,
  byID: ReadonlyMap<string, A2UIComponent>
) {
  if (!isJsonArray(children) || children.length === 0) {
    return 'default' satisfies 'metrics' | 'actions' | 'default';
  }

  if (children.every((cid) => getComponentKind(byID.get(readScalarInput(cid))) === 'Metric')) {
    return 'metrics' satisfies 'metrics' | 'actions' | 'default';
  }

  if (children.every((cid) => getComponentKind(byID.get(readScalarInput(cid))) === 'Button')) {
    return 'actions' satisfies 'metrics' | 'actions' | 'default';
  }

  return 'default' satisfies 'metrics' | 'actions' | 'default';
}

function appendKeyValueRow(
  rows: A2UIKeyValueRow[],
  k: JsonValue | undefined,
  v: JsonValue | undefined
) {
  const kText = scalarText(k).trim();
  const vText = scalarText(v).trim();

  if (!(kText || vText)) {
    return;
  }

  rows.push({ key: kText, value: vText });
}

function appendKeyValueScalar(rows: A2UIKeyValueRow[], rawVal: JsonValue | undefined) {
  const txt = scalarText(rawVal).trim();

  if (!txt) {
    return;
  }

  const sep = txt.indexOf(': ');

  if (sep > 0 && sep <= 48) {
    const k = txt.slice(0, sep).trim();
    const v = txt.slice(sep + 2).trim();

    if (k && v) {
      appendKeyValueRow(rows, k, v);

      return;
    }
  }

  appendKeyValueRow(rows, '', txt);
}

function appendKeyValueArrayEntry(
  rows: A2UIKeyValueRow[],
  item: JsonValue[],
  dataModel: JsonValue | undefined,
  scopeItem: JsonValue | undefined
) {
  if (item.length >= 2) {
    appendKeyValueRow(
      rows,
      resolveA2UIValue(item[0], dataModel, scopeItem),
      resolveA2UIValue(item[1], dataModel, scopeItem)
    );
  } else if (item.length === 1) {
    appendKeyValueScalar(rows, resolveA2UIValue(item[0], dataModel, scopeItem));
  }
}

function appendKeyValueObjectEntry(
  rows: A2UIKeyValueRow[],
  item: A2UIRecordLike,
  dataModel: JsonValue | undefined,
  scopeItem: JsonValue | undefined
) {
  if (
    item.key !== undefined ||
    item.label !== undefined ||
    item.name !== undefined ||
    item.value !== undefined
  ) {
    appendKeyValueRow(
      rows,
      resolveA2UIValue(item.key ?? item.label ?? item.name, dataModel, scopeItem),
      resolveA2UIValue(item.value, dataModel, scopeItem)
    );

    return;
  }

  for (const [k, v] of Object.entries(item)) {
    appendKeyValueRow(rows, k, resolveA2UIValue(v, dataModel, scopeItem));
  }
}

function appendResolvedKeyValueItem(
  rows: A2UIKeyValueRow[],
  rawItem: JsonValue,
  dataModel: JsonValue | undefined,
  scopeItem: JsonValue | undefined
) {
  const item = resolveA2UIValue(rawItem, dataModel, scopeItem);

  if (item === null || item === undefined) {
    return;
  }

  if (isString(item) || isNumber(item) || isBoolean(item)) {
    appendKeyValueScalar(rows, item);
  } else if (isJsonArray(item)) {
    appendKeyValueArrayEntry(rows, item, dataModel, scopeItem);
  } else if (isObjectLike(item)) {
    appendKeyValueObjectEntry(rows, item, dataModel, scopeItem);
  }
}

/**
 * Normalize KeyValue items (strings, "Key: Value", tuples, label/value objects, maps) into display rows.
 */
export function normalizeKeyValueItems(
  rawItems: A2UIDataInput,
  dataModel: JsonValue | undefined,
  scopeItem?: JsonValue
) {
  const rows: A2UIKeyValueRow[] = [];
  const resolvedItems = resolveA2UIValue(rawItems, dataModel, scopeItem);

  if (isJsonArray(resolvedItems)) {
    for (const rawItem of resolvedItems) {
      appendResolvedKeyValueItem(rows, rawItem, dataModel, scopeItem);
    }
  } else if (isObjectLike(resolvedItems)) {
    for (const [k, v] of Object.entries(resolvedItems)) {
      appendKeyValueRow(rows, k, resolveA2UIValue(v, dataModel, scopeItem));
    }
  } else if (resolvedItems !== undefined && resolvedItems !== null) {
    appendKeyValueScalar(rows, resolvedItems);
  }

  return rows;
}
