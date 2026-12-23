import BriefingActionModal from '../../components/chat/BriefingActionModal.svelte';
import BriefingVaultNoteModal from '../../components/chat/briefing/BriefingVaultNoteModal.svelte';
import {
  getNumberProp,
  getObjectProp,
  getStringProp,
  isJsonArray,
  isJsonObject,
  type JsonObject,
  type JsonValue,
  readErrorMessage,
} from '../decode';
import type { DigestActionKind } from '../inboxDigestHelpers';
import { appStore } from '../stores/app.svelte';
import { recheckBriefingNow } from '../triageRulesApi';
import type { BriefingActionOptions } from './briefingActions';
import type { BriefingItem } from './briefingGroups';
import { executeComposerAction, prepareComposerAction } from './composerActionTypes';

export interface BriefingSurfaceEventCtx {
  item: BriefingItem;
  onAction: (
    item: BriefingItem,
    action: DigestActionKind,
    opts?: BriefingActionOptions
  ) => Promise<void> | void;
  onFocusTopic?: (topicID: string, channelID?: string) => Promise<void> | void;
  onRefreshBoard?: () => Promise<void> | void;
}

export interface RunRegistryActionOpts {
  description?: string;
  reason?: string;
  requiresConfirm?: boolean;
  onChanged?: () => Promise<void> | void;
}

function openRegistryConfirmModal(
  item: BriefingItem,
  actionId: string,
  label: string,
  forceConfirm: boolean,
  prep: Awaited<ReturnType<typeof prepareComposerAction>>,
  opts: RunRegistryActionOpts
) {
  if (!prep.ui_surface) {
    return;
  }

  appStore.openModal(label, BriefingActionModal, {
    actionId,
    label,
    description: prep.description || opts.description || '',
    reason: prep.reason || opts.reason || '',
    channelId: item.channel_id || 'general',
    briefingId: item.digest_id,
    forceConfirm,
    uiSurface: prep.ui_surface,
    onDone: opts.onChanged,
  });
}

export async function runBriefingRegistryAction(
  item: BriefingItem,
  actionId: string,
  args: JsonObject | undefined,
  label: string,
  opts: RunRegistryActionOpts = {}
) {
  const cleanId = actionId.trim();

  if (!cleanId) {
    return false;
  }

  const forceConfirm = Boolean(opts.requiresConfirm) || item.trusted === false;
  const channel = item.channel_id || 'general';

  const prep = await prepareComposerAction({
    action_id: cleanId,
    channel,
    content: label || cleanId,
    args,
    briefing_id: item.digest_id,
    force_confirm: forceConfirm,
  });

  if (!forceConfirm && prep.ready && !prep.requires_confirm) {
    const res = await executeComposerAction({
      action_id: cleanId,
      channel,
      content: label || cleanId,
      args: prep.args,
      skip_extract: true,
      confirmed: true,
      briefing_id: item.digest_id,
    });

    if (res.status === 'executed') {
      appStore.toast(res.summary || `${label || cleanId} completed`, 'ok');
      await opts.onChanged?.();

      return true;
    }
  }

  openRegistryConfirmModal(item, cleanId, label || cleanId, forceConfirm, prep, opts);

  return false;
}

function openExternalURL(rawURL: string) {
  const url = rawURL.trim();

  if (!url) {
    return;
  }

  if (url.startsWith('https://') || url.startsWith('http://')) {
    window.open(url, '_blank', 'noopener,noreferrer');

    return;
  }

  if (url.startsWith('slack://')) {
    window.location.assign(url);
  }
}

function openVaultNoteFromEvent(data: JsonObject) {
  const path = getStringProp(data, 'path');

  if (!path) {
    return;
  }

  const vault = getStringProp(data, 'vault', 'primary');
  const title = getStringProp(data, 'title') || path;
  appStore.openModal(title, BriefingVaultNoteModal, { vault, path, title }, { wide: true });
}

function extractActionEventArgs(data: JsonObject) {
  const nested = getObjectProp(data, 'args');

  if (nested) {
    return nested;
  }

  const clean: JsonObject = {};

  for (const [k, v] of Object.entries(data)) {
    if (k !== 'action_id' && k !== 'label') {
      clean[k] = v;
    }
  }

  return Object.keys(clean).length > 0 ? clean : undefined;
}

async function handleSimpleBriefingEvent(
  eventName: string,
  data: JsonObject,
  ctx: BriefingSurfaceEventCtx
) {
  const { item, onAction, onFocusTopic, onRefreshBoard } = ctx;

  switch (eventName) {
    case 'briefing.ack':
      await onAction(item, 'ack');

      return true;
    case 'briefing.snooze': {
      const hours = getNumberProp(data, 'hours', 2);
      const untilPreset = getStringProp(data, 'until_preset') || undefined;

      await onAction(item, 'defer', { hours, untilPreset });

      return true;
    }

    case 'briefing.watch':
      await onAction(item, 'watch', { waitFor: getStringProp(data, 'wait_for') || undefined });

      return true;
    case 'briefing.resolve':
      await onAction(item, 'resolve');

      return true;
    case 'briefing.mute_thread':
      await onAction(item, 'mute_thread');

      return true;
    case 'briefing.recheck':
      await recheckBriefingNow(item.digest_id);
      appStore.toast('Recheck queued', 'ok');
      await onRefreshBoard?.();

      return true;
    case 'briefing.open_url':
      openExternalURL(getStringProp(data, 'url'));

      return true;
    case 'briefing.open_vault':
      openVaultNoteFromEvent(data);

      return true;
    case 'briefing.open_thread':
      await onAction(item, 'open_thread', {
        forceNewTopic: Boolean(data.force_new_topic),
      });

      return true;
    case 'briefing.focus_topic': {
      const tid = getStringProp(data, 'topic_id');

      if (tid) {
        await onFocusTopic?.(tid, getStringProp(data, 'channel_id') || item.channel_id);
      }

      return true;
    }

    case 'briefing.open_session':
      appStore.navigate('#agents');

      return true;
    case 'briefing.investigate':
      await onAction(item, 'investigate', {
        prompt: getStringProp(data, 'prompt') || undefined,
      });

      return true;
    default:
      return false;
  }
}

export async function dispatchBriefingSurfaceEvent(
  eventName: string,
  data: JsonObject,
  meta: { label?: string; button_id?: string } | undefined,
  ctx: BriefingSurfaceEventCtx
) {
  const cleanEvent = eventName.trim();

  try {
    if (cleanEvent.startsWith('action:') || cleanEvent === 'registry.execute') {
      const actionId = cleanEvent.startsWith('action:')
        ? cleanEvent.slice('action:'.length)
        : getStringProp(data, 'action_id');

      const label = meta?.label || getStringProp(data, 'label') || actionId;

      const matched = ctx.item.suggested_actions?.find(
        (a) => a.kind === 'action' && a.action_id === actionId
      );

      await runBriefingRegistryAction(ctx.item, actionId, extractActionEventArgs(data), label, {
        description: matched?.description,
        reason: matched?.reason,
        requiresConfirm: matched?.requires_confirm,
        onChanged: ctx.onRefreshBoard,
      });

      return;
    }

    if (await handleSimpleBriefingEvent(cleanEvent, data, ctx)) {
      return;
    }

    const fallbackPrompt = getStringProp(data, 'prompt') || meta?.label || '';

    if (fallbackPrompt) {
      await ctx.onAction(ctx.item, 'investigate', { prompt: fallbackPrompt });
    }
  } catch (err) {
    appStore.toast(readErrorMessage(err), 'error');
  }
}

function recordBoundEvent(
  comp: JsonObject,
  actionIds: Set<string>,
  urls: Set<string>,
  flags: { hasVaultOpen: boolean }
) {
  const actionObj = getObjectProp(comp, 'action');
  const eventObj = getObjectProp(actionObj, 'event');

  if (!eventObj) {
    return;
  }

  const name = getStringProp(eventObj, 'name').trim();
  const ctxObj = getObjectProp(eventObj, 'context');

  if (name.startsWith('action:')) {
    actionIds.add(name.slice('action:'.length));

    return;
  }

  if (name === 'registry.execute') {
    const id = getStringProp(ctxObj, 'action_id');

    if (id) {
      actionIds.add(id);
    }

    return;
  }

  if (name === 'briefing.open_url') {
    const url = getStringProp(ctxObj, 'url');

    if (url) {
      urls.add(url);
    }

    return;
  }

  if (name === 'briefing.open_vault') {
    flags.hasVaultOpen = true;
  }
}

export function collectSurfaceBoundEvents(surface: JsonValue | null | undefined) {
  const actionIds = new Set<string>();
  const urls = new Set<string>();
  const flags = { hasVaultOpen: false };

  if (!(isJsonObject(surface) && isJsonArray(surface.components))) {
    return { actionIds, urls, hasVaultOpen: false };
  }

  for (const raw of surface.components) {
    if (isJsonObject(raw)) {
      recordBoundEvent(raw, actionIds, urls, flags);
    }
  }

  return { actionIds, urls, hasVaultOpen: flags.hasVaultOpen };
}
