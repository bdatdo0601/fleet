<script lang="ts">
  import { tick } from "svelte";
  import {
    loadTopicToneOverride,
    resolveTopicTone,
    saveTopicToneOverride,
    TOPIC_COLOR_PALETTE,
    type TopicRecord,
    topicDotClass,
  } from "../../../lib/chat/topics";

  interface Props {
    topic: TopicRecord;
    toneRevision: number;
    tone: number;
    writableChannels: readonly { id: string; title?: string }[];
    orderedMergeTargets: readonly TopicRecord[];
    mergePickerTopicId: string;
    movePickerTopicId: string;
    renameTopicId: string;
    colorPopoverTopicId: string;
    onMergeTopic?: (source: TopicRecord, target: TopicRecord) => void;
    onMoveTopicChannel?: (topic: TopicRecord, targetChannel: string) => void;
    onRenameTopic?: (topic: TopicRecord, nextTitle: string) => void;
    onToneChanged: (topicId: string, toneIndex: number | null) => void;
  }

  let {
    topic: t,
    toneRevision,
    tone,
    writableChannels,
    orderedMergeTargets,
    mergePickerTopicId = $bindable(),
    movePickerTopicId = $bindable(),
    renameTopicId = $bindable(),
    colorPopoverTopicId = $bindable(),
    onMergeTopic,
    onMoveTopicChannel,
    onRenameTopic,
    onToneChanged,
  }: Props = $props();

  let renameValue = $state("");
  let renameInputEl = $state<HTMLInputElement | null>(null);

  export function beginRename() {
    renameTopicId = renameTopicId === t.id ? "" : t.id;
    renameValue = t.title || "";
    mergePickerTopicId = "";
    movePickerTopicId = "";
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

  const overrideTone = $derived.by(() => {
    const _rev = toneRevision;

    return loadTopicToneOverride(t.id);
  });

  const moveChannels = $derived(
    writableChannels.filter((c) => c.id && c.id !== "events" && c.id !== t.channel_id),
  );
</script>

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
        {#if dst.channel_id && dst.channel_id !== t.channel_id}
          <span class="px-1.5 py-[1px] rounded-full border border-border font-mono text-[10.5px] text-text-muted">
            #{dst.channel_id}
          </span>
        {/if}
        <code class="inline-code text-xs">${dst.slug}</code>
        <span class="flex-1 min-w-0 truncate text-[13px]">{dst.title || ""}</span>
      </button>
    {/each}
  </div>
{/if}

{#if movePickerTopicId === t.id && moveChannels.length > 0 && onMoveTopicChannel}
  <div class="mt-1 p-[6px] border border-border rounded-[6px] bg-surface flex flex-col gap-1">
    <div class="text-xs text-text-soft">Move "{t.title || t.slug}" to channel:</div>
    <div class="flex flex-wrap items-center gap-1">
      {#each moveChannels as ch (ch.id)}
        <button
          type="button"
          class="btn btn-sm font-mono"
          onclick={(ev) => {
            ev.stopPropagation();
            movePickerTopicId = "";
            onMoveTopicChannel(t, ch.id);
          }}
        >
          #{ch.id}
        </button>
      {/each}
    </div>
  </div>
{/if}
