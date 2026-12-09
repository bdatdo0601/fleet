<script lang="ts">
  interface Props {
    mode: "board" | "list";
    onChange: (next: "board" | "list") => void;
  }

  let { mode, onChange }: Props = $props();
  const normalized = $derived(mode === "list" ? "list" : "board");
</script>

<fieldset class="seg-control" aria-label="View mode">
  {#each [["board", "Board"], ["list", "List"]] as const as [id, label]}
    <button
      type="button"
      class={`seg-btn${normalized === id ? " active" : ""}`}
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
