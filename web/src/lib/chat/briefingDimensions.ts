import {
  getStringProp,
  isJsonArray,
  isJsonObject,
  type JsonObject,
  type JsonValue,
} from '../decode';
import type {
  AttentionKind,
  BriefingBlock,
  BriefingDimension,
  BriefingWorkstream,
} from '../triageTypes';
import type { BadgeVariant } from '../types';

export interface AttentionBadgeInfo {
  label: string;
  variant: BadgeVariant;
  title: string;
}

export interface MinimalBriefingForAttention {
  attention_kind?: string;
  card_kind?: string;
  category?: string;
  urgency?: string;
  severity?: string;
  briefing_state?: string;
  state?: string;
  priority_score?: number;
  priority_reason?: string;
  live_status?: string;
  due_at?: string;
}

const VALID_DIMENSIONS = new Set<string>(['workstream', 'attention', 'source', 'time']);

const EXPLICIT_ATTENTION = {
  needs_you: 'needs_you',
  upcoming: 'upcoming',
  in_progress: 'in_progress',
  waiting_other: 'waiting_other',
  fyi: 'fyi',
  low: 'low',
} as const;

export function isBriefingDimension(raw: string | null | undefined): raw is BriefingDimension {
  return Boolean(raw && VALID_DIMENSIONS.has(raw));
}

function normField(raw: string | undefined) {
  return (raw ?? '').trim().toLowerCase();
}

function parseExplicitAttention(raw: string) {
  if (
    raw === 'needs_you' ||
    raw === 'upcoming' ||
    raw === 'in_progress' ||
    raw === 'waiting_other' ||
    raw === 'fyi' ||
    raw === 'low'
  ) {
    return EXPLICIT_ATTENTION[raw] satisfies AttentionKind;
  }

  return undefined;
}

function isLowAttention(urg: string, score: number) {
  return urg === 'low' || (score > 0 && score < 30);
}

function inferAttentionFromFields(item: MinimalBriefingForAttention) {
  const st = normField(item.briefing_state || item.state);
  const urg = normField(item.urgency);

  if (st === 'needs_input' || urg === 'action') {
    return 'needs_you' satisfies AttentionKind;
  }

  if (isLowAttention(urg, item.priority_score ?? 0)) {
    return 'low' satisfies AttentionKind;
  }

  if (st === 'watching' && normField(item.live_status).includes('replied')) {
    return 'waiting_other' satisfies AttentionKind;
  }

  const cat = normField(item.category);
  const ck = normField(item.card_kind);

  if (cat === 'calendar' || ck === 'meeting') {
    return 'upcoming' satisfies AttentionKind;
  }

  if (cat === 'agent' || ck === 'agent_work') {
    return 'in_progress' satisfies AttentionKind;
  }

  return 'fyi' satisfies AttentionKind;
}

export function resolveAttentionKind(item: MinimalBriefingForAttention) {
  return parseExplicitAttention(normField(item.attention_kind)) ?? inferAttentionFromFields(item);
}

export function isNeedsYou(item: MinimalBriefingForAttention) {
  return resolveAttentionKind(item) === 'needs_you';
}

export function attentionBadgeForItem(item: MinimalBriefingForAttention) {
  const ak = resolveAttentionKind(item);
  const score = item.priority_score ?? 0;
  const reason = item.priority_reason ? `: ${item.priority_reason}` : '';

  if (ak === 'needs_you') {
    if (score >= 80) {
      return {
        label: 'P1',
        variant: 'danger',
        title: `Needs you (${Math.round(score)})${reason}`,
      } satisfies AttentionBadgeInfo;
    }

    return {
      label: 'Needs you',
      variant: 'warn',
      title: `Action needed${reason}`,
    } satisfies AttentionBadgeInfo;
  }

  if (ak === 'upcoming') {
    return {
      label: 'Upcoming',
      variant: 'info',
      title: `Upcoming event${reason}`,
    } satisfies AttentionBadgeInfo;
  }

  if (ak === 'in_progress') {
    return {
      label: 'In progress',
      variant: 'info',
      title: `Active work${reason}`,
    } satisfies AttentionBadgeInfo;
  }

  if (ak === 'waiting_other') {
    return {
      label: 'Waiting',
      variant: 'neutral',
      title: `Waiting on reply${reason}`,
    } satisfies AttentionBadgeInfo;
  }

  return null;
}

export function decodeCardBlocks(raw: JsonValue | undefined) {
  if (!isJsonArray(raw)) {
    return undefined;
  }

  const out: BriefingBlock[] = [];

  for (const entry of raw) {
    if (!isJsonObject(entry)) {
      continue;
    }

    const kind = getStringProp(entry, 'kind').trim();
    const data = isJsonObject(entry.data) ? entry.data : null;

    if (!(kind && data)) {
      continue;
    }

    out.push({
      kind,
      title: getStringProp(entry, 'title') || undefined,
      tone: getStringProp(entry, 'tone') || undefined,
      data,
    });
  }

  return out.length > 0 ? out : undefined;
}

export function decodeUISurface(raw: JsonValue | undefined) {
  if (!isJsonObject(raw)) {
    return undefined;
  }

  return Object.keys(raw).length > 0 ? raw : undefined;
}

function hasItems(value: JsonValue | undefined) {
  return isJsonArray(value) && value.length > 0;
}

function isRenderableRootNode(root: JsonObject) {
  const kind = getStringProp(root, 'component').trim();

  if (!kind) {
    return false;
  }

  switch (kind) {
    case 'Column':
    case 'Row':
    case 'Grid':
      return hasItems(root.children);
    case 'List':
      return (
        hasItems(root.children) ||
        (isJsonObject(root.children) && getStringProp(root.children, 'componentId') !== '')
      );
    case 'Card':
      return getStringProp(root, 'child') !== '' || hasItems(root.children);
    case 'Tabs':
      return hasItems(root.tabItems) || hasItems(root.tabs);
    case 'Accordion':
      return hasItems(root.sections);
    default:
      return true;
  }
}

export function isRenderableBriefingSurface(surface: JsonValue | null | undefined) {
  if (!(isJsonObject(surface) && isJsonArray(surface.components))) {
    return false;
  }

  const comps = surface.components.filter(isJsonObject);

  if (comps.length === 0) {
    return false;
  }

  const rootID = getStringProp(surface, 'root').trim();

  const root =
    (rootID ? comps.find((c) => getStringProp(c, 'id') === rootID) : undefined) ?? comps[0];

  return isRenderableRootNode(root);
}

export function bucketForTimeDimension(dueAt: string | undefined, nowMs: number) {
  if (!dueAt) {
    return { key: 'time:ongoing', label: 'Ongoing', order: 4 };
  }

  const ms = Date.parse(dueAt);

  if (!Number.isFinite(ms)) {
    return { key: 'time:ongoing', label: 'Ongoing', order: 4 };
  }

  const diffMins = (ms - nowMs) / 60_000;

  if (diffMins <= 120) {
    return { key: 'time:imminent', label: 'Imminent (<2h)', order: 0 };
  }

  const now = new Date(nowMs);
  const due = new Date(ms);

  if (
    now.getFullYear() === due.getFullYear() &&
    now.getMonth() === due.getMonth() &&
    now.getDate() === due.getDate()
  ) {
    return { key: 'time:today', label: 'Today', order: 1 };
  }

  if (diffMins <= 7 * 24 * 60) {
    return { key: 'time:week', label: 'This week', order: 2 };
  }

  return { key: 'time:later', label: 'Later', order: 3 };
}

export function attentionBucketMeta(ak: AttentionKind) {
  switch (ak) {
    case 'needs_you':
      return { key: 'att:needs_you', label: 'Needs you', order: 0 };
    case 'upcoming':
      return { key: 'att:upcoming', label: 'Upcoming', order: 1 };
    case 'in_progress':
      return { key: 'att:in_progress', label: 'In progress', order: 2 };
    case 'waiting_other':
      return { key: 'att:waiting_other', label: 'Waiting on others', order: 3 };
    case 'low':
      return { key: 'att:low', label: 'Low priority', order: 5 };
    default:
      return { key: 'att:fyi', label: 'FYI', order: 4 };
  }
}

export function workstreamOrderMap(workstreams?: readonly BriefingWorkstream[]) {
  const map = new Map<string, BriefingWorkstream>();

  for (const ws of workstreams ?? []) {
    if (ws.key) {
      map.set(ws.key.toLowerCase(), ws);
    }
  }

  return map;
}
