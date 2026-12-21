import {
  isBoolean,
  isJsonArray,
  isJsonObject,
  isNumber,
  isObjectLike,
  isString,
  type JsonObject,
  type JsonValue,
  safeParseJsonObject,
  toJsonValue,
} from '../decode';
import {
  type A2UIComponent,
  type A2UIDataInput,
  type A2UIKeyValueRow,
  type A2UIRecordLike,
  type A2UITone,
  readScalarInput,
  resolveA2UIValue,
  scalarText,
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
} from './a2uiPointer';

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

const TONE_MAP = new Map<string, A2UITone>([
  ['ok', 'ok'],
  ['success', 'ok'],
  ['green', 'ok'],
  ['warn', 'warn'],
  ['warning', 'warn'],
  ['yellow', 'warn'],
  ['amber', 'warn'],
  ['danger', 'danger'],
  ['error', 'danger'],
  ['err', 'danger'],
  ['red', 'danger'],
  ['fail', 'danger'],
  ['info', 'info'],
  ['accent', 'info'],
  ['blue', 'info'],
]);

const BUTTON_VARIANT_MAP = new Map<string, string>([
  ['primary', 'btn btn-sm btn-primary'],
  ['filled', 'btn btn-sm btn-primary'],
  ['danger', 'btn btn-sm btn-danger'],
  ['destructive', 'btn btn-sm btn-danger'],
  ['ghost', 'btn btn-sm btn-ghost'],
  ['text', 'btn btn-sm btn-ghost'],
]);

/**
 * Normalize an A2UI tone/status token into a Fleet badge/card tone.
 */
export function normalizeTone(raw: A2UIDataInput) {
  return TONE_MAP.get(readScalarInput(raw).trim().toLowerCase()) ?? ('neutral' satisfies A2UITone);
}

function resolvePromptField(
  val: JsonValue | undefined,
  dataModel: JsonValue | undefined,
  scopeItem: JsonValue | undefined
) {
  return val === undefined ? '' : scalarText(resolveA2UIValue(val, dataModel, scopeItem)).trim();
}

function resolveContextPrompt(
  ctx: A2UIRecordLike,
  dataModel: JsonValue | undefined,
  scopeItem: JsonValue | undefined
) {
  const keys = Object.keys(ctx);

  if (keys.length === 1 && (keys[0] === 'prompt' || keys[0] === 'value' || keys[0] === 'message')) {
    const single = resolvePromptField(ctx[keys[0]], dataModel, scopeItem);

    if (single) {
      return single;
    }
  }

  return resolvePromptField(ctx.prompt, dataModel, scopeItem);
}

function collectContextPairs(
  ctx: A2UIRecordLike | null,
  dataModel: JsonValue | undefined,
  scopeItem: JsonValue | undefined
) {
  if (!ctx) {
    return [];
  }

  const pairs: string[] = [];

  for (const k of Object.keys(ctx).sort()) {
    const txt = scalarText(resolveA2UIValue(ctx[k], dataModel, scopeItem)).trim();

    if (txt) {
      pairs.push(`${k}=${txt}`);
    }
  }

  return pairs;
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
    resolvePromptField(action.prompt, dataModel, scopeItem) ||
    resolvePromptField(ev.prompt, dataModel, scopeItem) ||
    (ctx ? resolveContextPrompt(ctx, dataModel, scopeItem) : '');

  if (direct) {
    return direct;
  }

  const name = readScalarInput(ev.name).trim();

  if (!name) {
    return '';
  }

  const pairs = collectContextPairs(ctx, dataModel, scopeItem);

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

  return (
    s.toLowerCase().startsWith('data:image/') ||
    (s.startsWith('/v1/assistant/files/') && !s.includes('..'))
  );
}

export function clonePlain(obj: JsonValue | undefined) {
  if (!isJsonObject(obj)) {
    return {} satisfies JsonObject;
  }

  const parsed = safeParseJsonObject(JSON.stringify(obj));

  if (parsed) {
    return parsed;
  }

  const fallback = toJsonValue(obj);

  return isJsonObject(fallback) ? fallback : ({} satisfies JsonObject);
}

export function buttonClassForVariant(variant: JsonValue | undefined) {
  return BUTTON_VARIANT_MAP.get(readScalarInput(variant).trim().toLowerCase()) ?? 'btn btn-sm';
}

export function getComponentKind(comp: A2UIComponent | undefined) {
  return comp ? (comp.component || comp.type || '').trim() : '';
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

function firstCardChildID(byID: ReadonlyMap<string, A2UIComponent>, rootComp: A2UIComponent) {
  if (rootComp.child) {
    const inner = byID.get(rootComp.child);

    if (
      inner &&
      getComponentKind(inner) === 'Column' &&
      Array.isArray(inner.children) &&
      inner.children.length > 0
    ) {
      return inner.children[0] || '';
    }

    return rootComp.child;
  }

  return Array.isArray(rootComp.children) ? rootComp.children[0] || '' : '';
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
  const rootComp = normTitle ? byID.get(rootCompID || '') : undefined;

  if (!rootComp || getComponentKind(rootComp) !== 'Card') {
    return '';
  }

  const candidateID = firstCardChildID(byID, rootComp);
  const cand = candidateID ? byID.get(candidateID) : undefined;

  if (!cand || getComponentKind(cand) !== 'Text') {
    return '';
  }

  const text = isString(cand.text)
    ? cand.text
    : isObjectLike(cand.text)
      ? readScalarInput(cand.text.literalString ?? cand.text.literal)
      : '';

  return text.trim().toLowerCase() === normTitle ? candidateID : '';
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

function pushKeyValue(rows: A2UIKeyValueRow[], k: JsonValue | undefined, v: JsonValue | undefined) {
  const key = scalarText(k).trim();
  const value = scalarText(v).trim();

  if (key || value) {
    rows.push({ key, value });
  }
}

function pushKeyValueScalar(rows: A2UIKeyValueRow[], rawVal: JsonValue | undefined) {
  const txt = scalarText(rawVal).trim();

  if (!txt) {
    return;
  }

  const sep = txt.indexOf(': ');

  if (sep > 0 && sep <= 48) {
    const k = txt.slice(0, sep).trim();
    const v = txt.slice(sep + 2).trim();

    if (k && v) {
      pushKeyValue(rows, k, v);

      return;
    }
  }

  pushKeyValue(rows, '', txt);
}

function pushKeyValueItem(
  rows: A2UIKeyValueRow[],
  item: JsonValue | undefined,
  resolve: (val: A2UIDataInput) => JsonValue | undefined
) {
  if (item === null || item === undefined) {
    return;
  }

  if (isString(item) || isNumber(item) || isBoolean(item)) {
    pushKeyValueScalar(rows, item);

    return;
  }

  if (isJsonArray(item)) {
    if (item.length >= 2) {
      pushKeyValue(rows, resolve(item[0]), resolve(item[1]));
    } else if (item.length === 1) {
      pushKeyValueScalar(rows, resolve(item[0]));
    }

    return;
  }

  if (!isObjectLike(item)) {
    return;
  }

  if ('key' in item || 'label' in item || 'name' in item || 'value' in item) {
    pushKeyValue(rows, resolve(item.key ?? item.label ?? item.name), resolve(item.value));

    return;
  }

  for (const [k, v] of Object.entries(item)) {
    pushKeyValue(rows, k, resolve(v));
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
  const resolve = (val: A2UIDataInput) => resolveA2UIValue(val, dataModel, scopeItem);
  const resolved = resolve(rawItems);

  if (isJsonArray(resolved)) {
    for (const rawItem of resolved) {
      pushKeyValueItem(rows, resolve(rawItem), resolve);
    }
  } else if (isObjectLike(resolved)) {
    for (const [k, v] of Object.entries(resolved)) {
      pushKeyValue(rows, k, resolve(v));
    }
  } else if (resolved !== undefined && resolved !== null) {
    pushKeyValueScalar(rows, resolved);
  }

  return rows;
}
