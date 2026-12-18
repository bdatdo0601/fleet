<script lang="ts">
  import { relTime } from "../../lib/api";
  import {
    fetchApprovalTrace,
    fetchDigestTrace,
    fetchEventTrace,
  } from "../../lib/eventsTrace";
  import type { BadgeVariant, EventTraceReport } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";

  interface Props {
    mode: "event" | "digest" | "approval";
    targetId: number | string;
    onNavigate?: (hash: string) => void;
  }

  let { mode, targetId, onNavigate }: Props = $props();

  let loading = $state(false);
  let loadError = $state("");
  let report = $state<EventTraceReport | null>(null);

  function stageVariant(stage: string) {
    switch (stage.toLowerCase()) {
      case "notify":
      case "triage":
        return "info" satisfies BadgeVariant;
      case "hitl":
        return "warn" satisfies BadgeVariant;
      default:
        return "neutral" satisfies BadgeVariant;
    }
  }

  function outcomeVariant(outcome: string) {
    switch (outcome.toLowerCase()) {
      case "escalate":
      case "investigate":
      case "direct_notify":
      case "notify":
      case "approved":
      case "replayed":
        return "ok" satisfies BadgeVariant;
      case "hitl_ask":
      case "urgent":
      case "defer":
      case "hold":
      case "deferred":
        return "warn" satisfies BadgeVariant;
      case "hitl_deny":
      case "denied":
      case "dead":
      case "discarded":
      case "failed":
        return "danger" satisfies BadgeVariant;
      case "digest":
      case "open":
      case "silent":
      case "ignore_events":
        return "info" satisfies BadgeVariant;
      default:
        return "neutral" satisfies BadgeVariant;
    }
  }

  function trustVariant(verdict?: string) {
    switch ((verdict || "").toLowerCase()) {
      case "untrusted":
        return "warn" satisfies BadgeVariant;
      case "trusted":
        return "ok" satisfies BadgeVariant;
      default:
        return "neutral" satisfies BadgeVariant;
    }
  }

  function loadTraceReport(curMode: Props["mode"], curTarget: number | string) {
    if (curMode === "event") {
      return fetchEventTrace(Number(curTarget));
    }

    if (curMode === "digest") {
      return fetchDigestTrace(String(curTarget));
    }

    return fetchApprovalTrace(String(curTarget));
  }

  $effect(() => {
    const curMode = mode;
    const curTarget = targetId;
    let cancelled = false;

    async function load() {
      loading = true;
      loadError = "";

      try {
        const res = await loadTraceReport(curMode, curTarget);

        if (!cancelled) {
          report = res;
        }
      } catch (err) {
        if (!cancelled) {
          loadError = err instanceof Error ? err.message : "Failed to load provenance trace";
          report = null;
        }
      } finally {
        if (!cancelled) {
          loading = false;
        }
      }
    }

    if (curTarget !== "" && curTarget !== 0) {
      void load();
    }

    return () => {
      cancelled = true;
    };
  });
</script>

<div class="rounded-[10px] border border-border-subtle bg-bg px-3 py-2.5 flex flex-col gap-2 text-xs min-w-0 overflow-hidden">
  {#if loading}
    <div class="text-text-soft">Loading decision trace…</div>
  {:else if loadError}
    <AlertBanner variant="danger" role="alert">{loadError}</AlertBanner>
  {:else if report}
    {#if report.digest}
      <div class="flex flex-wrap items-center justify-between gap-2 pb-1.5 border-b border-border-subtle">
        <div class="flex flex-wrap items-center gap-1.5 min-w-0">
          <Badge text={`Digest: ${report.digest.status || "open"}`} variant="info" />
          <span class="font-medium text-text min-w-0 max-w-full truncate">{report.digest.title || report.digest.id}</span>
        </div>
        <div class="flex flex-wrap items-center gap-1.5">
          {#if report.digest.id && onNavigate}
            <button
              type="button"
              class="btn btn-sm"
              onclick={() =>
                onNavigate(`#agent/triage/digests/${encodeURIComponent(report?.digest?.id || "")}`)}
            >
              View in Triage
            </button>
          {/if}
          {#if report.digest.escalated_channel && onNavigate}
            <button
              type="button"
              class="btn btn-sm"
              onclick={() => {
                const ch = report?.digest?.escalated_channel || "general";
                const top = report?.digest?.escalated_topic_id;
                onNavigate(
                  top ? `#chat/${encodeURIComponent(ch)}?topic=${encodeURIComponent(top)}` : `#chat/${encodeURIComponent(ch)}`,
                );
              }}
            >
              Open #{report.digest.escalated_channel}
            </button>
          {/if}
        </div>
      </div>
    {/if}

    {#if report.raw_events && report.raw_events.length > 0}
      <div class="flex flex-col gap-1 pb-1.5 border-b border-border-subtle">
        <span class="text-[11px] font-medium text-text-soft">Raw events ({report.raw_events.length})</span>
        <ul class="m-0 p-0 list-none flex flex-col gap-1">
          {#each report.raw_events as ev, idx (`${ev.id}:${idx}`)}
            <li class="rounded-[6px] border border-border-subtle bg-surface px-2 py-1 flex flex-col gap-0.5">
              <div class="flex flex-wrap items-center gap-1.5 min-w-0">
                <span class="font-mono text-[11px] text-text-muted">{ev.type}</span>
                {#if ev.source}
                  <span class="text-[11px] text-text-soft">{ev.source}</span>
                {/if}
                {#if ev.actor}
                  <span class="text-[11px] text-text-soft">actor: {ev.actor}</span>
                {/if}
              </div>
              {#if ev.title}
                <div class="font-medium text-text break-words">{ev.title}</div>
              {/if}
              {#if ev.summary && ev.summary !== ev.title}
                <div class="text-text-muted break-words">{ev.summary}</div>
              {/if}
            </li>
          {/each}
        </ul>
      </div>
    {/if}

    {#if report.decisions.length === 0}
      <div class="text-text-soft">No recorded decisions yet.</div>
    {:else}
      <ol class="m-0 p-0 list-none flex flex-col gap-1.5 min-w-0">
        {#each report.decisions as dec (dec.id)}
          <li class="flex flex-col gap-0.5 pl-2.5 border-l-2 border-border-strong min-w-0">
            <div class="flex flex-wrap items-center gap-1.5 min-w-0">
              <Badge text={dec.stage} variant={stageVariant(dec.stage)} />
              <Badge text={dec.outcome} variant={outcomeVariant(dec.outcome)} />
              {#if dec.trust_verdict}
                <Badge text={dec.trust_verdict} variant={trustVariant(dec.trust_verdict)} />
              {/if}
              <span class="text-text-soft font-mono text-[11px] min-w-0 wrap-anywhere break-words">
                {dec.actor_type}{dec.actor_id ? `:${dec.actor_id}` : ""}
              </span>
              {#if dec.channel_id}
                <span class="text-text-soft">#{dec.channel_id}</span>
              {/if}
              <span class="text-text-soft ml-auto">{relTime(dec.created_at)}</span>
            </div>
            {#if dec.reason}
              <div class="text-text-muted min-w-0 wrap-anywhere break-words">{dec.reason}</div>
            {/if}
            {#if dec.trust_source}
              <div class="text-[11px] text-text-soft min-w-0 wrap-anywhere break-words">Trust source: {dec.trust_source}</div>
            {/if}
          </li>
        {/each}
      </ol>
    {/if}

    {#if report.approvals && report.approvals.length > 0}
      <div class="pt-1 border-t border-border-subtle flex flex-wrap items-center gap-1.5">
        <span class="text-text-soft">Approvals:</span>
        {#each report.approvals as apr (apr.id)}
          <Badge
            text={`${apr.tool_name || apr.id}: ${apr.status || "pending"}`}
            variant={apr.status === "approved" ? "ok" : apr.status === "denied" ? "danger" : "warn"}
          />
        {/each}
      </div>
    {/if}
  {/if}
</div>
