<script lang="ts">
  import { untrack } from "svelte";
  import { api, relTime } from "../../lib/api";
  import type { JsonObject } from "../../lib/decode";
  import {
    digestItemTopicHash,
    retryInboxItem,
    stopInboxItem,
  } from "../../lib/inboxDigestHelpers";
  import { formatInboxDebugJson, parseQueueItemMeta, statusBadgeVariant } from "../../lib/inboxQueueHelpers";
  import { parseTimestampMs } from "../../lib/inboxStream";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { WorkerPoolSnapshot } from "../../lib/triageTypes";
  import type {
    InboxQueueCounts,
    InboxQueueItem,
    InboxQueueResponse,
  } from "../../lib/types";
  import { INPUT_CLS, SELECT_CLS } from "../../lib/uiClasses";
  import Badge from "../Badge.svelte";
  import AlertBanner from "../ui/AlertBanner.svelte";
  import Card from "../ui/Card.svelte";
  import EmptyState from "../ui/EmptyState.svelte";
  import InboxWorkerPoolBar from "./InboxWorkerPoolBar.svelte";
  import WorkerRunOutputPanel from "./WorkerRunOutputPanel.svelte";

  interface Props {
    onNavigate: (hash: string) => void;
    onChanged?: () => void | Promise<void>;
  }

  let { onNavigate, onChanged }: Props = $props();

  type QueueStatusFilter = "" | "queued" | "running" | "done" | "failed" | "cancelled";

  type QueueSortKey = "newest" | "oldest";

  let statusFilter = $state<QueueStatusFilter>("");
  let sortKey = $state<QueueSortKey>("newest");
  let searchQuery = $state("");
  let bulkCollapsed = $state<boolean | null>(null);
  let collapseOverrides = $state<Record<number, boolean>>({});
  let inspectIds = $state<Record<number, boolean>>({});
  let items = $state<InboxQueueItem[]>([]);
  let counts = $state<InboxQueueCounts>({});
  let workerPool = $state<WorkerPoolSnapshot | null>(null);
  let loading = $state(true);
  let loadError = $state("");
  let busyIds = $state<number[]>([]);
  let loadSeq = 0;

  function parseQueueStatus(raw: string) {
    switch (raw) {
      case "queued":
      case "running":
      case "done":
      case "failed":
      case "cancelled":
        return raw;
      default:
        return "" satisfies QueueStatusFilter;
    }
  }

  function parseQueueSort(raw: string) {
    return raw === "oldest" ? ("oldest" satisfies QueueSortKey) : ("newest" satisfies QueueSortKey);
  }

  const totalCount = $derived(
    (counts.queued ?? 0) +
      (counts.running ?? 0) +
      (counts.done ?? 0) +
      (counts.failed ?? 0) +
      (counts.cancelled ?? 0)
  );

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

  const visibleEntries = $derived.by(() => {
    const needle = searchQuery.trim().toLowerCase();

    const mapped = items.map((item) => {
      const meta = parseQueueItemMeta(item);
      const ts = parseTimestampMs(item.created_at || item.updated_at);
      const st = item.status.toLowerCase();
      const defaultExpanded = st === "queued" || st === "running" || st === "failed";

      const haystack = [
        `#${item.id}`,
        item.status,
        item.source,
        item.channel_id,
        item.topic_id,
        meta.eventType,
        meta.preview,
        item.error,
      ]
        .filter(Boolean)
        .join(" ")
        .toLowerCase();

      return { item, meta, ts, defaultExpanded, haystack };
    });

    const filtered = needle
      ? mapped.filter((entry) => entry.haystack.includes(needle))
      : mapped;

    return [...filtered].sort((a, b) => {
      if (a.ts !== b.ts) {
        return sortKey === "oldest" ? a.ts - b.ts : b.ts - a.ts;
      }

      return sortKey === "oldest" ? a.item.id - b.item.id : b.item.id - a.item.id;
    });
  });

  function isExpanded(id: number, defaultExpanded: boolean) {
    if (Object.hasOwn(collapseOverrides, id)) {
      return collapseOverrides[id];
    }

    if (bulkCollapsed !== null) {
      return !bulkCollapsed;
    }

    return defaultExpanded;
  }

  const anyVisibleExpanded = $derived(
    visibleEntries.some((entry) => isExpanded(entry.item.id, entry.defaultExpanded))
  );

  function toggleAllCollapsed() {
    bulkCollapsed = anyVisibleExpanded;
    collapseOverrides = {};
  }

  function toggleCard(id: number, defaultExpanded: boolean) {
    const nextVal = !isExpanded(id, defaultExpanded);
    collapseOverrides = { ...collapseOverrides, [id]: nextVal };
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
      workerPool = res.workers ?? null;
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

  async function retryItem(item: InboxQueueItem) {
    if (busyIds.includes(item.id)) {
      return;
    }

    busyIds = [...busyIds, item.id];

    try {
      await retryInboxItem(item.id);
      appStore.toast(`Requeued wakeup #${item.id}`, "ok");
      await loadQueue(false);

      if (onChanged) {
        await onChanged();
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to retry wakeup", "error");
    } finally {
      busyIds = busyIds.filter((id) => id !== item.id);
    }
  }

  async function stopItemById(id: number) {
    if (busyIds.includes(id)) {
      return;
    }

    busyIds = [...busyIds, id];

    try {
      await stopInboxItem(id);
      appStore.toast(`Stop signal sent to wakeup #${id}`, "ok");
      await loadQueue(false);

      if (onChanged) {
        await onChanged();
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to stop wakeup", "error");
    } finally {
      busyIds = busyIds.filter((itemId) => itemId !== id);
    }
  }

  function copyDebugContext(item: InboxQueueItem) {
    void appStore.copyText(formatInboxDebugJson(item));
    appStore.toast(`Copied debug JSON for #${item.id}`, "ok");
  }

  function toggleInspect(id: number) {
    inspectIds = { ...inspectIds, [id]: !inspectIds[id] };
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
          ["inbox_updated", "event_routed", "topics_updated", "run.started", "run.ended"].includes(t)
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

    untrack(() => {
      void loadQueue(true);
    });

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

<div class="flex flex-wrap items-center gap-2 mb-3">
  <input
    type="search"
    aria-label="Search queue"
    placeholder="Filter workers…"
    class={`${INPUT_CLS} flex-[1_1_170px] py-[5px] text-xs`}
    bind:value={searchQuery}
  />

  <select
    aria-label="Filter queue status"
    class={`${SELECT_CLS} py-[5px] text-xs`}
    value={statusFilter}
    onchange={(e) => {
      selectFilter(parseQueueStatus(e.currentTarget.value));
    }}
  >
    <option value="">All ({totalCount})</option>
    <option value="queued">Queued ({counts.queued ?? 0})</option>
    <option value="running">Running ({counts.running ?? 0})</option>
    <option value="done">Done ({counts.done ?? 0})</option>
    <option value="failed">Failed ({counts.failed ?? 0})</option>
    <option value="cancelled">Cancelled ({counts.cancelled ?? 0})</option>
  </select>

  <select
    aria-label="Sort queue"
    class={`${SELECT_CLS} py-[5px] text-xs`}
    value={sortKey}
    onchange={(e) => {
      sortKey = parseQueueSort(e.currentTarget.value);
    }}
  >
    <option value="newest">Sort: Newest</option>
    <option value="oldest">Sort: Oldest</option>
  </select>

  <button
    type="button"
    class="btn btn-sm"
    disabled={visibleEntries.length === 0}
    onclick={toggleAllCollapsed}
  >
    {anyVisibleExpanded ? "Collapse all" : "Expand all"}
  </button>
</div>

{#if workerPool}
  <div class="mb-3">
    <InboxWorkerPoolBar
      pool={workerPool}
      {busyIds}
      onStopWorker={stopItemById}
      onOpenChat={(worker) =>
        onNavigate(
          digestItemTopicHash(worker.channel_id || "general", worker.topic_id) ||
            `#chat/${encodeURIComponent(worker.channel_id || "general")}`,
        )}
    />
  </div>
{/if}

{#if loadError}
  <AlertBanner variant="danger" role="alert">Unable to load Wakeup Queue: {loadError}</AlertBanner>
{:else if loading && items.length === 0}
  <EmptyState description="Loading Wakeup Queue…" />
{:else if visibleEntries.length === 0}
  <EmptyState
    description={searchQuery.trim()
      ? `No wakeups match "${searchQuery.trim()}".`
      : "No wakeups match this status filter."}
  />
{:else}
  <div class="flex flex-col gap-2.5 min-w-0">
    {#each visibleEntries as entry (entry.item.id)}
      {@const item = entry.item}
      {@const meta = entry.meta}
      {@const expanded = isExpanded(item.id, entry.defaultExpanded)}
      {@const isBusy = busyIds.includes(item.id)}
      <Card as="article" className="flex flex-col gap-2 overflow-hidden">
        <div class="flex flex-wrap items-center justify-between gap-2 min-w-0">
          <div class="flex flex-wrap items-center gap-1.5 min-w-0 flex-1">
            <Badge text={item.status} variant={statusBadgeVariant(item.status)} />
            <Badge text={item.source} variant="neutral" />
            {#if item.spec?.lane}
              <Badge
                text={item.spec.lane === "background" ? "bg" : "fg"}
                variant={item.spec.lane === "background" ? "neutral" : "info"}
              />
            {/if}
            {#if item.spec?.visibility === "silent"}
              <Badge text="silent" variant="neutral" />
            {/if}
            {#if item.spec?.approval_policy}
              <Badge
                text={item.spec.approval_policy}
                variant={item.spec.approval_policy === "require_approval" ? "warn" : "neutral"}
              />
            {/if}
            {#if meta.eventType}
              <Badge text={meta.eventType} variant="neutral" />
            {/if}
            {#if meta.untrusted}
              <Badge text="Untrusted" variant="warn" />
            {/if}
            {#if meta.mergedCount > 0}
              <Badge text={`+${meta.mergedCount} merged`} variant="info" />
            {/if}
            {#if (item.attempts || 0) > 0}
              <Badge text={`retry ${item.attempts}/2`} variant="warn" />
            {/if}
            {#if meta.eventCount > 1}
              <Badge text={`${meta.eventCount} events`} variant="info" />
            {/if}
            <button
              type="button"
              class="flex items-center gap-1.5 min-w-0 max-w-full text-left bg-transparent border-0 p-0 cursor-pointer text-text font-semibold text-xs"
              aria-expanded={expanded}
              onclick={() => toggleCard(item.id, entry.defaultExpanded)}
            >
              <span class="text-[11px] text-text-soft shrink-0">{expanded ? "▾" : "▸"}</span>
              <span class="min-w-0 truncate">
                #{item.channel_id || "general"}{item.topic_id ? ` · ${item.topic_id}` : ""}
              </span>
            </button>
          </div>
          <span class="font-mono text-[11px] text-text-soft min-w-0 max-w-full wrap-anywhere break-words">
            #{item.id}{#if item.run?.model || item.model_override} · {item.run?.model || item.model_override}{/if}{item.created_at ? ` · ${relTime(item.created_at)}` : ""}
          </span>
        </div>

        {#if expanded}
          {#if meta.preview}
            <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap min-w-0 wrap-anywhere break-words line-clamp-3">
              {meta.preview}
            </div>
          {/if}

          {#if item.error}
            <div
              class={`text-xs min-w-0 wrap-anywhere break-words ${isCoalescedNote(item.error) ? "text-text-soft" : "text-danger-text"}`}
            >
              {item.error}
            </div>
          {/if}

          {@const inspecting = Boolean(inspectIds[item.id])}
          <WorkerRunOutputPanel {item} {inspecting} {onNavigate} {onChanged} />

          <div class="flex flex-wrap items-center gap-2 mt-0.5">
            {#if item.topic_id || item.run?.escalated_topic_id}
              <button
                type="button"
                class="btn btn-sm"
                onclick={() =>
                  onNavigate(
                    digestItemTopicHash(
                      item.channel_id || "general",
                      item.topic_id || item.run?.escalated_topic_id,
                    ) || targetChatHash(item),
                  )}
              >
                Open Chat
              </button>
            {/if}
            <button
              type="button"
              class="btn btn-sm"
              aria-expanded={inspecting}
              onclick={() => toggleInspect(item.id)}
            >
              {inspecting ? "Hide JSON" : "Inspect JSON"}
            </button>
            <button
              type="button"
              class="btn btn-sm"
              onclick={() => copyDebugContext(item)}
            >
              Copy Debug Context
            </button>
            {#if item.status === "queued"}
              <button
                type="button"
                class="btn btn-sm btn-danger"
                disabled={isBusy}
                onclick={() => void cancelItem(item)}
              >
                {isBusy ? "Cancelling…" : "Cancel"}
              </button>
            {:else if item.status === "running"}
              <button
                type="button"
                class="btn btn-sm btn-danger"
                disabled={isBusy}
                onclick={() => void stopItemById(item.id)}
              >
                {isBusy ? "Stopping…" : "Stop"}
              </button>
            {:else if item.status === "failed" || item.status === "cancelled"}
              <button
                type="button"
                class="btn btn-sm btn-primary"
                disabled={isBusy}
                onclick={() => void retryItem(item)}
              >
                {isBusy ? "Retrying…" : "Retry"}
              </button>
            {/if}
          </div>
        {:else if item.run?.result_summary || meta.preview}
          <div class="text-xs text-text-soft min-w-0 truncate">
            {item.run?.result_summary || meta.preview}
          </div>
        {/if}
      </Card>
    {/each}
  </div>
{/if}
