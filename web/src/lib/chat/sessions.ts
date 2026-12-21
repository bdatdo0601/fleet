import { filterSessionsByFacets, filterSessionsByStateChip } from '../agents';
import type { AgentSession, OverviewAgentsSummary } from '../types';
import type { TopicRecord } from './topics';

export { formatAskInChatPrompt } from './sessionsFormat';

export type DrawerBadgeTone = 'none' | 'open' | 'running' | 'needs';

export interface DrawerBadgeSummary {
  count: number;
  tone: DrawerBadgeTone;
  topicsCount: number;
  sessionsCount: number;
  sessionsTone: DrawerBadgeTone;
}

export interface FilterDrawerSessionsOptions {
  stateFilter?: string;
  query?: string;
}

type OverviewAgentsLike = OverviewAgentsSummary & { waiting_process?: number };

function isArrayOf<T>(value: readonly T[] | null | undefined): value is readonly T[] {
  return Array.isArray(value);
}

function summarizeSessionSource(
  sessions: readonly AgentSession[] | null | undefined,
  overviewAgents: OverviewAgentsLike | null | undefined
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
  sessions?: readonly AgentSession[] | null;
  overviewAgents?: OverviewAgentsLike | null;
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
 * Filter drawer sessions by state chip ("all" | "waiting" | "working" | "idle") and search text.
 */
export function filterDrawerSessions(
  sessions: readonly AgentSession[] | null | undefined,
  { stateFilter = 'all', query = '' }: FilterDrawerSessionsOptions = {}
) {
  const list = isArrayOf(sessions) ? sessions : [];
  const matched = filterSessionsByFacets(list, { query });
  const f = stateFilter.toLowerCase();

  if (f === 'waiting') {
    return filterSessionsByStateChip(matched, 'waiting');
  }

  if (f === 'working') {
    return matched.filter(
      (s) => Boolean(s.live) && (s.state === 'working' || s.state === 'waiting_process')
    );
  }

  if (f === 'idle') {
    return matched.filter(
      (s) =>
        Boolean(s.live) &&
        s.state !== 'closed' &&
        s.state !== 'exited' &&
        s.state !== 'waiting_permission' &&
        s.state !== 'waiting_question' &&
        s.state !== 'working' &&
        s.state !== 'waiting_process'
    );
  }

  return matched;
}
