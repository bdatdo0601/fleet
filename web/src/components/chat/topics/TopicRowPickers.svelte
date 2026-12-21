<script lang="ts">
  import { onMount } from "svelte";
  import {
    loadTopicToneOverride,
    resolveTopicTone,
    saveTopicToneOverride,
    type TopicRecord,
    topicDotClass,
  } from "../../../lib/chat/topics";
  import TopicColorPicker from "./TopicColorPicker.svelte";
  import { getTopicsDrawerContext } from "./topicsDrawerHelpers";

  interface Props {
    topic: TopicRecord;
    tone: number;
    orderedMergeTargets: readonly TopicRecord[];
    kind: "rename" | "move" | "merge" | "color";
    onClose: () => void;
  }

  let { topic: t, tone, orderedMergeTargets, kind, onClose }: Props = $props();
  const ctx = getTopicsDrawerContext();

  let renameValue = $state("");
  let renameInputEl = $state<HTMLInputElement | null>(null);

  onMount(() => {
    if (kind === "rename") {
      renameValue = t.title || "";
      renameInputEl?.focus();
      renameInputEl?.select();
    }
  });

  function focusFirstOption(node: HTMLElement) {
    node.querySelector("button")?.focus();
  }

  function submitRename() {
    const nextTitle = renameValue.trim();
    onClose();

    if (nextTitle && nextTitle !== t.title) {
      ctx.onRenameTopic?.(t, nextTitle);
    }
  }

  function applyTone(toneOrNull: number | null) {
    saveTopicToneOverride(t.id, toneOrNull);
    onClose();
    ctx.notifyToneChanged(t.id, toneOrNull);
  }

  const overrideTone = $derived.by(() => {
    const _rev = ctx.toneRevision;

    return loadTopicToneOverride(t.id);
  });

  const moveChannels = $derived(
    ctx.writableChannels.filter((c) => c.id && c.id !== "events" && c.id !== t.channel_id),
  );
</script>

{#if kind === "color"}
  <div
    use:focusFirstOption
    class="static mt-1 z-[var(--z-popover)] min-w-[180px] max-w-[min(256px,calc(100vw-24px))] bg-surface border border-border-strong rounded-[8px] shadow-[0_8px_24px_rgba(0,0,0,0.2)] p-1 flex flex-col"
  >
    <TopicColorPicker activeTone={tone} {overrideTone} onSelect={applyTone} />
  </div>
{/if}

{#if kind === "rename" && ctx.onRenameTopic}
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
          onClose();
        }
      }}
    />
    <button type="button" class="btn btn-sm btn-primary max-md:min-h-10" onclick={submitRename}>Save</button>
    <button type="button" class="btn btn-sm max-md:min-h-10" onclick={onClose}>Cancel</button>
  </div>
{/if}

{#if kind === "merge" && orderedMergeTargets.length > 0 && ctx.onMergeTopic}
  <div use:focusFirstOption class="mt-1 p-[6px] border border-border rounded-[6px] bg-surface flex flex-col gap-1">
    <div class="text-xs text-text-soft">Merge "{t.title || t.slug}" into:</div>
    {#each orderedMergeTargets.slice(0, 8) as dst (dst.id)}
      {@const dstTone = resolveTopicTone(dst.id)}
      <button
        type="button"
        class="flex items-center gap-[6px] max-md:min-h-10 w-full border-0 rounded-[4px] px-[6px] py-1 bg-transparent text-text [font:inherit] text-xs cursor-pointer text-left hover:bg-accent-soft [&[data-topic-tone]]:border-l-[3px] [&[data-topic-tone]]:border-l-topic-accent"
        data-topic-tone={dstTone >= 0 ? String(dstTone) : undefined}
        onclick={(ev) => {
          ev.stopPropagation();
          onClose();
          ctx.onMergeTopic?.(t, dst);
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

{#if kind === "move" && moveChannels.length > 0 && ctx.onMoveTopicChannel}
  <div use:focusFirstOption class="mt-1 p-[6px] border border-border rounded-[6px] bg-surface flex flex-col gap-1">
    <div class="text-xs text-text-soft">Move "{t.title || t.slug}" to channel:</div>
    <div class="flex flex-wrap items-center gap-1">
      {#each moveChannels as ch (ch.id)}
        <button
          type="button"
          class="btn btn-sm font-mono max-md:min-h-10"
          onclick={(ev) => {
            ev.stopPropagation();
            onClose();
            ctx.onMoveTopicChannel?.(t, ch.id);
          }}
        >
          #{ch.id}
        </button>
      {/each}
    </div>
  </div>
{/if}
