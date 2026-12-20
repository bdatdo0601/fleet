<script lang="ts">
  import { relTime } from "../../../lib/chat/format";
  import { cleanUntrustedEventDisplay } from "../../../lib/chat/messages";
  import { detachSessionFromTopic, formatShortSessionId } from "../../../lib/chat/sessionOwnerApi";
  import {
    canMergeTopics,
    formatTopicStatusText,
    resolveTopicTone,
    sortTopicsForDrawer,
    type TopicRecord,
    topicDotClass,
  } from "../../../lib/chat/topics";
  import SvgIcon from "../../SvgIcon.svelte";
  import TopicRowPickers from "./TopicRowPickers.svelte";
  import type { TopicPanel } from "./topicsDrawerHelpers";

  interface Props {
    topic: TopicRecord;
    channel: string;
    topics: readonly TopicRecord[];
    writableChannels?: readonly { id: string; title?: string }[];
    focusedTopicId: string;
    hasMultipleChannels: boolean;
    toneRevision: number;
    selectMode?: boolean;
    selected?: boolean;
    panel: TopicPanel;
    draggingTopicId: string;
    dropTargetTopicId: string;
    onToggleSelect?: (topicId: string) => void;
    onFocusTopic?: (topicId: string, topic: TopicRecord | null) => void;
    onToggleStatus?: (topic: TopicRecord, nextStatus: string) => void;
    onTogglePin?: (topic: TopicRecord) => void;
    onStopTopic?: (topicId: string, topic: TopicRecord) => void;
    onMergeTopic?: (source: TopicRecord, target: TopicRecord) => void;
    onMoveTopicChannel?: (topic: TopicRecord, targetChannel: string) => void;
    onRenameTopic?: (topic: TopicRecord, nextTitle: string) => void;
    onToneChanged: (topicId: string, toneIndex: number | null) => void;
  }

  let {
    topic: t,
    channel,
    topics,
    writableChannels = [],
    focusedTopicId,
    hasMultipleChannels,
    toneRevision,
    selectMode = false,
    selected = false,
    panel = $bindable(),
    draggingTopicId = $bindable(),
    dropTargetTopicId = $bindable(),
    onToggleSelect,
    onFocusTopic,
    onToggleStatus,
    onTogglePin,
    onStopTopic,
    onMergeTopic,
    onMoveTopicChannel,
    onRenameTopic,
    onToneChanged,
  }: Props = $props();

  let trigger = $state<HTMLButtonElement>();

  function closePanel() {
    panel = null;
    trigger?.focus();
  }

  const expanded = $derived(panel && panel.kind !== "tools" && panel.topicId === t.id ? panel.kind : null);
  const actionClass = "text-xs text-text-muted hover:text-text hover:bg-surface-alt py-1.5 rounded-md cursor-pointer max-md:min-h-10";

  const topicChannel = $derived(String(t.channel_id || "").trim());
  const isOtherChannel = $derived(Boolean(topicChannel && channel && topicChannel !== channel));
  const isFocused = $derived(Boolean(focusedTopicId && focusedTopicId === t.id && !isOtherChannel));
  const isArchived = $derived(t.status === "archived" || t.status === "done");
  const statusText = $derived(formatTopicStatusText(t));

  const modelText = $derived(
    t.model ? (t.model === "auto" ? "Auto" : String(t.model).split("/").pop()) : "",
  );

  const preview = $derived(
    cleanUntrustedEventDisplay(t.last_preview || "", { stripMatchedHeading: true })
  );

  const mergeTargets = $derived(topics.filter((other) => canMergeTopics(t, other)));

  const moveTargetsCount = $derived(
    writableChannels.filter((c) => c.id && c.id !== "events" && c.id !== t.channel_id).length,
  );

  const orderedMergeTargets = $derived.by(() => {
    if (expanded !== "merge") {
      return [];
    }

    const sorted = sortTopicsForDrawer(mergeTargets);

    return [...sorted.ongoing, ...sorted.archived];
  });

  const canDrag = $derived(!selectMode && Boolean(onMergeTopic && mergeTargets.length > 0));

  const tone = $derived.by(() => {
    const _rev = toneRevision;

    return resolveTopicTone(t.id);
  });
</script>

<article
  class={`border rounded-[10px] px-[11px] py-[9px] flex flex-col gap-[6px] shrink-0 min-w-0 transition-[border-color,background-color] duration-140 [&[data-topic-tone]]:border-l-[3.5px] [&[data-topic-tone]]:border-l-topic-accent ${
    dropTargetTopicId === t.id
      ? "border-accent border-dashed bg-accent-soft"
      : selected
        ? "border-accent bg-accent-soft"
        : isFocused
          ? "border-accent bg-accent-soft [&[data-topic-tone]]:border-topic-accent [&[data-topic-tone]]:border-l-[3.5px] [&[data-topic-tone]]:bg-[color-mix(in_srgb,var(--topic-accent)_12%,var(--surface))]"
          : "border-border-subtle bg-bg"
  }${draggingTopicId === t.id ? " opacity-45" : ""}`}
  data-topic-tone={tone >= 0 ? String(tone) : undefined}
  draggable={canDrag}
  title={canDrag ? "Drag onto another topic to merge" : undefined}
  ondragstart={(ev) => {
    if (!canDrag) {
      return;
    }

    draggingTopicId = t.id;

    if (ev.dataTransfer) {
      ev.dataTransfer.effectAllowed = "move";
      ev.dataTransfer.setData("text/plain", t.id);
    }
  }}
  ondragend={() => {
    draggingTopicId = "";
    dropTargetTopicId = "";
  }}
  ondragover={(ev) => {
    if (!onMergeTopic || selectMode) {
      return;
    }

    const src = topics.find((item) => item.id === draggingTopicId);

    if (!(src && canMergeTopics(src, t))) {
      return;
    }

    ev.preventDefault();

    if (ev.dataTransfer) {
      ev.dataTransfer.dropEffect = "move";
    }

    dropTargetTopicId = t.id;
  }}
  ondragleave={() => {
    if (dropTargetTopicId === t.id) {
      dropTargetTopicId = "";
    }
  }}
  ondrop={(ev) => {
    dropTargetTopicId = "";

    if (!onMergeTopic || selectMode) {
      return;
    }

    const srcId = draggingTopicId || ev.dataTransfer?.getData("text/plain") || "";
    draggingTopicId = "";
    const src = topics.find((item) => item.id === srcId);

    if (!(src && canMergeTopics(src, t))) {
      return;
    }

    ev.preventDefault();
    panel = null;
    onMergeTopic(src, t);
  }}
>
  <div class="relative flex flex-wrap items-start gap-1">
    {#if selectMode}
      <input
        type="checkbox"
        class="relative z-[1] mt-0.5 flex-none size-4 accent-accent cursor-pointer"
        checked={selected}
        aria-label={`Select ${t.title || t.slug}`}
        onchange={() => onToggleSelect?.(t.id)}
      />
    {/if}
    <button
      type="button"
      class="flex flex-1 min-w-0 gap-1.5 items-start text-left cursor-pointer after:absolute after:inset-0"
      aria-pressed={selectMode ? selected : isFocused}
      title={selectMode ? undefined : isOtherChannel ? `Switch to #${topicChannel} and focus this topic` : isFocused ? "Clear topic focus" : "Focus this topic"}
      onclick={() => {
        panel = null;
        if (selectMode) {
          onToggleSelect?.(t.id);
        } else {
          onFocusTopic?.(isFocused ? "" : t.id, isFocused ? null : t);
        }
      }}
    >
      <span class={`${topicDotClass(t.attention_state)} mt-1.5`}></span>
      <span class="flex-1 min-w-0 font-semibold text-[13px] line-clamp-2 wrap-anywhere">{t.title || t.slug}</span>
      {#if t.incognito}
        <span class="badge badge-info text-[10px] shrink-0" title="Incognito topic (excluded from memory extraction & recall)">
          Incognito
        </span>
      {/if}
      {#if t.pinned}
        <span class="mt-0.5 text-accent-text">
          <SvgIcon paths="M16 3l5 5-3 1-4 5-1 5-8-8 5-1 5-4zM9 15l-6 6" className="size-4" />
          <span class="sr-only">Pinned</span>
        </span>
      {/if}
    </button>
    <span class="text-[11px] text-text-soft leading-5">{relTime(t.updated_at)}</span>
    {#if !selectMode}
      {#if onStopTopic && (t.attention_state === "running" || t.attention_state === "queued")}
        <button type="button" class="relative z-[1] btn btn-sm btn-danger -my-1 max-md:min-h-10" onclick={() => onStopTopic?.(t.id, t)}>
          Stop
        </button>
      {:else if isArchived && onToggleStatus}
        <button
          type="button"
          class="relative z-[1] btn btn-sm -my-1 max-md:min-h-10"
          onclick={() => onToggleStatus?.(t, "ongoing")}
        >
          Reopen
        </button>
      {/if}
      <button
        type="button"
        bind:this={trigger}
        data-topic-trigger
        class="relative grid place-items-center size-8 -my-1.5 -mr-1 shrink-0 rounded-lg text-text-muted hover:bg-surface-alt aria-expanded:bg-surface-alt cursor-pointer max-md:size-10"
        aria-label={`Actions for ${t.title || t.slug}`}
        aria-expanded={Boolean(expanded)}
        onclick={() => (panel = expanded ? null : { kind: "actions", topicId: t.id })}
      >{expanded ? "×" : "•••"}</button>
    {/if}
    <div class="basis-full min-w-0 text-xs text-text-soft wrap-anywhere">
      {#if topicChannel && (hasMultipleChannels || isOtherChannel)}
        <span
          class={`inline-flex items-center px-[6px] py-[1px] mr-[5px] rounded-full border font-mono text-[11px] leading-[1.4] ${isOtherChannel ? "border-[color-mix(in_srgb,var(--accent)_32%,var(--border))] bg-accent-soft text-accent-text" : "border-border bg-surface text-text-muted"}`}
        >
          #{topicChannel}
        </span>
      {/if}
      <code class="inline-code">${t.slug}</code>
      {#if t.continued_from_topic_id}
        <span class="inline-flex items-center px-1 py-[0.5px] ml-1 rounded border border-border-subtle bg-surface-alt/60 text-[10px] text-text-soft">
          Continued
        </span>
      {/if}
      {#if statusText}
        <span> · {statusText}</span>
      {/if}
      {#if modelText}
        <span class="font-mono text-xs inline-block"> · {modelText}</span>
      {/if}
    </div>
    {#if preview}
      <div class="w-full truncate text-xs text-text-soft">{preview}</div>
    {/if}
    {#if (t.linked_briefings?.length ?? 0) > 0 || (t.attached_sessions?.length ?? 0) > 0}
      <div class="relative z-[1] flex flex-wrap items-center gap-1 basis-full pt-0.5">
        {#each t.linked_briefings ?? [] as lb (lb.briefing_id)}
          <span
            class="inline-flex items-center px-1.5 py-[1px] rounded-[5px] border border-warn-border/70 bg-warn-soft/35 text-[10px] text-text-muted max-w-[160px] truncate"
            title={`Briefing: ${lb.headline} (${lb.state})`}
          >
            {lb.headline}
          </span>
        {/each}
        {#each t.attached_sessions ?? [] as sess (sess.session_id)}
          <span
            class="inline-flex items-center gap-1 px-1.5 py-[1px] rounded-[5px] border border-border-subtle bg-surface-alt/60 font-mono text-[10px] text-text-muted"
            title={sess.session_id}
          >
            <span>{formatShortSessionId(sess.session_id)}</span>
            <button
              type="button"
              class="border-0 bg-transparent p-0 text-[10px] text-text-soft hover:text-danger-text cursor-pointer"
              aria-label={`Detach ${sess.session_id}`}
              onclick={() => void detachSessionFromTopic(t.id, sess.session_id)}
            >
              ×
            </button>
          </span>
        {/each}
      </div>
    {/if}
  </div>

  {#if !selectMode && expanded}
    <div data-topic-panel class="border-t border-border-subtle pt-1 min-w-0">
      {#if expanded === "actions"}
        <div class="grid grid-cols-3 gap-1">
          {#if onTogglePin}
            <button
              type="button"
              class={actionClass}
              title={t.pinned ? "Unpin topic" : "Pin topic (prevents auto-archive)"}
              onclick={() => {
                closePanel();
                onTogglePin?.(t);
              }}
            >{t.pinned ? "Unpin" : "Pin"}</button>
          {/if}
          {#if onToggleStatus}
            <button
              type="button"
              class={actionClass}
              onclick={() => {
                closePanel();
                onToggleStatus?.(t, isArchived ? "ongoing" : "done");
              }}
            >{isArchived ? "Reopen" : "Done"}</button>
          {/if}
          {#if onRenameTopic}
            <button type="button" class={actionClass} title="Rename topic (locks title from auto-updates)" onclick={() => (panel = { kind: "rename", topicId: t.id })}>
              Rename
            </button>
          {/if}
          {#if onMergeTopic && mergeTargets.length > 0}
            <button type="button" class={actionClass} onclick={() => (panel = { kind: "merge", topicId: t.id })}>
              Merge
            </button>
          {/if}
          {#if onMoveTopicChannel && moveTargetsCount > 0}
            <button type="button" class={actionClass} onclick={() => (panel = { kind: "move", topicId: t.id })}>
              Move
            </button>
          {/if}
          <button type="button" class={actionClass} onclick={() => (panel = { kind: "color", topicId: t.id })}>
            Color
          </button>
        </div>
      {:else}
        <TopicRowPickers
          topic={t}
          {toneRevision}
          {tone}
          {writableChannels}
          {orderedMergeTargets}
          kind={expanded}
          onClose={closePanel}
          {onMergeTopic}
          {onMoveTopicChannel}
          {onRenameTopic}
          {onToneChanged}
        />
      {/if}
    </div>
  {/if}
</article>
