<script lang="ts">
  import { api, forgetDigestReadAck, isUserActivelyViewing, sendReadReceipt } from "../../lib/api";
  import { isNumber } from "../../lib/decode";
  import {
    buildDigestFilterChips,
    DIGEST_STREAM_FILTERS,
    type DigestStreamFilter,
  } from "../../lib/digest";
  import { createDigestReadObserver, type DigestReadObserver } from "../../lib/digestVisibility";
  import {
    buildSessionReadSnapshots,
    digestActionToastMessage,
    digestItemTopicHash,
    mergeReadItems,
    postDigestAction,
    sortLedgerItems,
  } from "../../lib/inboxDigestHelpers";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { DigestItem, DigestPageResponse, MuteRule } from "../../lib/types";
  import Section from "../Section.svelte";
  import FilterChips from "../ui/FilterChips.svelte";
  import DigestCard from "./DigestCard.svelte";
  import InboxMutesSection from "./InboxMutesSection.svelte";
  import TriageToolbar from "./TriageToolbar.svelte";

  interface Props {
    digest: DigestItem[];
    unreadCount?: number;
    readCount?: number;
    escalatedCount?: number;
    handledCount?: number;
    noiseCount?: number;
    showReadLedger?: boolean;
    mutes: MuteRule[];
    showMutes: boolean;
    onNavigate: (hash: string) => void;
    onRefresh: () => Promise<void>;
    onConfigureTriage?: () => void;
    onReceiptsSent?: () => Promise<void>;
    onSessionReadCountChange?: (count: number) => void;
  }

  let {
    digest,
    unreadCount,
    readCount = 0,
    escalatedCount = 0,
    handledCount = 0,
    noiseCount = 0,
    showReadLedger = false,
    mutes,
    showMutes,
    onNavigate,
    onRefresh,
    onConfigureTriage,
    onReceiptsSent,
    onSessionReadCountChange,
  }: Props = $props();

  let busyMap = $state<Record<string, boolean>>({});
  let markingAllRead = $state(false);
  let sessionReadItems = $state<Record<string, DigestItem>>({});
  let extraUnreadItems = $state<DigestItem[]>([]);
  let loadingMoreUnread = $state(false);

  let streamFilter = $state<DigestStreamFilter>("all");
  let streamItems = $state<DigestItem[]>([]);
  let streamLoading = $state(false);
  let streamLoaded = $state(false);
  let streamNextCursor = $state("");
  let streamHasMore = $state(false);

  let streamPageCounts = $state<{
    escalated?: number;
    handled?: number;
    noise?: number;
  }>({});

  let activeObserver = $state<DigestReadObserver | null>(null);
  let streamSeq = 0;

  function setBusy(key: string, on: boolean) {
    const next = { ...busyMap };

    if (on) {
      next[key] = true;
    } else {
      delete next[key];
    }

    busyMap = next;
  }

  const unreadById = $derived.by(() => {
    const map = new Map<string, DigestItem>();

    for (const item of digest) {
      map.set(item.id, item);
    }

    for (const item of extraUnreadItems) {
      if (!map.has(item.id)) {
        map.set(item.id, item);
      }
    }

    return map;
  });

  const mergedUnreadItems = $derived.by(() => {
    const map = new Map<string, DigestItem>();

    for (const [id, item] of unreadById) {
      map.set(id, sessionReadItems[id] ?? item);
    }

    for (const item of Object.values(sessionReadItems)) {
      if (!map.has(item.id)) {
        map.set(item.id, item);
      }
    }

    return sortLedgerItems([...map.values()]);
  });

  const mergedStreamItems = $derived.by(() => {
    const map = new Map<string, DigestItem>();

    for (const item of streamItems) {
      map.set(item.id, sessionReadItems[item.id] ?? item);
    }

    if (streamFilter === "all" || streamFilter === "unread") {
      for (const item of digest) {
        if (!map.has(item.id)) {
          map.set(item.id, sessionReadItems[item.id] ?? item);
        }
      }

      for (const item of Object.values(sessionReadItems)) {
        if (!map.has(item.id)) {
          map.set(item.id, item);
        }
      }
    }

    return sortLedgerItems([...map.values()]);
  });

  const pendingServerReadCount = $derived(
    Object.keys(sessionReadItems).filter((id) => unreadById.has(id)).length
  );

  const serverUnreadCount = $derived(unreadCount ?? digest.length);
  const effectiveUnreadCount = $derived(Math.max(0, serverUnreadCount - pendingServerReadCount));
  const effectiveEscalatedCount = $derived(streamPageCounts.escalated ?? escalatedCount);
  const effectiveHandledCount = $derived(streamPageCounts.handled ?? handledCount);
  const effectiveNoiseCount = $derived(streamPageCounts.noise ?? noiseCount);

  const totalLedgerCount = $derived(
    effectiveUnreadCount +
      Math.max(0, readCount + pendingServerReadCount) +
      effectiveNoiseCount
  );

  const hasMoreUnread = $derived(serverUnreadCount > unreadById.size);

  const streamFilterChips = $derived(
    buildDigestFilterChips({
      total: totalLedgerCount,
      unread: effectiveUnreadCount,
      escalated: effectiveEscalatedCount,
      handled: effectiveHandledCount,
      noise: effectiveNoiseCount,
    })
  );

  function buildReceiptSnapshots(ids: string[]) {
    const res = buildSessionReadSnapshots(sessionReadItems, unreadById, streamItems, ids);

    if (res.changed) {
      sessionReadItems = res.nextSnapshots;
      onSessionReadCountChange?.(Object.keys(res.nextSnapshots).length);
    }
  }

  $effect(() => {
    const observer = createDigestReadObserver({
      isActive: () => isUserActivelyViewing(),
      onConfirmRead: (ids) => {
        if (ids.length === 0) {
          return;
        }

        buildReceiptSnapshots(ids);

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

  function dropLocalItem(id: string) {
    if (id in sessionReadItems) {
      const next = { ...sessionReadItems };
      delete next[id];
      sessionReadItems = next;
      onSessionReadCountChange?.(Object.keys(next).length);
    }

    extraUnreadItems = extraUnreadItems.filter((item) => item.id !== id);
    streamItems = streamItems.filter((item) => item.id !== id);
  }

  async function fetchStreamPage(filter: DigestStreamFilter, before = "", append = false) {
    const seq = ++streamSeq;
    streamLoading = true;

    try {
      const params = new URLSearchParams({ status: filter, limit: "25" });

      if (before) {
        params.set("before", before);
      }

      const page = await api<DigestPageResponse>("GET", `/v1/assistant/digest?${params.toString()}`);

      if (seq !== streamSeq) {
        return;
      }

      const incoming = Array.isArray(page?.items) ? page.items : [];
      streamItems = append ? mergeReadItems(streamItems, incoming) : incoming;
      streamNextCursor = page?.next_cursor || "";
      streamHasMore = Boolean(page?.has_more && streamNextCursor);
      streamPageCounts = {
        escalated: page?.escalated_count,
        handled: page?.handled_count,
        noise: page?.noise_count,
      };
      streamLoaded = true;
    } catch (err) {
      if (seq === streamSeq) {
        appStore.toast(err instanceof Error ? err.message : "Failed to load digest stream", "error");
      }
    } finally {
      if (seq === streamSeq) {
        streamLoading = false;
      }
    }
  }

  $effect(() => {
    if (showReadLedger && !streamLoaded && !streamLoading) {
      void fetchStreamPage(streamFilter);
    }
  });

  function selectStreamFilter(id: string) {
    const next = DIGEST_STREAM_FILTERS.find((f) => f.id === id)?.id ?? "all";

    if (next !== streamFilter) {
      streamFilter = next;
      streamNextCursor = "";
      streamHasMore = false;
      void fetchStreamPage(next);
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
      const params = new URLSearchParams({ status: "unread", limit: "25", before: cursor });
      const page = await api<DigestPageResponse>("GET", `/v1/assistant/digest?${params.toString()}`);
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

  async function runDigestItemTask(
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

      if (showReadLedger) {
        await fetchStreamPage(streamFilter);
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
    return runDigestItemTask(
      item,
      async () => {
        const res = await api<{ channel_id?: string; topic_id?: string }>(
          "POST",
          `/v1/assistant/digest/${encodeURIComponent(item.id)}/escalate`,
          { channel_id: ch || "general", note }
        );

        dropLocalItem(item.id);
        appStore.toast(`Escalated to #${res?.channel_id || ch}`, "ok");

        if (res?.topic_id) {
          return `#chat/${encodeURIComponent(res.channel_id || ch)}?topic=${encodeURIComponent(res.topic_id)}`;
        }

        return undefined;
      },
      "Failed to escalate digest item"
    );
  }

  function muteDigestSimilar(item: DigestItem) {
    return runDigestItemTask(
      item,
      async () => {
        await api("POST", `/v1/assistant/digest/${encodeURIComponent(item.id)}/mute`, {});
        dropLocalItem(item.id);
        appStore.toast("Muted similar events", "ok");

        return undefined;
      },
      "Failed to mute similar events"
    );
  }

  function handleDigestAction(
    item: DigestItem,
    action: "open_thread" | "investigate" | "done" | "snooze",
    opts: { snoozeHours?: number } = {}
  ) {
    return runDigestItemTask(
      item,
      async () => {
        const res = await postDigestAction(item.id, action, { snoozeHours: opts.snoozeHours });

        if (action !== "open_thread") {
          dropLocalItem(item.id);
        }

        const toastMsg = digestActionToastMessage(action);

        if (toastMsg) {
          appStore.toast(toastMsg, "ok");
        }

        if (action === "open_thread" || action === "investigate") {
          return digestItemTopicHash(res?.channel_id || item.escalated_channel || item.suggested_channel, res?.topic_id);
        }

        return undefined;
      },
      "Failed to run digest action"
    );
  }

  function markDigestUnread(item: DigestItem) {
    return runDigestItemTask(
      item,
      async () => {
        await api("POST", `/v1/assistant/digest/${encodeURIComponent(item.id)}/unread`, {});
        forgetDigestReadAck(item.id);
        dropLocalItem(item.id);
        appStore.toast("Marked unread", "ok");

        return undefined;
      },
      "Failed to mark digest unread"
    );
  }

  async function markAllDigestRead() {
    if (markingAllRead || effectiveUnreadCount === 0) {
      return;
    }

    markingAllRead = true;

    try {
      const res = await api<{ marked?: number }>("POST", "/v1/assistant/digest/read-all", {});
      sessionReadItems = {};
      extraUnreadItems = [];
      onSessionReadCountChange?.(0);

      if (typeof window !== "undefined") {
        window.dispatchEvent(new CustomEvent("fleet-overview-refresh"));
      }

      await onRefresh();

      if (showReadLedger) {
        await fetchStreamPage(streamFilter);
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

{#snippet markAllAction()}
  {#if effectiveUnreadCount > 0}
    <button
      type="button"
      class="btn btn-sm"
      disabled={markingAllRead}
      onclick={() => void markAllDigestRead()}
    >
      {markingAllRead ? "Marking…" : "Mark all read"}
    </button>
  {/if}
{/snippet}

{#if showReadLedger}
  <TriageToolbar {onRefresh} {onNavigate} onConfigure={onConfigureTriage} />
  <Section
    title={`Event Digest (${effectiveUnreadCount} unread)`}
    actions={markAllAction}
    className="mb-[18px]"
  >
    <div class="mb-3">
      <FilterChips
        items={streamFilterChips}
        active={streamFilter}
        ariaLabel="Digest stream filters"
        onSelect={selectStreamFilter}
      />
    </div>

    {#if streamLoading && mergedStreamItems.length === 0}
      <div class="text-xs text-text-soft py-3">Loading digest stream…</div>
    {:else if mergedStreamItems.length === 0}
      <div class="text-xs text-text-soft py-3">
        {streamFilter === "all" || streamFilter === "unread"
          ? "All caught up — no unread digest items."
          : `No ${streamFilter} digest entries.`}
      </div>
    {:else}
      <div class="flex flex-col gap-2.5">
        {#each mergedStreamItems as item (item.id)}
          {@const isSessionRead = Boolean(sessionReadItems[item.id])}
          {@const isUnread = !item.read_at && (!item.status || item.status === "unread")}
          <DigestCard
            {item}
            isRead={Boolean(item.read_at)}
            defaultExpanded={isUnread || isSessionRead}
            busy={Boolean(busyMap[`dig:${item.id}`])}
            onEscalate={escalateDigest}
            onMuteSimilar={muteDigestSimilar}
            onMarkUnread={markDigestUnread}
            onDigestAction={handleDigestAction}
            {onNavigate}
            readObserver={activeObserver}
          />
        {/each}
      </div>
      {#if streamHasMore}
        <div class="mt-2.5">
          <button
            type="button"
            class="btn btn-sm"
            disabled={streamLoading}
            onclick={() => void fetchStreamPage(streamFilter, streamNextCursor, true)}
          >
            {streamLoading ? "Loading…" : "Load more"}
          </button>
        </div>
      {/if}
    {/if}
  </Section>
{:else if mergedUnreadItems.length > 0}
  <TriageToolbar {onRefresh} {onNavigate} onConfigure={onConfigureTriage} />
  <Section title={`Digest (${effectiveUnreadCount})`} actions={markAllAction} className="mb-[18px]">
    <div class="flex flex-col gap-2.5">
      {#each mergedUnreadItems as item (item.id)}
        <DigestCard
          {item}
          isRead={Boolean(item.read_at)}
          defaultExpanded={true}
          busy={Boolean(busyMap[`dig:${item.id}`])}
          onEscalate={escalateDigest}
          onMuteSimilar={muteDigestSimilar}
          onMarkUnread={markDigestUnread}
          onDigestAction={handleDigestAction}
          {onNavigate}
          readObserver={activeObserver}
        />
      {/each}
    </div>
    {#if hasMoreUnread}
      <div class="mt-2.5">
        <button type="button" class="btn btn-sm" disabled={loadingMoreUnread} onclick={() => void loadMoreUnread()}>
          {loadingMoreUnread ? "Loading…" : "Load more unread"}
        </button>
      </div>
    {/if}
  </Section>
{/if}

{#if showMutes}
  <InboxMutesSection {mutes} {onRefresh} />
{/if}
