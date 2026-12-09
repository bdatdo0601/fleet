<script lang="ts">
  import { appStore } from "../lib/stores/app.svelte";

  const BASE_TOAST_CLASS =
    "pointer-events-auto flex max-w-full items-start gap-2 rounded-[10px] border border-l-[3.5px] px-[13px] py-[11px] text-[13px] leading-[1.35] font-medium wrap-anywhere break-words shadow-overlay";

  function toastClass(kind: string) {
    if (kind === "ok") {
      return `${BASE_TOAST_CLASS} border-toast-ok-border bg-toast-ok-bg text-ok-text`;
    }

    if (kind === "warn") {
      return `${BASE_TOAST_CLASS} border-toast-warn-border bg-toast-warn-bg text-warn-text`;
    }

    if (kind === "error") {
      return `${BASE_TOAST_CLASS} border-toast-error-border bg-toast-error-bg text-danger-text`;
    }

    return `${BASE_TOAST_CLASS} border-toast-border bg-toast-bg text-text`;
  }
</script>

<div
  id="toast-container"
  class="pointer-events-none fixed right-4 bottom-4 z-80 flex max-w-[min(380px,calc(100vw-32px))] flex-col gap-2 max-md:right-3 max-md:bottom-[calc(74px+env(safe-area-inset-bottom))] max-md:left-3 max-md:max-w-none view-chat:top-[calc(var(--vvt,0px)+56px+env(safe-area-inset-top))] view-chat:right-[max(12px,env(safe-area-inset-right))] view-chat:bottom-auto view-chat:left-auto view-chat:max-w-[min(360px,calc(100vw-24px))] view-chat:max-md:top-[calc(var(--vvt,0px)+54px+env(safe-area-inset-top))] view-chat:max-md:right-[max(12px,env(safe-area-inset-right))] view-chat:max-md:bottom-auto view-chat:max-md:left-[max(12px,env(safe-area-inset-left))] view-chat:max-md:max-w-none"
  aria-live="polite"
>
  {#each appStore.toasts as t (t.id)}
    <div class={toastClass(t.kind)}>
      <span class="line-clamp-3 min-w-0 flex-auto">{t.message}</span>
      <button
        type="button"
        class="flex-none cursor-pointer border-0 bg-transparent px-0.5 py-0 text-base leading-[1.1] text-inherit opacity-75 hover:opacity-100"
        aria-label="Dismiss notification"
        onclick={() => appStore.dismissToast(t.id)}
      >
        ×
      </button>
    </div>
  {/each}
</div>
