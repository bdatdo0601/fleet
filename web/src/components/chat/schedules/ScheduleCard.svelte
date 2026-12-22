<script lang="ts">
  import {
    formatAskAboutJobPrompt,
    formatFutureRelTime,
    formatNextRun,
    kindBadgeLabel,
    type NormalizedScheduleItem,
    scheduleDotClass,
  } from "../../../lib/chat/schedules";
  import { relTime } from "../../../lib/format";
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
    onDeleteWatch,
  }: Props = $props();

  const nextInfo = $derived(
    item.enabled
      ? formatNextRun(item.next_run_at, nowMs)
      : { primary: "Paused", countdown: "", overdue: false, exact: "" },
  );

  const metaParts = $derived.by(() => {
    const parts: string[] = [];

    if (item.run_count > 0) {
      parts.push(item.max_runs > 0 ? `Runs ${item.run_count}/${item.max_runs}` : `Ran ${item.run_count}x`);
    } else if (item.max_runs > 0) {
      parts.push(`Max ${item.max_runs} runs`);
    }

    if (item.last_run_at) {
      parts.push(`Last ${relTime(item.last_run_at, nowMs)}`);
    }

    if (item.expires_at) {
      parts.push(`Expires ${formatFutureRelTime(item.expires_at, nowMs)}`);
    }

    const shortModel = item.model ? item.model.split("/").pop() : "";

    if (shortModel) {
      parts.push(shortModel);
    }

    return parts;
  });

  const canRunNow = $derived(
    hasRunNow && (item.kind === "timer" || (item.kind === "builtin" && item.id === "builtin:topic_lifecycle")),
  );

  const showActions = $derived(
    item.kind === "timer" ||
      item.kind === "watch" ||
      Boolean(onPrefillChat) ||
      (item.kind === "builtin" && (Boolean(onOpenSettings) || canRunNow)),
  );

  const navHash = $derived(
    item.topic_id
      ? `#chat/${encodeURIComponent(item.channel_id)}?topic=${encodeURIComponent(item.topic_id)}`
      : `#chat/${encodeURIComponent(item.channel_id)}`,
  );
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

  {#if item.kind === "watch"}
    <div class="flex items-center flex-wrap gap-[6px] text-[12.5px]">
      <span class="text-xs text-text-soft">
        {item.enabled ? "Listening" : item.status === "completed" ? "Completed" : "Inactive"}
      </span>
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
        {item.status === "expired" ? "Expired" : item.status === "completed" ? "Completed" : "Paused"}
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
    <button
      type="button"
      class="border-0 p-0 bg-transparent text-accent [font:inherit] text-[length:inherit] cursor-pointer hover:underline"
      title={item.topic_id ? (item.topic_title ? `Open topic: ${item.topic_title}` : "Open bound topic") : `Open #${item.channel_id}`}
      onclick={() => onNavigate?.(navHash)}
    >
      #{item.channel_id}{item.topic_id ? ` · $${item.topic_slug || item.topic_id}` : ""}
    </button>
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

  {#if showActions}
    <div class="flex flex-wrap items-center gap-[6px]">
      {#if item.kind === "timer"}
        <button type="button" class="btn btn-sm" disabled={isBusy} onclick={onTogglePauseResume}>
          {item.enabled ? "Pause" : "Resume"}
        </button>
        {#if canRunNow}
          <button type="button" class="btn btn-sm" disabled={isBusy} onclick={onRunNow}>Run now</button>
        {/if}
        <button type="button" class="btn btn-sm" onclick={onEdit}>Edit</button>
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

      {#if item.kind === "builtin" && canRunNow}
        <button type="button" class="btn btn-sm" disabled={isBusy} onclick={onRunNow}>Run now</button>
      {/if}

      {#if item.kind === "builtin" && onOpenSettings}
        <button type="button" class="btn btn-sm" onclick={() => onOpenSettings(item.settings_tab || "general")}>
          Configure
        </button>
      {/if}

      {#if item.kind === "timer" || item.kind === "watch"}
        <button
          type="button"
          class="btn btn-sm btn-danger"
          disabled={item.kind === "watch" && isBusy}
          onclick={item.kind === "timer" ? onDeleteTimer : onDeleteWatch}
        >
          Delete
        </button>
      {/if}
    </div>
  {/if}
</article>
