import { isNumber } from './decode';
import { reconcileKeyedArray, reconcileValue } from './reconcile';
import type {
  AgentSession,
  ApprovalRecord,
  AttentionFeed,
  BadgeVariant,
  ChatTopic,
  DigestItem,
  MuteRule,
} from './types';

export type InboxViewMode = 'stream' | 'queue';

export type InboxTriageSectionId = 'cadence' | 'prefs';

export type InboxTypeFilter = 'all' | 'approval' | 'session' | 'topic' | 'digest';

export interface InboxViewTab {
  id: InboxViewMode;
  label: string;
}

export const INBOX_VIEW_TABS: InboxViewTab[] = [
  { id: 'stream', label: 'Inbox' },
  { id: 'queue', label: 'Queue' },
];

export interface InboxRouteTarget {
  view: InboxViewMode;
  typeFilter: InboxTypeFilter;
  triageOpen: boolean;
  triageSection: InboxTriageSectionId;
}

export function parseInboxRouteTarget(rawTab = '') {
  switch (rawTab.trim().toLowerCase()) {
    case 'queue':
      return {
        view: 'queue',
        typeFilter: 'all',
        triageOpen: false,
        triageSection: 'cadence',
      } satisfies InboxRouteTarget;
    case 'triage':
      return {
        view: 'stream',
        typeFilter: 'all',
        triageOpen: true,
        triageSection: 'cadence',
      } satisfies InboxRouteTarget;
    case 'mutes':
      return {
        view: 'stream',
        typeFilter: 'all',
        triageOpen: true,
        triageSection: 'prefs',
      } satisfies InboxRouteTarget;
    case 'approvals':
      return {
        view: 'stream',
        typeFilter: 'approval',
        triageOpen: false,
        triageSection: 'cadence',
      } satisfies InboxRouteTarget;
    case 'sessions':
      return {
        view: 'stream',
        typeFilter: 'session',
        triageOpen: false,
        triageSection: 'cadence',
      } satisfies InboxRouteTarget;
    case 'topics':
      return {
        view: 'stream',
        typeFilter: 'topic',
        triageOpen: false,
        triageSection: 'cadence',
      } satisfies InboxRouteTarget;
    case 'digest':
      return {
        view: 'stream',
        typeFilter: 'digest',
        triageOpen: false,
        triageSection: 'cadence',
      } satisfies InboxRouteTarget;
    default:
      return {
        view: 'stream',
        typeFilter: 'all',
        triageOpen: false,
        triageSection: 'cadence',
      } satisfies InboxRouteTarget;
  }
}

export interface AttentionStateBadge {
  label: string;
  variant: BadgeVariant;
}

export function formatAttentionStateBadge(st?: string) {
  const s = (st || '').toLowerCase();

  switch (s) {
    case 'waiting_permission':
      return { label: 'Needs Approval', variant: 'warn' } satisfies AttentionStateBadge;
    case 'waiting_question':
      return { label: 'Needs Answer', variant: 'warn' } satisfies AttentionStateBadge;
    case 'idle':
    case 'idle_finished':
      return { label: 'Idle · Ready', variant: 'info' } satisfies AttentionStateBadge;
    case 'needs_user':
      return { label: 'Needs Action', variant: 'warn' } satisfies AttentionStateBadge;
    default:
      return { label: st || 'Open', variant: 'neutral' } satisfies AttentionStateBadge;
  }
}

export function canRemoteApproveAgent(ag?: AgentSession | null) {
  const caps = ag?.effective_capabilities || ag?.capabilities || null;

  return Boolean(caps?.remote_approve?.ok);
}

export function formatSessionLatestText(item?: AgentSession | null) {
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
    return String(lp.last_error || lp.phase || lp.recent_text).trim();
  }

  if (item.last_assistant) {
    return item.last_assistant.trim();
  }

  return (item.summary || '').trim();
}

export interface GroupedAttentionItems {
  approvals: ApprovalRecord[];
  waitingAgents: AgentSession[];
  idleAgents: AgentSession[];
  topics: ChatTopic[];
  digest: DigestItem[];
  mutes: MuteRule[];
  counts: {
    total: number;
    waiting_agents: number;
    idle_agents: number;
    topics: number;
    approvals: number;
    open_digest: number;
    notified_digest: number;
    investigating_digest: number;
    handled_digest: number;
    noise_digest: number;
    queued_inbox: number;
    running_inbox: number;
  };
}

function partitionAttentionAgents(agents: AgentSession[]) {
  const waitingAgents: AgentSession[] = [];
  const idleAgents: AgentSession[] = [];

  for (const ag of agents) {
    if (ag.state === 'waiting_permission' || ag.state === 'waiting_question') {
      waitingAgents.push(ag);
    } else {
      idleAgents.push(ag);
    }
  }

  return { waitingAgents, idleAgents };
}

function buildAttentionCounts(
  rawCounts: AttentionFeed['counts'] | undefined,
  waitingLen: number,
  idleLen: number,
  topicsLen: number,
  approvalsLen: number,
  digestLen: number
) {
  const openDigest = isNumber(rawCounts?.open_digest) ? rawCounts.open_digest : digestLen;
  const notifiedDigest = isNumber(rawCounts?.notified_digest) ? rawCounts.notified_digest : 0;

  const investigatingDigest = isNumber(rawCounts?.investigating_digest)
    ? rawCounts.investigating_digest
    : 0;

  const handledDigest = isNumber(rawCounts?.handled_digest) ? rawCounts.handled_digest : 0;
  const noiseDigest = isNumber(rawCounts?.noise_digest) ? rawCounts.noise_digest : 0;
  const queuedInbox = isNumber(rawCounts?.queued_inbox) ? rawCounts.queued_inbox : 0;
  const runningInbox = isNumber(rawCounts?.running_inbox) ? rawCounts.running_inbox : 0;

  return {
    total: rawCounts?.total ?? waitingLen + idleLen + topicsLen + approvalsLen + openDigest,
    waiting_agents: rawCounts?.waiting_agents ?? waitingLen,
    idle_agents: rawCounts?.idle_agents ?? idleLen,
    topics: rawCounts?.topics ?? topicsLen,
    approvals: rawCounts?.approvals ?? approvalsLen,
    open_digest: openDigest,
    notified_digest: notifiedDigest,
    investigating_digest: investigatingDigest,
    handled_digest: handledDigest,
    noise_digest: noiseDigest,
    queued_inbox: queuedInbox,
    running_inbox: runningInbox,
  };
}

export function groupAttentionItems(feed?: AttentionFeed | null) {
  const src = feed ?? {};
  const agents = Array.isArray(src.agents) ? src.agents : [];
  const topics = Array.isArray(src.topics) ? src.topics : [];
  const approvals = Array.isArray(src.approvals) ? src.approvals : [];
  const digest = Array.isArray(src.digest) ? src.digest : [];
  const mutes = Array.isArray(src.mutes) ? src.mutes : [];
  const { waitingAgents, idleAgents } = partitionAttentionAgents(agents);

  const counts = buildAttentionCounts(
    src.counts,
    waitingAgents.length,
    idleAgents.length,
    topics.length,
    approvals.length,
    digest.length
  );

  return {
    approvals,
    waitingAgents,
    idleAgents,
    topics,
    digest,
    mutes,
    counts,
  } satisfies GroupedAttentionItems;
}

export interface FilteredAttentionFeed {
  approvals: ApprovalRecord[];
  waitingAgents: AgentSession[];
  idleAgents: AgentSession[];
  topics: ChatTopic[];
  digest: DigestItem[];
  mutes: MuteRule[];
}

export function filterAttentionFeed(feed: AttentionFeed | null | undefined, tab = 'all') {
  const grouped = groupAttentionItems(feed);
  const t = (tab || 'all').toLowerCase();

  switch (t) {
    case 'digest':
      return {
        approvals: [],
        waitingAgents: [],
        idleAgents: [],
        topics: [],
        digest: grouped.digest,
        mutes: [],
      } satisfies FilteredAttentionFeed;
    case 'sessions':
      return {
        approvals: [],
        waitingAgents: grouped.waitingAgents,
        idleAgents: grouped.idleAgents,
        topics: [],
        digest: [],
        mutes: [],
      } satisfies FilteredAttentionFeed;
    case 'topics':
      return {
        approvals: [],
        waitingAgents: [],
        idleAgents: [],
        topics: grouped.topics,
        digest: [],
        mutes: [],
      } satisfies FilteredAttentionFeed;
    case 'approvals':
      return {
        approvals: grouped.approvals,
        waitingAgents: [],
        idleAgents: [],
        topics: [],
        digest: [],
        mutes: [],
      } satisfies FilteredAttentionFeed;
    case 'mutes':
      return {
        approvals: [],
        waitingAgents: [],
        idleAgents: [],
        topics: [],
        digest: [],
        mutes: grouped.mutes,
      } satisfies FilteredAttentionFeed;
    default:
      return {
        approvals: grouped.approvals,
        waitingAgents: grouped.waitingAgents,
        idleAgents: grouped.idleAgents,
        topics: grouped.topics,
        digest: grouped.digest,
        mutes: grouped.mutes,
      } satisfies FilteredAttentionFeed;
  }
}

function attentionTopicKey(t: ChatTopic) {
  return t.topic_id || t.id || t.slug || t.title || '';
}

export function reconcileAttentionFeed(current: AttentionFeed | null, next: AttentionFeed | null) {
  if (!(current && next)) {
    return next;
  }

  current.agents = reconcileKeyedArray(
    current.agents || [],
    next.agents || [],
    (a) => a.session_id
  );
  current.topics = reconcileKeyedArray(current.topics || [], next.topics || [], attentionTopicKey);
  current.approvals = reconcileKeyedArray(
    current.approvals || [],
    next.approvals || [],
    (a) => a.id
  );
  current.digest = reconcileKeyedArray(current.digest || [], next.digest || [], (d) => d.id);
  current.mutes = reconcileKeyedArray(current.mutes || [], next.mutes || [], (m) => m.id);
  current.counts = reconcileValue(current.counts, next.counts);

  return current;
}

export function sourceBadgeVariant(source?: string) {
  switch ((source || '').toLowerCase()) {
    case 'slack':
      return 'info' satisfies BadgeVariant;
    case 'github':
      return 'neutral' satisfies BadgeVariant;
    case 'infra':
      return 'warn' satisfies BadgeVariant;
    default:
      return 'neutral' satisfies BadgeVariant;
  }
}

export function filterUndecidedApprovals(
  sourceFeed: AttentionFeed,
  decidedApprovalIDs: Set<string>
) {
  if (!Array.isArray(sourceFeed.approvals)) {
    return sourceFeed;
  }

  const nextApprovals = sourceFeed.approvals.filter((a) => !decidedApprovalIDs.has(a.id));
  const removed = sourceFeed.approvals.length - nextApprovals.length;

  if (removed <= 0) {
    return sourceFeed;
  }

  const nextCounts = sourceFeed.counts ? { ...sourceFeed.counts } : undefined;

  if (nextCounts) {
    if (isNumber(nextCounts.approvals)) {
      nextCounts.approvals = nextApprovals.length;
    }

    if (isNumber(nextCounts.total)) {
      nextCounts.total = Math.max(0, nextCounts.total - removed);
    }
  }

  return {
    ...sourceFeed,
    approvals: nextApprovals,
    counts: nextCounts,
  };
}

export {
  type ApprovalCardAction,
  buildApprovalCardActions,
  buildUntrustedEventTrustActions,
} from './approvalActions';
