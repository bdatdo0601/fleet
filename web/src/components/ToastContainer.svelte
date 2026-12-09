<script lang="ts">
  import { appStore } from "../lib/stores/app.svelte";

  function toastClass(kind: string) {
    if (kind === "ok") {
      return "toast toast-ok";
    }

    if (kind === "warn") {
      return "toast toast-warn";
    }

    if (kind === "error") {
      return "toast toast-error";
    }

    return "toast";
  }
</script>

<div id="toast-container" class="toast-container" aria-live="polite">
  {#each appStore.toasts as t (t.id)}
    <div class={toastClass(t.kind)}>
      <span class="toast-msg">{t.message}</span>
      <button
        type="button"
        class="toast-close"
        aria-label="Dismiss notification"
        onclick={() => appStore.dismissToast(t.id)}
      >
        ×
      </button>
    </div>
  {/each}
</div>
