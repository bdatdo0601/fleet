<script lang="ts">
  import type { Snippet } from "svelte";
  import { KV_DD_CLS, KV_DT_CLS, KV_GRID_CLS } from "../../lib/uiClasses";

  export interface KeyValueItem {
    label: string;
    value?: string;
    mono?: boolean;
    content?: Snippet;
  }

  interface Props {
    items: readonly KeyValueItem[];
    className?: string;
  }

  let { items, className = "" }: Props = $props();
</script>

<dl class={`${KV_GRID_CLS}${className ? ` ${className}` : ""}`}>
  {#each items as item (item.label)}
    <dt class={KV_DT_CLS}>{item.label}</dt>
    <dd class={`${KV_DD_CLS}${item.mono ? " font-mono text-[12px]" : ""}`}>
      {#if item.content}
        {@render item.content()}
      {:else}
        {item.value || "-"}
      {/if}
    </dd>
  {/each}
</dl>
