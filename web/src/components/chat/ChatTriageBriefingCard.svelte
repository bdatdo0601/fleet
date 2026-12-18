<script lang="ts">
  import {
    type BriefingGroup,
    type BriefingItem,
    decodeBriefingItem,
    isBriefingItemActed,
    partitionBriefingItems,
  } from "../../lib/chat/briefingGroups";
  import { isJsonArray, isJsonObject, type JsonObject } from "../../lib/decode";
  import type { DigestIgnoreScope } from "../../lib/digest";
  import {
    type DigestActionKind,
    digestActionToastMessage,
    postDigestAction,
  } from "../../lib/inboxDigestHelpers";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { DigestActionResponse } from "../../lib/triageTypes";
  import type { BadgeVariant } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import EventTraceTimeline from "../events/EventTraceTimeline.svelte";
  import CreateTriageRuleModal from "../triage/CreateTriageRuleModal.svelte";
  import ActionSplitButton, { type ActionSplitItem } from "../ui/ActionSplitButton.svelte";
  import ExternalLinkChips from "../ui/ExternalLinkChips.svelte";

  interface Props {
    title?: string;
    data: JsonObject;
    messageId?: number;
    onFocusTopic?: (topicId: string) => Promise<void> | void;
  }

  let { title, data, messageId, onFocusTopic }: Props = $props();

  let busyIds = $state<Record<string, boolean>>({});
  let bulkBusy = $state(false);
  let localOverrides = $state<Record<string, Partial<BriefingItem>>>({});
  let expandedIds = $state<Record<string, boolean>>({});
  let expandedGroups = $state<Record<string, boolean>>({});
  let traceOpenIds = $state<Record<string, boolean>>({});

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

  const openItems = $derived(items.filter((item) => !isBriefingItemActed(item)));
  const partition = $derived(partitionBriefingItems(items));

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

    if (action === "defer") {
      return "deferred";
    }

    if (action === "ignore_events") {
      return "ignored";
    }

    if (action === "investigate") {
      return "investigate";
    }

    if (action === "open_thread") {
      return "open_thread";
    }

    return "open";
  }

  function applyActionResponse(
    item: BriefingItem,
    action: DigestActionKind,
    res: DigestActionResponse | undefined,
    opts: { hours?: number; scope?: DigestIgnoreScope; onTimeout?: string } = {},
    silentToast = false,
  ) {
    localOverrides = {
      ...localOverrides,
      [item.digest_id]: {
        status: nextStatusForAction(action),
        channel_id: res?.channel_id || item.channel_id,
        topic_id: res?.topic_id || item.topic_id,
        topic_slug: res?.topic_slug || item.topic_slug,
        hold_until: res?.hold_until || item.hold_until,
      },
    };

    if (!silentToast) {
      const msg = digestActionToastMessage(action, opts);

      if (msg) {
        appStore.toast(msg, "ok");
      }
    }

    if (action === "open_thread" && res?.topic_id && onFocusTopic) {
      void onFocusTopic(res.topic_id);
    }
  }

  async function runAction(
    item: BriefingItem,
    action: DigestActionKind,
    opts: { hours?: number; scope?: DigestIgnoreScope; onTimeout?: string; silentToast?: boolean } = {},
  ) {
    const id = item.digest_id;

    if (busyIds[id]) {
      return false;
    }

    busyIds = { ...busyIds, [id]: true };

    try {
      const res = await postDigestAction(id, action, {
        channelId: item.channel_id,
        messageId,
        hours: opts.hours,
        scope: opts.scope,
        onTimeout: opts.onTimeout,
      });

      applyActionResponse(item, action, res, opts, opts.silentToast);

      return true;
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to run briefing action", "error");

      return false;
    } finally {
      const copy = { ...busyIds };
      delete copy[id];
      busyIds = copy;
    }
  }

  async function markGroupDone(targetItems: BriefingItem[], label: string) {
    const pending = targetItems.filter((item) => !isBriefingItemActed(item));

    if (pending.length === 0 || bulkBusy) {
      return;
    }

    bulkBusy = true;

    try {
      const results = await Promise.all(
        pending.map((item) => runAction(item, "done", { silentToast: true })),
      );

      const count = results.filter(Boolean).length;

      if (count > 0) {
        appStore.toast(`Marked ${count} item${count === 1 ? "" : "s"} done in ${label}`, "ok");
      }
    } finally {
      bulkBusy = false;
    }
  }

  function deferItemsFor(item: BriefingItem) {
    return [
      {
        id: "defer-4h",
        label: "Defer 4h",
        description: "Hide for 4h unless matching events arrive",
        onSelect: () => {
          void runAction(item, "defer", { hours: 4 });
        },
      },
      {
        id: "defer-briefing",
        label: "Defer to next briefing",
        description: "Hold until the next scheduled briefing",
        onSelect: () => {
          void runAction(item, "defer", { onTimeout: "briefing" });
        },
      },
      {
        id: "defer-24h",
        label: "Defer 24h",
        description: "Hide for 24h unless matching events arrive",
        onSelect: () => {
          void runAction(item, "defer", { hours: 24 });
        },
      },
    ] satisfies ActionSplitItem[];
  }

  function isGroupExpanded(group: BriefingGroup) {
    if (Object.hasOwn(expandedGroups, group.key)) {
      return expandedGroups[group.key];
    }

    return group.items.length <= 2;
  }

  function toggleGroupExpanded(key: string, current: boolean) {
    expandedGroups = { ...expandedGroups, [key]: !current };
  }

  function toggleItemTrace(digestId: string) {
    traceOpenIds = { ...traceOpenIds, [digestId]: !traceOpenIds[digestId] };
  }

  function toggleItemExpanded(digestId: string) {
    expandedIds = { ...expandedIds, [digestId]: !expandedIds[digestId] };
  }
</script>

{#snippet briefingItemCard(item: BriefingItem)}
  {@const busy = bulkBusy || Boolean(busyIds[item.digest_id])}
  {@const st = item.status.toLowerCase()}
  {@const acted = isBriefingItemActed(item)}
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
        {:else if st === "deferred"}
          <Badge text="Deferred" variant="neutral" />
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

    {#if item.external_links && item.external_links.length > 0}
      <ExternalLinkChips links={item.external_links} compact={true} max={3} />
    {/if}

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
          <ActionSplitButton
            label="Defer"
            disabled={busy}
            menuHeader="Defer briefing item"
            items={deferItemsFor(item)}
            onPrimary={() => {
              void runAction(item, "defer", { hours: 4 });
            }}
          />
          <button
            type="button"
            class="btn btn-sm"
            disabled={busy}
            onclick={() => {
              appStore.openModal(
                "Create Triage Rule",
                CreateTriageRuleModal,
                {
                  briefingId: item.digest_id,
                  category: item.category,
                  subject: item.subject,
                  traceKey: item.trace_key,
                },
                { wide: true },
              );
            }}
          >
            Add rule…
          </button>
        </div>
      {/if}
    {/if}

    {#if traceOpen}
      <EventTraceTimeline mode="digest" targetId={item.digest_id} />
    {/if}
  </div>
{/snippet}

<div
  class="mt-[10px] px-[17px] py-[15px] max-[640px]:p-3 rounded-[14px] max-[640px]:rounded-[12px] border border-[color-mix(in_srgb,var(--border)_80%,transparent)] bg-surface shadow-card min-w-0 max-w-full wrap-anywhere break-words flex flex-col gap-2.5"
>
  <div class="flex flex-wrap items-center justify-between gap-2 pb-2 border-b border-border-subtle">
    <span class="font-semibold text-[13.5px] leading-[1.35] tracking-[-0.01em] text-text">
      {displayTitle}
    </span>
    <div class="flex flex-wrap items-center gap-1.5">
      <Badge text={`${items.length} item${items.length === 1 ? "" : "s"}`} variant="info" />
      {#if openItems.length >= 2}
        <button
          type="button"
          class="btn btn-sm"
          disabled={bulkBusy}
          onclick={() => void markGroupDone(openItems, displayTitle)}
        >
          Mark all done
        </button>
      {/if}
    </div>
  </div>

  {#if items.length === 0}
    <div class="text-xs text-text-soft">No briefing items.</div>
  {:else if partition.mode === "flat"}
    <div class="flex flex-col gap-2 min-w-0">
      {#each partition.flatItems as item (item.digest_id)}
        {@render briefingItemCard(item)}
      {/each}
    </div>
  {:else}
    <div class="flex flex-col gap-3 min-w-0">
      {#if partition.actionItems.length > 0}
        <section class="flex flex-col gap-2 min-w-0">
          <div class="flex items-center justify-between gap-2">
            <span class="text-[11px] font-semibold uppercase tracking-[0.04em] text-danger-text">
              Action needed ({partition.actionItems.length})
            </span>
          </div>
          <div class="flex flex-col gap-2 min-w-0">
            {#each partition.actionItems as item (item.digest_id)}
              {@render briefingItemCard(item)}
            {/each}
          </div>
        </section>
      {/if}

      {#each partition.groups as group (group.key)}
        {@const open = isGroupExpanded(group)}
        <section class="border border-border-subtle rounded-[10px] bg-surface-2/20 p-2 flex flex-col gap-2 min-w-0">
          <div class="flex flex-wrap items-center justify-between gap-2 min-w-0">
            <button
              type="button"
              class="flex items-center gap-1.5 min-w-0 flex-1 text-left bg-transparent border-0 p-0 cursor-pointer text-text font-semibold text-[12.5px]"
              aria-expanded={open}
              onclick={() => toggleGroupExpanded(group.key, open)}
            >
              <span class="text-[11px] text-text-soft shrink-0">{open ? "▾" : "▸"}</span>
              <span class="truncate">{group.label}</span>
              <Badge
                text={
                  group.openCount < group.items.length
                    ? `${group.openCount}/${group.items.length} open`
                    : `${group.items.length}`
                }
                variant={group.openCount > 0 ? "info" : "neutral"}
              />
            </button>
            {#if group.openCount > 0}
              <button
                type="button"
                class="btn btn-sm shrink-0"
                disabled={bulkBusy}
                onclick={() => void markGroupDone(group.items, group.label)}
              >
                Done all
              </button>
            {/if}
          </div>
          {#if open}
            <div class="flex flex-col gap-2 min-w-0">
              {#each group.items as item (item.digest_id)}
                {@render briefingItemCard(item)}
              {/each}
            </div>
          {/if}
        </section>
      {/each}
    </div>
  {/if}
</div>
