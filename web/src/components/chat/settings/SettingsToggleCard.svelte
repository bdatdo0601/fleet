<script lang="ts">
  import type { Snippet } from "svelte";
  import { CARD_CLS } from "../../../lib/uiClasses";
  import Badge from "../../Badge.svelte";

  interface Props {
    title: string;
    description: string;
    checked: boolean;
    children: Snippet;
  }

  let { title, description, checked = $bindable(), children }: Props = $props();
</script>

<section class={CARD_CLS}>
  <div class="flex items-center justify-between gap-2.5">
    <label class="flex items-center gap-2 text-[13px] flex-auto min-w-0 cursor-pointer">
      <input type="checkbox" bind:checked />
      <div class="flex flex-col gap-[1px] min-w-0">
        <strong>{title}</strong>
        <div class="text-xs text-text-soft">{description}</div>
      </div>
    </label>
    <Badge text={checked ? "On" : "Off"} variant={checked ? "ok" : "neutral"} />
  </div>
  <div class={`mt-3 pt-3 border-t border-border flex flex-col gap-3 min-w-0${checked ? "" : " hidden"}`}>
    {@render children()}
  </div>
</section>
