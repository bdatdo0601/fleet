<script lang="ts">
  import type { ComposerActionPopoverState } from '../../lib/chat/composerActionTypes';
  import type { JsonObject } from '../../lib/decode';
  import SvgIcon from '../SvgIcon.svelte';
  import AlertBanner from '../ui/AlertBanner.svelte';
  import ChatA2UISurface from './ChatA2UISurface.svelte';

  interface Props {
    popover: ComposerActionPopoverState;
    busy: boolean;
    onSubmit: (data: JsonObject) => void;
    onClose: () => void;
    onAskAssistant: () => void;
  }

  let { popover, busy, onSubmit, onClose, onAskAssistant }: Props = $props();

  let popoverEl = $state<HTMLDivElement | null>(null);

  function handleWindowPointerDown(event: PointerEvent) {
    if (busy || !(event.target instanceof Node)) {
      return;
    }

    if (popoverEl?.contains(event.target)) {
      return;
    }

    if (event.target instanceof Element && event.target.closest('[data-action-form-trigger]')) {
      return;
    }

    onClose();
  }

  function handleWindowKeyDown(event: KeyboardEvent) {
    if (event.key === 'Escape' && !busy) {
      event.preventDefault();
      onClose();
    }
  }
</script>

<svelte:window onpointerdown={handleWindowPointerDown} onkeydown={handleWindowKeyDown} />

<div
  bind:this={popoverEl}
  role="dialog"
  aria-label={popover.label}
  class="absolute bottom-full left-0 right-0 z-[var(--z-popover)] mb-2 mx-auto w-full max-w-[540px] max-h-[min(65vh,480px)] overflow-y-auto rounded-xl border border-border-strong bg-surface p-3.5 shadow-lg grid gap-2.5"
>
  <div class="flex items-start justify-between gap-2 pb-2 border-b border-border-subtle">
    <div class="min-w-0 flex-1 grid gap-0.5">
      <div class="flex items-center gap-1.5 text-sm font-semibold text-text">
        <SvgIcon paths="M13 2 4 14h7l-1 8 10-12h-8z" className="size-4 shrink-0 text-accent" />
        <span class="truncate">{popover.label}</span>
      </div>
      {#if popover.description}
        <p class="text-xs text-text-muted m-0">{popover.description}</p>
      {/if}
    </div>
    <button
      type="button"
      class="inline-flex items-center justify-center size-7 shrink-0 rounded-md border border-transparent bg-transparent text-text-muted cursor-pointer hover:bg-surface-alt hover:text-text disabled:opacity-50 disabled:cursor-default"
      aria-label="Close action form"
      disabled={busy}
      onclick={onClose}
    >
      <SvgIcon paths={['M6 6l12 12', 'M6 18 18 6']} className="size-4" />
    </button>
  </div>

  {#if popover.reason}
    <AlertBanner variant={popover.mode === 'confirm' ? 'warn' : 'info'} role="status">
      <span class="text-xs">{popover.reason}</span>
    </AlertBanner>
  {/if}

  <div class={busy ? 'pointer-events-none opacity-65' : ''}>
    <ChatA2UISurface
      embedded={true}
      surfaceData={popover.uiSurface.data}
      actionState={{ status: busy ? 'resolved' : 'open' }}
      onSubmitData={(_eventName, data) => onSubmit(data)}
    />
  </div>

  <div class="flex items-center justify-between gap-2 pt-2 border-t border-border-subtle">
    <div class="min-w-0">
      {#if busy}
        <span role="status" class="inline-flex items-center gap-1.5 text-xs text-text-muted">
          <span
            aria-hidden="true"
            class="size-3.5 rounded-full border-2 border-current border-r-transparent motion-safe:animate-spin"
          ></span>
          <span>Running…</span>
        </span>
      {/if}
    </div>
    <button
      type="button"
      class="btn btn-sm"
      disabled={busy}
      onclick={onAskAssistant}
    >
      Ask assistant instead
    </button>
  </div>
</div>
