<script lang="ts">
  import type { SubmitPhase } from '../../lib/chat/composerActionTypes';
  import { submitPhaseLabel } from '../../lib/chat/composerSubmitHelpers';
  import SvgIcon from '../SvgIcon.svelte';

  interface Props {
    isEventsFeed: boolean;
    submitting: boolean;
    submitPhase?: SubmitPhase;
    submitDisabled: boolean;
    cancellingRun: boolean;
    showCompactCancel: boolean;
    showCancelPrimary: boolean;
    showSteerActions: boolean;
    deliveryPref: 'steer' | 'queue' | 'cancel_replace';
    onCancelRun?: () => Promise<void> | void;
    onSubmitSend: (deliveryMode?: 'steer' | 'queue', cancelBeforeSend?: boolean) => void;
  }

  let {
    isEventsFeed,
    submitting,
    submitPhase = 'idle',
    submitDisabled,
    cancellingRun,
    showCompactCancel,
    showCancelPrimary,
    showSteerActions,
    deliveryPref,
    onCancelRun,
    onSubmitSend,
  }: Props = $props();

  const CIRCLE_BTN_CLS =
    'btn btn-sm flex-none h-[38px] min-h-[38px] min-w-[38px] rounded-full whitespace-nowrap max-[768px]:h-10 max-[768px]:min-h-10';

  const PILL_ACTION_CLS =
    'btn btn-sm flex-none h-[38px] min-h-[38px] px-[15px] rounded-full font-semibold whitespace-nowrap max-[768px]:h-10 max-[768px]:min-h-10 max-[480px]:w-10 max-[480px]:min-w-10 max-[480px]:p-0';

  const busyLabel = $derived(submitPhaseLabel(submitPhase === 'idle' ? 'sending' : submitPhase));
</script>

{#if showCompactCancel && !submitting}
  <button
    type="button"
    class={`${CIRCLE_BTN_CLS} btn-danger px-[10px]`}
    disabled={cancellingRun}
    title="Cancel active run"
    aria-label="Cancel active run"
    onclick={() => void onCancelRun?.()}
  >
    ■
  </button>
{/if}

{#if submitting}
  <span role="status" class="inline-flex">
    <button type="button" class={`${PILL_ACTION_CLS} btn-primary`} disabled aria-label={busyLabel}>
      <span aria-hidden="true" class="size-4 rounded-full border-2 border-current border-r-transparent motion-safe:animate-spin"></span>
      <span class="max-[480px]:sr-only">{busyLabel}</span>
    </button>
  </span>
{:else if showCancelPrimary}
  <button
    type="button"
    class={`${PILL_ACTION_CLS} btn-danger`}
    disabled={cancellingRun || isEventsFeed}
    title="Cancel active run"
    aria-label="Cancel active run"
    onclick={() => void onCancelRun?.()}
  >
    <SvgIcon paths={['M6 6h12v12H6z']} className="w-[15px] h-[15px] flex-none" />
    <span class="max-[480px]:hidden">{cancellingRun ? 'Stopping…' : 'Stop'}</span>
  </button>
{:else if showSteerActions}
  {#if deliveryPref !== 'steer'}
    <button
      type="button"
      class={`${CIRCLE_BTN_CLS} btn-ghost px-[11px] font-medium text-text-soft`}
      disabled={submitDisabled}
      title="Steer active run at next step"
      aria-label="Steer active run"
      onclick={() => onSubmitSend('steer')}
    >
      Steer
    </button>
  {/if}
  {#if deliveryPref !== 'queue'}
    <button
      type="button"
      class={`${CIRCLE_BTN_CLS} btn-ghost px-[11px] font-medium text-text-soft`}
      disabled={submitDisabled}
      title="Queue message after active run"
      aria-label="Queue message"
      onclick={() => onSubmitSend('queue')}
    >
      Queue
    </button>
  {/if}
  <button
    type="button"
    class={`${PILL_ACTION_CLS} ${deliveryPref === 'cancel_replace' ? 'btn-danger' : 'btn-primary'}`}
    disabled={submitDisabled}
    title={deliveryPref === 'cancel_replace'
      ? 'Stop active run and send this message'
      : deliveryPref === 'queue'
        ? 'Queue message after active run'
        : 'Steer active run at next step'}
    aria-label={deliveryPref === 'cancel_replace'
      ? 'Stop active run and send'
      : deliveryPref === 'queue'
        ? 'Queue message'
        : 'Steer active run'}
    onclick={() => onSubmitSend(deliveryPref === 'steer' ? 'steer' : 'queue', deliveryPref === 'cancel_replace')}
  >
    <SvgIcon paths={['M12 19V5', 'M5 12l7-7 7 7']} className="w-[15px] h-[15px] flex-none" />
    <span class="max-[480px]:hidden">
      {deliveryPref === 'cancel_replace' ? 'Stop & Send' : deliveryPref === 'queue' ? 'Queue' : 'Steer'}
    </span>
  </button>
{:else}
  <button
    type="button"
    class={`${PILL_ACTION_CLS} btn-primary`}
    disabled={submitDisabled}
    title="Send message"
    aria-label="Send message"
    onclick={() => onSubmitSend()}
  >
    <SvgIcon paths={['M12 19V5', 'M5 12l7-7 7 7']} className="w-[15px] h-[15px] flex-none" />
    <span class="max-[480px]:hidden">Send</span>
  </button>
{/if}
