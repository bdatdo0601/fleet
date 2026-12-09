<script lang="ts">
  import type { Snippet } from "svelte";

  interface Props {
    as?: "div" | "article" | "section";
    padding?: "default" | "compact" | "none";
    className?: string;
    children: Snippet;
  }

  let { as = "div", padding = "default", className = "", children }: Props = $props();

  const padCls = $derived(
    padding === "none" ? "" : padding === "compact" ? "px-3 py-2.5" : "px-4 py-3.5 max-md:p-3",
  );
</script>

<svelte:element
  this={as}
  class={`bg-surface border border-border-subtle rounded-[12px] min-w-0 shadow-card ${padCls}${className ? ` ${className}` : ""}`}
>
  {@render children()}
</svelte:element>
