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
