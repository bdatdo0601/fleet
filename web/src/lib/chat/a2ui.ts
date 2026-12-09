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
import {
  type A2UIAction,
  type A2UIActionEvent,
  type A2UIActionObject,
  type A2UIBoundValue,
  type A2UIChoiceOption,
  type A2UIComponent,
  type A2UIComponentKind,
  type A2UIDataInput,
  type A2UIKeyValueRow,
  type A2UIListTemplateBinding,
  type A2UIPointerRef,
  type A2UIRecordLike,
  type A2UISurface,
  type A2UITabItem,
  type A2UITableColumn,
  type A2UITone,
  readScalarInput,
  resolveA2UIPointer,
  resolveA2UIValue,
  resolveBindingPath,
  scalarText,
  setA2UIPointer,
} from './a2uiPointer';

export {
  type A2UIAction,
  type A2UIActionEvent,
  type A2UIActionObject,
  type A2UIBoundValue,
  type A2UIChoiceOption,
  type A2UIComponent,
  type A2UIComponentKind,
  type A2UIKeyValueRow,
  type A2UIListTemplateBinding,
  type A2UIPointerRef,
  type A2UISurface,
  type A2UITabItem,
  type A2UITableColumn,
  type A2UITone,
  resolveA2UIPointer,
  resolveA2UIValue,
  resolveBindingPath,
  scalarText,
  setA2UIPointer,
};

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
