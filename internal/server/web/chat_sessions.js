import {
  api,
  badge,
  buildRepoSuggestions,
  clear,
  confirmDialog,
  copyText,
  el,
  fetchPathsCatalog,
  field,
  formatDuration,
  populateDatalist,
  relTime,
  toast,
} from "./lib.js";
import {
  bucketAgentSessions,
  openAgentInspectModal,
  renderCapErrorBox,
  respondToPendingSession,
  sessionCaps,
} from "./agents.js";
import {
  canRemoteApproveAgent,
  formatAttentionStateBadge,
  formatSessionLatestText,
} from "./inbox.js";
import { renderMarkdownDOM } from "./chat_markdown.js";

export const QUICK_SPAWN_HARNESS_STORAGE_KEY = "fleet_quick_spawn_harness";
export const QUICK_SPAWN_REPO_STORAGE_KEY = "fleet_quick_spawn_repo";
export const QUICK_SPAWN_DEVICE_STORAGE_KEY = "fleet_quick_spawn_device";
export const QUICK_SPAWN_REPO_MAP_STORAGE_KEY = "fleet_quick_spawn_repo_by_device";

function loadSavedRepoByDevice(storage) {
  if (!storage || typeof storage.getItem !== "function") {
    return {};
  }
  try {
    const raw = storage.getItem(QUICK_SPAWN_REPO_MAP_STORAGE_KEY);
    if (!raw) {
      return {};
    }
    const parsed = JSON.parse(raw);
    return parsed && typeof parsed === "object" && !Array.isArray(parsed) ? parsed : {};
  } catch {
    return {};
  }
}

function saveSavedRepoByDevice(storage, map) {
  if (!storage || typeof storage.setItem !== "function") {
    return;
  }
  try {
    storage.setItem(QUICK_SPAWN_REPO_MAP_STORAGE_KEY, JSON.stringify(map || {}));
  } catch {
    // Ignore quota/storage failures.
  }
}

function extractRepoBasename(pathStr) {
  const parts = String(pathStr || "")
    .trim()
    .split(/[\\/]+/)
    .filter(Boolean);
  return parts.length > 0 ? parts[parts.length - 1] : "";
}

/**
 * Build directory suggestions strictly scoped to the chosen machine (or pooled for Auto).
 */
export function buildQuickSpawnRepos(
  catalog,
  { device = "", defaultDevices = [], deviceConfigs = {} } = {},
) {
  const entries = (catalog && Array.isArray(catalog.paths) ? catalog.paths : []).filter(
    (p) => p && p.path,
  );
  const selectedDev = String(device || "").trim();

  if (!selectedDev) {
    return buildRepoSuggestions(catalog, defaultDevices, deviceConfigs).map((item) => {
      const name = String(item.repo || "").trim() || extractRepoBasename(item.value) || item.value;
      const rawPath = String(item.value || "").trim();
      const pathHint = rawPath !== name ? rawPath : "";
      return {
        value: item.value,
        name,
        pathHint,
        label: name,
        detail: item.detail || item.value,
        devices: Array.isArray(item.devices) ? item.devices : [],
        last_seen: item.last_seen || "",
        use_count: item.use_count || 1,
      };
    });
  }

  const devHasWS = Boolean(deviceConfigs[selectedDev] && deviceConfigs[selectedDev].workspace_dir);
  const byValue = new Map();
  for (const p of entries) {
    if (p.device !== selectedDev) {
      continue;
    }
    const val = String((devHasWS && p.subpath) || p.tilde_path || p.path || "").trim();
    if (!val) {
      continue;
    }
    const name = String(p.repo || "").trim() || extractRepoBasename(val) || val;
    const fullPath = String(p.tilde_path || p.path || val).trim();
    const pathHint = fullPath !== name ? fullPath : "";
    const existing = byValue.get(val);
    if (!existing) {
      byValue.set(val, {
        value: val,
        name,
        pathHint,
        label: name,
        detail: fullPath,
        devices: [selectedDev],
        last_seen: p.last_seen || "",
        use_count: p.use_count || 1,
      });
    } else {
      existing.use_count += p.use_count || 1;
      if ((p.last_seen || "") > existing.last_seen) {
        existing.last_seen = p.last_seen || "";
      }
      if (!existing.pathHint && pathHint) {
        existing.pathHint = pathHint;
      }
    }
  }

  return Array.from(byValue.values()).sort((a, b) => {
    if (a.last_seen !== b.last_seen) {
      return a.last_seen > b.last_seen ? -1 : 1;
    }
    if (a.use_count !== b.use_count) {
      return b.use_count - a.use_count;
    }
    return a.name.localeCompare(b.name);
  });
}

function defaultStorage() {
  try {
    return typeof localStorage !== "undefined" ? localStorage : null;
  } catch {
    return null;
  }
}

function defaultNavigator() {
  try {
    return typeof navigator !== "undefined" ? navigator : null;
  } catch {
    return null;
  }
}

function isNodeDescendant(root, target) {
  if (!root || !target) {
    return false;
  }
  if (typeof root.contains === "function") {
    return root.contains(target);
  }
  let cur = target;
  while (cur) {
    if (cur === root) {
      return true;
    }
    cur = cur.parentNode;
  }
  return false;
}

/**
 * Detect client OS platform for provider deep links (handles iPadOS desktop-mode UA).
 */
export function detectClientPlatform(nav = defaultNavigator()) {
  if (!nav || typeof nav !== "object") {
    return "other";
  }
  const ua = String(nav.userAgent || "");
  const plat = String(nav.platform || "");
  const maxTouch = Number(nav.maxTouchPoints || 0);
  if (/Android/i.test(ua)) {
    return "android";
  }
  if (/iPad|iPhone|iPod/i.test(ua) || ((/Macintosh|MacIntel/i.test(ua) || /MacIntel/i.test(plat)) && maxTouch > 1)) {
    return "ios";
  }
  if (/Macintosh|Mac OS X|MacIntel/i.test(ua) || /Mac/i.test(plat)) {
    return "macos";
  }
  return "other";
}

function hasControlChars(s) {
  for (let i = 0; i < s.length; i += 1) {
    const code = s.charCodeAt(i);
    if (code < 32 || code === 127) {
      return true;
    }
  }
  return false;
}

/**
 * Validate external deep-link URLs (https://, ssh://, rexpocket://open, and rex://).
 */
export function sanitizeExternalHref(raw) {
  const trimmed = String(raw || "").trim();
  if (!trimmed || hasControlChars(trimmed)) {
    return "";
  }
  try {
    const u = new URL(trimmed);
    const proto = String(u.protocol || "").toLowerCase();
    if (proto === "https:" || proto === "ssh:") {
      return u.hostname ? u.toString() : "";
    }
    if (proto === "rexpocket:") {
      return u.hostname.toLowerCase() === "open" ? u.toString() : "";
    }
    if (proto === "rex:") {
      return u.toString();
    }
    return "";
  } catch {
    return "";
  }
}

/**
 * Build a sanitized rexpocket://open deep-link URL targeting a host/session/block.
 */
export function buildRexPocketHref({ host = "", device = "", session = "", block = "" } = {}) {
  const h = String(host || "").trim();
  const d = String(device || "").trim();
  const s = String(session || "").trim();
  const b = String(block || "").trim();
  const targetHost = h || d;
  if (!targetHost) {
    return "";
  }
  const params = new URLSearchParams();
  params.set("host", targetHost);
  if (d && d !== targetHost) {
    params.set("device", d);
  }
  if (s) {
    params.set("session", s);
  }
  if (b) {
    params.set("block", b);
  }
  return sanitizeExternalHref(`rexpocket://open?${params.toString()}`);
}

function buildSSHAttachCommand(session, deviceHost) {
  const dev = String((session && session.device) || "").trim();
  const host = String(deviceHost || dev || "host").trim();
  const rawHarness = String((session && session.harness) || "claude").trim().toLowerCase();
  const cliHarness = rawHarness === "antigravity" ? "agy" : rawHarness;
  const target = String((session && (session.name || session.session_id)) || "").trim();
  if (!target) {
    return `ssh ${host}`;
  }
  return `ssh ${host} -t 'fleet session ${cliHarness} attach ${target}'`;
}

function buildRexAppLink(platform, rexPocketUrl, rexAppUrl) {
  if (platform === "android") {
    return { appUrl: rexPocketUrl, appLabel: rexPocketUrl ? "RexPocket ↗" : "", appName: "RexPocket" };
  }
  if (platform === "ios" || platform === "macos") {
    return { appUrl: rexAppUrl, appLabel: "Rex ↗", appName: "Rex" };
  }
  return { appUrl: rexPocketUrl, appLabel: rexPocketUrl ? "RexPocket ↗" : "", appName: "Rex / RexPocket" };
}

/**
 * Resolve provider-specific Open-in-App deep link and fallback attach metadata.
 */
export function resolveSessionDeepLink(session, deviceIPMap = {}, opts = {}) {
  const s = session || {};
  const caps = sessionCaps(s);
  const remoteUI = String(caps.remote_ui || "none").trim().toLowerCase();
  const platform = String((opts && opts.platform) || detectClientPlatform()).trim().toLowerCase();
  const backend = String(s.backend || "").trim().toLowerCase();
  const device = String(s.device || "").trim();
  const deviceIP = String((deviceIPMap && deviceIPMap[device]) || "").trim();
  const sshHref = deviceIP ? sanitizeExternalHref(`ssh://${deviceIP}`) : "";
  const sshAttachCmd = buildSSHAttachCommand(s, deviceIP || device);
  const remoteURL = sanitizeExternalHref(s.remote_url);
  const rexHost = deviceIP || device;
  const rexSession = String(s.rex_session || "").trim();
  const rexBlock = String(s.rex_block || "").trim();
  const rexPocketUrl = buildRexPocketHref({ host: rexHost, device, session: rexSession, block: rexBlock });
  const rexAppUrl = sanitizeExternalHref("rex://");
  const hasRexMetadata = remoteUI === "rex_terminal" || (backend === "rex" && Boolean(rexHost || rexSession || rexBlock));
  const rexTarget = hasRexMetadata
    ? { host: rexHost, device, session: rexSession, block: rexBlock, rexPocketUrl, rexAppUrl }
    : null;
  const rexAppLink = rexTarget ? buildRexAppLink(platform, rexPocketUrl, rexAppUrl) : { appUrl: "", appLabel: "" };

  switch (remoteUI) {
    case "antigravity_app_web":
      return {
        kind: "web",
        platform,
        label: "Antigravity ↗",
        appUrl: "",
        appLabel: "",
        url: remoteURL || "https://antigravity.google.com",
        copyText: String(s.full_raw_id || s.title || s.name || s.session_id || "").trim(),
        hint: "Opens Antigravity App/Web (conversation ID copied on fallback).",
        rexTarget: null,
      };
    case "claude_remote_control":
      return {
        kind: "web",
        platform,
        label: remoteURL ? "Claude RC ↗" : "Claude Code ↗",
        appUrl: rexAppLink.appUrl,
        appLabel: rexAppLink.appLabel,
        url: remoteURL || "https://claude.ai/code",
        copyText: sshAttachCmd,
        hint: remoteURL
          ? "Opens captured Claude Remote Control session link (routes to Claude app on Android/iOS)."
          : "Opens claude.ai/code Remote Control list (session URL pending capture).",
        rexTarget,
      };
    case "codex_remote_control":
      return {
        kind: "web",
        platform,
        label: "Codex RC ↗",
        appUrl: rexAppLink.appUrl,
        appLabel: rexAppLink.appLabel,
        url: remoteURL || "https://chatgpt.com",
        copyText: sshAttachCmd,
        hint: "Opens ChatGPT / Codex Remote Control.",
        rexTarget,
      };
    case "rex_terminal": {
      let hint = "Open in Rex / RexPocket or copy SSH attach command.";
      if (platform === "android") {
        hint = "Opens host & session in RexPocket (requires rexpocket:// intent filter) or copy SSH attach.";
      } else if (platform === "ios") {
        hint = "Opens the official Rex app on iPad/iOS (no session URL path yet; select host & session below).";
      } else if (platform === "macos") {
        hint = "Opens the official Rex app on macOS, or copy the SSH attach command.";
      }
      return {
        kind: "terminal",
        platform,
        label: platform === "android" ? "RexPocket" : platform === "ios" ? "Rex" : "Rex / SSH",
        appUrl: rexAppLink.appUrl,
        appLabel: rexAppLink.appLabel,
        url: sshHref,
        copyText: sshAttachCmd,
        hint,
        rexTarget,
      };
    }
    default:
      return {
        kind: "terminal",
        platform,
        label: "Attach",
        appUrl: "",
        appLabel: "",
        url: sshHref,
        copyText: sshAttachCmd,
        hint: "Copy SSH attach command or open ssh:// URI.",
        rexTarget: null,
      };
  }
}

/**
 * Format an immediate chat prompt referencing a Fleet session for Ask in Chat.
 */
export function formatAskInChatPrompt(session) {
  const s = session || {};
  const label = s.name || s.title || s.session_id || "session";
  const target = s.device && s.name ? `${s.device}/${s.name}` : s.session_id || label;
  const repoPart = s.repo ? ` in ${s.repo}${s.branch ? `@${s.branch}` : ""}` : "";
  const latest = formatSessionLatestText(s);
  const tail = latest ? ` Latest: ${latest.slice(0, 180)}` : "";
  return `Check Fleet session ${target} (${s.harness || "agent"}:${s.backend || "rex"}, state=${s.state || "unknown"}${repoPart}, id=${s.session_id || ""}).${tail}`;
}

/**
 * Compute combined unified drawer badge count and highest-priority status tone.
 */
export function summarizeDrawerBadge({ topics = [], sessions = null, overviewAgents = null } = {}) {
  const ongoingTopics = (Array.isArray(topics) ? topics : []).filter(
    (t) => t && (t.status === "ongoing" || !t.status),
  );
  const topicsCount = ongoingTopics.length;
  const topicsNeeds = ongoingTopics.some((t) => t.attention_state === "needs_user");
  const topicsRunning = ongoingTopics.some(
    (t) => t.attention_state === "running" || t.attention_state === "queued",
  );

  let sessionsCount = 0;
  let sessionsNeeds = false;
  let sessionsRunning = false;
  if (Array.isArray(sessions)) {
    const live = sessions.filter((s) => s && s.live && s.state !== "closed" && s.state !== "exited");
    sessionsCount = live.length;
    sessionsNeeds = live.some(
      (s) => s.state === "waiting_permission" || s.state === "waiting_question",
    );
    sessionsRunning = live.some((s) => s.state === "working" || s.state === "waiting_process");
  } else if (overviewAgents && typeof overviewAgents === "object") {
    sessionsCount = Number(overviewAgents.live || 0);
    sessionsNeeds = Number(overviewAgents.waiting || 0) > 0;
    sessionsRunning =
      Number(overviewAgents.working || 0) > 0 || Number(overviewAgents.waiting_process || 0) > 0;
  }

  let sessionsTone = "none";
  if (sessionsNeeds) {
    sessionsTone = "needs";
  } else if (sessionsRunning) {
    sessionsTone = "running";
  } else if (sessionsCount > 0) {
    sessionsTone = "open";
  }

  let tone = "none";
  if (topicsNeeds || sessionsNeeds) {
    tone = "needs";
  } else if (topicsRunning || sessionsRunning) {
    tone = "running";
  } else if (topicsCount > 0 || sessionsCount > 0) {
    tone = "open";
  }

  return {
    count: topicsCount + sessionsCount,
    tone,
    topicsCount,
    sessionsCount,
    sessionsTone,
  };
}

/**
 * Determine whether quick follow-up is supported right now and describe its delivery mode.
 */
export function formatFollowUpHint(session) {
  const s = session || {};
  const st = String(s.state || "").toLowerCase();
  if (!s.live || st === "closed" || st === "exited") {
    return { canReply: false, modeLabel: "closed", reason: "Session is closed" };
  }
  if (st === "waiting_permission" || st === "waiting_question") {
    return { canReply: false, modeLabel: "waiting", reason: "Waiting on approval or answer" };
  }
  const caps = sessionCaps(s);
  if (st === "working") {
    if (caps.steer_mid_turn && caps.steer_mid_turn.ok) {
      return { canReply: true, modeLabel: "steer / queue", reason: "" };
    }
    if (caps.queue_while_busy && caps.queue_while_busy.ok) {
      return { canReply: true, modeLabel: "will queue", reason: "" };
    }
    return {
      canReply: false,
      modeLabel: "busy",
      reason: (caps.queue_while_busy && caps.queue_while_busy.reason) || "Busy mid-turn",
    };
  }
  if (caps.follow_up_idle && caps.follow_up_idle.ok) {
    return { canReply: true, modeLabel: `will wake (${caps.follow_up_idle.via || "idle"})`, reason: "" };
  }
  return {
    canReply: false,
    modeLabel: "unavailable",
    reason: (caps.follow_up_idle && caps.follow_up_idle.reason) || "Follow-up unsupported",
  };
}

/**
 * Filter drawer sessions by state chip ("all" | "waiting" | "working" | "idle") and search text.
 */
export function filterDrawerSessions(sessions, { stateFilter = "all", query = "" } = {}) {
  const list = Array.isArray(sessions) ? sessions : [];
  const f = String(stateFilter || "all").toLowerCase();
  const q = String(query || "").trim().toLowerCase();
  return list.filter((s) => {
    if (!s) {
      return false;
    }
    const isWait = s.state === "waiting_permission" || s.state === "waiting_question";
    const isWork = s.state === "working" || s.state === "waiting_process";
    const isIdle = !isWait && !isWork && s.live && s.state !== "closed" && s.state !== "exited";
    if (f === "waiting" && !isWait) {
      return false;
    }
    if (f === "working" && !isWork) {
      return false;
    }
    if (f === "idle" && !isIdle) {
      return false;
    }
    if (!q) {
      return true;
    }
    return [s.name, s.title, s.summary, s.repo, s.branch, s.device, s.harness, s.backend, s.session_id].some((v) =>
      String(v || "").toLowerCase().includes(q),
    );
  });
}

function sessionStatusDotClass(s) {
  if (!s || !s.live || s.state === "closed" || s.state === "exited") {
    return "topic-dot topic-dot-archived";
  }
  if (s.state === "waiting_permission" || s.state === "waiting_question") {
    return "topic-dot topic-dot-needs";
  }
  if (s.state === "working" || s.state === "waiting_process") {
    return "topic-dot topic-dot-running";
  }
  return "topic-dot topic-dot-open";
}

function sessionMetaAgeText(s) {
  const isWait = s && (s.state === "waiting_permission" || s.state === "waiting_question");
  const secs = isWait && typeof s.waiting_seconds === "number" ? s.waiting_seconds : s.state_age_seconds;
  if (typeof secs === "number" && secs > 0) {
    return formatDuration(secs);
  }
  return relTime(s && s.updated_at);
}

/**
 * Create the Sessions pane embedded inside the unified chat drawer.
 */
export function createSessionsDrawerPane({
  onAskInChat = null,
  onBadgeChange = null,
  onSpawnToggleChange = null,
  signal = null,
  storage = defaultStorage(),
  platform = "",
} = {}) {
  const resolvedPlatform = String(platform || detectClientPlatform()).trim().toLowerCase();
  let sessions = [];
  let closedSessions = [];
  let loadedOnce = false;
  let loading = false;
  let loadError = "";
  let showClosed = false;
  let closedLoaded = false;
  let spawnOpen = false;
  let spawnMeta = null;
  let spawnMetaPromise = null;
  let deviceIPMap = {};
  let deviceIPsLoaded = false;
  let deviceIPsPromise = null;
  let stateFilter = "all";
  let filterQuery = "";
  const draftByID = new Map();
  let activeAttachID = "";
  const expandedDetailIDs = new Set();
  const artifactPreviewByID = new Map();
  const cardByID = new Map();
  let pendingRender = false;
  let sseTimer = null;
  let loadSeq = 0;

  const spawnHost = el("div", { className: "sessions-spawn-host hidden" });
  const chipsRowEl = el("div", { className: "chips-row sessions-filter-chips" });
  const searchIn = el("input", {
    type: "search",
    className: "topics-search sessions-search-input hidden",
    placeholder: "Filter sessions…",
    "aria-label": "Filter sessions",
  });
  const filterWrapEl = el("div", { className: "sessions-drawer-filter" }, chipsRowEl, searchIn);
  const listEl = el("div", { className: "sessions-drawer-list" });
  const rootEl = el(
    "div",
    { className: "sessions-drawer-pane hidden" },
    spawnHost,
    filterWrapEl,
    listEl,
  );

  const isTypingInList = () => {
    const ae = typeof document !== "undefined" ? document.activeElement : null;
    return Boolean(
      ae &&
        isNodeDescendant(listEl, ae) &&
        (ae.tagName === "INPUT" || ae.tagName === "TEXTAREA" || ae.tagName === "SELECT"),
    );
  };

  const notifyBadge = () => {
    if (!onBadgeChange) {
      return;
    }
    const summary = summarizeDrawerBadge({ sessions: loadedOnce ? sessions : null });
    onBadgeChange({ count: summary.sessionsCount, tone: summary.sessionsTone, sessions: loadedOnce ? sessions : null });
  };

  const mergeDeviceIPs = (devRes) => {
    const nextIPs = {};
    for (const d of (devRes && devRes.devices) || []) {
      if (d && d.name && d.ip) {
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
  };

  const loadDeviceIPs = async () => {
    if (deviceIPsLoaded) {
      return deviceIPMap;
    }
    if (deviceIPsPromise) {
      return deviceIPsPromise;
    }
    deviceIPsPromise = api("GET", "/v1/devices", undefined, { signal })
      .then((devRes) => {
        const changed = mergeDeviceIPs(devRes);
        if (changed && loadedOnce && !isTypingInList()) {
          scheduleRender();
        }
        return deviceIPMap;
      })
      .catch(() => deviceIPMap)
      .finally(() => {
        deviceIPsPromise = null;
      });
    return deviceIPsPromise;
  };

  const loadSpawnMeta = async (force = false) => {
    if (spawnMeta && !force) {
      return spawnMeta;
    }
    if (spawnMetaPromise && !force) {
      return spawnMetaPromise;
    }
    spawnMetaPromise = Promise.all([
      api("GET", "/v1/providers", undefined, { signal }),
      api("GET", "/v1/devices", undefined, { signal }),
      fetchPathsCatalog("", { signal }),
    ])
      .then(([provRes, devRes, pathsCatalog]) => {
        mergeDeviceIPs(devRes);
        spawnMeta = { provRes: provRes || {}, devRes: devRes || {}, pathsCatalog: pathsCatalog || {} };
        return spawnMeta;
      })
      .finally(() => {
        spawnMetaPromise = null;
      });
    return spawnMetaPromise;
  };

  const renderSpawnForm = async () => {
    clear(spawnHost);
    if (!spawnOpen) {
      spawnHost.classList.add("hidden");
      return;
    }
    spawnHost.classList.remove("hidden");
    spawnHost.appendChild(el("div", { className: "small muted", text: "Loading devices and repos…" }));
    let meta;
    try {
      meta = await loadSpawnMeta();
    } catch (err) {
      if (signal && signal.aborted) {
        return;
      }
      clear(spawnHost);
      spawnHost.appendChild(renderCapErrorBox(err));
      return;
    }
    if (!spawnOpen || (signal && signal.aborted)) {
      return;
    }
    clear(spawnHost);

    const cfg = meta.provRes.config || {};
    const nodes = meta.provRes.nodes || [];
    const devices = ((meta.devRes && meta.devRes.devices) || [])
      .filter((d) => !d.revoked_at && d.kind !== "mobile")
      .map((d) => d.name);
    const defaultDevices = Array.isArray(cfg.default_devices) ? cfg.default_devices : [];
    const autoAllowed = defaultDevices.length > 0 || devices.length > 1;
    const savedRepoMap = { ...loadSavedRepoByDevice(storage) };
    const deviceRepoKey = (dev) => dev || "__auto__";

    let selectedHarness = "claude";
    let legacySavedRepo = "";
    let savedDevice = null;
    if (storage && typeof storage.getItem === "function") {
      const h = String(storage.getItem(QUICK_SPAWN_HARNESS_STORAGE_KEY) || "").trim();
      if (h === "claude" || h === "agy" || h === "codex") {
        selectedHarness = h;
      }
      legacySavedRepo = String(storage.getItem(QUICK_SPAWN_REPO_STORAGE_KEY) || "").trim();
      savedDevice = storage.getItem(QUICK_SPAWN_DEVICE_STORAGE_KEY);
    }

    let selectedDevice = autoAllowed ? "" : devices[0] || "";
    if (typeof savedDevice === "string") {
      const trimmedDev = savedDevice.trim();
      if (trimmedDev === "" && autoAllowed) {
        selectedDevice = "";
      } else if (trimmedDev && devices.includes(trimmedDev)) {
        selectedDevice = trimmedDev;
      }
    }

    const initialRepos = buildQuickSpawnRepos(meta.pathsCatalog, {
      device: selectedDevice,
      defaultDevices,
      deviceConfigs: cfg.devices || {},
    });
    let initialRepo = savedRepoMap[deviceRepoKey(selectedDevice)] || "";
    if (!initialRepo) {
      if (!selectedDevice && legacySavedRepo) {
        initialRepo = legacySavedRepo;
      } else if (legacySavedRepo && initialRepos.some((r) => r.value === legacySavedRepo)) {
        initialRepo = legacySavedRepo;
      } else {
        initialRepo = (initialRepos[0] && initialRepos[0].value) || "";
      }
    }

    const repoListId = `drawer-spawn-repos-${Date.now()}`;
    const repoDatalist = el("datalist", { id: repoListId });
    const repoScopeTag = el("span", { className: "spawn-scope-tag" });
    const repoListEl = el("div", { className: "spawn-repo-list" });
    const repoEmptyEl = el("div", { className: "spawn-repo-empty small muted hidden" });
    const repoIn = el("input", {
      type: "text",
      list: repoListId,
      value: initialRepo,
      placeholder: "Repo name or ~/path",
      "aria-label": "Repository or directory",
    });
    const harnessSegRow = el("div", { className: "spawn-segmented", role: "group", "aria-label": "Agent harness" });
    const deviceStripEl = el("div", { className: "spawn-device-strip" });
    const deviceCountTag = el("span", { className: "spawn-scope-tag" });
    const promptIn = el("textarea", {
      rows: 2,
      placeholder: "Optional prompt (blank = interactive session)…",
      "aria-label": "Initial prompt",
    });

    const backendSel = el(
      "select",
      { "aria-label": "Backend" },
      el("option", { value: "auto", text: "Auto (provider default)" }),
      el("option", { value: "rex", text: "Rex" }),
      el("option", { value: "tmux", text: "tmux" }),
      el("option", { value: "app", text: "Antigravity App" }),
    );
    const policySel = el(
      "select",
      { "aria-label": "Permission policy" },
      el("option", { value: "", text: `Default (${cfg.default_policy || "auto"})` }),
      el("option", { value: "auto", text: "Auto" }),
      el("option", { value: "bypass", text: "Bypass" }),
      el("option", { value: "safe", text: "Safe" }),
    );
    const stratSel = el(
      "select",
      { "aria-label": "Routing strategy" },
      el("option", { value: "", text: `Default (${cfg.default_strategy || "least_agents"})` }),
      el("option", { value: "least_agents", text: "Least agents" }),
      el("option", { value: "round_robin", text: "Round-robin" }),
    );
    const nameIn = el("input", { type: "text", placeholder: "auto-generated if blank", "aria-label": "Session name" });
    const errBox = el("div");
    const submitBtn = el("button", { type: "submit", className: "btn btn-sm btn-primary", text: "Spawn" });

    const syncHarnessPills = () => {
      clear(harnessSegRow);
      for (const [val, label] of [
        ["claude", "Claude"],
        ["agy", "Agy"],
        ["codex", "Codex"],
      ]) {
        harnessSegRow.appendChild(
          el("button", {
            type: "button",
            className: `spawn-seg-btn${selectedHarness === val ? " active" : ""}`,
            text: label,
            "aria-pressed": selectedHarness === val ? "true" : "false",
            onclick: () => {
              selectedHarness = val;
              if (storage && typeof storage.setItem === "function") {
                storage.setItem(QUICK_SPAWN_HARNESS_STORAGE_KEY, val);
              }
              syncHarnessPills();
            },
          }),
        );
      }
    };

    const syncRepoList = () => {
      const suggestions = buildQuickSpawnRepos(meta.pathsCatalog, {
        device: selectedDevice,
        defaultDevices,
        deviceConfigs: cfg.devices || {},
      });
      populateDatalist(repoDatalist, suggestions);
      repoScopeTag.textContent = selectedDevice ? `on ${selectedDevice}` : "auto pool";
      repoIn.setAttribute(
        "placeholder",
        selectedDevice ? `Path on ${selectedDevice} (e.g. fleet or ~/...)` : "Repo name or ~/path",
      );

      clear(repoListEl);
      const cur = repoIn.value.trim();
      for (const s of suggestions.slice(0, 8)) {
        const hostTag =
          !selectedDevice && s.devices && s.devices.length > 0
            ? el("span", { className: "spawn-repo-host", text: s.devices.join(", ") })
            : null;
        repoListEl.appendChild(
          el(
            "button",
            {
              type: "button",
              className: `spawn-repo-item${cur === s.value ? " active" : ""}`,
              title: s.detail,
              onclick: () => {
                repoIn.value = s.value;
                savedRepoMap[deviceRepoKey(selectedDevice)] = s.value;
                saveSavedRepoByDevice(storage, savedRepoMap);
                syncRepoList();
              },
            },
            el(
              "span",
              { className: "spawn-repo-meta" },
              el("span", { className: "spawn-repo-name", text: s.name }),
              hostTag,
            ),
            s.pathHint ? el("span", { className: "spawn-repo-path", text: s.pathHint }) : null,
          ),
        );
      }
      repoListEl.classList.toggle("hidden", suggestions.length === 0);
      repoEmptyEl.textContent = selectedDevice
        ? `No recent directories on ${selectedDevice} — enter a path below.`
        : "No recorded directories yet — enter a path below.";
      repoEmptyEl.classList.toggle("hidden", suggestions.length > 0);
    };

    const selectDevice = (nextDev) => {
      selectedDevice = nextDev;
      if (storage && typeof storage.setItem === "function") {
        storage.setItem(QUICK_SPAWN_DEVICE_STORAGE_KEY, selectedDevice);
      }
      const nextRepos = buildQuickSpawnRepos(meta.pathsCatalog, {
        device: selectedDevice,
        defaultDevices,
        deviceConfigs: cfg.devices || {},
      });
      const savedForDev = savedRepoMap[deviceRepoKey(selectedDevice)] || "";
      const curVal = repoIn.value.trim();
      const curMatches = curVal && nextRepos.some((r) => r.value === curVal);
      if (savedForDev) {
        repoIn.value = savedForDev;
      } else if (!curMatches) {
        repoIn.value = (nextRepos[0] && nextRepos[0].value) || "";
      }
      syncDeviceChips();
      syncRepoList();
    };

    const syncDeviceChips = () => {
      clear(deviceStripEl);
      const onlineCount = devices.filter((dev) => {
        const node = nodes.find((n) => n.device === dev);
        return Boolean(node && node.online);
      }).length;
      deviceCountTag.textContent = `${onlineCount}/${devices.length} online`;

      if (autoAllowed) {
        const poolCount = defaultDevices.length || devices.length;
        deviceStripEl.appendChild(
          el(
            "button",
            {
              type: "button",
              className: `spawn-device-chip${selectedDevice === "" ? " active" : ""}`,
              onclick: () => selectDevice(""),
            },
            el("span", { text: "Auto" }),
            el("span", { className: "spawn-device-count", text: String(poolCount) }),
          ),
        );
      }
      for (const dev of devices) {
        const node = nodes.find((n) => n.device === dev);
        const count = node ? node.live_sessions || 0 : 0;
        const online = Boolean(node && node.online);
        deviceStripEl.appendChild(
          el(
            "button",
            {
              type: "button",
              className: `spawn-device-chip${selectedDevice === dev ? " active" : ""}`,
              onclick: () => selectDevice(dev),
            },
            el("span", { className: `spawn-device-dot ${online ? "online" : "offline"}` }),
            el("span", { text: dev }),
            el("span", { className: "spawn-device-count", text: String(count) }),
          ),
        );
      }
    };

    repoIn.addEventListener("input", () => {
      savedRepoMap[deviceRepoKey(selectedDevice)] = repoIn.value.trim();
      syncRepoList();
    });
    syncHarnessPills();
    syncDeviceChips();
    syncRepoList();

    const advDetails = el(
      "details",
      { className: "details-box m-0 sessions-spawn-adv" },
      el("summary", { className: "small muted", text: "Advanced" }),
      el(
        "div",
        { className: "spawn-adv-grid mt-1" },
        field("Backend", backendSel),
        field("Policy", policySel),
        field("Routing Strategy", stratSel),
        field("Session Name", nameIn),
      ),
    );

    const form = el(
      "form",
      {
        className: "sessions-spawn-card form-grid",
        onsubmit: async (ev) => {
          ev.preventDefault();
          submitBtn.disabled = true;
          clear(errBox);
          const repoPath = repoIn.value.trim();
          savedRepoMap[deviceRepoKey(selectedDevice)] = repoPath;
          saveSavedRepoByDevice(storage, savedRepoMap);
          if (storage && typeof storage.setItem === "function") {
            storage.setItem(QUICK_SPAWN_REPO_STORAGE_KEY, repoPath);
            storage.setItem(QUICK_SPAWN_DEVICE_STORAGE_KEY, selectedDevice);
          }
          try {
            const res = await api("POST", "/v1/sessions/spawn", {
              source: "ui",
              harness: selectedHarness,
              backend: backendSel.value,
              name: nameIn.value.trim(),
              devices: selectedDevice ? [selectedDevice] : [],
              strategy: stratSel.value,
              policy: policySel.value,
              repo_path: repoPath,
              prompt: promptIn.value.trim(),
            });
            toast(`Spawned ${res.harness}:${res.backend} ${res.session_name} on ${res.target_device}`, "ok");
            if (res && res.session && res.session.session_id) {
              const idx = sessions.findIndex((s) => s.session_id === res.session.session_id);
              if (idx >= 0) {
                sessions[idx] = res.session;
              } else {
                sessions = [res.session, ...sessions];
              }
              loadedOnce = true;
            }
            spawnOpen = false;
            onSpawnToggleChange && onSpawnToggleChange(false);
            clear(spawnHost);
            spawnHost.classList.add("hidden");
            notifyBadge();
            renderList();
            void refresh({ includeClosed: showClosed });
          } catch (err) {
            errBox.appendChild(renderCapErrorBox(err));
            toast(err.message || "Spawn failed", "error");
          } finally {
            submitBtn.disabled = false;
          }
        },
      },
      el(
        "div",
        { className: "actions-row flex-between" },
        el("strong", { className: "small", text: "Quick Spawn" }),
        el("button", {
          type: "button",
          className: "btn btn-sm btn-ghost",
          text: "Cancel",
          onclick: () => setSpawnOpen(false),
        }),
      ),
      el(
        "div",
        { className: "spawn-section" },
        el("div", { className: "spawn-section-head" }, el("span", { className: "spawn-label", text: "MACHINE" }), deviceCountTag),
        deviceStripEl,
      ),
      el(
        "div",
        { className: "spawn-section" },
        el("div", { className: "spawn-section-head" }, el("span", { className: "spawn-label", text: "DIRECTORY" }), repoScopeTag),
        repoListEl,
        repoEmptyEl,
        el("div", { className: "spawn-repo-input-row" }, repoIn, repoDatalist),
      ),
      el(
        "div",
        { className: "spawn-section" },
        el("div", { className: "spawn-section-head" }, el("span", { className: "spawn-label", text: "AGENT" })),
        harnessSegRow,
      ),
      el(
        "div",
        { className: "spawn-section" },
        el("div", { className: "spawn-section-head" }, el("span", { className: "spawn-label", text: "PROMPT" })),
        promptIn,
      ),
      errBox,
      el("div", { className: "actions-row flex-between" }, advDetails, submitBtn),
    );
    spawnHost.appendChild(form);
  };

  const setSpawnOpen = (next) => {
    spawnOpen = Boolean(next);
    if (onSpawnToggleChange) {
      onSpawnToggleChange(spawnOpen);
    }
    void renderSpawnForm();
  };

  const renderFilterBar = () => {
    const buckets = bucketAgentSessions(sessions);
    const counts = {
      all: buckets.waiting.length + buckets.working.length + buckets.waitingProcess.length + buckets.idle.length,
      waiting: buckets.waiting.length,
      working: buckets.working.length + buckets.waitingProcess.length,
      idle: buckets.idle.length,
    };
    clear(chipsRowEl);
    for (const [id, label] of [
      ["all", `All (${counts.all})`],
      ["waiting", `Waiting (${counts.waiting})`],
      ["working", `Working (${counts.working})`],
      ["idle", `Idle (${counts.idle})`],
    ]) {
      chipsRowEl.appendChild(
        el("button", {
          type: "button",
          className: `chip${stateFilter === id ? " active" : ""}`,
          text: label,
          onclick: () => {
            stateFilter = id;
            renderFilterBar();
            renderList();
          },
        }),
      );
    }
    const showSearch = counts.all > 4 || Boolean(filterQuery.trim());
    searchIn.classList.toggle("hidden", !showSearch);
  };

  const handleRespond = async (ag, payload) => {
    const ok = await respondToPendingSession(
      ag.session_id,
      { action_id: (ag.pending_action && ag.pending_action.action_id) || "", ...payload },
      async () => {
        await refresh({ includeClosed: showClosed });
      },
    );
    return ok;
  };

  const openRexAppNotice = (linkInfo) => {
    if (!linkInfo || !linkInfo.appUrl || !linkInfo.appUrl.startsWith("rex://")) {
      return;
    }
    const rex = linkInfo.rexTarget;
    if (rex && rex.session) {
      void copyText(rex.session);
      toast(`Opening Rex — ${rex.session} on ${rex.host || "host"}`, "ok");
    } else {
      toast(`Opening Rex on ${(rex && rex.host) || "host"}`, "ok");
    }
  };

  const renderAttachBox = (ag, linkInfo) => {
    const rex = linkInfo.rexTarget;
    const appBtn = linkInfo.appUrl
      ? el("a", {
          href: linkInfo.appUrl,
          className: "btn btn-sm btn-primary",
          text: linkInfo.appLabel || "Open ↗",
          title: linkInfo.hint,
          onclick: (ev) => {
            ev.stopPropagation();
            openRexAppNotice(linkInfo);
          },
        })
      : null;
    const copySessionBtn =
      rex && rex.session
        ? el("button", {
            type: "button",
            className: "btn btn-sm",
            text: "Copy Session",
            onclick: async (ev) => {
              ev.stopPropagation();
              await copyText(rex.session, copySessionBtn);
            },
          })
        : null;
    const copyBtn = el("button", {
      type: "button",
      className: appBtn ? "btn btn-sm" : "btn btn-sm btn-primary",
      text: "Copy SSH",
      onclick: async (ev) => {
        ev.stopPropagation();
        await copyText(linkInfo.copyText, copyBtn);
      },
    });
    const sshBtn = linkInfo.url
      ? el("a", {
          href: linkInfo.url,
          className: "btn btn-sm",
          text: "ssh:// ↗",
          onclick: (ev) => ev.stopPropagation(),
        })
      : null;
    let hostPrefix = "Rex / RexPocket host";
    if (linkInfo.platform === "ios" || linkInfo.platform === "macos") {
      hostPrefix = "Rex host";
    } else if (linkInfo.platform === "android") {
      hostPrefix = "RexPocket host";
    }
    return el(
      "div",
      { className: "session-attach-box" },
      el("div", { className: "small muted", text: linkInfo.hint }),
      rex
        ? el(
            "div",
            { className: "mono small mt-1" },
            `${hostPrefix}: ${rex.host || "-"}`,
            rex.session ? ` · session: ${rex.session}` : "",
            rex.block ? ` · block: ${rex.block}` : "",
          )
        : null,
      el("pre", { className: "code-block small mt-1", text: linkInfo.copyText }),
      el("div", { className: "actions-row mt-1" }, appBtn, copySessionBtn, copyBtn, sshBtn),
    );
  };

  const renderSessionCard = (ag) => {
    const isWait = ag.state === "waiting_permission" || ag.state === "waiting_question";
    const isClosed = !ag.live || ag.state === "closed" || ag.state === "exited";
    const stBadge = formatAttentionStateBadge(ag.state);
    const repoLabel = ag.repo ? `${ag.repo}${ag.branch ? `@${ag.branch}` : ""}` : ag.cwd || "";
    const preview = formatSessionLatestText(ag);
    const linkInfo = resolveSessionDeepLink(ag, deviceIPMap, { platform: resolvedPlatform });
    const fuHint = formatFollowUpHint(ag);
    const remoteApproveOK = isWait && canRemoteApproveAgent(ag);

    const actionsRow = el("div", { className: "actions-row session-card-actions" });

    if (remoteApproveOK && ag.state === "waiting_permission") {
      const appBtn = el("button", {
        type: "button",
        className: "btn btn-sm btn-primary",
        text: "Approve",
        onclick: async (ev) => {
          ev.stopPropagation();
          appBtn.disabled = true;
          denyBtn.disabled = true;
          const ok = await handleRespond(ag, { decision: "approve" });
          if (!ok) {
            appBtn.disabled = false;
            denyBtn.disabled = false;
          }
        },
      });
      const denyBtn = el("button", {
        type: "button",
        className: "btn btn-sm btn-danger",
        text: "Deny",
        onclick: async (ev) => {
          ev.stopPropagation();
          appBtn.disabled = true;
          denyBtn.disabled = true;
          const ok = await handleRespond(ag, { decision: "deny" });
          if (!ok) {
            appBtn.disabled = false;
            denyBtn.disabled = false;
          }
        },
      });
      actionsRow.append(appBtn, denyBtn);
    } else if (remoteApproveOK && ag.state === "waiting_question") {
      let qOpts = [];
      if (ag.pending_action && ag.pending_action.options) {
        try {
          const parsed = JSON.parse(ag.pending_action.options);
          if (Array.isArray(parsed)) {
            qOpts = parsed.slice(0, 4);
          }
        } catch {
          qOpts = [];
        }
      }
      qOpts.forEach((opt, idx) => {
        actionsRow.appendChild(
          el("button", {
            type: "button",
            className: "btn btn-sm btn-primary",
            text: String(opt),
            onclick: (ev) => {
              ev.stopPropagation();
              void handleRespond(ag, { decision: "answer", option_index: idx + 1, answer: String(opt) });
            },
          }),
        );
      });
    }

    if (linkInfo.kind === "web" && linkInfo.url) {
      actionsRow.appendChild(
        el("a", {
          href: linkInfo.url,
          target: "_blank",
          rel: "noopener noreferrer",
          className: `btn btn-sm${isWait && !remoteApproveOK ? " btn-primary" : ""}`,
          text: linkInfo.label,
          title: linkInfo.hint,
          onclick: (ev) => {
            ev.stopPropagation();
            if (linkInfo.copyText && linkInfo.url === "https://antigravity.google.com") {
              void copyText(linkInfo.copyText);
            }
          },
        }),
      );
    } else if (!isClosed) {
      const hasDirectRexApp =
        linkInfo.appUrl &&
        (linkInfo.platform === "android" || linkInfo.platform === "ios" || linkInfo.platform === "macos");
      if (hasDirectRexApp) {
        actionsRow.appendChild(
          el("a", {
            href: linkInfo.appUrl,
            className: "btn btn-sm",
            text: linkInfo.appLabel || linkInfo.label,
            title: linkInfo.hint,
            onclick: (ev) => {
              ev.stopPropagation();
              openRexAppNotice(linkInfo);
            },
          }),
        );
      } else {
        const attachOpen = activeAttachID === ag.session_id;
        actionsRow.appendChild(
          el("button", {
            type: "button",
            className: `btn btn-sm${attachOpen ? " active" : ""}`,
            text: linkInfo.label,
            title: linkInfo.hint,
            onclick: async (ev) => {
              ev.stopPropagation();
              activeAttachID = attachOpen ? "" : ag.session_id;
              if (!attachOpen && !deviceIPsLoaded) {
                await loadDeviceIPs();
              }
              renderList({ anchorSessionID: ag.session_id });
            },
          }),
        );
      }
    }

    const detailsOpen = expandedDetailIDs.has(ag.session_id);
    actionsRow.appendChild(
      el("button", {
        type: "button",
        className: `btn btn-sm${detailsOpen ? " active" : ""}`,
        text: detailsOpen ? "Details ▴" : "Details ▾",
        onclick: (ev) => {
          ev.stopPropagation();
          if (detailsOpen) {
            expandedDetailIDs.delete(ag.session_id);
          } else {
            expandedDetailIDs.add(ag.session_id);
          }
          renderList({ anchorSessionID: ag.session_id });
        },
      }),
    );

    const autoResizeReplyInput = (textarea) => {
      if (!textarea || !textarea.style) {
        return;
      }
      textarea.style.height = "auto";
      if (typeof textarea.scrollHeight === "number" && textarea.scrollHeight > 0) {
        textarea.style.height = `${Math.min(Math.max(textarea.scrollHeight, 54), 140)}px`;
      }
    };

    const createSessionReplyComposer = ({
      formClass,
      placeholder,
      ariaLabel,
      hintText = "",
      onSubmit,
    }) => {
      const errEl = el("div", { className: "session-reply-err" });
      const sendBtn = el("button", {
        type: "submit",
        className: "btn btn-sm btn-primary session-reply-send",
        text: "Send",
      });
      const hintEl = hintText
        ? el("span", { className: "session-reply-hint small muted", text: hintText, title: hintText })
        : null;
      const runSubmit = () => onSubmit({ inputEl, sendBtn, errEl });
      const inputEl = el("textarea", {
        rows: 2,
        className: "session-reply-input",
        value: draftByID.get(ag.session_id) || "",
        placeholder,
        "aria-label": ariaLabel,
        onclick: (ev) => ev.stopPropagation(),
        oninput: () => {
          if (inputEl.value) {
            draftByID.set(ag.session_id, inputEl.value);
          } else {
            draftByID.delete(ag.session_id);
          }
          autoResizeReplyInput(inputEl);
        },
        onkeydown: (ev) => {
          if (!ev || ev.isComposing || ev.keyCode === 229) {
            return;
          }
          if (ev.key === "Enter" && (ev.shiftKey || ev.ctrlKey || ev.metaKey) && !ev.altKey) {
            ev.preventDefault();
            if (typeof formEl.requestSubmit === "function") {
              formEl.requestSubmit();
            } else {
              void runSubmit();
            }
          }
        },
      });
      const formEl = el(
        "form",
        {
          className: formClass,
          onclick: (ev) => ev.stopPropagation(),
          onsubmit: async (ev) => {
            ev.preventDefault();
            await runSubmit();
          },
        },
        el(
          "div",
          { className: "session-reply-row" },
          inputEl,
          el("div", { className: "session-reply-actions" }, hintEl, sendBtn),
        ),
        errEl,
      );
      if (inputEl.value) {
        autoResizeReplyInput(inputEl);
      }
      return formEl;
    };

    let replyFormEl = null;
    if (remoteApproveOK && ag.state === "waiting_question") {
      replyFormEl = createSessionReplyComposer({
        formClass: "session-reply-form session-answer-form",
        placeholder: "Type answer…",
        ariaLabel: "Answer question",
        onSubmit: async ({ inputEl, sendBtn }) => {
          const answer = inputEl.value.trim();
          if (!answer) {
            toast("Answer is required", "warn");
            return;
          }
          inputEl.disabled = true;
          sendBtn.disabled = true;
          const ok = await handleRespond(ag, { decision: "answer", answer });
          if (ok) {
            draftByID.delete(ag.session_id);
            inputEl.value = "";
            autoResizeReplyInput(inputEl);
          } else {
            inputEl.disabled = false;
            sendBtn.disabled = false;
          }
        },
      });
    } else if (!isWait && fuHint.canReply) {
      replyFormEl = createSessionReplyComposer({
        formClass: "session-reply-form",
        placeholder: "Reply to session…",
        ariaLabel: `Follow-up prompt for ${ag.name || ag.session_id}`,
        hintText: fuHint.modeLabel,
        onSubmit: async ({ inputEl, sendBtn, errEl }) => {
          const message = inputEl.value.trim();
          if (!message) {
            toast("Reply message is required", "warn");
            return;
          }
          inputEl.disabled = true;
          sendBtn.disabled = true;
          clear(errEl);
          try {
            const res = await api("POST", `/v1/sessions/${encodeURIComponent(ag.session_id)}/follow-up`, {
              message,
              mode: "auto",
            });
            draftByID.delete(ag.session_id);
            inputEl.value = "";
            autoResizeReplyInput(inputEl);
            toast(`Delivered via ${res.via} (${res.mode})`, "ok");
            pendingRender = false;
            await refresh({ includeClosed: showClosed });
          } catch (err) {
            errEl.appendChild(renderCapErrorBox(err));
            toast(err.message || "Follow-up failed", "warn");
          } finally {
            inputEl.disabled = false;
            sendBtn.disabled = false;
          }
        },
      });
    }

    let attachBoxEl = null;
    if (activeAttachID === ag.session_id) {
      attachBoxEl = renderAttachBox(ag, linkInfo);
    }

    let detailsBoxEl = null;
    if (detailsOpen) {
      const cachedArt = artifactPreviewByID.get(ag.session_id);
      const artOut = el("div", { className: "mt-1" });
      const appendArtifactEntry = (entry) => {
        if (!entry) {
          return;
        }
        const text = typeof entry === "string" ? entry : entry.text;
        const kind = typeof entry === "string" ? "diff" : entry.kind;
        if (kind === "markdown") {
          artOut.appendChild(el("div", { className: "session-details-md" }, renderMarkdownDOM(text)));
        } else {
          artOut.appendChild(el("pre", { className: "code-block small", text }));
        }
      };
      if (cachedArt) {
        appendArtifactEntry(cachedArt);
      }
      const readArtifact = async (query, kind = "diff") => {
        clear(artOut);
        artOut.appendChild(el("div", { className: "small muted", text: "Reading from node…" }));
        try {
          const res = await api(
            "GET",
            `/v1/sessions/${encodeURIComponent(ag.session_id)}/artifacts/read?${query}`,
          );
          const text = (res && res.content) || "(empty)";
          const entry = { text, kind };
          artifactPreviewByID.set(ag.session_id, entry);
          clear(artOut);
          appendArtifactEntry(entry);
        } catch (err) {
          clear(artOut);
          artOut.appendChild(renderCapErrorBox(err));
        }
      };

      const lastText = (ag.last_digest && ag.last_digest.final_assistant) || "";
      detailsBoxEl = el(
        "div",
        { className: "session-details-box" },
        !isClosed && (linkInfo.rexTarget || linkInfo.kind === "terminal") ? renderAttachBox(ag, linkInfo) : null,
        lastText ? el("div", { className: "session-details-md mt-1" }, renderMarkdownDOM(lastText)) : null,
        el(
          "div",
          { className: "actions-row mt-1" },
          el("button", {
            type: "button",
            className: "btn btn-sm",
            text: "Final Reply",
            onclick: () => void readArtifact("kind=transcript&final_only=1", "markdown"),
          }),
          el("button", {
            type: "button",
            className: "btn btn-sm",
            text: "Git Diff",
            onclick: () => void readArtifact("kind=git_diff", "diff"),
          }),
          onAskInChat
            ? el("button", {
                type: "button",
                className: "btn btn-sm btn-primary",
                text: "Ask in Chat",
                onclick: () => void onAskInChat(ag),
              })
            : null,
          el("button", {
            type: "button",
            className: "btn btn-sm",
            text: "Inspect",
            onclick: () => openAgentInspectModal(ag.session_id, () => refresh({ includeClosed: showClosed })),
          }),
          !isClosed
            ? el("button", {
                type: "button",
                className: "btn btn-sm btn-danger",
                text: "Close",
                onclick: async () => {
                  const ok = await confirmDialog(
                    "Close Agent Session?",
                    `Terminate ${ag.name || ag.session_id} (${ag.harness}:${ag.backend}) on ${ag.device}?`,
                    "Close Session",
                    true,
                  );
                  if (!ok) {
                    return;
                  }
                  try {
                    await api("POST", `/v1/sessions/${encodeURIComponent(ag.session_id)}/close`, {});
                    toast(`Closed ${ag.name || ag.session_id}`, "ok");
                    await refresh({ includeClosed: showClosed });
                  } catch (err) {
                    toast(err.message || "Failed to close session", "error");
                  }
                },
              })
            : null,
        ),
        artOut,
      );
    }

    const cardEl = el(
      "article",
      {
        className: `session-drawer-card${isWait ? " session-drawer-card-waiting" : ""}`,
        "data-session-id": ag.session_id,
      },
      el(
        "div",
        { className: "topic-card-head" },
        el("span", { className: sessionStatusDotClass(ag) }),
        el("strong", { className: "topic-card-title", text: ag.name || ag.title || ag.session_id }),
        badge(`${ag.harness}:${ag.backend || "rex"}`, "neutral"),
        el("span", { className: "small muted topic-card-time", text: sessionMetaAgeText(ag) }),
      ),
      el(
        "div",
        { className: "topic-card-meta small muted mono" },
        el("span", { text: [ag.device, repoLabel, ag.git_diff_stat].filter(Boolean).join(" · ") }),
        isWait ? el("span", null, " · ", badge(stBadge.label, stBadge.variant)) : null,
      ),
      preview ? el("div", { className: "session-drawer-preview small", text: preview }) : null,
      actionsRow,
      replyFormEl,
      attachBoxEl,
      detailsBoxEl,
    );
    cardByID.set(ag.session_id, cardEl);
    return cardEl;
  };

  const renderList = ({ anchorSessionID = "" } = {}) => {
    const prevScrollTop = typeof listEl.scrollTop === "number" ? listEl.scrollTop : 0;
    const canMeasure = typeof listEl.getBoundingClientRect === "function";
    let anchorID = anchorSessionID;
    let prevCardOffset = null;
    if (canMeasure && (anchorID || prevScrollTop > 0)) {
      const listRect = listEl.getBoundingClientRect();
      if (!anchorID) {
        for (const [sid, elCard] of cardByID.entries()) {
          if (typeof elCard.getBoundingClientRect !== "function") {
            continue;
          }
          const rect = elCard.getBoundingClientRect();
          if (rect.bottom > listRect.top + 4) {
            anchorID = sid;
            prevCardOffset = rect.top - listRect.top;
            break;
          }
        }
      } else {
        const anchorEl = cardByID.get(anchorID);
        if (anchorEl && typeof anchorEl.getBoundingClientRect === "function") {
          prevCardOffset = anchorEl.getBoundingClientRect().top - listRect.top;
        }
      }
    }

    cardByID.clear();
    clear(listEl);
    if (loading && !loadedOnce) {
      listEl.appendChild(el("div", { className: "small muted topic-empty-note", text: "Loading sessions…" }));
      return;
    }
    if (loadError) {
      listEl.appendChild(el("div", { className: "alert-banner alert-danger small", text: loadError }));
    }

    const filtered = filterDrawerSessions(sessions, { stateFilter, query: filterQuery });
    const buckets = bucketAgentSessions(filtered);
    const sections = [
      ["NEEDS ACTION", buckets.waiting],
      ["WORKING", [...buckets.working, ...buckets.waitingProcess]],
      ["IDLE", buckets.idle],
    ];

    let renderedAny = false;
    for (const [heading, items] of sections) {
      if (items.length === 0) {
        continue;
      }
      renderedAny = true;
      listEl.appendChild(
        el("div", { className: "topic-section-label small muted", text: `${heading} (${items.length})` }),
      );
      for (const ag of items) {
        listEl.appendChild(renderSessionCard(ag));
      }
    }

    if (!renderedAny && loadedOnce) {
      listEl.appendChild(
        el("div", {
          className: "small muted topic-empty-note",
          text: filterQuery || stateFilter !== "all"
            ? "No matching live sessions."
            : "No live agent sessions. Click + Spawn to launch one.",
        }),
      );
    }

    const closedToggle = el("button", {
      type: "button",
      className: "topic-archive-toggle small muted",
      text: `${showClosed ? "▾" : "▸"} Closed${closedLoaded ? ` (${closedSessions.length})` : ""}`,
      onclick: () => {
        showClosed = !showClosed;
        if (showClosed && !closedLoaded) {
          void refresh({ includeClosed: true });
        } else {
          renderList();
        }
      },
    });
    listEl.appendChild(closedToggle);
    if (showClosed) {
      const closedMatched = filterDrawerSessions(closedSessions, { stateFilter: "all", query: filterQuery });
      for (const ag of closedMatched.slice(0, 20)) {
        listEl.appendChild(renderSessionCard(ag));
      }
    }

    if (canMeasure && anchorID && prevCardOffset !== null) {
      const nextCard = cardByID.get(anchorID);
      if (nextCard && typeof nextCard.getBoundingClientRect === "function") {
        const listRect = listEl.getBoundingClientRect();
        const cardRect = nextCard.getBoundingClientRect();
        const curScroll = typeof listEl.scrollTop === "number" ? listEl.scrollTop : 0;
        const layoutOffset = cardRect.top - listRect.top + curScroll;
        listEl.scrollTop = Math.max(0, Math.round(layoutOffset - prevCardOffset));
        return;
      }
    }
    if (typeof listEl.scrollTop === "number" && prevScrollTop > 0) {
      listEl.scrollTop = prevScrollTop;
    }
  };

  const scheduleRender = () => {
    if (isTypingInList()) {
      pendingRender = true;
      return;
    }
    pendingRender = false;
    renderFilterBar();
    renderList();
  };

  const refresh = async ({ includeClosed = showClosed } = {}) => {
    const seq = ++loadSeq;
    loading = true;
    loadError = "";
    if (!loadedOnce) {
      renderList();
    }
    if (!deviceIPsLoaded && Object.keys(deviceIPMap).length === 0) {
      void loadDeviceIPs();
    }
    try {
      const query = includeClosed ? "?include_closed=true" : "";
      const res = await api("GET", `/v1/sessions${query}`, undefined, { signal });
      if (seq !== loadSeq || (signal && signal.aborted)) {
        return;
      }
      const all = Array.isArray(res && res.sessions) ? res.sessions : [];
      if (includeClosed) {
        sessions = all.filter((s) => s && s.live && s.state !== "closed" && s.state !== "exited");
        closedSessions = all.filter((s) => s && (!s.live || s.state === "closed" || s.state === "exited"));
        closedLoaded = true;
      } else {
        sessions = all;
      }
      loadedOnce = true;
      loading = false;
      notifyBadge();
      renderFilterBar();
      scheduleRender();
    } catch (err) {
      if ((err && err.name === "AbortError") || (signal && signal.aborted)) {
        return;
      }
      loading = false;
      loadError = (err && err.message) || "Failed to load sessions";
      renderList();
    }
  };

  const handleSSE = (type, payload) => {
    if (type === "session_progress") {
      const updated = payload && payload.data;
      if (updated && updated.session_id) {
        const isClosed = !updated.live || updated.state === "closed" || updated.state === "exited";
        const idx = sessions.findIndex((s) => s.session_id === updated.session_id);
        if (isClosed) {
          if (idx >= 0) {
            sessions.splice(idx, 1);
          }
          if (closedLoaded) {
            const cIdx = closedSessions.findIndex((s) => s.session_id === updated.session_id);
            if (cIdx >= 0) {
              closedSessions[cIdx] = { ...closedSessions[cIdx], ...updated };
            } else {
              closedSessions = [updated, ...closedSessions];
            }
          }
        } else if (idx >= 0) {
          sessions[idx] = { ...sessions[idx], ...updated };
        } else {
          sessions = [updated, ...sessions];
        }
        loadedOnce = true;
        notifyBadge();
        scheduleRender();
        return;
      }
    }
    if (type === "session_progress" || (type === "attention_updated" && (!payload || !payload.data || payload.data.kind === "agent"))) {
      if (sseTimer) {
        clearTimeout(sseTimer);
      }
      sseTimer = setTimeout(() => {
        sseTimer = null;
        if (loadedOnce) {
          void refresh({ includeClosed: showClosed });
        }
      }, 350);
    }
  };

  searchIn.addEventListener("input", () => {
    filterQuery = searchIn.value;
    renderList();
  });
  listEl.addEventListener("focusout", () => {
    if (pendingRender) {
      setTimeout(() => {
        if (pendingRender && !isTypingInList()) {
          pendingRender = false;
          renderFilterBar();
          renderList();
        }
      }, 0);
    }
  });

  renderFilterBar();

  return {
    rootEl,
    isSpawnOpen: () => spawnOpen,
    setSpawnOpen,
    onToggleSpawn: () => setSpawnOpen(!spawnOpen),
    onRefresh: () => void refresh({ includeClosed: showClosed }),
    onActivate: () => {
      if (!loadedOnce && !loading) {
        void refresh({ includeClosed: showClosed });
      } else {
        renderFilterBar();
        scheduleRender();
      }
    },
    refresh,
    handleSSE,
    getSessions: () => sessions.slice(),
    destroy: () => {
      if (sseTimer) {
        clearTimeout(sseTimer);
        sseTimer = null;
      }
    },
  };
}
