<script lang="ts">
  import type { BriefingItem } from '../../lib/chat/briefingGroups';
  import { executeComposerAction, prepareComposerAction } from '../../lib/chat/composerActionTypes';
  import { readErrorMessage } from '../../lib/decode';
  import { appStore } from '../../lib/stores/app.svelte';
  import { recheckBriefingNow } from '../../lib/triageRulesApi';
  import type { BriefingSuggestedAction } from '../../lib/triageTypes';
  import BriefingActionModal from './BriefingActionModal.svelte';

  interface Props {
    item: BriefingItem;
    actions: BriefingSuggestedAction[];
    busy?: boolean;
    onInvestigate: (prompt?: string) => Promise<void> | void;
    onChanged?: () => Promise<void> | void;
  }

  let { item, actions, busy = false, onInvestigate, onChanged }: Props = $props();
  let runningId = $state('');

  async function handleRecheck(actId: string) {
    runningId = actId;

    try {
      await recheckBriefingNow(item.digest_id);
      appStore.toast('Recheck queued', 'ok');
      await onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), 'error');
    } finally {
      runningId = '';
    }
  }

  function openActionConfirmModal(
    act: BriefingSuggestedAction,
    actionId: string,
    forceConfirm: boolean,
    prep: Awaited<ReturnType<typeof prepareComposerAction>>,
  ) {
    if (!prep.ui_surface) {
      return;
    }

    appStore.openModal(act.label, BriefingActionModal, {
      actionId,
      label: act.label,
      description: prep.description || act.description,
      reason: prep.reason || act.reason,
      channelId: item.channel_id || 'general',
      briefingId: item.digest_id,
      forceConfirm,
      uiSurface: prep.ui_surface,
      onDone: onChanged,
    });
  }

  async function runComposerAction(act: BriefingSuggestedAction) {
    const actionId = act.action_id;

    if (!actionId) {
      return;
    }

    const forceConfirm = Boolean(act.requires_confirm || item.trusted === false);
    const channel = item.channel_id || 'general';
    runningId = act.id;

    try {
      const prep = await prepareComposerAction({
        action_id: actionId,
        channel,
        content: act.label,
        args: act.args,
        briefing_id: item.digest_id,
        force_confirm: forceConfirm,
      });

      if (!forceConfirm && prep.ready && !prep.requires_confirm) {
        const res = await executeComposerAction({
          action_id: actionId,
          channel,
          content: act.label,
          args: prep.args,
          skip_extract: true,
          confirmed: true,
          briefing_id: item.digest_id,
        });

        if (res.status === 'executed') {
          appStore.toast(res.summary || `${act.label} completed`, 'ok');
          await onChanged?.();

          return;
        }
      }

      openActionConfirmModal(act, actionId, forceConfirm, prep);
    } catch (err) {
      appStore.toast(readErrorMessage(err), 'error');
    } finally {
      runningId = '';
    }
  }

  async function runAction(act: BriefingSuggestedAction) {
    if (act.kind === 'investigate') {
      await onInvestigate(act.prompt);

      return;
    }

    if (act.kind === 'recheck') {
      await handleRecheck(act.id);

      return;
    }

    await runComposerAction(act);
  }
</script>

{#if actions.length > 0}
  <div class="flex flex-wrap items-center gap-1.5 min-w-0">
    {#each actions as act (act.id)}
      <button
        type="button"
        class={`btn px-2 py-[2px] text-[11px] ${act.kind === 'action' ? 'btn-primary' : ''}`}
        disabled={busy || Boolean(runningId)}
        title={act.reason || act.description || act.label}
        onclick={() => void runAction(act)}
      >
        {runningId === act.id ? 'Running…' : act.label}
      </button>
    {/each}
  </div>
{/if}
