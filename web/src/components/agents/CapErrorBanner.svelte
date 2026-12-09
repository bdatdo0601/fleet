<script lang="ts">
  import { parseCapError } from "../../lib/agents";

  interface Props {
    error: unknown;
  }

  let { error }: Props = $props();
  const parsed = $derived(parseCapError(error));
</script>

{#if error}
  {#if !parsed.isCapError}
    <div
      class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-current/24 text-[13px] bg-danger-bg text-danger-text min-w-0 wrap-anywhere break-words"
    >
      {parsed.message}
    </div>
  {:else}
    {@const alts = parsed.alternatives.length > 0 ? ` · alternatives: ${parsed.alternatives.join(", ")}` : ""}
    <div
      class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-current/24 text-[13px] bg-warn-bg text-warn-text min-w-0 wrap-anywhere break-words"
    >
      <div class="min-w-0 wrap-anywhere break-words">
        <strong class="font-mono text-xs">{parsed.errorCode}</strong>
        {#if parsed.capability}
          <span class="font-mono text-xs"> ({parsed.capability})</span>
        {/if}
        <div class="text-xs mt-1 min-w-0 wrap-anywhere break-words">{`${parsed.reason}${alts}`}</div>
      </div>
    </div>
  {/if}
{/if}
