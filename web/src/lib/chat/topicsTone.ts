import type { AttachedSessionSummary, TopicLinkedBriefing } from '../triageTypes';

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
export const CHAT_DRAWER_WIDTH_STORAGE_KEY = 'fleet_chat_drawer_width';
export const DEFAULT_CHAT_DRAWER_WIDTH = 360;
export const MIN_CHAT_DRAWER_WIDTH = 280;
export const MAX_CHAT_DRAWER_WIDTH = 720;
export const DESKTOP_DRAWER_BREAKPOINT = 1100;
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

export interface TopicRecord {
  id: string;
  channel_id?: string;
  slug?: string;
  title?: string;
  status?: string;
  origin?: string;
  continued_from_topic_id?: string;
  closing_summary?: string;
  attention_state?: string;
  approval_policy?: string;
  needs_user?: boolean;
  pending_approvals?: number;
  queued_count?: number;
  active_timers?: number;
  active_run?: TopicActiveRun | null;
  pinned?: boolean;
  incognito?: boolean;
  updated_at?: string;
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

export interface SlashMergeResult {
  sourceSlug: string;
  targetSlug: string;
}

export interface TopicToneTarget {
  dataset?: Record<string, string | undefined>;
}

function defaultTopicStorage() {
  try {
    return typeof localStorage !== 'undefined' ? localStorage : null;
  } catch {
    return null;
  }
}

/**
 * Load persisted unified drawer preferences (desktop restores open state; mobile/tablet starts closed).
 */
export function loadChatDrawerPrefs(
  storage: StorageLike | null = defaultTopicStorage(),
  viewportWidth: number = typeof window !== 'undefined' ? window.innerWidth : 0
) {
  let tab: ChatDrawerTab = 'briefing';
  let open = false;

  if (storage) {
    const rawTab = (storage.getItem(CHAT_DRAWER_TAB_STORAGE_KEY) || '').trim().toLowerCase();

    if (rawTab === 'briefing' || rawTab === 'sessions' || rawTab === 'topics') {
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
 * Persist unified drawer active tab ("briefing" | "topics" | "sessions").
 */
export function saveChatDrawerTab(
  tab: string,
  storage: StorageLike | null = defaultTopicStorage()
) {
  const raw = (tab || '').trim().toLowerCase();

  let norm: ChatDrawerTab = 'briefing';

  if (raw === 'topics' || raw === 'sessions') {
    norm = raw;
  }

  storage?.setItem?.(CHAT_DRAWER_TAB_STORAGE_KEY, norm);

  return norm;
}

/**
 * Clamp the chat drawer width within sensible min/max bounds for the current viewport.
 */
export function clampChatDrawerWidth(
  width: number,
  viewportWidth: number = typeof window !== 'undefined' ? window.innerWidth : 0
) {
  const hasViewport = Number.isFinite(viewportWidth) && viewportWidth > 0;

  const maxAllowed = hasViewport
    ? Math.max(
        MIN_CHAT_DRAWER_WIDTH,
        Math.min(
          MAX_CHAT_DRAWER_WIDTH,
          viewportWidth >= DESKTOP_DRAWER_BREAKPOINT
            ? viewportWidth - 360
            : Math.floor(viewportWidth * 0.92)
        )
      )
    : MAX_CHAT_DRAWER_WIDTH;

  const safeWidth = Number.isFinite(width) ? width : DEFAULT_CHAT_DRAWER_WIDTH;

  return Math.round(Math.max(MIN_CHAT_DRAWER_WIDTH, Math.min(maxAllowed, safeWidth)));
}

/**
 * Load persisted chat drawer width clamped to the current viewport.
 */
export function loadChatDrawerWidth(
  storage: StorageLike | null = defaultTopicStorage(),
  viewportWidth: number = typeof window !== 'undefined' ? window.innerWidth : 0
) {
  const raw = (storage?.getItem(CHAT_DRAWER_WIDTH_STORAGE_KEY) || '').trim();

  if (!raw) {
    return clampChatDrawerWidth(DEFAULT_CHAT_DRAWER_WIDTH, viewportWidth);
  }

  const parsed = Number.parseInt(raw, 10);

  if (!Number.isFinite(parsed) || parsed <= 0) {
    return clampChatDrawerWidth(DEFAULT_CHAT_DRAWER_WIDTH, viewportWidth);
  }

  return clampChatDrawerWidth(parsed, viewportWidth);
}

/**
 * Persist chat drawer width after clamping.
 */
export function saveChatDrawerWidth(
  width: number,
  storage: StorageLike | null = defaultTopicStorage()
) {
  const clamped = clampChatDrawerWidth(width);

  storage?.setItem?.(CHAT_DRAWER_WIDTH_STORAGE_KEY, String(clamped));

  return clamped;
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
