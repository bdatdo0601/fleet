<script lang="ts">
  import {
    acceptBriefingLinkSuggestion,
    dismissBriefingLinkSuggestion,
    formatTrackProvenance,
    isPendingSuggestion,
    resolveTrackBadgeLabel,
    splitBriefingTrack,
    trackStatusDotClass,
    trackStatusVariant,
  } from "../../lib/chat/briefingTracks";
  import { readErrorMessage } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { BriefingLinkSuggestion, BriefingTrack } from "../../lib/triageTypes";
  import Badge from "../Badge.svelte";

  interface Props {
    briefingId: string;
    tracks?: BriefingTrack[];
    suggestedLinks?: BriefingLinkSuggestion[];
    busy?: boolean;
    onChanged?: () => Promise<void> | void;
  }

  let {
    briefingId,
    tracks = [],
    suggestedLinks = [],
    busy = false,
    onChanged,
  }: Props = $props();

  let actionBusy = $state<Record<string, boolean>>({});

  const pendingSuggestions = $derived(
    suggestedLinks.filter(isPendingSuggestion),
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
      appStore.toast(`Split track "${track.label || resolveTrackBadgeLabel(track)}"`, "ok");
      await onChanged?.();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      setBusy(key, false);
    }
  }
</script>

{#if pendingSuggestions.length > 0}
  <div class="flex flex-col items-start gap-1 min-w-0">
    {#each pendingSuggestions as sug (sug.id)}
      {@const targetLabel = sug.target_headline || sug.target_briefing_id}
      {@const pct = Math.round((sug.confidence || 0) * 100)}
      <span
        class="inline-flex items-center rounded-[6px] border border-accent/35 bg-accent-soft/60 text-[10.5px] text-accent-text overflow-hidden max-w-full"
        title={sug.reason ? `${sug.reason} (${pct}%)` : `Suggested link (${pct}%)`}
      >
        <button
          type="button"
          class="bg-transparent border-0 px-2 py-[1px] text-[10.5px] font-medium text-accent-text hover:bg-accent-soft cursor-pointer wrap-anywhere text-left max-md:min-h-10"
          disabled={busy || Boolean(actionBusy[`accept:${sug.id}`])}
          onclick={() => void handleAcceptSuggestion(sug)}
        >
          Link to "{targetLabel}"{pct > 0 ? ` (${pct}%)` : ""}
        </button>
        <button
          type="button"
          class="bg-transparent border-0 self-stretch shrink-0 max-md:min-w-10 border-l border-accent/25 px-1.5 py-[1px] text-[10.5px] text-text-soft hover:text-text hover:bg-accent-soft cursor-pointer"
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

{#if tracks.length >= 2}
  <div class="flex flex-col gap-1">
    <div class="text-[10.5px] font-semibold uppercase tracking-[0.04em] text-text-soft">
      Tracks ({tracks.length})
    </div>
    <div class="rounded-[6px] border border-border-subtle bg-surface-alt/40 divide-y divide-border-subtle/50 min-w-0">
      {#each tracks as track (track.id)}
        {@const dotCls = trackStatusDotClass(track.status)}
        {@const provenance = formatTrackProvenance(track)}
        {@const statusLower = (track.status || "").trim().toLowerCase()}
        <div class="px-2 py-1.5 flex flex-col gap-0.5 min-w-0">
          <div class="flex items-center justify-between gap-1.5 min-w-0">
            <div class="flex items-center gap-1.5 min-w-0 flex-1">
              <span class={`w-1.5 h-1.5 rounded-full shrink-0 ${dotCls}`} aria-hidden="true"></span>
              <Badge text={resolveTrackBadgeLabel(track)} variant="neutral" />
              <span
                class="font-medium text-text wrap-anywhere min-w-0"
                title={`${track.label || track.trace_key} · linked via ${provenance}`}
              >
                {track.label || track.trace_key}
              </span>
              {#if statusLower && statusLower !== "active"}
                <Badge text={track.status} variant={trackStatusVariant(track.status)} />
              {/if}
              {#if track.trusted === false}
                <Badge text="untrusted" variant="warn" title="Untrusted external source" />
              {/if}
            </div>

            <button
              type="button"
              class="btn px-1.5 py-[1px] text-[10.5px] shrink-0"
              disabled={busy || Boolean(actionBusy[`split:${track.id}`])}
              onclick={() => void handleSplitTrack(track)}
            >
              Split
            </button>
          </div>

          {#if track.status_line}
            <div class="text-[11px] text-text-muted line-clamp-2 wrap-anywhere break-words pl-3">
              {track.status_line}
            </div>
          {/if}
        </div>
      {/each}
    </div>
  </div>
{/if}
