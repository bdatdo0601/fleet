<script lang="ts">
  import {
    acceptBriefingLinkSuggestion,
    dismissBriefingLinkSuggestion,
    formatCollapsedTrackPill,
    formatTrackProvenance,
    splitBriefingTrack,
    trackKindBadgeLabel,
    trackStatusDotClass,
    trackStatusVariant,
  } from "../../lib/chat/briefingTracks";
  import { readErrorMessage } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { BriefingLinkSuggestion, BriefingTrack } from "../../lib/triageTypes";
  import Badge from "../Badge.svelte";
  import ExternalLinkChips from "../ui/ExternalLinkChips.svelte";

  interface Props {
    briefingId: string;
    tracks?: BriefingTrack[];
    suggestedLinks?: BriefingLinkSuggestion[];
    mode: "collapsed" | "expanded";
    busy?: boolean;
    onChanged?: () => Promise<void> | void;
  }

  let {
    briefingId,
    tracks = [],
    suggestedLinks = [],
    mode,
    busy = false,
    onChanged,
  }: Props = $props();

  let actionBusy = $state<Record<string, boolean>>({});

  const pendingSuggestions = $derived(
    suggestedLinks.filter((sug) => (sug.status || "pending").trim().toLowerCase() === "pending"),
  );

  function setBusy(key: string, next: boolean) {
    if (next) {
      actionBusy = { ...actionBusy, [key]: true };
    } else {
      const copy = { ...actionBusy };
      delete copy[key];
      actionBusy = copy;
    }
  }

  async function handleAcceptSuggestion(sug: BriefingLinkSuggestion) {
    const key = `accept:${sug.id}`;

    if (busy || actionBusy[key]) {
      return;
    }

    setBusy(key, true);

    try {
      await acceptBriefingLinkSuggestion(briefingId, sug.id);
      appStore.toast("Linked related briefing", "ok");
      await onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      setBusy(key, false);
    }
  }

  async function handleDismissSuggestion(sug: BriefingLinkSuggestion) {
    const key = `dismiss:${sug.id}`;

    if (busy || actionBusy[key]) {
      return;
    }

    setBusy(key, true);

    try {
      await dismissBriefingLinkSuggestion(briefingId, sug.id);
      appStore.toast("Dismissed link suggestion", "ok");
      await onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      setBusy(key, false);
    }
  }

  async function handleSplitTrack(track: BriefingTrack) {
    const key = `split:${track.id}`;

    if (busy || actionBusy[key]) {
      return;
    }

    setBusy(key, true);

    try {
      await splitBriefingTrack(briefingId, track.id);
      appStore.toast(`Split track "${track.label || trackKindBadgeLabel(track.kind)}"`, "ok");
      await onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      setBusy(key, false);
    }
  }
</script>

{#if mode === "collapsed" && (tracks.length >= 2 || pendingSuggestions.length > 0)}
  <div class="pl-4 flex flex-wrap items-center gap-1 min-w-0">
    {#if tracks.length >= 2}
      {#each tracks as track (track.id)}
        {@const dotCls = trackStatusDotClass(track.status)}
        {@const provenance = formatTrackProvenance(track)}
        <span
          class="inline-flex items-center gap-1 px-1.5 py-[1px] rounded-full border border-border-subtle bg-surface-alt/70 text-[10.5px] text-text-muted max-w-[190px]"
          title={`${trackKindBadgeLabel(track.kind)}: ${track.label} (${track.status})${track.status_line ? ` — ${track.status_line}` : ""} [${provenance}]`}
        >
          <span class={`w-1.5 h-1.5 rounded-full shrink-0 ${dotCls}`} aria-hidden="true"></span>
          <span class="truncate">{formatCollapsedTrackPill(track)}</span>
        </span>
      {/each}
    {/if}

    {#each pendingSuggestions as sug (sug.id)}
      {@const targetLabel = sug.target_headline || sug.target_briefing_id}
      {@const pct = Math.round((sug.confidence || 0) * 100)}
      <span
        class="inline-flex items-center rounded-full border border-accent/35 bg-accent-soft/60 text-[10.5px] text-accent-text overflow-hidden max-w-full"
        title={sug.reason ? `${sug.reason} (${pct}%)` : `Suggested link (${pct}%)`}
      >
        <button
          type="button"
          class="bg-transparent border-0 px-2 py-[1px] text-[10.5px] font-medium text-accent-text hover:bg-accent-soft cursor-pointer truncate max-w-[230px]"
          disabled={busy || Boolean(actionBusy[`accept:${sug.id}`])}
          onclick={() => void handleAcceptSuggestion(sug)}
        >
          Link to "{targetLabel}"{pct > 0 ? ` (${pct}%)` : ""}
        </button>
        <button
          type="button"
          class="bg-transparent border-0 border-l border-accent/25 px-1.5 py-[1px] text-[10.5px] text-text-soft hover:text-text hover:bg-accent-soft cursor-pointer"
          aria-label="Dismiss link suggestion"
          title="Dismiss link suggestion"
          disabled={busy || Boolean(actionBusy[`dismiss:${sug.id}`])}
          onclick={() => void handleDismissSuggestion(sug)}
        >
          ×
        </button>
      </span>
    {/each}
  </div>
{/if}

{#if mode === "expanded" && tracks.length > 0}
  <div class="flex flex-col gap-1">
    <div class="text-[10.5px] font-semibold uppercase tracking-[0.04em] text-text-soft">
      Tracks ({tracks.length})
    </div>
    <div class="rounded-[6px] border border-border-subtle bg-surface-alt/40 divide-y divide-border-subtle/50 min-w-0">
      {#each tracks as track (track.id)}
        {@const provenance = formatTrackProvenance(track)}
        <div class="px-2 py-1.5 flex flex-col gap-1 min-w-0">
          <div class="flex flex-wrap items-center justify-between gap-1.5 min-w-0">
            <div class="flex flex-wrap items-center gap-1 min-w-0">
              <Badge text={trackKindBadgeLabel(track.kind)} variant="neutral" />
              <span
                class="font-medium text-text truncate max-w-[240px]"
                title={`${track.label} · linked via ${provenance}`}
              >
                {track.label || track.trace_key}
              </span>
              <Badge text={track.status || "active"} variant={trackStatusVariant(track.status || "active")} />
              {#if track.trusted === false}
                <Badge text="untrusted" variant="warn" title="Untrusted external source" />
              {/if}
              <span class="text-[10px] text-text-soft font-mono">{provenance}</span>
            </div>

            {#if tracks.length >= 2}
              <button
                type="button"
                class="btn px-1.5 py-[1px] text-[10.5px]"
                disabled={busy || Boolean(actionBusy[`split:${track.id}`])}
                onclick={() => void handleSplitTrack(track)}
              >
                Split
              </button>
            {/if}
          </div>

          {#if track.status_line}
            <div class="text-[11px] text-text-muted wrap-anywhere break-words">{track.status_line}</div>
          {/if}

          {#if track.external_links && track.external_links.length > 0}
            <ExternalLinkChips links={track.external_links} compact={true} max={3} />
          {/if}
        </div>
      {/each}
    </div>
  </div>
{/if}
