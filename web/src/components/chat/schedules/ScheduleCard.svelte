<script lang="ts">
  import { relTime } from "../../../lib/chat/format";
  import {
    formatAskAboutJobPrompt,
    formatFutureRelTime,
    formatNextRun,
    kindBadgeLabel,
    type NormalizedScheduleItem,
    scheduleDotClass,
  } from "../../../lib/chat/schedules";
  import Badge from "../../Badge.svelte";

  interface Props {
    item: NormalizedScheduleItem;
    nowMs: number;
    isExpanded: boolean;
    isBusy: boolean;
    hasRunNow: boolean;
    onTogglePrompt: () => void;
    onTogglePauseResume: () => void;
    onRunNow: () => void;
    onEdit: () => void;
    onPrefillChat?: (promptText: string) => void;
    onNavigate?: (hash: string) => void;
    onOpenSettings?: (tab: string) => void;
    onDeleteTimer: () => void;
    onRemoveNotifyRule: () => void;
    onDeleteWatch: () => void;
  }

  let {
    item,
    nowMs,
    isExpanded,
    isBusy,
    hasRunNow,
    onTogglePrompt,
    onTogglePauseResume,
    onRunNow,
    onEdit,
    onPrefillChat,
    onNavigate,
    onOpenSettings,
    onDeleteTimer,
    onRemoveNotifyRule,
    onDeleteWatch,
  }: Props = $props();

  function buildMetaParts() {
    const parts: string[] = [];

    if (item.run_count > 0) {
      parts.push(
        item.max_runs > 0 ? `Runs ${item.run_count}/${item.max_runs}` : `Ran ${item.run_count}x`,
      );
    } else if (item.max_runs > 0) {
      parts.push(`Max ${item.max_runs} runs`);
    }

    if (item.last_run_at) {
      parts.push(`Last ${relTime(item.last_run_at, nowMs)}`);
    }

    if (item.expires_at) {
      parts.push(`Expires ${formatFutureRelTime(item.expires_at, nowMs)}`);
    }

    if (item.model) {
      const short = String(item.model).split("/").pop();

      if (short) {
        parts.push(short);
      }
    }

    return parts;
  }

  const nextInfo = $derived(
    item.enabled
      ? formatNextRun(item.next_run_at, nowMs)
      : { primary: "Paused", countdown: "", overdue: false, exact: "" },
  );

  const metaParts = $derived(buildMetaParts());
</script>

<article
  class={`border border-border-subtle rounded-[10px] px-[11px] py-[9px] bg-bg flex flex-col gap-[6px] shrink-0 min-w-0 overflow-hidden transition-[border-color,background-color] duration-140${item.enabled ? "" : " opacity-78"}`}
>
  <div class="flex items-center gap-[6px] min-w-0">
    <span class={scheduleDotClass(item)}></span>
    <span class="flex-1 min-w-0 font-semibold text-[13px] truncate" title={item.title}>{item.title}</span>
    <Badge
      text={kindBadgeLabel(item)}
      variant={item.kind === "builtin" ? "neutral" : item.enabled ? "info" : "neutral"}
    />
  </div>

  {#if item.kind === "event_rule" || item.kind === "watch"}
    <div class="flex items-center flex-wrap gap-[6px] text-[12.5px]">
      <span class="text-xs text-text-soft">
        {item.enabled ? "Listening" : item.status === "completed" ? "Completed" : "Inactive"}
      </span>
      {#if item.match_query}
        <code class="font-mono text-[11px] px-[6px] py-[1px] rounded-[5px] bg-surface-alt border border-border-subtle text-text-muted">
          {item.match_query}
        </code>
      {/if}
    </div>
  {:else if item.enabled}
    <div class="flex items-center flex-wrap gap-[6px] text-[12.5px]" title={nextInfo.exact || undefined}>
      <span class="flex-none text-xs text-text-soft">Next:</span>
      <span class="font-semibold text-text">{nextInfo.primary}</span>
      {#if nextInfo.countdown}
        <Badge text={nextInfo.countdown} variant={nextInfo.overdue ? "warn" : "info"} />
      {/if}
    </div>
  {:else}
    <div class="flex items-center flex-wrap gap-[6px] text-[12.5px]">
      <span class="text-xs text-text-soft">
        {item.status === "expired"
          ? "Expired"
          : item.status === "completed"
            ? "Completed"
            : "Paused"}
      </span>
    </div>
  {/if}

  <div class="flex items-center flex-wrap gap-[6px] text-text-muted text-xs">
    <span>{item.cadence}</span>
    {#if item.cron_expr}
      <code class="font-mono text-[11px] px-[6px] py-[1px] rounded-[5px] bg-surface-alt border border-border-subtle text-text-muted">
        {item.cron_expr}
      </code>
    {/if}
  </div>

  <div class="flex items-center flex-wrap gap-0.5 text-xs text-text-soft">
    {#if item.topic_id}
      <button
        type="button"
        class="border-0 p-0 bg-transparent text-accent [font:inherit] text-[length:inherit] cursor-pointer hover:underline"
        title={item.topic_title ? `Open topic: ${item.topic_title}` : "Open bound topic"}
        onclick={() =>
          onNavigate?.(
            `#chat/${encodeURIComponent(item.channel_id)}?topic=${encodeURIComponent(item.topic_id)}`,
          )}
      >
        #{item.channel_id} · ${item.topic_slug || item.topic_id}
      </button>
    {:else}
      <button
        type="button"
        class="border-0 p-0 bg-transparent text-accent [font:inherit] text-[length:inherit] cursor-pointer hover:underline"
        title={`Open #${item.channel_id}`}
        onclick={() => onNavigate?.(`#chat/${encodeURIComponent(item.channel_id)}`)}
      >
        #{item.channel_id}
      </button>
    {/if}
    {#if metaParts.length > 0}
      <span> · {metaParts.join(" · ")}</span>
    {/if}
  </div>

  {#if item.description}
    <button
      type="button"
      class={`${isExpanded ? "block" : "line-clamp-2"} border-0 px-[6px] py-1 rounded-[6px] bg-surface-alt text-text-muted [font:inherit] text-xs leading-[1.4] text-left cursor-pointer w-full min-w-0 wrap-anywhere break-words`}
      title={isExpanded ? "Click to collapse" : "Click to expand full prompt"}
      onclick={onTogglePrompt}
    >
      {item.description}
    </button>
  {/if}

  {#if item.kind === "timer" || item.kind === "watch" || onPrefillChat || ((item.kind === "notify_job" || item.kind === "event_rule") && onNavigate) || (item.kind === "builtin" && (onOpenSettings || (hasRunNow && item.id === "builtin:topic_lifecycle")))}
    <div class="flex flex-wrap items-center gap-[6px]">
      {#if item.kind === "timer"}
        <button
          type="button"
          class="btn btn-sm"
          disabled={isBusy}
          onclick={onTogglePauseResume}
        >
          {item.enabled ? "Pause" : "Resume"}
        </button>
        {#if hasRunNow}
          <button
            type="button"
            class="btn btn-sm"
            disabled={isBusy}
            onclick={onRunNow}
          >
            Run now
          </button>
        {/if}
        <button
          type="button"
          class="btn btn-sm"
          onclick={onEdit}
        >
          Edit
        </button>
      {/if}

      {#if onPrefillChat}
        <button
          type="button"
          class="btn btn-sm"
          title="Ask about this scheduled job in chat"
          onclick={() => onPrefillChat(formatAskAboutJobPrompt(item))}
        >
          Ask
        </button>
      {/if}

      {#if (item.kind === "notify_job" || item.kind === "event_rule") && onNavigate}
        <button type="button" class="btn btn-sm" onclick={() => onNavigate("#inbox")}>
          Inbox
        </button>
      {/if}

      {#if item.kind === "builtin" && hasRunNow && item.id === "builtin:topic_lifecycle"}
        <button
          type="button"
          class="btn btn-sm"
          disabled={isBusy}
          onclick={onRunNow}
        >
          Run now
        </button>
      {/if}

      {#if item.kind === "builtin" && onOpenSettings}
        <button
          type="button"
          class="btn btn-sm"
          onclick={() => onOpenSettings(item.settings_tab || "general")}
        >
          Configure
        </button>
      {/if}

      {#if item.kind === "timer"}
        <button
          type="button"
          class="btn btn-sm btn-danger"
          onclick={onDeleteTimer}
        >
          Delete
        </button>
      {:else if item.kind === "notify_job" || item.kind === "event_rule"}
        <button
          type="button"
          class="btn btn-sm btn-danger"
          onclick={onRemoveNotifyRule}
        >
          Remove
        </button>
      {:else if item.kind === "watch"}
        <button
          type="button"
          class="btn btn-sm btn-danger"
          disabled={isBusy}
          onclick={onDeleteWatch}
        >
          Delete
        </button>
      {/if}
    </div>
  {/if}
</article>
