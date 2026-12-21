import { isUnsafeObjectKey, sessionCaps } from '../agents';
import { isNumber, isString, parseJsonObject } from '../decode';
import { buildRepoSuggestions, formatDuration, relTime } from '../format';
import type { AgentSession, PathCatalogEntry, PathsCatalog } from '../types';
import type { StorageLike } from './topics';

export const QUICK_SPAWN_HARNESS_STORAGE_KEY = 'fleet_quick_spawn_harness';
export const QUICK_SPAWN_REPO_STORAGE_KEY = 'fleet_quick_spawn_repo';
export const QUICK_SPAWN_DEVICE_STORAGE_KEY = 'fleet_quick_spawn_device';
export const QUICK_SPAWN_REPO_MAP_STORAGE_KEY = 'fleet_quick_spawn_repo_by_device';

export interface DeviceConfigEntry {
  workspace_dir?: string;
}

export interface QuickSpawnRepoSuggestion {
  value: string;
  name: string;
  pathHint: string;
  label: string;
  detail: string;
  devices: string[];
  last_seen: string;
  use_count: number;
}

export interface BuildQuickSpawnReposOptions {
  device?: string;
  defaultDevices?: readonly string[];
  deviceConfigs?: Readonly<Record<string, DeviceConfigEntry | undefined>>;
}

export interface FollowUpHint {
  canReply: boolean;
  modeLabel: string;
  reason: string;
}

function defaultStorage() {
  try {
    return typeof localStorage !== 'undefined' ? localStorage : null;
  } catch {
    return null;
  }
}

/**
 * Load per-device quick-spawn repo overrides from storage while guarding against prototype pollution.
 */
export function loadSavedRepoByDevice(storage: StorageLike | null = defaultStorage()) {
  if (!storage) {
    return {};
  }

  try {
    const raw = storage.getItem(QUICK_SPAWN_REPO_MAP_STORAGE_KEY);

    if (!raw) {
      return {};
    }

    const parsed = parseJsonObject(raw);

    if (!parsed) {
      return {};
    }

    const clean: Record<string, string> = {};

    for (const [k, v] of Object.entries(parsed)) {
      if (!isUnsafeObjectKey(k) && isString(v)) {
        clean[k] = v;
      }
    }

    return clean;
  } catch {
    return {};
  }
}

/**
 * Persist per-device quick-spawn repo overrides to storage.
 */
export function saveSavedRepoByDevice(
  storage: StorageLike | null,
  map: Readonly<Record<string, string>> | null | undefined
) {
  if (!storage?.setItem) {
    return;
  }

  try {
    storage.setItem(QUICK_SPAWN_REPO_MAP_STORAGE_KEY, JSON.stringify(map || {}));
  } catch {
    return;
  }
}

function extractRepoBasename(pathStr: string | null | undefined) {
  const parts = (pathStr || '')
    .trim()
    .split(/[\\/]+/)
    .filter(Boolean);

  return parts.length > 0 ? parts[parts.length - 1] : '';
}

function trimStr(val: string | undefined) {
  return (val || '').trim();
}

function normalizeDeviceConfigs(
  deviceConfigs: Readonly<Record<string, DeviceConfigEntry | undefined>>
) {
  const out: { [device: string]: { workspace_dir?: string } } = {};

  for (const [dev, cfg] of Object.entries(deviceConfigs)) {
    if (cfg) {
      out[dev] = cfg;
    }
  }

  return out;
}

function addDeviceRepoEntry(
  byValue: Map<string, QuickSpawnRepoSuggestion>,
  p: PathCatalogEntry,
  selectedDev: string,
  devHasWS: boolean
) {
  const val = trimStr((devHasWS && p.subpath) || p.tilde_path || p.path);

  if (!val) {
    return;
  }

  const name = trimStr(p.repo) || extractRepoBasename(val) || val;
  const fullPath = trimStr(p.tilde_path || p.path) || val;
  const pathHint = fullPath !== name ? fullPath : '';
  const existing = byValue.get(val);

  if (!existing) {
    byValue.set(val, {
      value: val,
      name,
      pathHint,
      label: name,
      detail: fullPath,
      devices: [selectedDev],
      last_seen: p.last_seen || '',
      use_count: p.use_count || 1,
    });

    return;
  }

  existing.use_count += p.use_count || 1;

  if (p.last_seen && p.last_seen > existing.last_seen) {
    existing.last_seen = p.last_seen;
  }

  if (!existing.pathHint && pathHint) {
    existing.pathHint = pathHint;
  }
}

function compareQuickSpawnRepos(a: QuickSpawnRepoSuggestion, b: QuickSpawnRepoSuggestion) {
  if (a.last_seen !== b.last_seen) {
    return a.last_seen > b.last_seen ? -1 : 1;
  }

  if (a.use_count !== b.use_count) {
    return b.use_count - a.use_count;
  }

  return a.name.localeCompare(b.name);
}

/**
 * Build directory suggestions strictly scoped to the chosen machine (or pooled for Auto).
 */
export function buildQuickSpawnRepos(
  catalog: Partial<PathsCatalog> | null | undefined,
  { device = '', defaultDevices = [], deviceConfigs = {} }: BuildQuickSpawnReposOptions = {}
) {
  const selectedDev = device.trim();

  if (!selectedDev) {
    const targets = defaultDevices.filter(Boolean);
    const paths = Array.isArray(catalog?.paths) ? catalog.paths : [];

    const scopedCatalog: Partial<PathsCatalog> =
      targets.length > 0
        ? { ...catalog, paths: paths.filter((p) => targets.includes(p.device)) }
        : catalog || {};

    return buildRepoSuggestions(scopedCatalog, targets, normalizeDeviceConfigs(deviceConfigs)).map(
      (item) => {
        const name = item.repo.trim() || extractRepoBasename(item.value) || item.value;
        const rawPath = item.value.trim();
        const pathHint = rawPath !== name ? rawPath : '';

        return {
          value: item.value,
          name,
          pathHint,
          label: name,
          detail: item.detail || item.value,
          devices: Array.isArray(item.devices) ? item.devices : [],
          last_seen: item.last_seen || '',
          use_count: item.use_count || 1,
        } satisfies QuickSpawnRepoSuggestion;
      }
    );
  }

  const entries = (Array.isArray(catalog?.paths) ? catalog.paths : []).filter((p) =>
    Boolean(p.path)
  );

  const devHasWS = Boolean(deviceConfigs[selectedDev]?.workspace_dir);
  const byValue = new Map<string, QuickSpawnRepoSuggestion>();

  for (const p of entries) {
    if (p.device === selectedDev) {
      addDeviceRepoEntry(byValue, p, selectedDev, devHasWS);
    }
  }

  return Array.from(byValue.values()).sort(compareQuickSpawnRepos);
}

/**
 * Format the latest activity/status preview string for an agent session.
 */
export function formatSessionLatestText(item: Partial<AgentSession> | null | undefined) {
  if (!item) {
    return '';
  }

  const pa = item.pending_action;

  if (pa && (pa.tool || pa.detail)) {
    const tool = pa.tool ? `${pa.tool}: ` : '';

    return `${tool}${pa.detail || ''}`.trim();
  }

  const lp = item.live_progress;

  if (lp && (lp.phase || lp.recent_text || lp.last_error)) {
    return (lp.last_error || lp.phase || lp.recent_text || '').trim();
  }

  if (item.last_assistant) {
    return item.last_assistant.trim();
  }

  return (item.summary || '').trim();
}

/**
 * Format an immediate chat prompt referencing a Fleet session for Ask in Chat.
 */
export function formatAskInChatPrompt(session: Partial<AgentSession> | null | undefined) {
  const s = session || {};
  const label = s.name || s.title || s.session_id || 'session';
  const target = s.device && s.name ? `${s.device}/${s.name}` : s.session_id || label;
  const repoPart = s.repo ? ` in ${s.repo}${s.branch ? `@${s.branch}` : ''}` : '';
  const latest = formatSessionLatestText(s);
  const tail = latest ? ` Latest: ${latest.slice(0, 180)}` : '';

  return `Check Fleet session ${target} (${s.harness || 'agent'}:${s.backend || 'rex'}, state=${s.state || 'unknown'}${repoPart}, id=${s.session_id || ''}).${tail}`;
}

/**
 * Determine whether quick follow-up is supported right now and describe its delivery mode.
 */
export function formatFollowUpHint(session: Partial<AgentSession> | null | undefined) {
  const s = session || {};
  const st = (s.state || '').toLowerCase();

  if (!s.live || st === 'closed' || st === 'exited') {
    return {
      canReply: false,
      modeLabel: 'closed',
      reason: 'Session is closed',
    } satisfies FollowUpHint;
  }

  if (st === 'waiting_permission' || st === 'waiting_question') {
    return {
      canReply: false,
      modeLabel: 'waiting',
      reason: 'Waiting on approval or answer',
    } satisfies FollowUpHint;
  }

  const caps = sessionCaps(s);

  if (st === 'working') {
    if (caps.steer_mid_turn?.ok) {
      return { canReply: true, modeLabel: 'steer / queue', reason: '' } satisfies FollowUpHint;
    }

    if (caps.queue_while_busy?.ok) {
      return { canReply: true, modeLabel: 'will queue', reason: '' } satisfies FollowUpHint;
    }

    return {
      canReply: false,
      modeLabel: 'busy',
      reason: caps.queue_while_busy?.reason || 'Busy mid-turn',
    } satisfies FollowUpHint;
  }

  if (caps.follow_up_idle?.ok) {
    return {
      canReply: true,
      modeLabel: `will wake (${caps.follow_up_idle.via || 'idle'})`,
      reason: '',
    } satisfies FollowUpHint;
  }

  return {
    canReply: false,
    modeLabel: 'unavailable',
    reason: caps.follow_up_idle?.reason || 'Follow-up unsupported',
  } satisfies FollowUpHint;
}

/**
 * Map a session record to its drawer status dot CSS class.
 */
export function sessionStatusDotClass(s: Partial<AgentSession> | null | undefined) {
  if (!s?.live || s.state === 'closed' || s.state === 'exited') {
    return 'topic-dot topic-dot-archived';
  }

  if (s.state === 'waiting_permission' || s.state === 'waiting_question') {
    return 'topic-dot topic-dot-needs';
  }

  if (s.state === 'working' || s.state === 'waiting_process') {
    return 'topic-dot topic-dot-running';
  }

  return 'topic-dot topic-dot-open';
}

/**
 * Format compact age/waiting duration string for a session card.
 */
export function sessionMetaAgeText(
  s: Partial<AgentSession> | null | undefined,
  nowMs: number = Date.now()
) {
  const isWait = Boolean(s && (s.state === 'waiting_permission' || s.state === 'waiting_question'));

  const secs =
    isWait && s && isNumber(s.waiting_seconds) ? s.waiting_seconds : s?.state_age_seconds;

  if (isNumber(secs) && secs > 0) {
    return formatDuration(secs);
  }

  return relTime(s?.updated_at, nowMs);
}
