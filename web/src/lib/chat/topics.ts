import type { AttachedSessionSummary, TopicLinkedBriefing } from '../triageTypes';
import type { ChatTopic } from '../types';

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

const TOPIC_COLOR_KEY_PREFIX = 'fleet_topic_color:';
const DRAWER_OPEN_KEY = 'fleet_chat_drawer_open';
const DRAWER_TAB_KEY = 'fleet_chat_drawer_tab';
const DRAWER_WIDTH_KEY = 'fleet_chat_drawer_width';
const MIN_DRAWER_WIDTH = 280;
const MAX_DRAWER_WIDTH = 720;
const DESKTOP_BREAKPOINT = 1100;

export const DEFAULT_CHAT_DRAWER_WIDTH = 360;
export const DEFAULT_MAX_ROUNDS = 1000;

export type ChatDrawerTab = 'briefing' | 'topics' | 'sessions';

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

export interface TopicRecord extends ChatTopic {
  id: string;
  origin?: string;
  continued_from_topic_id?: string;
  closing_summary?: string;
  needs_user?: boolean;
  queued_count?: number;
  active_timers?: number;
  active_run?: TopicActiveRun | null;
  pinned?: boolean;
  incognito?: boolean;
  last_preview?: string;
  model?: string;
  active_sessions?: string[];
  linked_briefings?: TopicLinkedBriefing[];
  attached_sessions?: AttachedSessionSummary[];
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

function isArrayOf<T>(value: readonly T[] | null | undefined): value is readonly T[] {
  return Array.isArray(value);
}

function getLocalStorage() {
  try {
    return 'localStorage' in globalThis ? globalThis.localStorage : null;
  } catch {
    return null;
  }
}

function viewportWidthNow() {
  return 'window' in globalThis ? globalThis.window.innerWidth : 0;
}

export function loadChatDrawerPrefs(
  storage: StorageLike | null = getLocalStorage(),
  viewportWidth: number = viewportWidthNow()
) {
  let tab: ChatDrawerTab = 'briefing';
  let open = false;

  if (storage) {
    const rawTab = (storage.getItem(DRAWER_TAB_KEY) || '').trim().toLowerCase();

    if (rawTab === 'briefing' || rawTab === 'sessions' || rawTab === 'topics') {
      tab = rawTab;
    }

    if (
      viewportWidth >= DESKTOP_BREAKPOINT &&
      (storage.getItem(DRAWER_OPEN_KEY) || '').trim() === '1'
    ) {
      open = true;
    }
  }

  return { open, tab } satisfies ChatDrawerPrefs;
}

export function saveChatDrawerOpen(open: boolean, storage: StorageLike | null = getLocalStorage()) {
  const val: '0' | '1' = open ? '1' : '0';
  storage?.setItem?.(DRAWER_OPEN_KEY, val);

  return val;
}

export function saveChatDrawerTab(tab: string, storage: StorageLike | null = getLocalStorage()) {
  const raw = (tab || '').trim().toLowerCase();
  const norm: ChatDrawerTab = raw === 'topics' || raw === 'sessions' ? raw : 'briefing';
  storage?.setItem?.(DRAWER_TAB_KEY, norm);

  return norm;
}

export function clampChatDrawerWidth(width: number, viewportWidth: number = viewportWidthNow()) {
  const hasViewport = Number.isFinite(viewportWidth) && viewportWidth > 0;

  const maxAllowed = hasViewport
    ? Math.max(
        MIN_DRAWER_WIDTH,
        Math.min(
          MAX_DRAWER_WIDTH,
          viewportWidth >= DESKTOP_BREAKPOINT
            ? viewportWidth - 360
            : Math.floor(viewportWidth * 0.92)
        )
      )
    : MAX_DRAWER_WIDTH;

  const safeWidth = Number.isFinite(width) ? width : DEFAULT_CHAT_DRAWER_WIDTH;

  return Math.round(Math.max(MIN_DRAWER_WIDTH, Math.min(maxAllowed, safeWidth)));
}

export function loadChatDrawerWidth(
  storage: StorageLike | null = getLocalStorage(),
  viewportWidth: number = viewportWidthNow()
) {
  const parsed = Number.parseInt((storage?.getItem(DRAWER_WIDTH_KEY) || '').trim(), 10);

  return clampChatDrawerWidth(
    Number.isFinite(parsed) && parsed > 0 ? parsed : DEFAULT_CHAT_DRAWER_WIDTH,
    viewportWidth
  );
}

export function saveChatDrawerWidth(
  width: number,
  storage: StorageLike | null = getLocalStorage()
) {
  const clamped = clampChatDrawerWidth(width);
  storage?.setItem?.(DRAWER_WIDTH_KEY, String(clamped));

  return clamped;
}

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

export function loadTopicToneOverride(
  topicID: string | null | undefined,
  storage: StorageLike | null = getLocalStorage()
) {
  const id = (topicID || '').trim();

  if (!(id && storage)) {
    return -1;
  }

  const raw = storage.getItem(`${TOPIC_COLOR_KEY_PREFIX}${id}`);

  if (raw === null || raw === '') {
    return -1;
  }

  const n = Number.parseInt(raw, 10);

  return Number.isInteger(n) && n >= 0 && n < TOPIC_COLOR_PALETTE.length ? n : -1;
}

export function saveTopicToneOverride(
  topicID: string | null | undefined,
  toneIndex: number | string | null | undefined,
  storage: StorageLike | null = getLocalStorage()
) {
  const id = (topicID || '').trim();

  if (!(id && storage)) {
    return -1;
  }

  const key = `${TOPIC_COLOR_KEY_PREFIX}${id}`;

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

export function resolveTopicTone(
  topicID: string | null | undefined,
  storage: StorageLike | null = getLocalStorage()
) {
  const override = loadTopicToneOverride(topicID, storage);

  return override >= 0 ? override : topicToneIndex(topicID);
}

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

  if (!/(?:^|\s)\$([a-z][a-z0-9-]*)?$/.test(before)) {
    return null;
  }

  const dollarIdx = before.lastIndexOf('$');

  if (dollarIdx < 0) {
    return null;
  }

  const query = before.slice(dollarIdx + 1);

  if (query !== '' && !/^[a-z][a-z0-9-]*$/.test(query)) {
    return null;
  }

  return { start: dollarIdx, end: pos, query } satisfies TopicTrigger;
}

export function filterTopicsForAutocomplete<T extends TopicRecord>(
  topics: readonly T[] | null | undefined,
  query = ''
) {
  const q = query.trim().toLowerCase();
  const ongoing: T[] = [];
  const archived: T[] = [];

  for (const t of isArrayOf(topics) ? topics : []) {
    const slug = (t.slug || '').toLowerCase();
    const title = (t.title || '').toLowerCase();

    if (q && !slug.includes(q) && !title.includes(q)) {
      continue;
    }

    (t.status === 'ongoing' || !t.status ? ongoing : archived).push(t);
  }

  const score = (t: T) => {
    if (!q) {
      return 0;
    }

    if ((t.slug || '').toLowerCase().startsWith(q)) {
      return 0;
    }

    return (t.title || '').toLowerCase().startsWith(q) ? 1 : 2;
  };

  const byScoreThenUpdated = (a: T, b: T) =>
    score(a) - score(b) || (b.updated_at || '').localeCompare(a.updated_at || '');

  ongoing.sort(byScoreThenUpdated);
  archived.sort(byScoreThenUpdated);

  return { ongoing, archived } satisfies TopicSplitResult<T>;
}

const ATTENTION_PRIORITY = new Map<string, number>([
  ['needs_user', 0],
  ['running', 1],
  ['queued', 2],
  ['waiting_agent', 3],
  ['archived', 5],
  ['done', 6],
]);

export function sortTopicsForDrawer<T extends TopicRecord>(
  topics: readonly T[] | null | undefined
) {
  const ongoing: T[] = [];
  const archived: T[] = [];

  for (const t of isArrayOf(topics) ? topics : []) {
    (t.status === 'ongoing' || !t.status ? ongoing : archived).push(t);
  }

  ongoing.sort((a, b) => {
    const pa = ATTENTION_PRIORITY.get(a.attention_state || '') ?? 4;
    const pb = ATTENTION_PRIORITY.get(b.attention_state || '') ?? 4;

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

const TOPIC_DOT_CLASS = new Map<string, string>([
  ['needs_user', 'topic-dot topic-dot-needs'],
  ['running', 'topic-dot topic-dot-running'],
  ['queued', 'topic-dot topic-dot-queued'],
  ['waiting_agent', 'topic-dot topic-dot-agent'],
  ['archived', 'topic-dot topic-dot-archived'],
  ['done', 'topic-dot topic-dot-archived'],
]);

export function topicDotClass(state: string | null | undefined) {
  return TOPIC_DOT_CLASS.get(state || '') || 'topic-dot topic-dot-open';
}

function formatRunningTopicStatus(run: TopicActiveRun) {
  const activeTools = isArrayOf(run.active_tools) ? run.active_tools : [];

  if (activeTools.length > 1) {
    const names = activeTools
      .slice(0, 2)
      .flatMap((a) => (a.name ? [a.name] : []))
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

  return (run.round || 0) > 1
    ? `Thinking · round ${run.round}/${run.max_rounds || DEFAULT_MAX_ROUNDS}`
    : 'Thinking';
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

  return timers > 1 ? `${timers} scheduled checks` : timers === 1 ? 'Scheduled check' : 'Open';
}

export function formatTopicStatusText(t: Partial<TopicRecord> | null | undefined) {
  if (!t) {
    return '';
  }

  if (t.attention_state === 'needs_user') {
    const n = t.pending_approvals || 0;

    return n > 1 ? `Needs approval (${n})` : n === 1 ? 'Needs approval' : 'Needs action';
  }

  if (t.attention_state === 'running' && t.active_run) {
    return formatRunningTopicStatus(t.active_run);
  }

  return formatStaticTopicStatus(t);
}

export function canMergeTopics(
  source: TopicRecord | null | undefined,
  target: TopicRecord | null | undefined
) {
  if (!(source?.id && target?.id) || source.id === target.id) {
    return false;
  }

  return !(source.attention_state === 'running' && target.attention_state === 'running');
}

export function mergeChannelTopicsSnapshot<T extends TopicRecord>(
  allTopics: readonly T[] | null | undefined,
  channelID: string,
  channelTopics: readonly T[] | null | undefined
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

  return b.ongoingCount - a.ongoingCount || a.channel.localeCompare(b.channel);
}

export function collectDrawerChannelChips(
  topics: readonly TopicRecord[] | null | undefined,
  activeChannel = ''
) {
  const active = activeChannel.trim();
  const byCh = new Map<string, DrawerChannelChip>();

  for (const t of isArrayOf(topics) ? topics : []) {
    const ch = (t.channel_id || '').trim();

    if (!ch || ch === 'events') {
      continue;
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

  return Array.from(byCh.values()).sort((a, b) => compareDrawerChannelChips(a, b, active));
}
