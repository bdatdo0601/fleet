<script lang="ts">
  import { executeComposerAction } from '../../lib/chat/composerActionTypes';
  import { isJsonObject, type JsonObject, readErrorMessage } from '../../lib/decode';
  import { appStore } from '../../lib/stores/app.svelte';
  import type { ChatWidget } from '../../lib/types';
  import AlertBanner from '../ui/AlertBanner.svelte';
  import ChatA2UISurface from './ChatA2UISurface.svelte';

  interface Props {
    actionId: string;
    label: string;
    description?: string;
    reason?: string;
    channelId: string;
    briefingId: string;
    forceConfirm: boolean;
    uiSurface: ChatWidget;
    onDone?: () => Promise<void> | void;
  }

  let {
    actionId,
    label,
    description = '',
    reason = '',
    channelId,
    briefingId,
    forceConfirm,
    uiSurface,
    onDone,
  }: Props = $props();

  let busy = $state(false);
  let errorText = $state('');

  async function handleSubmit(data: JsonObject) {
    busy = true;
    errorText = '';

    try {
      const res = await executeComposerAction({
        action_id: actionId,
        channel: channelId || 'general',
        content: label,
        args: data,
        skip_extract: true,
        confirmed: true,
        briefing_id: briefingId,
        force_confirm: forceConfirm,
      });

      if (res.status === 'executed') {
        appStore.toast(res.summary || `${label} completed`, 'ok');
        appStore.closeModal();
        await onDone?.();

        return;
      }

      errorText = res.reason || `Action returned ${res.status}`;
    } catch (err) {
      errorText = readErrorMessage(err);
    } finally {
      busy = false;
    }
  }
</script>

<div class="flex flex-col gap-3 min-w-0">
  {#if description}
    <p class="m-0 text-xs text-text-muted">{description}</p>
  {/if}

  {#if reason}
    <AlertBanner variant="warn">{reason}</AlertBanner>
  {/if}

  {#if errorText}
    <AlertBanner variant="danger">{errorText}</AlertBanner>
  {/if}

  <div class={busy ? 'pointer-events-none opacity-65' : ''}>
    <ChatA2UISurface
      embedded={true}
      surfaceData={isJsonObject(uiSurface.data) ? uiSurface.data : null}
      actionState={{ status: busy ? 'resolved' : 'open' }}
      onSubmitData={(_eventName, data) => void handleSubmit(data)}
    />
  </div>

  <div class="flex justify-end gap-2">
    <button type="button" class="btn btn-sm" disabled={busy} onclick={() => appStore.closeModal()}>
      Cancel
    </button>
  </div>
</div>
