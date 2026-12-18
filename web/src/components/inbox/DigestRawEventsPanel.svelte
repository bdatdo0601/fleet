<script lang="ts">
  import { relTime } from "../../lib/api";
  import { setEventTrustRule } from "../../lib/eventsTrace";
  import { sanitizeExternalWebUrl } from "../../lib/externalLinks";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { BadgeVariant, DigestRawEvent } from "../../lib/types";
  import Badge from "../Badge.svelte";

  interface Props {
    events: DigestRawEvent[];
    canManageTrust: boolean;
    onTrustUpdated?: () => Promise<void> | void;
  }

  let { events, canManageTrust, onTrustUpdated }: Props = $props();

  let open = $state(false);
  let pickerKey = $state("");
  let busyKey = $state("");

  function severityVariant(sev?: string) {
    switch ((sev || "").toLowerCase()) {
      case "critical":
      case "error":
        return "danger" satisfies BadgeVariant;
      case "warn":
        return "warn" satisfies BadgeVariant;
      default:
        return "neutral" satisfies BadgeVariant;
    }
  }

  function nextTrustForRow(ev: DigestRawEvent) {
    const activeTrusted = ev.current_rule_trusted ?? ev.trusted;

    return activeTrusted ? ("untrusted" as const) : ("trusted" as const);
  }

  async function applyRowTrust(ev: DigestRawEvent, rowKey: string, scope: "actor" | "category") {
    if (busyKey) {
      return;
    }

    const nextTrust = nextTrustForRow(ev);
    busyKey = rowKey;

    try {
      await setEventTrustRule({
        source: ev.source,
        type: ev.event_type,
        actor: ev.actor,
        trust: nextTrust,
        scope,
        note: `${nextTrust === "trusted" ? "Trusted" : "Untrusted"} future event from raw events drawer`,
      });
      appStore.toast(
        `Saved future ${nextTrust} rule for ${scope === "actor" && ev.actor ? ev.actor : `${ev.source} (${ev.event_type})`}`,
        "ok",
      );
      pickerKey = "";
      await onTrustUpdated?.();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to save event trust rule", "error");
    } finally {
      busyKey = "";
    }
  }
</script>

<div class="rounded-[8px] border border-border-subtle bg-bg/60 px-2.5 py-2 flex flex-col gap-2 min-w-0">
  <button
    type="button"
    class="flex items-center gap-1.5 w-full text-left bg-transparent border-0 p-0 cursor-pointer text-xs font-medium text-text-muted"
    aria-expanded={open}
    onclick={() => {
      open = !open;
    }}
  >
    <span class="text-[11px] text-text-soft shrink-0">{open ? "▾" : "▸"}</span>
    <span>Raw events ({events.length})</span>
  </button>

  {#if open}
    <ul class="m-0 p-0 list-none flex flex-col gap-1.5 min-w-0">
      {#each events as ev, idx (`${ev.raw_event_id}:${idx}`)}
        {@const rowKey = `${ev.raw_event_id}:${idx}`}
        {@const safeUrl = sanitizeExternalWebUrl(ev.url)}
        {@const rowTrustAction = nextTrustForRow(ev) === "trusted" ? "Trust future" : "Untrust future"}
        {@const hasSummary = Boolean(ev.summary?.trim()) && ev.summary?.trim() !== (ev.title || "").trim()}
        <li class="rounded-[8px] border border-border-subtle bg-surface px-2.5 py-2 flex flex-col gap-1 text-xs min-w-0">
          <div class="flex flex-wrap items-center justify-between gap-1.5 min-w-0">
            <div class="flex flex-wrap items-center gap-1.5 min-w-0 flex-1">
              <span class="font-mono text-[11px] text-text-soft">{relTime(ev.created_at)}</span>
              {#if ev.severity && ev.severity !== "info"}
                <Badge text={ev.severity} variant={severityVariant(ev.severity)} />
              {/if}
              <span class="font-mono text-[11px] text-text-muted">{ev.event_type}</span>
              <span class="text-[11px] text-text-soft">{ev.source}</span>
              {#if ev.actor}
                <span class="text-[11px] text-text-soft">actor: {ev.actor}</span>
              {/if}
              <Badge
                text={ev.trusted ? "Trusted" : "Untrusted"}
                variant={ev.trusted ? "ok" : "warn"}
              />
              {#if ev.current_rule_trusted !== undefined && ev.current_rule_trusted !== ev.trusted}
                <Badge
                  text={ev.current_rule_trusted ? "Future: trusted" : "Future: untrusted"}
                  variant={ev.current_rule_trusted ? "info" : "warn"}
                />
              {/if}
            </div>

            {#if canManageTrust}
              <div class="flex flex-wrap items-center gap-1 shrink-0">
                {#if pickerKey === rowKey && ev.actor}
                  <button
                    type="button"
                    class="btn btn-sm"
                    disabled={Boolean(busyKey)}
                    onclick={() => void applyRowTrust(ev, rowKey, "actor")}
                  >
                    This actor
                  </button>
                  <button
                    type="button"
                    class="btn btn-sm"
                    disabled={Boolean(busyKey)}
                    onclick={() => void applyRowTrust(ev, rowKey, "category")}
                  >
                    All {ev.event_type}
                  </button>
                  <button
                    type="button"
                    class="btn btn-sm"
                    disabled={Boolean(busyKey)}
                    onclick={() => {
                      pickerKey = "";
                    }}
                  >
                    Cancel
                  </button>
                {:else}
                  <button
                    type="button"
                    class="btn btn-sm"
                    disabled={Boolean(busyKey)}
                    onclick={() => {
                      if (ev.actor) {
                        pickerKey = pickerKey === rowKey ? "" : rowKey;
                      } else {
                        void applyRowTrust(ev, rowKey, "category");
                      }
                    }}
                  >
                    {rowTrustAction}
                  </button>
                {/if}
              </div>
            {/if}
          </div>

          {#if ev.title}
            <div class="font-medium text-text break-words">{ev.title}</div>
          {/if}
          {#if hasSummary}
            <div class="text-text-muted whitespace-pre-wrap break-words">{ev.summary}</div>
          {/if}
          {#if ev.items && ev.items.length > 0}
            <ul class="m-0 pl-4 list-disc flex flex-col gap-0.5 text-[11px] text-text-muted">
              {#each ev.items as entry, itemIdx (`${itemIdx}:${entry.title || entry.url || ""}`)}
                {@const itemUrl = sanitizeExternalWebUrl(entry.url)}
                <li>
                  {#if entry.source}<span class="font-mono text-text-soft">[{entry.source}]</span> {/if}
                  {#if itemUrl}
                    <a href={itemUrl} target="_blank" rel="noopener noreferrer" class="text-accent-text hover:underline">{entry.title || itemUrl}</a>
                  {:else}
                    <span class="text-text">{entry.title}</span>
                  {/if}
                  {#if entry.summary} — <span>{entry.summary}</span>{/if}
                </li>
              {/each}
            </ul>
          {/if}
          {#if safeUrl}
            <div class="flex items-center">
              <a
                href={safeUrl}
                target="_blank"
                rel="noopener noreferrer"
                class="inline-flex items-center gap-1 text-[11px] font-medium text-accent-text hover:underline break-all"
              >
                {safeUrl}
                <span aria-hidden="true">↗</span>
              </a>
            </div>
          {/if}
        </li>
      {/each}
    </ul>
  {/if}
</div>
