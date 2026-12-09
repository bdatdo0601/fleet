import { getArrayProp, getStringProp, isJsonObject, isNumber, parseJsonObject } from './decode';
import { reconcileKeyedArray, reconcileValue } from './reconcile';
import type {
  AgentSession,
  ApprovalRecord,
  AttentionFeed,
  BadgeVariant,
  ChatTopic,
  DigestItem,
  MuteRule,
  NotifyJob,
} from './types';

export interface InboxFilterTab {
  id: string;
  label: string;
}

export const INBOX_FILTER_TABS: InboxFilterTab[] = [
  { id: 'all', label: 'All' },
  { id: 'digest', label: 'Digest' },
  { id: 'sessions', label: 'Sessions' },
  { id: 'topics', label: 'Action Items' },
  { id: 'approvals', label: 'Approvals' },
  { id: 'notify', label: 'Notify Jobs' },
  { id: 'queue', label: 'Wakeup Queue' },
  { id: 'mutes', label: 'Mutes' },
];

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
  notifyJobs: NotifyJob[];
  retiredNotifyJobs: NotifyJob[];
  counts: {
    total: number;
    waiting_agents: number;
    idle_agents: number;
    topics: number;
    approvals: number;
    unread_digest: number;
    read_digest: number;
    escalated_digest: number;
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
  const unreadDigest = isNumber(rawCounts?.unread_digest) ? rawCounts.unread_digest : digestLen;
  const readDigest = isNumber(rawCounts?.read_digest) ? rawCounts.read_digest : 0;
  const escalatedDigest = isNumber(rawCounts?.escalated_digest) ? rawCounts.escalated_digest : 0;
  const handledDigest = isNumber(rawCounts?.handled_digest) ? rawCounts.handled_digest : 0;
  const noiseDigest = isNumber(rawCounts?.noise_digest) ? rawCounts.noise_digest : 0;
  const queuedInbox = isNumber(rawCounts?.queued_inbox) ? rawCounts.queued_inbox : 0;
  const runningInbox = isNumber(rawCounts?.running_inbox) ? rawCounts.running_inbox : 0;

  return {
    total: rawCounts?.total ?? waitingLen + idleLen + topicsLen + approvalsLen + unreadDigest,
    waiting_agents: rawCounts?.waiting_agents ?? waitingLen,
    idle_agents: rawCounts?.idle_agents ?? idleLen,
    topics: rawCounts?.topics ?? topicsLen,
    approvals: rawCounts?.approvals ?? approvalsLen,
    unread_digest: unreadDigest,
    read_digest: readDigest,
    escalated_digest: escalatedDigest,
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
  const notifyJobs = Array.isArray(src.notify_jobs) ? src.notify_jobs : [];
  const retiredNotifyJobs = Array.isArray(src.retired_notify_jobs) ? src.retired_notify_jobs : [];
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
    notifyJobs,
    retiredNotifyJobs,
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
  notifyJobs: NotifyJob[];
  retiredNotifyJobs: NotifyJob[];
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
        notifyJobs: [],
        retiredNotifyJobs: [],
      } satisfies FilteredAttentionFeed;
    case 'sessions':
      return {
        approvals: [],
        waitingAgents: grouped.waitingAgents,
        idleAgents: grouped.idleAgents,
        topics: [],
        digest: [],
        mutes: [],
        notifyJobs: [],
        retiredNotifyJobs: [],
      } satisfies FilteredAttentionFeed;
    case 'topics':
      return {
        approvals: [],
        waitingAgents: [],
        idleAgents: [],
        topics: grouped.topics,
        digest: [],
        mutes: [],
        notifyJobs: [],
        retiredNotifyJobs: [],
      } satisfies FilteredAttentionFeed;
    case 'approvals':
      return {
        approvals: grouped.approvals,
        waitingAgents: [],
        idleAgents: [],
        topics: [],
        digest: [],
        mutes: [],
        notifyJobs: [],
        retiredNotifyJobs: [],
      } satisfies FilteredAttentionFeed;
    case 'notify':
      return {
        approvals: [],
        waitingAgents: [],
        idleAgents: [],
        topics: [],
        digest: [],
        mutes: [],
        notifyJobs: grouped.notifyJobs,
        retiredNotifyJobs: grouped.retiredNotifyJobs,
      } satisfies FilteredAttentionFeed;
    case 'mutes':
      return {
        approvals: [],
        waitingAgents: [],
        idleAgents: [],
        topics: [],
        digest: [],
        mutes: grouped.mutes,
        notifyJobs: [],
        retiredNotifyJobs: [],
      } satisfies FilteredAttentionFeed;
    default:
      return {
        approvals: grouped.approvals,
        waitingAgents: grouped.waitingAgents,
        idleAgents: grouped.idleAgents,
        topics: grouped.topics,
        digest: grouped.digest,
        mutes: grouped.mutes,
        notifyJobs: grouped.notifyJobs,
        retiredNotifyJobs: grouped.retiredNotifyJobs,
      } satisfies FilteredAttentionFeed;
  }
}

function attentionTopicKey(t: ChatTopic) {
  return t.topic_id || t.id || t.slug || t.title || '';
}

function reconcileFeedJobs(current: AttentionFeed, next: AttentionFeed) {
  current.notify_jobs = reconcileKeyedArray(
    current.notify_jobs || [],
    next.notify_jobs || [],
    (j) => j.id
  );
  current.retired_notify_jobs = reconcileKeyedArray(
    current.retired_notify_jobs || [],
    next.retired_notify_jobs || [],
    (j) => j.id
  );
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
  reconcileFeedJobs(current, next);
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

export interface ApprovalCardAction {
  label: string;
  className: string;
  decision: 'approve' | 'deny';
  scope: string;
}

interface ElicitationOption {
  value: string;
  label: string;
}

const DEFAULT_ELICITATION_OPTIONS: ElicitationOption[] = [
  { value: 'ALLOW_ONCE', label: 'Allow once' },
  { value: 'DENY_ONCE', label: "Don't allow" },
];

function parseElicitationOptions(argsJson?: string) {
  try {
    const parsed = parseJsonObject(argsJson || '{}');
    const rawOpts = getArrayProp(parsed, 'options');
    const out: ElicitationOption[] = [];

    for (const item of rawOpts) {
      if (isJsonObject(item)) {
        out.push({
          value: getStringProp(item, 'value').trim(),
          label: getStringProp(item, 'label'),
        });
      }
    }

    if (out.length > 0) {
      return out;
    }
  } catch {
    return DEFAULT_ELICITATION_OPTIONS;
  }

  return DEFAULT_ELICITATION_OPTIONS;
}

function buildElicitationActions(argsJson?: string) {
  const opts = parseElicitationOptions(argsJson);
  let allowPrimaryUsed = false;

  return opts.map((opt) => {
    const isDeny = /^DENY_/i.test(opt.value);
    let className = 'btn btn-sm';

    if (isDeny) {
      className = 'btn btn-sm btn-danger';
    } else if (opt.value === 'ALLOW_ONCE' || !allowPrimaryUsed) {
      className = 'btn btn-sm btn-primary';
      allowPrimaryUsed = true;
    }

    return {
      label: opt.label || opt.value || 'Confirm',
      className,
      decision: isDeny ? 'deny' : 'approve',
      scope: opt.value,
    } satisfies ApprovalCardAction;
  });
}

function isOnceOnlyApproval(apr: ApprovalRecord | null | undefined, toolName: string) {
  if (!apr) {
    return false;
  }

  return Boolean(
    apr.risk_level === 'host_exec' ||
      apr.risk_level === 'host_acl_grant' ||
      apr.risk_level === 'host_write' ||
      apr.risk_level === 'lighthouse_spawn' ||
      toolName === 'host_exec' ||
      toolName === 'host_request_path_access' ||
      apr.web_only ||
      apr.untrusted_turn
  );
}

export function buildApprovalCardActions(apr?: ApprovalRecord | null) {
  const toolName = apr?.tool_name || '';

  if (toolName === 'mcp_elicitation') {
    return buildElicitationActions(apr?.args_json);
  }

  if (toolName === 'frontier_escalation') {
    return [
      {
        label: 'Approve (topic)',
        className: 'btn btn-sm btn-primary',
        decision: 'approve',
        scope: 'topic',
      },
      { label: 'Once', className: 'btn btn-sm', decision: 'approve', scope: 'once' },
      { label: 'Deny', className: 'btn btn-sm btn-danger', decision: 'deny', scope: '' },
    ] satisfies ApprovalCardAction[];
  }

  if (apr?.risk_level === 'hitl_policy') {
    return [
      { label: 'Confirm', className: 'btn btn-sm btn-primary', decision: 'approve', scope: 'once' },
      { label: 'Deny', className: 'btn btn-sm btn-danger', decision: 'deny', scope: '' },
    ] satisfies ApprovalCardAction[];
  }

  if (isOnceOnlyApproval(apr, toolName)) {
    return [
      {
        label: 'Approve once',
        className: 'btn btn-sm btn-primary',
        decision: 'approve',
        scope: 'once',
      },
      { label: 'Deny', className: 'btn btn-sm btn-danger', decision: 'deny', scope: '' },
    ] satisfies ApprovalCardAction[];
  }

  const dom = apr?.domain || '';

  const actions: ApprovalCardAction[] = [
    { label: 'Approve', className: 'btn btn-sm btn-primary', decision: 'approve', scope: 'once' },
    {
      label: dom ? `Allow ${dom} (30m)` : 'Allow for 30 minutes',
      className: 'btn btn-sm',
      decision: 'approve',
      scope: 'ttl_30m',
    },
  ];

  if (apr?.topic_id) {
    actions.push({
      label: dom ? `Allow ${dom} (topic)` : 'Allow for topic',
      className: 'btn btn-sm',
      decision: 'approve',
      scope: 'topic',
    });
  }

  actions.push(
    {
      label: dom ? `Allow ${dom} (session)` : 'Allow for session',
      className: 'btn btn-sm',
      decision: 'approve',
      scope: 'session',
    },
    { label: 'Deny', className: 'btn btn-sm btn-danger', decision: 'deny', scope: '' }
  );

  return actions;
}
