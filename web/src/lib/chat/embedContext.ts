import {
  isBoolean,
  isJsonObject,
  isNumber,
  isString,
  type JsonObject,
  type JsonValue,
  toJsonValue,
} from '../decode';

export const EMBED_CONTEXT_MESSAGE_TYPE = 'fleet:embed-context';
export const EMBED_READY_MESSAGE_TYPE = 'fleet:embed-ready';

export type EmbedContextScalar = string | number | boolean;

export interface EmbedContextPayload {
  plugin?: string;
  view?: string;
  title?: string;
  url?: string;
  entity_id?: string;
  summary?: string;
  metadata?: Record<string, EmbedContextScalar>;
}

export interface ParsedEmbedMessage {
  handled: boolean;
  context: EmbedContextPayload | null;
}

export interface EmbedMessageInput {
  origin: string;
  source: MessageEventSource | null;
  data: JsonValue | undefined;
}

function stripControlChars(input: string) {
  let out = '';

  for (const ch of input) {
    const code = ch.charCodeAt(0);

    out += code <= 31 || code === 127 ? ' ' : ch;
  }

  return out;
}

function cleanText(raw: JsonObject[string] | undefined, maxLen: number) {
  if (!isString(raw)) {
    return '';
  }

  const collapsed = stripControlChars(raw).replace(/\s+/g, ' ').trim();

  return collapsed.slice(0, maxLen).trim();
}

function cleanEmbedURL(raw: JsonObject[string] | undefined) {
  const s = cleanText(raw, 512);

  if (!s) {
    return '';
  }

  if (s.startsWith('/')) {
    return s;
  }

  const lower = s.toLowerCase();

  if (lower.startsWith('http://') || lower.startsWith('https://')) {
    return s;
  }

  return '';
}

function cleanMetadataValue(val: JsonObject[string]) {
  if (isString(val)) {
    const sv = cleanText(val, 160);

    return sv ? (sv satisfies EmbedContextScalar) : null;
  }

  if (isBoolean(val) || isNumber(val)) {
    return val satisfies EmbedContextScalar;
  }

  return null;
}

function cleanMetadata(raw: JsonObject[string] | undefined) {
  if (!isJsonObject(raw)) {
    return undefined;
  }

  const out: Record<string, EmbedContextScalar> = {};
  let count = 0;

  for (const [k, v] of Object.entries(raw)) {
    if (count >= 12) {
      break;
    }

    const key = cleanText(k, 64);
    const cleanedVal = key ? cleanMetadataValue(v) : null;

    if (key && cleanedVal !== null) {
      out[key] = cleanedVal;
      count++;
    }
  }

  return count > 0 ? out : undefined;
}

function sanitizeParsedObject(rec: JsonObject) {
  const out: EmbedContextPayload = {};
  const plugin = cleanText(rec.plugin, 64);
  const view = cleanText(rec.view, 64);
  const title = cleanText(rec.title, 200);
  const url = cleanEmbedURL(rec.url);
  const entityID = cleanText(rec.entity_id, 128);
  const summary = cleanText(rec.summary, 600);
  const metadata = cleanMetadata(rec.metadata);

  if (plugin) {
    out.plugin = plugin;
  }

  if (view) {
    out.view = view;
  }

  if (title) {
    out.title = title;
  }

  if (url) {
    out.url = url;
  }

  if (entityID) {
    out.entity_id = entityID;
  }

  if (summary) {
    out.summary = summary;
  }

  if (metadata) {
    out.metadata = metadata;
  }

  if (Object.keys(out).length === 0) {
    return null;
  }

  return out;
}

export function isAllowedEmbedOrigin(origin: string, currentOrigin: string) {
  if (!origin || origin === 'null') {
    return false;
  }

  if (currentOrigin && origin === currentOrigin) {
    return true;
  }

  let parsed: URL;

  try {
    parsed = new URL(origin);
  } catch {
    return false;
  }

  if (parsed.protocol === 'https:') {
    return parsed.hostname === 'datbdo.com' || parsed.hostname.endsWith('.datbdo.com');
  }

  if (parsed.protocol === 'http:') {
    return parsed.hostname === 'localhost' || parsed.hostname === '127.0.0.1';
  }

  return false;
}

export function parseEmbedContextMessage(event: EmbedMessageInput, currentOrigin: string) {
  if (
    typeof window !== 'undefined' &&
    window.parent !== window &&
    event.source &&
    event.source !== window.parent
  ) {
    return { handled: false, context: null } satisfies ParsedEmbedMessage;
  }

  if (!isAllowedEmbedOrigin(event.origin, currentOrigin)) {
    return { handled: false, context: null } satisfies ParsedEmbedMessage;
  }

  const normalized = toJsonValue(event.data);

  if (!isJsonObject(normalized)) {
    return { handled: false, context: null } satisfies ParsedEmbedMessage;
  }

  if (normalized.type !== EMBED_CONTEXT_MESSAGE_TYPE) {
    return { handled: false, context: null } satisfies ParsedEmbedMessage;
  }

  if (normalized.context === null) {
    return { handled: true, context: null } satisfies ParsedEmbedMessage;
  }

  if (!isJsonObject(normalized.context)) {
    return { handled: true, context: null } satisfies ParsedEmbedMessage;
  }

  return {
    handled: true,
    context: sanitizeParsedObject(normalized.context),
  } satisfies ParsedEmbedMessage;
}

export function embedContextKey(ctx: EmbedContextPayload | null) {
  if (!ctx) {
    return '';
  }

  return [
    ctx.plugin ?? '',
    ctx.view ?? '',
    ctx.entity_id ?? '',
    ctx.url ?? '',
    ctx.title ?? '',
  ].join('|');
}

export function formatEmbedContextLabel(ctx: EmbedContextPayload) {
  const scope = [ctx.plugin, ctx.view].filter(Boolean).join('/');
  const primary = ctx.title || ctx.entity_id || ctx.url || 'Embedded view';

  if (scope && primary !== scope) {
    return `${scope}: ${primary}`;
  }

  return primary;
}

export function notifyParentEmbedReady() {
  if (typeof window === 'undefined' || window.parent === window) {
    return;
  }

  try {
    window.parent.postMessage({ type: EMBED_READY_MESSAGE_TYPE }, '*');
  } catch {
    return;
  }
}
