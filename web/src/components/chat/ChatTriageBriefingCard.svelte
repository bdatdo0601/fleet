<script lang="ts">
  import { getStringProp, isJsonArray, isJsonObject, type JsonObject } from "../../lib/decode";
  import type { DigestActionKind } from "../../lib/inboxDigestHelpers";
  import { postDigestAction } from "../../lib/inboxDigestHelpers";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { DigestActionResponse } from "../../lib/triageTypes";
  import type { BadgeVariant } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import EventTraceTimeline from "../events/EventTraceTimeline.svelte";
  import IgnoreEventsButton from "../inbox/IgnoreEventsButton.svelte";

  interface Props {
    title?: string;
    data: JsonObject;
    messageId?: number;
    onFocusTopic?: (topicId: string) => Promise<void> | void;
  }

  interface BriefingItem {
    digest_id: string;
    category: string;
    severity: string;
    subject: string;
    title: string;
    summary: string;
    status: string;
    channel_id: string;
    topic_id: string;
    topic_slug: string;
  }

  let { title, data, messageId, onFocusTopic }: Props = $props();

  let busyIds = $state<Record<string, boolean>>({});
  let localOverrides = $state<Record<string, Partial<BriefingItem>>>({});
  let expandedIds = $state<Record<string, boolean>>({});
  let traceOpenIds = $state<Record<string, boolean>>({});

  function decodeBriefingItem(
    raw: JsonObject,
    overrides: Record<string, Partial<BriefingItem>>,
  ) {
    const digestId = getStringProp(raw, "digest_id");

    if (!digestId) {
      return null;
    }

    const override = overrides[digestId] || {};

    return {
      digest_id: digestId,
      category: getStringProp(raw, "category") || "digest",
      severity: getStringProp(raw, "severity"),
      subject: getStringProp(raw, "subject"),
      title: getStringProp(raw, "title") || digestId,
      summary: getStringProp(raw, "summary"),
      status: override.status ?? (getStringProp(raw, "status") || "open"),
      channel_id: override.channel_id ?? (getStringProp(raw, "channel_id") || "general"),
      topic_id: override.topic_id ?? getStringProp(raw, "topic_id"),
      topic_slug: override.topic_slug ?? getStringProp(raw, "topic_slug"),
    };
  }

  const displayTitle = $derived(
    (title || "Triage Briefing").replace(/\s*\(\d+\s+items?\)\s*$/i, "") || "Triage Briefing",
  );

  const items = $derived.by(() => {
    const rawItems = data.items;
    const result: BriefingItem[] = [];

    if (!isJsonArray(rawItems)) {
      return result;
    }

    for (const raw of rawItems) {
      if (!isJsonObject(raw)) {
        continue;
      }

      const decoded = decodeBriefingItem(raw, localOverrides);

      if (decoded) {
        result.push(decoded);
      }
    }

    return result;
  });

  function severityVariant(sev: string) {
    const clean = sev.trim().toLowerCase();

    if (clean === "critical" || clean === "error" || clean === "high") {
      return "danger" satisfies BadgeVariant;
    }

    if (clean === "warn" || clean === "warning" || clean === "medium") {
      return "warn" satisfies BadgeVariant;
    }

    return "neutral" satisfies BadgeVariant;
  }

  function focusTopic(item: BriefingItem) {
    if (!item.topic_id) {
      return;
    }

    if (onFocusTopic) {
      void onFocusTopic(item.topic_id);

      return;
    }

    if (typeof window !== "undefined") {
      const ch = item.channel_id || "general";
      window.location.hash = `#chat/${encodeURIComponent(ch)}?topic=${encodeURIComponent(item.topic_id)}`;
    }
  }

  function nextStatusForAction(action: DigestActionKind) {
    if (action === "done") {
      return "done";
    }

    if (action === "ignore_events") {
      return "ignored";
    }

    if (action === "investigate") {
      return "investigate";
    }

    return "open_thread";
  }

  function applyActionResponse(
    item: BriefingItem,
    action: DigestActionKind,
    res: DigestActionResponse | undefined,
    hours = 0,
  ) {
    localOverrides = {
      ...localOverrides,
      [item.digest_id]: {
        status: nextStatusForAction(action),
        channel_id: res?.channel_id || item.channel_id,
        topic_id: res?.topic_id || item.topic_id,
        topic_slug: res?.topic_slug || item.topic_slug,
      },
    };

    if (action === "done") {
      appStore.toast("Marked done", "ok");

      return;
    }

    if (action === "ignore_events") {
      appStore.toast(
        hours > 0 ? `Ignoring matching events for ${hours}h` : "Ignoring matching events",
        "ok",
      );

      return;
    }

    if (action === "investigate") {
      appStore.toast("Investigation queued", "ok");
    }

    if (action === "open_thread" && res?.topic_id && onFocusTopic) {
      void onFocusTopic(res.topic_id);
    }
  }

  async function runAction(
    item: BriefingItem,
    action: DigestActionKind,
    hours = 0,
  ) {
    const id = item.digest_id;

    if (busyIds[id]) {
      return;
    }

    busyIds = { ...busyIds, [id]: true };

    try {
      const res = await postDigestAction(id, action, {
        channelId: item.channel_id,
        messageId,
        hours,
      });

      applyActionResponse(item, action, res, hours);
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to run briefing action", "error");
    } finally {
      const copy = { ...busyIds };
      delete copy[id];
      busyIds = copy;
    }
  }

  function isItemActed(item: BriefingItem) {
    const st = item.status.toLowerCase();

    return Boolean(item.topic_id) || st !== "open";
  }

  function toggleItemTrace(digestId: string) {
    traceOpenIds = { ...traceOpenIds, [digestId]: !traceOpenIds[digestId] };
  }

  function toggleItemExpanded(digestId: string) {
    expandedIds = { ...expandedIds, [digestId]: !expandedIds[digestId] };
  }
</script>

<div
  class="mt-[10px] px-[17px] py-[15px] max-[640px]:p-3 rounded-[14px] max-[640px]:rounded-[12px] border border-[color-mix(in_srgb,var(--border)_80%,transparent)] bg-surface shadow-card min-w-0 max-w-full wrap-anywhere break-words flex flex-col gap-2.5"
>
  <div class="flex flex-wrap items-center justify-between gap-2 pb-2 border-b border-border-subtle">
    <span class="font-semibold text-[13.5px] leading-[1.35] tracking-[-0.01em] text-text">
      {displayTitle}
    </span>
    <Badge text={`${items.length} item${items.length === 1 ? "" : "s"}`} variant="info" />
  </div>

  {#if items.length === 0}
    <div class="text-xs text-text-soft">No briefing items.</div>
  {:else}
    <div class="flex flex-col gap-2 min-w-0">
      {#each items as item (item.digest_id)}
        {@const busy = Boolean(busyIds[item.digest_id])}
        {@const st = item.status.toLowerCase()}
        {@const acted = isItemActed(item)}
        {@const showDetails = !acted || Boolean(expandedIds[item.digest_id])}
        {@const traceOpen = Boolean(traceOpenIds[item.digest_id])}
        {@const sevLower = item.severity.trim().toLowerCase()}
        <div
          class="border border-border-subtle rounded-[10px] px-3 py-2 bg-surface-2/40 flex flex-col gap-1.5 min-w-0"
        >
          <div class="flex flex-wrap items-center justify-between gap-2 min-w-0">
            <div class="flex flex-wrap items-center gap-1.5 min-w-0 flex-1">
              <Badge text={item.category} variant="info" />
              {#if item.severity && sevLower !== "info"}
                <Badge text={item.severity} variant={severityVariant(item.severity)} />
              {/if}
              <strong class="text-[13px] text-text break-words">{item.title}</strong>
            </div>
            <div class="flex flex-wrap items-center gap-1.5 shrink-0">
              {#if item.topic_id}
                <button
                  type="button"
                  class="badge badge-ok cursor-pointer border-0 font-mono text-[11px]"
                  onclick={() => focusTopic(item)}
                >
                  {item.topic_slug ? `$${item.topic_slug}` : "Open topic"}
                </button>
              {:else if st === "done"}
                <Badge text="Done" variant="neutral" />
              {:else if st === "ignored"}
                <Badge text="Ignored" variant="neutral" />
              {:else if acted}
                <Badge text={item.status} variant="info" />
              {/if}
              <button
                type="button"
                class="btn btn-sm"
                aria-expanded={traceOpen}
                onclick={() => toggleItemTrace(item.digest_id)}
              >
                {traceOpen ? "Hide Trace" : "Trace"}
              </button>
              {#if acted}
                <button
                  type="button"
                  class="btn btn-sm"
                  aria-expanded={showDetails}
                  onclick={() => toggleItemExpanded(item.digest_id)}
                >
                  {showDetails ? "Less" : "Details"}
                </button>
              {/if}
            </div>
          </div>

          {#if showDetails}
            {#if item.summary}
              <div class="text-xs text-text-muted leading-[1.45] whitespace-pre-wrap break-words">
                {item.summary}
              </div>
            {/if}

            {#if !acted}
              <div class="flex flex-wrap items-center gap-1.5 pt-1">
                <button
                  type="button"
                  class="btn btn-sm btn-primary"
                  disabled={busy}
                  onclick={() => void runAction(item, "open_thread")}
                >
                  Open thread
                </button>
                <button
                  type="button"
                  class="btn btn-sm"
                  disabled={busy}
                  onclick={() => void runAction(item, "investigate")}
                >
                  Investigate
                </button>
                <button
                  type="button"
                  class="btn btn-sm"
                  disabled={busy}
                  onclick={() => void runAction(item, "done")}
                >
                  Done
                </button>
                <IgnoreEventsButton
                  disabled={busy}
                  onIgnore={(hours) => runAction(item, "ignore_events", hours)}
                />
              </div>
            {/if}
          {/if}

          {#if traceOpen}
            <EventTraceTimeline mode="digest" targetId={item.digest_id} />
          {/if}
        </div>
      {/each}
    </div>
  {/if}
</div>
