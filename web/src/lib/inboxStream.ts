import { isString } from './decode';
import { formatSessionLatestText, type InboxTypeFilter } from './inbox';
import type { AgentSession, ApprovalRecord, ChatTopic, DigestItem } from './types';

export type InboxItemKind = 'approval' | 'session' | 'topic' | 'digest';

export type InboxScopeFilter =
  | 'attention'
  | 'all'
  | 'notified'
  | 'investigating'
  | 'handled'
  | 'noise';

export type InboxSortKey = 'priority' | 'newest' | 'oldest';

interface InboxStreamBase {
  key: string;
  kind: InboxItemKind;
  priority: number;
  timestampMs: number;
  searchText: string;
  defaultExpanded: boolean;
}

export interface ApprovalStreamItem extends InboxStreamBase {
  kind: 'approval';
  approval: ApprovalRecord;
}

export interface SessionStreamItem extends InboxStreamBase {
  kind: 'session';
  session: AgentSession;
}

export interface TopicStreamItem extends InboxStreamBase {
  kind: 'topic';
  topic: ChatTopic;
}

export interface DigestStreamItem extends InboxStreamBase {
  kind: 'digest';
  digest: DigestItem;
}

export type InboxStreamItem =
  | ApprovalStreamItem
  | SessionStreamItem
  | TopicStreamItem
  | DigestStreamItem;

export function parseTimestampMs(raw?: string) {
  if (!raw) {
    return 0;
  }

  const ts = Date.parse(raw);

  return Number.isNaN(ts) ? 0 : ts;
}

function normalizeSearch(parts: (string | undefined | null)[]) {
  return parts.filter(Boolean).join(' ').toLowerCase();
}

function approvalPriority(apr: ApprovalRecord) {
  return apr.untrusted_turn ? 0 : 0;
}

function sessionPriority(ag: AgentSession) {
  if (ag.state === 'waiting_permission' || ag.state === 'waiting_question') {
    return 1;
  }

  return 4;
}

function topicPriority(top: ChatTopic) {
  const attn = (top.attention_state || top.state || '').toLowerCase();

  if (attn === 'waiting' || attn === 'needs_user' || (top.pending_approvals || 0) > 0) {
    return 2;
  }

  return 4;
}

function digestPriority(item: DigestItem, readIds?: Set<string>) {
  const st = (item.status || '').toLowerCase();
  const isRead = Boolean(item.read_at) || Boolean(readIds?.has(item.id));
  const sev = (item.severity || '').toLowerCase();

  if (
    st === 'noise' ||
    st === 'handled' ||
    (isRead && st !== 'investigating' && st !== 'notified')
  ) {
    return 6;
  }

  if (
    st === 'investigating' ||
    st === 'notified' ||
    sev === 'high' ||
    sev === 'urgent' ||
    sev === 'critical'
  ) {
    return 3;
  }

  return 5;
}

function isDigestExpandedByDefault(item: DigestItem, readIds?: Set<string>) {
  const st = (item.status || '').toLowerCase();
  const isRead = Boolean(item.read_at) || Boolean(readIds?.has(item.id));

  if (isRead) {
    return false;
  }

  return !st || st === 'open' || st === 'notified' || st === 'investigating';
}

export interface BuildInboxStreamInput {
  approvals: ApprovalRecord[];
  sessions: AgentSession[];
  topics: ChatTopic[];
  digest: DigestItem[];
  readDigestIds?: Set<string>;
}

export function buildInboxStreamItems(input: BuildInboxStreamInput) {
  const out: InboxStreamItem[] = [];

  for (const apr of input.approvals) {
    out.push({
      key: `approval:${apr.id}`,
      kind: 'approval',
      approval: apr,
      priority: approvalPriority(apr),
      timestampMs: parseTimestampMs(apr.created_at),
      searchText: normalizeSearch([
        'approval',
        apr.tool_name,
        apr.summary,
        apr.channel_id,
        apr.topic_id,
        apr.domain,
      ]),
      defaultExpanded: true,
    });
  }

  for (const ag of input.sessions) {
    const isWaiting = ag.state === 'waiting_permission' || ag.state === 'waiting_question';

    out.push({
      key: `session:${ag.session_id}`,
      kind: 'session',
      session: ag,
      priority: sessionPriority(ag),
      timestampMs: parseTimestampMs(ag.state_changed_at || ag.updated_at || ag.started_at),
      searchText: normalizeSearch([
        'session',
        ag.name,
        ag.title,
        ag.repo,
        ag.harness,
        ag.backend,
        ag.cwd,
        ag.branch,
        ag.device,
        formatSessionLatestText(ag),
      ]),
      defaultExpanded: isWaiting,
    });
  }

  for (const top of input.topics) {
    const id = top.topic_id || top.id || top.slug || top.title || '';

    out.push({
      key: `topic:${id}`,
      kind: 'topic',
      topic: top,
      priority: topicPriority(top),
      timestampMs: parseTimestampMs(top.updated_at || top.created_at),
      searchText: normalizeSearch([
        'action item topic',
        top.title,
        top.summary,
        top.channel_id,
        top.source,
        top.attention_state,
      ]),
      defaultExpanded: true,
    });
  }

  for (const item of input.digest) {
    const bullets = Array.isArray(item.bullets)
      ? item.bullets.map((b) => (isString(b) ? b : JSON.stringify(b)))
      : [];

    out.push({
      key: `digest:${item.id}`,
      kind: 'digest',
      digest: item,
      priority: digestPriority(item, input.readDigestIds),
      timestampMs: parseTimestampMs(item.updated_at || item.created_at),
      searchText: normalizeSearch([
        'digest',
        item.title,
        item.summary,
        item.category,
        item.source,
        item.subject,
        item.repo,
        item.triage_note,
        ...bullets,
      ]),
      defaultExpanded: isDigestExpandedByDefault(item, input.readDigestIds),
    });
  }

  return out;
}

export interface FilterSortInboxStreamOptions {
  typeFilter: InboxTypeFilter;
  query: string;
  sort: InboxSortKey;
}

export function filterAndSortInboxStream(
  items: InboxStreamItem[],
  opts: FilterSortInboxStreamOptions
) {
  const needle = opts.query.trim().toLowerCase();

  const filtered = items.filter((item) => {
    if (opts.typeFilter !== 'all' && item.kind !== opts.typeFilter) {
      return false;
    }

    if (needle && !item.searchText.includes(needle)) {
      return false;
    }

    return true;
  });

  return [...filtered].sort((a, b) => {
    if (opts.sort === 'newest') {
      if (a.timestampMs !== b.timestampMs) {
        return b.timestampMs - a.timestampMs;
      }

      return a.priority - b.priority;
    }

    if (opts.sort === 'oldest') {
      if (a.timestampMs !== b.timestampMs) {
        return a.timestampMs - b.timestampMs;
      }

      return a.priority - b.priority;
    }

    if (a.priority !== b.priority) {
      return a.priority - b.priority;
    }

    if (a.timestampMs !== b.timestampMs) {
      return b.timestampMs - a.timestampMs;
    }

    return a.key.localeCompare(b.key);
  });
}
