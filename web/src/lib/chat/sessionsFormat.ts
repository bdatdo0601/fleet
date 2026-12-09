import { isNumber, isString, parseJsonObject } from '../decode';
import { formatDuration, relTime } from './format';
import {
  type AgentSessionRecord,
  type BuildQuickSpawnReposOptions,
  type DeviceConfigEntry,
  type FollowUpHint,
  type PathCatalogEntry,
  type PathsCatalog,
  QUICK_SPAWN_REPO_MAP_STORAGE_KEY,
  type QuickSpawnRepoSuggestion,
  type SessionCapabilities,
} from './sessionsTypes';
import type { StorageLike } from './topics';

const FORBIDDEN_RECORD_KEYS = new Set(['__proto__', 'constructor', 'prototype']);

function isArrayOf<T>(value: readonly T[] | null | undefined): value is readonly T[] {
  return Array.isArray(value);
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
      if (!FORBIDDEN_RECORD_KEYS.has(k) && isString(v)) {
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

interface PooledRepoAcc {
  value: string;
  repo: string;
  subpath: string;
  path: string;
  devices: Set<string>;
  matchesTarget: boolean;
  last_seen: string;
  use_count: number;
  sampleDetail: string;
}

interface PooledRepoSuggestion extends Omit<PooledRepoAcc, 'devices'> {
  devices: string[];
  label: string;
  detail: string;
}

function resolvePooledEntryValue(
  p: PathCatalogEntry,
  hasTargets: boolean,
  allHaveWS: boolean,
  deviceConfigs: Readonly<Record<string, DeviceConfigEntry | undefined>>
) {
  if (hasTargets) {
    return allHaveWS && p.subpath ? p.subpath : p.tilde_path || p.path;
  }

  const devHasWS = Boolean(deviceConfigs[p.device]?.workspace_dir);

  return (devHasWS && p.subpath) || p.tilde_path || p.path;
}

function addPooledRepoEntry(
  byValue: Map<string, PooledRepoAcc>,
  p: PathCatalogEntry,
  val: string,
  matchesTarget: boolean
) {
  const existing = byValue.get(val);

  if (!existing) {
    byValue.set(val, {
      value: val,
      repo: p.repo || '',
      subpath: p.subpath || '',
      path: p.path,
      devices: new Set([p.device]),
      matchesTarget,
      last_seen: p.last_seen || '',
      use_count: p.use_count || 1,
      sampleDetail: `${p.device}: ${p.path}`,
    });

    return;
  }

  existing.devices.add(p.device);
  existing.matchesTarget = existing.matchesTarget || matchesTarget;
  existing.use_count += p.use_count || 1;

  if ((p.last_seen || '') > existing.last_seen) {
    existing.last_seen = p.last_seen || '';
  }

  if (!existing.repo && p.repo) {
    existing.repo = p.repo;
  }
}

function comparePooledRepos(a: PooledRepoAcc, b: PooledRepoAcc) {
  if (a.matchesTarget !== b.matchesTarget) {
    return a.matchesTarget ? -1 : 1;
  }

  if (a.last_seen !== b.last_seen) {
    return a.last_seen > b.last_seen ? -1 : 1;
  }

  if (a.use_count !== b.use_count) {
    return b.use_count - a.use_count;
  }

  return a.value.localeCompare(b.value);
}

function formatPooledSuggestion(item: PooledRepoAcc) {
  const devList = Array.from(item.devices).sort();
  const repoTag = item.repo && item.repo !== item.value ? ` (${item.repo})` : '';
  const devTag = devList.length > 0 ? ` · ${devList.join(', ')}` : '';

  return {
    ...item,
    devices: devList,
    label: `${item.value}${repoTag}`,
    detail: `${item.repo ? `repo:${item.repo} · ` : ''}${item.sampleDetail}${devTag}`,
  } satisfies PooledRepoSuggestion;
}

/**
 * Build repo suggestions from a paths catalog, prioritizing targetDevices.
 */
export function buildRepoSuggestions(
  catalog: PathsCatalog | null | undefined,
  targetDevices: readonly string[] = [],
  deviceConfigs: Readonly<Record<string, DeviceConfigEntry | undefined>> = {}
) {
  const entries = (isArrayOf(catalog?.paths) ? catalog.paths : []).filter((p) => Boolean(p.path));
  const targets = isArrayOf(targetDevices) ? targetDevices.filter(Boolean) : [];
  const hasTargets = targets.length > 0;
  const allHaveWS = hasTargets && targets.every((d) => Boolean(deviceConfigs[d]?.workspace_dir));
  const byValue = new Map<string, PooledRepoAcc>();

  for (const p of entries) {
    const matchesTarget = !hasTargets || targets.includes(p.device);

    if (!(matchesTarget || (allHaveWS && p.subpath))) {
      continue;
    }

    const val = resolvePooledEntryValue(p, hasTargets, allHaveWS, deviceConfigs);

    if (val) {
      addPooledRepoEntry(byValue, p, val, matchesTarget);
    }
  }

  return Array.from(byValue.values()).sort(comparePooledRepos).map(formatPooledSuggestion);
}

function trimStr(val: string | undefined) {
  return (val || '').trim();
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
  catalog: PathsCatalog | null | undefined,
  { device = '', defaultDevices = [], deviceConfigs = {} }: BuildQuickSpawnReposOptions = {}
) {
  const selectedDev = device.trim();

  if (!selectedDev) {
    return buildRepoSuggestions(catalog, defaultDevices, deviceConfigs).map((item) => {
      const name = item.repo.trim() || extractRepoBasename(item.value) || item.value;
      const rawPath = item.value.trim();
      const pathHint = rawPath !== name ? rawPath : '';

      return {
        value: item.value,
        name,
        pathHint,
        label: name,
        detail: item.detail || item.value,
        devices: isArrayOf(item.devices) ? item.devices : [],
        last_seen: item.last_seen || '',
        use_count: item.use_count || 1,
      } satisfies QuickSpawnRepoSuggestion;
    });
  }

  const entries = (isArrayOf(catalog?.paths) ? catalog.paths : []).filter((p) => Boolean(p.path));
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
 * Extract effective capability flags from an agent session record.
 */
export function sessionCaps(ag: Partial<AgentSessionRecord> | null | undefined) {
  return (ag?.effective_capabilities || ag?.capabilities || {}) satisfies SessionCapabilities;
}

/**
 * Format the latest activity/status preview string for an agent session.
 */
export function formatSessionLatestText(item: Partial<AgentSessionRecord> | null | undefined) {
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
export function formatAskInChatPrompt(session: Partial<AgentSessionRecord> | null | undefined) {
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
export function formatFollowUpHint(session: Partial<AgentSessionRecord> | null | undefined) {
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
export function sessionStatusDotClass(s: AgentSessionRecord | null | undefined) {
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
  s: AgentSessionRecord | null | undefined,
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
