<script lang="ts">
  import { tick, untrack } from "svelte";
  import { appStore } from "../lib/stores/app.svelte";

  let bodyEl = $state<HTMLDivElement | null>(null);
  let closeBtnEl = $state<HTMLButtonElement | null>(null);

  const modal = $derived(appStore.activeModal);
  const open = $derived(Boolean(modal));

  $effect(() => {
    const activeModal = modal;
    const hostEl = bodyEl;

    if (!(activeModal && hostEl)) {
      return;
    }

    let cleanupBody: (() => void) | undefined;

    if (activeModal.mountBody && !activeModal.confirmMessage) {
      cleanupBody = untrack(() => activeModal.mountBody?.(hostEl));
    }

    void tick().then(() => {
      const target =
        hostEl.querySelector<HTMLElement>(
          "input:not([disabled]), textarea:not([disabled]), select:not([disabled]), button:not([disabled])",
        ) || closeBtnEl;

      target?.focus();
    });

    return () => {
      cleanupBody?.();
    };
  });

  function onBackdropClick(ev: MouseEvent) {
    if (ev.target === ev.currentTarget) {
      appStore.closeModal();
    }
  }

  function onBackdropKeydown(ev: KeyboardEvent) {
    if (ev.key === "Escape") {
      appStore.closeModal();
    }
  }
</script>

<div
  id="modal-backdrop"
  class={`${open ? "flex" : "hidden"} fixed inset-0 z-50 items-center justify-center bg-[rgba(20,14,20,0.56)] p-4 backdrop-blur-[4px] max-sm:items-end max-sm:p-0`}
  role="dialog"
  aria-modal="true"
  aria-labelledby="modal-title"
  aria-hidden={open ? "false" : "true"}
  tabindex="-1"
  onclick={onBackdropClick}
  onkeydown={onBackdropKeydown}
>
  <div
    class={`flex min-h-0 flex-col rounded-[14px] border border-border-subtle bg-surface shadow-overlay max-sm:w-full max-sm:max-h-[92dvh] max-sm:rounded-t-[14px] max-sm:rounded-b-none max-sm:border-x-0 max-sm:border-b-0 ${modal?.fullscreen ? "h-[calc(100dvh-32px)] max-h-[calc(100dvh-32px)] w-[min(1280px,calc(100vw-32px))]" : modal?.wide ? "h-[min(760px,90dvh)] max-h-[90dvh] w-[min(980px,100%)] max-md:h-[92dvh]" : "max-h-[90dvh] w-[min(760px,100%)]"}`}
  >
    <div class="flex flex-none items-center justify-between gap-2.5 border-b border-border-subtle px-4 py-3.5">
      <h2 id="modal-title" class="m-0 min-w-0 text-base font-bold break-words">{modal?.title || ""}</h2>
      <button
        bind:this={closeBtnEl}
        id="modal-close"
        type="button"
        class="btn btn-sm btn-ghost"
        aria-label="Close modal"
        onclick={() => appStore.closeModal()}
      >
        Close
      </button>
    </div>
    <div
      bind:this={bodyEl}
      id="modal-body"
      class={modal?.wide ? "flex min-h-0 flex-auto flex-col overflow-hidden p-0" : "min-h-0 flex-auto overflow-y-auto [-webkit-overflow-scrolling:touch] p-4 max-sm:px-3.5 max-sm:pt-3.5 max-sm:pb-[calc(18px+env(safe-area-inset-bottom))]"}
    >
      {#if modal?.confirmMessage}
        <div class="grid min-w-0 gap-3">
          <p class="m-0">{modal.confirmMessage}</p>
          <div class="mt-2 flex flex-wrap items-center justify-end gap-1.5">
            <button type="button" class="btn" onclick={() => appStore.resolveConfirm(false)}>Cancel</button>
            <button
              type="button"
              class={modal.confirmDanger ? "btn btn-danger" : "btn btn-primary"}
              onclick={() => appStore.resolveConfirm(true)}
            >
              {modal.confirmLabel || "Confirm"}
            </button>
          </div>
        </div>
      {/if}
    </div>
  </div>
</div>
