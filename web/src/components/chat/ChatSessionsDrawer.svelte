<script lang="ts">
  import { onDestroy, untrack } from "svelte";
  import {
    readSessionArtifact,
    respondToSessionAction,
    type SessionArtifactPreview,
    sendSessionFollowUp,
  } from "../../lib/agents";
  import { isSessionSnapshot, mergeSessionProgress } from "../../lib/agentsModals";
  import { collectDeviceIPMap } from "../../lib/agentsSpawn";
  import { fetchSessionOwners } from "../../lib/chat/sessionOwnerApi";
  import { type DrawerBadgeTone, summarizeDrawerBadge } from "../../lib/chat/sessions";
  import { detectClientPlatform } from "../../lib/chat/sessionsDeepLink";
  import {
    editingSessionID,
    openRexAppNotice,
    preserveContainerScrollAnchor,
    resolveSessionStorage,
  } from "../../lib/chat/sessionsDrawerHelpers";
  import type { SSEEventPayload } from "../../lib/chat/stream";
  import type { StorageLike } from "../../lib/chat/topics";
  import { getStringProp, readErrorMessage } from "../../lib/decode";
  import { reconcileKeyedArray } from "../../lib/reconcile";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { SessionOwnerSummary } from "../../lib/triageTypes";
  import type { AgentSession, DeviceRecord } from "../../lib/types";
  import SessionQuickSpawn from "./sessions/SessionQuickSpawn.svelte";
  import SessionsListPane from "./sessions/SessionsListPane.svelte";
  import {
    fetchDeviceIPsCached,
    fetchSessionsList,
    isAbortLikeError,
    omitRecordKey,
    partitionSessions,
    toSessionActionError,
  } from "./sessions/sessionsActions";

  interface Props {
    active?: boolean;
    platform?: string;
    storage?: StorageLike | null;
    onAskInChat?: (session: AgentSession) => Promise<void> | void;
    onBadgeChange?: (info: {
      count: number;
      tone: DrawerBadgeTone;
      sessions: AgentSession[] | null;
    }) => void;
  }

  let {
    active = true,
    platform = "",
    storage = undefined,
    onAskInChat = undefined,
    onBadgeChange = undefined,
  }: Props = $props();

  const resolvedPlatform = $derived(String(platform || detectClientPlatform()).trim().toLowerCase());

  let spawnOpen = $state(false);
  let sessions = $state<AgentSession[]>([]);
  let closedSessions = $state<AgentSession[]>([]);
  let sessionOwners = $state<Record<string, SessionOwnerSummary>>({});
  let loadedOnce = $state(false);
  let loading = $state(false);
  let loadError = $state("");
  let showClosed = $state(false);
  let closedLoaded = $state(false);

  let deviceIPMap = $state<Record<string, string>>({});
  let deviceIPsLoaded = false;

  let activeAttachID = $state("");
  let expandedDetailIDs = $state<Record<string, boolean>>({});
  let draftByID = $state<Record<string, string>>({});
  let replyBusyByID = $state<Record<string, boolean>>({});
  let replyErrByID = $state<Record<string, Error>>({});
  let respondBusyByID = $state<Record<string, boolean>>({});
  let artifactPreviewByID = $state<Record<string, SessionArtifactPreview>>({});
  let artifactLoadingByID = $state<Record<string, boolean>>({});
  let artifactErrorByID = $state<Record<string, Error>>({});
  let listEl = $state<HTMLDivElement | null>(null);

  let loadSeq = 0;
  let activeCtrl: AbortController | null = null;
  let sseTimer: ReturnType<typeof setTimeout> | null = null;
  let destroyed = false;
  const progressDuringLoad = new Map<string, AgentSession>();
  let deferred: { live: AgentSession[]; closed?: AgentSession[] } | null = null;
  let lastBadgeCount = -1;
  let lastBadgeTone: DrawerBadgeTone | "" = "";
  let lastBadgeSessions: AgentSession[] | null = null;

  function notifyBadge(currentSessions: AgentSession[] = sessions) {
    if (!onBadgeChange) {
      return;
    }

    const nextSessions = loadedOnce ? currentSessions : null;
    const summary = summarizeDrawerBadge({ sessions: nextSessions });

    if (
      summary.sessionsCount === lastBadgeCount &&
      summary.sessionsTone === lastBadgeTone &&
      nextSessions === lastBadgeSessions
    ) {
      return;
    }

    lastBadgeCount = summary.sessionsCount;
    lastBadgeTone = summary.sessionsTone;
    lastBadgeSessions = nextSessions;
    onBadgeChange({
      count: summary.sessionsCount,
      tone: summary.sessionsTone,
      sessions: nextSessions,
    });
  }

  function mergeDeviceIPs(devices: readonly DeviceRecord[] | null | undefined) {
    deviceIPMap = collectDeviceIPMap(devices);
    deviceIPsLoaded = true;
  }

  async function loadDeviceIPs() {
    if (deviceIPsLoaded) {
      return deviceIPMap;
    }

    const nextIPs = await fetchDeviceIPsCached(deviceIPMap);
    deviceIPMap = nextIPs;
    deviceIPsLoaded = true;

    return nextIPs;
  }

  export function getSessions() {
    return sessions.slice();
  }

  function applyOrDeferSessions(nextLive: AgentSession[], nextClosed?: AgentSession[]) {
    const sid = editingSessionID(listEl);
    const index = sid ? sessions.findIndex((s) => s.session_id === sid) : -1;
    const editing = sessions[index];
    let visibleLive = nextLive;
    let visibleClosed = nextClosed;
    deferred = null;

    if (editing && editing.state !== nextLive.find((s) => s.session_id === sid)?.state) {
      deferred = { live: nextLive, closed: nextClosed };
      visibleLive = nextLive.filter((s) => s.session_id !== sid);
      visibleLive.splice(index, 0, editing);
      visibleClosed = nextClosed?.filter((s) => s.session_id !== sid);
    }

    sessions = reconcileKeyedArray(sessions, visibleLive, (ag) => ag.session_id);

    if (visibleClosed) {
      closedSessions = reconcileKeyedArray(closedSessions, visibleClosed, (ag) => ag.session_id);
    }

    notifyBadge(deferred?.live ?? sessions);
  }

  function applyLoadedSessions(all: AgentSession[], includeClosed: boolean) {
    const { live, closed } = partitionSessions(all);
    applyOrDeferSessions(live, includeClosed ? closed : undefined);
  }

  function mergeSnapshot(list: AgentSession[], snapshot: AgentSession | undefined) {
    return mergeSessionProgress(list, { mode: "replace", snapshot, insertMissing: true }).sessions;
  }

  function handleRefreshFailure(errMsg: string, aborted: boolean, seq: number) {
    if (!(destroyed || aborted) && seq === loadSeq) {
      loading = false;

      if (!loadedOnce) {
        loadError = errMsg;
      }
    }
  }

  export async function refresh(
    { includeClosed = showClosed }: { includeClosed?: boolean } = {},
  ) {
    if (destroyed) {
      return;
    }

    activeCtrl?.abort();
    progressDuringLoad.clear();
    const ctrl = new AbortController();
    activeCtrl = ctrl;
    const seq = ++loadSeq;
    loading = !loadedOnce;

    if (!loadedOnce) {
      loadError = "";
    }

    void loadDeviceIPs();

    try {
      const [loadedAll, nextOwners] = await Promise.all([
        fetchSessionsList(includeClosed, ctrl.signal),
        fetchSessionOwners(ctrl.signal).catch(() => sessionOwners),
      ]);

      let all = loadedAll;
      sessionOwners = nextOwners;

      if (destroyed || seq !== loadSeq || ctrl.signal.aborted) {
        return;
      }

      for (const snapshot of progressDuringLoad.values()) {
        all = mergeSnapshot(all, snapshot);
      }

      closedLoaded = includeClosed;
      loadedOnce = true;
      loadError = "";
      loading = false;
      applyLoadedSessions(all, includeClosed);
    } catch (err) {
      const errObj = err instanceof Error ? err : String(err);
      handleRefreshFailure(
        readErrorMessage(err, "Failed to load sessions"),
        isAbortLikeError(errObj, ctrl.signal),
        seq,
      );
    } finally {
      if (activeCtrl === ctrl) {
        activeCtrl = null;
        progressDuringLoad.clear();
      }
    }
  }

  function scheduleRefresh() {
    if (destroyed || sseTimer || !(loadedOnce || active)) {
      return;
    }

    sseTimer = setTimeout(() => {
      sseTimer = null;

      if (activeCtrl) {
        scheduleRefresh();
      } else {
        void refresh();
      }
    }, 350);
  }

  export function handleSSE(type: string, payload?: SSEEventPayload) {
    const data = payload?.data;

    if (type === "session_progress" && isSessionSnapshot(data)) {
      if (activeCtrl) {
        progressDuringLoad.set(data.session_id, data);
      }

      if (loadedOnce) {
        const live = deferred?.live ?? sessions;
        const all = closedLoaded ? [...live, ...(deferred?.closed ?? closedSessions)] : live;
        applyLoadedSessions(mergeSnapshot(all, data), closedLoaded);
      }

      return;
    }

    const kind = getStringProp(data, "kind");
    const agentAttention = type === "attention_updated" && (!kind || kind === "agent");

    if (
      type === "resync" ||
      type === "session_progress" ||
      type === "session_owners_updated" ||
      type === "briefing_updated" ||
      type === "topics_updated" ||
      agentAttention
    ) {
      scheduleRefresh();
    }
  }

  function handleListFocusOut() {
    if (deferred) {
      setTimeout(() => {
        if (!destroyed && deferred) {
          applyOrDeferSessions(deferred.live, deferred.closed);
        }
      }, 0);
    }
  }

  async function toggleAttachBox(sessionID: string) {
    const wasOpen = activeAttachID === sessionID;

    if (!(wasOpen || deviceIPsLoaded)) {
      await loadDeviceIPs();
    }

    await preserveContainerScrollAnchor(listEl, sessionID, () => {
      activeAttachID = wasOpen ? "" : sessionID;
    });
  }

  async function toggleDetailsBox(sessionID: string) {
    await preserveContainerScrollAnchor(listEl, sessionID, () => {
      expandedDetailIDs = expandedDetailIDs[sessionID]
        ? omitRecordKey(expandedDetailIDs, sessionID)
        : { ...expandedDetailIDs, [sessionID]: true };
    });
  }

  async function handleRespond(
    ag: AgentSession,
    payload: { decision: "approve" | "deny" | "answer"; option_index?: number; answer?: string },
  ) {
    const sid = ag.session_id;
    respondBusyByID = { ...respondBusyByID, [sid]: true };

    try {
      return await respondToSessionAction(ag, payload, () => refresh({ includeClosed: showClosed }));
    } finally {
      respondBusyByID = omitRecordKey(respondBusyByID, sid);
    }
  }

  function setDraft(sid: string, val: string) {
    draftByID = val ? { ...draftByID, [sid]: val } : omitRecordKey(draftByID, sid);
  }

  async function submitQuestionAnswer(ag: AgentSession) {
    const sid = ag.session_id;
    const answer = (draftByID[sid] || "").trim();

    if (!answer) {
      appStore.toast("Answer is required", "warn");

      return;
    }

    replyBusyByID = { ...replyBusyByID, [sid]: true };
    const ok = await handleRespond(ag, { decision: "answer", answer });
    replyBusyByID = omitRecordKey(replyBusyByID, sid);

    if (ok) {
      setDraft(sid, "");
    }
  }

  async function submitFollowUp(ag: AgentSession) {
    const sid = ag.session_id;
    const message = (draftByID[sid] || "").trim();

    if (!message) {
      appStore.toast("Reply message is required", "warn");

      return;
    }

    replyBusyByID = { ...replyBusyByID, [sid]: true };
    replyErrByID = omitRecordKey(replyErrByID, sid);

    try {
      const res = await sendSessionFollowUp(sid, message, "auto");
      appStore.toast(`Delivered via ${res.via} (${res.mode})`, "ok");
      setDraft(sid, "");
      await refresh({ includeClosed: showClosed });
    } catch (err) {
      const errObj = toSessionActionError(err instanceof Error ? err : String(err), "Follow-up failed");
      replyErrByID = { ...replyErrByID, [sid]: errObj };
      appStore.toast(errObj.message, "warn");
    } finally {
      replyBusyByID = omitRecordKey(replyBusyByID, sid);
    }
  }

  async function readArtifact(sid: string, query: string, kind: "markdown" | "diff" = "diff") {
    artifactLoadingByID = { ...artifactLoadingByID, [sid]: true };
    artifactErrorByID = omitRecordKey(artifactErrorByID, sid);

    try {
      const entry = await readSessionArtifact(sid, query, kind);
      artifactPreviewByID = { ...artifactPreviewByID, [sid]: entry };
    } catch (err) {
      const errObj = toSessionActionError(err instanceof Error ? err : String(err), "Failed reading artifact");
      artifactErrorByID = { ...artifactErrorByID, [sid]: errObj };
    } finally {
      artifactLoadingByID = omitRecordKey(artifactLoadingByID, sid);
    }
  }

  function handleSpawned(spawned: AgentSession | undefined) {
    if (spawned?.session_id) {
      sessions = mergeSnapshot(sessions, spawned);
      loadedOnce = true;
    }

    spawnOpen = false;
    notifyBadge();
    void refresh({ includeClosed: showClosed });
  }

  $effect(() => {
    if (!active) {
      return;
    }

    function refreshVisible() {
      if (!(document.hidden || activeCtrl)) {
        void refresh();
      }
    }

    untrack(refreshVisible);
    document.addEventListener("visibilitychange", refreshVisible);

    const timer = setInterval(refreshVisible, 15_000);

    return () => {
      clearInterval(timer);
      document.removeEventListener("visibilitychange", refreshVisible);
    };
  });

  onDestroy(() => {
    destroyed = true;
    activeCtrl?.abort();

    if (sseTimer) {
      clearTimeout(sseTimer);
      sseTimer = null;
    }
  });
</script>

<div class={active ? "flex-1 basis-0 min-h-0 min-w-0 flex flex-col" : "hidden"}>
  <SessionQuickSpawn
    {spawnOpen}
    getStorage={() => resolveSessionStorage(storage)}
    onMergeDeviceIPs={mergeDeviceIPs}
    onClose={() => (spawnOpen = false)}
    onSpawned={handleSpawned}
  />

  <SessionsListPane
    {spawnOpen}
    onSpawn={() => (spawnOpen = true)}
    bind:listEl
    {sessions}
    {closedSessions}
    {sessionOwners}
    {loading}
    {loadedOnce}
    {loadError}
    {showClosed}
    {closedLoaded}
    {deviceIPMap}
    {resolvedPlatform}
    {activeAttachID}
    {expandedDetailIDs}
    {respondBusyByID}
    {replyBusyByID}
    {replyErrByID}
    {draftByID}
    {artifactLoadingByID}
    {artifactErrorByID}
    {artifactPreviewByID}
    onListFocusOut={handleListFocusOut}
    onToggleShowClosed={() => {
      showClosed = !showClosed;

      if (showClosed) {
        void refresh({ includeClosed: true });
      }
    }}
    onToggleAttach={(sid) => void toggleAttachBox(sid)}
    onToggleDetails={(sid) => void toggleDetailsBox(sid)}
    onOpenRexAppNotice={openRexAppNotice}
    onRespond={(ag, payload) => void handleRespond(ag, payload)}
    onSetDraft={setDraft}
    onSubmitQuestionAnswer={submitQuestionAnswer}
    onSubmitFollowUp={submitFollowUp}
    onReadArtifact={(sid, q, kind) => void readArtifact(sid, q, kind)}
    onRefresh={() => refresh({ includeClosed: showClosed })}
    {onAskInChat}
  />
</div>
