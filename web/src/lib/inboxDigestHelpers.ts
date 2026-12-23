import { api } from './api';
import type {
  DigestActionResponse,
  DigestIgnoreScope,
  WorkerRunDetailResponse,
} from './triageTypes';

export type DigestActionKind =
  | 'open_thread'
  | 'investigate'
  | 'done'
  | 'defer'
  | 'ignore_events'
  | 'add_rule'
  | 'mark_noise'
  | 'rank_lower'
  | 'rank_higher'
  | 'drop_item';

export interface DigestActionToastOpts {
  hours?: number;
  scope?: DigestIgnoreScope;
  onTimeout?: string;
}

function ignoreEventsToastMessage(scope: DigestIgnoreScope | undefined, hours: number) {
  if (scope?.startsWith('stream:')) {
    return `Muted ${scope.slice(7)}${hours ? ` for ${hours}h` : ' until unmuted'}`;
  }

  if (scope === 'item') {
    return hours > 0 ? `Muted this item for ${hours}h` : 'Muted this item forever';
  }

  if (scope === 'briefing_only') {
    return hours > 0
      ? `Routed matching source to briefings for ${hours}h`
      : 'Routed matching source to briefings';
  }

  return hours > 0
    ? `Muted all matching events for ${hours}h`
    : 'Muted all matching events forever';
}

export function digestActionToastMessage(
  action: DigestActionKind,
  opts: DigestActionToastOpts = {}
) {
  const hours = opts.hours || 0;

  if (action === 'done') {
    return 'Marked done';
  }

  if (action === 'defer') {
    if (opts.onTimeout === 'briefing') {
      return 'Deferred until next briefing';
    }

    return hours > 0 ? `Deferred for ${hours}h` : 'Deferred';
  }

  if (action === 'ignore_events') {
    return ignoreEventsToastMessage(opts.scope, hours);
  }

  if (action === 'investigate') {
    return 'Investigation queued';
  }

  if (action === 'add_rule') {
    return 'Triage rule added';
  }

  if (action === 'mark_noise' || action === 'rank_lower') {
    return 'Ranked lower & updated triage preferences';
  }

  if (action === 'rank_higher') {
    return 'Ranked higher & updated triage preferences';
  }

  if (action === 'drop_item') {
    return 'Removed item from digest';
  }

  return '';
}

export function digestItemTopicHash(channel: string | undefined, topicId: string | undefined) {
  if (!topicId) {
    return undefined;
  }

  return `#chat/${encodeURIComponent(channel || 'general')}?topic=${encodeURIComponent(topicId)}`;
}

export function postDigestAction(
  digestId: string,
  action: DigestActionKind,
  opts: {
    channelId?: string;
    note?: string;
    messageId?: number;
    hours?: number;
    scope?: DigestIgnoreScope;
    waitFor?: string;
    onTimeout?: string;
    forceNewTopic?: boolean;
    matchExpr?: string;
    ruleName?: string;
    ruleAction?: string;
    noiseCategory?: string;
    policyRule?: string;
    muteSource?: boolean;
    itemText?: string;
    itemUrl?: string;
    itemTitle?: string;
    prompt?: string;
  } = {}
) {
  return api<DigestActionResponse>(
    'POST',
    `/v1/assistant/briefing/${encodeURIComponent(digestId)}/action`,
    {
      action,
      channel_id: opts.channelId,
      note: opts.note,
      message_id: opts.messageId,
      hours: opts.hours,
      scope: opts.scope,
      wait_for: opts.waitFor,
      on_timeout: opts.onTimeout,
      force_new_topic: opts.forceNewTopic ? true : undefined,
      match_expr: opts.matchExpr,
      rule_name: opts.ruleName,
      rule_action: opts.ruleAction,
      noise_category: opts.noiseCategory,
      policy_rule: opts.policyRule,
      mute_source: opts.muteSource ? true : undefined,
      item_text: opts.itemText,
      item_url: opts.itemUrl,
      item_title: opts.itemTitle,
      prompt: opts.prompt,
    }
  );
}

export function retryInboxItem(id: number) {
  return api('POST', `/v1/assistant/inbox/${id}/retry`, {});
}

export function stopInboxItem(id: number) {
  return api('POST', `/v1/assistant/inbox/${id}/stop`, {});
}

export function fetchWorkerRunDetail(inboxId: number) {
  return api<WorkerRunDetailResponse>('GET', `/v1/assistant/inbox/${inboxId}/run`);
}

export function escalateInboxWorkerRun(inboxId: number, channelId?: string) {
  return api<{
    ok?: boolean;
    inbox_id: number;
    run_id?: string;
    channel_id: string;
    topic_id: string;
    message_id?: number;
  }>('POST', `/v1/assistant/inbox/${inboxId}/escalate`, channelId ? { channel_id: channelId } : {});
}
