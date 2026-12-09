import { isNumber, isString, type JsonObject, parseJsonObject } from '../decode';
import { formatDuration, relTime } from './format';
import type { StorageLike, TopicRecord } from './topics';

export const QUICK_SPAWN_HARNESS_STORAGE_KEY = 'fleet_quick_spawn_harness';
export const QUICK_SPAWN_REPO_STORAGE_KEY = 'fleet_quick_spawn_repo';
export const QUICK_SPAWN_DEVICE_STORAGE_KEY = 'fleet_quick_spawn_device';
export const QUICK_SPAWN_REPO_MAP_STORAGE_KEY = 'fleet_quick_spawn_repo_by_device';

export interface PathCatalogEntry {
  device: string;
  path: string;
  tilde_path?: string;
  subpath?: string;
  repo?: string;
  last_seen?: string;
  use_count?: number;
}

export interface PathsCatalog {
  paths?: readonly PathCatalogEntry[];
  repos?: readonly string[];
  workspaces?: JsonObject;
}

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

export interface NavigatorLike {
  userAgent?: string;
  platform?: string;
  maxTouchPoints?: number;
}

export type ClientPlatform = 'android' | 'ios' | 'macos' | 'other';

export interface CapabilityFlag {
  ok?: boolean;
  via?: string;
  reason?: string;
}

export interface SessionCapabilities {
  remote_ui?: string;
  steer_mid_turn?: CapabilityFlag;
  queue_while_busy?: CapabilityFlag;
  follow_up_idle?: CapabilityFlag;
  remote_approve?: CapabilityFlag;
  live_stream?: CapabilityFlag;
  turn_reply?: CapabilityFlag;
  read_artifacts?: CapabilityFlag;
}

export interface SessionPendingAction {
  kind?: string;
  tool?: string;
  detail?: string;
  action_id?: string;
  options?: string;
}

export interface SessionLiveProgress {
  phase?: string;
  recent_text?: string;
  last_error?: string;
}

export interface AgentSessionRecord {
  session_id: string;
  device?: string;
  harness?: string;
  backend?: string;
  name?: string;
  title?: string;
  full_raw_id?: string;
  repo?: string;
  branch?: string;
  cwd?: string;
  state?: string;
  live?: boolean;
  summary?: string;
  last_assistant?: string;
  updated_at?: string;
  waiting_seconds?: number;
  state_age_seconds?: number;
  git_diff_stat?: string;
  remote_url?: string;
  rex_session?: string;
  rex_block?: string;
  pending_action?: SessionPendingAction | null;
  live_progress?: SessionLiveProgress | null;
  effective_capabilities?: SessionCapabilities | null;
  capabilities?: SessionCapabilities | null;
}

export interface RexTargetInfo {
  host: string;
  device: string;
  session: string;
  block: string;
  rexPocketUrl: string;
  rexAppUrl: string;
}

export interface ResolvedSessionDeepLink {
  kind: 'web' | 'terminal';
  platform: string;
  label: string;
  appUrl: string;
  appLabel: string;
  url: string;
  copyText: string;
  hint: string;
  rexTarget: RexTargetInfo | null;
}

export interface OverviewAgentsSummary {
  live?: number;
  waiting?: number;
  working?: number;
  waiting_process?: number;
}

export type DrawerBadgeTone = 'none' | 'open' | 'running' | 'needs';

export interface DrawerBadgeSummary {
  count: number;
  tone: DrawerBadgeTone;
  topicsCount: number;
  sessionsCount: number;
  sessionsTone: DrawerBadgeTone;
}

export interface FollowUpHint {
  canReply: boolean;
  modeLabel: string;
  reason: string;
}

export interface FilterDrawerSessionsOptions {
  stateFilter?: string;
  query?: string;
}

const FORBIDDEN_RECORD_KEYS = new Set(['__proto__', 'constructor', 'prototype']);

function isArrayOf<T>(value: readonly T[] | null | undefined): value is readonly T[] {
  return Array.isArray(value);
}

function defaultNavigator() {
  try {
    return typeof navigator !== 'undefined' ? navigator : null;
  } catch {
    return null;
  }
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
 * Detect client OS platform for provider deep links (handles iPadOS desktop-mode UA).
 */
export function detectClientPlatform(nav: NavigatorLike | null = defaultNavigator()) {
  if (!nav) {
    return 'other' satisfies ClientPlatform;
  }

  const ua = nav.userAgent || '';
  const plat = nav.platform || '';
  const maxTouch = nav.maxTouchPoints ?? 0;

  if (/Android/i.test(ua)) {
    return 'android' satisfies ClientPlatform;
  }

  if (
    /iPad|iPhone|iPod/i.test(ua) ||
    ((/Macintosh|MacIntel/i.test(ua) || /MacIntel/i.test(plat)) && maxTouch > 1)
  ) {
    return 'ios' satisfies ClientPlatform;
  }

  if (/Macintosh|Mac OS X|MacIntel/i.test(ua) || /Mac/i.test(plat)) {
    return 'macos' satisfies ClientPlatform;
  }

  return 'other' satisfies ClientPlatform;
}

function hasControlChars(s: string) {
  for (let i = 0; i < s.length; i += 1) {
    const code = s.charCodeAt(i);

    if (code < 32 || code === 127) {
      return true;
    }
  }

  return false;
}

/**
 * Validate external deep-link URLs (https://, ssh://, rexpocket://open, and rex://).
 */
export function sanitizeExternalHref(raw: string | null | undefined) {
  const trimmed = (raw || '').trim();

  if (!trimmed || hasControlChars(trimmed)) {
    return '';
  }

  try {
    const u = new URL(trimmed);
    const proto = u.protocol.toLowerCase();

    if (proto === 'https:' || proto === 'ssh:') {
      return u.hostname ? u.toString() : '';
    }

    if (proto === 'rexpocket:') {
      return u.hostname.toLowerCase() === 'open' ? u.toString() : '';
    }

    if (proto === 'rex:') {
      return u.toString();
    }

    return '';
  } catch {
    return '';
  }
}

export interface RexPocketHrefParams {
  host?: string;
  device?: string;
  session?: string;
  block?: string;
}

/**
 * Build a sanitized rexpocket://open deep-link URL targeting a host/session/block.
 */
export function buildRexPocketHref({
  host = '',
  device = '',
  session = '',
  block = '',
}: RexPocketHrefParams = {}) {
  const h = host.trim();
  const d = device.trim();
  const s = session.trim();
  const b = block.trim();
  const targetHost = h || d;

  if (!targetHost) {
    return '';
  }

  const params = new URLSearchParams();
  params.set('host', targetHost);

  if (d && d !== targetHost) {
    params.set('device', d);
  }

  if (s) {
    params.set('session', s);
  }

  if (b) {
    params.set('block', b);
  }

  return sanitizeExternalHref(`rexpocket://open?${params.toString()}`);
}

function buildSSHAttachCommand(session: Partial<AgentSessionRecord>, deviceHost: string) {
  const dev = (session.device || '').trim();
  const host = (deviceHost || dev || 'host').trim();
  const rawHarness = (session.harness || 'claude').trim().toLowerCase();
  const cliHarness = rawHarness === 'antigravity' ? 'agy' : rawHarness;
  const target = (session.name || session.session_id || '').trim();

  if (!target) {
    return `ssh ${host}`;
  }

  return `ssh ${host} -t 'fleet session ${cliHarness} attach ${target}'`;
}

interface RexAppLink {
  appUrl: string;
  appLabel: string;
  appName: string;
}

function buildRexAppLink(platform: string, rexPocketUrl: string, rexAppUrl: string) {
  if (platform === 'android') {
    return {
      appUrl: rexPocketUrl,
      appLabel: rexPocketUrl ? 'RexPocket ↗' : '',
      appName: 'RexPocket',
    } satisfies RexAppLink;
  }

  if (platform === 'ios' || platform === 'macos') {
    return { appUrl: rexAppUrl, appLabel: 'Rex ↗', appName: 'Rex' } satisfies RexAppLink;
  }

  return {
    appUrl: rexPocketUrl,
    appLabel: rexPocketUrl ? 'RexPocket ↗' : '',
    appName: 'Rex / RexPocket',
  } satisfies RexAppLink;
}

function resolveRexTerminalHint(platform: string) {
  if (platform === 'android') {
    return 'Opens host & session in RexPocket (requires rexpocket:// intent filter) or copy SSH attach.';
  }

  if (platform === 'ios') {
    return 'Opens the official Rex app on iPad/iOS (no session URL path yet; select host & session below).';
  }

  if (platform === 'macos') {
    return 'Opens the official Rex app on macOS, or copy the SSH attach command.';
  }

  return 'Open in Rex / RexPocket or copy SSH attach command.';
}

function resolveRexTerminalLabel(platform: string) {
  if (platform === 'android') {
    return 'RexPocket';
  }

  if (platform === 'ios') {
    return 'Rex';
  }

  return 'Rex / SSH';
}

interface DeepLinkContext {
  s: Partial<AgentSessionRecord>;
  platform: string;
  remoteURL: string;
  sshHref: string;
  sshAttachCmd: string;
  rexTarget: RexTargetInfo | null;
  appUrl: string;
  appLabel: string;
}

function buildRexTargetInfo(
  s: Partial<AgentSessionRecord>,
  remoteUI: string,
  device: string,
  rexHost: string
) {
  const backend = trimStr(s.backend).toLowerCase();
  const rexSession = trimStr(s.rex_session);
  const rexBlock = trimStr(s.rex_block);

  const hasRexMetadata =
    remoteUI === 'rex_terminal' ||
    (backend === 'rex' && Boolean(rexHost || rexSession || rexBlock));

  if (!hasRexMetadata) {
    return null;
  }

  const rexPocketUrl = buildRexPocketHref({
    host: rexHost,
    device,
    session: rexSession,
    block: rexBlock,
  });

  const rexAppUrl = sanitizeExternalHref('rex://');

  return {
    host: rexHost,
    device,
    session: rexSession,
    block: rexBlock,
    rexPocketUrl,
    rexAppUrl,
  } satisfies RexTargetInfo;
}

function buildDeepLinkContext(
  session: Partial<AgentSessionRecord> | null | undefined,
  deviceIPMap: Readonly<Record<string, string | undefined>>,
  opts: { platform?: string }
) {
  const s = session || {};
  const caps = sessionCaps(s);
  const remoteUI = trimStr(caps.remote_ui || 'none').toLowerCase();
  const platform = trimStr(opts.platform || detectClientPlatform()).toLowerCase();
  const device = trimStr(s.device);
  const deviceIP = trimStr(deviceIPMap[device]);
  const sshHref = deviceIP ? sanitizeExternalHref(`ssh://${deviceIP}`) : '';
  const sshAttachCmd = buildSSHAttachCommand(s, deviceIP || device);
  const remoteURL = sanitizeExternalHref(s.remote_url);
  const rexTarget = buildRexTargetInfo(s, remoteUI, device, deviceIP || device);

  const rexAppLink = rexTarget
    ? buildRexAppLink(platform, rexTarget.rexPocketUrl, rexTarget.rexAppUrl)
    : { appUrl: '', appLabel: '' };

  return {
    remoteUI,
    ctx: {
      s,
      platform,
      remoteURL,
      sshHref,
      sshAttachCmd,
      rexTarget,
      appUrl: rexAppLink.appUrl,
      appLabel: rexAppLink.appLabel,
    } satisfies DeepLinkContext,
  };
}

/**
 * Resolve provider-specific Open-in-App deep link and fallback attach metadata.
 */
export function resolveSessionDeepLink(
  session: Partial<AgentSessionRecord> | null | undefined,
  deviceIPMap: Readonly<Record<string, string | undefined>> = {},
  opts: { platform?: string } = {}
) {
  const { remoteUI, ctx } = buildDeepLinkContext(session, deviceIPMap, opts);

  switch (remoteUI) {
    case 'antigravity_app_web':
      return {
        kind: 'web',
        platform: ctx.platform,
        label: 'Antigravity ↗',
        appUrl: '',
        appLabel: '',
        url: ctx.remoteURL || 'https://antigravity.google.com',
        copyText: (ctx.s.full_raw_id || ctx.s.title || ctx.s.name || ctx.s.session_id || '').trim(),
        hint: 'Opens Antigravity App/Web (conversation ID copied on fallback).',
        rexTarget: null,
      } satisfies ResolvedSessionDeepLink;
    case 'claude_remote_control':
      return {
        kind: 'web',
        platform: ctx.platform,
        label: ctx.remoteURL ? 'Claude RC ↗' : 'Claude Code ↗',
        appUrl: ctx.appUrl,
        appLabel: ctx.appLabel,
        url: ctx.remoteURL || 'https://claude.ai/code',
        copyText: ctx.sshAttachCmd,
        hint: ctx.remoteURL
          ? 'Opens captured Claude Remote Control session link (routes to Claude app on Android/iOS).'
          : 'Opens claude.ai/code Remote Control list (session URL pending capture).',
        rexTarget: ctx.rexTarget,
      } satisfies ResolvedSessionDeepLink;
    case 'codex_remote_control':
      return {
        kind: 'web',
        platform: ctx.platform,
        label: 'Codex RC ↗',
        appUrl: ctx.appUrl,
        appLabel: ctx.appLabel,
        url: ctx.remoteURL || 'https://chatgpt.com',
        copyText: ctx.sshAttachCmd,
        hint: 'Opens ChatGPT / Codex Remote Control.',
        rexTarget: ctx.rexTarget,
      } satisfies ResolvedSessionDeepLink;
    case 'rex_terminal':
      return {
        kind: 'terminal',
        platform: ctx.platform,
        label: resolveRexTerminalLabel(ctx.platform),
        appUrl: ctx.appUrl,
        appLabel: ctx.appLabel,
        url: ctx.sshHref,
        copyText: ctx.sshAttachCmd,
        hint: resolveRexTerminalHint(ctx.platform),
        rexTarget: ctx.rexTarget,
      } satisfies ResolvedSessionDeepLink;

    default:
      return {
        kind: 'terminal',
        platform: ctx.platform,
        label: 'Attach',
        appUrl: '',
        appLabel: '',
        url: ctx.sshHref,
        copyText: ctx.sshAttachCmd,
        hint: 'Copy SSH attach command or open ssh:// URI.',
        rexTarget: null,
      } satisfies ResolvedSessionDeepLink;
  }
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

function summarizeSessionSource(
  sessions: readonly AgentSessionRecord[] | null | undefined,
  overviewAgents: OverviewAgentsSummary | null | undefined
) {
  if (isArrayOf(sessions)) {
    const live = sessions.filter((s) => s.live && s.state !== 'closed' && s.state !== 'exited');

    return {
      count: live.length,
      needs: live.some((s) => s.state === 'waiting_permission' || s.state === 'waiting_question'),
      running: live.some((s) => s.state === 'working' || s.state === 'waiting_process'),
    };
  }

  if (overviewAgents) {
    return {
      count: overviewAgents.live ?? 0,
      needs: (overviewAgents.waiting ?? 0) > 0,
      running: (overviewAgents.working ?? 0) > 0 || (overviewAgents.waiting_process ?? 0) > 0,
    };
  }

  return { count: 0, needs: false, running: false };
}

function resolveBadgeTone(needs: boolean, running: boolean, count: number) {
  if (needs) {
    return 'needs' satisfies DrawerBadgeTone;
  }

  if (running) {
    return 'running' satisfies DrawerBadgeTone;
  }

  return (count > 0 ? 'open' : 'none') satisfies DrawerBadgeTone;
}

/**
 * Compute combined unified drawer badge count and highest-priority status tone.
 */
export function summarizeDrawerBadge({
  topics = [],
  sessions = null,
  overviewAgents = null,
}: {
  topics?: readonly TopicRecord[];
  sessions?: readonly AgentSessionRecord[] | null;
  overviewAgents?: OverviewAgentsSummary | null;
} = {}) {
  const ongoingTopics = (isArrayOf(topics) ? topics : []).filter(
    (t) => t.status === 'ongoing' || !t.status
  );

  const topicsCount = ongoingTopics.length;
  const topicsNeeds = ongoingTopics.some((t) => t.attention_state === 'needs_user');

  const topicsRunning = ongoingTopics.some(
    (t) => t.attention_state === 'running' || t.attention_state === 'queued'
  );

  const sess = summarizeSessionSource(sessions, overviewAgents);
  const sessionsTone = resolveBadgeTone(sess.needs, sess.running, sess.count);

  const tone = resolveBadgeTone(
    topicsNeeds || sess.needs,
    topicsRunning || sess.running,
    topicsCount + sess.count
  );

  return {
    count: topicsCount + sess.count,
    tone,
    topicsCount,
    sessionsCount: sess.count,
    sessionsTone,
  } satisfies DrawerBadgeSummary;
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

function matchesSessionStateFilter(s: AgentSessionRecord, stateFilter: string) {
  const isWait = s.state === 'waiting_permission' || s.state === 'waiting_question';
  const isWork = s.state === 'working' || s.state === 'waiting_process';

  const isIdle =
    !(isWait || isWork) && Boolean(s.live) && s.state !== 'closed' && s.state !== 'exited';

  if (stateFilter === 'waiting') {
    return isWait;
  }

  if (stateFilter === 'working') {
    return isWork;
  }

  if (stateFilter === 'idle') {
    return isIdle;
  }

  return true;
}

function matchesSessionQuery(s: AgentSessionRecord, q: string) {
  if (!q) {
    return true;
  }

  return [
    s.name,
    s.title,
    s.summary,
    s.repo,
    s.branch,
    s.device,
    s.harness,
    s.backend,
    s.session_id,
  ].some((v) => (v || '').toLowerCase().includes(q));
}

/**
 * Filter drawer sessions by state chip ("all" | "waiting" | "working" | "idle") and search text.
 */
export function filterDrawerSessions<T extends AgentSessionRecord>(
  sessions: readonly T[] | null | undefined,
  { stateFilter = 'all', query = '' }: FilterDrawerSessionsOptions = {}
) {
  const list = isArrayOf(sessions) ? sessions : [];
  const f = stateFilter.toLowerCase();
  const q = query.trim().toLowerCase();

  return list.filter((s) => matchesSessionStateFilter(s, f) && matchesSessionQuery(s, q));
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
