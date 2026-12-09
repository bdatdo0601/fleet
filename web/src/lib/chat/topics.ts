/**
 * Pure topic helpers: tone palette & overrides, drawer preferences, autocomplete triggers/filtering,
 * sorting, status formatting, merge validation, and cross-channel aggregation.
 */

export interface TopicPaletteEntry {
  readonly id: number;
  readonly label: string;
}

export const TOPIC_COLOR_PALETTE: readonly TopicPaletteEntry[] = [
  { id: 0, label: 'Blue' },
  { id: 1, label: 'Teal' },
  { id: 2, label: 'Violet' },
  { id: 3, label: 'Amber' },
  { id: 4, label: 'Green' },
  { id: 5, label: 'Rose' },
  { id: 6, label: 'Sky' },
  { id: 7, label: 'Indigo' },
  { id: 8, label: 'Plum' },
  { id: 9, label: 'Coral' },
];

export const TOPIC_COLOR_STORAGE_PREFIX = 'fleet_topic_color:';
export const CHAT_DRAWER_OPEN_STORAGE_KEY = 'fleet_chat_drawer_open';
export const CHAT_DRAWER_TAB_STORAGE_KEY = 'fleet_chat_drawer_tab';
export const DESKTOP_DRAWER_BREAKPOINT = 1100;

export type ChatDrawerTab = 'topics' | 'sessions' | 'jobs';

export interface ChatDrawerPrefs {
  open: boolean;
  tab: ChatDrawerTab;
}

export interface StorageLike {
  getItem(key: string): string | null;
  setItem?(key: string, value: string): void;
  removeItem?(key: string): void;
}

export interface TopicActiveTool {
  name?: string;
}

export interface TopicActiveRun {
  phase?: string;
  model?: string;
  round?: number;
  max_rounds?: number;
  tool_name?: string;
  active_tools?: readonly TopicActiveTool[];
}

export interface TopicRecord {
  id: string;
  channel_id?: string;
  slug?: string;
  title?: string;
  status?: string;
  attention_state?: string;
  needs_user?: boolean;
  pending_approvals?: number;
  queued_count?: number;
  active_timers?: number;
  active_run?: TopicActiveRun | null;
  pinned?: boolean;
  updated_at?: string;
  last_preview?: string;
  model?: string;
}

export interface TopicTrigger {
  start: number;
  end: number;
  query: string;
}

export interface TopicSplitResult<T extends TopicRecord = TopicRecord> {
  ongoing: T[];
  archived: T[];
}

export interface DrawerChannelChip {
  channel: string;
  ongoingCount: number;
  hasNeeds: boolean;
  hasRunning: boolean;
  totalCount: number;
}

export interface SlashMergeResult {
  sourceSlug: string;
  targetSlug: string;
}

function defaultTopicStorage() {
  try {
    return typeof localStorage !== 'undefined' ? localStorage : null;
  } catch {
    return null;
  }
}

function isArrayOf<T>(value: readonly T[] | null | undefined): value is readonly T[] {
  return Array.isArray(value);
}

/**
 * Load persisted unified drawer preferences (desktop restores open state; mobile/tablet starts closed).
 */
export function loadChatDrawerPrefs(
  storage: StorageLike | null = defaultTopicStorage(),
  viewportWidth: number = typeof window !== 'undefined' ? window.innerWidth : 0
) {
  let tab: ChatDrawerTab = 'topics';
  let open = false;

  if (storage) {
    const rawTab = (storage.getItem(CHAT_DRAWER_TAB_STORAGE_KEY) || '').trim().toLowerCase();

    if (rawTab === 'sessions' || rawTab === 'topics' || rawTab === 'jobs') {
      tab = rawTab;
    }

    const rawOpen = (storage.getItem(CHAT_DRAWER_OPEN_STORAGE_KEY) || '').trim();

    if (viewportWidth >= DESKTOP_DRAWER_BREAKPOINT && rawOpen === '1') {
      open = true;
    }
  }

  return { open, tab } satisfies ChatDrawerPrefs;
}

/**
 * Persist unified drawer open/closed preference.
 */
export function saveChatDrawerOpen(
  open: boolean,
  storage: StorageLike | null = defaultTopicStorage()
) {
  const val: '0' | '1' = open ? '1' : '0';

  storage?.setItem?.(CHAT_DRAWER_OPEN_STORAGE_KEY, val);

  return val;
}

/**
 * Persist unified drawer active tab ("topics" | "sessions" | "jobs").
 */
export function saveChatDrawerTab(
  tab: string,
  storage: StorageLike | null = defaultTopicStorage()
) {
  const raw = (tab || '').trim().toLowerCase();
  const norm: ChatDrawerTab = raw === 'sessions' ? 'sessions' : raw === 'jobs' ? 'jobs' : 'topics';

  storage?.setItem?.(CHAT_DRAWER_TAB_STORAGE_KEY, norm);

  return norm;
}

/**
 * Compute a deterministic palette tone index (0..9) from a topic ID.
 */
export function topicToneIndex(topicID: string | null | undefined) {
  const id = (topicID || '').trim();

  if (!id) {
    return -1;
  }

  let h = 0x81_1c_9d_c5;

  for (let i = 0; i < id.length; i++) {
    h ^= id.charCodeAt(i);
    h = Math.imul(h, 0x01_00_01_93);
  }

  return (h >>> 0) % TOPIC_COLOR_PALETTE.length;
}

/**
 * Load an explicit user-picked topic tone override (0..9), or -1 if unset.
 */
export function loadTopicToneOverride(
  topicID: string | null | undefined,
  storage: StorageLike | null = defaultTopicStorage()
) {
  const id = (topicID || '').trim();

  if (!(id && storage)) {
    return -1;
  }

  const raw = storage.getItem(`${TOPIC_COLOR_STORAGE_PREFIX}${id}`);

  if (raw === null || raw === '') {
    return -1;
  }

  const n = Number.parseInt(raw, 10);

  if (!Number.isInteger(n) || n < 0 || n >= TOPIC_COLOR_PALETTE.length) {
    return -1;
  }

  return n;
}

/**
 * Persist or clear (pass null/-1) a user-picked topic tone override.
 */
export function saveTopicToneOverride(
  topicID: string | null | undefined,
  toneIndex: number | string | null | undefined,
  storage: StorageLike | null = defaultTopicStorage()
) {
  const id = (topicID || '').trim();

  if (!(id && storage)) {
    return -1;
  }

  const key = `${TOPIC_COLOR_STORAGE_PREFIX}${id}`;

  if (toneIndex === null || toneIndex === undefined || toneIndex === '' || Number(toneIndex) < 0) {
    storage.removeItem?.(key);

    return -1;
  }

  const n = Number.parseInt(String(toneIndex), 10);

  if (!Number.isInteger(n) || n < 0 || n >= TOPIC_COLOR_PALETTE.length) {
    return -1;
  }

  storage.setItem?.(key, String(n));

  return n;
}

/**
 * Resolve the active tone index (override when set, otherwise deterministic hash).
 */
export function resolveTopicTone(
  topicID: string | null | undefined,
  storage: StorageLike | null = defaultTopicStorage()
) {
  const override = loadTopicToneOverride(topicID, storage);

  return override >= 0 ? override : topicToneIndex(topicID);
}

export interface TopicToneTarget {
  dataset?: Record<string, string | undefined>;
}

/**
 * Apply or clear `data-topic-tone` on a DOM element for the given topic ID.
 */
export function applyTopicTone(
  node: TopicToneTarget | null | undefined,
  topicID: string | null | undefined,
  storage: StorageLike | null = defaultTopicStorage()
) {
  if (!node?.dataset) {
    return -1;
  }

  const tone = resolveTopicTone(topicID, storage);

  if (tone >= 0) {
    node.dataset.topicTone = String(tone);
  } else {
    delete node.dataset.topicTone;
  }

  return tone;
}

/**
 * Detect an active `$slug` topic autocomplete trigger before the caret.
 * Ignores currency (`$50`), uppercase env vars (`$HOME`), and code spans.
 */
export function findTopicTrigger(text: string | null | undefined, cursorPos?: number) {
  const src = text || '';
  const pos = Math.max(0, Math.min(cursorPos ?? src.length, src.length));
  const before = src.slice(0, pos);

  if ((before.match(/```/g) || []).length % 2 === 1) {
    return null;
  }

  const lastFence = before.lastIndexOf('```');
  const afterFence = lastFence >= 0 ? before.slice(lastFence + 3) : before;

  if ((afterFence.match(/`/g) || []).length % 2 === 1) {
    return null;
  }

  const match = /(?:^|\s)\$([a-z][a-z0-9-]*)?$/.exec(before);

  if (!match) {
    return null;
  }

  const dollarIdx = before.lastIndexOf('$');

  if (dollarIdx < 0) {
    return null;
  }

  const afterDollar = before.slice(dollarIdx + 1);

  if (afterDollar !== '' && !/^[a-z][a-z0-9-]*$/.test(afterDollar)) {
    return null;
  }

  return {
    start: dollarIdx,
    end: pos,
    query: afterDollar,
  } satisfies TopicTrigger;
}

/**
 * Filter channel topics for `$` autocomplete, prioritizing ongoing topics ahead of archived/done ones.
 */
export function filterTopicsForAutocomplete<T extends TopicRecord>(
  topics: readonly T[] | null | undefined,
  query: string = ''
) {
  const q = query.trim().toLowerCase();
  const list = isArrayOf(topics) ? topics : [];

  const matches = (t: T) => {
    if (!q) {
      return true;
    }

    const slug = (t.slug || '').toLowerCase();
    const title = (t.title || '').toLowerCase();

    return slug.includes(q) || title.includes(q);
  };

  const score = (t: T) => {
    if (!q) {
      return 0;
    }

    const slug = (t.slug || '').toLowerCase();

    if (slug.startsWith(q)) {
      return 0;
    }

    if ((t.title || '').toLowerCase().startsWith(q)) {
      return 1;
    }

    return 2;
  };

  const ongoing: T[] = [];
  const archived: T[] = [];

  for (const t of list) {
    if (!matches(t)) {
      continue;
    }

    if (t.status === 'ongoing' || !t.status) {
      ongoing.push(t);
    } else {
      archived.push(t);
    }
  }

  const byScoreThenUpdated = (a: T, b: T) => {
    const sc = score(a) - score(b);

    if (sc !== 0) {
      return sc;
    }

    return (b.updated_at || '').localeCompare(a.updated_at || '');
  };

  ongoing.sort(byScoreThenUpdated);
  archived.sort(byScoreThenUpdated);

  return { ongoing, archived } satisfies TopicSplitResult<T>;
}

function attentionPriority(state: string | undefined) {
  switch (state) {
    case 'needs_user':
      return 0;
    case 'running':
      return 1;
    case 'queued':
      return 2;
    case 'waiting_agent':
      return 3;
    case 'archived':
      return 5;
    case 'done':
      return 6;
    default:
      return 4;
  }
}

/**
 * Split and sort topics for the slide-in drawer: ongoing sorted by attention priority then pin/recency.
 */
export function sortTopicsForDrawer<T extends TopicRecord>(
  topics: readonly T[] | null | undefined
) {
  const list = isArrayOf(topics) ? topics : [];
  const ongoing: T[] = [];
  const archived: T[] = [];

  for (const t of list) {
    if (t.status === 'ongoing' || !t.status) {
      ongoing.push(t);
    } else {
      archived.push(t);
    }
  }

  ongoing.sort((a, b) => {
    const pa = attentionPriority(a.attention_state);
    const pb = attentionPriority(b.attention_state);

    if (pa !== pb) {
      return pa - pb;
    }

    if (Boolean(a.pinned) !== Boolean(b.pinned)) {
      return a.pinned ? -1 : 1;
    }

    return (b.updated_at || '').localeCompare(a.updated_at || '');
  });
  archived.sort((a, b) => (b.updated_at || '').localeCompare(a.updated_at || ''));

  return { ongoing, archived } satisfies TopicSplitResult<T>;
}

/**
 * Map a topic attention_state string to CSS status dot classes.
 */
export function topicDotClass(state: string | null | undefined) {
  switch (state) {
    case 'needs_user':
      return 'topic-dot topic-dot-needs';
    case 'running':
      return 'topic-dot topic-dot-running';
    case 'queued':
      return 'topic-dot topic-dot-queued';
    case 'waiting_agent':
      return 'topic-dot topic-dot-agent';
    case 'archived':
    case 'done':
      return 'topic-dot topic-dot-archived';
    default:
      return 'topic-dot topic-dot-open';
  }
}

function formatRunningTopicStatus(run: TopicActiveRun) {
  const activeTools = isArrayOf(run.active_tools) ? run.active_tools : [];

  if (activeTools.length > 1) {
    const names = activeTools
      .slice(0, 2)
      .map((a) => a.name)
      .filter((n): n is string => Boolean(n))
      .join(', ');

    return `Running ${activeTools.length} tools${names ? `: ${names}` : ''}`;
  }

  if (activeTools.length === 1 && activeTools[0]?.name) {
    return `Calling ${activeTools[0].name}`;
  }

  if (run.tool_name) {
    return `Calling ${run.tool_name}`;
  }

  if (run.phase === 'streaming') {
    return 'Writing';
  }

  if (!run.model || run.phase === 'routing') {
    return 'Routing';
  }

  if ((run.round || 0) > 1) {
    return `Thinking · round ${run.round}/${run.max_rounds || 60}`;
  }

  return 'Thinking';
}

function formatStaticTopicStatus(t: Partial<TopicRecord>) {
  if (t.attention_state === 'queued') {
    return `${t.queued_count || 1} queued`;
  }

  if (t.attention_state === 'waiting_agent') {
    return 'Waiting on agent';
  }

  if (t.status === 'archived') {
    return 'Archived';
  }

  if (t.status === 'done') {
    return 'Done';
  }

  const timers = t.active_timers || 0;

  if (timers > 0) {
    return timers > 1 ? `${timers} scheduled checks` : 'Scheduled check';
  }

  return 'Open';
}

/**
 * Format human-readable status text for a topic card in the drawer.
 */
export function formatTopicStatusText(t: Partial<TopicRecord> | null | undefined) {
  if (!t) {
    return '';
  }

  if (t.attention_state === 'needs_user') {
    const n = t.pending_approvals || 0;

    if (n > 0) {
      return n > 1 ? `Needs approval (${n})` : 'Needs approval';
    }

    return 'Needs action';
  }

  if (t.attention_state === 'running' && t.active_run) {
    return formatRunningTopicStatus(t.active_run);
  }

  return formatStaticTopicStatus(t);
}

/**
 * Return true when source topic can be merged into target topic.
 */
export function canMergeTopics(
  source: TopicRecord | null | undefined,
  target: TopicRecord | null | undefined
) {
  if (!(source?.id && target?.id) || source.id === target.id) {
    return false;
  }

  if (source.channel_id && target.channel_id && source.channel_id !== target.channel_id) {
    return false;
  }

  const sBusy = source.attention_state === 'running';
  const tBusy = target.attention_state === 'running';

  return !(sBusy && tBusy);
}

/**
 * Replace a single channel's snapshot inside the aggregated cross-channel topics array.
 */
export function mergeChannelTopicsSnapshot<T extends TopicRecord, U extends TopicRecord = T>(
  allTopics: readonly T[] | null | undefined,
  channelID: string,
  channelTopics: readonly U[] | null | undefined
) {
  const ch = channelID.trim();

  const kept = (isArrayOf(allTopics) ? allTopics : []).filter(
    (t) => (t.channel_id || '').trim() !== ch
  );

  const next = (isArrayOf(channelTopics) ? channelTopics : []).map((t) => ({
    ...t,
    channel_id: t.channel_id || ch,
  }));

  return [...kept, ...next];
}

function accumulateTopicChip(byCh: Map<string, DrawerChannelChip>, t: TopicRecord) {
  const ch = (t.channel_id || '').trim();

  if (!ch || ch === 'events') {
    return;
  }

  let rec = byCh.get(ch);

  if (!rec) {
    rec = { channel: ch, ongoingCount: 0, hasNeeds: false, hasRunning: false, totalCount: 0 };
    byCh.set(ch, rec);
  }

  rec.totalCount += 1;

  if (t.status === 'ongoing' || !t.status) {
    rec.ongoingCount += 1;
    rec.hasNeeds = rec.hasNeeds || t.attention_state === 'needs_user';
    rec.hasRunning =
      rec.hasRunning || t.attention_state === 'running' || t.attention_state === 'queued';
  }
}

function compareDrawerChannelChips(a: DrawerChannelChip, b: DrawerChannelChip, active: string) {
  const aActive = a.channel === active ? 0 : 1;
  const bActive = b.channel === active ? 0 : 1;

  if (aActive !== bActive) {
    return aActive - bActive;
  }

  if (a.hasNeeds !== b.hasNeeds) {
    return a.hasNeeds ? -1 : 1;
  }

  if (a.hasRunning !== b.hasRunning) {
    return a.hasRunning ? -1 : 1;
  }

  if (a.ongoingCount !== b.ongoingCount) {
    return b.ongoingCount - a.ongoingCount;
  }

  return a.channel.localeCompare(b.channel);
}

/**
 * Collect ordered per-channel summary chips from an aggregated topic list.
 */
export function collectDrawerChannelChips(
  topics: readonly TopicRecord[] | null | undefined,
  activeChannel: string = ''
) {
  const active = activeChannel.trim();
  const byCh = new Map<string, DrawerChannelChip>();

  for (const t of isArrayOf(topics) ? topics : []) {
    accumulateTopicChip(byCh, t);
  }

  const list = Array.from(byCh.values());
  list.sort((a, b) => compareDrawerChannelChips(a, b, active));

  return list;
}

/**
 * Parse `/merge $src $dst` or `/merge $dst` slash commands.
 */
export function parseSlashMerge(text: string | null | undefined) {
  const parts = (text || '').trim().split(/\s+/).filter(Boolean);

  if (parts.length < 2 || parts.length > 3 || parts[0].toLowerCase() !== '/merge') {
    return null;
  }

  const cleanTok = (tok: string) => tok.replace(/^\$/, '').trim().toLowerCase();

  if (parts.length === 2) {
    const dst = cleanTok(parts[1]);

    return dst ? ({ sourceSlug: '', targetSlug: dst } satisfies SlashMergeResult) : null;
  }

  const src = cleanTok(parts[1]);
  const dst = cleanTok(parts[2]);

  if (!(src && dst) || src === dst) {
    return null;
  }

  return { sourceSlug: src, targetSlug: dst } satisfies SlashMergeResult;
}
