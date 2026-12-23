<script lang="ts">
  import { assignBriefingWorkstream } from '../../../lib/chat/briefingWorkstreamsApi';
  import { readErrorMessage } from '../../../lib/decode';
  import { appStore } from '../../../lib/stores/app.svelte';
  import type { BriefingWorkstream } from '../../../lib/triageTypes';
  import { INPUT_CLS } from '../../../lib/uiClasses';
  import AlertBanner from '../../ui/AlertBanner.svelte';

  interface Props {
    briefingId: string;
    currentKey?: string;
    workstreams: BriefingWorkstream[];
    onDone?: () => Promise<void> | void;
  }

  let { briefingId, currentKey = '', workstreams, onDone }: Props = $props();

  let selectedKey = $state('');
  let newLabel = $state('');
  let rememberRule = $state(true);
  let saving = $state(false);
  let errorMsg = $state('');
  let initDone = false;

  $effect(() => {
    if (!initDone) {
      initDone = true;
      selectedKey = currentKey || workstreams[0]?.key || '';
    }
  });

  async function submit(ev: Event) {
    ev.preventDefault();

    if (saving) {
      return;
    }

    const label = newLabel.trim();
    const targetKey = label ? '' : selectedKey;

    if (!(targetKey || label)) {
      errorMsg = 'Pick an existing workstream or enter a new name.';

      return;
    }

    saving = true;
    errorMsg = '';

    try {
      await assignBriefingWorkstream(briefingId, {
        workstream_key: targetKey || label,
        workstream_label: label || undefined,
        pin: true,
        remember_rule: rememberRule,
      });
      appStore.closeModal();
      appStore.toast('Moved to workstream', 'ok');
      await onDone?.();
    } catch (err) {
      errorMsg = readErrorMessage(err);
    } finally {
      saving = false;
    }
  }
</script>

<form class="flex flex-col gap-3 text-xs" onsubmit={(ev) => void submit(ev)}>
  {#if errorMsg}
    <AlertBanner variant="danger">{errorMsg}</AlertBanner>
  {/if}

  {#if workstreams.length > 0}
    <div class="flex flex-col gap-1.5">
      <span class="text-[11px] font-medium text-text-muted">Existing workstreams</span>
      <div class="flex flex-wrap gap-1.5">
        {#each workstreams as ws (ws.key)}
          <button
            type="button"
            class={`btn btn-sm ${!newLabel.trim() && selectedKey === ws.key ? 'btn-primary' : ''}`}
            onclick={() => {
              newLabel = '';
              selectedKey = ws.key;
            }}
          >
            {ws.label}
          </button>
        {/each}
      </div>
    </div>
  {/if}

  <label class="flex flex-col gap-1">
    <span class="text-[11px] font-medium text-text-muted">Or create a new workstream</span>
    <input
      type="text"
      class={`${INPUT_CLS} text-xs`}
      placeholder="e.g. Recruiting, Travel, Home & Bills"
      bind:value={newLabel}
    />
  </label>

  <label class="flex items-center gap-2 text-[11px] text-text-muted cursor-pointer">
    <input type="checkbox" bind:checked={rememberRule} />
    <span>Remember deterministic rule for this repo/source</span>
  </label>

  <div class="flex justify-end gap-2 pt-1">
    <button type="button" class="btn btn-sm" onclick={() => appStore.closeModal()}>Cancel</button>
    <button type="submit" class="btn btn-sm btn-primary" disabled={saving}>
      {saving ? 'Moving…' : 'Move'}
    </button>
  </div>
</form>
