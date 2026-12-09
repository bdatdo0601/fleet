<script module lang="ts">
  let savedInboxTab = "all";
</script>

<script lang="ts">
  import { tick, untrack } from "svelte";
  import Badge from "../components/Badge.svelte";
  import NotifyJobsSection from "../components/inbox/NotifyJobsSection.svelte";
  import Section from "../components/Section.svelte";
  import { parseQuestionOptions } from "../lib/agents";
  import { openAgentInspectModal, openFollowUpModal } from "../lib/agentsModals";
  import {
    ApiError,
    api,
    formatDuration,
    isUserActivelyViewing,
    relTime,
    sendReadReceipt,
    syncWebPresence,
  } from "../lib/api";
  import { parseHostExecApprovalDetails } from "../lib/chat/messages";
  import { resolveTopicTone } from "../lib/chat/topics";
  import { getObjectProp, getStringProp, isNumber, type JsonObject } from "../lib/decode";
  import {
    buildApprovalCardActions,
    canRemoteApproveAgent,
    filterAttentionFeed,
    formatAttentionStateBadge,
    formatSessionLatestText,
    groupAttentionItems,
    INBOX_FILTER_TABS,
    sourceBadgeVariant,
  } from "../lib/inbox";
  import { appStore } from "../lib/stores/app.svelte";
  import type {
    AgentSession,
    ApprovalRecord,
    AttentionFeed,
    ChatTopic,
    DigestItem,
    MuteRule,
    NavContext,
  } from "../lib/types";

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
    INBOX_FILTER_TABS.some((t) => t.id === initStartTab) ? initStartTab : savedInboxTab,
  );

  savedInboxTab = untrack(() => activeTab);

  let feed = $state<AttentionFeed | null>(null);
  let loadError = $state("");
  let busyMap = $state<Record<string, boolean>>({});
  let escalateOpen = $state<Record<string, boolean>>({});
  let escalateChannel = $state<Record<string, string>>({});
  let escalateNote = $state<Record<string, string>>({});

  let loadSeq = 0;
  let lastInitialProp = initStartTab;
  const decidedApprovalIDs = new Set<string>();
  const noteInputEls = new Map<string, HTMLTextAreaElement>();

  const grouped = $derived(groupAttentionItems(feed));
  const filtered = $derived(filterAttentionFeed(feed, activeTab));
  const digestCount = $derived(grouped.counts.unread_digest);
  const sessions = $derived([...filtered.waitingAgents, ...filtered.idleAgents]);

  const hasAny = $derived(
    filtered.approvals.length > 0 ||
      filtered.waitingAgents.length > 0 ||
      filtered.idleAgents.length > 0 ||
      filtered.topics.length > 0 ||
      filtered.digest.length > 0 ||
      ((activeTab === "mutes" || activeTab === "all") && filtered.mutes.length > 0),
  );

  function setBusy(key: string, on: boolean) {
    const next = { ...busyMap };

    if (on) {
      next[key] = true;
    } else {
      delete next[key];
    }

    busyMap = next;
  }

  function doNavigate(hash: string) {
    if (ctx?.navigate) {
      ctx.navigate(hash);
    } else {
      appStore.navigate(hash);
    }
  }

  function selectTab(id: string) {
    activeTab = id;
    savedInboxTab = id;
  }

  function tabCount(id: string) {
    switch (id) {
      case "all":
        return (grouped.counts.total || 0) + digestCount;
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

  function adjustFeedCounts(
    counts: AttentionFeed["counts"],
    nextCount: number,
    removed: number,
  ) {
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
        ctx?.signal ? { signal: ctx.signal } : {},
      );

      if (seq !== loadSeq || ctx?.signal?.aborted) {
        return;
      }

      feed = nextFeed ? filterUndecidedApprovals(nextFeed) : nextFeed;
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

  function inspectAgent(sid: string) {
    const onChanged = () => {
      void refreshAfterAction();
    };

    if (onInspectAgent) {
      onInspectAgent(sid, onChanged);

      return;
    }

    openAgentInspectModal(sid, onChanged);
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

  async function refreshQuietly() {
    try {
      await refreshAfterAction();
    } catch {
      return;
    }
  }

  async function decideApproval(apr: ApprovalRecord, decision: "approve" | "deny", scope = "") {
    const key = `apr:${apr.id}`;

    if (busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      await api("POST", `/v1/assistant/approvals/${encodeURIComponent(apr.id)}/decide`, {
        decision,
        scope,
      });
      appStore.toast(decision === "approve" ? "Approved" : "Denied", decision === "approve" ? "ok" : "info");
      dismissApprovalLocally(apr.id);
      await refreshQuietly();
    } catch (err) {
      const apiErr = err instanceof ApiError ? err : null;

      if (apiErr && apiErr.status === 409) {
        appStore.toast("Approval already decided", "info");
        dismissApprovalLocally(apr.id);
        await refreshQuietly();

        return;
      }

      appStore.toast(err instanceof Error ? err.message : "Failed to decide approval", "error");
    } finally {
      setBusy(key, false);
    }
  }

  function formatHostDetailLine(apr: ApprovalRecord) {
    if (apr.tool_name !== "host_exec") {
      return "";
    }

    const hostInfo = parseHostExecApprovalDetails(apr.args_json);

    if (!hostInfo) {
      return "";
    }

    return [
      hostInfo.tier,
      hostInfo.writable ? "writable" : "read-only",
      hostInfo.loc,
      hostInfo.purpose ? `Purpose: ${hostInfo.purpose}` : "",
      hostInfo.jevLabel ? `jev: ${hostInfo.jevLabel}` : "",
      hostInfo.cmd ? `$ ${hostInfo.cmd}` : "",
    ]
      .filter(Boolean)
      .join(" · ");
  }

  async function ackSession(ag: AgentSession) {
    const key = `ag:${ag.session_id}`;

    if (busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      await api("POST", `/v1/assistant/attention/sessions/${encodeURIComponent(ag.session_id)}/ack`, {
        state_changed_at: ag.state_changed_at || ag.updated_at || "",
      });
      await refreshAfterAction();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to acknowledge session", "error");
    } finally {
      setBusy(key, false);
    }
  }

  async function askAssistant(ag: AgentSession) {
    const key = `ag:${ag.session_id}`;

    if (busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      const res = await api<{ channel_id?: string; topic_id?: string }>(
        "POST",
        `/v1/assistant/attention/sessions/${encodeURIComponent(ag.session_id)}/investigate`,
      );

      const targetCh = res?.channel_id || "general";
      appStore.toast(`Queued inspection in #${targetCh}`, "ok");

      if (res?.topic_id) {
        doNavigate(`#chat/${encodeURIComponent(targetCh)}?topic=${encodeURIComponent(res.topic_id)}`);
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to start investigation", "error");
    } finally {
      setBusy(key, false);
    }
  }

  async function respondSession(
    ag: AgentSession,
    payload: { decision: "approve" | "deny" | "answer"; option_index?: number; answer?: string },
  ) {
    const key = `ag:${ag.session_id}`;

    if (busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      const res = await api<{ decision: string; via: string }>(
        "POST",
        `/v1/sessions/${encodeURIComponent(ag.session_id)}/respond`,
        {
          action_id: ag.pending_action?.action_id || "",
          ...payload,
        },
      );

      appStore.toast(`Sent ${res.decision} via ${res.via}`, "ok");
      await refreshAfterAction();
    } catch (err) {
      const apiErr = err instanceof ApiError ? err : null;
      const code = getStringProp(apiErr?.data, "error");

      if (code === "action_already_resolved" || apiErr?.status === 409) {
        appStore.toast("Already resolved locally", "info");
        await refreshAfterAction();

        return;
      }

      appStore.toast(err instanceof Error ? err.message : "Failed to respond to session", "error");
    } finally {
      setBusy(key, false);
    }
  }

  async function actTopic(top: ChatTopic, action: string, hours = 0) {
    const topicId = top.topic_id || top.id || "";
    const key = `top:${topicId}`;

    if (!topicId || busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      await api("POST", `/v1/assistant/attention/topics/${encodeURIComponent(topicId)}/action`, {
        action,
        hours,
      });
      await refreshAfterAction();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Topic action failed", "error");
    } finally {
      setBusy(key, false);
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
      await refreshAfterAction();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to remove mute", "error");
    } finally {
      setBusy(key, false);
    }
  }

  function getEscalateChannel(item: DigestItem) {
    return escalateChannel[item.id] ?? (item.target_channel === "work" ? "work" : "general");
  }

  function toggleEscalate(item: DigestItem) {
    const nextOpen = !escalateOpen[item.id];
    escalateOpen = { ...escalateOpen, [item.id]: nextOpen };

    if (nextOpen) {
      if (!(item.id in escalateChannel)) {
        escalateChannel = {
          ...escalateChannel,
          [item.id]: item.target_channel === "work" ? "work" : "general",
        };
      }

      void tick().then(() => {
        noteInputEls.get(item.id)?.focus();
      });
    }
  }

  async function escalateDigest(item: DigestItem) {
    const key = `dig:${item.id}`;

    if (busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      const ch = getEscalateChannel(item) || "general";
      const note = (escalateNote[item.id] || "").trim();

      const res = await api<{ channel_id?: string; topic_id?: string }>(
        "POST",
        `/v1/assistant/digest/${encodeURIComponent(item.id)}/escalate`,
        { channel_id: ch, note },
      );

      appStore.toast(`Escalated to #${res?.channel_id || ch}`, "ok");
      await refreshAfterAction();

      if (res?.topic_id) {
        doNavigate(`#chat/${encodeURIComponent(res.channel_id || ch)}?topic=${encodeURIComponent(res.topic_id)}`);
      }
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to escalate digest item", "error");
    } finally {
      setBusy(key, false);
    }
  }

  async function dismissDigest(item: DigestItem) {
    const key = `dig:${item.id}`;

    if (busyMap[key]) {
      return;
    }

    setBusy(key, true);

    try {
      await api("POST", `/v1/assistant/digest/${encodeURIComponent(item.id)}/dismiss`);
      appStore.toast("Dismissed digest item", "ok");
      await refreshAfterAction();
    } catch (err) {
      appStore.toast(err instanceof Error ? err.message : "Failed to dismiss digest item", "error");
    } finally {
      setBusy(key, false);
    }
  }

  function trackNoteEl(node: HTMLTextAreaElement, id: string) {
    noteInputEls.set(id, node);

    return {
      destroy() {
        noteInputEls.delete(id);
      },
    };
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
        const dataObj = getObjectProp(payload, "data");
        const aprId = getStringProp(dataObj, "id");

        if (aprId) {
          dismissApprovalLocally(aprId);
        }
      }

      const isReconnect = t === "status" && payload?.status === "live";

      if (
        !(isReconnect ||
        [
          "attention_updated",
          "digest_updated",
          "notify_jobs_updated",
          "session_progress",
          "topics_updated",
          "approval",
          "approval_decided",
          "event_routed",
          "channel_reset",
        ].includes(t))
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

    if (sig) {
      sig.addEventListener("abort", cleanup, { once: true });
    }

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
        <span class="text-xs text-text-soft">Triage approvals, idle sessions, action items, and digest summaries</span>
      {:else}
        <h2 class="m-0 text-[20px] font-bold tracking-[-0.02em]">Attention Inbox</h2>
      {/if}
      <div class="flex flex-wrap gap-2">
        <button type="button" class="btn btn-sm" onclick={() => doNavigate("#chat/events")}>
          Audit Log (#events)
        </button>
        <button type="button" class="btn btn-sm" onclick={() => void loadFeed(true)}>
          Refresh
        </button>
      </div>
    </div>
    <div class="flex flex-wrap gap-2">
      {#each INBOX_FILTER_TABS as t (t.id)}
        {@const cnt = tabCount(t.id)}
        <button
          type="button"
          class={`inline-flex items-center gap-1.5 px-3 py-[5px] rounded-full border text-xs font-medium cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-150 ${
            activeTab === t.id
              ? "bg-accent border-accent text-accent-fg shadow-btn"
              : "border-border-subtle bg-surface text-text-muted hover:bg-surface-alt hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))] hover:text-text"
          }`}
          onclick={() => selectTab(t.id)}
        >
          <span>{t.label}</span>
          {#if cnt > 0}
            <span class="text-[11px] font-semibold opacity-80">{cnt}</span>
          {/if}
        </button>
      {/each}
    </div>
  </div>

  {#if loadError}
    <div
      class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-3.5 py-2.5 rounded-[10px] border border-current/24 text-[13px] bg-danger-bg text-danger-text"
    >
      Unable to load Attention Inbox: {loadError}
    </div>
  {:else if activeTab === "notify"}
    <NotifyJobsSection
      activeJobs={filtered.notifyJobs}
      retiredJobs={filtered.retiredNotifyJobs}
      onChanged={refreshAfterAction}
    />
  {:else if feed === null}
    <div
      class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]"
    >
      Loading Attention Inbox…
    </div>
  {:else if !hasAny}
    <div
      class="px-[18px] py-7 text-center text-text-soft bg-[color-mix(in_srgb,var(--surface-alt)_65%,var(--surface))] border border-dashed border-border rounded-[12px]"
    >
      {#if activeTab === "mutes"}
        No active snoozes or mutes.
      {:else if activeTab === "digest"}
        Digest clear — no batched background items waiting.
      {:else}
        Inbox clear — no sessions, action items, digest updates, or approvals need your attention.
      {/if}
    </div>
  {:else}
    {#if filtered.approvals.length > 0}
      <Section title={`Approvals (${filtered.approvals.length})`} className="mb-[18px]">
        <div class="flex flex-col gap-2.5">
          {#each filtered.approvals as apr (apr.id)}
            {@const hostDetail = formatHostDetailLine(apr)}
            {@const aprBusy = Boolean(busyMap[`apr:${apr.id}`])}
            {@const chatHref = `#chat/${encodeURIComponent(apr.channel_id || "general")}${apr.topic_id ? `?topic=${encodeURIComponent(apr.topic_id)}` : ""}`}
            <article
              class="flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card min-w-0 border-l-[3.5px] border-l-warn"
            >
              <div class="flex flex-wrap items-baseline justify-between gap-2">
                <div class="inline-flex flex-wrap items-center gap-2 min-w-0">
                  <Badge text="Approval" variant="danger" />
                  <strong>{apr.tool_name || "Tool Approval"}</strong>
                </div>
                <span class="text-xs text-text-soft">#{apr.channel_id || "general"} · {relTime(apr.created_at)}</span>
              </div>
              {#if apr.summary}
                <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap break-words line-clamp-4">
                  {apr.summary}
                </div>
              {/if}
              {#if hostDetail}
                <div class="text-xs text-text-soft">{hostDetail}</div>
              {/if}
              <div class="flex flex-wrap gap-2 mt-0.5">
                {#each buildApprovalCardActions(apr) as act (`${act.decision}:${act.scope}:${act.label}`)}
                  <button
                    type="button"
                    class={act.className}
                    disabled={aprBusy}
                    onclick={() => void decideApproval(apr, act.decision, act.scope)}
                  >
                    {act.label}
                  </button>
                {/each}
                <a
                  href={chatHref}
                  class="btn btn-sm"
                  onclick={(e) => {
                    if (isModal) {
                      e.preventDefault();
                      doNavigate(chatHref);
                    }
                  }}
                >
                  Open Chat
                </a>
              </div>
            </article>
          {/each}
        </div>
      </Section>
    {/if}

    {#if sessions.length > 0}
      <Section title={`Live Sessions (${sessions.length})`} className="mb-[18px]">
        <div class="flex flex-col gap-2.5">
          {#each sessions as ag (ag.session_id)}
            {@const isWaiting = ag.state === "waiting_permission" || ag.state === "waiting_question"}
            {@const stBadge = formatAttentionStateBadge(ag.state)}
            {@const latestText = formatSessionLatestText(ag)}
            {@const repoLabel = ag.repo ? `${ag.repo}${ag.branch ? `@${ag.branch}` : ""}` : ""}
            {@const ageSecs = isWaiting && typeof ag.waiting_seconds === "number" ? ag.waiting_seconds : ag.state_age_seconds}
            {@const metaParts = [
              `${ag.harness || "agent"} · ${ag.device || "unknown"}`,
              repoLabel,
              ag.git_diff_stat || "",
              typeof ageSecs === "number" && ageSecs > 0 ? formatDuration(ageSecs) : relTime(ag.updated_at),
            ].filter(Boolean)}
            {@const remoteApproveOK = isWaiting && canRemoteApproveAgent(ag)}
            {@const questionOptions = isWaiting && ag.state === "waiting_question" ? parseQuestionOptions(ag.pending_action?.options) : []}
            {@const capsObj = (ag.effective_capabilities || ag.capabilities || {}) as { remote_ui?: string }}
            {@const uiHint = (capsObj.remote_ui || "provider app").replace(/_/g, " ")}
            {@const agBusy = Boolean(busyMap[`ag:${ag.session_id}`])}

            <article
              class={`flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card min-w-0 border-l-[3.5px] ${
                isWaiting ? "border-l-warn" : "border-l-secondary"
              }`}
            >
              <div class="flex flex-wrap items-baseline justify-between gap-2">
                <div class="inline-flex flex-wrap items-center gap-2 min-w-0">
                  <Badge text={stBadge.label} variant={stBadge.variant} />
                  <strong>{ag.name || ag.title || ag.session_id}</strong>
                </div>
                <span class="text-xs text-text-soft">{metaParts.join(" · ")}</span>
              </div>
              {#if latestText}
                <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap break-words line-clamp-4">
                  {latestText}
                </div>
              {/if}
              <div class="flex flex-wrap gap-2 mt-0.5">
                {#if remoteApproveOK && ag.state === "waiting_permission"}
                  <button
                    type="button"
                    class="btn btn-sm btn-primary"
                    disabled={agBusy}
                    onclick={() => void respondSession(ag, { decision: "approve" })}
                  >
                    Approve
                  </button>
                  <button
                    type="button"
                    class="btn btn-sm btn-danger"
                    disabled={agBusy}
                    onclick={() => void respondSession(ag, { decision: "deny" })}
                  >
                    Deny
                  </button>
                {:else if remoteApproveOK && ag.state === "waiting_question" && questionOptions.length > 0}
                  {#each questionOptions as opt, idx (`${idx}:${opt}`)}
                    <button
                      type="button"
                      class="btn btn-sm btn-primary"
                      disabled={agBusy}
                      onclick={() => void respondSession(ag, { decision: "answer", option_index: idx + 1, answer: opt })}
                    >
                      {opt}
                    </button>
                  {/each}
                  <button
                    type="button"
                    class="btn btn-sm"
                    disabled={agBusy}
                    onclick={() => inspectAgent(ag.session_id)}
                  >
                    Other…
                  </button>
                {:else if remoteApproveOK && ag.state === "waiting_question"}
                  <button
                    type="button"
                    class="btn btn-sm btn-primary"
                    disabled={agBusy}
                    onclick={() => inspectAgent(ag.session_id)}
                  >
                    Answer
                  </button>
                {:else if isWaiting && !remoteApproveOK}
                  <Badge text={`Approve in ${uiHint}`} variant="neutral" />
                {/if}

                {#if !isWaiting}
                  <button
                    type="button"
                    class="btn btn-sm btn-primary"
                    disabled={agBusy}
                    onclick={() => followUpAgent(ag)}
                  >
                    Reply
                  </button>
                {/if}

                <button
                  type="button"
                  class={isWaiting && !remoteApproveOK ? "btn btn-sm btn-primary" : "btn btn-sm"}
                  disabled={agBusy}
                  onclick={() => inspectAgent(ag.session_id)}
                >
                  Inspect
                </button>
                <button
                  type="button"
                  class="btn btn-sm"
                  disabled={agBusy}
                  onclick={() => void askAssistant(ag)}
                >
                  Ask Assistant
                </button>
                <button
                  type="button"
                  class="btn btn-sm"
                  disabled={agBusy}
                  onclick={() => void ackSession(ag)}
                >
                  Done
                </button>
              </div>
            </article>
          {/each}
        </div>
      </Section>
    {/if}

    {#if filtered.topics.length > 0}
      <Section title={`Action Items (${filtered.topics.length})`} className="mb-[18px]">
        <div class="flex flex-col gap-2.5">
          {#each filtered.topics as top (top.topic_id || top.id || top.slug || top.title)}
            {@const topicId = top.topic_id || top.id || ""}
            {@const tone = resolveTopicTone(topicId)}
            {@const topBusy = Boolean(busyMap[`top:${topicId}`])}
            {@const chatHash = `#chat/${encodeURIComponent(top.channel_id || "general")}?topic=${encodeURIComponent(topicId)}`}
            <article
              class="flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card min-w-0 data-[topic-tone]:border-l-[3.5px] data-[topic-tone]:border-l-topic-accent"
              data-topic-tone={tone >= 0 ? String(tone) : undefined}
            >
              <div class="flex flex-wrap items-baseline justify-between gap-2">
                <div class="inline-flex flex-wrap items-center gap-2 min-w-0">
                  <Badge text={top.source || "ops"} variant={sourceBadgeVariant(top.source)} />
                  <strong>{top.title || top.slug || topicId}</strong>
                </div>
                <span class="text-xs text-text-soft">#{top.channel_id} · {relTime(top.updated_at)}</span>
              </div>
              {#if top.summary}
                <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap break-words line-clamp-4">
                  {top.summary}
                </div>
              {/if}
              <div class="flex flex-wrap gap-2 mt-0.5">
                <button type="button" class="btn btn-sm btn-primary" onclick={() => doNavigate(chatHash)}>
                  Open
                </button>
                <button
                  type="button"
                  class="btn btn-sm"
                  disabled={topBusy}
                  onclick={() => void actTopic(top, "done")}
                >
                  Done
                </button>
                {#if top.can_mute}
                  <button
                    type="button"
                    class="btn btn-sm"
                    disabled={topBusy}
                    onclick={() => void actTopic(top, "snooze", 4)}
                  >
                    Snooze 4h
                  </button>
                  <button
                    type="button"
                    class="btn btn-sm"
                    disabled={topBusy}
                    onclick={() => void actTopic(top, "mute")}
                  >
                    {top.mute_label || "Mute"}
                  </button>
                {/if}
              </div>
            </article>
          {/each}
        </div>
      </Section>
    {/if}

    {#if filtered.digest.length > 0}
      <Section title={`Digest (${filtered.digest.length})`} className="mb-[18px]">
        <div class="flex flex-col gap-2.5">
          {#each filtered.digest as item (item.id)}
            {@const digBusy = Boolean(busyMap[`dig:${item.id}`])}
            {@const isEscOpen = Boolean(escalateOpen[item.id])}
            {@const metaParts = [item.source || "", relTime(item.updated_at || item.created_at)].filter(Boolean)}
            <article
              class="flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card min-w-0"
            >
              <div class="flex flex-wrap items-baseline justify-between gap-2">
                <div class="inline-flex flex-wrap items-center gap-2 min-w-0">
                  <Badge
                    text={item.category || item.source || "digest"}
                    variant={sourceBadgeVariant(item.source || item.category)}
                  />
                  {#if (item.event_count || 0) > 1}
                    <Badge text={`${item.event_count} events`} variant="neutral" />
                  {/if}
                  <strong>{item.title || item.id}</strong>
                </div>
                <span class="text-xs text-text-soft">{metaParts.join(" · ")}</span>
              </div>
              {#if item.summary}
                <div class="text-[13px] leading-[1.45] text-text-muted whitespace-pre-wrap break-words line-clamp-4">
                  {item.summary}
                </div>
              {/if}
              {#if Array.isArray(item.bullets) && item.bullets.length > 0}
                <ul class="mt-1.5 mr-0 mb-2 ml-[18px] p-0 list-disc text-[13px] text-text-muted [&_li]:mb-[3px]">
                  {#each item.bullets as bullet, idx (`${idx}:${String(bullet)}`)}
                    <li>{String(bullet)}</li>
                  {/each}
                </ul>
              {/if}
              <div class="flex flex-wrap gap-2 mt-0.5">
                <button
                  type="button"
                  class="btn btn-sm btn-primary"
                  disabled={digBusy}
                  onclick={() => toggleEscalate(item)}
                >
                  Escalate
                </button>
                <button
                  type="button"
                  class="btn btn-sm"
                  disabled={digBusy}
                  onclick={() => void dismissDigest(item)}
                >
                  Dismiss
                </button>
              </div>
              <div
                class={`${isEscOpen ? "" : "hidden "}mt-2.5 px-3 py-2.5 border border-border-subtle rounded-[10px] bg-surface-alt flex flex-col gap-2`}
              >
                <div class="flex items-center gap-2 flex-wrap">
                  <span class="text-xs text-text-soft">Escalate to:</span>
                  <select
                    class="px-2 py-1 text-xs"
                    aria-label="Target channel"
                    value={getEscalateChannel(item)}
                    onchange={(e) => {
                      escalateChannel = { ...escalateChannel, [item.id]: e.currentTarget.value };
                    }}
                  >
                    <option value="general">#general</option>
                    <option value="work">#work</option>
                  </select>
                </div>
                <textarea
                  use:trackNoteEl={item.id}
                  class="w-full resize-y min-h-[54px]"
                  placeholder="Optional prompt/instructions (e.g., focus only on one item or ask assistant to investigate)..."
                  value={escalateNote[item.id] ?? ""}
                  oninput={(e) => {
                    escalateNote = { ...escalateNote, [item.id]: e.currentTarget.value };
                  }}
                ></textarea>
                <div class="flex items-center gap-2 flex-wrap">
                  <button
                    type="button"
                    class="btn btn-sm btn-primary"
                    disabled={digBusy}
                    onclick={() => void escalateDigest(item)}
                  >
                    Send to Assistant
                  </button>
                  <button
                    type="button"
                    class="btn btn-sm"
                    disabled={digBusy}
                    onclick={() => {
                      escalateOpen = { ...escalateOpen, [item.id]: false };
                    }}
                  >
                    Cancel
                  </button>
                </div>
              </div>
            </article>
          {/each}
        </div>
      </Section>
    {/if}

    {#if filtered.mutes.length > 0 && (activeTab === "mutes" || activeTab === "all")}
      <Section title={`Active Mutes (${filtered.mutes.length})`} className="mb-[18px]">
        <div class="flex flex-col gap-2.5">
          {#each filtered.mutes as rule (rule.id)}
            {@const muteBusy = Boolean(busyMap[`mute:${rule.id}`])}
            {@const target = [
              rule.pattern ? `pattern:${rule.pattern}` : "",
              rule.subject || "",
              rule.actor ? `actor:${rule.actor}` : "",
            ]
              .filter(Boolean)
              .join(" · ")}
            {@const expiryText = rule.until ? `Snoozed until ${relTime(rule.until)}` : "Permanent mute"}
            <article
              class="flex flex-col gap-2 px-[15px] py-[13px] rounded-[12px] border border-border-subtle bg-surface shadow-card min-w-0"
            >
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
  {/if}
</div>
