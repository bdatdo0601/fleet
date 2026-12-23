<script lang="ts">
  import { runBriefingRegistryAction } from '../../lib/chat/briefingDirectActions';
  import type { BriefingItem } from '../../lib/chat/briefingGroups';
  import { readErrorMessage } from '../../lib/decode';
  import { appStore } from '../../lib/stores/app.svelte';
  import { recheckBriefingNow } from '../../lib/triageRulesApi';
  import type { BriefingSuggestedAction } from '../../lib/triageTypes';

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

  async function runAction(act: BriefingSuggestedAction) {
    if (act.kind === 'investigate') {
      await onInvestigate(act.prompt);

      return;
    }

    if (act.kind === 'recheck') {
      await handleRecheck(act.id);

      return;
    }

    if (!act.action_id) {
      return;
    }

    runningId = act.id;

    try {
      await runBriefingRegistryAction(item, act.action_id, act.args, act.label, {
        description: act.description,
        reason: act.reason,
        requiresConfirm: act.requires_confirm,
        onChanged,
      });
    } catch (err) {
      appStore.toast(readErrorMessage(err), 'error');
    } finally {
      runningId = '';
    }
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
