<script module lang="ts">
  import type { InboxTypeFilter, InboxViewMode } from "../lib/inbox";

  let savedView: InboxViewMode = "stream";
  let savedTypeFilter: InboxTypeFilter = "all";
</script>

<script lang="ts">
  import { untrack } from "svelte";
  import InboxQueueSection from "../components/inbox/InboxQueueSection.svelte";
  import InboxStreamSection from "../components/inbox/InboxStreamSection.svelte";
  import InboxTriageSettingsSection from "../components/inbox/InboxTriageSettingsSection.svelte";
  import ActionSplitButton, { type ActionSplitItem } from "../components/ui/ActionSplitButton.svelte";
  import AlertBanner from "../components/ui/AlertBanner.svelte";
  import EmptyState from "../components/ui/EmptyState.svelte";
  import SubTabs from "../components/ui/SubTabs.svelte";
  import { openAgentInspectModal, openFollowUpModal } from "../lib/agentsModals";
  import {
    api,
    isUserActivelyViewing,
    sendReadReceipt,
    syncWebPresence,
  } from "../lib/api";
  import { getObjectProp, getStringProp, type JsonObject, readErrorMessage } from "../lib/decode";
  import {
    filterUndecidedApprovals,
    groupAttentionItems,
    INBOX_VIEW_TABS,
    type InboxTriageSectionId,
    parseInboxRouteTarget,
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
  const initialRoute = parseInboxRouteTarget(initStartTab);

  let activeView = $state<InboxViewMode>(initStartTab ? initialRoute.view : savedView);
  let typeFilter = $state<InboxTypeFilter>(initStartTab ? initialRoute.typeFilter : savedTypeFilter);
  let triageOpen = $state(initialRoute.triageOpen);
  let triageSection = $state<InboxTriageSectionId>(initialRoute.triageSection);

  savedView = untrack(() => activeView);

  savedTypeFilter = untrack(() => typeFilter);

  let feed = $state<AttentionFeed | null>(null);
  let loadError = $state("");
  let loadSeq = 0;
  let lastInitialProp = initStartTab;
  let digestViewEpoch = $state(0);
  let runningTriageSweep = $state(false);
  const decidedApprovalIDs = new Set<string>();

  const grouped = $derived(groupAttentionItems(feed));

  const sessions = $derived([...grouped.waitingAgents, ...grouped.idleAgents]);
  const unreadDigestCount = $derived(grouped.counts.unread_digest);
  const escalatedDigestCount = $derived(grouped.counts.escalated_digest);
  const handledDigestCount = $derived(grouped.counts.handled_digest);
  const noiseDigestCount = $derived(grouped.counts.noise_digest);

  const queueCount = $derived(
    (grouped.counts.queued_inbox || 0) + (grouped.counts.running_inbox || 0)
  );

  const streamAttentionCount = $derived(Math.max(0, grouped.counts.total || 0));

  const viewTabs = $derived(
    INBOX_VIEW_TABS.map((t) => ({
      id: t.id,
      label: t.label,
      count:
        t.id === "stream"
          ? streamAttentionCount > 0
            ? streamAttentionCount
            : null
          : queueCount > 0
            ? queueCount
            : null,
    }))
  );

  const triageMenuItems = $derived<ActionSplitItem[]>([
    {
      id: "run-sweep",
      label: runningTriageSweep ? "Running sweep…" : "Run Triage sweep now",
      description: "Batch-review unread digest items now",
      disabled: runningTriageSweep,
      onSelect: () => runTriageSweepNow(),
    },
    {
      id: "cadence",
      label: "Cadence & Rules",
      description: "Sweep schedule, budgets, and ingress rules",
      onSelect: () => openTriageSection("cadence"),
    },
    {
      id: "notify",
      label:
        grouped.notifyJobs.length > 0
          ? `Notify Jobs (${grouped.notifyJobs.length})`
          : "Notify Jobs",
      description: "Sacred event notifications",
      onSelect: () => openTriageSection("notify"),
    },
    {
      id: "prefs",
      label:
        grouped.mutes.length > 0
          ? `Preferences & Mutes (${grouped.mutes.length})`
          : "Preferences & Mutes",
      description: "STREAM_PREFS.md and active mute rules",
      onSelect: () => openTriageSection("prefs"),
    },
  ]);

  function doNavigate(hash: string) {
    if (ctx?.navigate) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  function selectView(next: InboxViewMode) {
    if (activeView !== next) {
      digestViewEpoch += 1;
    }

    activeView = next;
    savedView = next;
  }

  function setTypeFilter(next: InboxTypeFilter) {
    typeFilter = next;
    savedTypeFilter = next;
  }

  function openTriageSection(section: InboxTriageSectionId) {
    triageSection = section;
    triageOpen = true;
  }

  function emitVisibleInboxReceipts() {
    if (
      !isUserActivelyViewing() ||
      triageOpen ||
      activeView !== "stream" ||
      grouped.approvals.length === 0
    ) {
      return;
    }

    const approvalIDs = grouped.approvals.map((a) => a.id).filter(Boolean);

    if (approvalIDs.length > 0) {
      void sendReadReceipt({ approvalIDs }, appStore.isAdmin);
    }
  }

  function dismissApprovalLocally(approvalID: string) {
    const cleanID = String(approvalID || "").trim();

    if (!cleanID) {
      return;
    }

    decidedApprovalIDs.add(cleanID);

    while (decidedApprovalIDs.size > 200) {
      const oldest = decidedApprovalIDs.values().next().value;

      if (oldest === undefined) {
        break;
      }

      decidedApprovalIDs.delete(oldest);
    }

    if (feed && Array.isArray(feed.approvals)) {
      feed = filterUndecidedApprovals(feed, decidedApprovalIDs);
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

      const filteredNext = nextFeed
        ? filterUndecidedApprovals(nextFeed, decidedApprovalIDs)
        : nextFeed;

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

  async function runTriageSweepNow() {
    if (runningTriageSweep) {
      return;
    }

    runningTriageSweep = true;

    try {
      await api("POST", "/v1/assistant/triage/run", { mode: "sweep" });
      appStore.toast("Triage sweep completed", "ok");
      await refreshAfterAction();
    } catch (err) {
      appStore.toast(readErrorMessage(err), "error");
    } finally {
      runningTriageSweep = false;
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
      const route = parseInboxRouteTarget(nextInitial);
      activeView = route.view;
      typeFilter = route.typeFilter;
      triageOpen = route.triageOpen;
      triageSection = route.triageSection;
      savedView = route.view;
      savedTypeFilter = route.typeFilter;
    }
  });

  $effect(() => {
    void feed;
    void activeView;
    void triageOpen;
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

{#snippet slidersIcon()}
  <svg
    width="13"
    height="13"
    viewBox="0 0 16 16"
    fill="none"
    stroke="currentColor"
    stroke-width="1.5"
    stroke-linecap="round"
    aria-hidden="true"
  >
    <path d="M2.5 4h11M2.5 8h11M2.5 12h11" />
    <circle cx="6" cy="4" r="1.5" fill="currentColor" />
    <circle cx="11" cy="8" r="1.5" fill="currentColor" />
    <circle cx="5" cy="12" r="1.5" fill="currentColor" />
  </svg>
{/snippet}

<div class={isModal ? "px-0.5 py-1" : undefined}>
  <div class="flex flex-col gap-2.5 mb-3.5">
    <div class="flex flex-wrap items-center justify-between gap-2.5">
      {#if isModal}
        <span class="text-xs text-text-soft">
          Triage approvals, idle sessions, action items, and digest summaries
        </span>
      {:else}
        <h2 class="fn-heading m-0 text-[20px] font-bold">Attention Inbox</h2>
      {/if}
      <div class="flex flex-wrap items-center gap-2">
        <button type="button" class="btn btn-sm" onclick={() => doNavigate("#overview/events")}>
          Event Stream
        </button>
        <ActionSplitButton
          label="Triage"
          title="Open Triage settings or run a sweep"
          align="right"
          active={triageOpen}
          icon={slidersIcon}
          items={triageMenuItems}
          onPrimary={() => {
            triageOpen = !triageOpen;
          }}
        />
        <button
          type="button"
          class="btn btn-sm"
          onclick={() => {
            digestViewEpoch += 1;
            void loadFeed(true);
          }}
        >
          Refresh
        </button>
      </div>
    </div>

    {#if !triageOpen}
      <SubTabs
        tabs={viewTabs}
        active={activeView}
        ariaLabel="Inbox views"
        onSelect={(id) => selectView(id)}
      />
    {/if}
  </div>

  {#if loadError}
    <AlertBanner variant="danger" role="alert">Unable to load Attention Inbox: {loadError}</AlertBanner>
  {:else if triageOpen}
    <InboxTriageSettingsSection
      initialSection={triageSection}
      activeNotifyJobs={grouped.notifyJobs}
      retiredNotifyJobs={grouped.retiredNotifyJobs}
      mutes={grouped.mutes}
      onNavigate={doNavigate}
      onChanged={refreshAfterAction}
      onBackToInbox={() => {
        triageOpen = false;
      }}
    />
  {:else if activeView === "queue"}
    <InboxQueueSection onNavigate={doNavigate} onChanged={refreshAfterAction} />
  {:else if feed === null}
    <EmptyState description="Loading Attention Inbox…" />
  {:else}
    <InboxStreamSection
      approvals={grouped.approvals}
      {sessions}
      topics={grouped.topics}
      digest={grouped.digest}
      {unreadDigestCount}
      {escalatedDigestCount}
      {handledDigestCount}
      {noiseDigestCount}
      {typeFilter}
      onTypeFilterChange={setTypeFilter}
      {isModal}
      onNavigate={doNavigate}
      onInspectAgent={inspectAgent}
      onFollowUpAgent={followUpAgent}
      onDismissApprovalLocally={dismissApprovalLocally}
      onRefreshQuietly={refreshQuietly}
      onRefresh={refreshAfterAction}
      onReceiptsSent={refreshQuietly}
      refreshEpoch={digestViewEpoch}
    />
  {/if}
</div>
