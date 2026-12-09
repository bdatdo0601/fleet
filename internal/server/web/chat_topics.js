import { badge, clear, el, relTime } from "./lib.js";

export const TOPIC_COLOR_PALETTE = [
  { id: 0, label: "Blue" },
  { id: 1, label: "Teal" },
  { id: 2, label: "Violet" },
  { id: 3, label: "Amber" },
  { id: 4, label: "Green" },
  { id: 5, label: "Rose" },
  { id: 6, label: "Sky" },
  { id: 7, label: "Indigo" },
  { id: 8, label: "Plum" },
  { id: 9, label: "Coral" },
];

export const TOPIC_COLOR_STORAGE_PREFIX = "fleet_topic_color:";
export const CHAT_DRAWER_OPEN_STORAGE_KEY = "fleet_chat_drawer_open";
export const CHAT_DRAWER_TAB_STORAGE_KEY = "fleet_chat_drawer_tab";
export const DESKTOP_DRAWER_BREAKPOINT = 1100;

function defaultTopicStorage() {
  try {
    return typeof localStorage !== "undefined" ? localStorage : null;
  } catch {
    return null;
  }
}

/**
 * Load persisted unified drawer preferences (desktop restores open state; mobile/tablet starts closed).
 */
export function loadChatDrawerPrefs(
  storage = defaultTopicStorage(),
  viewportWidth = typeof window !== "undefined" ? window.innerWidth : 0,
) {
  let tab = "topics";
  let open = false;
  if (storage && typeof storage.getItem === "function") {
    const rawTab = String(storage.getItem(CHAT_DRAWER_TAB_STORAGE_KEY) || "").trim().toLowerCase();
    if (rawTab === "sessions" || rawTab === "topics" || rawTab === "jobs") {
      tab = rawTab;
    }
    const rawOpen = String(storage.getItem(CHAT_DRAWER_OPEN_STORAGE_KEY) || "").trim();
    if (Number(viewportWidth) >= DESKTOP_DRAWER_BREAKPOINT && rawOpen === "1") {
      open = true;
    }
  }
  return { open, tab };
}

/**
 * Persist unified drawer open/closed preference.
 */
export function saveChatDrawerOpen(open, storage = defaultTopicStorage()) {
  const val = open ? "1" : "0";
  if (storage && typeof storage.setItem === "function") {
    storage.setItem(CHAT_DRAWER_OPEN_STORAGE_KEY, val);
  }
  return val;
}

/**
 * Persist unified drawer active tab ("topics" | "sessions" | "jobs").
 */
export function saveChatDrawerTab(tab, storage = defaultTopicStorage()) {
  const raw = String(tab || "").trim().toLowerCase();
  const norm = raw === "sessions" ? "sessions" : raw === "jobs" ? "jobs" : "topics";
  if (storage && typeof storage.setItem === "function") {
    storage.setItem(CHAT_DRAWER_TAB_STORAGE_KEY, norm);
  }
  return norm;
}

/**
 * Compute a deterministic palette tone index (0..9) from a topic ID.
 */
export function topicToneIndex(topicID) {
  const id = String(topicID || "").trim();
  if (!id) {
    return -1;
  }
  let h = 0x811c9dc5;
  for (let i = 0; i < id.length; i++) {
    h ^= id.charCodeAt(i);
    h = Math.imul(h, 0x01000193);
  }
  return (h >>> 0) % TOPIC_COLOR_PALETTE.length;
}

/**
 * Load an explicit user-picked topic tone override (0..9), or -1 if unset.
 */
export function loadTopicToneOverride(topicID, storage = defaultTopicStorage()) {
  const id = String(topicID || "").trim();
  if (!id || !storage || typeof storage.getItem !== "function") {
    return -1;
  }
  const raw = storage.getItem(`${TOPIC_COLOR_STORAGE_PREFIX}${id}`);
  if (raw === null || raw === undefined || raw === "") {
    return -1;
  }
  const n = Number.parseInt(String(raw), 10);
  if (!Number.isInteger(n) || n < 0 || n >= TOPIC_COLOR_PALETTE.length) {
    return -1;
  }
  return n;
}

/**
 * Persist or clear (pass null/-1) a user-picked topic tone override.
 */
export function saveTopicToneOverride(topicID, toneIndex, storage = defaultTopicStorage()) {
  const id = String(topicID || "").trim();
  if (!id || !storage) {
    return -1;
  }
  const key = `${TOPIC_COLOR_STORAGE_PREFIX}${id}`;
  if (toneIndex === null || toneIndex === undefined || toneIndex === "" || Number(toneIndex) < 0) {
    if (typeof storage.removeItem === "function") {
      storage.removeItem(key);
    }
    return -1;
  }
  const n = Number.parseInt(String(toneIndex), 10);
  if (!Number.isInteger(n) || n < 0 || n >= TOPIC_COLOR_PALETTE.length) {
    return -1;
  }
  if (typeof storage.setItem === "function") {
    storage.setItem(key, String(n));
  }
  return n;
}

/**
 * Resolve the active tone index (override when set, otherwise deterministic hash).
 */
export function resolveTopicTone(topicID, storage = defaultTopicStorage()) {
  const override = loadTopicToneOverride(topicID, storage);
  return override >= 0 ? override : topicToneIndex(topicID);
}

/**
 * Apply or clear `data-topic-tone` on a DOM element for the given topic ID.
 */
export function applyTopicTone(node, topicID, storage = defaultTopicStorage()) {
  if (!node || !node.dataset) {
    return -1;
  }
  const tone = resolveTopicTone(topicID, storage);
  if (tone >= 0) {
    node.dataset.topicTone = String(tone);
  } else {
    delete node.dataset.topicTone;
  }
  return tone;
}

/**
 * Detect an active `$slug` topic autocomplete trigger before the caret.
 * Ignores currency (`$50`), uppercase env vars (`$HOME`), and code spans.
 */
export function findTopicTrigger(text, cursorPos) {
  const src = String(text || "");
  const pos = Math.max(0, Math.min(typeof cursorPos === "number" ? cursorPos : src.length, src.length));
  const before = src.slice(0, pos);
  if ((before.match(/```/g) || []).length % 2 === 1) {
    return null;
  }
  const lastFence = before.lastIndexOf("```");
  const afterFence = lastFence >= 0 ? before.slice(lastFence + 3) : before;
  if ((afterFence.match(/`/g) || []).length % 2 === 1) {
    return null;
  }
  const match = /(?:^|\s)\$([a-z][a-z0-9-]*)?$/.exec(before);
  if (!match) {
    return null;
  }
  // If user typed `$` followed by nothing yet, allow it; if followed by digit/uppercase/space, regex won't match.
  const dollarIdx = before.lastIndexOf("$");
  if (dollarIdx < 0) {
    return null;
  }
  const afterDollar = before.slice(dollarIdx + 1);
  if (afterDollar !== "" && !/^[a-z][a-z0-9-]*$/.test(afterDollar)) {
    return null;
  }
  return {
    start: dollarIdx,
    end: pos,
    query: afterDollar,
  };
}

/**
 * Filter channel topics for `$` autocomplete, prioritizing ongoing topics ahead of archived/done ones.
 */
export function filterTopicsForAutocomplete(topics, query) {
  const q = String(query || "").trim().toLowerCase();
  const list = Array.isArray(topics) ? topics : [];
  const matches = (t) => {
    if (!q) {
      return true;
    }
    const slug = String(t.slug || "").toLowerCase();
    const title = String(t.title || "").toLowerCase();
    return slug.includes(q) || title.includes(q);
  };
  const score = (t) => {
    if (!q) {
      return 0;
    }
    const slug = String(t.slug || "").toLowerCase();
    if (slug.startsWith(q)) {
      return 0;
    }
    if (String(t.title || "").toLowerCase().startsWith(q)) {
      return 1;
    }
    return 2;
  };
  const ongoing = [];
  const archived = [];
  for (const t of list) {
    if (!t || !matches(t)) {
      continue;
    }
    if (t.status === "ongoing" || !t.status) {
      ongoing.push(t);
    } else {
      archived.push(t);
    }
  }
  const byScoreThenUpdated = (a, b) => {
    const sc = score(a) - score(b);
    if (sc !== 0) {
      return sc;
    }
    return String(b.updated_at || "").localeCompare(String(a.updated_at || ""));
  };
  ongoing.sort(byScoreThenUpdated);
  archived.sort(byScoreThenUpdated);
  return { ongoing, archived };
}

const ATTENTION_PRIORITY = {
  needs_user: 0,
  running: 1,
  queued: 2,
  waiting_agent: 3,
  open: 4,
  archived: 5,
  done: 6,
};

/**
 * Split and sort topics for the slide-in drawer: ongoing sorted by attention priority then pin/recency.
 */
export function sortTopicsForDrawer(topics) {
  const list = Array.isArray(topics) ? topics : [];
  const ongoing = [];
  const archived = [];
  for (const t of list) {
    if (!t) {
      continue;
    }
    if (t.status === "ongoing" || !t.status) {
      ongoing.push(t);
    } else {
      archived.push(t);
    }
  }
  ongoing.sort((a, b) => {
    const pa = ATTENTION_PRIORITY[a.attention_state || "open"] ?? 4;
    const pb = ATTENTION_PRIORITY[b.attention_state || "open"] ?? 4;
    if (pa !== pb) {
      return pa - pb;
    }
    if (Boolean(a.pinned) !== Boolean(b.pinned)) {
      return a.pinned ? -1 : 1;
    }
    return String(b.updated_at || "").localeCompare(String(a.updated_at || ""));
  });
  archived.sort((a, b) => String(b.updated_at || "").localeCompare(String(a.updated_at || "")));
  return { ongoing, archived };
}

export function topicDotClass(state) {
  switch (state) {
    case "needs_user":
      return "topic-dot topic-dot-needs";
    case "running":
      return "topic-dot topic-dot-running";
    case "queued":
      return "topic-dot topic-dot-queued";
    case "waiting_agent":
      return "topic-dot topic-dot-agent";
    case "archived":
    case "done":
      return "topic-dot topic-dot-archived";
    default:
      return "topic-dot topic-dot-open";
  }
}

export function formatTopicStatusText(t) {
  if (!t) {
    return "";
  }
  if (t.attention_state === "needs_user") {
    const n = t.pending_approvals || 0;
    if (n > 0) {
      return n > 1 ? `Needs approval (${n})` : "Needs approval";
    }
    return "Needs action";
  }
  if (t.attention_state === "running" && t.active_run) {
    const run = t.active_run;
    const activeTools = Array.isArray(run.active_tools) ? run.active_tools : [];
    if (activeTools.length > 1) {
      const names = activeTools.slice(0, 2).map((a) => a && a.name).filter(Boolean).join(", ");
      return `Running ${activeTools.length} tools${names ? `: ${names}` : ""}`;
    }
    if (activeTools.length === 1 && activeTools[0] && activeTools[0].name) {
      return `Calling ${activeTools[0].name}`;
    }
    if (run.tool_name) {
      return `Calling ${run.tool_name}`;
    }
    if (run.phase === "streaming") {
      return "Writing";
    }
    if (!run.model || run.phase === "routing") {
      return "Routing";
    }
    if (run.round > 1) {
      return `Thinking · round ${run.round}/${run.max_rounds || 60}`;
    }
    return "Thinking";
  }
  if (t.attention_state === "queued") {
    return `${t.queued_count || 1} queued`;
  }
  if (t.attention_state === "waiting_agent") {
    return "Waiting on agent";
  }
  if (t.status === "archived") {
    return "Archived";
  }
  if (t.status === "done") {
    return "Done";
  }
  if (t.active_timers > 0) {
    return t.active_timers > 1 ? `${t.active_timers} scheduled checks` : "Scheduled check";
  }
  return "Open";
}

/**
 * Create a non-obstructive slide-in Topics drawer attached to the chat shell.
 */
/**
 * Return true when source topic can be merged into target topic.
 */
export function canMergeTopics(source, target) {
  if (!source || !target || !source.id || !target.id || source.id === target.id) {
    return false;
  }
  if (source.channel_id && target.channel_id && source.channel_id !== target.channel_id) {
    return false;
  }
  const sBusy = source.attention_state === "running";
  const tBusy = target.attention_state === "running";
  if (sBusy && tBusy) {
    return false;
  }
  return true;
}

/**
 * Replace a single channel's snapshot inside the aggregated cross-channel topics array.
 */
export function mergeChannelTopicsSnapshot(allTopics, channelID, channelTopics) {
  const ch = String(channelID || "").trim();
  const kept = (Array.isArray(allTopics) ? allTopics : []).filter(
    (t) => t && String(t.channel_id || "").trim() !== ch,
  );
  const next = (Array.isArray(channelTopics) ? channelTopics : [])
    .filter(Boolean)
    .map((t) => (t.channel_id ? t : { ...t, channel_id: ch }));
  return [...kept, ...next];
}

/**
 * Collect ordered per-channel summary chips from an aggregated topic list.
 */
export function collectDrawerChannelChips(topics, activeChannel = "") {
  const active = String(activeChannel || "").trim();
  const byCh = new Map();
  for (const t of Array.isArray(topics) ? topics : []) {
    if (!t) {
      continue;
    }
    const ch = String(t.channel_id || "").trim();
    if (!ch || ch === "events") {
      continue;
    }
    let rec = byCh.get(ch);
    if (!rec) {
      rec = { channel: ch, ongoingCount: 0, hasNeeds: false, hasRunning: false, totalCount: 0 };
      byCh.set(ch, rec);
    }
    rec.totalCount += 1;
    if (t.status === "ongoing" || !t.status) {
      rec.ongoingCount += 1;
      if (t.attention_state === "needs_user") {
        rec.hasNeeds = true;
      }
      if (t.attention_state === "running" || t.attention_state === "queued") {
        rec.hasRunning = true;
      }
    }
  }
  const list = Array.from(byCh.values());
  list.sort((a, b) => {
    const aActive = a.channel === active ? 0 : 1;
    const bActive = b.channel === active ? 0 : 1;
    if (aActive !== bActive) {
      return aActive - bActive;
    }
    if (a.hasNeeds !== b.hasNeeds) {
      return a.hasNeeds ? -1 : 1;
    }
    if (a.hasRunning !== b.hasRunning) {
      return a.hasRunning ? -1 : 1;
    }
    if (a.ongoingCount !== b.ongoingCount) {
      return b.ongoingCount - a.ongoingCount;
    }
    return a.channel.localeCompare(b.channel);
  });
  return list;
}

/**
 * Parse `/merge $src $dst` or `/merge $dst` slash commands.
 */
export function parseSlashMerge(text) {
  const parts = String(text || "").trim().split(/\s+/).filter(Boolean);
  if (parts.length < 2 || parts.length > 3 || parts[0].toLowerCase() !== "/merge") {
    return null;
  }
  const cleanTok = (tok) => String(tok || "").replace(/^\$/, "").trim().toLowerCase();
  if (parts.length === 2) {
    const dst = cleanTok(parts[1]);
    return dst ? { sourceSlug: "", targetSlug: dst } : null;
  }
  const src = cleanTok(parts[1]);
  const dst = cleanTok(parts[2]);
  if (!src || !dst || src === dst) {
    return null;
  }
  return { sourceSlug: src, targetSlug: dst };
}

export function createTopicsDrawer({
  onFocusTopic,
  onCreateTopic,
  onToggleStatus,
  onTogglePin,
  onStopTopic,
  onMergeTopic,
  onRenameTopic,
  onClose,
  sessionsPane = null,
  schedulesPane = null,
  initialTab = "topics",
  hideTopicsTab = false,
  onTabChange = null,
  onOpenChange = null,
}) {
  let isOpen = false;
  let showArchived = false;
  let filterText = "";
  let channelFilter = "all";
  let currentChannel = "general";
  let currentTopics = [];
  let currentFocusedID = "";
  let mergePickerTopicID = "";
  let renameTopicID = "";
  let draggingTopicID = "";
  let sessionsBadge = { count: 0, tone: "none" };
  let schedulesBadge = { count: 0 };
  const resolveInitTab = () => {
    const raw = String(initialTab || "").trim().toLowerCase();
    if (raw === "jobs" && schedulesPane) {
      return "jobs";
    }
    if (raw === "sessions" && sessionsPane) {
      return "sessions";
    }
    if (hideTopicsTab) {
      return sessionsPane ? "sessions" : schedulesPane ? "jobs" : "topics";
    }
    return "topics";
  };
  let activeTab = resolveInitTab();

  const channelChipsEl = el("div", { className: "chips-row topics-channel-chips hidden" });
  const searchIn = el("input", {
    type: "search",
    className: "topics-search",
    placeholder: "Filter topics…",
    "aria-label": "Filter topics",
  });
  const titleEl = el("strong", { text: "Topics" });
  const filterWrapEl = el("div", { className: "topics-drawer-filter" }, channelChipsEl, searchIn);
  const bodyEl = el("div", { className: "topics-drawer-body" });
  const backdrop = el("div", {
    className: "topics-drawer-backdrop hidden",
    onclick: () => setOpen(false),
  });

  const newTopicBtn = el("button", {
    type: "button",
    className: "btn btn-sm",
    text: "+ New",
    title: "Create a new topic in this channel",
    onclick: () => onCreateTopic && onCreateTopic(),
  });
  const spawnSessionBtn = el("button", {
    type: "button",
    className: "btn btn-sm hidden",
    text: "+ Spawn",
    title: "Spawn a Fleet agent session",
    onclick: () => sessionsPane && sessionsPane.onToggleSpawn && sessionsPane.onToggleSpawn(),
  });
  const refreshSessionsBtn = el("button", {
    type: "button",
    className: "btn btn-sm hidden",
    text: "↻",
    title: "Refresh agent sessions",
    "aria-label": "Refresh agent sessions",
    onclick: () => sessionsPane && sessionsPane.onRefresh && sessionsPane.onRefresh(),
  });
  const newScheduleBtn = el("button", {
    type: "button",
    className: "btn btn-sm hidden",
    text: "+ New",
    title: "Create a new scheduled timer",
    onclick: () => schedulesPane && schedulesPane.onOpenCreate && schedulesPane.onOpenCreate(),
  });
  const refreshSchedulesBtn = el("button", {
    type: "button",
    className: "btn btn-sm hidden",
    text: "↻",
    title: "Refresh scheduled jobs",
    "aria-label": "Refresh scheduled jobs",
    onclick: () => schedulesPane && schedulesPane.onRefresh && schedulesPane.onRefresh(),
  });

  const topicsTabDot = el("span", { className: "topic-dot topic-dot-open hidden" });
  const topicsTabCount = el("span", { className: "drawer-tab-count hidden" });
  const sessionsTabDot = el("span", { className: "topic-dot topic-dot-open hidden" });
  const sessionsTabCount = el("span", { className: "drawer-tab-count hidden" });
  const jobsTabCount = el("span", { className: "drawer-tab-count hidden" });

  let topicsTabBtn = null;
  let sessionsTabBtn = null;
  let jobsTabBtn = null;
  let headLeftEl = el("div", { className: "actions-row" }, titleEl);

  if (sessionsPane || schedulesPane) {
    const tabButtons = [];
    topicsTabBtn = el(
      "button",
      {
        type: "button",
        role: "tab",
        className: `drawer-tab${hideTopicsTab ? " hidden" : ""}`,
        "aria-selected": "false",
        onclick: () => setActiveTab("topics"),
      },
      topicsTabDot,
      el("span", { text: "Topics" }),
      topicsTabCount,
    );
    tabButtons.push(topicsTabBtn);
    if (sessionsPane) {
      sessionsTabBtn = el(
        "button",
        {
          type: "button",
          role: "tab",
          className: "drawer-tab",
          "aria-selected": "false",
          onclick: () => setActiveTab("sessions"),
        },
        sessionsTabDot,
        el("span", { text: "Sessions" }),
        sessionsTabCount,
      );
      tabButtons.push(sessionsTabBtn);
    }
    if (schedulesPane) {
      jobsTabBtn = el(
        "button",
        {
          type: "button",
          role: "tab",
          className: "drawer-tab",
          "aria-selected": "false",
          onclick: () => setActiveTab("jobs"),
        },
        el("span", { text: "Jobs" }),
        jobsTabCount,
      );
      tabButtons.push(jobsTabBtn);
    }
    headLeftEl = el(
      "div",
      { className: "drawer-tab-bar", role: "tablist", "aria-label": "Drawer sections" },
      ...tabButtons,
    );
  }

  const syncTabUI = () => {
    const onSessions = Boolean(sessionsPane) && activeTab === "sessions";
    const onJobs = Boolean(schedulesPane) && activeTab === "jobs";
    const onTopics = !onSessions && !onJobs;
    if (topicsTabBtn) {
      topicsTabBtn.classList.toggle("active", onTopics);
      topicsTabBtn.setAttribute("aria-selected", String(onTopics));
    }
    if (sessionsTabBtn) {
      sessionsTabBtn.classList.toggle("active", onSessions);
      sessionsTabBtn.setAttribute("aria-selected", String(onSessions));
    }
    if (jobsTabBtn) {
      jobsTabBtn.classList.toggle("active", onJobs);
      jobsTabBtn.setAttribute("aria-selected", String(onJobs));
    }
    filterWrapEl.classList.toggle("hidden", !onTopics);
    bodyEl.classList.toggle("hidden", !onTopics);
    if (sessionsPane && sessionsPane.rootEl) {
      sessionsPane.rootEl.classList.toggle("hidden", !onSessions);
    }
    if (schedulesPane && schedulesPane.rootEl) {
      schedulesPane.rootEl.classList.toggle("hidden", !onJobs);
    }
    newTopicBtn.classList.toggle("hidden", !onTopics);
    spawnSessionBtn.classList.toggle("hidden", !onSessions);
    refreshSessionsBtn.classList.toggle("hidden", !onSessions);
    newScheduleBtn.classList.toggle("hidden", !onJobs);
    refreshSchedulesBtn.classList.toggle("hidden", !onJobs);
    if (sessionsPane && sessionsPane.isSpawnOpen) {
      spawnSessionBtn.classList.toggle("active", Boolean(sessionsPane.isSpawnOpen()));
    }
  };

  const syncJobsTabBadge = () => {
    const count = Number(schedulesBadge.count || 0);
    jobsTabCount.textContent = count > 0 ? String(count) : "";
    jobsTabCount.classList.toggle("hidden", count <= 0);
  };

  const syncSessionsTabBadge = () => {
    const count = Number(sessionsBadge.count || 0);
    const tone = String(sessionsBadge.tone || "none");
    sessionsTabCount.textContent = count > 0 ? String(count) : "";
    sessionsTabCount.classList.toggle("hidden", count <= 0);
    if (tone === "needs") {
      sessionsTabDot.className = "topic-dot topic-dot-needs";
    } else if (tone === "running") {
      sessionsTabDot.className = "topic-dot topic-dot-running";
    } else if (tone === "open") {
      sessionsTabDot.className = "topic-dot topic-dot-open";
    } else {
      sessionsTabDot.className = "topic-dot hidden";
    }
  };

  const syncTopicsTabBadge = () => {
    const { ongoing } = sortTopicsForDrawer(currentTopics);
    topicsTabCount.textContent = ongoing.length > 0 ? String(ongoing.length) : "";
    topicsTabCount.classList.toggle("hidden", ongoing.length === 0);
    const hasNeeds = ongoing.some((t) => t.attention_state === "needs_user");
    const hasRunning = ongoing.some((t) => t.attention_state === "running" || t.attention_state === "queued");
    if (hasNeeds) {
      topicsTabDot.className = "topic-dot topic-dot-needs";
    } else if (hasRunning) {
      topicsTabDot.className = "topic-dot topic-dot-running";
    } else if (ongoing.length > 0) {
      topicsTabDot.className = "topic-dot topic-dot-open";
    } else {
      topicsTabDot.className = "topic-dot hidden";
    }
  };

  const drawer = el(
    "aside",
    {
      className: "topics-drawer",
      role: "dialog",
      "aria-label": sessionsPane ? "Topics and sessions drawer" : "Channel topics",
      "aria-hidden": "true",
      inert: true,
    },
    el(
      "div",
      { className: "topics-drawer-head" },
      headLeftEl,
      el(
        "div",
        { className: "actions-row drawer-head-actions" },
        newTopicBtn,
        spawnSessionBtn,
        refreshSessionsBtn,
        newScheduleBtn,
        refreshSchedulesBtn,
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "×",
          "aria-label": "Close drawer",
          onclick: () => setOpen(false),
        }),
      ),
    ),
    filterWrapEl,
    bodyEl,
    sessionsPane ? sessionsPane.rootEl : null,
    schedulesPane ? schedulesPane.rootEl : null,
  );

  const renderCard = (t, hasMultipleChannels = false) => {
    const topicChannel = String(t.channel_id || "").trim();
    const isOtherChannel = Boolean(topicChannel && currentChannel && topicChannel !== currentChannel);
    const isFocused = Boolean(currentFocusedID && currentFocusedID === t.id && !isOtherChannel);
    const isArchived = t.status === "archived" || t.status === "done";
    const statusText = formatTopicStatusText(t);
    const modelText = t.model ? (t.model === "auto" ? "Auto" : String(t.model).split("/").pop()) : "";
    const preview = t.last_preview || "";
    const acts = [];
    acts.push(
      el("button", {
        type: "button",
        className: `btn btn-sm${isFocused ? " btn-primary" : ""}`,
        text: isOtherChannel ? "Open" : isFocused ? "Focused" : "Focus",
        title: isOtherChannel ? `Switch to #${topicChannel} and focus this topic` : "",
        onclick: () => {
          if (onFocusTopic) {
            onFocusTopic(isFocused ? "" : t.id, isFocused ? null : t);
          }
        },
      }),
    );
    if (t.attention_state === "running" || t.attention_state === "queued") {
      acts.push(
        el("button", {
          type: "button",
          className: "btn btn-sm btn-danger",
          text: "Stop",
          onclick: () => onStopTopic && onStopTopic(t.id, t),
        }),
      );
    }
    acts.push(
      el("button", {
        type: "button",
        className: "btn btn-sm",
        text: t.pinned ? "Unpin" : "Pin",
        title: t.pinned ? "Unpin topic" : "Pin topic (prevents auto-archive)",
        onclick: () => onTogglePin && onTogglePin(t),
      }),
    );
    acts.push(
      el("button", {
        type: "button",
        className: "btn btn-sm",
        text: isArchived ? "Reopen" : "✓ Done",
        onclick: () => onToggleStatus && onToggleStatus(t, isArchived ? "ongoing" : "done"),
      }),
    );
    const mergeTargets = currentTopics.filter((other) => canMergeTopics(t, other));
    if (onMergeTopic && mergeTargets.length > 0) {
      const pickerOpen = mergePickerTopicID === t.id;
      acts.push(
        el("button", {
          type: "button",
          className: `btn btn-sm${pickerOpen ? " btn-primary" : ""}`,
          text: "Merge ▾",
          title: "Merge this topic into another topic (or drag onto another card)",
          onclick: (ev) => {
            ev.stopPropagation();
            mergePickerTopicID = pickerOpen ? "" : t.id;
            renameTopicID = "";
            render();
          },
        }),
      );
    }
    if (onRenameTopic) {
      const editing = renameTopicID === t.id;
      acts.push(
        el("button", {
          type: "button",
          className: `btn btn-sm${editing ? " btn-primary" : ""}`,
          text: "Rename",
          title: "Rename topic (locks title from auto-updates)",
          onclick: (ev) => {
            ev.stopPropagation();
            renameTopicID = editing ? "" : t.id;
            mergePickerTopicID = "";
            render();
          },
        }),
      );
    }

    let renameRowEl = null;
    if (renameTopicID === t.id && onRenameTopic) {
      const renameIn = el("input", {
        type: "text",
        className: "topic-rename-input",
        value: t.title || "",
        "aria-label": "New topic title",
      });
      const submitRename = () => {
        const nextTitle = renameIn.value.trim();
        renameTopicID = "";
        if (nextTitle && nextTitle !== t.title) {
          onRenameTopic(t, nextTitle);
        } else {
          render();
        }
      };
      renameIn.addEventListener("keydown", (ev) => {
        ev.stopPropagation();
        if (ev.key === "Enter") {
          ev.preventDefault();
          submitRename();
        } else if (ev.key === "Escape") {
          ev.preventDefault();
          renameTopicID = "";
          render();
        }
      });
      renameRowEl = el(
        "div",
        { className: "topic-rename-row", onclick: (ev) => ev.stopPropagation() },
        renameIn,
        el("button", { type: "button", className: "btn btn-sm btn-primary", text: "Save", onclick: submitRename }),
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Cancel",
          onclick: () => {
            renameTopicID = "";
            render();
          },
        }),
      );
      setTimeout(() => {
        renameIn.focus();
        renameIn.select();
      }, 0);
    }

    let mergePickerEl = null;
    if (mergePickerTopicID === t.id && mergeTargets.length > 0) {
      const sortedTargets = sortTopicsForDrawer(mergeTargets);
      const orderedTargets = [...sortedTargets.ongoing, ...sortedTargets.archived];
      mergePickerEl = el(
        "div",
        { className: "topic-merge-picker" },
        el("div", { className: "small muted", text: `Merge "${t.title || t.slug}" into:` }),
        ...orderedTargets.slice(0, 8).map((dst) => {
          const optBtn = el(
            "button",
            {
              type: "button",
              className: "topic-merge-option",
              onclick: (ev) => {
                ev.stopPropagation();
                mergePickerTopicID = "";
                onMergeTopic(t, dst);
              },
            },
            el("span", { className: topicDotClass(dst.attention_state) }),
            el("code", { className: "inline-code small", text: `$${dst.slug}` }),
            el("span", { className: "topic-ac-title", text: dst.title || "" }),
          );
          applyTopicTone(optBtn, dst.id);
          return optBtn;
        }),
      );
    }

    const card = el(
      "div",
      {
        className: `topic-card${isFocused ? " topic-card-active" : ""}`,
        draggable: Boolean(onMergeTopic && mergeTargets.length > 0),
        title: onMergeTopic && mergeTargets.length > 0 ? "Drag onto another topic to merge" : "",
      },
      el(
        "div",
        {
          className: "topic-card-main",
          onclick: () => onFocusTopic && onFocusTopic(t.id, t),
        },
        el(
          "div",
          { className: "topic-card-head" },
          el("span", { className: topicDotClass(t.attention_state) }),
          el("span", { className: "topic-card-title", text: t.title || t.slug }),
          t.pinned ? badge("pinned", "info") : null,
          el("span", { className: "small muted topic-card-time", text: relTime(t.updated_at) }),
        ),
        el(
          "div",
          { className: "topic-card-meta small muted" },
          topicChannel && (hasMultipleChannels || isOtherChannel)
            ? el("span", {
                className: `topic-channel-tag${isOtherChannel ? " topic-channel-tag-other" : ""}`,
                text: `#${topicChannel}`,
              })
            : null,
          el("code", { className: "inline-code", text: `$${t.slug}` }),
          statusText ? el("span", { text: ` · ${statusText}` }) : null,
          modelText ? el("span", { className: "mono", text: ` · ${modelText}` }) : null,
        ),
        preview ? el("div", { className: "topic-card-preview small muted", text: preview }) : null,
      ),
      el("div", { className: "actions-row topic-card-actions" }, ...acts),
      renameRowEl,
      mergePickerEl,
    );
    applyTopicTone(card, t.id);

    if (onMergeTopic && currentTopics.length > 1) {
      card.addEventListener("dragstart", (ev) => {
        draggingTopicID = t.id;
        card.classList.add("topic-card-dragging");
        if (ev.dataTransfer) {
          ev.dataTransfer.effectAllowed = "move";
          ev.dataTransfer.setData("text/plain", t.id);
        }
      });
      card.addEventListener("dragend", () => {
        draggingTopicID = "";
        card.classList.remove("topic-card-dragging");
      });
      card.addEventListener("dragover", (ev) => {
        const srcID = draggingTopicID;
        const src = currentTopics.find((item) => item.id === srcID);
        if (!src || !canMergeTopics(src, t)) {
          return;
        }
        ev.preventDefault();
        if (ev.dataTransfer) {
          ev.dataTransfer.dropEffect = "move";
        }
        card.classList.add("topic-card-drop-target");
      });
      card.addEventListener("dragleave", () => {
        card.classList.remove("topic-card-drop-target");
      });
      card.addEventListener("drop", (ev) => {
        card.classList.remove("topic-card-drop-target");
        const srcID = draggingTopicID || (ev.dataTransfer && ev.dataTransfer.getData("text/plain")) || "";
        draggingTopicID = "";
        const src = currentTopics.find((item) => item.id === srcID);
        if (!src || !canMergeTopics(src, t)) {
          return;
        }
        ev.preventDefault();
        mergePickerTopicID = "";
        onMergeTopic(src, t);
      });
    }
    return card;
  };

  const renderChannelChips = (channelChips) => {
    clear(channelChipsEl);
    if (channelChips.length <= 1) {
      channelChipsEl.classList.add("hidden");
      return;
    }
    channelChipsEl.classList.remove("hidden");
    const totalOngoing = channelChips.reduce((sum, c) => sum + c.ongoingCount, 0);
    channelChipsEl.appendChild(
      el("button", {
        type: "button",
        className: `chip${channelFilter === "all" ? " active" : ""}`,
        text: totalOngoing > 0 ? `All (${totalOngoing})` : "All",
        onclick: () => {
          channelFilter = "all";
          render();
        },
      }),
    );
    for (const c of channelChips) {
      const dotClass = c.hasNeeds
        ? "topic-dot topic-dot-needs"
        : c.hasRunning
          ? "topic-dot topic-dot-running"
          : "";
      channelChipsEl.appendChild(
        el(
          "button",
          {
            type: "button",
            className: `chip${channelFilter === c.channel ? " active" : ""}`,
            onclick: () => {
              channelFilter = channelFilter === c.channel ? "all" : c.channel;
              render();
            },
          },
          dotClass ? el("span", { className: dotClass }) : null,
          el("span", { text: c.ongoingCount > 0 ? `#${c.channel} (${c.ongoingCount})` : `#${c.channel}` }),
        ),
      );
    }
  };

  const render = () => {
    const channelChips = collectDrawerChannelChips(currentTopics, currentChannel);
    if (channelFilter !== "all" && !channelChips.some((c) => c.channel === channelFilter)) {
      channelFilter = "all";
    }
    const hasMultipleChannels = channelChips.length > 1;
    renderChannelChips(channelChips);
    if (channelFilter !== "all") {
      titleEl.textContent = `Topics · #${channelFilter}`;
    } else if (hasMultipleChannels) {
      titleEl.textContent = "Topics · All channels";
    } else {
      titleEl.textContent = `Topics · #${currentChannel}`;
    }
    clear(bodyEl);
    if (currentChannel !== "events") {
      const allBtn = el(
        "button",
        {
          type: "button",
          className: `topic-all-btn${currentFocusedID === "" ? " active" : ""}`,
          onclick: () => onFocusTopic && onFocusTopic("", null),
        },
        el("span", { text: `◉ All messages in #${currentChannel}` }),
        currentFocusedID === "" ? badge("active", "ok") : null,
      );
      bodyEl.appendChild(allBtn);
    }

    const q = filterText.trim().toLowerCase();
    const byChannel =
      channelFilter !== "all"
        ? currentTopics.filter((t) => String((t && t.channel_id) || "").trim() === channelFilter)
        : currentTopics;
    const filtered = q
      ? byChannel.filter(
          (t) =>
            String(t.title || "").toLowerCase().includes(q) ||
            String(t.slug || "").toLowerCase().includes(q) ||
            String(t.last_preview || "").toLowerCase().includes(q) ||
            String(t.channel_id || "").toLowerCase().includes(q) ||
            `#${String(t.channel_id || "").toLowerCase()}`.includes(q),
        )
      : byChannel;
    const { ongoing, archived } = sortTopicsForDrawer(filtered);

    bodyEl.appendChild(el("div", { className: "topic-section-label small muted", text: `ONGOING (${ongoing.length})` }));
    if (ongoing.length === 0) {
      bodyEl.appendChild(
        el("div", {
          className: "small muted topic-empty-note",
          text: q ? "No matching ongoing topics." : "No ongoing topics yet. Send a message in chat to start one.",
        }),
      );
    } else {
      for (const t of ongoing) {
        bodyEl.appendChild(renderCard(t, hasMultipleChannels));
      }
    }

    if (archived.length > 0) {
      const archToggle = el("button", {
        type: "button",
        className: "topic-archive-toggle small muted",
        text: `${showArchived || q ? "▾" : "▸"} Archived & done (${archived.length})`,
        onclick: () => {
          showArchived = !showArchived;
          render();
        },
      });
      bodyEl.appendChild(archToggle);
      if (showArchived || q) {
        for (const t of archived) {
          bodyEl.appendChild(renderCard(t, hasMultipleChannels));
        }
      }
    }
  };

  searchIn.addEventListener("input", () => {
    filterText = searchIn.value;
    render();
  });

  function setActiveTab(nextTab) {
    if (!sessionsPane && !schedulesPane) {
      activeTab = "topics";
      syncTabUI();
      return activeTab;
    }
    const norm = String(nextTab || "").toLowerCase();
    let target = "topics";
    if (norm === "jobs" && schedulesPane) {
      target = "jobs";
    } else if (norm === "sessions" && sessionsPane) {
      target = "sessions";
    } else if (hideTopicsTab) {
      target = sessionsPane ? "sessions" : schedulesPane ? "jobs" : "topics";
    }
    const changed = activeTab !== target;
    activeTab = target;
    syncTabUI();
    if (isOpen && activeTab === "sessions" && sessionsPane && sessionsPane.onActivate) {
      sessionsPane.onActivate();
    } else if (isOpen && activeTab === "jobs" && schedulesPane && schedulesPane.onActivate) {
      schedulesPane.onActivate();
    } else if (isOpen && activeTab === "topics") {
      render();
    }
    if (changed && onTabChange) {
      onTabChange(activeTab);
    }
    return activeTab;
  }

  function setOpen(next) {
    isOpen = Boolean(next);
    drawer.classList.toggle("open", isOpen);
    drawer.setAttribute("aria-hidden", isOpen ? "false" : "true");
    if (isOpen) {
      drawer.removeAttribute("inert");
    } else {
      drawer.setAttribute("inert", "");
    }
    backdrop.classList.toggle("hidden", !isOpen);
    syncTabUI();
    if (isOpen) {
      if (activeTab === "sessions" && sessionsPane && sessionsPane.onActivate) {
        sessionsPane.onActivate();
      } else if (activeTab === "jobs" && schedulesPane && schedulesPane.onActivate) {
        schedulesPane.onActivate();
      } else {
        render();
      }
    } else if (onClose) {
      onClose();
    }
    if (onOpenChange) {
      onOpenChange(isOpen);
    }
  }

  syncTabUI();
  syncSessionsTabBadge();
  syncTopicsTabBadge();
  syncJobsTabBadge();

  return {
    drawerEl: drawer,
    backdropEl: backdrop,
    isOpen: () => isOpen,
    setOpen,
    toggle: () => setOpen(!isOpen),
    getActiveTab: () => activeTab,
    getChannelFilter: () => channelFilter,
    setActiveTab,
    syncActionState: () => syncTabUI(),
    setSessionsBadge: (next) => {
      sessionsBadge = next && typeof next === "object" ? next : { count: 0, tone: "none" };
      syncSessionsTabBadge();
    },
    setSchedulesBadge: (next) => {
      schedulesBadge = next && typeof next === "object" ? next : { count: 0 };
      syncJobsTabBadge();
    },
    update: ({ channel, topics, focusedTopicID }) => {
      currentChannel = channel || currentChannel;
      currentTopics = Array.isArray(topics) ? topics : [];
      currentFocusedID = focusedTopicID || "";
      syncTopicsTabBadge();
      render();
    },
  };
}
