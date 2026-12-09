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

<div class={extraClass ? `field ${extraClass}` : "field"}>
  <label for={controlId}>{label}</label>
  {@render children(controlId)}
  {#if hint}
    <div class="field-hint">{hint}</div>
  {/if}
</div>
