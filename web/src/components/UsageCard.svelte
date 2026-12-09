<script lang="ts">
  import { relTime } from "../lib/api";
  import type { BadgeVariant } from "../lib/types";
  import Badge from "./Badge.svelte";

  export interface UsageWindow {
    label: string;
    used_percent?: number;
    resets_at?: string;
  }

  export interface UsageMetrics {
    model?: string;
    session_cost_usd?: number | string;
    context_used_pct?: number | string;
    lifetime_tokens?: number | string;
    current_streak_days?: number | string;
    conversations_24h?: number | string;
    steps_24h?: number | string;
    active_conversations?: number | string;
  }

  export interface HarnessUsageItem {
    harness: string;
    plan?: string;
    status?: string;
    detail?: string;
    device?: string;
    source?: string;
    updated_at?: string;
    windows?: UsageWindow[];
    metrics?: UsageMetrics;
  }

  interface Props {
    usageList: HarnessUsageItem[];
    omitHeader?: boolean;
  }

  let { usageList = [], omitHeader = false }: Props = $props();

  const HARNESS_META: [string, string][] = [
    ["claude", "Claude Code"],
    ["codex", "Codex"],
    ["antigravity", "Antigravity"],
  ];

  const byHarness = $derived.by(() => {
    const map = new Map<string, HarnessUsageItem>();

    for (const item of usageList || []) {
      if (item?.harness) {
        map.set(item.harness, item);
      }
    }

    return map;
  });

  function formatResetIn(ts?: string) {
    if (!ts) {
      return "";
    }

    const ms = Date.parse(ts);

    if (Number.isNaN(ms)) {
      return "";
    }

    const secs = Math.floor((ms - Date.now()) / 1000);

    if (secs <= 0) {
      return "resetting soon";
    }

    const days = Math.floor(secs / 86_400);
    const rem = secs % 86_400;
    const hours = Math.floor(rem / 3600);
    const mins = Math.floor((rem % 3600) / 60);

    if (days > 0) {
      return `resets in ${days}d ${hours}h`;
    }

    if (hours > 0) {
      return `resets in ${hours}h ${mins}m`;
    }

    return `resets in ${Math.max(1, mins)}m`;
  }

  function formatMetricSummary(metrics?: UsageMetrics) {
    if (!metrics) {
      return "";
    }

    const parts: string[] = [];

    if (metrics.model) {
      parts.push(String(metrics.model));
    }

    if (metrics.session_cost_usd != null) {
      parts.push(`$${String(metrics.session_cost_usd)}`);
    }

    if (metrics.context_used_pct != null) {
      parts.push(`ctx ${String(metrics.context_used_pct)}%`);
    }

    if (metrics.lifetime_tokens != null) {
      const n = Number(metrics.lifetime_tokens);
      parts.push(`${Number.isFinite(n) ? n.toLocaleString() : String(metrics.lifetime_tokens)} lifetime tokens`);
    }

    if (metrics.current_streak_days != null) {
      parts.push(`${String(metrics.current_streak_days)}d streak`);
    }

    if (metrics.conversations_24h != null) {
      parts.push(`${String(metrics.conversations_24h)} convs/24h`);
    }

    if (metrics.steps_24h != null) {
      parts.push(`${String(metrics.steps_24h)} steps/24h`);
    }

    if (metrics.active_conversations != null && Number(metrics.active_conversations) > 0) {
      parts.push(`${String(metrics.active_conversations)} active`);
    }

    return parts.join(" · ");
  }

  function fillClass(pct: number) {
    if (pct >= 85) {
      return "bg-danger";
    }

    if (pct >= 60) {
      return "bg-warn-text";
    }

    return "bg-ok-text";
  }

  function statusVariant(st?: string) {
    if (st === "ok") {
      return "ok" satisfies BadgeVariant;
    }

    if (st === "error") {
      return "danger" satisfies BadgeVariant;
    }

    return "neutral" satisfies BadgeVariant;
  }
</script>

<div
  class={`min-w-0 rounded-[12px] border border-border-subtle bg-surface px-4 py-3.5 shadow-card max-md:p-3${omitHeader ? "" : " mb-3"}`}
>
  {#if !omitHeader}
    <div class="mb-2.5 flex flex-wrap items-center justify-between gap-2">
      <h3 class="m-0 text-sm font-semibold text-text">Harness Usage &amp; Quotas</h3>
      <span class="text-xs text-text-soft">Claude statusLine · Codex app-server · Antigravity</span>
    </div>
  {/if}
  <div class="grid grid-cols-[repeat(auto-fit,minmax(min(230px,100%),1fr))] gap-2.5">
    {#each HARNESS_META as [id, label] (id)}
      {@const item = byHarness.get(id) ?? null}
      {#if !item}
        <article
          class="flex min-w-0 flex-col gap-2 rounded-[12px] border border-border-subtle bg-surface-alt px-3.5 py-3 shadow-card"
          data-harness={id}
        >
          <div class="flex items-center justify-between gap-2">
            <strong>{label}</strong>
            <Badge text="no data" variant="neutral" />
          </div>
          <div class="mt-2 text-xs text-text-soft">No data reported yet.</div>
        </article>
      {:else}
        {@const windows = Array.isArray(item.windows) ? item.windows : []}
        {@const metText = formatMetricSummary(item.metrics)}
        {@const metaParts = [item.device, item.source, item.updated_at ? relTime(item.updated_at) : ""].filter(Boolean)}
        <article
          class="flex min-w-0 flex-col gap-2 rounded-[12px] border border-border-subtle bg-surface-alt px-3.5 py-3 shadow-card"
          data-harness={id}
        >
          <div class="flex items-center justify-between gap-2">
            <strong>{label}</strong>
            <div class="flex flex-wrap items-center gap-1.5">
              {#if item.plan}
                <Badge text={item.plan} variant="info" />
              {/if}
              <Badge text={item.status || "ok"} variant={statusVariant(item.status)} />
            </div>
          </div>
          <div class="flex flex-col gap-[7px]">
            {#if windows.length > 0}
              {#each windows as w (w.label)}
                {@const pct = Math.max(0, Math.min(100, Number(w.used_percent) || 0))}
                {@const resetTxt = formatResetIn(w.resets_at)}
                <div class="flex flex-col gap-1">
                  <div class="flex items-center justify-between gap-1.5">
                    <span class="text-xs">{w.label}: {Math.round(pct)}%</span>
                    {#if resetTxt}
                      <span class="text-xs text-text-soft">{resetTxt}</span>
                    {/if}
                  </div>
                  <div
                    class="h-[7px] w-full overflow-hidden rounded-full bg-border"
                    role="progressbar"
                    aria-label={`${label} ${w.label}`}
                    aria-valuenow={Math.round(pct)}
                    aria-valuemin={0}
                    aria-valuemax={100}
                  >
                    <div
                      class={`h-full rounded-full transition-[width] duration-200 ${fillClass(pct)}`}
                      style:width={`${pct}%`}
                    ></div>
                  </div>
                </div>
              {/each}
            {:else}
              <div class="mt-1 text-xs text-text-soft">
                {item.detail || (item.status === "ok" ? "Activity tracked (no quota percentages)" : "Unavailable")}
              </div>
            {/if}
            {#if metText}
              <div class="text-xs leading-[1.35] text-text-soft">{metText}</div>
            {/if}
            {#if windows.length > 0 && item.detail}
              <div class="mt-1 text-xs text-text-soft">{item.detail}</div>
            {/if}
          </div>
          {#if metaParts.length > 0}
            <div class="mt-auto border-t border-border pt-1 text-[11px] text-text-soft">{metaParts.join(" · ")}</div>
          {/if}
        </article>
      {/if}
    {/each}
  </div>
</div>
