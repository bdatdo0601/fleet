<script lang="ts">
  import { api, forgetDigestReadAck, isUserActivelyViewing, relTime, sendReadReceipt } from "../../lib/api";
  import { isNumber } from "../../lib/decode";
  import { createDigestReadObserver, type DigestReadObserver } from "../../lib/digestVisibility";
  import { mergeReadItems, sortLedgerItems } from "../../lib/inboxDigestHelpers";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { DigestItem, DigestPageResponse, MuteRule } from "../../lib/types";
  import Badge from "../Badge.svelte";
  import Section from "../Section.svelte";
  import DigestCard from "./DigestCard.svelte";

  interface Props {
    digest: DigestItem[];
    unreadCount?: number;
    readCount?: number;
    showReadLedger?: boolean;
    mutes: MuteRule[];
    showMutes: boolean;
    onNavigate: (hash: string) => void;
    onRefresh: () => Promise<void>;
    onReceiptsSent?: () => Promise<void>;
    onSessionReadCountChange?: (count: number) => void;
  }

  let {
    digest,
    unreadCount,
    readCount = 0,
    showReadLedger = false,
    mutes,
    showMutes,
    onNavigate,
    onRefresh,
    onReceiptsSent,
    onSessionReadCountChange,
  }: Props = $props();

  let busyMap = $state<Record<string, boolean>>({});
  let markingAllRead = $state(false);
  let sessionReadItems = $state<Record<string, DigestItem>>({});
  let extraUnreadItems = $state<DigestItem[]>([]);
  let loadingMoreUnread = $state(false);

  let readExpanded = $state(false);
  let readLoaded = $state(false);
  let readLoading = $state(false);
  let readItems = $state<DigestItem[]>([]);
  let readNextCursor = $state("");
  let readHasMore = $state(false);
  let activeObserver = $state<DigestReadObserver | null>(null);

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

  const pendingServerReadCount = $derived(
    Object.keys(sessionReadItems).filter((id) => unreadById.has(id)).length
  );

  const serverUnreadCount = $derived(unreadCount ?? digest.length);
  const effectiveUnreadCount = $derived(Math.max(0, serverUnreadCount - pendingServerReadCount));
  const effectiveReadCount = $derived(Math.max(0, readCount + pendingServerReadCount));
  const hasMoreUnread = $derived(serverUnreadCount > unreadById.size);

  function buildReceiptSnapshots(ids: string[]) {
    const nowIso = new Date().toISOString();
    const nextSnapshots = { ...sessionReadItems };
    let changed = false;

    for (const id of ids) {
      const src = unreadById.get(id);

      if (!src || nextSnapshots[id]) {
        continue;
      }

      nextSnapshots[id] = {
        ...src,
        status: src.status === "escalated" ? "escalated" : "read",
        read_at: src.read_at || nowIso,
        read_source: src.read_source || "web",
      };
      changed = true;
    }

    if (changed) {
      sessionReadItems = nextSnapshots;
      onSessionReadCountChange?.(Object.keys(nextSnapshots).length);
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
    readItems = readItems.filter((item) => item.id !== id);
  }

  async function fetchReadPage(before = "", append = false) {
    if (readLoading) {
      return;
    }

    readLoading = true;

    try {
      const params = new URLSearchParams({ status: "read", limit: "25" });

      if (before) {
        params.set("before", before);
      }

      const page = await api<DigestPageResponse>("GET", `/v1/assistant/digest?${params.toString()}`);
      const incoming = Array.isArray(page?.items) ? page.items : [];
      readItems = append ? mergeReadItems(readItems, incoming) : incoming;
      readNextCursor = page?.next_cursor || "";
      readHasMore = Boolean(page?.has_more && readNextCursor);
      readLoaded = true;
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to load read digest ledger", "error");
    } finally {
      readLoading = false;
    }
  }

  async function toggleReadLedger() {
    readExpanded = !readExpanded;

    if (readExpanded && !readLoaded) {
      await fetchReadPage();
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
      appStore.toast(err instanceof Error ? err.message : "Failed to load more unread digest items", "error");
    } finally {
      loadingMoreUnread = false;
    }
  }

  async function escalateDigest(item: DigestItem, ch: string, note: string) {
    const key = `dig:${item.id}`;

    if (busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      const res = await api<{ channel_id?: string; topic_id?: string }>(
        "POST",
        `/v1/assistant/digest/${encodeURIComponent(item.id)}/escalate`,
        { channel_id: ch || "general", note }
      );

      dropLocalItem(item.id);
      appStore.toast(`Escalated to #${res?.channel_id || ch}`, "ok");
      await onRefresh();

      if (readExpanded) {
        await fetchReadPage();
      }

      if (res?.topic_id) {
        onNavigate(
          `#chat/${encodeURIComponent(res.channel_id || ch)}?topic=${encodeURIComponent(res.topic_id)}`
        );
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to escalate digest item", "error");
    } finally {
      setBusy(key, false);
    }
  }

  async function muteDigestSimilar(item: DigestItem) {
    const key = `dig:${item.id}`;

    if (busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      await api("POST", `/v1/assistant/digest/${encodeURIComponent(item.id)}/mute`, {});
      dropLocalItem(item.id);
      appStore.toast("Muted similar events", "ok");
      await onRefresh();

      if (readExpanded) {
        await fetchReadPage();
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to mute similar events", "error");
    } finally {
      setBusy(key, false);
    }
  }

  async function markDigestUnread(item: DigestItem) {
    const key = `dig:${item.id}`;

    if (busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      await api("POST", `/v1/assistant/digest/${encodeURIComponent(item.id)}/unread`, {});
      forgetDigestReadAck(item.id);
      activeObserver?.suppress(item.id);
      dropLocalItem(item.id);
      appStore.toast("Marked unread", "ok");
      await onRefresh();

      if (readExpanded) {
        await fetchReadPage();
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to mark digest unread", "error");
    } finally {
      setBusy(key, false);
    }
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

      if (readExpanded) {
        await fetchReadPage();
      }

      const marked = isNumber(res?.marked) ? res.marked : 0;
      appStore.toast(marked > 0 ? `Marked ${marked} digest item${marked === 1 ? "" : "s"} read` : "Marked all digest items read", "ok");
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to mark all digest items read", "error");
    } finally {
      markingAllRead = false;
    }
  }

  async function unmuteRule(rule: MuteRule) {
    const key = `mute:${rule.id}`;

    if (busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      await api("DELETE", `/v1/assistant/mutes/${encodeURIComponent(rule.id)}`);
      appStore.toast("Mute removed", "ok");
      await onRefresh();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to remove mute", "error");
    } finally {
      setBusy(key, false);
    }
  }

  const cardItemCls =
    "flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card min-w-0";
</script>

{#if mergedUnreadItems.length > 0 || (showReadLedger && effectiveReadCount > 0)}
  <Section title={`Digest (${effectiveUnreadCount})`} className="mb-[18px]">
    {#snippet actions()}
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
    {#if mergedUnreadItems.length > 0}
      <div class="flex flex-col gap-2.5">
        {#each mergedUnreadItems as item (item.id)}
          <DigestCard
            {item}
            isRead={Boolean(item.read_at)}
            busy={Boolean(busyMap[`dig:${item.id}`])}
            onEscalate={escalateDigest}
            onMuteSimilar={muteDigestSimilar}
            onMarkUnread={markDigestUnread}
            {onNavigate}
            readObserver={activeObserver}
          />
        {/each}
      </div>
      {#if hasMoreUnread}
        <div class="mt-2.5">
          <button
            type="button"
            class="btn btn-sm"
            disabled={loadingMoreUnread}
            onclick={() => void loadMoreUnread()}
          >
            {loadingMoreUnread ? "Loading…" : "Load more unread"}
          </button>
        </div>
      {/if}
    {:else if showReadLedger}
      <div class="text-xs text-text-soft mb-2">
        All caught up — no unread digest items.
      </div>
    {/if}

    {#if showReadLedger && effectiveReadCount > 0}
      <div class="mt-3 border border-border-subtle rounded-[12px] bg-surface shadow-card px-3.5 py-2.5">
        <button
          type="button"
          class="w-full flex items-center justify-between gap-2 text-left font-semibold text-[13px] text-text bg-transparent border-0 p-0 cursor-pointer"
          aria-expanded={readExpanded}
          onclick={() => void toggleReadLedger()}
        >
          <span>Read ({effectiveReadCount})</span>
          <span class="text-xs font-normal text-text-soft">
            {readExpanded ? "Hide" : "Show"}
          </span>
        </button>

        {#if readExpanded}
          <div class="flex flex-col gap-2.5 mt-2.5">
            {#if readLoading && readItems.length === 0}
              <div class="text-xs text-text-soft py-2">Loading read digest ledger…</div>
            {:else if readItems.length === 0}
              <div class="text-xs text-text-soft py-2">No read digest entries yet.</div>
            {:else}
              {#each readItems as item (item.id)}
                <DigestCard
                  {item}
                  isRead={true}
                  busy={Boolean(busyMap[`dig:${item.id}`])}
                  onEscalate={escalateDigest}
                  onMuteSimilar={muteDigestSimilar}
                  onMarkUnread={markDigestUnread}
                  {onNavigate}
                />
              {/each}
              {#if readHasMore}
                <div>
                  <button
                    type="button"
                    class="btn btn-sm"
                    disabled={readLoading}
                    onclick={() => void fetchReadPage(readNextCursor, true)}
                  >
                    {readLoading ? "Loading…" : "Load more"}
                  </button>
                </div>
              {/if}
            {/if}
          </div>
        {/if}
      </div>
    {/if}
  </Section>
{/if}

{#if mutes.length > 0 && showMutes}
  <Section title={`Active Mutes (${mutes.length})`} className="mb-[18px]">
    <div class="flex flex-col gap-2.5">
      {#each mutes as rule (rule.id)}
        {@const muteBusy = Boolean(busyMap[`mute:${rule.id}`])}
        {@const target = [
          rule.pattern ? `pattern:${rule.pattern}` : "",
          rule.subject || "",
          rule.actor ? `actor:${rule.actor}` : "",
        ]
          .filter(Boolean)
          .join(" · ")}
        {@const expiryText = rule.until ? `Snoozed until ${relTime(rule.until)}` : "Permanent mute"}
        <article class={cardItemCls}>
          <div class="flex flex-wrap items-baseline justify-between gap-2">
            <div class="inline-flex flex-wrap items-center gap-2 min-w-0">
              <Badge text={rule.until ? "Snooze" : "Muted"} variant="neutral" />
              <strong>{target || rule.id}</strong>
            </div>
            <span class="text-xs text-text-soft">{expiryText}</span>
          </div>
          {#if rule.reason}
            <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap break-words line-clamp-4">
              {rule.reason}
            </div>
          {/if}
          <div class="flex flex-wrap gap-2 mt-0.5">
            <button
              type="button"
              class="btn btn-sm"
              disabled={muteBusy}
              onclick={() => void unmuteRule(rule)}
            >
              Unmute
            </button>
          </div>
        </article>
      {/each}
    </div>
  </Section>
{/if}
