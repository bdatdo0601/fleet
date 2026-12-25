<script lang="ts">
  import { tick, untrack } from "svelte";
  import { appStore } from "../lib/stores/app.svelte";
  import {
    findVisibleFocusables,
    type ModalDescriptor,
    trapFocusInContainer,
  } from "../lib/stores/appTypes";

  let dialogEl = $state<HTMLDivElement | null>(null);
  let bodyEl = $state<HTMLDivElement | null>(null);
  let closeBtnEl = $state<HTMLButtonElement | null>(null);

  const modal = $derived(appStore.activeModal);
  const open = $derived(Boolean(modal));

  function mountModalBody(node: HTMLElement, item: ModalDescriptor) {
    const cleanup = untrack(() => item.mountBody?.(node));

    return {
      destroy() {
        cleanup?.();
      },
    };
  }

  $effect(() => {
    const activeModal = modal;
    const hostEl = bodyEl;

    if (!(activeModal && hostEl)) {
      return;
    }

    const activeKey = `${activeModal.id ?? ""}:${activeModal.title}:${Boolean(activeModal.confirmMessage)}`;
    void activeKey;

    void tick().then(() => {
      if (!appStore.activeModal) {
        return;
      }

      const visibleLayer = Array.from(hostEl.children).find(
        (child): child is HTMLElement =>
          child instanceof HTMLElement && !child.classList.contains("hidden"),
      );

      const searchRoot = visibleLayer ?? hostEl;
      const target = findVisibleFocusables(searchRoot)[0] || closeBtnEl || dialogEl;

      target?.focus();
    });
  });

  function onBackdropClick(ev: MouseEvent) {
    if (ev.target === ev.currentTarget && !modal?.busy) {
      appStore.closeModal();
    }
  }

  function onBackdropKeydown(ev: KeyboardEvent) {
    if (!open) {
      return;
    }

    if (ev.key === "Escape") {
      if (modal?.disableEscapeClose) {
        return;
      }

      ev.preventDefault();
      ev.stopPropagation();

      if (!modal?.busy) {
        appStore.closeModal();
      }

      return;
    }

    if (ev.key === "Tab" && trapFocusInContainer(dialogEl, ev)) {
      ev.stopPropagation();
    }
  }
</script>

<div
  id="modal-backdrop"
  class={`${open ? "flex" : "hidden"} fixed inset-0 z-50 items-center justify-center bg-[rgba(8,14,19,0.60)] p-4 backdrop-blur-[4px] max-sm:items-end max-sm:p-0`}
  role="dialog"
  aria-modal="true"
  aria-labelledby="modal-title"
  aria-hidden={open ? "false" : "true"}
  inert={!open}
  tabindex="-1"
  onclick={onBackdropClick}
  onkeydown={onBackdropKeydown}
>
  <div
    bind:this={dialogEl}
    tabindex="-1"
    class={`flex min-h-0 flex-col rounded-[14px] border border-border-subtle bg-surface shadow-overlay max-sm:w-full ${modal?.fullscreen ? "h-[calc(100dvh-24px)] max-h-[calc(100dvh-24px)] w-[min(1440px,calc(100vw-24px))] max-sm:h-dvh max-sm:max-h-dvh max-sm:rounded-none max-sm:border-0" : modal?.wide ? "h-[min(760px,90dvh)] max-h-[90dvh] w-[min(980px,100%)] max-md:h-[92dvh] max-sm:max-h-[92dvh] max-sm:rounded-t-[14px] max-sm:rounded-b-none max-sm:border-x-0 max-sm:border-b-0" : "max-h-[90dvh] w-[min(760px,100%)] max-sm:max-h-[92dvh] max-sm:rounded-t-[14px] max-sm:rounded-b-none max-sm:border-x-0 max-sm:border-b-0"}`}
  >
    {#if !modal?.fullscreen}
      <div aria-hidden="true" class="hidden max-sm:flex flex-none justify-center pt-2">
        <span class="h-1 w-9 rounded-full bg-border-strong/60"></span>
      </div>
    {/if}
    <div
      class={modal?.fullscreen
        ? "flex flex-none items-center justify-between gap-2 border-b border-border-subtle px-3 py-2 max-sm:pt-[max(8px,env(safe-area-inset-top))]"
        : "flex flex-none items-center justify-between gap-2.5 border-b border-border-subtle px-4 py-3.5 max-sm:px-3.5 max-sm:py-2.5"}
    >
      <h2 id="modal-title" class="m-0 min-w-0 text-base font-bold break-words">{modal?.title || ""}</h2>
      <button
        bind:this={closeBtnEl}
        id="modal-close"
        type="button"
        class="btn btn-sm btn-ghost max-sm:min-h-[38px] max-sm:px-3"
        aria-label="Close modal"
        disabled={modal?.busy}
        onclick={() => appStore.closeModal()}
      >
        Close
      </button>
    </div>
    <div
      bind:this={bodyEl}
      id="modal-body"
      class={modal?.wide || modal?.fullscreen ? "flex min-h-0 flex-auto flex-col overflow-hidden p-0" : "min-h-0 flex-auto overflow-y-auto [-webkit-overflow-scrolling:touch] p-4 max-sm:px-3.5 max-sm:pt-3.5 max-sm:pb-[calc(18px+env(safe-area-inset-bottom))]"}
    >
      {#each appStore.modalStack as item, idx (item.id ?? `${idx}:${item.title}`)}
        {@const isTop = idx === appStore.modalStack.length - 1}
        {#if item.confirmMessage}
          <div class={isTop ? "contents" : "hidden"} inert={!isTop}>
            <div class="grid min-w-0 gap-3">
              <p class="m-0">{item.confirmMessage}</p>
              <div class="mt-2 flex flex-wrap items-center justify-end gap-1.5">
                <button type="button" class="btn" onclick={() => appStore.resolveConfirm(false)}>Cancel</button>
                <button
                  type="button"
                  class={item.confirmDanger ? "btn btn-danger" : "btn btn-primary"}
                  onclick={() => appStore.resolveConfirm(true)}
                >
                  {item.confirmLabel || "Confirm"}
                </button>
              </div>
            </div>
          </div>
        {:else if item.mountBody}
          <div use:mountModalBody={item} class={isTop ? "contents" : "hidden"} inert={!isTop}></div>
        {/if}
      {/each}
    </div>
  </div>
</div>
