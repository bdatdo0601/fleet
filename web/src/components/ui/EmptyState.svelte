<script lang="ts">
  import type { Snippet } from "svelte";
  import { EMPTY_BOX_CLS } from "../../lib/uiClasses";

  interface Props {
    title?: string;
    description?: string;
    className?: string;
    children?: Snippet;
    actions?: Snippet;
  }

  let { title = "", description = "", className = "", children, actions }: Props = $props();
</script>

<div class={`${EMPTY_BOX_CLS}${className ? ` ${className}` : ""}`}>
  {#if title}
    <div class="font-semibold text-[13px] text-text mb-1">{title}</div>
  {/if}
  {#if description}
    <p class="m-0 text-xs text-text-soft">{description}</p>
  {/if}
  {#if children}
    {@render children()}
  {/if}
  {#if actions}
    <div class="mt-2.5 flex flex-wrap items-center justify-center gap-2">{@render actions()}</div>
  {/if}
</div>
