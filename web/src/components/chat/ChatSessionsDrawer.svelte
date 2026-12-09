<script lang="ts">
  import { onDestroy, onMount } from "svelte";
  import {
    type DrawerBadgeTone,
    detectClientPlatform,
    summarizeDrawerBadge,
  } from "../../lib/chat/sessions";
  import {
    type ArtifactEntry,
    applySessionProgressLists,
    collectDeviceIPMap,
    type DevicesResponse,
    isTypingInElement,
    openRexAppNotice,
    preserveContainerScrollAnchor,
    resolveSessionStorage,
  } from "../../lib/chat/sessionsDrawerHelpers";
  import type { SSEEventPayload } from "../../lib/chat/stream";
  import type { StorageLike } from "../../lib/chat/topics";
  import { getStringProp, readErrorMessage, readJsonObject } from "../../lib/decode";
  import { reconcileKeyedArray } from "../../lib/reconcile";
  import { appStore } from "../../lib/stores/app.svelte";
  import type { AgentSession } from "../../lib/types";
  import SessionQuickSpawn from "./sessions/SessionQuickSpawn.svelte";
  import SessionsListPane from "./sessions/SessionsListPane.svelte";
  import {
    fetchDeviceIPsCached,
    fetchSessionArtifact,
    fetchSessionsList,
    isAbortLikeError,
    mergeSessionIntoList,
    omitRecordKey,
    partitionSessions,
    respondToSessionPendingAction,
    sendSessionFollowUp,
    subscribeSessionSSE,
    toSessionActionError,
  } from "./sessions/sessionsActions";

  interface Props {
    active?: boolean;
    spawnOpen?: boolean;
    platform?: string;
    storage?: StorageLike | null;
    onAskInChat?: (session: AgentSession) => Promise<void> | void;
    onBadgeChange?: (info: {
      count: number;
      tone: DrawerBadgeTone;
      sessions: AgentSession[] | null;
    }) => void;
    onSpawnToggleChange?: (open: boolean) => void;
  }

  let {
    active = true,
    spawnOpen = $bindable(false),
    platform = "",
    storage = undefined,
    onAskInChat = undefined,
    onBadgeChange = undefined,
    onSpawnToggleChange = undefined,
  }: Props = $props();

  const resolvedPlatform = $derived(String(platform || detectClientPlatform()).trim().toLowerCase());

  let sessions = $state<AgentSession[]>([]);
  let closedSessions = $state<AgentSession[]>([]);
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
  let artifactPreviewByID = $state<Record<string, ArtifactEntry>>({});
  let artifactLoadingByID = $state<Record<string, boolean>>({});
  let artifactErrorByID = $state<Record<string, Error>>({});
  let listEl = $state<HTMLDivElement | null>(null);

  let loadSeq = 0;
  let activeCtrl: AbortController | null = null;
  let sseTimer: ReturnType<typeof setTimeout> | null = null;
  let destroyed = false;
  let prevActive = false;
  let pendingRender = false;
  let deferredSessions: AgentSession[] | null = null;
  let deferredClosedSessions: AgentSession[] | null = null;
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

  function mergeDeviceIPs(devRes: DevicesResponse | null | undefined) {
    deviceIPMap = collectDeviceIPMap(devRes);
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

  export function isSpawnOpen() {
    return spawnOpen;
  }

  export function setSpawnOpen(next: boolean) {
    const nextBool = Boolean(next);

    if (spawnOpen === nextBool) {
      return;
    }

    spawnOpen = nextBool;
    onSpawnToggleChange?.(nextBool);
  }

  export function onToggleSpawn() {
    setSpawnOpen(!spawnOpen);
  }

  export function onRefresh() {
    void refresh({ includeClosed: showClosed });
  }

  export function onActivate() {
    if (!(loadedOnce || loading)) {
      void refresh({ includeClosed: showClosed });
    }
  }

  export function getSessions() {
    return sessions.slice();
  }

  export function applyOrDeferSessions(nextLive: AgentSession[], nextClosed?: AgentSession[]) {
    if (isTypingInElement(listEl)) {
      pendingRender = true;
      deferredSessions = nextLive;
      deferredClosedSessions = nextClosed ?? deferredClosedSessions;
      notifyBadge(nextLive);

      return;
    }

    pendingRender = false;
    deferredSessions = null;
    deferredClosedSessions = null;
    sessions = reconcileKeyedArray(sessions, nextLive, (ag) => ag.session_id);

    if (nextClosed !== undefined) {
      closedSessions = reconcileKeyedArray(closedSessions, nextClosed, (ag) => ag.session_id);
    }

    notifyBadge(sessions);
  }

  function applyLoadedSessions(all: AgentSession[], includeClosed: boolean) {
    if (!includeClosed) {
      applyOrDeferSessions(all);

      return;
    }

    const { live, closed } = partitionSessions(all);
    closedLoaded = true;
    applyOrDeferSessions(live, closed);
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
    const ctrl = new AbortController();
    activeCtrl = ctrl;
    const seq = ++loadSeq;
    loading = !loadedOnce;

    if (!loadedOnce) {
      loadError = "";
    }

    void loadDeviceIPs();

    try {
      const all = await fetchSessionsList(includeClosed, ctrl.signal);

      if (destroyed || seq !== loadSeq || ctrl.signal.aborted) {
        return;
      }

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
      }
    }
  }

  function handleSSERefreshSchedule(kind: string) {
    if (kind && kind !== "agent") {
      return;
    }

    if (sseTimer) {
      clearTimeout(sseTimer);
    }

    sseTimer = setTimeout(() => {
      sseTimer = null;

      if (!destroyed && loadedOnce) {
        void refresh({ includeClosed: showClosed });
      }
    }, 350);
  }

  export function handleSSE(type: string, payload?: SSEEventPayload) {
    const dataObj = readJsonObject(payload?.data);

    if (type === "session_progress" && dataObj) {
      const sid = getStringProp(dataObj, "session_id");

      if (sid) {
        const { nextLive, nextClosed } = applySessionProgressLists(
          deferredSessions ?? sessions,
          deferredClosedSessions ?? closedSessions,
          closedLoaded,
          dataObj,
          sid,
        );

        loadedOnce = true;
        applyOrDeferSessions(nextLive, closedLoaded ? nextClosed : undefined);

        return;
      }
    }

    if (type === "session_progress" || type === "attention_updated") {
      handleSSERefreshSchedule(getStringProp(dataObj, "kind"));
    }
  }

  function handleListFocusOut() {
    if (!pendingRender) {
      return;
    }

    setTimeout(() => {
      if (destroyed || !pendingRender || isTypingInElement(listEl)) {
        return;
      }

      pendingRender = false;
      sessions = deferredSessions ?? sessions;
      closedSessions = deferredClosedSessions ?? closedSessions;
      deferredSessions = null;
      deferredClosedSessions = null;
      notifyBadge();
    }, 0);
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
      return await respondToSessionPendingAction(ag, payload, () => refresh({ includeClosed: showClosed }));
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
      await sendSessionFollowUp(sid, message);
      setDraft(sid, "");
      pendingRender = false;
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
      const entry = await fetchSessionArtifact(sid, query, kind);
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
      sessions = mergeSessionIntoList(sessions, spawned);
      loadedOnce = true;
    }

    setSpawnOpen(false);
    notifyBadge();
    void refresh({ includeClosed: showClosed });
  }

  $effect(() => {
    const isAct = active;

    if (isAct && !prevActive && !(loadedOnce || loading)) {
      void refresh({ includeClosed: showClosed });
    }

    prevActive = isAct;
  });

  onMount(() => subscribeSessionSSE(handleSSE));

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
    onClose={() => setSpawnOpen(false)}
    onSpawned={handleSpawned}
  />

  <SessionsListPane
    bind:listEl
    {sessions}
    {closedSessions}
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

      if (showClosed && !closedLoaded) {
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
