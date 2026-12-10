<script lang="ts">
  import type { Snippet } from "svelte";
  import {
    ALERT_DANGER_CLS,
    ALERT_INFO_CLS,
    ALERT_OK_CLS,
    ALERT_WARN_CLS,
  } from "../../lib/uiClasses";

  interface Props {
    variant?: "danger" | "warn" | "info" | "ok";
    role?: "alert" | "status";
    className?: string;
    children: Snippet;
    actions?: Snippet;
  }

  let { variant = "info", role = "status", className = "", children, actions }: Props = $props();

  const variantCls = $derived(
    variant === "danger"
      ? ALERT_DANGER_CLS
      : variant === "warn"
        ? ALERT_WARN_CLS
        : variant === "ok"
          ? ALERT_OK_CLS
          : ALERT_INFO_CLS,
  );
</script>

<div class={`${variantCls}${className ? ` ${className}` : ""}`} {role}>
  <div class="min-w-0 flex-1">{@render children()}</div>
  {#if actions}
    <div class="flex flex-wrap items-center gap-2 shrink-0">{@render actions()}</div>
  {/if}
</div>
