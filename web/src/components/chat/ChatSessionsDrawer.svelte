<script lang="ts">
  import { onDestroy, onMount, tick } from "svelte";
  import {
    bucketAgentSessions,
    closeSession,
    type FollowUpResponse,
    parseQuestionOptions,
    respondToPendingSession,
    type SpawnSessionResponse,
  } from "../../lib/agents";
  import { api, fetchPathsCatalog } from "../../lib/api";
  import {
    buildQuickSpawnRepos,
    type DrawerBadgeTone,
    detectClientPlatform,
    filterDrawerSessions,
    formatFollowUpHint,
    loadSavedRepoByDevice,
    QUICK_SPAWN_DEVICE_STORAGE_KEY,
    QUICK_SPAWN_HARNESS_STORAGE_KEY,
    QUICK_SPAWN_REPO_STORAGE_KEY,
    type ResolvedSessionDeepLink,
    resolveSessionDeepLink,
    saveSavedRepoByDevice,
    sessionMetaAgeText,
    sessionStatusDotClass,
    summarizeDrawerBadge,
  } from '../../lib/chat/sessions';
  import type { SSEEventPayload } from '../../lib/chat/stream';
  import type { StorageLike } from '../../lib/chat/topics';
  import {
    getBooleanProp,
    getObjectProp,
    getStringProp,
    isNumber,
    isString,
    type JsonObject,
    readErrorMessage,
    readJsonObject,
  } from '../../lib/decode';
  import {
    canRemoteApproveAgent,
    formatAttentionStateBadge,
    formatSessionLatestText,
  } from "../../lib/inbox";
  import { appStore } from "../../lib/stores/app.svelte";
  import type {
    AgentRoutingConfig,
    AgentSession,
    DeviceRecord,
    PathsCatalog,
    ProviderNode,
  } from "../../lib/types";
  import { openAgentInspectModal } from "../agents/AgentInspectModal.svelte";
  import CapErrorBanner from "../agents/CapErrorBanner.svelte";
  import Badge from "../Badge.svelte";
  import CopyButton from "../CopyButton.svelte";
  import Field from "../Field.svelte";
  import ChatMarkdown from "./ChatMarkdown.svelte";

  interface ProvidersResponse {
    config?: AgentRoutingConfig;
    nodes?: ProviderNode[];
  }

  interface DevicesResponse {
    devices?: Array<DeviceRecord & { ip?: string }>;
  }

  interface ArtifactEntry {
    text: string;
    kind: "markdown" | "diff";
  }

  interface SpawnMeta {
    provRes: ProvidersResponse;
    devRes: DevicesResponse;
    pathsCatalog: PathsCatalog;
  }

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

  const resolvedPlatform = $derived(
    String(platform || detectClientPlatform())
      .trim()
      .toLowerCase(),
  );

  function getStorage() {
    if (storage !== undefined) {
      return storage;
    }

    try {
      return 'localStorage' in globalThis ? localStorage : null;
    } catch {
      return null;
    }
  }

  const uid = $props.id();
  const repoDatalistId = `drawer-spawn-repos-${uid}`;

  let sessions = $state<AgentSession[]>([]);
  let closedSessions = $state<AgentSession[]>([]);
  let loadedOnce = $state(false);
  let loading = $state(false);
  let loadError = $state("");
  let showClosed = $state(false);
  let closedLoaded = $state(false);

  let stateFilter = $state<"all" | "waiting" | "working" | "idle">("all");
  let filterQuery = $state("");

  let deviceIPMap = $state<Record<string, string>>({});
  let deviceIPsLoaded = false;
  let deviceIPsPromise: Promise<Record<string, string>> | null = null;

  let spawnMeta = $state<SpawnMeta | null>(null);
  let spawnMetaLoading = $state(false);
  let spawnMetaError = $state<Error | null>(null);
  let spawnMetaPromise: Promise<SpawnMeta> | null = null;

  let selectedHarness = $state<'claude' | 'agy' | 'codex'>('claude');
  let selectedDevice = $state('');
  let savedRepoMap = $state<Record<string, string>>({});
  let repoValue = $state('');
  let promptValue = $state('');
  let backendValue = $state('auto');
  let policyValue = $state('');
  let strategyValue = $state('');
  let nameValue = $state('');
  let spawnSubmitting = $state(false);
  let spawnSubmitError = $state<Error | null>(null);

  let activeAttachID = $state('');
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
  let prevSpawnOpen = false;
  let pendingRender = false;
  let deferredSessions: AgentSession[] | null = null;
  let deferredClosedSessions: AgentSession[] | null = null;

  function isTypingInList() {
    if (globalThis.document === undefined || !listEl) {
      return false;
    }

    const ae = document.activeElement;

    return Boolean(
      ae &&
        listEl.contains(ae) &&
        (ae.tagName === 'INPUT' || ae.tagName === 'TEXTAREA' || ae.tagName === 'SELECT')
    );
  }

  function notifyBadge(currentSessions: AgentSession[] = sessions) {
    if (!onBadgeChange) {
      return;
    }

    const summary = summarizeDrawerBadge({
      sessions: loadedOnce ? currentSessions : null,
    });

    onBadgeChange({
      count: summary.sessionsCount,
      tone: summary.sessionsTone,
      sessions: loadedOnce ? currentSessions : null,
    });
  }

  function mergeDeviceIPs(devRes: DevicesResponse | null | undefined) {
    const nextIPs: Record<string, string> = {};

    for (const d of devRes?.devices || []) {
      if (d?.name && d.ip) {
        nextIPs[d.name] = d.ip;
      }
    }

    const prevKeys = Object.keys(deviceIPMap);
    const nextKeys = Object.keys(nextIPs);

    const changed =
      prevKeys.length !== nextKeys.length || nextKeys.some((k) => deviceIPMap[k] !== nextIPs[k]);

    deviceIPMap = nextIPs;
    deviceIPsLoaded = true;

    return changed;
  }

  function loadDeviceIPs() {
    if (deviceIPsLoaded) {
      return Promise.resolve(deviceIPMap);
    }

    if (deviceIPsPromise) {
      return deviceIPsPromise;
    }

    deviceIPsPromise = api<DevicesResponse>('GET', '/v1/devices')
      .then((devRes) => {
        mergeDeviceIPs(devRes);

        return deviceIPMap;
      })
      .catch(() => deviceIPMap)
      .finally(() => {
        deviceIPsPromise = null;
      });

    return deviceIPsPromise;
  }

  function loadSpawnMeta(force = false) {
    if (spawnMeta && !force) {
      return Promise.resolve(spawnMeta);
    }

    if (spawnMetaPromise && !force) {
      return spawnMetaPromise;
    }

    spawnMetaLoading = true;
    spawnMetaError = null;
    spawnMetaPromise = Promise.all([
      api<ProvidersResponse>('GET', '/v1/providers'),
      api<DevicesResponse>('GET', '/v1/devices'),
      fetchPathsCatalog(''),
    ])
      .then(([provRes, devRes, pathsCatalog]) => {
        mergeDeviceIPs(devRes);

        const meta: SpawnMeta = {
          provRes: provRes || {},
          devRes: devRes || {},
          pathsCatalog: pathsCatalog || { paths: [], repos: [], workspaces: {} },
        };

        spawnMeta = meta;
        initSpawnFormFromMeta(meta);

        return meta;
      })
      .catch((err) => {
        spawnMetaError = err instanceof Error ? err : new Error(readErrorMessage(err, 'Failed loading spawn metadata'));
        throw err;
      })
      .finally(() => {
        spawnMetaLoading = false;
        spawnMetaPromise = null;
      });

    return spawnMetaPromise;
  }

  function deviceRepoKey(dev: string) {
    return dev || '__auto__';
  }

  function readStoredHarness(store: StorageLike | null) {
    const raw = store ? String(store.getItem(QUICK_SPAWN_HARNESS_STORAGE_KEY) || '').trim() : '';

    if (raw === 'agy' || raw === 'codex') {
      return raw;
    }

    return 'claude' as const;
  }

  function resolveInitialDevice(
    store: StorageLike | null,
    devices: string[],
    autoAllowed: boolean
  ) {
    const savedDevice = store ? store.getItem(QUICK_SPAWN_DEVICE_STORAGE_KEY) : null;
    let nextDevice = autoAllowed ? '' : devices[0] || '';

    if (!isString(savedDevice)) {
      return nextDevice;
    }

    const trimmedDev = savedDevice.trim();

    if (trimmedDev === '' && autoAllowed) {
      nextDevice = '';
    } else if (trimmedDev && devices.includes(trimmedDev)) {
      nextDevice = trimmedDev;
    }

    return nextDevice;
  }

  function resolveInitialRepo(
    meta: SpawnMeta,
    loadedRepoMap: Record<string, string>,
    legacySavedRepo: string,
    nextDevice: string,
    defaultDevices: string[]
  ) {
    const fromMap = loadedRepoMap[deviceRepoKey(nextDevice)] || '';

    if (fromMap) {
      return fromMap;
    }

    const cfg = meta.provRes.config || {};

    const initialRepos = buildQuickSpawnRepos(meta.pathsCatalog, {
      device: nextDevice,
      defaultDevices,
      deviceConfigs: cfg.devices || {},
    });

    if (!nextDevice && legacySavedRepo) {
      return legacySavedRepo;
    }

    if (legacySavedRepo && initialRepos.some((r) => r.value === legacySavedRepo)) {
      return legacySavedRepo;
    }

    return initialRepos[0]?.value || '';
  }

  function initSpawnFormFromMeta(meta: SpawnMeta) {
    const cfg = meta.provRes.config || {};

    const devices = (meta.devRes?.devices || [])
      .filter((d) => !d.revoked_at && d.kind !== 'mobile')
      .map((d) => d.name);

    const defaultDevices = Array.isArray(cfg.default_devices) ? cfg.default_devices : [];
    const autoAllowed = defaultDevices.length > 0 || devices.length > 1;
    const store = getStorage();
    const loadedRepoMap = { ...loadSavedRepoByDevice(store) };
    savedRepoMap = loadedRepoMap;

    selectedHarness = readStoredHarness(store);
    const nextDevice = resolveInitialDevice(store, devices, autoAllowed);
    selectedDevice = nextDevice;

    const legacySavedRepo = store
      ? String(store.getItem(QUICK_SPAWN_REPO_STORAGE_KEY) || '').trim()
      : '';

    repoValue = resolveInitialRepo(
      meta,
      loadedRepoMap,
      legacySavedRepo,
      nextDevice,
      defaultDevices
    );
    spawnSubmitError = null;
  }

  function selectDevice(nextDev: string) {
    if (!spawnMeta) {
      return;
    }

    selectedDevice = nextDev;
    const store = getStorage();
    store?.setItem?.(QUICK_SPAWN_DEVICE_STORAGE_KEY, selectedDevice);

    const cfg = spawnMeta.provRes.config || {};
    const defaultDevices = Array.isArray(cfg.default_devices) ? cfg.default_devices : [];

    const nextRepos = buildQuickSpawnRepos(spawnMeta.pathsCatalog, {
      device: selectedDevice,
      defaultDevices,
      deviceConfigs: cfg.devices || {},
    });

    const savedForDev = savedRepoMap[deviceRepoKey(selectedDevice)] || '';
    const curVal = repoValue.trim();
    const curMatches = Boolean(curVal && nextRepos.some((r) => r.value === curVal));

    if (savedForDev) {
      repoValue = savedForDev;
    } else if (!curMatches) {
      repoValue = nextRepos[0]?.value || '';
    }
  }

  function selectHarness(val: 'claude' | 'agy' | 'codex') {
    selectedHarness = val;
    getStorage()?.setItem?.(QUICK_SPAWN_HARNESS_STORAGE_KEY, val);
  }

  function selectRepoSuggestion(val: string) {
    repoValue = val;
    const nextMap = { ...savedRepoMap, [deviceRepoKey(selectedDevice)]: val };
    savedRepoMap = nextMap;
    saveSavedRepoByDevice(getStorage(), nextMap);
  }

  async function handleSpawnSubmit(ev: SubmitEvent) {
    ev.preventDefault();

    if (spawnSubmitting) {
      return;
    }

    spawnSubmitting = true;
    spawnSubmitError = null;
    const repoPath = repoValue.trim();
    const nextMap = { ...savedRepoMap, [deviceRepoKey(selectedDevice)]: repoPath };
    savedRepoMap = nextMap;
    const store = getStorage();
    saveSavedRepoByDevice(store, nextMap);

    store?.setItem?.(QUICK_SPAWN_REPO_STORAGE_KEY, repoPath);
    store?.setItem?.(QUICK_SPAWN_DEVICE_STORAGE_KEY, selectedDevice);

    try {
      const res = await api<SpawnSessionResponse & { session?: AgentSession }>(
        'POST',
        '/v1/sessions/spawn',
        {
          source: 'ui',
          harness: selectedHarness,
          backend: backendValue,
          name: nameValue.trim(),
          devices: selectedDevice ? [selectedDevice] : [],
          strategy: strategyValue,
          policy: policyValue,
          repo_path: repoPath,
          prompt: promptValue.trim(),
        }
      );

      appStore.toast(
        `Spawned ${res.harness}:${res.backend} ${res.session_name} on ${res.target_device}`,
        'ok'
      );

      if (res?.session?.session_id) {
        const idx = sessions.findIndex((s) => s.session_id === res.session?.session_id);

        if (idx >= 0) {
          const copy = sessions.slice();
          copy[idx] = res.session;
          sessions = copy;
        } else {
          sessions = [res.session, ...sessions];
        }

        loadedOnce = true;
      }

      setSpawnOpen(false);
      notifyBadge();
      void refresh({ includeClosed: showClosed });
    } catch (err) {
      spawnSubmitError = err instanceof Error ? err : new Error(readErrorMessage(err, 'Spawn failed'));
      appStore.toast(readErrorMessage(err, 'Spawn failed'), 'error');
    } finally {
      spawnSubmitting = false;
    }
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

  function applyOrDeferSessions(nextLive: AgentSession[], nextClosed?: AgentSession[]) {
    if (isTypingInList()) {
      pendingRender = true;
      deferredSessions = nextLive;

      if (nextClosed !== undefined) {
        deferredClosedSessions = nextClosed;
      }

      notifyBadge(nextLive);

      return;
    }

    pendingRender = false;
    deferredSessions = null;
    deferredClosedSessions = null;
    sessions = nextLive;

    if (nextClosed !== undefined) {
      closedSessions = nextClosed;
    }

    notifyBadge(nextLive);
  }

  function applyLoadedSessions(all: AgentSession[], includeClosed: boolean) {
    if (includeClosed) {
      const live = all.filter((s) => s?.live && s.state !== 'closed' && s.state !== 'exited');

      const closed = all.filter(
        (s) => s && (!s.live || s.state === 'closed' || s.state === 'exited')
      );

      closedLoaded = true;
      applyOrDeferSessions(live, closed);

      return;
    }

    applyOrDeferSessions(all);
  }

  function ensureDeviceIPsLoaded() {
    if (!deviceIPsLoaded && Object.keys(deviceIPMap).length === 0) {
      void loadDeviceIPs();
    }
  }

  export async function refresh(
    { includeClosed = showClosed }: { includeClosed?: boolean } = {}
  ) {
    if (destroyed) {
      return;
    }

    activeCtrl?.abort();
    const ctrl = new AbortController();
    activeCtrl = ctrl;
    const seq = ++loadSeq;
    loading = true;
    loadError = '';
    ensureDeviceIPsLoaded();

    try {
      const query = includeClosed ? '?include_closed=true' : '';

      const res = await api<{ sessions?: AgentSession[] }>(
        'GET',
        `/v1/sessions${query}`,
        undefined,
        { signal: ctrl.signal }
      );

      if (destroyed || seq !== loadSeq || ctrl.signal.aborted) {
        return;
      }

      const all = Array.isArray(res?.sessions) ? res.sessions : [];
      loadedOnce = true;
      loading = false;
      applyLoadedSessions(all, includeClosed);
    } catch (err) {
      if (
        destroyed ||
        ctrl.signal.aborted ||
        (err instanceof Error && err.name === 'AbortError')
      ) {
        return;
      }

      if (seq === loadSeq) {
        loading = false;
        loadError = readErrorMessage(err, 'Failed to load sessions');
      }
    } finally {
      if (activeCtrl === ctrl) {
        activeCtrl = null;
      }
    }
  }

  function applySessionMetaFields(patch: Partial<AgentSession>, obj: JsonObject) {
    if (isString(obj.device)) {
      patch.device = obj.device;
    }

    if (isString(obj.harness)) {
      patch.harness = obj.harness;
    }

    if (isString(obj.backend)) {
      patch.backend = obj.backend;
    }

    if (isString(obj.name)) {
      patch.name = obj.name;
    }

    if (isString(obj.title)) {
      patch.title = obj.title;
    }

    if (isString(obj.cwd)) {
      patch.cwd = obj.cwd;
    }

    if (isString(obj.repo)) {
      patch.repo = obj.repo;
    }

    if (isString(obj.branch)) {
      patch.branch = obj.branch;
    }
  }

  function applySessionStatusFields(patch: Partial<AgentSession>, obj: JsonObject) {
    if (isString(obj.state)) {
      patch.state = obj.state;
    }

    if (obj.live !== undefined) {
      patch.live = getBooleanProp(obj, 'live');
    }

    if (isString(obj.summary)) {
      patch.summary = obj.summary;
    }

    if (isString(obj.last_assistant)) {
      patch.last_assistant = obj.last_assistant;
    }

    if (isString(obj.updated_at)) {
      patch.updated_at = obj.updated_at;
    }

    if (isString(obj.git_diff_stat)) {
      patch.git_diff_stat = obj.git_diff_stat;
    }

    if (isNumber(obj.waiting_seconds)) {
      patch.waiting_seconds = obj.waiting_seconds;
    }

    if (isNumber(obj.state_age_seconds)) {
      patch.state_age_seconds = obj.state_age_seconds;
    }
  }

  function decodeAgentSessionPatch(obj: JsonObject, sid: string) {
    const patch: Partial<AgentSession> = { session_id: sid };
    applySessionMetaFields(patch, obj);
    applySessionStatusFields(patch, obj);

    return patch;
  }

  function upsertSessionIntoList(
    list: AgentSession[],
    sid: string,
    patch: Partial<AgentSession>,
    fullFallback: AgentSession
  ) {
    const idx = list.findIndex((s) => s.session_id === sid);

    if (idx >= 0) {
      list[idx] = { ...list[idx], ...patch };

      return list;
    }

    return [fullFallback, ...list];
  }

  function applySessionProgressUpdate(dataObj: JsonObject, sid: string) {
    const patch = decodeAgentSessionPatch(dataObj, sid);
    const isClosed = !patch.live || patch.state === 'closed' || patch.state === 'exited';
    const baseLive = deferredSessions ?? sessions;
    const baseClosed = deferredClosedSessions ?? closedSessions;
    let nextLive = baseLive.slice();
    let nextClosed = baseClosed.slice();
    const idx = nextLive.findIndex((s) => s.session_id === sid);

    const fullFallback: AgentSession = {
      session_id: sid,
      state: patch.state || 'unknown',
      ...patch,
    };

    if (isClosed) {
      if (idx >= 0) {
        nextLive.splice(idx, 1);
      }

      if (closedLoaded) {
        nextClosed = upsertSessionIntoList(nextClosed, sid, patch, fullFallback);
      }
    } else {
      nextLive = upsertSessionIntoList(nextLive, sid, patch, fullFallback);
    }

    loadedOnce = true;
    applyOrDeferSessions(nextLive, closedLoaded ? nextClosed : undefined);
  }

  function scheduleSSERefresh() {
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

    if (type === 'session_progress' && dataObj) {
      const sid = getStringProp(dataObj, 'session_id');

      if (sid) {
        applySessionProgressUpdate(dataObj, sid);

        return;
      }
    }

    const kind = getStringProp(dataObj, 'kind');

    if (type === 'session_progress' || (type === 'attention_updated' && (!kind || kind === 'agent'))) {
      scheduleSSERefresh();
    }
  }

  function handleListFocusOut() {
    if (!pendingRender) {
      return;
    }

    setTimeout(() => {
      if (destroyed || !pendingRender || isTypingInList()) {
        return;
      }

      pendingRender = false;

      if (deferredSessions) {
        sessions = deferredSessions;
        deferredSessions = null;
      }

      if (deferredClosedSessions) {
        closedSessions = deferredClosedSessions;
        deferredClosedSessions = null;
      }

      notifyBadge();
    }, 0);
  }

  function findSessionCard(container: HTMLElement, sessionID: string) {
    return Array.from(container.querySelectorAll<HTMLElement>('[data-session-id]')).find(
      (el) => el.dataset.sessionId === sessionID
    );
  }

  async function preserveScrollAnchor(
    anchorSessionID: string,
    mutate: () => void | Promise<void>
  ) {
    const container = listEl;
    let prevCardOffset: number | null = null;

    if (container && anchorSessionID) {
      const listRect = container.getBoundingClientRect();
      const cardEl = findSessionCard(container, anchorSessionID);

      if (cardEl) {
        prevCardOffset = cardEl.getBoundingClientRect().top - listRect.top;
      }
    }

    await mutate();
    await tick();

    if (container && anchorSessionID && prevCardOffset !== null) {
      const nextCard = findSessionCard(container, anchorSessionID);

      if (nextCard) {
        const listRect = container.getBoundingClientRect();
        const cardRect = nextCard.getBoundingClientRect();
        const layoutOffset = cardRect.top - listRect.top + container.scrollTop;
        container.scrollTop = Math.max(0, Math.round(layoutOffset - prevCardOffset));
      }
    }
  }

  async function toggleAttachBox(sessionID: string) {
    const wasOpen = activeAttachID === sessionID;

    if (!(wasOpen || deviceIPsLoaded)) {
      await loadDeviceIPs();
    }

    await preserveScrollAnchor(sessionID, () => {
      activeAttachID = wasOpen ? '' : sessionID;
    });
  }

  async function toggleDetailsBox(sessionID: string) {
    await preserveScrollAnchor(sessionID, () => {
      const next = { ...expandedDetailIDs };

      if (next[sessionID]) {
        delete next[sessionID];
      } else {
        next[sessionID] = true;
      }

      expandedDetailIDs = next;
    });
  }

  function openRexAppNotice(linkInfo: ResolvedSessionDeepLink) {
    if (!linkInfo?.appUrl?.startsWith('rex://')) {
      return;
    }

    const rex = linkInfo.rexTarget;

    if (rex?.session) {
      void appStore.copyText(rex.session);
      appStore.toast(`Opening Rex — ${rex.session} on ${rex.host || 'host'}`, 'ok');
    } else {
      appStore.toast(`Opening Rex on ${rex?.host || 'host'}`, 'ok');
    }
  }

  async function handleRespond(
    ag: AgentSession,
    payload: { decision: 'approve' | 'deny' | 'answer'; option_index?: number; answer?: string }
  ) {
    const sid = ag.session_id;
    respondBusyByID = { ...respondBusyByID, [sid]: true };

    try {
      return await respondToPendingSession(
        sid,
        { action_id: ag.pending_action?.action_id || '', ...payload },
        async () => {
          await refresh({ includeClosed: showClosed });
        }
      );
    } finally {
      const next = { ...respondBusyByID };
      delete next[sid];
      respondBusyByID = next;
    }
  }

  function resizeTextarea(ta: HTMLTextAreaElement) {
    ta.style.height = 'auto';

    if (ta.scrollHeight > 0) {
      ta.style.height = `${Math.min(Math.max(ta.scrollHeight, 54), 140)}px`;
    }
  }

  function initReplyTextarea(node: HTMLTextAreaElement, hasDraft: boolean) {
    if (hasDraft) {
      resizeTextarea(node);
    }

    return {};
  }

  function setDraft(sid: string, val: string) {
    const next = { ...draftByID };

    if (val) {
      next[sid] = val;
    } else {
      delete next[sid];
    }

    draftByID = next;
  }

  async function submitQuestionAnswer(ag: AgentSession) {
    const sid = ag.session_id;
    const answer = (draftByID[sid] || '').trim();

    if (!answer) {
      appStore.toast('Answer is required', 'warn');

      return;
    }

    replyBusyByID = { ...replyBusyByID, [sid]: true };
    const ok = await handleRespond(ag, { decision: 'answer', answer });
    const nextBusy = { ...replyBusyByID };
    delete nextBusy[sid];
    replyBusyByID = nextBusy;

    if (ok) {
      setDraft(sid, '');
    }
  }

  async function submitFollowUp(ag: AgentSession) {
    const sid = ag.session_id;
    const message = (draftByID[sid] || '').trim();

    if (!message) {
      appStore.toast('Reply message is required', 'warn');

      return;
    }

    replyBusyByID = { ...replyBusyByID, [sid]: true };
    const clearedErr = { ...replyErrByID };
    delete clearedErr[sid];
    replyErrByID = clearedErr;

    try {
      const res = await api<FollowUpResponse>(
        'POST',
        `/v1/sessions/${encodeURIComponent(sid)}/follow-up`,
        { message, mode: 'auto' }
      );

      setDraft(sid, '');
      appStore.toast(`Delivered via ${res.via} (${res.mode})`, 'ok');
      pendingRender = false;
      await refresh({ includeClosed: showClosed });
    } catch (err) {
      const errObj = err instanceof Error ? err : new Error(readErrorMessage(err, 'Follow-up failed'));
      replyErrByID = { ...replyErrByID, [sid]: errObj };
      appStore.toast(errObj.message, 'warn');
    } finally {
      const nextBusy = { ...replyBusyByID };
      delete nextBusy[sid];
      replyBusyByID = nextBusy;
    }
  }

  function handleComposerKeydown(ev: KeyboardEvent, submitFn: () => Promise<void>) {
    if (!ev || ev.isComposing || ev.keyCode === 229) {
      return;
    }

    if (ev.key === 'Enter' && (ev.shiftKey || ev.ctrlKey || ev.metaKey) && !ev.altKey) {
      ev.preventDefault();
      void submitFn();
    }
  }

  async function readArtifact(
    sid: string,
    query: string,
    kind: 'markdown' | 'diff' = 'diff'
  ) {
    artifactLoadingByID = { ...artifactLoadingByID, [sid]: true };
    const nextErr = { ...artifactErrorByID };
    delete nextErr[sid];
    artifactErrorByID = nextErr;

    try {
      const res = await api<{ content?: string }>(
        'GET',
        `/v1/sessions/${encodeURIComponent(sid)}/artifacts/read?${query}`
      );

      const text = res?.content || '(empty)';
      artifactPreviewByID = { ...artifactPreviewByID, [sid]: { text, kind } };
    } catch (err) {
      const errObj = err instanceof Error ? err : new Error(readErrorMessage(err, 'Failed reading artifact'));
      artifactErrorByID = { ...artifactErrorByID, [sid]: errObj };
    } finally {
      const nextLoad = { ...artifactLoadingByID };
      delete nextLoad[sid];
      artifactLoadingByID = nextLoad;
    }
  }

  function toggleShowClosed() {
    showClosed = !showClosed;

    if (showClosed && !closedLoaded) {
      void refresh({ includeClosed: true });
    }
  }

  function hostPrefixForPlatform(plat: string) {
    if (plat === 'ios' || plat === 'macos') {
      return 'Rex host';
    }

    if (plat === 'android') {
      return 'RexPocket host';
    }

    return 'Rex / RexPocket host';
  }

  const bucketsAll = $derived(bucketAgentSessions(sessions));

  const filterCounts = $derived({
    all:
      bucketsAll.waiting.length +
      bucketsAll.working.length +
      bucketsAll.waitingProcess.length +
      bucketsAll.idle.length,
    waiting: bucketsAll.waiting.length,
    working: bucketsAll.working.length + bucketsAll.waitingProcess.length,
    idle: bucketsAll.idle.length,
  });

  const showSearch = $derived(filterCounts.all > 4 || Boolean(filterQuery.trim()));

  const filteredLive = $derived.by(() => {
    const allowedIDs = new Set(
      filterDrawerSessions(sessions, {
        stateFilter,
        query: filterQuery,
      }).map((r) => r.session_id)
    );

    return sessions.filter((s) => allowedIDs.has(s.session_id));
  });

  const filteredBuckets = $derived(bucketAgentSessions(filteredLive));

  const sections = $derived(
    [
      { heading: 'NEEDS ACTION', items: filteredBuckets.waiting },
      { heading: 'WORKING', items: [...filteredBuckets.working, ...filteredBuckets.waitingProcess] },
      { heading: 'IDLE', items: filteredBuckets.idle },
    ].filter((sec) => sec.items.length > 0)
  );

  const filteredClosed = $derived.by(() => {
    if (!showClosed) {
      return [];
    }

    const allowedIDs = new Set(
      filterDrawerSessions(closedSessions, {
        stateFilter: 'all',
        query: filterQuery,
      })
        .slice(0, 20)
        .map((r) => r.session_id)
    );

    return closedSessions.filter((s) => allowedIDs.has(s.session_id)).slice(0, 20);
  });

  const spawnCfg = $derived(spawnMeta?.provRes?.config || {});
  const spawnNodes = $derived(spawnMeta?.provRes?.nodes || []);

  const spawnDevices = $derived(
    (spawnMeta?.devRes?.devices || [])
      .filter((d) => !d.revoked_at && d.kind !== "mobile")
      .map((d) => d.name),
  );

  const spawnDefaultDevices = $derived(
    Array.isArray(spawnCfg.default_devices) ? spawnCfg.default_devices : [],
  );

  const spawnAutoAllowed = $derived(spawnDefaultDevices.length > 0 || spawnDevices.length > 1);

  const spawnOnlineCount = $derived(
    spawnDevices.filter((dev) => Boolean(spawnNodes.find((n) => n.device === dev && n.online))).length,
  );

  const spawnRepoSuggestions = $derived(
    spawnMeta
      ? buildQuickSpawnRepos(spawnMeta.pathsCatalog, {
          device: selectedDevice,
          defaultDevices: spawnDefaultDevices,
          deviceConfigs: spawnCfg.devices || {},
        })
      : [],
  );

  $effect(() => {
    const isAct = active;

    if (isAct && !prevActive) {
      if (!(loadedOnce || loading)) {
        void refresh({ includeClosed: showClosed });
      }
    }

    prevActive = isAct;
  });

  $effect(() => {
    const isSp = spawnOpen;

    if (isSp && !prevSpawnOpen) {
      if (!spawnMeta) {
        void loadSpawnMeta();
      } else {
        initSpawnFormFromMeta(spawnMeta);
      }
    }

    prevSpawnOpen = isSp;
  });

  onMount(() => {
    const onSSE = (ev: Event) => {
      if (!(ev instanceof CustomEvent)) {
        return;
      }

      const detail = readJsonObject(ev.detail);
      const sseType = getStringProp(detail, 'type');

      if (!sseType) {
        return;
      }

      const payloadObj = getObjectProp(detail, 'payload');

      handleSSE(sseType, payloadObj ? { data: getObjectProp(payloadObj, 'data') ?? undefined } : undefined);
    };

    window.addEventListener("fleet-sse", onSSE);

    return () => {
      window.removeEventListener("fleet-sse", onSSE);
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

{#snippet attachBox(linkInfo: ResolvedSessionDeepLink)}
  {@const rex = linkInfo.rexTarget}
  <div class="mt-1 pt-2 border-t border-border-subtle flex flex-col gap-[6px] min-w-0">
    <div class="text-xs text-text-soft">{linkInfo.hint}</div>
    {#if rex}
      <div class="font-mono text-xs mt-1">
        {hostPrefixForPlatform(linkInfo.platform)}: {rex.host || "-"}{rex.session
          ? ` · session: ${rex.session}`
          : ""}{rex.block ? ` · block: ${rex.block}` : ""}
      </div>
    {/if}
    <pre
      class="font-mono text-xs leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-[10px] whitespace-pre-wrap wrap-anywhere break-words overflow-x-auto min-w-0 max-w-full m-0 mt-1"
    >{linkInfo.copyText}</pre>
    <div class="flex flex-wrap items-center gap-[6px] mt-1">
      {#if linkInfo.appUrl}
        <a
          href={linkInfo.appUrl}
          class="btn btn-sm btn-primary"
          title={linkInfo.hint}
          onclick={(ev) => {
            ev.stopPropagation();
            openRexAppNotice(linkInfo);
          }}
        >
          {linkInfo.appLabel || "Open ↗"}
        </a>
      {/if}
      {#if rex?.session}
        <CopyButton text={rex.session} label="Copy Session" className="btn btn-sm" />
      {/if}
      <CopyButton
        text={linkInfo.copyText}
        label="Copy SSH"
        className={linkInfo.appUrl ? "btn btn-sm" : "btn btn-sm btn-primary"}
      />
      {#if linkInfo.url}
        <a
          href={linkInfo.url}
          class="btn btn-sm"
          onclick={(ev) => ev.stopPropagation()}
        >
          ssh:// ↗
        </a>
      {/if}
    </div>
  </div>
{/snippet}

{#snippet sessionCard(ag: AgentSession)}
  {@const sid = ag.session_id}
  {@const isWait = ag.state === "waiting_permission" || ag.state === "waiting_question"}
  {@const isClosed = !ag.live || ag.state === "closed" || ag.state === "exited"}
  {@const stBadge = formatAttentionStateBadge(ag.state)}
  {@const repoLabel = ag.repo ? `${ag.repo}${ag.branch ? `@${ag.branch}` : ""}` : ag.cwd || ""}
  {@const preview = formatSessionLatestText(ag)}
  {@const linkInfo = resolveSessionDeepLink(ag, deviceIPMap, { platform: resolvedPlatform })}
  {@const fuHint = formatFollowUpHint(ag)}
  {@const remoteApproveOK = isWait && canRemoteApproveAgent(ag)}
  {@const attachOpen = activeAttachID === sid}
  {@const detailsOpen = Boolean(expandedDetailIDs[sid])}
  {@const respondBusy = Boolean(respondBusyByID[sid])}
  {@const replyBusy = Boolean(replyBusyByID[sid])}
  {@const replyErr = replyErrByID[sid]}
  {@const qOpts = remoteApproveOK && ag.state === "waiting_question" ? parseQuestionOptions(ag.pending_action?.options) : []}
  {@const hasDirectRexApp = Boolean(
    linkInfo.appUrl &&
      (linkInfo.platform === "android" || linkInfo.platform === "ios" || linkInfo.platform === "macos"),
  )}

  <article
    class={`border rounded-[10px] px-[11px] py-[9px] bg-bg flex flex-col gap-[5px] min-w-0 ${isWait ? "border-warn" : "border-border-subtle"}`}
    data-session-id={sid}
  >
    <div class="flex items-center gap-[6px] min-w-0">
      <span class={sessionStatusDotClass(ag)}></span>
      <strong class="flex-1 min-w-0 font-semibold text-[13px] truncate">{ag.name || ag.title || sid}</strong>
      <Badge text={`${ag.harness}:${ag.backend || "rex"}`} variant="neutral" />
      <span class="flex-none text-[11px] text-text-soft">{sessionMetaAgeText(ag)}</span>
    </div>

    <div class="text-xs text-text-soft font-mono">
      <span>{[ag.device, repoLabel, ag.git_diff_stat].filter(Boolean).join(" · ")}</span>
      {#if isWait}
        <span> · <Badge text={stBadge.label} variant={stBadge.variant} /></span>
      {/if}
    </div>

    {#if preview}
      <div class="text-text line-clamp-2 break-words text-xs">{preview}</div>
    {/if}

    <div class="flex flex-wrap items-center gap-[5px] max-[768px]:[&_.btn]:min-h-[38px]">
      {#if remoteApproveOK && ag.state === "waiting_permission"}
        <button
          type="button"
          class="btn btn-sm btn-primary"
          disabled={respondBusy}
          onclick={(ev) => {
            ev.stopPropagation();
            void handleRespond(ag, { decision: "approve" });
          }}
        >
          Approve
        </button>
        <button
          type="button"
          class="btn btn-sm btn-danger"
          disabled={respondBusy}
          onclick={(ev) => {
            ev.stopPropagation();
            void handleRespond(ag, { decision: "deny" });
          }}
        >
          Deny
        </button>
      {:else if remoteApproveOK && ag.state === "waiting_question"}
        {#each qOpts as opt, idx}
          <button
            type="button"
            class="btn btn-sm btn-primary"
            disabled={respondBusy}
            onclick={(ev) => {
              ev.stopPropagation();
              void handleRespond(ag, {
                decision: "answer",
                option_index: idx + 1,
                answer: String(opt),
              });
            }}
          >
            {String(opt)}
          </button>
        {/each}
      {/if}

      {#if linkInfo.kind === "web" && linkInfo.url}
        <a
          href={linkInfo.url}
          target="_blank"
          rel="noopener noreferrer"
          class={`btn btn-sm${isWait && !remoteApproveOK ? " btn-primary" : ""}`}
          title={linkInfo.hint}
          onclick={(ev) => {
            ev.stopPropagation();
            if (linkInfo.copyText && linkInfo.url === "https://antigravity.google.com") {
              void appStore.copyText(linkInfo.copyText);
            }
          }}
        >
          {linkInfo.label}
        </a>
      {:else if !isClosed}
        {#if hasDirectRexApp}
          <a
            href={linkInfo.appUrl}
            class="btn btn-sm"
            title={linkInfo.hint}
            onclick={(ev) => {
              ev.stopPropagation();
              openRexAppNotice(linkInfo);
            }}
          >
            {linkInfo.appLabel || linkInfo.label}
          </a>
        {:else}
          <button
            type="button"
            class={`btn btn-sm${attachOpen ? " border-accent text-accent-text bg-accent-soft" : ""}`}
            aria-expanded={attachOpen}
            title={linkInfo.hint}
            onclick={(ev) => {
              ev.stopPropagation();
              void toggleAttachBox(sid);
            }}
          >
            {linkInfo.label}
          </button>
        {/if}
      {/if}

      <button
        type="button"
        class={`btn btn-sm${detailsOpen ? " border-accent text-accent-text bg-accent-soft" : ""}`}
        aria-expanded={detailsOpen}
        onclick={(ev) => {
          ev.stopPropagation();
          void toggleDetailsBox(sid);
        }}
      >
        {detailsOpen ? "Details ▴" : "Details ▾"}
      </button>
    </div>

    {#if remoteApproveOK && ag.state === "waiting_question"}
      <form
        class="mt-1 pt-2 border-t border-border-subtle flex flex-col gap-[6px] min-w-0"
        onsubmit={(ev) => {
          ev.preventDefault();
          void submitQuestionAnswer(ag);
        }}
      >
        <div class="flex flex-col items-stretch gap-[6px] w-full min-w-0">
          <textarea
            rows={2}
            class="w-full min-w-0 min-h-[54px] max-h-[140px] px-[11px] py-2 font-sans text-[13px] leading-[1.45] rounded-[9px] resize-y overflow-y-auto box-border max-[768px]:text-[16px] max-[768px]:leading-[1.4] max-[768px]:min-h-[62px] max-[768px]:px-3 max-[768px]:py-[10px]"
            value={draftByID[sid] || ""}
            disabled={replyBusy}
            placeholder="Type answer…"
            aria-label="Answer question"
            use:initReplyTextarea={Boolean(draftByID[sid])}
            onclick={(ev) => ev.stopPropagation()}
            oninput={(ev) => {
              const ta = ev.currentTarget;
              setDraft(sid, ta.value);
              resizeTextarea(ta);
            }}
            onkeydown={(ev) => handleComposerKeydown(ev, () => submitQuestionAnswer(ag))}
          ></textarea>
          <div class="flex items-center justify-between gap-2 min-w-0">
            <button
              type="submit"
              class="btn btn-sm btn-primary flex-none ml-auto min-h-[30px] px-3 py-[5px] max-[768px]:min-h-10 max-[768px]:px-4 max-[768px]:py-2 max-[768px]:text-[13.5px]"
              disabled={replyBusy}
            >
              Send
            </button>
          </div>
        </div>
        <div></div>
      </form>
    {:else if !isWait && fuHint.canReply}
      <form
        class="mt-1 pt-2 border-t border-border-subtle flex flex-col gap-[6px] min-w-0"
        onsubmit={(ev) => {
          ev.preventDefault();
          void submitFollowUp(ag);
        }}
      >
        <div class="flex flex-col items-stretch gap-[6px] w-full min-w-0">
          <textarea
            rows={2}
            class="w-full min-w-0 min-h-[54px] max-h-[140px] px-[11px] py-2 font-sans text-[13px] leading-[1.45] rounded-[9px] resize-y overflow-y-auto box-border max-[768px]:text-[16px] max-[768px]:leading-[1.4] max-[768px]:min-h-[62px] max-[768px]:px-3 max-[768px]:py-[10px]"
            value={draftByID[sid] || ""}
            disabled={replyBusy}
            placeholder="Reply to session…"
            aria-label={`Follow-up prompt for ${ag.name || sid}`}
            use:initReplyTextarea={Boolean(draftByID[sid])}
            onclick={(ev) => ev.stopPropagation()}
            oninput={(ev) => {
              const ta = ev.currentTarget;
              setDraft(sid, ta.value);
              resizeTextarea(ta);
            }}
            onkeydown={(ev) => handleComposerKeydown(ev, () => submitFollowUp(ag))}
          ></textarea>
          <div class="flex items-center justify-between gap-2 min-w-0">
            {#if fuHint.modeLabel}
              <span class="min-w-0 truncate text-[11px] text-text-soft" title={fuHint.modeLabel}>
                {fuHint.modeLabel}
              </span>
            {/if}
            <button
              type="submit"
              class="btn btn-sm btn-primary flex-none ml-auto min-h-[30px] px-3 py-[5px] max-[768px]:min-h-10 max-[768px]:px-4 max-[768px]:py-2 max-[768px]:text-[13.5px]"
              disabled={replyBusy}
            >
              Send
            </button>
          </div>
        </div>
        <div>
          {#if replyErr}
            <CapErrorBanner error={replyErr} />
          {/if}
        </div>
      </form>
    {/if}

    {#if attachOpen}
      {@render attachBox(linkInfo)}
    {/if}

    {#if detailsOpen}
      {@const lastText = ag.last_digest?.final_assistant || ""}
      {@const artLoading = Boolean(artifactLoadingByID[sid])}
      {@const artErr = artifactErrorByID[sid]}
      {@const artEntry = artifactPreviewByID[sid]}
      <div class="mt-1 pt-2 border-t border-border-subtle flex flex-col gap-[6px] min-w-0">
        {#if !isClosed && (linkInfo.rexTarget || linkInfo.kind === "terminal")}
          {@render attachBox(linkInfo)}
        {/if}

        {#if lastText}
          <div class="min-w-0 max-w-full px-[11px] py-[9px] rounded-[8px] border border-border-subtle bg-surface text-[13px] leading-[1.5] wrap-anywhere [&_.chat-h1]:text-[15px] [&_.chat-h2]:text-[14px] [&_.chat-h3]:text-[13px] [&_.chat-h4]:text-[13px] [&_.chat-h5]:text-[13px] [&_.chat-h6]:text-[13px] [&_.chat-code-wrap_.code-block]:text-[11.5px] [&_.chat-code-wrap_.code-block]:px-[10px] [&_.chat-code-wrap_.code-block]:py-2 max-[768px]:px-3 max-[768px]:py-[10px] max-[768px]:text-[13.5px] max-[768px]:leading-[1.55] mt-1">
            <ChatMarkdown content={lastText} />
          </div>
        {/if}

        <div class="flex flex-wrap items-center gap-[6px] mt-1">
          <button
            type="button"
            class="btn btn-sm"
            onclick={() => void readArtifact(sid, "kind=transcript&final_only=1", "markdown")}
          >
            Final Reply
          </button>
          <button
            type="button"
            class="btn btn-sm"
            onclick={() => void readArtifact(sid, "kind=git_diff", "diff")}
          >
            Git Diff
          </button>
          {#if onAskInChat}
            <button
              type="button"
              class="btn btn-sm btn-primary"
              onclick={() => void onAskInChat(ag)}
            >
              Ask in Chat
            </button>
          {/if}
          <button
            type="button"
            class="btn btn-sm"
            onclick={() =>
              void openAgentInspectModal(sid, () => refresh({ includeClosed: showClosed }))}
          >
            Inspect
          </button>
          {#if !isClosed}
            <button
              type="button"
              class="btn btn-sm btn-danger"
              onclick={() =>
                void closeSession(ag, () => refresh({ includeClosed: showClosed }))}
            >
              Close
            </button>
          {/if}
        </div>

        <div class="mt-1">
          {#if artLoading}
            <div class="text-xs text-text-soft">Reading from node…</div>
          {:else if artErr}
            <CapErrorBanner error={artErr} />
          {:else if artEntry}
            {#if artEntry.kind === "markdown"}
              <div class="min-w-0 max-w-full px-[11px] py-[9px] rounded-[8px] border border-border-subtle bg-surface text-[13px] leading-[1.5] wrap-anywhere [&_.chat-h1]:text-[15px] [&_.chat-h2]:text-[14px] [&_.chat-h3]:text-[13px] [&_.chat-h4]:text-[13px] [&_.chat-h5]:text-[13px] [&_.chat-h6]:text-[13px] [&_.chat-code-wrap_.code-block]:text-[11.5px] [&_.chat-code-wrap_.code-block]:px-[10px] [&_.chat-code-wrap_.code-block]:py-2 max-[768px]:px-3 max-[768px]:py-[10px] max-[768px]:text-[13.5px] max-[768px]:leading-[1.55]">
                <ChatMarkdown content={artEntry.text} />
              </div>
            {:else}
              <pre
                class="font-mono text-xs leading-[1.45] bg-code-bg border border-border rounded-[6px] px-3 py-[10px] whitespace-pre-wrap wrap-anywhere break-words overflow-x-auto min-w-0 max-w-full m-0"
              >{artEntry.text}</pre>
            {/if}
          {/if}
        </div>
      </div>
    {/if}
  </article>
{/snippet}

<div class={active ? "flex-1 basis-0 min-h-0 flex flex-col" : "hidden"}>
  <div class={spawnOpen ? "px-3 py-[10px] border-b border-border bg-surface-alt max-h-[68%] overflow-y-auto" : "hidden"}>
    {#if spawnOpen}
      {#if spawnMetaLoading && !spawnMeta}
        <div class="text-xs text-text-soft">Loading devices and repos…</div>
      {:else if spawnMetaError && !spawnMeta}
        <CapErrorBanner error={spawnMetaError} />
      {:else if spawnMeta}
        <form
          class="grid min-w-0 bg-surface border border-border-subtle rounded-[12px] px-3 py-[11px] gap-[10px] shadow-card"
          onsubmit={(ev) => void handleSpawnSubmit(ev)}
        >
          <div class="flex flex-wrap items-center justify-between gap-[6px]">
            <strong class="text-xs">Quick Spawn</strong>
            <button
              type="button"
              class="btn btn-sm btn-ghost"
              onclick={() => setSpawnOpen(false)}
            >
              Cancel
            </button>
          </div>

          <div class="flex flex-col gap-[5px] min-w-0">
            <div class="flex items-center justify-between gap-2">
              <span class="text-[10.5px] font-bold tracking-[0.05em] text-text-soft">MACHINE</span>
              <span class="text-[11px] text-text-muted font-mono">{spawnOnlineCount}/{spawnDevices.length} online</span>
            </div>
            <div class="flex flex-nowrap gap-[6px] overflow-x-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden pb-px">
              {#if spawnAutoAllowed}
                {@const poolCount = spawnDefaultDevices.length || spawnDevices.length}
                <button
                  type="button"
                  class={`inline-flex items-center gap-[6px] flex-none whitespace-nowrap px-[10px] py-[5px] rounded-[8px] border [font:inherit] text-xs cursor-pointer transition-[background-color,border-color,color] duration-140 max-[768px]:min-h-9 ${selectedDevice === "" ? "bg-accent-soft border-[color-mix(in_srgb,var(--accent)_55%,var(--border-strong))] text-text font-semibold" : "border-border-subtle bg-bg text-text-muted font-medium hover:bg-surface-alt hover:border-border-strong hover:text-text"}`}
                  onclick={() => selectDevice("")}
                >
                  <span>Auto</span>
                  <span class={`text-[11px] font-mono ${selectedDevice === "" ? "text-accent-text" : "text-text-soft"}`}>
                    {poolCount}
                  </span>
                </button>
              {/if}
              {#each spawnDevices as dev}
                {@const node = spawnNodes.find((n) => n.device === dev)}
                {@const count = node?.live_sessions || 0}
                {@const online = Boolean(node?.online)}
                <button
                  type="button"
                  class={`inline-flex items-center gap-[6px] flex-none whitespace-nowrap px-[10px] py-[5px] rounded-[8px] border [font:inherit] text-xs cursor-pointer transition-[background-color,border-color,color] duration-140 max-[768px]:min-h-9 ${selectedDevice === dev ? "bg-accent-soft border-[color-mix(in_srgb,var(--accent)_55%,var(--border-strong))] text-text font-semibold" : "border-border-subtle bg-bg text-text-muted font-medium hover:bg-surface-alt hover:border-border-strong hover:text-text"}`}
                  onclick={() => selectDevice(dev)}
                >
                  <span class={`w-[7px] h-[7px] rounded-full flex-none ${online ? "bg-ok" : "bg-text-soft"}`}></span>
                  <span>{dev}</span>
                  <span class={`text-[11px] font-mono ${selectedDevice === dev ? "text-accent-text" : "text-text-soft"}`}>
                    {count}
                  </span>
                </button>
              {/each}
            </div>
          </div>

          <div class="flex flex-col gap-[5px] min-w-0">
            <div class="flex items-center justify-between gap-2">
              <span class="text-[10.5px] font-bold tracking-[0.05em] text-text-soft">DIRECTORY</span>
              <span class="text-[11px] text-text-muted font-mono">
                {selectedDevice ? `on ${selectedDevice}` : "auto pool"}
              </span>
            </div>
            <div
              class={spawnRepoSuggestions.length === 0
                ? "hidden"
                : "grid grid-cols-[repeat(auto-fill,minmax(145px,1fr))] gap-[6px] max-h-[156px] overflow-y-auto"}
            >
              {#each spawnRepoSuggestions.slice(0, 8) as s (s.value)}
                {@const repoActive = repoValue.trim() === s.value}
                <button
                  type="button"
                  class={`flex flex-col items-start gap-0.5 min-w-0 px-[9px] py-[6px] rounded-[8px] border text-text [font:inherit] text-left cursor-pointer transition-[background-color,border-color] duration-140 max-[768px]:min-h-9 ${repoActive ? "bg-accent-soft border-accent" : "border-border-subtle bg-bg hover:bg-surface-alt hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))]"}`}
                  title={s.detail}
                  onclick={() => selectRepoSuggestion(s.value)}
                >
                  <span class="flex items-center justify-between gap-[6px] w-full min-w-0">
                    <span class={`text-[12.5px] font-semibold truncate ${repoActive ? "text-accent-text" : "text-text"}`}>
                      {s.name}
                    </span>
                    {#if !selectedDevice && s.devices.length > 0}
                      <span class="text-[10.5px] font-mono text-text-soft flex-[0_1_auto] truncate">
                        {s.devices.join(", ")}
                      </span>
                    {/if}
                  </span>
                  {#if s.pathHint}
                    <span class="text-[10.5px] font-mono text-text-muted w-full truncate">{s.pathHint}</span>
                  {/if}
                </button>
              {/each}
            </div>
            <div
              class={spawnRepoSuggestions.length > 0
                ? "hidden"
                : "px-2 py-[6px] rounded-[8px] border border-dashed border-border bg-bg text-xs text-text-soft"}
            >
              {selectedDevice
                ? `No recent directories on ${selectedDevice} — enter a path below.`
                : "No recorded directories yet — enter a path below."}
            </div>
            <div>
              <input
                type="text"
                class="w-full text-[12.5px] max-[768px]:text-[16px]"
                list={repoDatalistId}
                value={repoValue}
                placeholder={selectedDevice
                  ? `Path on ${selectedDevice} (e.g. fleet or ~/...)`
                  : "Repo name or ~/path"}
                aria-label="Repository or directory"
                oninput={(ev) => {
                  const val = ev.currentTarget.value;
                  repoValue = val;
                  savedRepoMap = {
                    ...savedRepoMap,
                    [deviceRepoKey(selectedDevice)]: val.trim(),
                  };
                }}
              />
              <datalist id={repoDatalistId}>
                {#each spawnRepoSuggestions as s (s.value)}
                  <option value={s.value} label={s.label || s.detail || undefined}></option>
                {/each}
              </datalist>
            </div>
          </div>

          <div class="flex flex-col gap-[5px] min-w-0">
            <div class="flex items-center justify-between gap-2">
              <span class="text-[10.5px] font-bold tracking-[0.05em] text-text-soft">AGENT</span>
            </div>
            <fieldset
              class="m-0 grid grid-cols-3 gap-1 p-[3px] rounded-[9px] bg-bg border border-border"
              aria-label="Agent harness"
            >
              {#each [
                ["claude", "Claude"],
                ["agy", "Agy"],
                ["codex", "Codex"],
              ] as const as [val, label]}
                <button
                  type="button"
                  class={`border-0 rounded-[6px] px-2 py-[5px] [font:inherit] text-[12.5px] cursor-pointer transition-[background-color,color] duration-140 max-[768px]:min-h-9 ${selectedHarness === val ? "bg-surface text-accent-text font-semibold shadow-btn" : "bg-transparent text-text-muted font-medium hover:text-text"}`}
                  aria-pressed={selectedHarness === val ? "true" : "false"}
                  onclick={() => selectHarness(val)}
                >
                  {label}
                </button>
              {/each}
            </fieldset>
          </div>

          <div class="flex flex-col gap-[5px] min-w-0">
            <div class="flex items-center justify-between gap-2">
              <span class="text-[10.5px] font-bold tracking-[0.05em] text-text-soft">PROMPT</span>
            </div>
            <textarea
              rows={2}
              class="max-[768px]:text-[16px]"
              bind:value={promptValue}
              placeholder="Optional prompt (blank = interactive session)…"
              aria-label="Initial prompt"
            ></textarea>
          </div>

          <div>
            {#if spawnSubmitError}
              <CapErrorBanner error={spawnSubmitError} />
            {/if}
          </div>

          <div class="flex flex-wrap items-center justify-between gap-[6px]">
            <details class="m-0 border border-border-subtle rounded-[12px] bg-surface shadow-card px-[14px] py-3 [&>summary]:cursor-pointer [&>summary]:font-semibold [&>summary]:text-[13px] [&>summary]:text-text">
              <summary class="text-xs text-text-soft">Advanced</summary>
              <div class="grid grid-cols-2 max-[420px]:grid-cols-1 gap-2 mt-1">
                <Field label="Backend">
                  {#snippet children(id)}
                    <select {id} class="max-[768px]:text-[16px]" bind:value={backendValue} aria-label="Backend">
                      <option value="auto">Auto (provider default)</option>
                      <option value="rex">Rex</option>
                      <option value="tmux">tmux</option>
                      <option value="app">Antigravity App</option>
                    </select>
                  {/snippet}
                </Field>
                <Field label="Policy">
                  {#snippet children(id)}
                    <select {id} class="max-[768px]:text-[16px]" bind:value={policyValue} aria-label="Permission policy">
                      <option value="">Default ({spawnCfg.default_policy || "auto"})</option>
                      <option value="auto">Auto</option>
                      <option value="bypass">Bypass</option>
                      <option value="safe">Safe</option>
                    </select>
                  {/snippet}
                </Field>
                <Field label="Routing Strategy">
                  {#snippet children(id)}
                    <select {id} class="max-[768px]:text-[16px]" bind:value={strategyValue} aria-label="Routing strategy">
                      <option value="">Default ({spawnCfg.default_strategy || "least_agents"})</option>
                      <option value="least_agents">Least agents</option>
                      <option value="round_robin">Round-robin</option>
                    </select>
                  {/snippet}
                </Field>
                <Field label="Session Name">
                  {#snippet children(id)}
                    <input
                      {id}
                      type="text"
                      class="max-[768px]:text-[16px]"
                      bind:value={nameValue}
                      placeholder="auto-generated if blank"
                      aria-label="Session name"
                    />
                  {/snippet}
                </Field>
              </div>
            </details>
            <button
              type="submit"
              class="btn btn-sm btn-primary"
              disabled={spawnSubmitting}
            >
              Spawn
            </button>
          </div>
        </form>
      {/if}
    {/if}
  </div>

  <div class="px-3 py-2 border-b border-border flex flex-col gap-[6px]">
    <div class="flex flex-wrap items-center gap-1">
      {#each [
        ["all", `All (${filterCounts.all})`],
        ["waiting", `Waiting (${filterCounts.waiting})`],
        ["working", `Working (${filterCounts.working})`],
        ["idle", `Idle (${filterCounts.idle})`],
      ] as const as [id, label]}
        <button
          type="button"
          class={`px-3 py-[5px] rounded-full border text-xs font-medium cursor-pointer transition-[background-color,border-color,color,box-shadow] duration-140 ${stateFilter === id ? "bg-accent border-accent text-accent-fg shadow-btn" : "border-border-subtle bg-surface text-text-muted hover:bg-surface-alt hover:border-[color-mix(in_srgb,var(--accent)_42%,var(--border-strong))] hover:text-text"}`}
          onclick={() => {
            stateFilter = id;
          }}
        >
          {label}
        </button>
      {/each}
    </div>
    <input
      type="search"
      class={showSearch
        ? "w-full px-[10px] py-[6px] rounded-[6px] border border-border-strong bg-bg text-text [font:inherit] text-[13px] max-[768px]:text-[16px]"
        : "hidden"}
      bind:value={filterQuery}
      placeholder="Filter sessions…"
      aria-label="Filter sessions"
    />
  </div>

  <div
    bind:this={listEl}
    class="flex-1 basis-0 min-h-0 overflow-y-auto [overflow-anchor:none] px-3 pt-[10px] pb-[18px] flex flex-col gap-2"
    onfocusout={handleListFocusOut}
  >
    {#if loading && !loadedOnce}
      <div class="text-xs text-text-soft">Loading sessions…</div>
    {:else}
      {#if loadError}
        <div class="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 px-[14px] py-[10px] rounded-[10px] border border-[color-mix(in_srgb,currentColor_24%,transparent)] text-xs bg-danger-bg text-danger-text">
          {loadError}
        </div>
      {/if}

      {#each sections as sec (sec.heading)}
        <div class="text-[11px] font-semibold tracking-[0.04em] mt-1 text-text-soft">
          {sec.heading} ({sec.items.length})
        </div>
        {#each sec.items as ag (ag.session_id)}
          {@render sessionCard(ag)}
        {/each}
      {/each}

      {#if sections.length === 0 && loadedOnce}
        <div class="text-xs text-text-soft">
          {filterQuery || stateFilter !== "all"
            ? "No matching live sessions."
            : "No live agent sessions. Click + Spawn to launch one."}
        </div>
      {/if}

      <button
        type="button"
        class="border-0 bg-transparent text-left px-0.5 py-[6px] cursor-pointer [font:inherit] text-xs text-text-soft"
        onclick={toggleShowClosed}
      >
        {showClosed ? "▾" : "▸"} Closed{closedLoaded ? ` (${closedSessions.length})` : ""}
      </button>

      {#if showClosed}
        {#each filteredClosed as ag (ag.session_id)}
          {@render sessionCard(ag)}
        {/each}
      {/if}
    {/if}
  </div>
</div>
