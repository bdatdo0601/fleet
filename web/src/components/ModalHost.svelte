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
  class={`modal-backdrop${open ? "" : " hidden"}`}
  role="dialog"
  aria-modal="true"
  aria-labelledby="modal-title"
  aria-hidden={open ? "false" : "true"}
  tabindex="-1"
  onclick={onBackdropClick}
  onkeydown={onBackdropKeydown}
>
  <div class={`modal${modal?.wide ? " modal-wide" : ""}${modal?.fullscreen ? " modal-fullscreen" : ""}`}>
    <div class="modal-header">
      <h2 id="modal-title" class="modal-title">{modal?.title || ""}</h2>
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
    <div bind:this={bodyEl} id="modal-body" class="modal-body">
      {#if modal?.confirmMessage}
        <div class="form-grid">
          <p class="m-0">{modal.confirmMessage}</p>
          <div class="actions-row flex-end mt-2">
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
