<script lang="ts">
  import { TOPIC_COLOR_PALETTE } from "../../../lib/chat/topics";

  interface Props {
    activeTone: number;
    overrideTone: number;
    bordered?: boolean;
    onSelect: (tone: number | null) => void;
  }

  let { activeTone, overrideTone, bordered = false, onSelect }: Props = $props();
</script>

<div
  class={`${bordered ? "border-t border-border-subtle mt-1" : "border-t-0 mt-0"} pt-[6px] px-[6px] pb-1 flex flex-col gap-[6px]`}
>
  <div class="flex items-center justify-between gap-2">
    <span class="text-xs text-text-soft">Topic color</span>
    <button
      type="button"
      class={`btn btn-sm px-2 py-0.5 min-h-6 text-[11px] max-[768px]:min-h-9 max-[768px]:px-[10px] max-[768px]:py-1${overrideTone < 0 ? " border-accent bg-accent-soft text-accent-text" : ""}`}
      aria-pressed={overrideTone < 0 ? "true" : "false"}
      title="Use deterministic automatic color"
      onclick={(ev) => {
        ev.stopPropagation();
        onSelect(null);
      }}
    >
      Auto
    </button>
  </div>
  <fieldset class="border-0 m-0 p-0 grid grid-cols-5 gap-[6px]" aria-label="Topic color swatches">
    {#each TOPIC_COLOR_PALETTE as tone (tone.id)}
      <button
        type="button"
        class={`w-[26px] h-[26px] p-0 rounded-full border-2 border-[color-mix(in_srgb,var(--surface)_75%,transparent)] bg-topic-accent cursor-pointer justify-self-center transition-[transform,box-shadow] duration-120 hover:scale-[1.08] max-[768px]:w-10 max-[768px]:h-10${activeTone === tone.id ? " shadow-[0_0_0_2px_var(--surface),0_0_0_4px_var(--topic-accent)]" : ""}`}
        data-topic-tone={String(tone.id)}
        title={tone.label}
        aria-label={`Topic color: ${tone.label}`}
        aria-pressed={overrideTone === tone.id ? "true" : "false"}
        onclick={(ev) => {
          ev.stopPropagation();
          onSelect(tone.id);
        }}
      ></button>
    {/each}
  </fieldset>
</div>
