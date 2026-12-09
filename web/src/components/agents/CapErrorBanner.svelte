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
    <div class="alert-banner alert-danger">{parsed.message}</div>
  {:else}
    {@const alts = parsed.alternatives.length > 0 ? ` · alternatives: ${parsed.alternatives.join(", ")}` : ""}
    <div class="alert-banner alert-warn">
      <div>
        <strong class="mono">{parsed.errorCode}</strong>
        {#if parsed.capability}
          <span class="mono small"> ({parsed.capability})</span>
        {/if}
        <div class="small mt-1">{`${parsed.reason}${alts}`}</div>
      </div>
    </div>
  {/if}
{/if}
