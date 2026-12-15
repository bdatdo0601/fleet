<script lang="ts">
  import type { HITLScorecard } from "../../lib/chat/permissions";
  import type { BadgeVariant } from "../../lib/types";
  import Badge from "../Badge.svelte";

  interface Props {
    scorecard: HITLScorecard;
  }

  let { scorecard }: Props = $props();

  function bandVariant(band: string) {
    switch ((band || "").toLowerCase()) {
      case "auto":
        return "ok" satisfies BadgeVariant;
      case "read_only":
        return "info" satisfies BadgeVariant;
      case "deny":
        return "danger" satisfies BadgeVariant;
      default:
        return "warn" satisfies BadgeVariant;
    }
  }

  function formatDelta(delta: number) {
    return delta >= 0 ? `+${delta}` : String(delta);
  }
</script>

<div class="flex flex-wrap items-center gap-1.5 text-[11px] text-text-soft min-w-0">
  <Badge text={`Score ${scorecard.score}/100 · ${scorecard.band}`} variant={bandVariant(scorecard.band)} />
  {#if scorecard.factors && scorecard.factors.length > 0}
    {#each scorecard.factors as factor (factor.key)}
      <span
        class="px-1.5 py-0.5 rounded-[5px] bg-surface-alt border border-border-subtle text-text-muted"
        title={factor.reason}
      >
        {factor.label} {formatDelta(factor.delta)}
      </span>
    {/each}
  {/if}
</div>
