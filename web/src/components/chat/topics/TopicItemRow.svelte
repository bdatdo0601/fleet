<script lang="ts">
  import { tick } from "svelte";
  import { relTime } from "../../../lib/chat/format";
  import {
    canMergeTopics,
    formatTopicStatusText,
    loadTopicToneOverride,
    resolveTopicTone,
    saveTopicToneOverride,
    sortTopicsForDrawer,
    TOPIC_COLOR_PALETTE,
    type TopicRecord,
    topicDotClass,
  } from "../../../lib/chat/topics";
  import Badge from "../../Badge.svelte";

  interface Props {
    topic: TopicRecord;
    channel: string;
    topics: readonly TopicRecord[];
    focusedTopicId: string;
    hasMultipleChannels: boolean;
    toneRevision: number;
    mergePickerTopicId: string;
    renameTopicId: string;
    colorPopoverTopicId: string;
    draggingTopicId: string;
    dropTargetTopicId: string;
    onFocusTopic?: (topicId: string, topic: TopicRecord | null) => void;
    onToggleStatus?: (topic: TopicRecord, nextStatus: string) => void;
    onTogglePin?: (topic: TopicRecord) => void;
    onStopTopic?: (topicId: string, topic: TopicRecord) => void;
    onMergeTopic?: (source: TopicRecord, target: TopicRecord) => void;
    onRenameTopic?: (topic: TopicRecord, nextTitle: string) => void;
    onToneChanged: (topicId: string, toneIndex: number | null) => void;
  }

  let {
    topic: t,
    channel,
    topics,
    focusedTopicId,
    hasMultipleChannels,
    toneRevision,
    mergePickerTopicId = $bindable(),
    renameTopicId = $bindable(),
    colorPopoverTopicId = $bindable(),
    draggingTopicId = $bindable(),
    dropTargetTopicId = $bindable(),
    onFocusTopic,
    onToggleStatus,
    onTogglePin,
    onStopTopic,
    onMergeTopic,
    onRenameTopic,
    onToneChanged,
  }: Props = $props();

  let renameValue = $state("");
  let renameInputEl = $state<HTMLInputElement | null>(null);

  function startRename() {
    renameTopicId = renameTopicId === t.id ? "" : t.id;
    renameValue = t.title || "";
    mergePickerTopicId = "";
    colorPopoverTopicId = "";

    if (renameTopicId) {
      void tick().then(() => {
        renameInputEl?.focus();
        renameInputEl?.select();
      });
    }
  }

  function submitRename() {
    const nextTitle = renameValue.trim();
    renameTopicId = "";

    if (nextTitle && nextTitle !== t.title) {
      onRenameTopic?.(t, nextTitle);
    }
  }

  function applyTone(toneOrNull: number | null) {
    saveTopicToneOverride(t.id, toneOrNull);
    colorPopoverTopicId = "";
    onToneChanged(t.id, toneOrNull);
  }

  const topicChannel = $derived(String(t.channel_id || "").trim());
  const isOtherChannel = $derived(Boolean(topicChannel && channel && topicChannel !== channel));
  const isFocused = $derived(Boolean(focusedTopicId && focusedTopicId === t.id && !isOtherChannel));
  const isArchived = $derived(t.status === "archived" || t.status === "done");
  const statusText = $derived(formatTopicStatusText(t));

  const modelText = $derived(
    t.model ? (t.model === "auto" ? "Auto" : String(t.model).split("/").pop()) : "",
  );

  const preview = $derived(t.last_preview || "");
  const mergeTargets = $derived(topics.filter((other) => canMergeTopics(t, other)));

  const orderedMergeTargets = $derived.by(() => {
    if (mergePickerTopicId !== t.id) {
      return [];
    }

    const sorted = sortTopicsForDrawer(mergeTargets);

    return [...sorted.ongoing, ...sorted.archived];
  });

  const canDrag = $derived(Boolean(onMergeTopic && mergeTargets.length > 0));

  const tone = $derived.by(() => {
    const _rev = toneRevision;

    return resolveTopicTone(t.id);
  });

  const overrideTone = $derived.by(() => {
    const _rev = toneRevision;

    return loadTopicToneOverride(t.id);
  });
</script>

<article
  class={`border rounded-[10px] px-[11px] py-[9px] flex flex-col gap-[6px] transition-[border-color,background-color] duration-140 [&[data-topic-tone]]:border-l-[3.5px] [&[data-topic-tone]]:border-l-topic-accent ${
    dropTargetTopicId === t.id
      ? "border-accent border-dashed bg-accent-soft"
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
    if (!onMergeTopic) {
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

    if (!onMergeTopic) {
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
    onclick={() => onFocusTopic?.(t.id, t)}
  >
    <div class="flex items-center gap-[6px] min-w-0">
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
          renameTopicId = "";
          colorPopoverTopicId = "";
        }}
      >
        Merge ▾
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
          startRename();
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
        renameTopicId = "";
      }}
    >
      Color
    </button>
  </div>

  {#if colorPopoverTopicId === t.id}
    <div
      data-topic-popover=""
      class="static mt-1 z-[var(--z-popover)] min-w-[180px] max-w-[min(256px,calc(100vw-24px))] bg-surface border border-border-strong rounded-[8px] shadow-[0_8px_24px_rgba(0,0,0,0.2)] p-1 flex flex-col"
    >
      <div class="border-t-0 mt-0 pt-[6px] px-[6px] pb-1 flex flex-col gap-[6px]">
        <div class="flex items-center justify-between gap-2">
          <span class="text-xs text-text-soft">Topic color</span>
          <button
            type="button"
            class={`btn btn-sm px-2 py-0.5 min-h-6 text-[11px] max-[768px]:min-h-9 max-[768px]:px-[10px] max-[768px]:py-1${overrideTone < 0 ? " border-accent bg-accent-soft text-accent-text" : ""}`}
            aria-pressed={overrideTone < 0 ? "true" : "false"}
            title="Use deterministic automatic color"
            onclick={() => applyTone(null)}
          >
            Auto
          </button>
        </div>
        <fieldset
          class="border-0 m-0 p-0 grid grid-cols-5 gap-[6px]"
          aria-label="Topic color swatches"
        >
          {#each TOPIC_COLOR_PALETTE as pal (pal.id)}
            <button
              type="button"
              class={`w-[26px] h-[26px] p-0 rounded-full border-2 border-[color-mix(in_srgb,var(--surface)_75%,transparent)] bg-topic-accent cursor-pointer justify-self-center transition-[transform,box-shadow] duration-120 hover:scale-[1.08] max-[768px]:w-10 max-[768px]:h-10${tone === pal.id ? " shadow-[0_0_0_2px_var(--surface),0_0_0_4px_var(--topic-accent)]" : ""}`}
              data-topic-tone={String(pal.id)}
              title={pal.label}
              aria-label={`Topic color: ${pal.label}`}
              aria-pressed={overrideTone === pal.id ? "true" : "false"}
              onclick={() => applyTone(pal.id)}
            ></button>
          {/each}
        </fieldset>
      </div>
    </div>
  {/if}

  {#if renameTopicId === t.id && onRenameTopic}
    <div class="flex items-center gap-[6px] mt-1">
      <input
        bind:this={renameInputEl}
        type="text"
        class="flex-1 min-w-0 px-2 py-1 text-xs max-[768px]:text-[16px]"
        bind:value={renameValue}
        aria-label="New topic title"
        onkeydown={(ev) => {
          ev.stopPropagation();

          if (ev.key === "Enter") {
            ev.preventDefault();
            submitRename();
          } else if (ev.key === "Escape") {
            ev.preventDefault();
            renameTopicId = "";
          }
        }}
      />
      <button type="button" class="btn btn-sm btn-primary" onclick={submitRename}>
        Save
      </button>
      <button type="button" class="btn btn-sm" onclick={() => (renameTopicId = "")}>Cancel</button>
    </div>
  {/if}

  {#if mergePickerTopicId === t.id && orderedMergeTargets.length > 0 && onMergeTopic}
    <div class="mt-1 p-[6px] border border-border rounded-[6px] bg-surface flex flex-col gap-1">
      <div class="text-xs text-text-soft">Merge "{t.title || t.slug}" into:</div>
      {#each orderedMergeTargets.slice(0, 8) as dst (dst.id)}
        {@const dstTone = resolveTopicTone(dst.id)}
        <button
          type="button"
          class="flex items-center gap-[6px] w-full border-0 rounded-[4px] px-[6px] py-1 bg-transparent text-text [font:inherit] text-xs cursor-pointer text-left hover:bg-accent-soft [&[data-topic-tone]]:border-l-[3px] [&[data-topic-tone]]:border-l-topic-accent"
          data-topic-tone={dstTone >= 0 ? String(dstTone) : undefined}
          onclick={(ev) => {
            ev.stopPropagation();
            mergePickerTopicId = "";
            onMergeTopic(t, dst);
          }}
        >
          <span class={topicDotClass(dst.attention_state)}></span>
          <code class="inline-code text-xs">${dst.slug}</code>
          <span class="flex-1 min-w-0 truncate text-[13px]">{dst.title || ""}</span>
        </button>
      {/each}
    </div>
  {/if}
</article>
