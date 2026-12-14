<script lang="ts">
  import { untrack } from "svelte";
  import { forgetDigestReadAck, isUserActivelyViewing, sendReadReceipt } from "../../lib/api";
  import { isNumber } from "../../lib/decode";
  import type { DigestStreamFilter } from "../../lib/digest";
  import { createDigestReadObserver, type DigestReadObserver } from "../../lib/digestVisibility";
  import type { InboxTypeFilter } from "../../lib/inbox";
  import {
    buildMergedUnreadDigest,
    buildScopedDigestList,
    buildSessionReadSnapshots,
    buildUnreadDigestMap,
    digestActionToastMessage,
    digestItemTopicHash,
    escalateDigestItem,
    fetchDigestPage,
    markAllDigestItemsRead,
    markDigestItemUnread,
    mergeReadItems,
    muteDigestItem,
    postDigestAction,
    sortLedgerItems,
  } from "../../lib/inboxDigestHelpers";
  import {
    buildInboxStreamItems,
    filterAndSortInboxStream,
    type InboxScopeFilter,
    type InboxSortKey,
  } from "../../lib/inboxStream";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { AgentSession, ApprovalRecord, ChatTopic, DigestItem } from "../../lib/types";
  import EmptyState from "../ui/EmptyState.svelte";
  import DigestCard from "./DigestCard.svelte";
  import InboxApprovalCard from "./InboxApprovalCard.svelte";
  import InboxSessionCard from "./InboxSessionCard.svelte";
  import InboxStreamToolbar from "./InboxStreamToolbar.svelte";
  import InboxTopicCard from "./InboxTopicCard.svelte";

  interface Props {
    approvals: ApprovalRecord[];
    sessions: AgentSession[];
    topics: ChatTopic[];
    digest: DigestItem[];
    openDigestCount: number;
    notifiedDigestCount: number;
    investigatingDigestCount: number;
    handledDigestCount: number;
    noiseDigestCount: number;
    typeFilter: InboxTypeFilter;
    onTypeFilterChange: (next: InboxTypeFilter) => void;
    isModal: boolean;
    onNavigate: (hash: string) => void;
    onInspectAgent: (sid: string) => void;
    onFollowUpAgent: (ag: AgentSession) => void;
    onDismissApprovalLocally: (approvalID: string) => void;
    onRefresh: () => Promise<void>;
    onRefreshQuietly: () => Promise<void>;
    onReceiptsSent?: () => Promise<void>;
    refreshEpoch?: number;
  }

  let {
    approvals, sessions, topics, digest,
    openDigestCount, notifiedDigestCount, investigatingDigestCount, handledDigestCount, noiseDigestCount,
    typeFilter, onTypeFilterChange, isModal, onNavigate, onInspectAgent, onFollowUpAgent,
    onDismissApprovalLocally, onRefresh, onRefreshQuietly, onReceiptsSent, refreshEpoch = 0,
  }: Props = $props();

  let scope = $state<InboxScopeFilter>("attention");
  let sort = $state<InboxSortKey>("priority");
  let searchQuery = $state("");
  let bulkCollapsed = $state<boolean | null>(null);
  let collapseOverrides = $state<Record<string, boolean>>({});

  let busyMap = $state<Record<string, boolean>>({});
  let markingAllRead = $state(false);
  let sessionReadItems = $state<Record<string, DigestItem>>({});
  let extraUnreadItems = $state<DigestItem[]>([]);
  let loadingMoreUnread = $state(false);
  let historyItems = $state<DigestItem[]>([]);
  let historyLoading = $state(false);
  let historyNextCursor = $state("");
  let historyHasMore = $state(false);

  let historyCounts = $state<{
    notified?: number;
    investigating?: number;
    handled?: number;
    noise?: number;
  }>({});

  let activeObserver = $state<DigestReadObserver | null>(null);
  let historySeq = 0;
  let lastRefreshEpoch = untrack(() => refreshEpoch);

  $effect(() => {
    if (refreshEpoch !== lastRefreshEpoch) {
      lastRefreshEpoch = refreshEpoch;
      sessionReadItems = {};
      extraUnreadItems = [];
    }
  });

  function setBusy(key: string, on: boolean) {
    const next = { ...busyMap };

    if (on) {
      next[key] = true;
    } else {
      delete next[key];
    }

    busyMap = next;
  }

  const unreadById = $derived(buildUnreadDigestMap(digest, extraUnreadItems));
  const mergedUnreadDigest = $derived(buildMergedUnreadDigest(unreadById, sessionReadItems));

  const scopedDigest = $derived(
    buildScopedDigestList(scope, mergedUnreadDigest, historyItems, sessionReadItems)
  );

  const isDigestHistoryScope = $derived(
    scope === "notified" || scope === "investigating" || scope === "handled" || scope === "noise",
  );

  const scopedApprovals = $derived(isDigestHistoryScope ? [] : approvals);
  const scopedSessions = $derived(isDigestHistoryScope ? [] : sessions);
  const scopedTopics = $derived(isDigestHistoryScope ? [] : topics);
  const readDigestIds = $derived(new Set(Object.keys(sessionReadItems)));

  const allStreamItems = $derived(
    buildInboxStreamItems({
      approvals: scopedApprovals,
      sessions: scopedSessions,
      topics: scopedTopics,
      digest: scopedDigest,
      readDigestIds,
    })
  );

  const visibleItems = $derived(
    filterAndSortInboxStream(allStreamItems, { typeFilter, query: searchQuery, sort })
  );

  const pendingServerReadCount = $derived(
    Object.keys(sessionReadItems).filter((id) => unreadById.has(id)).length
  );

  const effectiveUnreadCount = $derived(Math.max(0, openDigestCount - pendingServerReadCount));
  const hasMoreUnread = $derived(openDigestCount > unreadById.size);

  const toolbarCounts = $derived({
    total: scopedApprovals.length + scopedSessions.length + scopedTopics.length + scopedDigest.length,
    approvals: scopedApprovals.length,
    sessions: scopedSessions.length,
    topics: scopedTopics.length,
    digest: scopedDigest.length,
    notified: historyCounts.notified ?? notifiedDigestCount,
    investigating: historyCounts.investigating ?? investigatingDigestCount,
    handled: historyCounts.handled ?? handledDigestCount,
    noise: historyCounts.noise ?? noiseDigestCount,
  });

  function isItemExpanded(key: string, defaultExpanded: boolean) {
    if (Object.hasOwn(collapseOverrides, key)) {
      return collapseOverrides[key];
    }

    return bulkCollapsed !== null ? !bulkCollapsed : defaultExpanded;
  }

  const anyVisibleExpanded = $derived(
    visibleItems.some((item) => isItemExpanded(item.key, item.defaultExpanded))
  );

  function toggleAllCollapsed() {
    bulkCollapsed = anyVisibleExpanded;
    collapseOverrides = {};
  }

  function toggleItemExpanded(key: string, defaultExpanded: boolean) {
    collapseOverrides = { ...collapseOverrides, [key]: !isItemExpanded(key, defaultExpanded) };
  }

  $effect(() => {
    void refreshEpoch;

    const observer = createDigestReadObserver({
      isActive: () => isUserActivelyViewing(),
      onConfirmRead: (ids) => {
        if (ids.length === 0) {
          return;
        }

        const res = buildSessionReadSnapshots(sessionReadItems, unreadById, historyItems, ids);

        if (res.changed) {
          sessionReadItems = res.nextSnapshots;
        }

        void sendReadReceipt({ digestIDs: ids }, appStore.isAdmin).then((ok) => {
          if (ok) {
            if (typeof window !== "undefined") {
              window.dispatchEvent(new CustomEvent("fleet-overview-refresh"));
            }

            void onReceiptsSent?.();
          }
        });
      },
    });

    activeObserver = observer;

    const onSync = () => {
      observer.syncActivity();
    };

    if (typeof window !== "undefined") {
      window.addEventListener("fleet-user-active", onSync);
    }

    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", onSync);
    }

    return () => {
      if (typeof window !== "undefined") {
        window.removeEventListener("fleet-user-active", onSync);
      }

      if (typeof document !== "undefined") {
        document.removeEventListener("visibilitychange", onSync);
      }

      activeObserver = null;
      observer.destroy();
    };
  });

  function dropLocalDigest(id: string) {
    if (id in sessionReadItems) {
      const next = { ...sessionReadItems };
      delete next[id];
      sessionReadItems = next;
    }

    extraUnreadItems = extraUnreadItems.filter((item) => item.id !== id);
    historyItems = historyItems.filter((item) => item.id !== id);
  }

  async function fetchHistory(filter: DigestStreamFilter, before = "", append = false) {
    const seq = ++historySeq;
    historyLoading = true;

    try {
      const page = await fetchDigestPage(filter, before, 25);

      if (seq !== historySeq) {
        return;
      }

      const incoming = Array.isArray(page?.items) ? page.items : [];
      historyItems = append ? mergeReadItems(historyItems, incoming) : incoming;
      historyNextCursor = page?.next_cursor || "";
      historyHasMore = Boolean(page?.has_more && historyNextCursor);
      historyCounts = {
        notified: page?.notified_count,
        investigating: page?.investigating_count,
        handled: page?.handled_count,
        noise: page?.noise_count,
      };
    } catch (err) {
      if (seq === historySeq) {
        appStore.toast(err instanceof Error ? err.message : "Failed to load digest history", "error");
      }
    } finally {
      if (seq === historySeq) {
        historyLoading = false;
      }
    }
  }

  function handleScopeChange(nextScope: InboxScopeFilter) {
    scope = nextScope;
    historyNextCursor = "";
    historyHasMore = false;

    if (nextScope === "attention") {
      return;
    }

    if (nextScope !== "all" && typeFilter !== "all" && typeFilter !== "digest") {
      onTypeFilterChange("digest");
    }

    void fetchHistory(nextScope);
  }

  function loadMoreHistory() {
    if (scope !== "attention") {
      void fetchHistory(scope, historyNextCursor, true);
    }
  }

  async function loadMoreUnread() {
    if (loadingMoreUnread) {
      return;
    }

    const baseList = sortLedgerItems([...unreadById.values()]);
    const last = baseList[baseList.length - 1];

    if (!last) {
      return;
    }

    loadingMoreUnread = true;

    try {
      const cursor = `${last.updated_at || last.created_at || ""}|${last.id}`;
      const page = await fetchDigestPage("open", cursor, 25);
      const incoming = Array.isArray(page?.items) ? page.items : [];
      const seen = new Set(unreadById.keys());
      const added = incoming.filter((item) => !seen.has(item.id));

      if (added.length > 0) {
        extraUnreadItems = [...extraUnreadItems, ...added];
      }
    } catch (err) {
      appStore.toast(
        err instanceof Error ? err.message : "Failed to load more unread digest items",
        "error"
      );
    } finally {
      loadingMoreUnread = false;
    }
  }

  async function runDigestTask(
    item: DigestItem,
    task: () => Promise<string | undefined>,
    fallbackError: string
  ) {
    const key = `dig:${item.id}`;

    if (busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      const navHash = await task();
      await onRefresh();

      if (scope !== "attention") {
        await fetchHistory(scope);
      }

      if (navHash) {
        onNavigate(navHash);
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : fallbackError, "error");
    } finally {
      setBusy(key, false);
    }
  }

  function escalateDigest(item: DigestItem, ch: string, note: string) {
    return runDigestTask(item, async () => {
      const res = await escalateDigestItem(item.id, ch, note);
      dropLocalDigest(item.id);
      appStore.toast(`Escalated to #${res?.channel_id || ch}`, "ok");

      return res?.topic_id
        ? `#chat/${encodeURIComponent(res.channel_id || ch)}?topic=${encodeURIComponent(res.topic_id)}`
        : undefined;
    }, "Failed to escalate digest item");
  }

  function muteDigestSimilar(item: DigestItem) {
    return runDigestTask(item, async () => {
      await muteDigestItem(item.id);
      dropLocalDigest(item.id);
      appStore.toast("Muted similar events", "ok");

      return undefined;
    }, "Failed to mute similar events");
  }

  function handleDigestAction(
    item: DigestItem,
    action: "open_thread" | "investigate" | "done" | "snooze",
    opts: { snoozeHours?: number } = {}
  ) {
    return runDigestTask(item, async () => {
      const res = await postDigestAction(item.id, action, { snoozeHours: opts.snoozeHours });

      if (action !== "open_thread") {
        dropLocalDigest(item.id);
      }

      const toastMsg = digestActionToastMessage(action);

      if (toastMsg) {
        appStore.toast(toastMsg, "ok");
      }

      if (action === "open_thread" || action === "investigate") {
        return digestItemTopicHash(
          res?.channel_id || item.escalated_channel || item.suggested_channel,
          res?.topic_id
        );
      }

      return undefined;
    }, "Failed to run digest action");
  }

  function markDigestUnread(item: DigestItem) {
    return runDigestTask(item, async () => {
      await markDigestItemUnread(item.id);
      forgetDigestReadAck(item.id);
      dropLocalDigest(item.id);
      appStore.toast("Marked unread", "ok");

      return undefined;
    }, "Failed to mark digest unread");
  }

  async function markAllDigestRead() {
    if (markingAllRead || effectiveUnreadCount === 0) {
      return;
    }

    markingAllRead = true;

    try {
      const res = await markAllDigestItemsRead();
      sessionReadItems = {};
      extraUnreadItems = [];

      if (typeof window !== "undefined") {
        window.dispatchEvent(new CustomEvent("fleet-overview-refresh"));
      }

      await onRefresh();

      if (scope !== "attention") {
        await fetchHistory(scope);
      }

      const marked = isNumber(res?.marked) ? res.marked : 0;

      appStore.toast(
        marked > 0
          ? `Marked ${marked} digest item${marked === 1 ? "" : "s"} read`
          : "Marked all digest items read",
        "ok"
      );
    } catch (err) {
      appStore.toast(
        err instanceof Error ? err.message : "Failed to mark all digest items read",
        "error"
      );
    } finally {
      markingAllRead = false;
    }
  }
</script>

<InboxStreamToolbar
  {searchQuery}
  onSearchChange={(next) => {
    searchQuery = next;
  }}
  {typeFilter}
  {onTypeFilterChange}
  statusScope={scope}
  onStatusScopeChange={handleScopeChange}
  {sort}
  onSortChange={(next) => {
    sort = next;
  }}
  counts={toolbarCounts}
  visibleCount={visibleItems.length}
  anyExpanded={anyVisibleExpanded}
  onToggleAllCollapsed={toggleAllCollapsed}
  unreadCount={effectiveUnreadCount}
  {markingAllRead}
  onMarkAllRead={markAllDigestRead}
/>

{#if scope !== "attention" && historyLoading && visibleItems.length === 0}
  <EmptyState description="Loading digest history…" />
{:else if visibleItems.length === 0}
  <EmptyState>
    {#if searchQuery.trim()}
      No inbox items match "{searchQuery.trim()}".
    {:else if scope !== "attention"}
      No items in this status filter.
    {:else if typeFilter === "digest"}
      All caught up — no unread digest items.
    {:else}
      Inbox clear — no approvals, sessions, action items, or digest updates need your attention.
    {/if}
  </EmptyState>
{:else}
  <div class="flex flex-col gap-2.5">
    {#each visibleItems as entry (entry.key)}
      {@const expanded = isItemExpanded(entry.key, entry.defaultExpanded)}
      {#if entry.kind === "approval"}
        <InboxApprovalCard
          approval={entry.approval}
          {isModal}
          {expanded}
          onToggleExpanded={() => toggleItemExpanded(entry.key, entry.defaultExpanded)}
          {onNavigate}
          onDismissLocally={onDismissApprovalLocally}
          {onRefreshQuietly}
        />
      {:else if entry.kind === "session"}
        <InboxSessionCard
          session={entry.session}
          {expanded}
          onToggleExpanded={() => toggleItemExpanded(entry.key, entry.defaultExpanded)}
          {onNavigate}
          {onInspectAgent}
          {onFollowUpAgent}
          {onRefresh}
        />
      {:else if entry.kind === "topic"}
        <InboxTopicCard
          topic={entry.topic}
          {expanded}
          onToggleExpanded={() => toggleItemExpanded(entry.key, entry.defaultExpanded)}
          {onNavigate}
          {onRefresh}
        />
      {:else}
        <DigestCard
          item={entry.digest}
          isRead={Boolean(entry.digest.read_at) || Boolean(sessionReadItems[entry.digest.id])}
          busy={Boolean(busyMap[`dig:${entry.digest.id}`])}
          {expanded}
          onToggleExpanded={() => toggleItemExpanded(entry.key, entry.defaultExpanded)}
          onEscalate={escalateDigest}
          onMuteSimilar={muteDigestSimilar}
          onMarkUnread={markDigestUnread}
          onDigestAction={handleDigestAction}
          {onNavigate}
          readObserver={activeObserver}
        />
      {/if}
    {/each}
  </div>

  {#if scope === "attention" && (typeFilter === "all" || typeFilter === "digest") && hasMoreUnread}
    <div class="flex justify-center mt-3">
      <button
        type="button"
        class="btn btn-sm"
        disabled={loadingMoreUnread}
        onclick={() => void loadMoreUnread()}
      >
        {loadingMoreUnread ? "Loading…" : "Load more"}
      </button>
    </div>
  {:else if scope !== "attention" && (typeFilter === "all" || typeFilter === "digest") && historyHasMore}
    <div class="flex justify-center mt-3">
      <button
        type="button"
        class="btn btn-sm"
        disabled={historyLoading}
        onclick={loadMoreHistory}
      >
        {historyLoading ? "Loading…" : "Load more"}
      </button>
    </div>
  {/if}
{/if}
