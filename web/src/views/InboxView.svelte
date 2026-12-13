<script module lang="ts">
  let savedInboxTab = "all";
</script>

<script lang="ts">
  import { untrack } from "svelte";
  import InboxApprovalsSection from "../components/inbox/InboxApprovalsSection.svelte";
  import InboxAttentionSection from "../components/inbox/InboxAttentionSection.svelte";
  import InboxDigestSection from "../components/inbox/InboxDigestSection.svelte";
  import InboxQueueSection from "../components/inbox/InboxQueueSection.svelte";
  import InboxTriageSettingsSection from "../components/inbox/InboxTriageSettingsSection.svelte";
  import NotifyJobsSection from "../components/inbox/NotifyJobsSection.svelte";
  import TriageToolbar from "../components/inbox/TriageToolbar.svelte";
  import AlertBanner from "../components/ui/AlertBanner.svelte";
  import EmptyState from "../components/ui/EmptyState.svelte";
  import FilterChips from "../components/ui/FilterChips.svelte";
  import { openAgentInspectModal, openFollowUpModal } from "../lib/agentsModals";
  import {
    api,
    isUserActivelyViewing,
    sendReadReceipt,
    syncWebPresence,
  } from "../lib/api";
  import { getObjectProp, getStringProp, isNumber, type JsonObject } from "../lib/decode";
  import {
    filterAttentionFeed,
    groupAttentionItems,
    INBOX_FILTER_TABS,
    reconcileAttentionFeed,
  } from "../lib/inbox";
  import { appStore } from "../lib/stores/app.svelte";
  import type { AgentSession, AttentionFeed, NavContext } from "../lib/types";

  interface Props {
    ctx?: Partial<NavContext>;
    sub?: string;
    isModal?: boolean;
    initialTab?: string;
    onInspectAgent?: (sid: string, onChanged: () => void) => void;
    onFollowUpAgent?: (ag: AgentSession, onChanged: () => void) => void;
  }

  let {
    ctx,
    sub = "",
    isModal = false,
    initialTab = "",
    onInspectAgent,
    onFollowUpAgent,
  }: Props = $props();

  const initStartTab = untrack(() => initialTab || sub || "");

  let activeTab = $state(
    INBOX_FILTER_TABS.some((t) => t.id === initStartTab) ? initStartTab : savedInboxTab
  );

  savedInboxTab = untrack(() => activeTab);

  let feed = $state<AttentionFeed | null>(null);
  let loadError = $state("");
  let loadSeq = 0;
  let lastInitialProp = initStartTab;
  let digestViewEpoch = $state(0);
  let sessionReadDigestCount = $state(0);
  const decidedApprovalIDs = new Set<string>();

  const grouped = $derived(groupAttentionItems(feed));
  const filtered = $derived(filterAttentionFeed(feed, activeTab));
  const digestCount = $derived(grouped.counts.unread_digest);
  const readDigestCount = $derived(grouped.counts.read_digest);
  const escalatedDigestCount = $derived(grouped.counts.escalated_digest);
  const handledDigestCount = $derived(grouped.counts.handled_digest);
  const noiseDigestCount = $derived(grouped.counts.noise_digest);
  const sessions = $derived([...filtered.waitingAgents, ...filtered.idleAgents]);

  const filterChipItems = $derived(
    INBOX_FILTER_TABS.map((t) => {
      const cnt = tabCount(t.id);

      return { id: t.id, label: t.label, count: cnt > 0 ? cnt : null };
    })
  );

  const hasAny = $derived(
    filtered.approvals.length > 0 ||
      filtered.waitingAgents.length > 0 ||
      filtered.idleAgents.length > 0 ||
      filtered.topics.length > 0 ||
      filtered.digest.length > 0 ||
      sessionReadDigestCount > 0 ||
      (activeTab === "digest" &&
        (readDigestCount > 0 ||
          escalatedDigestCount > 0 ||
          handledDigestCount > 0 ||
          noiseDigestCount > 0)) ||
      ((activeTab === "mutes" || activeTab === "all") && filtered.mutes.length > 0)
  );

  function doNavigate(hash: string) {
    if (ctx?.navigate) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  function selectTab(id: string) {
    if (activeTab !== id) {
      digestViewEpoch += 1;
      sessionReadDigestCount = 0;
    }

    activeTab = id;
    savedInboxTab = id;
  }

  function tabCount(id: string) {
    switch (id) {
      case "all":
        return grouped.counts.total || 0;
      case "digest":
        return digestCount;
      case "sessions":
        return (grouped.counts.waiting_agents || 0) + (grouped.counts.idle_agents || 0);
      case "topics":
        return grouped.counts.topics || 0;
      case "approvals":
        return grouped.counts.approvals || 0;
      case "notify":
        return grouped.notifyJobs.length;
      case "queue":
        return (grouped.counts.queued_inbox || 0) + (grouped.counts.running_inbox || 0);
      case "mutes":
        return grouped.mutes.length;
      default:
        return 0;
    }
  }

  function emitVisibleInboxReceipts() {
    if (!isUserActivelyViewing() || activeTab === "notify" || filtered.approvals.length === 0) {
      return;
    }

    const approvalIDs = filtered.approvals.map((a) => a.id).filter(Boolean);

    if (approvalIDs.length > 0) {
      void sendReadReceipt({ approvalIDs }, appStore.isAdmin);
    }
  }

  function pruneDecidedApprovalCache() {
    while (decidedApprovalIDs.size > 200) {
      const oldest = decidedApprovalIDs.values().next().value;

      if (oldest === undefined) {
        break;
      }

      decidedApprovalIDs.delete(oldest);
    }
  }

  function adjustFeedCounts(counts: AttentionFeed["counts"], nextCount: number, removed: number) {
    if (!counts) {
      return undefined;
    }

    const nextCounts = { ...counts };

    if (isNumber(nextCounts.approvals)) {
      nextCounts.approvals = nextCount;
    }

    if (isNumber(nextCounts.total)) {
      nextCounts.total = Math.max(0, nextCounts.total - removed);
    }

    return nextCounts;
  }

  function filterUndecidedApprovals(sourceFeed: AttentionFeed) {
    if (!Array.isArray(sourceFeed.approvals)) {
      return sourceFeed;
    }

    const nextApprovals = sourceFeed.approvals.filter((a) => a && !decidedApprovalIDs.has(a.id));
    const removed = sourceFeed.approvals.length - nextApprovals.length;

    if (removed <= 0) {
      return sourceFeed;
    }

    return {
      ...sourceFeed,
      approvals: nextApprovals,
      counts: adjustFeedCounts(sourceFeed.counts, nextApprovals.length, removed),
    };
  }

  function dismissApprovalLocally(approvalID: string) {
    const cleanID = String(approvalID || "").trim();

    if (!cleanID) {
      return;
    }

    decidedApprovalIDs.add(cleanID);
    pruneDecidedApprovalCache();

    if (feed && Array.isArray(feed.approvals)) {
      feed = filterUndecidedApprovals(feed);
    }
  }

  async function loadFeed(showErr = true) {
    const seq = ++loadSeq;

    try {
      const nextFeed = await api<AttentionFeed>(
        "GET",
        "/v1/assistant/attention",
        undefined,
        ctx?.signal ? { signal: ctx.signal } : {}
      );

      if (seq !== loadSeq || ctx?.signal?.aborted) {
        return;
      }

      const filteredNext = nextFeed ? filterUndecidedApprovals(nextFeed) : nextFeed;
      feed = reconcileAttentionFeed(feed, filteredNext);
      loadError = "";
    } catch (err) {
      if (
        (err instanceof Error && err.name === "AbortError") ||
        ctx?.signal?.aborted ||
        seq !== loadSeq
      ) {
        return;
      }

      if (showErr) {
        loadError = err instanceof Error ? err.message : String(err);
      }
    }
  }

  async function refreshAfterAction() {
    if (typeof window !== "undefined") {
      window.dispatchEvent(new CustomEvent("fleet-overview-refresh"));
    }

    await loadFeed(false);
  }

  async function refreshQuietly() {
    try {
      await refreshAfterAction();
    } catch {
      return;
    }
  }

  function inspectAgent(sid: string) {
    const onChanged = () => {
      void refreshAfterAction();
    };

    if (onInspectAgent) {
      onInspectAgent(sid, onChanged);

      return;
    }

    void openAgentInspectModal(sid, onChanged);
  }

  function followUpAgent(ag: AgentSession) {
    const onChanged = () => {
      void refreshAfterAction();
    };

    if (onFollowUpAgent) {
      onFollowUpAgent(ag, onChanged);

      return;
    }

    openFollowUpModal(ag, onChanged);
  }

  $effect(() => {
    const nextInitial = initialTab || sub || "";

    if (nextInitial !== lastInitialProp) {
      lastInitialProp = nextInitial;

      if (INBOX_FILTER_TABS.some((t) => t.id === nextInitial)) {
        activeTab = nextInitial;
        savedInboxTab = nextInitial;
      }
    }
  });

  $effect(() => {
    void feed;
    void activeTab;
    emitVisibleInboxReceipts();
  });

  $effect(() => {
    syncWebPresence();
    let refreshTimer: ReturnType<typeof setTimeout> | null = null;
    let pollTimer: ReturnType<typeof setInterval> | null = null;

    const onSSE = (ev: Event) => {
      if (!(ev instanceof CustomEvent)) {
        return;
      }

      // WARNING: fleet-sse dispatches CustomEvent with { type, payload } detail from appStore.dispatchSSE.
      const customEv = ev as CustomEvent<{ type?: string; payload?: JsonObject }>;
      const detail = customEv.detail;
      const t = detail?.type || "";
      const payload = detail?.payload || null;

      if (t === "approval_decided") {
        const aprId = getStringProp(getObjectProp(payload, "data"), "id");

        if (aprId) {
          dismissApprovalLocally(aprId);
        }
      }

      const isReconnect = t === "status" && payload?.status === "live";

      if (
        !(
          isReconnect ||
          [
            "attention_updated",
            "digest_updated",
            "triage_updated",
            "inbox_updated",
            "notify_jobs_updated",
            "session_progress",
            "topics_updated",
            "approval",
            "approval_decided",
            "event_routed",
            "channel_reset",
          ].includes(t)
        )
      ) {
        return;
      }

      if (refreshTimer) {
        clearTimeout(refreshTimer);
      }

      refreshTimer = setTimeout(() => {
        refreshTimer = null;
        void loadFeed(false);
      }, 300);
    };

    const onVisibility = () => {
      if (typeof document !== "undefined" && !document.hidden) {
        void loadFeed(false);
      }
    };

    pollTimer = setInterval(() => {
      if (
        (typeof document !== "undefined" && document.hidden) ||
        (!isModal && appStore.modalOpen) ||
        (typeof navigator !== "undefined" && navigator.onLine === false)
      ) {
        return;
      }

      void loadFeed(false);
    }, 30_000);

    if (typeof window !== "undefined") {
      window.addEventListener("fleet-sse", onSSE);
      window.addEventListener("fleet-user-active", emitVisibleInboxReceipts);
    }

    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", onVisibility);
    }

    const cleanup = () => {
      if (typeof window !== "undefined") {
        window.removeEventListener("fleet-sse", onSSE);
        window.removeEventListener("fleet-user-active", emitVisibleInboxReceipts);
      }

      if (typeof document !== "undefined") {
        document.removeEventListener("visibilitychange", onVisibility);
      }

      if (refreshTimer) {
        clearTimeout(refreshTimer);
        refreshTimer = null;
      }

      if (pollTimer) {
        clearInterval(pollTimer);
        pollTimer = null;
      }
    };

    const sig = ctx?.signal;
    sig?.addEventListener("abort", cleanup, { once: true });
    void loadFeed(true);

    return () => {
      sig?.removeEventListener("abort", cleanup);
      cleanup();
    };
  });
</script>

<div class={isModal ? "px-0.5 py-1" : undefined}>
  <div class="flex flex-col gap-2.5 mb-4">
    <div class="flex flex-wrap items-center justify-between gap-2.5">
      {#if isModal}
        <span class="text-xs text-text-soft">
          Triage approvals, idle sessions, action items, and digest summaries
        </span>
      {:else}
        <h2 class="fn-heading m-0 text-[20px] font-bold">Attention Inbox</h2>
      {/if}
      <div class="flex flex-wrap gap-2">
        <button type="button" class="btn btn-sm" onclick={() => doNavigate("#overview/events")}>
          Event Stream
        </button>
        <button
          type="button"
          class="btn btn-sm"
          onclick={() => {
            digestViewEpoch += 1;
            sessionReadDigestCount = 0;
            void loadFeed(true);
          }}
        >
          Refresh
        </button>
      </div>
    </div>
    <FilterChips
      items={filterChipItems}
      active={activeTab}
      ariaLabel="Inbox filters"
      onSelect={(id) => selectTab(id)}
    />
  </div>

  {#if loadError}
    <AlertBanner variant="danger" role="alert">Unable to load Attention Inbox: {loadError}</AlertBanner>
  {:else if activeTab === "notify"}
    <NotifyJobsSection
      activeJobs={filtered.notifyJobs}
      retiredJobs={filtered.retiredNotifyJobs}
      onChanged={refreshAfterAction}
    />
  {:else if activeTab === "queue"}
    <InboxQueueSection onNavigate={doNavigate} onChanged={refreshAfterAction} />
  {:else if activeTab === "triage"}
    <InboxTriageSettingsSection mutes={grouped.mutes} onChanged={refreshAfterAction} />
  {:else if feed === null}
    <EmptyState description="Loading Attention Inbox…" />
  {:else if !hasAny}
    {#if activeTab === "digest"}
      <TriageToolbar onRefresh={refreshAfterAction} onNavigate={doNavigate} onConfigure={() => selectTab("triage")} />
    {/if}
    <EmptyState>
      {#if activeTab === "mutes"}
        No active snoozes or mutes.
      {:else if activeTab === "digest"}
        Digest clear — no batched background items waiting.
      {:else}
        Inbox clear — no sessions, action items, digest updates, or approvals need your attention.
      {/if}
    </EmptyState>
  {:else}
    <InboxApprovalsSection
      approvals={filtered.approvals}
      {isModal}
      onNavigate={doNavigate}
      onDismissLocally={dismissApprovalLocally}
      onRefreshQuietly={refreshQuietly}
    />
    <InboxAttentionSection
      {sessions}
      topics={filtered.topics}
      onNavigate={doNavigate}
      onInspectAgent={inspectAgent}
      onFollowUpAgent={followUpAgent}
      onRefresh={refreshAfterAction}
    />
    {#key digestViewEpoch}
      <InboxDigestSection
        digest={filtered.digest}
        unreadCount={digestCount}
        readCount={readDigestCount}
        escalatedCount={escalatedDigestCount}
        handledCount={handledDigestCount}
        noiseCount={noiseDigestCount}
        showReadLedger={activeTab === "digest"}
        mutes={filtered.mutes}
        showMutes={activeTab === "mutes" || activeTab === "all"}
        onNavigate={doNavigate}
        onRefresh={refreshAfterAction}
        onConfigureTriage={() => selectTab("triage")}
        onReceiptsSent={refreshQuietly}
        onSessionReadCountChange={(count) => {
          sessionReadDigestCount = count;
        }}
      />
    {/key}
  {/if}
</div>
