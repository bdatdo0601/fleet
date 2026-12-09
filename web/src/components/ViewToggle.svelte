<script lang="ts">
  interface Props {
    mode: "board" | "list";
    onChange: (next: "board" | "list") => void;
  }

  let { mode, onChange }: Props = $props();
  const normalized = $derived(mode === "list" ? "list" : "board");
</script>

<fieldset class="inline-flex items-center gap-0.5 rounded-[10px] border border-border-subtle bg-surface-alt p-[3px]" aria-label="View mode">
  {#each [["board", "Board"], ["list", "List"]] as const as [id, label]}
    <button
      type="button"
      class={`cursor-pointer rounded-[7px] border-0 px-[11px] py-[5px] [font:inherit] text-xs transition-[background-color,color,box-shadow] duration-150 ${normalized === id ? "bg-surface font-semibold text-text shadow-btn" : "bg-transparent font-medium text-text-muted hover:text-text"}`}
      aria-pressed={normalized === id ? "true" : "false"}
      onclick={() => {
        if (normalized !== id) {
          onChange(id);
        }
      }}
    >
      {label}
    </button>
  {/each}
</fieldset>
