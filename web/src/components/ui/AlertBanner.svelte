<script lang="ts">
  import type { Snippet } from "svelte";
  import { ALERT_DANGER_CLS, ALERT_INFO_CLS, ALERT_WARN_CLS } from "../../lib/uiClasses";

  interface Props {
    variant?: "danger" | "warn" | "info" | "ok";
    role?: "alert" | "status";
    className?: string;
    children: Snippet;
    actions?: Snippet;
  }

  let { variant = "info", role = "status", className = "", children, actions }: Props = $props();

  const BASE_OK_CLS =
    "flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-[color-mix(in_srgb,currentColor_24%,transparent)] text-[13px] bg-ok-bg text-ok-text";

  const variantCls = $derived(
    variant === "danger"
      ? ALERT_DANGER_CLS
      : variant === "warn"
        ? ALERT_WARN_CLS
        : variant === "ok"
          ? BASE_OK_CLS
          : ALERT_INFO_CLS,
  );
</script>

<div class={`${variantCls}${className ? ` ${className}` : ""}`} {role}>
  <div class="min-w-0 flex-1">{@render children()}</div>
  {#if actions}
    <div class="flex flex-wrap items-center gap-2 shrink-0">{@render actions()}</div>
  {/if}
</div>
