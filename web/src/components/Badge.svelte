<script lang="ts">
  import type { BadgeVariant } from "../lib/types";

  interface Props {
    text: string;
    variant?: BadgeVariant;
    title?: string;
    className?: string;
  }

  let { text, variant = "neutral", title = undefined, className = "" }: Props = $props();
</script>

<span class={`badge badge-${variant}${className ? ` ${className}` : ""}`} {title}>{text}</span>
