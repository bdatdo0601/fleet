<script lang="ts">
  import type { Snippet } from "svelte";

  interface Props {
    label: string;
    forId?: string;
    hint?: string;
    extraClass?: string;
    children: Snippet<[string]>;
  }

  let { label, forId = undefined, hint = "", extraClass = "", children }: Props = $props();
  const uid = $props.id();
  const controlId = $derived(forId || `fleet-field-${uid}`);
</script>

<div class={`flex min-w-0 flex-col gap-[5px]${extraClass ? ` ${extraClass}` : ""}`}>
  <label class="text-xs font-semibold text-text-muted" for={controlId}>{label}</label>
  {@render children(controlId)}
  {#if hint}
    <div class="text-xs break-words text-text-soft">{hint}</div>
  {/if}
</div>
