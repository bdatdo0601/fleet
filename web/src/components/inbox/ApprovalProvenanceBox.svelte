<script lang="ts">
  import type { ApprovalRecord, BadgeVariant } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import EventTraceTimeline from "../events/EventTraceTimeline.svelte";
  import HITLScorecardBadge from "./HITLScorecardBadge.svelte";

  interface Props {
    approval: ApprovalRecord;
    onNavigate?: (hash: string) => void;
  }

  let { approval, onNavigate }: Props = $props();
  let traceOpen = $state(false);

  function effectVariant(effectClass?: string) {
    switch ((effectClass || "").toLowerCase()) {
      case "host_privileged":
        return "danger" satisfies BadgeVariant;
      case "external_effect":
        return "warn" satisfies BadgeVariant;
      case "internal_write":
        return "info" satisfies BadgeVariant;
      default:
        return "neutral" satisfies BadgeVariant;
    }
  }

  function effectLabel(effectClass?: string) {
    switch ((effectClass || "").toLowerCase()) {
      case "read_only":
        return "Read-only";
      case "internal_write":
        return "Internal write";
      case "external_effect":
        return "External effect";
      case "host_privileged":
        return "Host privileged";
      default:
        return effectClass || "";
    }
  }

  const hasProvenance = $derived(
    Boolean(
      approval.hitl_reason ||
        approval.hitl_rule ||
        approval.hitl_effect_class ||
        approval.trigger_source ||
        approval.trigger_actor ||
        approval.trigger_digest_id ||
        Boolean(approval.hitl_scorecard) ||
        (approval.untrusted_events && approval.untrusted_events.length > 0),
    ),
  );
</script>

{#if hasProvenance}
  <div class="rounded-[10px] border border-border-subtle bg-bg px-3 py-2 flex flex-col gap-1.5 text-xs min-w-0 overflow-hidden">
    <div class="flex flex-wrap items-center justify-between gap-2 min-w-0">
      <div class="flex flex-wrap items-center gap-1.5 min-w-0">
        {#if approval.hitl_effect_class}
          <Badge
            text={effectLabel(approval.hitl_effect_class)}
            variant={effectVariant(approval.hitl_effect_class)}
          />
        {/if}
        {#if approval.hitl_reason}
          <span class="font-medium text-text min-w-0 wrap-anywhere break-words">Why flagged: {approval.hitl_reason}</span>
        {/if}
        {#if approval.hitl_rule}
          <code class="font-mono text-[11px] px-1.5 py-0.5 rounded-[5px] bg-surface-alt border border-border-subtle text-text-muted max-w-full min-w-0 wrap-anywhere break-words">
            {approval.hitl_rule}
          </code>
        {/if}
      </div>
      <button
        type="button"
        class="btn btn-sm shrink-0"
        aria-expanded={traceOpen}
        onclick={() => {
          traceOpen = !traceOpen;
        }}
      >
        {traceOpen ? "Hide Trace" : "Trace Decision"}
      </button>
    </div>

    {#if approval.trigger_source || approval.trigger_actor || approval.trigger_digest_id}
      <div class="flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[11px] text-text-soft min-w-0 wrap-anywhere break-words">
        {#if approval.trigger_source}
          <span>Source: <span class="text-text-muted">{approval.trigger_source}</span></span>
        {/if}
        {#if approval.trigger_actor}
          <span>Actor: <span class="text-text-muted">{approval.trigger_actor}</span></span>
        {/if}
        {#if approval.trigger_digest_id}
          <span>Digest: <code class="font-mono wrap-anywhere break-all">{approval.trigger_digest_id}</code></span>
        {/if}
      </div>
    {/if}

    {#if approval.hitl_scorecard}
      <HITLScorecardBadge scorecard={approval.hitl_scorecard} />
    {/if}

    {#if approval.untrusted_events && approval.untrusted_events.length > 0}
      <div class="flex flex-wrap items-center gap-1.5 text-[11px] text-text-soft min-w-0">
        <span>Untrusted input:</span>
        {#each approval.untrusted_events as ev, i (`${ev.source}:${ev.type}:${ev.actor || ""}:${i}`)}
          <span class="px-1.5 py-0.5 rounded-[5px] bg-surface-alt border border-border-subtle text-text-muted max-w-full min-w-0 wrap-anywhere break-words">
            {ev.source} · {ev.type}{ev.actor ? ` (${ev.actor})` : ""}{ev.trust_source ? ` [${ev.trust_source}]` : ""}
          </span>
        {/each}
      </div>
    {/if}

    {#if traceOpen}
      <div class="pt-1">
        <EventTraceTimeline mode="approval" targetId={approval.id} {onNavigate} />
      </div>
    {/if}
  </div>
{/if}
