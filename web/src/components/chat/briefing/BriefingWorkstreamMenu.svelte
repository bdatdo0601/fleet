<script lang="ts">
  import {
    archiveWorkstream,
    mergeWorkstreams,
    updateWorkstream,
  } from '../../../lib/chat/briefingWorkstreamsApi';
  import { readErrorMessage } from '../../../lib/decode';
  import { appStore } from '../../../lib/stores/app.svelte';
  import type { BriefingWorkstream } from '../../../lib/triageTypes';

  interface Props {
    workstream: BriefingWorkstream;
    otherWorkstreams: BriefingWorkstream[];
    onClose: () => void;
    onChanged?: () => Promise<void> | void;
  }

  let { workstream, otherWorkstreams, onClose, onChanged }: Props = $props();

  const itemCls =
    'text-left max-md:min-h-10 px-2 py-1 rounded-[6px] bg-transparent border-0 text-text hover:bg-surface-alt cursor-pointer text-xs';

  async function togglePin() {
    onClose();

    try {
      await updateWorkstream(workstream.key, {
        label: workstream.label,
        pinned: !workstream.pinned,
      });
      await onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), 'error');
    }
  }

  async function setBias(bias: 'boost' | 'normal' | 'quiet') {
    onClose();

    try {
      await updateWorkstream(workstream.key, {
        label: workstream.label,
        priority_bias: bias,
      });
      await onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), 'error');
    }
  }

  async function handleMerge(targetKey: string) {
    onClose();

    try {
      await mergeWorkstreams(workstream.key, targetKey);
      appStore.toast(`Merged ${workstream.label} into ${targetKey}`, 'ok');
      await onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), 'error');
    }
  }

  async function handleArchive() {
    onClose();

    try {
      await archiveWorkstream(workstream.key, false);
      appStore.toast(`Archived ${workstream.label}`, 'ok');
      await onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), 'error');
    }
  }
</script>

<div
  class="p-1 rounded-[8px] border border-border-strong bg-surface shadow-overlay flex flex-col gap-0.5 text-xs min-w-[170px]"
  role="menu"
  aria-label={`Manage ${workstream.label}`}
>
  <button type="button" class={itemCls} role="menuitem" onclick={() => void togglePin()}>
    {workstream.pinned ? 'Unpin workstream' : 'Pin to top'}
  </button>

  <div class="h-px bg-border my-0.5"></div>
  <div class="px-2 py-0.5 text-[10px] font-semibold uppercase tracking-[0.04em] text-text-soft">Priority bias</div>
  <button type="button" class={itemCls} role="menuitem" onclick={() => void setBias('boost')}>
    {workstream.priority_bias === 'boost' ? '● Boost' : 'Boost'}
  </button>
  <button type="button" class={itemCls} role="menuitem" onclick={() => void setBias('normal')}>
    {workstream.priority_bias === 'normal' ? '● Normal' : 'Normal'}
  </button>
  <button type="button" class={itemCls} role="menuitem" onclick={() => void setBias('quiet')}>
    {workstream.priority_bias === 'quiet' ? '● Quiet' : 'Quiet'}
  </button>

  {#if otherWorkstreams.length > 0}
    <div class="h-px bg-border my-0.5"></div>
    <div class="px-2 py-0.5 text-[10px] font-semibold uppercase tracking-[0.04em] text-text-soft">Merge into…</div>
    {#each otherWorkstreams.slice(0, 5) as target (target.key)}
      <button type="button" class={`${itemCls} truncate`} role="menuitem" onclick={() => void handleMerge(target.key)}>
        {target.label}
      </button>
    {/each}
  {/if}

  <div class="h-px bg-border my-0.5"></div>
  <button type="button" class={itemCls} role="menuitem" onclick={() => void handleArchive()}>
    Archive workstream
  </button>
</div>
