<script lang="ts">
  import { relTime } from "../../../lib/chat/format";
  import { cleanUntrustedEventDisplay } from "../../../lib/chat/messages";
  import {
    canMergeTopics,
    formatTopicStatusText,
    resolveTopicTone,
    sortTopicsForDrawer,
    type TopicRecord,
    topicDotClass,
  } from "../../../lib/chat/topics";
  import Badge from "../../Badge.svelte";
  import TopicRowPickers from "./TopicRowPickers.svelte";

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
    mergePickerTopicId: string;
    movePickerTopicId?: string;
    renameTopicId: string;
    colorPopoverTopicId: string;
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
    mergePickerTopicId = $bindable(),
    movePickerTopicId = $bindable(""),
    renameTopicId = $bindable(),
    colorPopoverTopicId = $bindable(),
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

  let pickersRef = $state<{ beginRename: () => void } | null>(null);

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
    if (mergePickerTopicId !== t.id) {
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
    mergePickerTopicId = "";
    onMergeTopic(src, t);
  }}
>
  <button
    type="button"
    class="bg-transparent border-0 p-0 text-left w-full text-inherit [font:inherit] cursor-pointer flex flex-col gap-[3px]"
    onclick={() => (selectMode ? onToggleSelect?.(t.id) : onFocusTopic?.(t.id, t))}
  >
    <div class="flex items-center gap-[6px] min-w-0">
      {#if selectMode}
        <input
          type="checkbox"
          class="flex-none w-4 h-4 accent-accent cursor-pointer"
          checked={selected}
          aria-label={`Select ${t.title || t.slug}`}
          onclick={(ev) => {
            ev.stopPropagation();
            onToggleSelect?.(t.id);
          }}
        />
      {/if}
      <span class={topicDotClass(t.attention_state)}></span>
      <span class="flex-1 min-w-0 font-semibold text-[13px] truncate">{t.title || t.slug}</span>
      {#if t.pinned}
        <Badge text="pinned" variant="info" />
      {/if}
      <span class="flex-none text-[11px] text-text-soft">{relTime(t.updated_at)}</span>
    </div>
    <div class="text-xs text-text-soft">
      {#if topicChannel && (hasMultipleChannels || isOtherChannel)}
        <span
          class={`inline-flex items-center px-[6px] py-[1px] mr-[5px] rounded-full border font-mono text-[11px] leading-[1.4] ${isOtherChannel ? "border-[color-mix(in_srgb,var(--accent)_32%,var(--border))] bg-accent-soft text-accent-text" : "border-border bg-surface text-text-muted"}`}
        >
          #{topicChannel}
        </span>
      {/if}
      <code class="inline-code">${t.slug}</code>
      {#if statusText}
        <span> · {statusText}</span>
      {/if}
      {#if modelText}
        <span class="font-mono text-xs"> · {modelText}</span>
      {/if}
    </div>
    {#if preview}
      <div class="truncate text-xs text-text-soft">{preview}</div>
    {/if}
  </button>

  {#if !selectMode}
    <div class="flex flex-wrap items-center gap-[6px]">
      <button
        type="button"
        class="btn btn-sm"
        class:btn-primary={isFocused}
        title={isOtherChannel ? `Switch to #${topicChannel} and focus this topic` : undefined}
        onclick={() => onFocusTopic?.(isFocused ? "" : t.id, isFocused ? null : t)}
      >
        {isOtherChannel ? "Open" : isFocused ? "Focused" : "Focus"}
      </button>

      {#if t.attention_state === "running" || t.attention_state === "queued"}
        <button
          type="button"
          class="btn btn-sm btn-danger"
          onclick={() => onStopTopic?.(t.id, t)}
        >
          Stop
        </button>
      {/if}

      <button
        type="button"
        class="btn btn-sm"
        title={t.pinned ? "Unpin topic" : "Pin topic (prevents auto-archive)"}
        onclick={() => onTogglePin?.(t)}
      >
        {t.pinned ? "Unpin" : "Pin"}
      </button>

      <button
        type="button"
        class="btn btn-sm"
        onclick={() => onToggleStatus?.(t, isArchived ? "ongoing" : "done")}
      >
        {isArchived ? "Reopen" : "✓ Done"}
      </button>

      {#if onMergeTopic && mergeTargets.length > 0}
        <button
          type="button"
          class="btn btn-sm"
          class:btn-primary={mergePickerTopicId === t.id}
          title="Merge this topic into another topic (or drag onto another card)"
          onclick={(ev) => {
            ev.stopPropagation();
            mergePickerTopicId = mergePickerTopicId === t.id ? "" : t.id;
            movePickerTopicId = "";
            renameTopicId = "";
            colorPopoverTopicId = "";
          }}
        >
          Merge ▾
        </button>
      {/if}

      {#if onMoveTopicChannel && moveTargetsCount > 0}
        <button
          type="button"
          class="btn btn-sm"
          class:btn-primary={movePickerTopicId === t.id}
          title="Move topic to another channel"
          onclick={(ev) => {
            ev.stopPropagation();
            movePickerTopicId = movePickerTopicId === t.id ? "" : t.id;
            mergePickerTopicId = "";
            renameTopicId = "";
            colorPopoverTopicId = "";
          }}
        >
          Move ▾
        </button>
      {/if}

      {#if onRenameTopic}
        <button
          type="button"
          class="btn btn-sm"
          class:btn-primary={renameTopicId === t.id}
          title="Rename topic (locks title from auto-updates)"
          onclick={(ev) => {
            ev.stopPropagation();
            pickersRef?.beginRename();
          }}
        >
          Rename
        </button>
      {/if}

      <button
        type="button"
        data-topic-color-btn=""
        class="btn btn-sm"
        class:btn-primary={colorPopoverTopicId === t.id}
        title="Pick topic accent color"
        aria-label="Topic color"
        aria-expanded={colorPopoverTopicId === t.id ? "true" : "false"}
        onclick={(ev) => {
          ev.stopPropagation();
          colorPopoverTopicId = colorPopoverTopicId === t.id ? "" : t.id;
          mergePickerTopicId = "";
          movePickerTopicId = "";
          renameTopicId = "";
        }}
      >
        Color
      </button>
    </div>

    <TopicRowPickers
      bind:this={pickersRef}
      topic={t}
      {toneRevision}
      {tone}
      {writableChannels}
      {orderedMergeTargets}
      bind:mergePickerTopicId
      bind:movePickerTopicId
      bind:renameTopicId
      bind:colorPopoverTopicId
      {onMergeTopic}
      {onMoveTopicChannel}
      {onRenameTopic}
      {onToneChanged}
    />
  {/if}
</article>
