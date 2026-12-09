import {
  buildRexPocketHref,
  detectClientPlatform,
  resolveSessionDeepLink,
  sanitizeExternalHref,
} from './sessionsDeepLink';
import {
  buildQuickSpawnRepos,
  buildRepoSuggestions,
  formatAskInChatPrompt,
  formatFollowUpHint,
  formatSessionLatestText,
  loadSavedRepoByDevice,
  saveSavedRepoByDevice,
  sessionCaps,
  sessionMetaAgeText,
  sessionStatusDotClass,
} from './sessionsFormat';
import {
  type AgentSessionRecord,
  type BuildQuickSpawnReposOptions,
  type CapabilityFlag,
  type ClientPlatform,
  type DeviceConfigEntry,
  type DrawerBadgeSummary,
  type DrawerBadgeTone,
  type FilterDrawerSessionsOptions,
  type FollowUpHint,
  type NavigatorLike,
  type OverviewAgentsSummary,
  type PathCatalogEntry,
  type PathsCatalog,
  QUICK_SPAWN_DEVICE_STORAGE_KEY,
  QUICK_SPAWN_HARNESS_STORAGE_KEY,
  QUICK_SPAWN_REPO_MAP_STORAGE_KEY,
  QUICK_SPAWN_REPO_STORAGE_KEY,
  type QuickSpawnRepoSuggestion,
  type ResolvedSessionDeepLink,
  type RexPocketHrefParams,
  type RexTargetInfo,
  type SessionCapabilities,
  type SessionLiveProgress,
  type SessionPendingAction,
} from './sessionsTypes';
import type { TopicRecord } from './topics';

export {
  type AgentSessionRecord,
  type BuildQuickSpawnReposOptions,
  buildQuickSpawnRepos,
  buildRepoSuggestions,
  buildRexPocketHref,
  type CapabilityFlag,
  type ClientPlatform,
  type DeviceConfigEntry,
  type DrawerBadgeSummary,
  type DrawerBadgeTone,
  detectClientPlatform,
  type FilterDrawerSessionsOptions,
  type FollowUpHint,
  formatAskInChatPrompt,
  formatFollowUpHint,
  formatSessionLatestText,
  loadSavedRepoByDevice,
  type NavigatorLike,
  type OverviewAgentsSummary,
  type PathCatalogEntry,
  type PathsCatalog,
  QUICK_SPAWN_DEVICE_STORAGE_KEY,
  QUICK_SPAWN_HARNESS_STORAGE_KEY,
  QUICK_SPAWN_REPO_MAP_STORAGE_KEY,
  QUICK_SPAWN_REPO_STORAGE_KEY,
  type QuickSpawnRepoSuggestion,
  type ResolvedSessionDeepLink,
  type RexPocketHrefParams,
  type RexTargetInfo,
  resolveSessionDeepLink,
  type SessionCapabilities,
  type SessionLiveProgress,
  type SessionPendingAction,
  sanitizeExternalHref,
  saveSavedRepoByDevice,
  sessionCaps,
  sessionMetaAgeText,
  sessionStatusDotClass,
};

function isArrayOf<T>(value: readonly T[] | null | undefined): value is readonly T[] {
  return Array.isArray(value);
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
