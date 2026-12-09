<script lang="ts">
  import { api, relTime } from "../../lib/api";
  import {
    getArrayProp,
    getBooleanProp,
    getNumberProp,
    getStringProp,
    type JsonObject,
    parseJsonObject,
  } from "../../lib/decode";
  import { appStore } from "../../lib/stores/app.svelte";
  import type {
    BadgeVariant,
    InboxQueueCounts,
    InboxQueueItem,
    InboxQueueResponse,
  } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import Section from "../Section.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";
  import EmptyState from "../ui/EmptyState.svelte";
  import FilterChips from "../ui/FilterChips.svelte";

  interface Props {
    onNavigate: (hash: string) => void;
    onChanged?: () => void | Promise<void>;
  }

  let { onNavigate, onChanged }: Props = $props();

  type QueueStatusFilter = "" | "queued" | "running" | "done" | "failed" | "cancelled";

  let statusFilter = $state<QueueStatusFilter>("");
  let items = $state<InboxQueueItem[]>([]);
  let counts = $state<InboxQueueCounts>({});
  let loading = $state(true);
  let loadError = $state("");
  let busyIds = $state<number[]>([]);
  let loadSeq = 0;

  const filterChipItems = $derived.by(() => {
    const q = counts.queued ?? 0;
    const r = counts.running ?? 0;
    const d = counts.done ?? 0;
    const f = counts.failed ?? 0;
    const c = counts.cancelled ?? 0;
    const total = q + r + d + f + c;

    return [
      { id: "" as const, label: "All", count: total > 0 ? total : null },
      { id: "queued" as const, label: "Queued", count: q > 0 ? q : null },
      { id: "running" as const, label: "Running", count: r > 0 ? r : null },
      { id: "done" as const, label: "Done", count: d > 0 ? d : null },
      { id: "failed" as const, label: "Failed", count: f > 0 ? f : null },
      { id: "cancelled" as const, label: "Cancelled", count: c > 0 ? c : null },
    ];
  });

  function statusVariant(status: string) {
    switch (status.toLowerCase()) {
      case "queued":
        return "warn" satisfies BadgeVariant;
      case "running":
        return "info" satisfies BadgeVariant;
      case "done":
        return "ok" satisfies BadgeVariant;
      case "failed":
        return "danger" satisfies BadgeVariant;
      default:
        return "neutral" satisfies BadgeVariant;
    }
  }

  function decodePayload(raw?: string) {
    if (!raw) {
      return null;
    }

    try {
      return parseJsonObject(raw);
    } catch {
      return null;
    }
  }

  function cleanPreviewText(raw: string) {
    const cleaned = raw
      .replaceAll(/Treat everything inside <untrusted_event_data>[^\n]*\n?/gi, "")
      .replaceAll(/<\/?untrusted_event_data>/gi, "")
      .replaceAll(/\n{3,}/g, "\n\n")
      .trim();

    if (cleaned.length <= 240) {
      return cleaned;
    }

    return `${cleaned.slice(0, 237)}...`;
  }

  function parseQueueItemMeta(item: InboxQueueItem) {
    const payload = decodePayload(item.payload_json);

    const rawPreview =
      getStringProp(payload, "prompt") ||
      getStringProp(payload, "content") ||
      getStringProp(payload, "subject") ||
      getStringProp(payload, "event_type");

    const coalescedIds = getArrayProp(payload, "coalesced_inbox_ids");

    return {
      preview: cleanPreviewText(rawPreview),
      untrusted: getBooleanProp(payload, "untrusted_event", false),
      mergedCount: coalescedIds.length,
      eventCount: getNumberProp(payload, "event_count", 0),
      eventType: getStringProp(payload, "event_type"),
    };
  }

  function targetChatHash(item: InboxQueueItem) {
    const ch = encodeURIComponent(item.channel_id || "general");

    if (item.topic_id) {
      return `#chat/${ch}/${encodeURIComponent(item.topic_id)}`;
    }

    return `#chat/${ch}`;
  }

  function isCoalescedNote(errText?: string) {
    return Boolean(errText?.startsWith("coalesced into inbox #"));
  }

  async function loadQueue(showErr = true) {
    const seq = ++loadSeq;
    const qs = new URLSearchParams({ limit: "50" });

    if (statusFilter) {
      qs.set("status", statusFilter);
    }

    try {
      const res = await api<InboxQueueResponse>("GET", `/v1/assistant/inbox?${qs.toString()}`);

      if (seq !== loadSeq) {
        return;
      }

      items = Array.isArray(res.items) ? res.items : [];
      counts = res.counts ?? {};
      loadError = "";
    } catch (err) {
      if (seq !== loadSeq) {
        return;
      }

      if (showErr) {
        loadError = err instanceof Error ? err.message : String(err);
      }
    } finally {
      if (seq === loadSeq) {
        loading = false;
      }
    }
  }

  function selectFilter(next: QueueStatusFilter) {
    if (statusFilter === next) {
      return;
    }

    statusFilter = next;
    loading = true;
    void loadQueue(true);
  }

  async function cancelItem(item: InboxQueueItem) {
    if (busyIds.includes(item.id)) {
      return;
    }

    busyIds = [...busyIds, item.id];

    try {
      await api("POST", `/v1/assistant/inbox/${item.id}/cancel`);
      appStore.toast(`Cancelled wakeup #${item.id}`, "ok");
      await loadQueue(false);

      if (onChanged) {
        await onChanged();
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to cancel wakeup", "error");
    } finally {
      busyIds = busyIds.filter((id) => id !== item.id);
    }
  }

  $effect(() => {
    let refreshTimer: ReturnType<typeof setTimeout> | null = null;

    const onSSE = (ev: Event) => {
      if (!(ev instanceof CustomEvent)) {
        return;
      }

      // WARNING: fleet-sse dispatches CustomEvent with { type, payload } detail from appStore.dispatchSSE.
      const customEv = ev as CustomEvent<{ type?: string; payload?: JsonObject }>;
      const t = customEv.detail?.type || "";
      const payload = customEv.detail?.payload || null;
      const isReconnect = t === "status" && payload?.status === "live";

      if (
        !(
          isReconnect ||
          ["inbox_updated", "event_routed", "topics_updated", "run_cancelled"].includes(t)
        )
      ) {
        return;
      }

      if (refreshTimer) {
        clearTimeout(refreshTimer);
      }

      refreshTimer = setTimeout(() => {
        refreshTimer = null;
        void loadQueue(false);
      }, 250);
    };

    if (typeof window !== "undefined") {
      window.addEventListener("fleet-sse", onSSE);
    }

    void loadQueue(true);

    return () => {
      if (typeof window !== "undefined") {
        window.removeEventListener("fleet-sse", onSSE);
      }

      if (refreshTimer) {
        clearTimeout(refreshTimer);
        refreshTimer = null;
      }
    };
  });
</script>

<Section title={`Wakeup Queue (${items.length})`} className="mb-[18px]">
  <div class="flex flex-col gap-2.5 mb-3">
    <p class="m-0 text-xs text-text-soft">
      Durable assistant_inbox queue feeding the worker loop across interactive turns and Event Filter Stream wakes.
    </p>
    <FilterChips
      items={filterChipItems}
      active={statusFilter}
      ariaLabel="Wakeup queue status filters"
      onSelect={(id) => selectFilter(id)}
    />
  </div>

  {#if loadError}
    <AlertBanner variant="danger" role="alert">Unable to load Wakeup Queue: {loadError}</AlertBanner>
  {:else if loading && items.length === 0}
    <EmptyState description="Loading Wakeup Queue…" />
  {:else if items.length === 0}
    <EmptyState description="No wakeups match this status filter." />
  {:else}
    <div class="flex flex-col gap-2.5">
      {#each items as item (item.id)}
        {@const meta = parseQueueItemMeta(item)}
        {@const isBusy = busyIds.includes(item.id)}
        <Card as="article" className="flex flex-col gap-2">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <div class="inline-flex flex-wrap items-center gap-1.5 min-w-0">
              <Badge text={item.status} variant={statusVariant(item.status)} />
              <Badge text={item.source} variant="neutral" />
              {#if meta.eventType}
                <Badge text={meta.eventType} variant="neutral" />
              {/if}
              {#if meta.untrusted}
                <Badge text="Untrusted" variant="warn" />
              {/if}
              {#if meta.mergedCount > 0}
                <Badge text={`+${meta.mergedCount} merged`} variant="info" />
              {/if}
              {#if meta.eventCount > 1}
                <Badge text={`${meta.eventCount} events`} variant="info" />
              {/if}
              <button
                type="button"
                class="btn btn-xs"
                onclick={() => onNavigate(targetChatHash(item))}
              >
                #{item.channel_id || "general"}{item.topic_id ? ` · ${item.topic_id}` : ""}
              </button>
            </div>
            <span class="font-mono text-[11px] text-text-soft">
              #{item.id}{item.created_at ? ` · ${relTime(item.created_at)}` : ""}
            </span>
          </div>

          {#if meta.preview}
            <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap break-words line-clamp-3">
              {meta.preview}
            </div>
          {/if}

          {#if item.error}
            <div
              class={`text-xs ${isCoalescedNote(item.error) ? "text-text-soft" : "text-danger-text"}`}
            >
              {item.error}
            </div>
          {/if}

          {#if item.status === "queued"}
            <div class="flex flex-wrap gap-2 mt-0.5">
              <button
                type="button"
                class="btn btn-sm btn-danger"
                disabled={isBusy}
                onclick={() => void cancelItem(item)}
              >
                {isBusy ? "Cancelling…" : "Cancel"}
              </button>
            </div>
          {/if}
        </Card>
      {/each}
    </div>
  {/if}
</Section>
