<script lang="ts">
  import { appStore } from "../lib/stores/app.svelte";

  interface Props {
    text: string;
    label?: string;
    className?: string;
  }

  let { text, label = "Copy", className = "btn btn-sm" }: Props = $props();
  let copied = $state(false);
  let timer: ReturnType<typeof setTimeout> | null = null;

  async function handleClick(ev: MouseEvent) {
    ev.stopPropagation();
    const ok = await appStore.copyText(text);

    if (ok) {
      copied = true;

      if (timer) {
        clearTimeout(timer);
      }

      timer = setTimeout(() => {
        copied = false;
        timer = null;
      }, 1200);
    }
  }
</script>

<button type="button" class={className} onclick={handleClick}>
  {copied ? "Copied" : label}
</button>
