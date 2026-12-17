<script lang="ts">
  import { setEventTrustRule } from "../../lib/eventsTrace";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { DigestItem } from "../../lib/types";

  interface Props {
    item: DigestItem;
    canManageTrust: boolean;
    onTrustUpdated?: () => Promise<void> | void;
  }

  let { item, canManageTrust, onTrustUpdated }: Props = $props();

  let busy = $state(false);
  let pickerOpen = $state(false);

  const isUntrusted = $derived(item.trusted === false);

  const target = $derived.by(() => {
    const firstRef = item.untrusted_events?.[0];

    const matchingRaw = isUntrusted
      ? (item.raw_events?.find((ev) => !ev.trusted) ?? item.raw_events?.[0])
      : item.raw_events?.[0];

    return {
      source: firstRef?.source || matchingRaw?.source || item.source || item.category || "fleet",
      type: firstRef?.type || matchingRaw?.event_type || "*",
      actor: firstRef?.actor || matchingRaw?.actor || "",
      trustSource: firstRef?.trust_source || matchingRaw?.trust_source || "",
    };
  });

  const hasFutureTrustedOverride = $derived(
    isUntrusted && Boolean(item.raw_events?.some((ev) => !ev.trusted && ev.current_rule_trusted === true)),
  );

  const nextTrust = $derived<"trusted" | "untrusted">(isUntrusted ? "trusted" : "untrusted");
  const actionLabel = $derived(isUntrusted ? "Trust future" : "Untrust future");

  async function applyRule(scope: "actor" | "category") {
    if (busy) {
      return;
    }

    busy = true;

    try {
      await setEventTrustRule({
        source: target.source,
        type: target.type,
        actor: target.actor,
        trust: nextTrust,
        scope,
        note: `${nextTrust === "trusted" ? "Trusted" : "Untrusted"} future events from Digest ${item.id}`,
      });

      const targetDesc =
        scope === "actor" && target.actor ? `actor ${target.actor}` : `${target.source} (${target.type})`;

      appStore.toast(`Future rule set to ${nextTrust} for ${targetDesc}`, "ok");
      pickerOpen = false;
      await onTrustUpdated?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to save event trust rule", "error");
    } finally {
      busy = false;
    }
  }

  function handleActionClick() {
    if (target.actor) {
      pickerOpen = !pickerOpen;

      return;
    }

    void applyRule("category");
  }
</script>

{#if isUntrusted || canManageTrust}
  <div
    class={isUntrusted
      ? "rounded-[8px] border border-warn/35 bg-warn/10 px-2.5 py-2 flex flex-wrap items-center justify-between gap-2 text-xs min-w-0"
      : "rounded-[8px] border border-border-subtle bg-surface-alt/50 px-2.5 py-1.5 flex flex-wrap items-center justify-between gap-2 text-xs min-w-0"}
  >
    <div class="flex flex-col gap-0.5 min-w-0 flex-1">
      {#if isUntrusted}
        <span class="font-medium text-warn">
          Untrusted external input ({target.source} · {target.type}{target.actor ? ` · actor ${target.actor}` : ""})
        </span>
        <span class="text-[11px] text-text-soft">
          {hasFutureTrustedOverride
            ? "Future rule trusts new matching events; this already-ingested digest stays untrusted."
            : "Triage isolates untrusted text inside safety fences and requires confirmation for side effects."}
        </span>
      {:else}
        <span class="text-text-soft">
          Trusted ingest source ({target.source} · {target.type}{target.actor ? ` · actor ${target.actor}` : ""})
        </span>
      {/if}
    </div>

    {#if canManageTrust}
      <div class="flex flex-wrap items-center gap-1.5 shrink-0">
        {#if pickerOpen && target.actor}
          <button
            type="button"
            class="btn btn-sm"
            disabled={busy}
            onclick={() => void applyRule("actor")}
          >
            This actor ({target.actor})
          </button>
          <button
            type="button"
            class="btn btn-sm"
            disabled={busy}
            onclick={() => void applyRule("category")}
          >
            All {target.type}
          </button>
          <button
            type="button"
            class="btn btn-sm"
            disabled={busy}
            onclick={() => {
              pickerOpen = false;
            }}
          >
            Cancel
          </button>
        {:else}
          <button
            type="button"
            class="btn btn-sm"
            disabled={busy}
            onclick={handleActionClick}
          >
            {actionLabel}
          </button>
        {/if}
      </div>
    {/if}
  </div>
{/if}
