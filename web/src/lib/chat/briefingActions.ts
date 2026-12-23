import CreateTriageRuleModal from '../../components/triage/CreateTriageRuleModal.svelte';
import { readErrorMessage } from '../decode';
import {
  type DigestActionKind,
  digestActionToastMessage,
  postDigestAction,
} from '../inboxDigestHelpers';
import { appStore } from '../stores/app.svelte';
import type { DigestActionResponse, DigestIgnoreScope } from '../triageTypes';
import type { BriefingItem } from './briefingGroups';

export interface BriefingActionOptions {
  hours?: number;
  untilPreset?: string;
  scope?: DigestIgnoreScope;
  onTimeout?: string;
  waitFor?: string;
  forceNewTopic?: boolean;
  itemText?: string;
  itemUrl?: string;
  itemTitle?: string;
  prompt?: string;
  messageId?: number;
  silentToast?: boolean;
}

const STATUS_BY_ACTION: Partial<Record<DigestActionKind, string>> = {
  ack: 'acknowledged',
  resolve: 'done',
  done: 'done',
  mute_thread: 'ignored',
  defer: 'deferred',
  watch: 'watching',
  ignore_events: 'ignored',
  investigate: 'investigate',
  open_thread: 'open_thread',
};

export function nextStatusForBriefingAction(action: DigestActionKind) {
  return STATUS_BY_ACTION[action] ?? 'open';
}

export function openCreateBriefingRuleModal(item: BriefingItem, initialName?: string) {
  appStore.openModal(
    'Create Triage Rule',
    CreateTriageRuleModal,
    {
      briefingId: item.digest_id,
      category: item.category,
      subject: item.subject,
      traceKey: item.trace_key,
      initialName,
    },
    { wide: true }
  );
}

export async function runBriefingDigestAction(
  item: BriefingItem,
  action: DigestActionKind,
  opts: BriefingActionOptions = {},
  callbacks: {
    onSuccess?: (res: DigestActionResponse | undefined) => void;
    errorFallback?: string;
  } = {}
) {
  try {
    const res = await postDigestAction(item.digest_id, action, {
      channelId: item.channel_id,
      messageId: opts.messageId,
      hours: opts.hours,
      untilPreset: opts.untilPreset,
      scope: opts.scope,
      waitFor: opts.waitFor,
      onTimeout: opts.onTimeout,
      forceNewTopic: opts.forceNewTopic,
      itemText: opts.itemText,
      itemUrl: opts.itemUrl,
      itemTitle: opts.itemTitle,
      prompt: opts.prompt,
    });

    callbacks.onSuccess?.(res);

    if (!opts.silentToast) {
      const msg = digestActionToastMessage(action, opts);

      if (msg) {
        appStore.toast(msg, 'ok');
      }
    }

    return { ok: true as const, res };
  } catch (err) {
    appStore.toast(
      readErrorMessage(err, callbacks.errorFallback || 'Failed to run briefing action'),
      'error'
    );

    return { ok: false as const, res: undefined };
  }
}
