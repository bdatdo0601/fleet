import { api, badge, clear, closeModal, confirmDialog, copyText, el, field, formatBytes, isUserActivelyViewing, openModal, sendReadReceipt, state, svgIcon, syncWebPresence, toast } from "./lib.js";
import {
  buildClientContextPayload,
  clearCachedLocation,
  formatLocationButtonState,
  isGeolocationAvailable,
  loadCachedLocation,
  loadLocationOptIn,
  quantizeClientLocation,
  saveCachedLocation,
  saveLocationOptIn,
} from "./chat_location.js";
import { patchStreamingMarkdownDOM, renderMarkdownDOM } from "./chat_markdown.js";
import { renderA2UISurface } from "./chat_a2ui.js";
import { handleWidgetBridgeMessage } from "./chat_widget_bridge.js";
import { renderMCPOAuthCard, subscribeMCPOAuthDone } from "./chat_oauth.js";
import { openAssistantSettingsModal } from "./chat_settings.js";
import { openSandboxWorkspaceModal } from "./chat_workspace.js";
import {
  TOPIC_COLOR_PALETTE,
  applyTopicTone,
  createTopicsDrawer,
  filterTopicsForAutocomplete,
  findTopicTrigger,
  loadChatDrawerPrefs,
  loadTopicToneOverride,
  parseSlashMerge,
  resolveTopicTone,
  saveChatDrawerOpen,
  saveChatDrawerTab,
  saveTopicToneOverride,
  sortTopicsForDrawer,
  topicDotClass,
} from "./chat_topics.js";
import {
  createSessionsDrawerPane,
  formatAskInChatPrompt,
  summarizeDrawerBadge,
} from "./chat_sessions.js";
import {
  DETAIL_VISIBILITY_OPTIONS,
  formatElapsedSince,
  formatToolDuration,
  loadDetailVisibility,
  renderThinkingIndicator,
  renderToolStepsDisclosure,
  renderWorkTimeline,
  saveDetailVisibility,
} from "./chat_work.js";

export { formatElapsedSince, formatToolDuration, renderToolStepsDisclosure };

export function shouldHandleWidgetActionMessage(ev) {
  return Boolean(
    ev &&
      ev.data &&
      ev.data.type === "fleet-widget-action" &&
      ev.data.action &&
      ev.origin === "null"
  );
}

const MODEL_CHOICES = [
  { value: "", label: "Channel / Default" },
  { value: "auto", label: "Auto (Decision Router)" },
  { value: "anthropic/claude-haiku-5.5", label: "Claude Haiku 5.5 (Fast Daily)" },
  { value: "thinkingmachines/inkling-2-mini", label: "Inkling 2 Mini (Ultra-Cheap)" },
  { value: "meta/muse-ember", label: "Muse Ember (Fast Agent)" },
  { value: "thinkingmachines/inkling-2-small", label: "Inkling 2 Small (Coding/Agent)" },
  { value: "deepseek/deepseek-v4.1-flash-1017", label: "DeepSeek V4.1 Flash (Low TTFT)" },
  { value: "openai/gpt-6-luna", label: "GPT-6 Luna" },
  { value: "openai/gpt-6.1-terra", label: "GPT-6.1 Terra (Mid)" },
  { value: "meta/muse-spark-open", label: "Muse Spark Open" },
  { value: "google/gemini-4-hydrogen", label: "Gemini 4 Hydrogen" },
  { value: "openai/gpt-6.2-sol", label: "GPT-6.2 Sol (Frontier Value)" },
  { value: "anthropic/claude-sonnet-5.5", label: "Claude Sonnet 5.5" },
  { value: "google/gemini-4-neon", label: "Gemini 4 Neon (Top Coding)" },
  { value: "anthropic/claude-opus-5.5", label: "Claude Opus 5.5 (Peak)" },
  { value: "openai/gpt-6.2-astra", label: "GPT-6.2 Astra (Peak)" },
];

const PRIVILEGED_WIDGET_DIRECTIVES = new Set(["auto-approve", "autoapprove", "yolo"]);

/**
 * Classify an action string sent from an interactive widget iframe.
 * Privileged directives like /auto-approve or /yolo are blocked; other leading slash commands require confirmation.
 */
export function classifyWidgetAction(action) {
  const trimmed = String(action || "").trim();
  if (!trimmed) {
    return { kind: "empty" };
  }
  const tokens = trimmed.split(/\s+/);
  for (let i = 0; i < tokens.length; i++) {
    const tok = tokens[i];
    if (!tok.startsWith("/")) {
      break;
    }
    const key = tok.slice(1).toLowerCase();
    if (PRIVILEGED_WIDGET_DIRECTIVES.has(key)) {
      return { kind: "block", directive: `/${key}` };
    }
  }
  if (trimmed.startsWith("/")) {
    return { kind: "confirm", action: trimmed };
  }
  return { kind: "allow", action: trimmed };
}

export function parseChatSub(sub) {
  const raw = String(sub || "").trim();
  if (!raw) {
    return { channel: "", topicId: "", msgId: "" };
  }
  const qIdx = raw.indexOf("?");
  if (qIdx < 0) {
    return { channel: decodeURIComponent(raw), topicId: "", msgId: "" };
  }
  const chPart = raw.slice(0, qIdx).trim();
  const params = new URLSearchParams(raw.slice(qIdx + 1));
  return {
    channel: chPart ? decodeURIComponent(chPart) : "",
    topicId: (params.get("topic") || "").trim(),
    msgId: (params.get("msg") || "").trim(),
  };
}

/**
 * Determine the initial focused topic ID for a chat route render.
 */
export function resolveInitialFocusedTopic({ isEventsFeed = false, parsedSub = null, savedTopicID = "" } = {}) {
  if (isEventsFeed) {
    return "";
  }
  if (parsedSub && parsedSub.msgId) {
    return "";
  }
  if (parsedSub && parsedSub.topicId) {
    return parsedSub.topicId;
  }
  return savedTopicID || "";
}

/**
 * Compute clamped scrollTop to center targetEl within container without scrolling ancestors.
 */
export function computeCenteredScrollTop(container, targetEl) {
  if (!container || !targetEl) {
    return null;
  }
  let targetTop;
  let targetHeight;
  if (typeof container.getBoundingClientRect === "function" && typeof targetEl.getBoundingClientRect === "function") {
    const cRect = container.getBoundingClientRect();
    const tRect = targetEl.getBoundingClientRect();
    targetTop = (container.scrollTop || 0) + (tRect.top - cRect.top);
    targetHeight = tRect.height || targetEl.offsetHeight || 0;
  } else {
    targetTop = targetEl.offsetTop || 0;
    targetHeight = targetEl.offsetHeight || 0;
  }
  const viewHeight = container.clientHeight || 0;
  const maxScroll = Math.max(0, (container.scrollHeight || 0) - viewHeight);
  const desired = targetTop - Math.max(0, (viewHeight - targetHeight) / 2);
  return Math.max(0, Math.min(maxScroll, Math.round(desired)));
}

/**
 * Scroll targetEl into view inside container without scrolling outer layout containers.
 */
export function scrollMessageIntoContainer(container, targetEl, { behavior = "auto" } = {}) {
  const top = computeCenteredScrollTop(container, targetEl);
  if (top === null) {
    return;
  }
  if (behavior === "smooth" && typeof container.scrollTo === "function") {
    container.scrollTo({ top, behavior: "smooth" });
    return;
  }
  container.scrollTop = top;
}

/**
 * Reconcile message DOM nodes in exact array order while preserving unchanged nodes.
 */
export function reconcileMessageNodes(container, renderedMap, items, getId, getKey, buildNode) {
  const nextIds = new Set();
  for (let i = 0; i < items.length; i++) {
    nextIds.add(getId(items[i], i));
  }
  for (const [id, entry] of renderedMap) {
    if (!nextIds.has(id)) {
      entry.node.remove();
      renderedMap.delete(id);
    }
  }
  for (let i = 0; i < items.length; i++) {
    const item = items[i];
    const id = getId(item, i);
    const key = getKey(item);
    const existing = renderedMap.get(id);
    let node;
    if (existing && existing.key === key) {
      node = existing.node;
    } else {
      node = buildNode(item, i);
      if (existing && existing.node && existing.node.parentNode === container) {
        container.replaceChild(node, existing.node);
      }
      renderedMap.set(id, { node, key });
    }
    const curAtIndex = container.children[i] || null;
    if (curAtIndex !== node) {
      container.insertBefore(node, curAtIndex);
    }
  }
}

/**
 * Classify a keydown event on the chat composer textarea into an action.
 */
export function classifyChatComposerKey(ev, opts = {}) {
  if (!ev || ev.isComposing || ev.keyCode === 229) {
    return "ignore";
  }
  if (ev.key === "Enter" && ev.shiftKey && !ev.altKey) {
    return "send";
  }
  if (opts.autocompleteOpen) {
    if (ev.key === "ArrowDown") {
      return "ac_next";
    }
    if (ev.key === "ArrowUp") {
      return "ac_prev";
    }
    if (ev.key === "Escape") {
      return "ac_close";
    }
    if (ev.key === "Tab" || (ev.key === "Enter" && !ev.shiftKey && !ev.altKey && !ev.ctrlKey && !ev.metaKey)) {
      return "ac_apply";
    }
  }
  if (ev.key === "Enter" && (ev.ctrlKey || ev.metaKey) && !ev.altKey) {
    return "send";
  }
  if (ev.key === "Enter" && !ev.shiftKey && !ev.altKey) {
    return "newline";
  }
  return "ignore";
}

function normalizeOptimisticMatchContent(raw) {
  return String(raw || "").trim().replace(/^(?:\/(?:new|auto-approve|autoapprove|yolo|ping|notify|[a-z0-9._-]+)|\$[a-z0-9._-]+)\s+/gi, "").trim();
}

function optimisticMatchesServerMessage(opt, srv) {
  if (!opt || !srv || srv.role !== "user") {
    return false;
  }
  if (opt._serverID && srv.id === opt._serverID) {
    return true;
  }
  if (opt._sendState !== "pending") {
    return false;
  }
  if (typeof srv.id !== "number" || srv.id <= (opt._afterMaxServerID || 0)) {
    return false;
  }
  if (opt.topic_id && srv.topic_id && opt.topic_id !== srv.topic_id) {
    return false;
  }
  const optText = String(opt.content || "").trim();
  const srvText = String(srv.content || "").trim();
  if (optText === srvText) {
    return true;
  }
  const optNorm = normalizeOptimisticMatchContent(optText);
  return Boolean(optNorm && optNorm === srvText);
}

/**
 * Merge authoritative server messages with locally confirmed and in-flight/failed optimistic messages without duplicates.
 */
export function mergeChatMessages(serverMsgs = [], optimisticMsgs = [], confirmedMsgs = null, focusedTopicID = "") {
  const focus = String(focusedTopicID || "").trim();
  const base = Array.isArray(serverMsgs) ? serverMsgs.slice() : [];
  const serverIDs = new Set();
  for (const m of base) {
    if (m && typeof m.id === "number" && m.id > 0) {
      serverIDs.add(m.id);
    }
  }
  if (confirmedMsgs) {
    const entries = confirmedMsgs instanceof Map ? Array.from(confirmedMsgs.values()) : Array.isArray(confirmedMsgs) ? confirmedMsgs : [];
    const extras = [];
    for (const item of entries) {
      const m = item && item.msg ? item.msg : item;
      if (!m || typeof m.id !== "number" || m.id <= 0 || serverIDs.has(m.id)) {
        continue;
      }
      if (focus && m.topic_id !== focus) {
        continue;
      }
      serverIDs.add(m.id);
      extras.push(m);
    }
    extras.sort((a, b) => a.id - b.id);
    base.push(...extras);
  }
  const matchedServerIDs = new Set();
  const pendingOrFailed = [];
  for (const opt of Array.isArray(optimisticMsgs) ? optimisticMsgs : []) {
    if (!opt) {
      continue;
    }
    if (focus && opt.topic_id !== focus) {
      continue;
    }
    if (opt._serverID && serverIDs.has(opt._serverID)) {
      continue;
    }
    let matched = false;
    for (const srv of base) {
      if (!srv || typeof srv.id !== "number" || matchedServerIDs.has(srv.id)) {
        continue;
      }
      if (optimisticMatchesServerMessage(opt, srv)) {
        matchedServerIDs.add(srv.id);
        matched = true;
        break;
      }
    }
    if (!matched) {
      pendingOrFailed.push(opt);
    }
  }
  return [...base, ...pendingOrFailed];
}

/**
 * Compute target height and overflowY for the chat composer textarea.
 */
export function computeComposerHeight(el, maxHeight = 128) {
  if (!el || el.value === "") {
    return { height: "", overflowY: "hidden" };
  }
  el.style.height = "auto";
  const borderY = Math.max(0, (el.offsetHeight || 0) - (el.clientHeight || 0));
  const contentHeight = (el.scrollHeight || 0) + borderY;
  const next = Math.min(contentHeight, maxHeight);
  return {
    height: next > 0 ? `${next}px` : "",
    overflowY: contentHeight > maxHeight ? "auto" : "hidden",
  };
}

function shortModelName(slug) {
  const s = String(slug || "").trim();
  const idx = s.indexOf("/");
  return idx >= 0 ? s.slice(idx + 1) : s;
}

/**
 * Format a compact label for an active model override pill, or empty string for default.
 */
export function formatModelOverrideLabel(modelValue) {
  const v = String(modelValue || "").trim();
  if (!v) {
    return "";
  }
  if (v === "auto") {
    return "Auto (Router)";
  }
  return shortModelName(v);
}

/**
 * LocalStorage key for the channel-level (unified view) model selection.
 */
export function channelModelStorageKey(channelId) {
  return `fleet_chat_model:${channelId}`;
}

/**
 * Resolve the model override value that should be active for the current topic or unified view.
 */
export function resolveSelectedModelForView({ focusedTopicID = "", topicByID = null, channelId = "", storage = null } = {}) {
  if (focusedTopicID) {
    const top = topicByID && typeof topicByID.get === "function" ? topicByID.get(focusedTopicID) : null;
    if (top) {
      return String(top.model || "").trim();
    }
    return "";
  }
  if (storage && typeof storage.getItem === "function" && channelId) {
    return String(storage.getItem(channelModelStorageKey(channelId)) || "").trim();
  }
  return "";
}

/**
 * Set a <select> element's value, adding or cleaning up a temporary custom model <option> as needed.
 */
export function setModelSelectValue(selectEl, value) {
  if (!selectEl) {
    return;
  }
  const val = String(value || "").trim();
  const options = Array.from(selectEl.children || []);
  const getOptVal = (opt) =>
    opt && typeof opt.getAttribute === "function" && opt.hasAttribute("value") ? opt.getAttribute("value") || "" : String((opt && opt.value) || "");
  let customOpt = null;
  let hasBuiltinMatch = false;
  for (const opt of options) {
    if (opt && opt.dataset && opt.dataset.customModel === "1") {
      customOpt = opt;
    } else if (getOptVal(opt) === val) {
      hasBuiltinMatch = true;
    }
  }
  if (!val || hasBuiltinMatch) {
    if (customOpt) {
      customOpt.remove();
    }
  } else if (customOpt) {
    customOpt.setAttribute("value", val);
    customOpt.value = val;
    customOpt.textContent = shortModelName(val);
  } else {
    selectEl.appendChild(el("option", { value: val, text: shortModelName(val), dataset: { customModel: "1" } }));
  }
  selectEl.value = val;
}

/**
 * Classify SSE stream status into compact indicator dot and optional status-bar banner props.
 */
export function classifyStreamStatusDot(statusText) {
  const s = String(statusText || "connecting").trim().toLowerCase();
  if (s === "live") {
    return {
      dotClass: "chat-status-dot chat-status-dot-live",
      title: "Connected (live)",
      ariaLabel: "Stream live",
      bannerText: "",
      bannerVariant: "",
    };
  }
  if (s === "reconnecting") {
    return {
      dotClass: "chat-status-dot chat-status-dot-reconnecting",
      title: "Reconnecting…",
      ariaLabel: "Stream reconnecting",
      bannerText: "Reconnecting…",
      bannerVariant: "warn",
    };
  }
  if (s === "offline") {
    return {
      dotClass: "chat-status-dot chat-status-dot-offline",
      title: "Offline",
      ariaLabel: "Stream offline",
      bannerText: "Offline",
      bannerVariant: "danger",
    };
  }
  return {
    dotClass: "chat-status-dot chat-status-dot-connecting",
    title: `Stream status: ${s}`,
    ariaLabel: `Stream status: ${s}`,
    bannerText: "",
    bannerVariant: "",
  };
}

/**
 * Format a single-line status headline for an active assistant run.
 */
export function formatActivityHeadline(run, queuedCount = 0, nowMs = Date.now()) {
  if (!run) {
    return "";
  }
  if (run.stopping) {
    return "Stopping…";
  }
  const activeTools = Array.isArray(run.active_tools) ? run.active_tools : [];
  const stepsCount = Array.isArray(run.steps) ? run.steps.length : Number(run.tool_calls || 0);
  const modelLabel = run.model ? shortModelName(run.model) : "";
  const gt = run.grant_turn ? ` · topic ${run.grant_turn}/${run.grant_max_turns || 5}` : "";

  let base = "";
  if (run.phase === "approval") {
    const elapsed = formatElapsedSince(run.started_at, nowMs);
    base = `Waiting for approval (${run.tool_name || "action"})${elapsed ? ` · ${elapsed}` : ""}…`;
  } else if (activeTools.length > 1) {
    const names = activeTools
      .slice(0, 2)
      .map((t) => t && t.name)
      .filter(Boolean)
      .join(", ");
    const extra = activeTools.length > 2 ? ` +${activeTools.length - 2}` : "";
    const earliest =
      activeTools
        .map((t) => t && t.started_at)
        .filter(Boolean)
        .sort()[0] || run.started_at;
    const elapsed = formatElapsedSince(earliest, nowMs);
    base = `Running ${activeTools.length} tools${names ? `: ${names}${extra}` : ""}${elapsed ? ` · ${elapsed}` : ""}`;
  } else if (activeTools.length === 1) {
    const t = activeTools[0] || {};
    const argPart = t.summary ? `(${t.summary})` : "";
    const elapsed = formatElapsedSince(t.started_at || run.started_at, nowMs);
    base = `Calling ${t.name || "tool"}${argPart}${elapsed ? ` · ${elapsed}` : ""}`;
  } else if (run.tool_name) {
    const elapsed = formatElapsedSince(run.started_at, nowMs);
    base = `Calling ${run.tool_name}${elapsed ? ` · ${elapsed}` : ""}`;
  } else if (run.phase === "streaming" || run.has_text) {
    const toolsPart = stepsCount > 0 ? ` · ${stepsCount} tool${stepsCount === 1 ? "" : "s"} used` : "";
    base = `Writing (${modelLabel || "assistant"}${gt})${toolsPart}`;
  } else if (!run.model || run.phase === "routing") {
    base = "Routing…";
  } else {
    const parts = [`Thinking (${modelLabel}${gt})`];
    if (run.round > 1) {
      parts.push(`round ${run.round}/${run.max_rounds || 60}`);
    }
    if (stepsCount > 0) {
      parts.push(`${stepsCount} tool${stepsCount === 1 ? "" : "s"} used`);
    }
    const ts = run.started_at ? Date.parse(run.started_at) : NaN;
    if (Number.isFinite(ts) && nowMs - ts >= 2000) {
      const elapsed = formatElapsedSince(run.started_at, nowMs);
      if (elapsed) {
        parts.push(elapsed);
      }
    }
    base = parts.join(" · ");
  }

  if (queuedCount > 0) {
    return `${base} · ${queuedCount} queued`;
  }
  return base;
}

/**
 * Cycle per-turn sandbox execution mode: auto -> force -> off -> auto.
 */
export function nextSandboxMode(cur) {
  const norm = String(cur || "auto").toLowerCase();
  if (norm === "auto" || norm === "") {
    return "force";
  }
  if (norm === "force") {
    return "off";
  }
  return "auto";
}

/**
 * Format human-readable label for a per-turn sandbox mode.
 */
export function formatSandboxModeLabel(mode) {
  const norm = String(mode || "auto").toLowerCase();
  if (norm === "force") {
    return "Sandbox: Force";
  }
  if (norm === "off") {
    return "Sandbox: Off";
  }
  return "Sandbox: Auto";
}

/**
 * Render a collapsible sandbox execution card (Onyx Code Interpreter style).
 */
export function renderSandboxRunCard(data, title = "") {
  if (!data || typeof data !== "object") {
    return null;
  }
  const lang = String(data.lang || "python").toLowerCase();
  const langLabel = lang === "sh" || lang === "bash" ? "Shell" : lang === "ts" || lang === "typescript" || lang === "js" || lang === "javascript" ? "TypeScript" : "Python";
  const exitCode = Number(data.exit_code || 0);
  const durMs = Number(data.duration_ms || 0);
  const durLabel = durMs > 0 ? formatToolDuration(durMs) : "";
  const newFiles = Array.isArray(data.new_files) ? data.new_files : [];
  const toolsUsed = Array.isArray(data.tools_used) ? data.tools_used : [];
  const toolCalls = Number(data.tool_calls || toolsUsed.length || 0);
  const hosts = Array.isArray(data.contacted_hosts) ? data.contacted_hosts : [];
  const code = String(data.code || "").trim();
  const stdout = String(data.stdout || "").trim();
  const stderr = String(data.stderr || "").trim();

  const summary = el(
    "summary",
    { className: "sandbox-run-summary" },
    el("span", { className: "sandbox-lang-pill mono", text: langLabel }),
    badge(exitCode === 0 ? "ok" : `exit ${exitCode}`, exitCode === 0 ? "ok" : "danger"),
    durLabel ? el("span", { className: "muted mono small", text: durLabel }) : null,
    toolCalls > 0
      ? el("span", { className: "muted small", text: `· ${toolCalls} tool call${toolCalls === 1 ? "" : "s"}` })
      : null,
    newFiles.length > 0
      ? el("span", { className: "muted small", text: `· ${newFiles.length} file${newFiles.length === 1 ? "" : "s"}` })
      : null,
    data.internet ? el("span", { className: "muted small", text: "· net" }) : null,
    title ? el("span", { className: "sr-only", text: title }) : null,
  );

  const body = el("div", { className: "sandbox-run-body" });
  if (code) {
    body.appendChild(
      el("div", { className: "sandbox-run-section" }, el("div", { className: "sandbox-run-label small muted", text: "Code" }), el("pre", { className: "sandbox-run-pre mono" }, el("code", { text: code }))),
    );
  }
  if (stdout) {
    body.appendChild(
      el("div", { className: "sandbox-run-section" }, el("div", { className: "sandbox-run-label small muted", text: "Output" }), el("pre", { className: "sandbox-run-pre mono", text: stdout })),
    );
  }
  if (stderr) {
    body.appendChild(
      el("div", { className: "sandbox-run-section" }, el("div", { className: "sandbox-run-label small muted", text: "Stderr" }), el("pre", { className: "sandbox-run-pre sandbox-run-stderr mono", text: stderr })),
    );
  }
  if (toolsUsed.length > 0 || newFiles.length > 0 || hosts.length > 0) {
    const chips = el("div", { className: "sandbox-run-chips" });
    for (const toolName of toolsUsed) {
      chips.appendChild(el("span", { className: "sandbox-file-chip mono small", text: String(toolName) }));
    }
    for (const f of newFiles) {
      chips.appendChild(el("span", { className: "sandbox-file-chip mono small", text: String(f) }));
    }
    for (const h of hosts) {
      chips.appendChild(el("span", { className: "sandbox-host-chip mono small", text: `↗ ${h}` }));
    }
    body.appendChild(chips);
  }

  return el("details", { className: "sandbox-run-card" }, summary, body);
}

function currentTheme() {
  const explicit = document.documentElement.getAttribute("data-theme");
  if (explicit === "dark" || explicit === "light") {
    return explicit;
  }
  return window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
}

function isNearBottom(listEl, threshold = 96) {
  return listEl.scrollHeight - listEl.scrollTop - listEl.clientHeight < threshold;
}

function findActiveWidgetFrame(msgListEl, source) {
  if (!source) {
    return null;
  }
  for (const fr of msgListEl.querySelectorAll("iframe.gen-widget-frame")) {
    if (fr.isConnected && fr.contentWindow === source) {
      return fr;
    }
  }
  return null;
}

export function formatChannelOptionLabel(ch) {
  const base = (ch && (ch.title || `#${ch.id}`)) || "";
  const count = Number((ch && ch.attention_count) || 0);
  return count > 0 ? `${base} (${count})` : base;
}

export function renderWidgetNode(w, sendPromptFn, onRetryFrontier, msgID, onTopicAction, onLocationOptIn, onDismissTopic, widgetMeta = null) {
  if (!w) {
    return null;
  }
  const kind = String(w.kind || "").toLowerCase();
  if (kind === "html") {
    const htmlStr = String(w.html || "");
    if (!htmlStr.trim()) {
      return el(
        "div",
        { className: "gen-widget-card" },
        w.title ? el("div", { className: "gen-widget-title", text: w.title }) : null,
        el("div", { className: "a2ui-empty", text: "Empty widget" }),
      );
    }
    const wData = w.data && typeof w.data === "object" ? w.data : {};
    const frame = el("iframe", {
      className: "gen-widget-frame",
      sandbox: "allow-scripts",
      src: "/assistant-widget",
      title: w.title || "Interactive widget",
    });
    const loadingEl = el(
      "div",
      { className: "gen-widget-loading", role: "status" },
      el("span", { className: "gen-widget-loading-dot", "aria-hidden": "true" }),
      el("span", { text: "Loading widget…" }),
    );
    const widgetCard = el(
      "div",
      { className: "gen-widget-card is-loading" },
      w.title ? el("div", { className: "gen-widget-title", text: w.title }) : null,
      loadingEl,
      frame,
    );
    frame._fleetMeta = {
      channelID: (widgetMeta && widgetMeta.channelID) || "",
      msgID: (widgetMeta && widgetMeta.msgID) || msgID || 0,
      widgetIndex: widgetMeta && typeof widgetMeta.widgetIndex === "number" ? widgetMeta.widgetIndex : 0,
      mcpApp: Boolean(wData.mcp_app),
      server: String(wData.server || ""),
    };
    let acked = false;
    let retryTimer = null;
    const postRender = () => {
      if (acked) {
        return;
      }
      try {
        if (frame.contentWindow) {
          const msg = { type: "render", html: htmlStr, theme: currentTheme() };
          if (wData.tool_input !== undefined) {
            msg.toolInput = wData.tool_input;
          }
          if (wData.tool_result !== undefined) {
            msg.toolResult = wData.tool_result;
          }
          frame.contentWindow.postMessage(msg, "*");
        }
      } catch {
        // ignore transient iframe readiness error
      }
    };
    frame._fleetRender = postRender;
    frame._fleetAck = () => {
      acked = true;
      widgetCard.classList.remove("is-loading");
      loadingEl.remove();
      if (retryTimer) {
        clearTimeout(retryTimer);
        retryTimer = null;
      }
    };
    frame._fleetSetTheme = (theme) => {
      try {
        if (frame.contentWindow) {
          frame.contentWindow.postMessage({ type: "theme", theme }, "*");
        }
      } catch {
        // ignore detached frame
      }
    };
    frame.addEventListener("load", () => {
      postRender();
      if (!acked && !retryTimer) {
        retryTimer = setTimeout(() => {
          retryTimer = null;
          if (!acked && frame.isConnected) {
            postRender();
          }
        }, 150);
      }
    });
    return widgetCard;
  }
  let data = w.data || {};
  if (typeof data === "string" && kind !== "markdown") {
    try {
      const parsed = JSON.parse(data);
      if (parsed && typeof parsed === "object") {
        data = parsed;
      }
    } catch {
      if (kind === "mcp_oauth") {
        data = { server: data };
      }
    }
  }
  if (kind === "a2ui" && data && typeof data === "object") {
    return renderA2UISurface(data, w.title || "", sendPromptFn);
  }
  if (kind === "tool_steps") {
    const steps = Array.isArray(data.steps) ? data.steps : [];
    const reasoning = typeof data.reasoning === "string" ? data.reasoning : "";
    const notes = Array.isArray(data.notes) ? data.notes : [];
    return renderWorkTimeline({ steps, reasoning, notes, title: w.title || "" });
  }
  if (kind === "reasoning") {
    const text = typeof data === "string" ? data : data.text || data.reasoning || "";
    return renderWorkTimeline({ reasoning: text, title: w.title || "" });
  }
  if (kind === "sandbox_run" && data && typeof data === "object") {
    return renderSandboxRunCard(data, w.title || "");
  }
  const card = el("div", { className: "gen-native-card" }, w.title ? el("div", { className: "gen-widget-title", text: w.title }) : null);
  if (kind === "markdown") {
    const md = typeof data === "string" ? data : data.markdown || data.content || data.text || "";
    if (!String(md).trim()) {
      card.appendChild(el("div", { className: "a2ui-empty", text: "No content" }));
      return card;
    }
    card.appendChild(renderMarkdownDOM(md));
    return card;
  }
  if (kind === "choices" && Array.isArray(data.choices)) {
    const row = el("div", { className: "actions-row" });
    for (const c of data.choices) {
      const label = typeof c === "string" ? c : c.label || c.value || "Option";
      const val = typeof c === "string" ? c : c.value || c.label || label;
      const showVal = typeof c === "object" && c && val !== label;
      row.appendChild(
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: label,
          title: showVal ? val : undefined,
          onclick: () => sendPromptFn(val),
        }),
      );
    }
    if (typeof onDismissTopic === "function") {
      row.appendChild(
        el("button", {
          type: "button",
          className: "btn btn-sm btn-ghost chat-dismiss-btn",
          text: "✓ Dismiss",
          title: "Mark this item done and clear it from attention and briefing",
          onclick: () => onDismissTopic(),
        }),
      );
    }
    if (!row.firstChild) {
      card.appendChild(el("div", { className: "a2ui-empty", text: "No options available" }));
      return card;
    }
    card.appendChild(row);
    return card;
  }
  if (kind === "key_value" && data && typeof data === "object") {
    const entries = Object.entries(data);
    if (entries.length === 0) {
      card.appendChild(el("div", { className: "a2ui-empty", text: "No details" }));
      return card;
    }
    const kv = el("div", { className: "kv-list" });
    for (const [k, v] of entries) {
      kv.appendChild(el("div", { className: "kv-label", text: k }));
      kv.appendChild(el("div", { className: "kv-value", text: typeof v === "string" ? v : JSON.stringify(v) }));
    }
    card.appendChild(kv);
    return card;
  }
  if (kind === "agents" && Array.isArray(data.agents)) {
    if (data.agents.length === 0) {
      card.appendChild(el("div", { className: "a2ui-empty", text: "No active agents" }));
      return card;
    }
    for (const ag of data.agents) {
      const labelText = ag.repo
        ? `${ag.name || ag.session_id || "agent"} (${ag.device || "?"} · ${ag.repo})`
        : `${ag.name || ag.session_id || "agent"} (${ag.device || "?"})`;
      const left = el(
        "div",
        { className: "gen-mini-agent-info" },
        el("span", { className: "mono", text: labelText }),
        ag.summary ? el("div", { className: "small muted", text: ag.summary }) : null,
      );
      card.appendChild(
        el(
          "div",
          { className: "gen-mini-row" },
          left,
          badge(ag.state || "unknown", ag.state === "waiting_permission" || ag.state === "waiting_question" ? "warn" : ag.state === "idle" ? "neutral" : "info"),
        ),
      );
    }
    return card;
  }
  if (kind === "agenda" && Array.isArray(data.items)) {
    if (data.items.length === 0) {
      card.appendChild(el("div", { className: "a2ui-empty", text: "No agenda items" }));
      return card;
    }
    for (const it of data.items) {
      card.appendChild(
        el(
          "div",
          { className: "gen-mini-row" },
          el("span", { className: "mono small", text: it.time || "" }),
          el("span", { text: it.title || "" }),
        ),
      );
    }
    return card;
  }
  if (kind === "frontier_retry") {
    const modelSlug = data.frontier_model || "frontier";
    const shortName = shortModelName(modelSlug);
    const pct = typeof data.probability === "number" ? `${Math.round(data.probability * 100)}%` : "";
    const bar = el("div", { className: "frontier-retry-bar" });
    bar.appendChild(el("span", { className: "small muted", text: pct ? `Borderline complexity (${pct})` : "Borderline complexity" }));
    const row = el("div", { className: "actions-row" });
    const retryBtn = el("button", {
      type: "button",
      className: "btn btn-sm",
      text: `Retry with ${shortName}`,
      onclick: async () => {
        retryBtn.disabled = true;
        topicBtn.disabled = true;
        if (onRetryFrontier) {
          await onRetryFrontier(msgID, data.prompt || "", false);
        }
      },
    });
    const topicBtn = el("button", {
      type: "button",
      className: "btn btn-sm btn-primary",
      text: "Retry + unlock topic",
      onclick: async () => {
        retryBtn.disabled = true;
        topicBtn.disabled = true;
        if (onRetryFrontier) {
          await onRetryFrontier(msgID, data.prompt || "", true);
        }
      },
    });
    row.append(retryBtn, topicBtn);
    bar.appendChild(row);
    return bar;
  }
  if (kind === "files" && Array.isArray(data.files)) {
    const list = el("div", { className: "file-card-list" });
    for (const f of data.files) {
      if (!f || !f.url) {
        continue;
      }
      const item = el("div", { className: "file-card-item" });
      if (f.is_image) {
        item.appendChild(
          el(
            "a",
            { className: "file-inline-preview-link", href: `${f.url}?inline=1`, target: "_blank", rel: "noopener noreferrer" },
            el("img", { className: "file-inline-preview", src: `${f.url}?inline=1`, alt: f.name || "attachment", loading: "lazy" }),
          ),
        );
      }
      const row = el(
        "div",
        { className: "file-card-row" },
        el(
          "div",
          { className: "file-card-meta" },
          el("div", { className: "mono small", text: f.name || "file" }),
          el("div", { className: "small muted", text: `${formatBytes(f.size_bytes)} · ${f.mime_type || "file"}` }),
        ),
        el("a", { className: "btn btn-sm", href: f.url, download: f.name || "file", text: "Download" }),
      );
      item.appendChild(row);
      list.appendChild(item);
    }
    if (!list.firstChild) {
      card.appendChild(el("div", { className: "a2ui-empty", text: "No files attached" }));
      return card;
    }
    card.appendChild(list);
    return card;
  }
  if (kind === "topic_split" && Array.isArray(data.parts) && data.parts.length > 0) {
    const bar = el("div", { className: "topic-split-bar small" }, el("span", { className: "muted", text: "Split into:" }));
    for (const part of data.parts) {
      if (!part || !part.topic_id) {
        continue;
      }
      const chipBtn = el(
        "button",
        {
          type: "button",
          className: "topic-split-chip",
          title: part.title || part.slug,
          onclick: () => onTopicAction && onTopicAction("focus", part.topic_id),
        },
        el("span", { className: "topic-pill-title", text: `$${part.slug || part.title || part.topic_id}` }),
      );
      applyTopicTone(chipBtn, part.topic_id);
      bar.appendChild(chipBtn);
    }
    if (data.parts.length >= 2 && onTopicAction) {
      bar.appendChild(
        el("button", {
          type: "button",
          className: "btn btn-sm topic-split-merge-btn",
          text: "Merge",
          title: `Merge $${data.parts[1].slug || "second"} into $${data.parts[0].slug || "first"}`,
          onclick: () => onTopicAction("merge", data.parts[1].topic_id, data.parts[0].topic_id),
        }),
      );
    }
    return bar;
  }
  if (kind === "topic_refs" && Array.isArray(data.refs) && data.refs.length > 0) {
    const bar = el("div", { className: "topic-refs-bar small" }, el("span", { className: "muted", text: "Context:" }));
    for (const ref of data.refs) {
      if (!ref || !ref.topic_id) {
        continue;
      }
      const chipBtn = el(
        "button",
        {
          type: "button",
          className: "topic-split-chip",
          title: ref.title || ref.slug,
          onclick: () => onTopicAction && onTopicAction("focus", ref.topic_id),
        },
        el("span", { className: "topic-pill-title", text: `$${ref.slug || ref.title || ref.topic_id}` }),
      );
      applyTopicTone(chipBtn, ref.topic_id);
      bar.appendChild(chipBtn);
    }
    return bar;
  }
  if (kind === "mcp_oauth" && data && typeof data === "object") {
    return renderMCPOAuthCard(card, data, sendPromptFn);
  }
  if (kind === "location_opt_in" && data && typeof data === "object") {
    card.classList.add("location-opt-in-card");
    const reason = String(data.reason || "Enable approximate (~1 km) location sharing for maps, local search, and flights.");
    const followUp = String(data.follow_up || "").trim();
    card.appendChild(el("div", { className: "small", text: reason }));
    const optedIn = loadLocationOptIn();
    const row = el("div", { className: "actions-row mt-1" });
    const enableBtn = el("button", {
      type: "button",
      className: optedIn ? "btn btn-sm" : "btn btn-sm btn-primary",
      text: optedIn ? "📍 Location Enabled (Manage)" : "📍 Enable Approximate Location",
      onclick: () => {
        if (onLocationOptIn) {
          onLocationOptIn(followUp);
        }
      },
    });
    row.appendChild(enableBtn);
    if (optedIn && followUp) {
      row.appendChild(
        el("button", {
          type: "button",
          className: "btn btn-sm btn-primary",
          text: "Retry with Location",
          onclick: () => sendPromptFn(followUp),
        }),
      );
    }
    card.appendChild(row);
    return card;
  }
  card.appendChild(el("pre", { className: "code-block" }, el("code", { text: JSON.stringify(data, null, 2) })));
  return card;
}

function formatApprovalArgs(toolName, argsJSON) {
  const raw = String(argsJSON || "{}").trim() || "{}";
  let parsed = null;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return `${toolName}(${raw})`;
  }
  if (parsed && typeof parsed === "object") {
    if (toolName === "host_edit_file") {
      const target = `${parsed.mount || ""}:${parsed.path || ""}`;
      const header = parsed.reason ? `${target} — ${parsed.reason}` : target;
      const oldLines = String(parsed.old_text || "").split("\n").map((l) => `- ${l}`).join("\n");
      const newLines = String(parsed.new_text || "").split("\n").map((l) => `+ ${l}`).join("\n");
      return `${header}\n${oldLines}\n${newLines}`;
    }
    if (toolName === "host_write_file") {
      const target = `${parsed.mount || ""}:${parsed.path || ""}`;
      const content = String(parsed.content || "");
      const lines = content.split("\n").length;
      const header = parsed.reason ? `${target} (${lines} lines) — ${parsed.reason}` : `${target} (${lines} lines)`;
      const preview = content.length > 800 ? `${content.slice(0, 800)}\n... [truncated]` : content;
      return `${header}\n\n${preview}`;
    }
    if (toolName === "host_exec") {
      const cmd = Array.isArray(parsed.argv) && parsed.argv.length > 0 ? parsed.argv.join(" ") : String(parsed.command || "");
      const loc = parsed.mount ? `${parsed.mount}${parsed.subpath ? `:${parsed.subpath}` : ""}` : "(default workdir)";
      const flags = [parsed.writable ? "writable" : "read-only", parsed.network ? "network" : "offline"].join(", ");
      const header = parsed.reason ? `[${flags}] ${loc} — ${parsed.reason}` : `[${flags}] ${loc}`;
      return `${header}\n$ ${cmd}`;
    }
  }
  return `${toolName}(${JSON.stringify(parsed, null, 2)})`;
}

function renderApprovalCard(apr, onDecided, opts = {}) {
  const isEscalation = apr.tool_name === "frontier_escalation";
  const isElicitation = apr.tool_name === "mcp_elicitation";
  let escArgs = {};
  let elicArgs = {};
  if (isEscalation) {
    try {
      escArgs = JSON.parse(apr.args_json || "{}");
    } catch {
      escArgs = {};
    }
  } else if (isElicitation) {
    try {
      elicArgs = JSON.parse(apr.args_json || "{}");
    } catch {
      elicArgs = {};
    }
  }
  const { onDismiss = null, onDecideStart = null, onDecideCancel = null, isDeciding = false } = opts || {};
  let deciding = Boolean(isDeciding);
  let actionsRow = null;
  const setButtonsDisabled = (disabled) => {
    if (!actionsRow) {
      return;
    }
    for (const btn of actionsRow.querySelectorAll("button")) {
      btn.disabled = disabled;
    }
  };
  const finishDecided = async (msg, toastKind) => {
    toast(msg, toastKind);
    if (onDismiss) {
      onDismiss(apr.id);
    }
    if (typeof window !== "undefined") {
      window.dispatchEvent(new CustomEvent("fleet-overview-refresh"));
    }
    if (onDecided) {
      try {
        await onDecided();
      } catch {
        // Approval is already decided on server; keep card dismissed.
      }
    }
  };
  const decide = async (decision, scope = "") => {
    if (deciding) {
      return;
    }
    deciding = true;
    setButtonsDisabled(true);
    if (onDecideStart) {
      onDecideStart(apr.id);
    }
    try {
      await api("POST", `/v1/assistant/approvals/${encodeURIComponent(apr.id)}/decide`, { decision, scope });
      const msg = isEscalation
        ? decision === "approve"
          ? scope === "topic"
            ? "Frontier unlocked for this topic"
            : "Running Frontier once"
          : "Using default chat model"
        : isElicitation
          ? decision === "approve"
            ? "Confirmed — resuming"
            : "Declined"
          : decision === "approve"
            ? "Approved — resuming"
            : "Denied";
      await finishDecided(msg, decision === "approve" ? "ok" : "info");
    } catch (err) {
      if (onDecideCancel) {
        onDecideCancel(apr.id);
      }
      if (err && err.status === 409) {
        await finishDecided("Approval already decided", "info");
        return;
      }
      deciding = false;
      setButtonsDisabled(false);
      toast((err && err.message) || "Failed to decide approval", "error");
    }
  };
  if (isElicitation) {
    const card = el(
      "div",
      { className: "approval-card approval-card-escalation" },
      el(
        "div",
        { className: "approval-head" },
        badge(elicArgs.server_name || apr.server_name || "mcp", "info"),
        badge(elicArgs.remote_tool || "confirm", "warn"),
        el("strong", { text: elicArgs.title || apr.summary || "Confirm MCP action" }),
      ),
    );
    if (elicArgs.message) {
      card.appendChild(el("div", { className: "small approval-meta" }, renderMarkdownDOM(elicArgs.message)));
    }
    if (apr.status !== "pending") {
      card.appendChild(el("div", { className: "approval-status" }, badge(apr.status, apr.status === "executed" || apr.status === "approved" ? "ok" : "danger")));
      return card;
    }
    const opts = Array.isArray(elicArgs.options) && elicArgs.options.length > 0
      ? elicArgs.options
      : [
          { value: "ALLOW_ONCE", label: "Allow once" },
          { value: "DENY_ONCE", label: "Don't allow" },
        ];
    let allowPrimaryUsed = false;
    actionsRow = el(
      "div",
      { className: "actions-row" },
      ...opts.map((opt) => {
        const val = String((opt && opt.value) || "").trim();
        const label = String((opt && opt.label) || val || "Confirm");
        const isDeny = /^DENY_/i.test(val);
        let cls = "btn btn-sm";
        if (isDeny) {
          cls = "btn btn-sm btn-danger";
        } else if (val === "ALLOW_ONCE" || !allowPrimaryUsed) {
          cls = "btn btn-sm btn-primary";
          allowPrimaryUsed = true;
        }
        return el("button", {
          type: "button",
          className: cls,
          text: label,
          onclick: () => decide(isDeny ? "deny" : "approve", val),
        });
      }),
    );
    setButtonsDisabled(deciding);
    card.appendChild(actionsRow);
    return card;
  }
  if (isEscalation) {
    const shortFrontier = shortModelName(escArgs.frontier_model || "frontier");
    const shortFallback = shortModelName(escArgs.fallback_model || "Haiku");
    const metaParts = [];
    if (escArgs.topic_hint) {
      metaParts.push(`Topic: ${escArgs.topic_hint}`);
    }
    metaParts.push(`Topic grant: up to ${escArgs.grant_max_turns || 5} turns / $${Number(escArgs.grant_max_cost || 0.25).toFixed(2)}`);
    if (escArgs.daily_spend_usd > 0) {
      metaParts.push(`Today: $${Number(escArgs.daily_spend_usd).toFixed(2)}`);
    }
    const card = el(
      "div",
      { className: "approval-card approval-card-escalation" },
      el(
        "div",
        { className: "approval-head" },
        badge("frontier", "warn"),
        el("strong", { text: apr.summary || `Use ${shortFrontier} for this request?` }),
      ),
      el("div", { className: "small muted approval-meta", text: metaParts.join(" · ") }),
    );
    if (apr.status !== "pending") {
      card.appendChild(el("div", { className: "approval-status" }, badge(apr.status, apr.status === "executed" || apr.status === "approved" ? "ok" : "danger")));
      return card;
    }
    actionsRow = el(
      "div",
      { className: "actions-row" },
      el("button", { type: "button", className: "btn btn-sm btn-primary", text: `Use ${shortFrontier} (this topic)`, onclick: () => decide("approve", "topic") }),
      el("button", { type: "button", className: "btn btn-sm", text: "Once", onclick: () => decide("approve", "once") }),
      el("button", { type: "button", className: "btn btn-sm", text: `Use ${shortFallback}`, onclick: () => decide("deny") }),
    );
    setButtonsDisabled(deciding);
    card.appendChild(actionsRow);
    return card;
  }
  const card = el(
    "div",
    { className: "approval-card" },
    el(
      "div",
      { className: "approval-head" },
      badge(apr.risk_level || "approval", "warn"),
      el("strong", { text: apr.summary || apr.tool_name }),
    ),
    el("pre", { className: "code-block small approval-args" }, el("code", { text: formatApprovalArgs(apr.tool_name, apr.args_json) })),
  );
  if (apr.status !== "pending") {
    card.appendChild(el("div", { className: "approval-status" }, badge(apr.status, apr.status === "executed" || apr.status === "approved" ? "ok" : "danger")));
    return card;
  }
  actionsRow = el(
    "div",
    { className: "actions-row" },
    el("button", { type: "button", className: "btn btn-sm btn-primary", text: "Approve", onclick: () => decide("approve") }),
    el("button", { type: "button", className: "btn btn-sm btn-danger", text: "Deny", onclick: () => decide("deny") }),
  );
  setButtonsDisabled(deciding);
  card.appendChild(actionsRow);
  return card;
}

/**
 * Format an ISO timestamp into a compact message timestamp (time only if same day, else short date + time).
 */
export function formatMessageTime(isoStr, nowMs = Date.now()) {
  if (!isoStr) {
    return "";
  }
  const ts = Date.parse(isoStr);
  if (!Number.isFinite(ts)) {
    return "";
  }
  const d = new Date(ts);
  const now = new Date(nowMs);
  const timePart = d.toLocaleTimeString([], { hour: "numeric", minute: "2-digit" });
  if (
    d.getFullYear() === now.getFullYear() &&
    d.getMonth() === now.getMonth() &&
    d.getDate() === now.getDate()
  ) {
    return timePart;
  }
  const datePart = d.toLocaleDateString([], { month: "short", day: "numeric" });
  return `${datePart}, ${timePart}`;
}

function formatMessageFooter(m, { includeIdentity = true } = {}) {
  const parts = [];
  if (includeIdentity) {
    const timeLabel = formatMessageTime(m && m.created_at);
    if (timeLabel) {
      parts.push(timeLabel);
    }
  }
  if (m.source === "discord") {
    parts.push("via Discord");
  }
  if (includeIdentity && m.model) {
    parts.push(m.model);
  }
  if (m.prompt_tokens > 0) {
    const pct = Math.round(((m.cached_tokens || 0) / m.prompt_tokens) * 100);
    parts.push(`${m.prompt_tokens} in (${pct}% cached) · ${m.completion_tokens || 0} out`);
  }
  if (m.cost_usd > 0) {
    parts.push(`$${m.cost_usd.toFixed(4)}`);
  }
  return parts.join(" · ");
}

export async function renderChat(main, ctx, sub) {
  const signal = ctx && ctx.signal;
  clear(main);
  let channels = [];
  let cfgView = {};
  try {
    const [chRes, stRes] = await Promise.all([
      api("GET", "/v1/assistant/channels", undefined, { signal }),
      api("GET", "/v1/assistant/status", undefined, { signal }),
    ]);
    if (signal && signal.aborted) {
      return;
    }
    channels = chRes.channels || [];
    cfgView = (stRes && stRes.config) || {};
  } catch (err) {
    if ((err && err.name === "AbortError") || (signal && signal.aborted)) {
      return;
    }
    main.appendChild(el("div", { className: "alert-banner alert-danger", text: `Unable to load assistant: ${err.message}` }));
    return;
  }
  if (signal && signal.aborted) {
    return;
  }

  const parsedSub = parseChatSub(sub);
  let activeChannel = parsedSub.channel || localStorage.getItem("fleet_chat_channel") || "general";
  if (!channels.some((c) => c.id === activeChannel) && channels.length > 0) {
    activeChannel = channels[0].id;
  }
  localStorage.setItem("fleet_chat_channel", activeChannel);
  state.activeChatChannel = activeChannel;

  const emptyBox = el("div", {
    className: "chat-empty muted small hidden",
    text: cfgView.configured
      ? `Short-term thread in #${activeChannel} is empty. New Chat clears this thread while keeping long-term Observations, Reflections, and Fleet Memory.`
      : "Configure your OpenRouter API key in Settings to start chatting.",
  });
  const msgItemsEl = el("div", { className: "chat-msg-group" });
  const approvalsBox = el("div", { className: "chat-msg-group hidden" });
  const streamsBox = el("div", { className: "chat-msg-group chat-streams hidden" });
  const msgInnerEl = el("div", { className: "chat-messages-inner" }, emptyBox, msgItemsEl, approvalsBox, streamsBox);
  const msgListEl = el("div", { className: "chat-messages" }, msgInnerEl);
  const statusDot = el("span", {
    className: "chat-status-dot chat-status-dot-connecting",
    role: "status",
    title: "Stream status: connecting",
    "aria-label": "Stream status: connecting",
  });
  const connectionBannerPill = el("span", { className: "badge hidden" });
  const autoApprovePill = el("button", {
    type: "button",
    className: `badge badge-warn auto-approve-pill${cfgView.auto_approve ? "" : " hidden"}`,
    text: "Auto-Approve",
    title: "HITL approvals are bypassed — click to configure",
    onclick: () => openAssistantSettingsModal(() => ctx.refresh(), (h) => ctx.navigate(h)),
  });
  const grantPill = el("button", {
    type: "button",
    className: "badge badge-info grant-pill hidden",
    title: "Active frontier topic grant — click to revoke",
  });
  const modelOverridePill = el("button", {
    type: "button",
    className: "badge badge-info model-override-pill hidden",
    title: "Active model override — click to reset to default",
  });
  const isEventsFeed = activeChannel === "events";
  const sandboxEnabled = Boolean(cfgView.sandbox && cfgView.sandbox.enabled);
  const transcribeEnabled = Boolean(cfgView.transcribe && cfgView.transcribe.enabled);
  const workBtnCount = el("span", { className: "work-btn-count hidden" });
  const workBtn = el(
    "button",
    {
      type: "button",
      className: `btn btn-sm btn-ghost chat-topbar-btn work-toggle-btn${sandboxEnabled && !isEventsFeed ? "" : " hidden"}`,
      title: "Inspect /work sandbox files",
      "aria-label": "Sandbox Work Files",
    },
    svgIcon(["M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"], "chat-topbar-icon"),
    el("span", { className: "chat-btn-label", text: "Work" }),
    workBtnCount,
  );
  const topicsBtnDot = el("span", { className: "topic-dot topic-dot-open hidden" });
  const topicsBtnIcon = svgIcon(["M8 6h13", "M8 12h13", "M8 18h13", "M3 6h.01", "M3 12h.01", "M3 18h.01"], "chat-topbar-icon");
  const topicsBtnLabel = el("span", { className: "chat-btn-label", text: "Drawer" });
  const topicsBtnCount = el("span", { className: "topics-btn-count hidden" });
  const topicsBtn = el(
    "button",
    {
      type: "button",
      className: "btn btn-sm btn-ghost chat-topbar-btn topics-toggle-btn",
      title: "Toggle Topics & Sessions drawer (⌘J / Ctrl+J)",
      "aria-label": "Topics and Sessions drawer",
      "aria-expanded": "false",
    },
    topicsBtnDot,
    topicsBtnIcon,
    topicsBtnLabel,
    topicsBtnCount,
  );
  const sessionsEdgeDot = el("span", { className: "topic-dot topic-dot-open hidden" });
  const sessionsEdgeCount = el("span", { className: "drawer-edge-count hidden" });
  const sessionsEdgeBtn = el(
    "button",
    {
      type: "button",
      className: "drawer-edge-handle",
      title: "Open Fleet Sessions (⌘⇧S / Ctrl+Shift+S)",
      "aria-label": "Open Sessions drawer",
      "aria-expanded": "false",
    },
    sessionsEdgeDot,
    svgIcon(["M4 17l6-6-6-6", "M12 19h8"], "chat-topbar-icon"),
    sessionsEdgeCount,
  );
  const focusBar = el("div", { className: "topic-focus-bar hidden" });

  const channelSelect = el("select", { className: "chat-channel-select", "aria-label": "Channel" });
  const attentionStripEl = el("div", { className: "chat-attention-strip hidden", "aria-label": "Channels awaiting action" });
  const statusBar = el(
    "div",
    { className: "chat-status-bar hidden", "aria-label": "Chat status" },
    connectionBannerPill,
    attentionStripEl,
    autoApprovePill,
    grantPill,
    modelOverridePill,
  );
  const syncStatusBarVisibility = () => {
    const hasVisible = [connectionBannerPill, attentionStripEl, autoApprovePill, grantPill, modelOverridePill].some(
      (n) => !n.classList.contains("hidden"),
    );
    statusBar.classList.toggle("hidden", !hasVisible);
  };
  const renderChannelAttentionUI = (list) => {
    channels = Array.isArray(list) ? list : [];
    clear(channelSelect);
    for (const ch of channels) {
      channelSelect.appendChild(el("option", { value: ch.id, text: formatChannelOptionLabel(ch) }));
    }
    channelSelect.appendChild(el("option", { value: "__new__", text: "+ New Channel…" }));
    channelSelect.value = activeChannel;

    clear(attentionStripEl);
    for (const ch of channels) {
      const count = Number(ch.attention_count || 0);
      if (ch.id === activeChannel || count <= 0) {
        continue;
      }
      attentionStripEl.appendChild(
        el("button", {
          type: "button",
          className: "badge badge-warn chat-attention-pill",
          text: `#${ch.id} · ${count}`,
          title: `Open #${ch.id} (${count} awaiting action)`,
          onclick: () => ctx.navigate(`#chat/${encodeURIComponent(ch.id)}`),
        }),
      );
    }
    attentionStripEl.classList.toggle("hidden", attentionStripEl.childNodes.length === 0);
    syncStatusBarVisibility();
  };
  renderChannelAttentionUI(channels);

  const openNewChannelModal = () => {
    const idIn = el("input", { type: "text", placeholder: "e.g. research" });
    const modelIn = el("input", { type: "text", placeholder: "optional model slug" });
    openModal(
      "New Channel",
      el(
        "div",
        { className: "stack" },
        field("Channel Slug", idIn),
        field("Default Model (optional)", modelIn),
        el("button", {
          type: "button",
          className: "btn btn-primary",
          text: "Create",
          onclick: async () => {
            try {
              const res = await api("POST", "/v1/assistant/channels", { id: idIn.value.trim(), model: modelIn.value.trim() });
              closeModal();
              ctx.navigate(`#chat/${res.channel.id}`);
            } catch (err) {
              toast(err.message, "error");
            }
          },
        }),
      ),
    );
  };

  channelSelect.addEventListener("change", () => {
    if (channelSelect.value === "__new__") {
      channelSelect.value = activeChannel;
      openNewChannelModal();
      return;
    }
    ctx.navigate(`#chat/${channelSelect.value}`);
  });

  const chObj = channels.find((c) => c.id === activeChannel) || {};
  const routingMode = (cfgView.routing && cfgView.routing.mode) || "hybrid";
  const defaultChoiceLabel = chObj.model
    ? `Channel Default (${shortModelName(chObj.model)})`
    : routingMode === "hybrid"
      ? "Auto (Hybrid)"
      : routingMode === "gate"
        ? "Auto (HITL Gate)"
        : routingMode === "auto"
          ? "Auto (Unattended)"
          : "Channel / Default";
  const modelSelect = el(
    "select",
    { className: "chat-model-select", "aria-label": "Model override" },
    ...MODEL_CHOICES.map((m, idx) => el("option", { value: m.value, text: idx === 0 ? defaultChoiceLabel : m.label })),
  );
  const moreBtnDot = el("span", { className: "chat-more-dot hidden" });
  const moreBtn = el(
    "button",
    {
      type: "button",
      className: "btn btn-sm btn-ghost chat-topbar-btn chat-more-btn",
      title: "Model & settings",
      "aria-label": "More chat options",
      "aria-haspopup": "menu",
      "aria-expanded": "false",
    },
    svgIcon(["M5 12h.01", "M12 12h.01", "M19 12h.01"], "chat-topbar-icon chat-more-icon"),
    moreBtnDot,
  );
  const workMenuCount = el("span", { className: "work-btn-count hidden" });
  const closeMoreMenu = () => {
    moreMenuEl.classList.add("hidden");
    moreBtn.setAttribute("aria-expanded", "false");
    moreBtn.classList.remove("active");
  };
  const workMenuItem = el(
    "button",
    {
      type: "button",
      className: `chat-more-item chat-more-mobile-only${sandboxEnabled && !isEventsFeed ? "" : " hidden"}`,
      role: "menuitem",
      onclick: () => {
        closeMoreMenu();
        void openWorkspaceModal();
      },
    },
    svgIcon(["M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"], "chat-topbar-icon"),
    el("span", { text: "Work Files" }),
    workMenuCount,
  );
  const settingsMenuItem = el(
    "button",
    {
      type: "button",
      className: "chat-more-item",
      role: "menuitem",
      onclick: () => {
        closeMoreMenu();
        openAssistantSettingsModal(() => ctx.refresh(), (h) => ctx.navigate(h));
      },
    },
    svgIcon(
      ["M12 3v3M12 18v3M4.9 4.9l2.1 2.1M17 17l2.1 2.1M3 12h3M18 12h3M4.9 19.1L7 17M17 7l2.1-2.1", "M12 8.5a3.5 3.5 0 1 0 0 7 3.5 3.5 0 0 0 0-7z"],
      "chat-topbar-icon",
    ),
    el("span", { text: "Assistant Settings" }),
  );
  let detailVisibility = loadDetailVisibility();
  const detailSelect = el(
    "select",
    { className: "chat-model-select chat-detail-select", "aria-label": "Assistant details visibility" },
    ...DETAIL_VISIBILITY_OPTIONS.map((opt) => el("option", { value: opt.value, text: opt.label })),
  );
  detailSelect.value = detailVisibility;
  const modelLabelEl = el("div", { className: "chat-more-label", text: "Model" });
  const moreMenuEl = el(
    "div",
    { className: "chat-more-menu hidden", role: "menu", "aria-label": "Chat options" },
    el(
      "div",
      { className: `chat-more-section${isEventsFeed ? " hidden" : ""}` },
      modelLabelEl,
      modelSelect,
    ),
    el(
      "div",
      { className: `chat-more-section${isEventsFeed ? " hidden" : ""}` },
      el("div", { className: "chat-more-label", text: "Details" }),
      detailSelect,
    ),
    el("div", { className: `chat-more-divider${isEventsFeed ? " hidden" : ""}` }),
    workMenuItem,
    settingsMenuItem,
  );
  const moreWrap = el("div", { className: "chat-more-wrap" }, moreBtn, moreMenuEl);
  const syncModelOverrideUI = () => {
    const lbl = !isEventsFeed ? formatModelOverrideLabel(modelSelect.value) : "";
    if (lbl) {
      modelOverridePill.textContent = `Model: ${lbl} ×`;
      modelOverridePill.classList.remove("hidden");
      moreBtnDot.classList.remove("hidden");
    } else {
      modelOverridePill.textContent = "";
      modelOverridePill.classList.add("hidden");
      moreBtnDot.classList.add("hidden");
    }
    syncStatusBarVisibility();
  };
  moreBtn.addEventListener("click", (ev) => {
    ev.stopPropagation();
    closeActionsMenu();
    const willOpen = moreMenuEl.classList.contains("hidden");
    moreMenuEl.classList.toggle("hidden", !willOpen);
    moreBtn.setAttribute("aria-expanded", String(willOpen));
    moreBtn.classList.toggle("active", willOpen);
  });
  const inputEl = el("textarea", {
    className: "chat-input",
    rows: "1",
    disabled: isEventsFeed,
    title: isEventsFeed ? "#events is a live zero-token Fleet event feed (read-only)" : "Shift+Enter to send · Enter for newline · Tip: $topic, /new, /haiku, /sol",
    placeholder: isEventsFeed ? "#events is read-only" : "Message assistant…",
  });
  const fileInput = el("input", { type: "file", multiple: true, className: "hidden" });
  const attachBtn = el("button", {
    type: "button",
    className: "btn btn-sm chat-composer-icon-btn chat-composer-attach-btn",
    text: "+",
    disabled: isEventsFeed,
    title: "Attach files, Vault notes, Sandbox mode, or Voice",
    "aria-label": "Attachments and tools",
    "aria-expanded": "false",
  });
  const actionsMenuEl = el("div", { className: "composer-actions-menu hidden", role: "menu" });
  const sandboxModeChipEl = el("div", { className: "sandbox-mode-chip hidden" });
  const recChipEl = el("div", { className: "rec-chip hidden" });
  let sandboxMode = "auto";
  let mediaRecorder = null;
  let mediaStream = null;
  let recTimer = null;
  let recStartMs = 0;
  const locBtnIcon = el("span", { className: "loc-btn-icon", text: "📍" });
  const locBtnLabel = el("span", { className: "loc-btn-label hidden" });
  const locBtn = el(
    "button",
    {
      type: "button",
      className: "btn btn-sm chat-composer-icon-btn loc-btn",
      disabled: isEventsFeed,
      title: "Location sharing",
      "aria-label": "Location sharing",
    },
    locBtnIcon,
    locBtnLabel,
  );
  const attachListEl = el("div", { className: "composer-attachments hidden" });
  const replyChipEl = el("div", { className: "reply-chip hidden" });
  const activityStripEl = el("div", { className: "chat-activity-strip hidden", role: "status", "aria-live": "polite" });
  const acBox = el("div", { className: "topic-autocomplete hidden", role: "listbox", "aria-label": "Topic suggestions" });
  const sendBtn = el(
    "button",
    {
      type: "button",
      className: "btn btn-sm btn-primary chat-send-btn",
      disabled: isEventsFeed,
      title: "Send message",
      "aria-label": "Send message",
    },
    svgIcon(["M12 19V5", "M5 12l7-7 7 7"], "chat-send-icon"),
    el("span", { className: "chat-send-label", text: "Send" }),
  );
  let pendingFiles = [];
  let channelTopics = [];
  let topicByID = new Map();
  let focusedTopicID = resolveInitialFocusedTopic({
    isEventsFeed,
    parsedSub,
    savedTopicID: localStorage.getItem(`fleet_chat_topic:${activeChannel}`) || "",
  });
  if (!isEventsFeed && parsedSub.msgId) {
    localStorage.removeItem(`fleet_chat_topic:${activeChannel}`);
  } else if (!isEventsFeed && parsedSub.topicId) {
    localStorage.setItem(`fleet_chat_topic:${activeChannel}`, parsedSub.topicId);
  }
  state.activeChatTopic = focusedTopicID;
  syncWebPresence();
  let topicModelPatchSeq = 0;
  const pendingTopicModelPatch = new Map();
  const syncModelSelectForActiveView = () => {
    const nextModel = resolveSelectedModelForView({
      focusedTopicID,
      topicByID,
      channelId: activeChannel,
      storage: localStorage,
    });
    setModelSelectValue(modelSelect, nextModel);
    modelLabelEl.textContent = focusedTopicID ? "Topic Model" : "Model";
    modelOverridePill.title = focusedTopicID ? "Saved model for this topic — click to reset to default" : "Active model override — click to reset to default";
    syncModelOverrideUI();
  };
  const applyModelSelection = async (nextRaw) => {
    const nextModel = String(nextRaw || "").trim();
    setModelSelectValue(modelSelect, nextModel);
    syncModelOverrideUI();
    if (focusedTopicID) {
      const tid = focusedTopicID;
      const seq = ++topicModelPatchSeq;
      pendingTopicModelPatch.set(tid, { seq, model: nextModel });
      if (topicByID.has(tid)) {
        topicByID.get(tid).model = nextModel;
        topicsDrawer.update({ channel: activeChannel, topics: channelTopics, focusedTopicID });
      }
      try {
        const res = await api("PATCH", `/v1/assistant/topics/${encodeURIComponent(tid)}`, { model: nextModel });
        const curPending = pendingTopicModelPatch.get(tid);
        if (curPending && curPending.seq === seq) {
          pendingTopicModelPatch.delete(tid);
          if (res && res.topic && topicByID.has(tid)) {
            topicByID.get(tid).model = res.topic.model || "";
            topicsDrawer.update({ channel: activeChannel, topics: channelTopics, focusedTopicID });
          }
          if (focusedTopicID === tid) {
            syncModelSelectForActiveView();
          }
        }
      } catch (err) {
        const curPending = pendingTopicModelPatch.get(tid);
        if (curPending && curPending.seq === seq) {
          pendingTopicModelPatch.delete(tid);
          toast(err.message, "error");
          void loadChannelData();
        }
      }
      return;
    }
    if (nextModel) {
      localStorage.setItem(channelModelStorageKey(activeChannel), nextModel);
    } else {
      localStorage.removeItem(channelModelStorageKey(activeChannel));
    }
  };
  modelSelect.addEventListener("change", () => {
    void applyModelSelection(modelSelect.value);
    closeMoreMenu();
  });
  detailSelect.addEventListener("change", () => {
    detailVisibility = saveDetailVisibility(detailSelect.value);
    closeMoreMenu();
    renderTranscript({ skipScroll: true });
    for (const entry of activeStreams.values()) {
      renderStreamWorkAndHeader(entry);
    }
  });
  modelOverridePill.addEventListener("click", () => {
    void applyModelSelection("");
  });
  syncModelSelectForActiveView();
  const clearDeepLinkHash = () => {
    if (
      typeof window !== "undefined" &&
      window.location &&
      typeof window.location.hash === "string" &&
      window.location.hash.includes("?") &&
      typeof history !== "undefined" &&
      typeof history.replaceState === "function"
    ) {
      history.replaceState(null, "", `#chat/${encodeURIComponent(activeChannel)}`);
    }
  };
  let replyTarget = null;
  let queuedCount = 0;
  let lastLoadedMsgs = [];
  let msgByID = new Map();
  let optimisticMsgs = [];
  let optimisticSeq = 0;
  const confirmedSentMsgs = new Map();
  const activeStreams = new Map();
  const expandedRuns = new Set();
  const routingRevealTimers = new Map();
  const safetyCancelTimers = new Map();
  let activityTickTimer = null;
  let liveActivityRefs = [];
  let locationPrecision = (cfgView.location && cfgView.location.precision) || "coarse";
  let serverLocationResolved = null;

  const browserTimezone = () => {
    try {
      return (Intl && Intl.DateTimeFormat && Intl.DateTimeFormat().resolvedOptions().timeZone) || "";
    } catch {
      return "";
    }
  };

  const syncLocationButton = () => {
    const optIn = loadLocationOptIn();
    const cached = loadCachedLocation(undefined, Date.now(), 0);
    const ui = formatLocationButtonState({
      optIn,
      cached,
      serverResolved: serverLocationResolved,
      supported: isGeolocationAvailable(window),
    });
    const cityLabel = ui.text.replace(/^📍\s*/, "").trim();
    locBtnLabel.textContent = cityLabel;
    locBtnLabel.classList.toggle("hidden", !cityLabel);
    locBtn.title = ui.title;
    locBtn.classList.toggle("loc-btn-active", ui.active);
    locBtn.setAttribute("aria-pressed", ui.active ? "true" : "false");
  };

  const fetchLocationStatus = async () => {
    if (isEventsFeed) {
      return;
    }
    try {
      const res = await api("GET", "/v1/assistant/location", undefined, { signal });
      if (signal && signal.aborted) {
        return;
      }
      serverLocationResolved = res || null;
      if (res && res.precision) {
        locationPrecision = res.precision;
      }
      syncLocationButton();
    } catch {
      // keep existing UI state on transient offline errors
    }
  };

  const syncLocationToServer = async (loc) => {
    try {
      const res = await api("POST", "/v1/assistant/location", {
        ...loc,
        timezone: loc.timezone || browserTimezone(),
        source: loc.source || "web_gps",
      });
      if (res && res.resolved) {
        serverLocationResolved = res.resolved;
        if (res.resolved.location && res.resolved.location.label) {
          const prev = loadCachedLocation(undefined, Date.now(), 0) || loc;
          saveCachedLocation(undefined, { ...prev, ...res.resolved.location });
        }
        syncLocationButton();
      }
      return res && res.resolved;
    } catch (err) {
      toast(err.message, "error");
      return null;
    }
  };

  const acquireQuickLocationForSend = async () => {
    if (!loadLocationOptIn()) {
      return null;
    }
    const fresh = loadCachedLocation();
    if (fresh && (fresh.lat !== undefined || fresh.label)) {
      return fresh;
    }
    if (!isGeolocationAvailable(window)) {
      return loadCachedLocation(undefined, Date.now(), 0);
    }
    return new Promise((resolve) => {
      let settled = false;
      const done = (val) => {
        if (!settled) {
          settled = true;
          resolve(val);
        }
      };
      const timer = setTimeout(() => {
        done(loadCachedLocation(undefined, Date.now(), 0));
      }, 1500);
      window.navigator.geolocation.getCurrentPosition(
        (pos) => {
          clearTimeout(timer);
          const q = quantizeClientLocation(
            {
              lat: pos.coords.latitude,
              lng: pos.coords.longitude,
              accuracy_m: pos.coords.accuracy,
              source: "web_gps",
              captured_at: new Date().toISOString(),
            },
            locationPrecision,
          );
          if (q) {
            saveCachedLocation(undefined, q);
            syncLocationButton();
            void syncLocationToServer(q);
          }
          done(q);
        },
        () => {
          clearTimeout(timer);
          done(loadCachedLocation(undefined, Date.now(), 0));
        },
        { enableHighAccuracy: false, maximumAge: 300000, timeout: 5000 },
      );
    });
  };

  const openLocationModal = (followUpPrompt = "") => {
    const optIn = loadLocationOptIn();
    const supported = isGeolocationAvailable(window);
    const cached = loadCachedLocation(undefined, Date.now(), 0);
    const manualIn = el("input", {
      type: "text",
      placeholder: "e.g. Boston, MA",
      value: (serverLocationResolved && serverLocationResolved.location && serverLocationResolved.location.label) || "",
    });
    const saveManualLocation = async () => {
      const label = manualIn.value.trim();
      if (!label) {
        toast("Enter a city or neighborhood first", "warn");
        return;
      }
      const res = await syncLocationToServer({ label, source: "web_manual", timezone: browserTimezone() });
      if (res) {
        closeModal();
        toast(`Location set: ${label}`, "ok");
        if (followUpPrompt) {
          await sendMessage(followUpPrompt);
        }
      }
    };

    if (!optIn) {
      const precDesc = locationPrecision === "exact" ? "exact (~11 m)" : "coarse (~1 km, 2 decimals)";
      const body = el(
        "div",
        { className: "stack" },
        el("p", {
          className: "small m-0",
          text: `Share your ${precDesc} location with Fleet Assistant so maps, local search, and flight tools know where you are. Coordinates are quantized in the browser before upload, cached on the lighthouse for reverse geocoding to city/region, and never saved in chat history or Obsidian memory.`,
        }),
        !supported
          ? el("div", {
              className: "small muted",
              text: "Browser GPS requires an HTTPS origin (your Fleet tlsdns URL). You can still set a city or neighborhood manually below.",
            })
          : null,
        supported
          ? el(
              "div",
              { className: "actions-row" },
              el("button", {
                type: "button",
                className: "btn btn-primary",
                text: locationPrecision === "exact" ? "Enable Exact Location" : "Enable Approximate Location (~1 km)",
                onclick: () => {
                  const errNote = (msg) => toast(msg, "warn");
                  window.navigator.geolocation.getCurrentPosition(
                    async (pos) => {
                      saveLocationOptIn(undefined, true);
                      const q = quantizeClientLocation(
                        {
                          lat: pos.coords.latitude,
                          lng: pos.coords.longitude,
                          accuracy_m: pos.coords.accuracy,
                          source: "web_gps",
                          captured_at: new Date().toISOString(),
                        },
                        locationPrecision,
                      );
                      if (q) {
                        saveCachedLocation(undefined, q);
                        const resolved = await syncLocationToServer(q);
                        syncLocationButton();
                        closeModal();
                        const lbl = (resolved && resolved.location && resolved.location.label) || `${q.lat}, ${q.lng}`;
                        toast(`Location enabled: ${lbl}`, "ok");
                        if (followUpPrompt) {
                          await sendMessage(followUpPrompt);
                        }
                      }
                    },
                    (geoErr) => {
                      errNote(`Location permission declined or unavailable (${geoErr && geoErr.message ? geoErr.message : "denied"})`);
                    },
                    { enableHighAccuracy: false, maximumAge: 300000, timeout: 8000 },
                  );
                },
              }),
              el("button", { type: "button", className: "btn", text: "Not Now", onclick: closeModal }),
            )
          : null,
        el(
          "div",
          { className: "stack-sm" },
          field("Or set city / neighborhood manually", manualIn),
          el("div", { className: "actions-row" }, el("button", { type: "button", className: "btn btn-sm", text: "Set City Manually", onclick: () => void saveManualLocation() })),
        ),
      );
      openModal("Share Approximate Location?", body);
      return;
    }

    const activeLoc = (serverLocationResolved && serverLocationResolved.location) || cached || {};
    const coordText =
      activeLoc.lat !== undefined && activeLoc.lng !== undefined ? `${activeLoc.lat}, ${activeLoc.lng} (${activeLoc.precision || locationPrecision})` : "city label only";
    const statusBody = el(
      "div",
      { className: "stack" },
      el(
        "div",
        { className: "kv-list small" },
        el("div", { className: "kv-label", text: "Label" }),
        el("div", { className: "kv-value", text: activeLoc.label || "(resolving…)" }),
        el("div", { className: "kv-label", text: "Coordinates" }),
        el("div", { className: "kv-value mono", text: coordText }),
        el("div", { className: "kv-label", text: "Timezone" }),
        el("div", { className: "kv-value mono", text: browserTimezone() || (serverLocationResolved && serverLocationResolved.timezone) || "UTC" }),
      ),
      el(
        "div",
        { className: "actions-row" },
        supported
          ? el("button", {
              type: "button",
              className: "btn btn-primary",
              text: "Refresh Now",
              onclick: () => {
                window.navigator.geolocation.getCurrentPosition(
                  async (pos) => {
                    const q = quantizeClientLocation(
                      {
                        lat: pos.coords.latitude,
                        lng: pos.coords.longitude,
                        accuracy_m: pos.coords.accuracy,
                        source: "web_gps",
                        captured_at: new Date().toISOString(),
                      },
                      locationPrecision,
                    );
                    if (q) {
                      saveCachedLocation(undefined, q);
                      const resolved = await syncLocationToServer(q);
                      syncLocationButton();
                      closeModal();
                      const lbl = (resolved && resolved.location && resolved.location.label) || `${q.lat}, ${q.lng}`;
                      toast(`Location refreshed: ${lbl}`, "ok");
                    }
                  },
                  (geoErr) => {
                    toast(`Could not refresh location (${geoErr && geoErr.message ? geoErr.message : "error"})`, "warn");
                  },
                  { enableHighAccuracy: false, maximumAge: 0, timeout: 8000 },
                );
              },
            })
          : null,
        el("button", {
          type: "button",
          className: "btn btn-danger",
          text: "Disable & Clear",
          onclick: async () => {
            saveLocationOptIn(undefined, false);
            clearCachedLocation();
            try {
              const res = await api("DELETE", "/v1/assistant/location");
              serverLocationResolved = (res && res.resolved) || null;
            } catch {
              serverLocationResolved = null;
            }
            syncLocationButton();
            closeModal();
            toast("Location sharing disabled & cleared", "info");
          },
        }),
        el("button", { type: "button", className: "btn", text: "Close", onclick: closeModal }),
      ),
    );
    openModal("Location Sharing Active", statusBody);
  };

  locBtn.addEventListener("click", () => openLocationModal(""));
  syncLocationButton();

  const streamKeyOf = (topicID) => String(topicID || "").trim();

  const stopActivityTicker = () => {
    if (activityTickTimer) {
      clearInterval(activityTickTimer);
      activityTickTimer = null;
    }
  };

  const updateActivityTimersInPlace = () => {
    const nowMs = Date.now();
    for (const ref of liveActivityRefs) {
      if (ref.headlineEl) {
        ref.headlineEl.textContent = formatActivityHeadline(ref.entry.run, ref.queued, nowMs);
      }
      if (ref.activeDurRefs) {
        for (const d of ref.activeDurRefs) {
          d.el.textContent = formatElapsedSince(d.startedAt || ref.entry.run.started_at, nowMs);
        }
      }
    }
    for (const entry of activeStreams.values()) {
      if (entry.headPhase) {
        entry.headPhase.textContent = formatStreamHeadPhase(entry, nowMs);
      }
      if (Array.isArray(entry.activeDurRefs)) {
        for (const d of entry.activeDurRefs) {
          d.el.textContent = formatElapsedSince(d.startedAt || entry.run.started_at, nowMs);
        }
      }
    }
  };

  const ensureActivityTicker = (hasVisible) => {
    if (!hasVisible) {
      stopActivityTicker();
      return;
    }
    if (!activityTickTimer) {
      activityTickTimer = setInterval(updateActivityTimersInPlace, 1000);
    }
  };

  const isPureRoutingRun = (entry) => {
    const r = entry.run || {};
    const hasTools = Array.isArray(r.active_tools) && r.active_tools.length > 0;
    const hasSteps = Array.isArray(r.steps) && r.steps.length > 0;
    const hasReasoning = Boolean(entry.reasoning && entry.reasoning.trim().length > 0);
    return (!r.model || r.phase === "routing") && !r.has_text && !hasTools && !hasSteps && !hasReasoning && !r.stopping && !entry.routingRevealed;
  };

  const syncStreamBubblesBox = () => {
    let visibleBubbles = 0;
    for (const entry of activeStreams.values()) {
      const hiddenByFocus = Boolean(focusedTopicID && entry.key !== focusedTopicID);
      const showBubble = !hiddenByFocus && !isPureRoutingRun(entry);
      entry.node.classList.toggle("hidden", !showBubble);
      if (showBubble) {
        visibleBubbles++;
      }
    }
    streamsBox.classList.toggle("hidden", visibleBubbles === 0);
  };

  const renderActivityStrip = () => {
    const nowMs = Date.now();
    const visible = [];
    for (const entry of activeStreams.values()) {
      if (focusedTopicID && entry.key !== focusedTopicID) {
        continue;
      }
      if (isPureRoutingRun(entry)) {
        if (!routingRevealTimers.has(entry.key)) {
          const timer = setTimeout(() => {
            routingRevealTimers.delete(entry.key);
            const cur = activeStreams.get(entry.key);
            if (cur) {
              cur.routingRevealed = true;
              refreshStreamEntry(cur);
            }
          }, 350);
          routingRevealTimers.set(entry.key, timer);
        }
        continue;
      }
      visible.push(entry);
    }

    liveActivityRefs = [];
    clear(activityStripEl);
    const showStrip = visible.length > 1 || (visible.length === 1 && queuedCount > 0);
    activityStripEl.classList.toggle("hidden", !showStrip);
    ensureActivityTicker(visible.length > 0);
    if (!showStrip) {
      return;
    }

    const showQueued = visible.length === 1 ? queuedCount : 0;
    for (const entry of visible) {
      const r = entry.run || {};
      const top = entry.key ? topicByID.get(entry.key) : null;
      const topicTitle = top ? top.title : r.topic_title || "";

      const headlineEl = el("button", {
        type: "button",
        className: "chat-activity-text",
        text: formatActivityHeadline(r, showQueued, nowMs),
        title: "Scroll to live assistant turn",
        onclick: () => scrollMessagesToBottom(),
      });

      const actTopicID = !isEventsFeed ? entry.key : "";
      const topicPill =
        !focusedTopicID && topicTitle
          ? el(
              "button",
              {
                type: "button",
                className: "topic-pill small chat-activity-topic",
                title: `Focus ${topicTitle}`,
                onclick: () => void setFocusedTopic(entry.key),
              },
              el("span", { className: "topic-pill-title", text: topicTitle }),
            )
          : null;
      if (topicPill) {
        applyTopicTone(topicPill, actTopicID);
      }

      const stopStreamBtn = el("button", {
        type: "button",
        className: "btn btn-sm btn-danger chat-activity-stop",
        text: r.stopping ? "Stopping…" : "Stop",
        disabled: Boolean(r.stopping),
        onclick: () => void cancelStreamRun(entry.key, stopStreamBtn),
      });

      const rowEl = el(
        "div",
        { className: "chat-activity-row" },
        el("span", { className: `chat-activity-dot${r.stopping ? " is-stopping" : ""}`, "aria-hidden": "true" }),
        topicPill,
        headlineEl,
        el("div", { className: "chat-activity-actions" }, stopStreamBtn),
      );

      const itemEl = el("div", { className: "chat-activity-item" }, rowEl);
      applyTopicTone(itemEl, actTopicID);
      liveActivityRefs.push({ entry, queued: showQueued, headlineEl, activeDurRefs: [] });
      activityStripEl.appendChild(itemEl);
    }
  };

  const cancelStreamRun = async (topicID, btnEl) => {
    const key = streamKeyOf(topicID);
    const markStopping = (val) => {
      if (key) {
        const cur = activeStreams.get(key);
        if (cur) {
          cur.run.stopping = val;
        }
      } else {
        for (const cur of activeStreams.values()) {
          cur.run.stopping = val;
        }
      }
      renderActivityStrip();
    };
    if (btnEl) {
      btnEl.disabled = true;
    }
    markStopping(true);
    try {
      const res = await api("POST", `/v1/assistant/channels/${encodeURIComponent(activeChannel)}/cancel`, {
        topic_id: key,
        clear_queued: false,
      });
      if (res && (res.cancelled_run || res.cancelled_queued > 0)) {
        toast("Stopping run…", "info");
        const prevTimer = safetyCancelTimers.get(key);
        if (prevTimer) {
          clearTimeout(prevTimer);
        }
        const safety = setTimeout(() => {
          safetyCancelTimers.delete(key);
          if ((key && activeStreams.has(key)) || (!key && activeStreams.size > 0)) {
            void loadChannelData();
          }
        }, 2500);
        safetyCancelTimers.set(key, safety);
      } else {
        if (key) {
          clearStreamEntry(key);
        } else {
          clearAllStreams();
        }
        toast("Run already finished", "info");
        void loadChannelData();
      }
    } catch (err) {
      markStopping(false);
      toast(err.message, "error");
    } finally {
      if (btnEl && btnEl.isConnected) {
        btnEl.disabled = false;
      }
    }
  };

  const formatStreamHeadPhase = (entry, nowMs = Date.now()) => {
    const r = entry.run || {};
    if (r.stopping) {
      return "Stopping…";
    }
    const activeTools = Array.isArray(r.active_tools) ? r.active_tools : [];
    const elapsed = formatElapsedSince(r.started_at, nowMs);
    if (r.phase === "approval") {
      return `Waiting for approval (${r.tool_name || "action"})${elapsed ? ` · ${elapsed}` : ""}`;
    }
    if (activeTools.length > 0) {
      const names = activeTools.slice(0, 2).map((t) => t && t.name).filter(Boolean).join(", ");
      const extra = activeTools.length > 2 ? ` +${activeTools.length - 2}` : "";
      return `Running ${names || "tool"}${extra}${elapsed ? ` · ${elapsed}` : ""}`;
    }
    if (entry.text && entry.text.trim().length > 0) {
      return elapsed ? `Writing · ${elapsed}` : "Writing…";
    }
    if (!r.model || r.phase === "routing") {
      return "Routing…";
    }
    const roundPart = r.round > 1 ? ` · round ${r.round}` : "";
    return `Thinking${roundPart}${elapsed ? ` · ${elapsed}` : ""}`;
  };

  const renderStreamWorkAndHeader = (entry) => {
    if (!entry) {
      return;
    }
    const nowMs = Date.now();
    const r = entry.run || {};
    const top = entry.key ? topicByID.get(entry.key) : null;
    const title = top ? top.title : r.topic_title || "";

    entry.headDot.className = `chat-activity-dot${r.stopping ? " is-stopping" : ""}`;
    entry.headModel.textContent = r.model ? shortModelName(r.model) : "Assistant";
    entry.headPhase.textContent = formatStreamHeadPhase(entry, nowMs);
    entry.stopBtn.disabled = Boolean(r.stopping);
    entry.stopBtn.textContent = r.stopping ? "Stopping…" : "Stop";

    const streamTopicID = !isEventsFeed ? entry.key : "";
    applyTopicTone(entry.node, streamTopicID);
    applyTopicTone(entry.topicBadge, streamTopicID);
    if (!focusedTopicID && title) {
      entry.topicBadgeLabel.textContent = title;
      entry.topicBadge.title = `Focus ${title}`;
      entry.topicBadge.classList.remove("hidden");
    } else {
      entry.topicBadge.classList.add("hidden");
    }

    const activeTools = Array.isArray(r.active_tools) ? r.active_tools : [];
    const steps = Array.isArray(r.steps) ? r.steps : [];
    const hasText = Boolean(entry.text && entry.text.trim().length > 0);
    const hasReasoning = Boolean(entry.reasoning && entry.reasoning.trim().length > 0);
    const hasNotes = Array.isArray(entry.notes) && entry.notes.length > 0;
    const hasWork = steps.length > 0 || activeTools.length > 0 || hasReasoning || hasNotes;

    clear(entry.workSlotEl);
    entry.activeDurRefs = [];

    if (hasWork) {
      const autoOpen = activeTools.length > 0 || ((hasReasoning || hasNotes) && !hasText);
      const isOpen = entry.userToggledWork !== null ? entry.userToggledWork : autoOpen;
      const timeline = renderWorkTimeline({
        steps,
        activeTools,
        reasoning: entry.reasoning,
        notes: entry.notes,
        isLive: true,
        headline: formatActivityHeadline(r, 0, nowMs),
        visibility: detailVisibility,
        open: isOpen,
        openToolIDs: entry.openToolIDs,
        nowMs,
        onToggle: (nextOpen) => {
          entry.userToggledWork = nextOpen;
        },
        onToolToggle: (stepKey, nextOpen) => {
          if (nextOpen) {
            entry.openToolIDs.add(stepKey);
          } else {
            entry.openToolIDs.delete(stepKey);
          }
        },
      });
      if (timeline) {
        entry.workSlotEl.appendChild(timeline);
        entry.activeDurRefs = Array.isArray(timeline._activeDurRefs) ? timeline._activeDurRefs : [];
        return;
      }
    }

    if (!hasText) {
      entry.workSlotEl.appendChild(
        renderThinkingIndicator(
          formatActivityHeadline(r, 0, nowMs),
          r.model ? shortModelName(r.model) : "",
        ),
      );
    }
  };

  const ensureStreamEntry = (topicID) => {
    const key = streamKeyOf(topicID);
    let entry = activeStreams.get(key);
    if (entry) {
      return entry;
    }
    const headDot = el("span", { className: "chat-activity-dot", "aria-hidden": "true" });
    const headModel = el("span", { className: "chat-doc-model mono", text: "Assistant" });
    const headPhase = el("span", { className: "chat-stream-phase small muted" });
    const topicBadgeLabel = el("span", { className: "topic-pill-title" });
    const topicBadge = el(
      "button",
      {
        type: "button",
        className: "topic-pill small chat-stream-topic hidden",
        onclick: () => void setFocusedTopic(key),
      },
      topicBadgeLabel,
    );
    const stopBtn = el("button", {
      type: "button",
      className: "btn btn-sm btn-danger chat-activity-stop",
      text: "Stop",
    });
    const headEl = el(
      "div",
      { className: "chat-doc-head chat-stream-head" },
      el("div", { className: "chat-doc-meta" }, headDot, headModel, headPhase, topicBadge),
      el("div", { className: "chat-doc-actions" }, stopBtn),
    );
    const workSlotEl = el("div", { className: "chat-stream-work" });
    const bodyEl = el("div", { className: "chat-stream-body" });
    const node = el("div", { className: "chat-msg chat-msg-assistant chat-stream-card chat-msg-tail hidden" }, headEl, workSlotEl, bodyEl);
    entry = {
      key,
      runSeq: 0,
      completing: false,
      run: {
        topic_id: key,
        model: "",
        phase: "routing",
        round: 0,
        max_rounds: 60,
        tool_calls: 0,
        tool_name: "",
        active_tools: [],
        steps: [],
        stopping: false,
        has_text: false,
      },
      text: "",
      reasoning: "",
      notes: [],
      userToggledWork: null,
      openToolIDs: new Set(),
      raf: 0,
      workRaf: 0,
      routingRevealed: false,
      node,
      headDot,
      headModel,
      headPhase,
      topicBadge,
      topicBadgeLabel,
      stopBtn,
      workSlotEl,
      bodyEl,
      activeDurRefs: [],
    };
    stopBtn.onclick = () => void cancelStreamRun(key, stopBtn);
    activeStreams.set(key, entry);
    streamsBox.appendChild(node);
    return entry;
  };

  const refreshStreamEntry = (entry) => {
    renderStreamWorkAndHeader(entry);
    syncStreamBubblesBox();
    renderActivityStrip();
  };

  const clearStreamEntry = (topicID) => {
    const key = streamKeyOf(topicID);
    const rt = routingRevealTimers.get(key);
    if (rt) {
      clearTimeout(rt);
      routingRevealTimers.delete(key);
    }
    const st = safetyCancelTimers.get(key);
    if (st) {
      clearTimeout(st);
      safetyCancelTimers.delete(key);
    }
    expandedRuns.delete(key);
    const entry = activeStreams.get(key);
    if (!entry) {
      renderActivityStrip();
      return;
    }
    if (entry.raf) {
      cancelAnimationFrame(entry.raf);
      entry.raf = 0;
    }
    if (entry.workRaf) {
      cancelAnimationFrame(entry.workRaf);
      entry.workRaf = 0;
    }
    entry.node.remove();
    activeStreams.delete(key);
    syncStreamBubblesBox();
    renderActivityStrip();
  };

  const clearAllStreams = () => {
    for (const t of routingRevealTimers.values()) {
      clearTimeout(t);
    }
    routingRevealTimers.clear();
    for (const t of safetyCancelTimers.values()) {
      clearTimeout(t);
    }
    safetyCancelTimers.clear();
    expandedRuns.clear();
    for (const key of Array.from(activeStreams.keys())) {
      clearStreamEntry(key);
    }
    renderActivityStrip();
  };

  const syncServerActiveRuns = (runsList) => {
    const list = Array.isArray(runsList) ? runsList : [];
    const seen = new Set();
    for (const r of list) {
      const k = streamKeyOf(r.topic_id);
      seen.add(k);
      const entry = ensureStreamEntry(k);
      const wasStopping = Boolean(entry.run && entry.run.stopping);
      const hadText = Boolean(entry.run && entry.run.has_text) || Boolean(entry.text && entry.text.trim().length > 0);
      if (typeof r.reasoning === "string" && r.reasoning.length > entry.reasoning.length) {
        entry.reasoning = r.reasoning;
      }
      if (Array.isArray(r.notes) && r.notes.length > entry.notes.length) {
        entry.notes = r.notes.slice();
      }
      entry.run = {
        ...entry.run,
        ...r,
        active_tools: Array.isArray(r.active_tools) ? r.active_tools : [],
        steps: Array.isArray(r.steps) ? r.steps : [],
        stopping: wasStopping,
        has_text: hadText,
      };
      if (entry.run.model || (entry.run.phase && entry.run.phase !== "routing") || entry.run.active_tools.length > 0 || entry.run.steps.length > 0 || entry.reasoning) {
        entry.routingRevealed = true;
      }
      refreshStreamEntry(entry);
    }
    for (const k of Array.from(activeStreams.keys())) {
      if (!seen.has(k)) {
        const cur = activeStreams.get(k);
        if (cur && cur.completing) {
          continue;
        }
        clearStreamEntry(k);
      }
    }
    syncStreamBubblesBox();
    renderActivityStrip();
  };

  const renderPendingFiles = () => {
    clear(attachListEl);
    attachListEl.classList.toggle("hidden", pendingFiles.length === 0);
    for (const f of pendingFiles) {
      const isImg = Boolean(f.is_image || (f.mime_type && String(f.mime_type).startsWith("image/")));
      const previewURL = `${f.url || `/v1/assistant/files/${f.id}`}?inline=1`;
      attachListEl.appendChild(
        el(
          "span",
          { className: "attach-chip mono small" },
          isImg ? el("img", { className: "attach-chip-thumb", src: previewURL, alt: f.name || "image" }) : null,
          el("span", { text: f.name }),
          el("button", {
            type: "button",
            className: "attach-chip-rm",
            "aria-label": `Remove ${f.name}`,
            text: "×",
            onclick: () => {
              pendingFiles = pendingFiles.filter((it) => it.id !== f.id);
              renderPendingFiles();
            },
          }),
        ),
      );
    }
  };

  const refreshWorkspaceCount = async () => {
    if (!sandboxEnabled || isEventsFeed) {
      return;
    }
    try {
      const res = await api("GET", `/v1/assistant/sandbox/files?channel=${encodeURIComponent(activeChannel)}`, undefined, { signal });
      const total = (Array.isArray(res.in) ? res.in.length : 0) + (Array.isArray(res.out) ? res.out.length : 0);
      const text = total > 0 ? String(total) : "";
      workBtnCount.textContent = text;
      workBtnCount.classList.toggle("hidden", total === 0);
      workMenuCount.textContent = text;
      workMenuCount.classList.toggle("hidden", total === 0);
    } catch {
      // Non-fatal workspace badge poll
    }
  };

  const uploadSelectedFiles = async (files) => {
    if (!files || files.length === 0) {
      return;
    }
    attachBtn.disabled = true;
    try {
      for (const file of files) {
        const fd = new FormData();
        fd.append("channel", activeChannel);
        if (focusedTopicID) {
          fd.append("topic_id", focusedTopicID);
        }
        fd.append("file", file);
        const resp = await fetch("/v1/assistant/files", { method: "POST", body: fd, credentials: "same-origin", signal });
        const data = await resp.json().catch(() => null);
        if (!resp.ok) {
          throw new Error((data && data.error) || `${resp.status} ${resp.statusText}`);
        }
        if (data && data.file) {
          pendingFiles.push(data.file);
        }
      }
      renderPendingFiles();
      void refreshWorkspaceCount();
    } catch (err) {
      if (err && err.name === "AbortError") {
        return;
      }
      toast(err.message, "error");
    } finally {
      attachBtn.disabled = false;
      fileInput.value = "";
    }
  };

  const renderSandboxModeChip = () => {
    clear(sandboxModeChipEl);
    if (sandboxMode === "auto" || !sandboxEnabled) {
      sandboxModeChipEl.classList.add("hidden");
      return;
    }
    sandboxModeChipEl.classList.remove("hidden");
    sandboxModeChipEl.append(
      el("span", { className: `badge ${sandboxMode === "force" ? "badge-info" : "badge-warn"}`, text: formatSandboxModeLabel(sandboxMode) }),
      el("button", {
        type: "button",
        className: "attach-chip-rm",
        "aria-label": "Reset sandbox mode to Auto",
        text: "×",
        onclick: () => {
          sandboxMode = "auto";
          renderSandboxModeChip();
        },
      }),
    );
  };

  const closeActionsMenu = () => {
    actionsMenuEl.classList.add("hidden");
    attachBtn.setAttribute("aria-expanded", "false");
  };

  const openVaultPickerModal = () => {
    const searchIn = el("input", { type: "search", placeholder: "Filter Obsidian vault files (PDF, CSV, images, notes)…" });
    const listEl = el("div", { className: "vault-picker-list stack" }, el("div", { className: "muted small", text: "Loading vault files…" }));
    const loadVaultFiles = async (q) => {
      try {
        const res = await api("GET", `/v1/assistant/vault/files?vault=all&limit=40&q=${encodeURIComponent(q || "")}`, undefined, { signal });
        const files = Array.isArray(res.files) ? res.files : [];
        clear(listEl);
        if (files.length === 0) {
          listEl.appendChild(el("div", { className: "muted small", text: "No matching files found." }));
          return;
        }
        for (const vf of files) {
          listEl.appendChild(
            el(
              "button",
              {
                type: "button",
                className: "vault-picker-item",
                onclick: async () => {
                  try {
                    const imp = await api("POST", "/v1/assistant/sandbox/vault-import", {
                      channel: activeChannel,
                      topic_id: focusedTopicID || "",
                      vault: vf.vault || "agent",
                      vault_path: vf.path,
                    });
                    if (imp && imp.file) {
                      pendingFiles.push(imp.file);
                      renderPendingFiles();
                      void refreshWorkspaceCount();
                      toast(`Staged ${vf.name} to /work/in/`, "ok");
                    }
                    closeModal();
                  } catch (err) {
                    toast(err.message, "error");
                  }
                },
              },
              el("div", { className: "mono small", text: vf.path }),
              el("div", { className: "muted small", text: `${vf.vault || "agent"} · ${formatBytes(vf.size_bytes)} · ${vf.mime_type || "file"}` }),
            ),
          );
        }
      } catch (err) {
        clear(listEl);
        listEl.appendChild(el("div", { className: "muted small", text: err.message }));
      }
    };
    let searchTimer = null;
    searchIn.addEventListener("input", () => {
      clearTimeout(searchTimer);
      searchTimer = setTimeout(() => void loadVaultFiles(searchIn.value), 160);
    });
    openModal("Attach from Obsidian Vault", el("div", { className: "stack" }, searchIn, listEl));
    void loadVaultFiles("");
  };

  const stopVoiceRecording = () => {
    clearInterval(recTimer);
    recTimer = null;
    recChipEl.classList.add("hidden");
    clear(recChipEl);
    if (mediaRecorder && mediaRecorder.state !== "inactive") {
      try {
        mediaRecorder.stop();
      } catch {
        // ignore stop error
      }
    }
    if (mediaStream) {
      for (const tr of mediaStream.getTracks()) {
        tr.stop();
      }
      mediaStream = null;
    }
  };

  const toggleVoiceRecording = async () => {
    if (mediaRecorder && mediaRecorder.state === "recording") {
      stopVoiceRecording();
      return;
    }
    if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia || typeof MediaRecorder === "undefined") {
      toast("Voice recording is not supported in this browser", "warn");
      return;
    }
    try {
      mediaStream = await navigator.mediaDevices.getUserMedia({ audio: true });
      const chunks = [];
      const rec = new MediaRecorder(mediaStream);
      mediaRecorder = rec;
      recStartMs = Date.now();
      rec.ondataavailable = (ev) => {
        if (ev.data && ev.data.size > 0) {
          chunks.push(ev.data);
        }
      };
      rec.onstop = () => {
        const mime = rec.mimeType || "audio/webm";
        const ext = mime.includes("mp4") ? "m4a" : mime.includes("ogg") ? "ogg" : "webm";
        const blob = new Blob(chunks, { type: mime });
        mediaRecorder = null;
        if (blob.size > 0) {
          const f = new File([blob], `voice-note-${Date.now()}.${ext}`, { type: mime });
          void uploadSelectedFiles([f]);
        }
      };
      const renderRecChip = () => {
        const sec = Math.max(0, Math.floor((Date.now() - recStartMs) / 1000));
        clear(recChipEl);
        recChipEl.classList.remove("hidden");
        recChipEl.append(
          el("span", { className: "badge badge-danger", text: `● Recording ${sec}s` }),
          el("button", { type: "button", className: "btn btn-sm", text: "Stop & Attach", onclick: () => stopVoiceRecording() }),
        );
      };
      rec.start();
      renderRecChip();
      recTimer = setInterval(renderRecChip, 500);
    } catch (err) {
      stopVoiceRecording();
      toast(err.message || "Microphone access denied", "error");
    }
  };

  const renderActionsMenu = () => {
    clear(actionsMenuEl);
    actionsMenuEl.append(
      el("button", {
        type: "button",
        className: "composer-action-item",
        role: "menuitem",
        text: "📎 Upload file to /work/in/",
        onclick: () => {
          closeActionsMenu();
          fileInput.click();
        },
      }),
      el("button", {
        type: "button",
        className: "composer-action-item",
        role: "menuitem",
        text: "🗂 Attach from Obsidian Vault…",
        onclick: () => {
          closeActionsMenu();
          openVaultPickerModal();
        },
      }),
    );
    if (sandboxEnabled) {
      actionsMenuEl.appendChild(
        el("button", {
          type: "button",
          className: "composer-action-item",
          role: "menuitem",
          text: `🧪 ${formatSandboxModeLabel(sandboxMode)} (click to cycle)`,
          onclick: () => {
            sandboxMode = nextSandboxMode(sandboxMode);
            renderSandboxModeChip();
            closeActionsMenu();
          },
        }),
      );
    }
    if (transcribeEnabled && navigator.mediaDevices && navigator.mediaDevices.getUserMedia && typeof MediaRecorder !== "undefined") {
      actionsMenuEl.appendChild(
        el("button", {
          type: "button",
          className: "composer-action-item",
          role: "menuitem",
          text: mediaRecorder && mediaRecorder.state === "recording" ? "⏹ Stop voice recording" : "🎙 Record voice note",
          onclick: () => {
            closeActionsMenu();
            void toggleVoiceRecording();
          },
        }),
      );
    }
  };

  const openWorkspaceModal = () =>
    openSandboxWorkspaceModal({
      activeChannel,
      focusedTopicID,
      channelTopics,
      fileInput,
      signal,
      onMutated: () => void refreshWorkspaceCount(),
      onFocusTopic: (tid) => {
        closeModal();
        void setFocusedTopic(tid);
      },
    });

  workBtn.addEventListener("click", () => void openWorkspaceModal());

  attachBtn.addEventListener("click", (ev) => {
    ev.stopPropagation();
    closeMoreMenu();
    const willOpen = actionsMenuEl.classList.contains("hidden");
    if (willOpen) {
      renderActionsMenu();
      actionsMenuEl.classList.remove("hidden");
      attachBtn.setAttribute("aria-expanded", "true");
    } else {
      closeActionsMenu();
    }
  });
  const onDocClickActions = (ev) => {
    if (!actionsMenuEl.classList.contains("hidden") && !actionsMenuEl.contains(ev.target) && ev.target !== attachBtn) {
      closeActionsMenu();
    }
    if (!moreMenuEl.classList.contains("hidden") && !moreWrap.contains(ev.target)) {
      closeMoreMenu();
    }
  };
  document.addEventListener("click", onDocClickActions);
  fileInput.addEventListener("change", () => uploadSelectedFiles(Array.from(fileInput.files || [])));
  inputEl.addEventListener("paste", (ev) => {
    const files = Array.from((ev.clipboardData && ev.clipboardData.files) || []);
    if (files.length > 0) {
      ev.preventDefault();
      uploadSelectedFiles(files);
    }
  });

  const resizeComposer = () => {
    const { height, overflowY } = computeComposerHeight(inputEl, 128);
    inputEl.style.height = height;
    inputEl.style.overflowY = overflowY;
  };
  inputEl.addEventListener("input", resizeComposer);

  const scrollMessagesToBottom = () => {
    msgListEl.scrollTop = msgListEl.scrollHeight;
  };

  const renderReplyChip = () => {
    clear(replyChipEl);
    if (!replyTarget) {
      replyChipEl.classList.add("hidden");
      return;
    }
    replyChipEl.classList.remove("hidden");
    replyChipEl.append(
      el("span", { className: "small muted", text: `Replying to ${replyTarget.label}: ${replyTarget.preview}` }),
      el("button", {
        type: "button",
        className: "attach-chip-rm",
        "aria-label": "Clear reply target",
        text: "×",
        onclick: () => {
          replyTarget = null;
          renderReplyChip();
        },
      }),
    );
  };

  const setReplyTarget = (msg) => {
    if (!msg) {
      replyTarget = null;
      renderReplyChip();
      return;
    }
    const top = msg.topic_id ? topicByID.get(msg.topic_id) : null;
    const label = top ? top.title : msg.role === "user" ? "your message" : "assistant";
    const preview = String(msg.content || "").replace(/\s+/g, " ").trim().slice(0, 60);
    replyTarget = { msgId: msg.id, topicId: msg.topic_id || "", label, preview };
    renderReplyChip();
    inputEl.focus();
  };

  const setFocusedTopic = async (topicID) => {
    focusedTopicID = topicID || "";
    if (focusedTopicID) {
      localStorage.setItem(`fleet_chat_topic:${activeChannel}`, focusedTopicID);
    } else {
      localStorage.removeItem(`fleet_chat_topic:${activeChannel}`);
    }
    clearDeepLinkHash();
    if (window.innerWidth <= 900) {
      topicsDrawer.setOpen(false);
    }
    syncFocusAndDrawerUI();
    syncModelSelectForActiveView();
    await loadChannelData({ forceScrollBottom: true });
  };

  const patchTopic = async (topicID, patch) => {
    try {
      await api("PATCH", `/v1/assistant/topics/${encodeURIComponent(topicID)}`, patch);
      if (patch.status && patch.status !== "ongoing" && focusedTopicID === topicID) {
        focusedTopicID = "";
        localStorage.removeItem(`fleet_chat_topic:${activeChannel}`);
      }
      await loadChannelData();
    } catch (err) {
      toast(err.message, "error");
    }
  };

  const openCreateTopicModal = () => {
    const titleIn = el("input", { type: "text", placeholder: "e.g. TLS cert renewal" });
    openModal(
      "New Topic",
      el(
        "div",
        { className: "stack" },
        field("Topic Title", titleIn),
        el("button", {
          type: "button",
          className: "btn btn-primary",
          text: "Create & Focus",
          onclick: async () => {
            try {
              const res = await api("POST", "/v1/assistant/topics", { channel: activeChannel, title: titleIn.value.trim() });
              closeModal();
              if (res && res.topic) {
                await setFocusedTopic(res.topic.id);
              } else {
                await loadChannelData();
              }
            } catch (err) {
              toast(err.message, "error");
            }
          },
        }),
      ),
    );
  };

  const mergeTopics = async (sourceID, targetID) => {
    if (!sourceID || !targetID || sourceID === targetID) {
      return;
    }
    try {
      const res = await api("POST", `/v1/assistant/topics/${encodeURIComponent(sourceID)}/merge`, {
        target_topic_id: targetID,
      });
      const merged = res && res.topic;
      if (focusedTopicID === sourceID) {
        focusedTopicID = (merged && merged.id) || targetID;
        localStorage.setItem(`fleet_chat_topic:${activeChannel}`, focusedTopicID);
      }
      toast(`Merged into "${(merged && merged.title) || targetID}"`, "ok");
      await loadChannelData();
    } catch (err) {
      toast(err.message, "error");
    }
  };

  const resolveTopicBySlugToken = (tok) => {
    const clean = String(tok || "").replace(/^\$/, "").trim().toLowerCase();
    if (!clean) {
      return null;
    }
    const exact = channelTopics.find((t) => String(t.slug || "").toLowerCase() === clean);
    if (exact) {
      return exact;
    }
    if (clean.length >= 3) {
      const prefixMatches = channelTopics.filter((t) => String(t.slug || "").toLowerCase().startsWith(clean));
      if (prefixMatches.length === 1) {
        return prefixMatches[0];
      }
    }
    return null;
  };

  const syncTopicsToggleUI = () => {
    const open = topicsDrawer.isOpen();
    shell.classList.toggle("topics-drawer-open", open);
    topicsBtn.classList.toggle("active", open);
    topicsBtn.setAttribute("aria-expanded", String(open));
    sessionsEdgeBtn.setAttribute(
      "aria-expanded",
      String(open && typeof topicsDrawer.getActiveTab === "function" && topicsDrawer.getActiveTab() === "sessions"),
    );
  };

  let sessionsListCache = null;
  let lastDrawerSummary = null;
  let lastTopicsNeeds = false;
  const syncDrawerCombinedBadge = () => {
    const activeTopics = isEventsFeed ? [] : channelTopics;
    lastTopicsNeeds = activeTopics.some(
      (t) => t && (t.status === "ongoing" || !t.status) && t.attention_state === "needs_user",
    );
    const summary = summarizeDrawerBadge({
      topics: activeTopics,
      sessions: sessionsListCache,
      overviewAgents: state.overview && state.overview.agents,
    });
    lastDrawerSummary = summary;
    topicsBtn.classList.remove("hidden");
    topicsBtnCount.textContent = summary.count > 0 ? String(summary.count) : "";
    topicsBtnCount.classList.toggle("hidden", summary.count === 0);
    if (summary.tone === "needs") {
      topicsBtnDot.className = "topic-dot topic-dot-needs";
    } else if (summary.tone === "running") {
      topicsBtnDot.className = "topic-dot topic-dot-running";
    } else if (summary.tone === "open") {
      topicsBtnDot.className = "topic-dot topic-dot-open";
    } else {
      topicsBtnDot.className = "topic-dot hidden";
    }
    sessionsEdgeCount.textContent = summary.sessionsCount > 0 ? String(summary.sessionsCount) : "";
    sessionsEdgeCount.classList.toggle("hidden", summary.sessionsCount === 0);
    sessionsEdgeBtn.classList.toggle("tone-needs", summary.sessionsTone === "needs");
    sessionsEdgeBtn.classList.toggle("tone-running", summary.sessionsTone === "running");
    if (summary.sessionsTone === "needs") {
      sessionsEdgeDot.className = "topic-dot topic-dot-needs";
    } else if (summary.sessionsTone === "running") {
      sessionsEdgeDot.className = "topic-dot topic-dot-running";
    } else if (summary.sessionsTone === "open") {
      sessionsEdgeDot.className = "topic-dot topic-dot-open";
    } else {
      sessionsEdgeDot.className = "topic-dot hidden";
    }
    topicsDrawer.setSessionsBadge({ count: summary.sessionsCount, tone: summary.sessionsTone });
  };

  const drawerPrefs = loadChatDrawerPrefs(
    typeof localStorage !== "undefined" ? localStorage : null,
    typeof window !== "undefined" ? window.innerWidth : 0,
  );

  const sessionsPane = createSessionsDrawerPane({
    signal,
    onAskInChat: async (ag) => {
      if (typeof window !== "undefined" && window.innerWidth <= 900) {
        topicsDrawer.setOpen(false);
        syncTopicsToggleUI();
      }
      await sendMessage(formatAskInChatPrompt(ag));
    },
    onBadgeChange: ({ sessions: latest }) => {
      sessionsListCache = latest;
      syncDrawerCombinedBadge();
    },
    onSpawnToggleChange: () => {
      topicsDrawer.syncActionState();
    },
  });

  const topicsDrawer = createTopicsDrawer({
    onFocusTopic: (tid) => void setFocusedTopic(tid),
    onCreateTopic: openCreateTopicModal,
    onToggleStatus: (t, nextStatus) => void patchTopic(t.id, { status: nextStatus }),
    onTogglePin: (t) => void patchTopic(t.id, { pinned: !t.pinned }),
    onStopTopic: (tid) => void cancelStreamRun(tid, null),
    onMergeTopic: (src, dst) => void mergeTopics(src.id, dst.id),
    onRenameTopic: (t, title) => void patchTopic(t.id, { title }),
    onClose: () => syncTopicsToggleUI(),
    sessionsPane,
    initialTab: drawerPrefs.tab,
    hideTopicsTab: isEventsFeed,
    onTabChange: (tab) => {
      saveChatDrawerTab(tab);
      syncTopicsToggleUI();
    },
    onOpenChange: (open) => saveChatDrawerOpen(open),
  });

  const syncFocusAndDrawerUI = () => {
    syncDrawerCombinedBadge();

    topicsDrawer.update({ channel: activeChannel, topics: channelTopics, focusedTopicID });
    if (state.activeChatTopic !== focusedTopicID) {
      state.activeChatTopic = focusedTopicID;
      syncWebPresence();
    }
    syncStreamBubblesBox();
    renderActivityStrip();

    clear(focusBar);
    const activeTop = focusedTopicID ? topicByID.get(focusedTopicID) : null;
    if (!activeTop) {
      applyTopicTone(focusBar, "");
      focusBar.classList.add("hidden");
      return;
    }
    applyTopicTone(focusBar, activeTop.id);
    focusBar.classList.remove("hidden");
    const isArchived = activeTop.status === "archived" || activeTop.status === "done";
    focusBar.append(
      el(
        "div",
        { className: "actions-row topic-focus-left" },
        el("span", { className: topicDotClass(activeTop.attention_state) }),
        el("strong", { className: "small topic-focus-title", text: activeTop.title, title: activeTop.title }),
        el("code", { className: "inline-code small topic-focus-slug", text: `$${activeTop.slug}` }),
      ),
      el(
        "div",
        { className: "actions-row" },
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "All messages",
          onclick: () => void setFocusedTopic(""),
        }),
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: isArchived ? "Reopen" : "✓ Done",
          onclick: () => void patchTopic(activeTop.id, { status: isArchived ? "ongoing" : "done" }),
        }),
      ),
    );
  };

  topicsBtn.addEventListener("click", () => {
    if (!topicsDrawer.isOpen() && lastDrawerSummary && lastDrawerSummary.sessionsTone === "needs" && !lastTopicsNeeds) {
      topicsDrawer.setActiveTab("sessions");
      topicsDrawer.setOpen(true);
    } else {
      topicsDrawer.toggle();
    }
    syncTopicsToggleUI();
  });

  sessionsEdgeBtn.addEventListener("click", () => {
    topicsDrawer.setActiveTab("sessions");
    topicsDrawer.setOpen(true);
    syncTopicsToggleUI();
  });

  let pendingApprovals = [];
  const decidedApprovalIDs = new Set();
  const inFlightApprovalIDs = new Set();
  const trimApprovalSet = (set) => {
    while (set.size > 200) {
      const oldest = set.values().next().value;
      if (oldest === undefined) {
        break;
      }
      set.delete(oldest);
    }
  };
  let currentMessageCount = 0;
  let channelLoadSeq = 0;
  const updateGrantPill = (grant) => {
    if (!grant) {
      grantPill.classList.add("hidden");
      grantPill.textContent = "";
      syncStatusBarVisibility();
      return;
    }
    const cost = Number(grant.cost_usd || 0).toFixed(2);
    grantPill.textContent = `Frontier topic (${grant.turns_used || 0}/${grant.max_turns || 5} · $${cost}) ×`;
    grantPill.classList.remove("hidden");
    syncStatusBarVisibility();
  };
  const loadChannelData = async (opts = {}) => {
    const seq = ++channelLoadSeq;
    try {
      const qTopic = focusedTopicID ? `&topic_id=${encodeURIComponent(focusedTopicID)}` : "";
      const [msgRes, aprRes] = await Promise.all([
        api("GET", `/v1/assistant/messages?channel=${encodeURIComponent(activeChannel)}&limit=100${qTopic}`, undefined, { signal }),
        api("GET", `/v1/assistant/approvals?status=pending&channel=${encodeURIComponent(activeChannel)}&active_only=1&limit=50`, undefined, { signal }),
      ]);
      if (seq !== channelLoadSeq || (signal && signal.aborted)) {
        return;
      }
      channelTopics = Array.isArray(msgRes.topics) ? msgRes.topics : [];
      topicByID = new Map(channelTopics.map((t) => [t.id, t]));
      for (const [tid, pending] of pendingTopicModelPatch) {
        const top = topicByID.get(tid);
        if (top) {
          top.model = pending.model;
        }
      }
      if (focusedTopicID && !topicByID.has(focusedTopicID)) {
        focusedTopicID = "";
        localStorage.removeItem(`fleet_chat_topic:${activeChannel}`);
        clearDeepLinkHash();
        return loadChannelData(opts);
      }
      const allPending = (aprRes.approvals || []).filter((a) => a && a.channel_id === activeChannel && !decidedApprovalIDs.has(a.id));
      pendingApprovals = focusedTopicID ? allPending.filter((a) => a.topic_id === focusedTopicID || !a.topic_id) : allPending;
      syncFocusAndDrawerUI();
      syncModelSelectForActiveView();
      updateGrantPill(msgRes.grant || null);
      lastLoadedMsgs = msgRes.messages || [];
      for (const m of lastLoadedMsgs) {
        if (m && typeof m.id === "number") {
          confirmedSentMsgs.delete(m.id);
        }
      }
      for (const [cid, rec] of confirmedSentMsgs) {
        if (rec && rec.addedAtLoadSeq < seq) {
          confirmedSentMsgs.delete(cid);
        }
      }
      optimisticMsgs = optimisticMsgs.filter((opt) => !(opt._serverID && lastLoadedMsgs.some((m) => m.id === opt._serverID)));
      renderTranscript(opts);
      queuedCount = Number(msgRes.queued_count || 0);
      const serverRuns = Array.isArray(msgRes.active_runs) ? msgRes.active_runs : msgRes.active_run ? [msgRes.active_run] : [];
      syncServerActiveRuns(serverRuns);
      void refreshWorkspaceCount();
    } catch (err) {
      if ((err && err.name === "AbortError") || (signal && signal.aborted)) {
        return;
      }
      if (seq === channelLoadSeq) {
        toast(`Failed loading channel messages: ${err.message}`, "error");
      }
    }
  };
  grantPill.addEventListener("click", async () => {
    try {
      const q = focusedTopicID ? `?topic_id=${encodeURIComponent(focusedTopicID)}` : "";
      await api("DELETE", `/v1/assistant/channels/${encodeURIComponent(activeChannel)}/grant${q}`);
      toast("Frontier topic grant revoked", "info");
      await loadChannelData();
    } catch (err) {
      toast(err.message, "error");
    }
  });
  const retryWithFrontier = async (replaceMsgID, prompt, grantTopic) => {
    if (!prompt) {
      return;
    }
    try {
      await api("POST", `/v1/assistant/channels/${encodeURIComponent(activeChannel)}/retry-frontier`, {
        replace_message_id: typeof replaceMsgID === "number" ? replaceMsgID : 0,
        prompt,
        grant_topic: Boolean(grantTopic),
      });
    } catch (err) {
      toast(err.message, "error");
    }
  };

  const maxLoadedServerID = () => {
    let maxID = 0;
    for (const m of lastLoadedMsgs) {
      if (m && typeof m.id === "number" && m.id > maxID) {
        maxID = m.id;
      }
    }
    for (const cid of confirmedSentMsgs.keys()) {
      if (typeof cid === "number" && cid > maxID) {
        maxID = cid;
      }
    }
    return maxID;
  };

  const removeOptimisticMessage = (clientID) => {
    optimisticMsgs = optimisticMsgs.filter((m) => m._clientID !== clientID);
    renderTranscript({ skipScroll: true });
  };

  const dispatchOptimisticSend = async (optMsg, msgPayloadBase, needsLocation) => {
    let clientContext = msgPayloadBase.client_context || null;
    if (needsLocation) {
      try {
        const locFix = await acquireQuickLocationForSend();
        clientContext = buildClientContextPayload({
          optIn: loadLocationOptIn(),
          cached: locFix,
          precision: locationPrecision,
          timezone: browserTimezone(),
        });
      } catch {
        clientContext = buildClientContextPayload({ optIn: false, timezone: browserTimezone() });
      }
    }
    const msgPayload = { ...msgPayloadBase };
    if (clientContext) {
      msgPayload.client_context = clientContext;
    }
    try {
      const res = await api("POST", "/v1/assistant/messages", msgPayload);
      const serverMsg = res && res.message;
      if (serverMsg && typeof serverMsg.id === "number" && serverMsg.id > 0) {
        optMsg._serverID = serverMsg.id;
        confirmedSentMsgs.set(serverMsg.id, { msg: serverMsg, addedAtLoadSeq: channelLoadSeq });
        optimisticMsgs = optimisticMsgs.filter((m) => m._clientID !== optMsg._clientID);
        renderTranscript({ forceScrollBottom: true });
      } else {
        optimisticMsgs = optimisticMsgs.filter((m) => m._clientID !== optMsg._clientID);
        await loadChannelData({ forceScrollBottom: true });
      }
    } catch (err) {
      optMsg._sendState = "failed";
      optMsg._sendError = (err && err.message) || "Failed to send";
      optMsg._retryPayload = msgPayload;
      renderTranscript({ skipScroll: true });
      toast(optMsg._sendError, "error");
    }
  };

  const retryOptimisticMessage = async (optMsg) => {
    if (!optMsg || optMsg._sendState === "pending") {
      return;
    }
    optMsg._sendState = "pending";
    optMsg._sendError = "";
    optMsg._afterMaxServerID = maxLoadedServerID();
    renderTranscript({ skipScroll: true });
    const payload = optMsg._retryPayload || {
      channel: optMsg.channel_id || activeChannel,
      content: optMsg.content || "",
      model: optMsg._retryModel || modelSelect.value,
      file_ids: optMsg._retryFileIDs || [],
      topic_id: optMsg.topic_id || "",
      reply_to_id: optMsg.reply_to_id || 0,
    };
    await dispatchOptimisticSend(optMsg, payload, !optMsg._retryPayload);
  };

  const sendMessage = async (overrideText = null) => {
    const isComposer = overrideText === null;
    const prevRaw = isComposer ? inputEl.value : "";
    const prevFiles = isComposer ? pendingFiles.slice() : [];
    const prevReply = isComposer ? replyTarget : null;
    const text = (isComposer ? prevRaw : String(overrideText)).trim();
    const fileIDs = isComposer ? prevFiles.map((f) => f.id) : [];
    if (!text && fileIDs.length === 0) {
      return;
    }
    const mergeCmd = parseSlashMerge(text);
    if (mergeCmd) {
      const srcTop = mergeCmd.sourceSlug
        ? resolveTopicBySlugToken(mergeCmd.sourceSlug)
        : topicByID.get(focusedTopicID || (prevReply && prevReply.topicId) || "");
      const dstTop = resolveTopicBySlugToken(mergeCmd.targetSlug);
      if (!srcTop || !dstTop) {
        toast("Usage: /merge $source $target (or focus/reply to source and use /merge $target)", "warn");
        return;
      }
      if (isComposer) {
        inputEl.value = "";
        replyTarget = null;
        renderReplyChip();
        hideAutocomplete();
        resizeComposer();
      }
      await mergeTopics(srcTop.id, dstTop.id);
      return;
    }
    if (isComposer) {
      inputEl.value = "";
      pendingFiles = [];
      replyTarget = null;
      renderPendingFiles();
      renderReplyChip();
      hideAutocomplete();
      resizeComposer();
    }
    const targetTopicID = focusedTopicID || (prevReply && prevReply.topicId) || "";
    const targetReplyToID = (prevReply && prevReply.msgId) || 0;
    const clientID = `opt-${++optimisticSeq}-${Date.now()}`;
    const optFiles = prevFiles.map((f) => ({
      ...f,
      url: f.url || `/v1/assistant/files/${f.id}`,
    }));
    const optMsg = {
      id: clientID,
      _clientID: clientID,
      _sendState: "pending",
      _sendError: "",
      _afterMaxServerID: maxLoadedServerID(),
      _retryFileIDs: fileIDs,
      _retryModel: modelSelect.value,
      role: "user",
      channel_id: activeChannel,
      topic_id: targetTopicID,
      reply_to_id: targetReplyToID,
      content: text,
      source: "web",
      created_at: new Date().toISOString(),
      widgets: optFiles.length > 0 ? [{ kind: "files", data: { files: optFiles } }] : undefined,
    };
    optimisticMsgs = [...optimisticMsgs, optMsg];
    renderTranscript({ forceScrollBottom: true });

    const msgPayloadBase = {
      channel: activeChannel,
      content: text,
      model: modelSelect.value,
      file_ids: fileIDs,
      topic_id: targetTopicID,
      reply_to_id: targetReplyToID,
    };
    if (sandboxMode !== "auto") {
      msgPayloadBase.sandbox_mode = sandboxMode;
    }
    await dispatchOptimisticSend(optMsg, msgPayloadBase, true);
  };

  let openPopoverCleanup = null;
  const closeTopicPopover = () => {
    if (openPopoverCleanup) {
      openPopoverCleanup();
      openPopoverCleanup = null;
    }
  };

  const openMoveTopicModal = (m) => {
    const { ongoing, archived } = sortTopicsForDrawer(channelTopics);
    const choices = [...ongoing, ...archived].filter((t) => t.id !== m.topic_id);
    if (choices.length === 0) {
      toast("No other topics in this channel yet — splitting into a new topic", "info");
      void reassignMessage(m.id, "", true);
      return;
    }
    const sel = el(
      "select",
      null,
      ...choices.map((t) => el("option", { value: t.id, text: `${t.title} ($${t.slug})` })),
    );
    openModal(
      "Move Message to Topic",
      el(
        "div",
        { className: "stack" },
        field("Destination Topic", sel),
        el("button", {
          type: "button",
          className: "btn btn-primary",
          text: "Move",
          onclick: async () => {
            closeModal();
            await reassignMessage(m.id, sel.value, false);
          },
        }),
      ),
    );
  };

  const reassignMessage = async (msgID, topicID, split) => {
    try {
      const res = await api("POST", `/v1/assistant/messages/${encodeURIComponent(msgID)}/topic`, {
        topic_id: topicID || "",
        split: Boolean(split),
      });
      toast(split ? `Split into "${(res.topic && res.topic.title) || "new topic"}"` : "Moved message to topic", "ok");
      await loadChannelData();
    } catch (err) {
      toast(err.message, "error");
    }
  };

  const openMessageTopicPopover = (anchorBtn, m, top) => {
    closeTopicPopover();
    const overrideTone = loadTopicToneOverride(top.id);
    const activeTone = resolveTopicTone(top.id);
    const applySelectedTone = (toneOrNull) => {
      saveTopicToneOverride(top.id, toneOrNull);
      closeTopicPopover();
      syncFocusAndDrawerUI();
      for (const entry of activeStreams.values()) {
        renderStreamWorkAndHeader(entry);
      }
      renderTranscript({ skipScroll: true });
    };
    const pop = el(
      "div",
      { className: "topic-popover" },
      el("button", {
        type: "button",
        className: "topic-popover-item",
        text: focusedTopicID === top.id ? "Show all messages" : "Focus this topic",
        onclick: () => {
          closeTopicPopover();
          void setFocusedTopic(focusedTopicID === top.id ? "" : top.id);
        },
      }),
      el("button", {
        type: "button",
        className: "topic-popover-item",
        text: "↩ Reply to message",
        onclick: () => {
          closeTopicPopover();
          setReplyTarget(m);
        },
      }),
      el("button", {
        type: "button",
        className: "topic-popover-item",
        text: "Move to another topic…",
        onclick: () => {
          closeTopicPopover();
          openMoveTopicModal(m);
        },
      }),
      el("button", {
        type: "button",
        className: "topic-popover-item",
        text: "Split into new topic",
        onclick: () => {
          closeTopicPopover();
          void reassignMessage(m.id, "", true);
        },
      }),
      el(
        "div",
        { className: "topic-popover-colors" },
        el(
          "div",
          { className: "topic-popover-colors-head" },
          el("span", { className: "small muted", text: "Topic color" }),
          el("button", {
            type: "button",
            className: `btn btn-sm topic-popover-auto${overrideTone < 0 ? " is-selected" : ""}`,
            text: "Auto",
            "aria-pressed": overrideTone < 0 ? "true" : "false",
            title: "Use deterministic automatic color",
            onclick: (ev) => {
              ev.stopPropagation();
              applySelectedTone(null);
            },
          }),
        ),
        el(
          "div",
          { className: "topic-popover-swatches", role: "group", "aria-label": "Topic color swatches" },
          ...TOPIC_COLOR_PALETTE.map((tone) =>
            el("button", {
              type: "button",
              className: `topic-color-swatch${activeTone === tone.id ? " is-selected" : ""}`,
              dataset: { topicTone: String(tone.id) },
              title: tone.label,
              "aria-label": `Topic color: ${tone.label}`,
              "aria-pressed": overrideTone === tone.id ? "true" : "false",
              onclick: (ev) => {
                ev.stopPropagation();
                applySelectedTone(tone.id);
              },
            }),
          ),
        ),
      ),
    );
    anchorBtn.parentElement.appendChild(pop);
    const onDocClick = (ev) => {
      if (!pop.contains(ev.target) && ev.target !== anchorBtn) {
        closeTopicPopover();
      }
    };
    const docTimer = setTimeout(() => document.addEventListener("click", onDocClick), 0);
    openPopoverCleanup = () => {
      clearTimeout(docTimer);
      document.removeEventListener("click", onDocClick);
      pop.remove();
    };
  };

  const renderedMsgs = new Map();
  const messageDOMKey = (m, i) => (m && m._clientID ? `client:${m._clientID}` : m && m.id !== undefined && m.id !== null ? `id:${m.id}` : `idx:${i}`);
  const buildMessageBubble = (m) => {
    const isUser = m.role === "user";
    const sendState = m._sendState || "";
    const hasHTMLWidget = Array.isArray(m.widgets) && m.widgets.some((w) => w && (w.kind === "html" || w.kind === "a2ui"));
    const stateClass = sendState === "pending" ? " chat-msg-pending" : sendState === "failed" ? " chat-msg-failed" : "";
    const bubble = el("div", {
      className: `chat-msg ${isUser ? "chat-msg-user" : "chat-msg-assistant"}${hasHTMLWidget ? " chat-msg-has-widget" : ""}${stateClass}`,
      dataset: m._clientID ? { clientMsgId: String(m._clientID) } : { msgId: String(m.id || "") },
    });
    const msgTopicID = !isEventsFeed && m.topic_id ? String(m.topic_id).trim() : "";
    if (!isUser && msgTopicID) {
      applyTopicTone(bubble, msgTopicID);
    }
    const top = m.topic_id ? topicByID.get(m.topic_id) : null;
    const topicPillEl =
      !isEventsFeed && top
        ? (() => {
            const pill = el(
              "button",
              {
                type: "button",
                className: "topic-pill",
                title: `${top.title || top.slug} ($${top.slug}) — click for topic actions`,
                onclick: (ev) => {
                  ev.stopPropagation();
                  openMessageTopicPopover(pill, m, top);
                },
              },
              el("span", { className: topicDotClass(top.attention_state) }),
              el("span", { className: "topic-pill-title", text: top.title || top.slug }),
            );
            applyTopicTone(pill, top.id);
            return pill;
          })()
        : null;
    const replyBtn =
      !isEventsFeed && !sendState && typeof m.id === "number" && m.id > 0
        ? el("button", {
            type: "button",
            className: "chat-reply-btn",
            text: "↩",
            title: "Reply to this message",
            "aria-label": "Reply to message",
            onclick: () => setReplyTarget(m),
          })
        : null;

    if (isUser) {
      if (!isEventsFeed && (topicPillEl || m.source === "split")) {
        const head = el("div", { className: "chat-msg-head" });
        head.appendChild(topicPillEl || el("span"));
        if (m.source === "split") {
          head.appendChild(el("span", { className: "small muted topic-split-origin", text: "↳ split" }));
        }
        bubble.appendChild(head);
      }
    } else {
      const modelLabel = m.model ? shortModelName(m.model) : "Assistant";
      const timeLabel = formatMessageTime(m && m.created_at);
      const hasCopyText = Boolean(m.content && String(m.content).trim().length > 0);
      const copyBtn = hasCopyText
        ? el(
            "button",
            {
              type: "button",
              className: "chat-doc-action-btn chat-copy-btn",
              title: "Copy message",
              "aria-label": "Copy message",
              onclick: (ev) => {
                ev.stopPropagation();
                copyText(m.content || "", copyBtn);
              },
            },
            svgIcon(["M8 8h10v12H8z", "M6 16H5a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1"], "chat-doc-action-icon"),
          )
        : null;
      const metaEl = el(
        "div",
        { className: "chat-doc-meta" },
        el("span", { className: "chat-doc-model mono", text: modelLabel }),
        topicPillEl,
        m.source === "split" ? el("span", { className: "small muted topic-split-origin", text: "↳ split" }) : null,
      );
      const actionsEl = el(
        "div",
        { className: "chat-doc-actions" },
        timeLabel ? el("span", { className: "chat-doc-time muted", text: timeLabel }) : null,
        copyBtn,
        replyBtn,
      );
      bubble.appendChild(el("div", { className: "chat-doc-head" }, metaEl, actionsEl));
    }

    if (m.reply_to_id > 0) {
      const parent = msgByID.get(m.reply_to_id);
      if (parent) {
        const snippet = String(parent.content || "").replace(/\s+/g, " ").trim().slice(0, 72);
        bubble.appendChild(
          el("button", {
            type: "button",
            className: "reply-quote",
            text: `↩ "${snippet}${snippet.length >= 72 ? "…" : ""}"`,
            onclick: () => {
              const targetEl = msgItemsEl.querySelector(`[data-msg-id="${m.reply_to_id}"]`);
              if (targetEl) {
                scrollMessageIntoContainer(msgListEl, targetEl, { behavior: "smooth" });
                targetEl.classList.add("chat-msg-highlight");
                setTimeout(() => targetEl.classList.remove("chat-msg-highlight"), 1400);
              }
            },
          }),
        );
      }
    }

    const widgets = Array.isArray(m.widgets) ? m.widgets : [];
    const otherWidgets = [];
    let workSteps = [];
    const workSandboxRuns = [];
    let workReasoning = "";
    let workNotes = [];
    for (let wi = 0; wi < widgets.length; wi++) {
      const w = widgets[wi];
      if (!w) {
        continue;
      }
      const wKind = String(w.kind || "").toLowerCase();
      let wData = w.data || {};
      if (typeof wData === "string") {
        try {
          const parsed = JSON.parse(wData);
          if (parsed && typeof parsed === "object") {
            wData = parsed;
          }
        } catch {
          // keep string
        }
      }
      if (!isUser && wKind === "tool_steps") {
        if (Array.isArray(wData.steps)) {
          workSteps = workSteps.concat(wData.steps);
        }
        if (typeof wData.reasoning === "string" && wData.reasoning.trim()) {
          workReasoning = workReasoning ? `${workReasoning}\n\n${wData.reasoning}` : wData.reasoning;
        }
        if (Array.isArray(wData.notes)) {
          workNotes = workNotes.concat(wData.notes);
        }
        continue;
      }
      if (!isUser && wKind === "sandbox_run" && wData && typeof wData === "object") {
        workSandboxRuns.push({ data: wData, title: w.title || "" });
        continue;
      }
      if (!isUser && wKind === "reasoning") {
        const rText = typeof wData === "string" ? wData : wData.text || wData.reasoning || "";
        if (rText && String(rText).trim()) {
          workReasoning = workReasoning ? `${workReasoning}\n\n${rText}` : String(rText);
        }
        continue;
      }
      otherWidgets.push({ widget: w, index: wi });
    }

    if (!isUser && (workSteps.length > 0 || workSandboxRuns.length > 0 || workReasoning.trim() || workNotes.length > 0)) {
      const timelineNode = renderWorkTimeline({
        steps: workSteps,
        sandboxRuns: workSandboxRuns,
        renderSandboxRun: renderSandboxRunCard,
        reasoning: workReasoning,
        notes: workNotes,
        visibility: detailVisibility,
        open: false,
      });
      if (timelineNode) {
        bubble.appendChild(timelineNode);
      }
    }

    if (isUser || String(m.content || "").trim().length > 0) {
      bubble.appendChild(renderMarkdownDOM(m.content));
    }

    if (otherWidgets.length > 0) {
      const msgTopic = m.topic_id ? topicByID.get(m.topic_id) : null;
      const canDismissTopic = Boolean(
        m.topic_id &&
          (!msgTopic || msgTopic.status === "ongoing") &&
          (Boolean(msgTopic && msgTopic.needs_user) || activeChannel === "fleet-ops" || activeChannel === "briefing"),
      );
      const onDismissTopic = canDismissTopic ? () => void patchTopic(m.topic_id, { status: "done" }) : null;
      const onTopicWidgetAction = (action, idA, idB) => {
        if (action === "focus") {
          void setFocusedTopic(idA || "");
        } else if (action === "merge") {
          void mergeTopics(idA, idB);
        }
      };
      for (const entry of otherWidgets) {
        const wNode = renderWidgetNode(
          entry.widget,
          (act) => void handleWidgetAction(act),
          retryWithFrontier,
          m.id,
          onTopicWidgetAction,
          (followUp) => openLocationModal(followUp),
          onDismissTopic,
          { channelID: activeChannel, msgID: m.id || 0, widgetIndex: entry.index },
        );
        if (wNode) {
          bubble.appendChild(wNode);
        }
      }
    }
    const footer = formatMessageFooter(m, { includeIdentity: isUser });
    if (isUser) {
      if (m._sendState === "pending") {
        bubble.appendChild(
          el(
            "div",
            { className: "chat-msg-foot-row" },
            el("div", { className: "chat-msg-footer chat-msg-send-status mono", text: "Sending…" }),
          ),
        );
      } else if (m._sendState === "failed") {
        const failLabel = m._sendError ? `Failed: ${m._sendError}` : "Failed to send";
        bubble.appendChild(
          el(
            "div",
            { className: "chat-msg-foot-row chat-msg-fail-row" },
            el("div", { className: "chat-msg-footer chat-msg-send-status chat-msg-send-failed mono", text: failLabel, title: failLabel }),
            el(
              "div",
              { className: "chat-msg-fail-actions" },
              el("button", {
                type: "button",
                className: "btn btn-sm chat-msg-fail-btn",
                text: "Retry",
                onclick: () => void retryOptimisticMessage(m),
              }),
              el("button", {
                type: "button",
                className: "btn btn-sm btn-ghost chat-msg-fail-btn",
                text: "Remove",
                onclick: () => removeOptimisticMessage(m._clientID),
              }),
            ),
          ),
        );
      } else if (footer || replyBtn) {
        bubble.appendChild(
          el(
            "div",
            { className: "chat-msg-foot-row" },
            footer ? el("div", { className: "chat-msg-footer mono", text: footer }) : null,
            replyBtn,
          ),
        );
      }
    } else if (footer) {
      bubble.appendChild(
        el(
          "div",
          { className: "chat-msg-foot-row" },
          el("div", { className: "chat-msg-footer mono", text: footer }),
        ),
      );
    }
    return bubble;
  };
  const messageRenderKey = (m) => {
    const top = m.topic_id ? topicByID.get(m.topic_id) : null;
    return JSON.stringify([
      m.role || "",
      m.content || "",
      m.topic_id || "",
      m.reply_to_id || 0,
      m.source || "",
      m.created_at || "",
      m._sendState || "",
      m._sendError || "",
      top ? `${top.title}:${top.attention_state}:${top.status}:${Boolean(top.needs_user)}` : "",
      !isEventsFeed && m.topic_id ? resolveTopicTone(m.topic_id) : -1,
      m.model || "",
      m.prompt_tokens || 0,
      m.cached_tokens || 0,
      m.completion_tokens || 0,
      m.cost_usd || 0,
      m.widgets || null,
      detailVisibility,
    ]);
  };

  const renderApprovalsBox = () => {
    emptyBox.classList.toggle("hidden", currentMessageCount > 0 || pendingApprovals.length > 0);
    clear(approvalsBox);
    approvalsBox.classList.toggle("hidden", pendingApprovals.length === 0);
    for (const apr of pendingApprovals) {
      const card = renderApprovalCard(apr, loadChannelData, {
        isDeciding: inFlightApprovalIDs.has(apr.id),
        onDecideStart: (id) => {
          if (id) {
            inFlightApprovalIDs.add(id);
          }
        },
        onDecideCancel: (id) => {
          if (id) {
            inFlightApprovalIDs.delete(id);
          }
        },
        onDismiss: (id) => dismissPendingApproval(id),
      });
      if (apr.topic_id) {
        const top = topicByID.get(apr.topic_id);
        if (top) {
          applyTopicTone(card, top.id);
          const head = card.querySelector(".approval-head");
          if (head) {
            const topBadge = badge(`$${top.slug}`, "info");
            topBadge.classList.add("topic-approval-badge");
            applyTopicTone(topBadge, top.id);
            head.appendChild(topBadge);
          }
        }
      }
      approvalsBox.appendChild(card);
    }
  };

  const dismissPendingApproval = (approvalID) => {
    const cleanID = String(approvalID || "").trim();
    if (!cleanID) {
      return false;
    }
    decidedApprovalIDs.add(cleanID);
    inFlightApprovalIDs.delete(cleanID);
    trimApprovalSet(decidedApprovalIDs);
    const prevLen = pendingApprovals.length;
    pendingApprovals = pendingApprovals.filter((a) => a && a.id !== cleanID);
    if (pendingApprovals.length !== prevLen) {
      renderApprovalsBox();
      emitVisibleChatReceipts();
      return true;
    }
    return false;
  };

  const renderMessages = (messages, opts = {}) => {
    const wasEmpty = renderedMsgs.size === 0;
    const shouldScroll = !opts.skipScroll && (Boolean(opts.forceScrollBottom) || wasEmpty || isNearBottom(msgListEl));
    currentMessageCount = messages.length;
    msgItemsEl.classList.toggle("hidden", messages.length === 0);

    reconcileMessageNodes(
      msgItemsEl,
      renderedMsgs,
      messages,
      messageDOMKey,
      messageRenderKey,
      (m) => buildMessageBubble(m),
    );
    for (let i = 0; i < messages.length; i++) {
      const m = messages[i];
      const id = messageDOMKey(m, i);
      const rec = renderedMsgs.get(id);
      if (!rec) {
        continue;
      }
      const prev = i > 0 ? messages[i - 1] : null;
      const next = i + 1 < messages.length ? messages[i + 1] : null;
      const samePrev = Boolean(prev && prev.role === m.role);
      const sameNext = Boolean(next && next.role === m.role);
      rec.node.classList.toggle("chat-msg-first", !samePrev);
      rec.node.classList.toggle("chat-msg-cont", samePrev);
      rec.node.classList.toggle("chat-msg-tail", !sameNext);
    }

    renderApprovalsBox();
    if (shouldScroll) {
      scrollMessagesToBottom();
    }
    emitVisibleChatReceipts();
  };

  const emitVisibleChatReceipts = () => {
    if (!isUserActivelyViewing() || isEventsFeed) {
      return;
    }
    const approvalIDs = pendingApprovals.map((a) => a && a.id).filter(Boolean);
    if (focusedTopicID) {
      const merged = mergeChatMessages(lastLoadedMsgs, optimisticMsgs, confirmedSentMsgs, focusedTopicID);
      const messageIDs = merged.filter((m) => typeof m.id === "number" && m.id > 0).map((m) => m.id);
      if (messageIDs.length === 0 && approvalIDs.length === 0) {
        return;
      }
      void sendReadReceipt({
        channelID: activeChannel,
        topicID: focusedTopicID,
        messageIDs,
        approvalIDs,
      });
      return;
    }
    let upToMessageID = 0;
    for (const m of lastLoadedMsgs) {
      if (m && typeof m.id === "number" && m.id > upToMessageID) {
        upToMessageID = m.id;
      }
    }
    if (upToMessageID <= 0 && approvalIDs.length === 0) {
      return;
    }
    void sendReadReceipt({
      channelID: activeChannel,
      upToMessageID,
      approvalIDs,
    });
  };

  const renderTranscript = (opts = {}) => {
    const merged = mergeChatMessages(lastLoadedMsgs, optimisticMsgs, confirmedSentMsgs, focusedTopicID);
    msgByID = new Map(merged.filter((m) => typeof m.id === "number" && m.id > 0).map((m) => [m.id, m]));
    renderMessages(merged, opts);
  };

  // --- `$topic` Autocomplete ---
  let acState = null;
  let acItems = [];
  let acIndex = 0;

  const hideAutocomplete = () => {
    acState = null;
    acItems = [];
    acIndex = 0;
    clear(acBox);
    acBox.classList.add("hidden");
  };

  const applyAutocompleteItem = (topic) => {
    if (!acState || !topic) {
      return;
    }
    const val = inputEl.value;
    const insert = `$${topic.slug} `;
    const nextVal = val.slice(0, acState.start) + insert + val.slice(acState.end);
    inputEl.value = nextVal;
    const caret = acState.start + insert.length;
    inputEl.setSelectionRange(caret, caret);
    hideAutocomplete();
    resizeComposer();
    inputEl.focus();
  };

  const renderAutocomplete = () => {
    if (!acState) {
      hideAutocomplete();
      return;
    }
    const { ongoing, archived } = filterTopicsForAutocomplete(channelTopics, acState.query);
    acItems = [...ongoing.slice(0, 8), ...archived.slice(0, 4)];
    if (acItems.length === 0) {
      hideAutocomplete();
      return;
    }
    if (acIndex >= acItems.length) {
      acIndex = 0;
    }
    clear(acBox);
    acBox.classList.remove("hidden");
    let renderedArchivedDivider = false;
    acItems.forEach((t, idx) => {
      if (t.status && t.status !== "ongoing" && !renderedArchivedDivider) {
        renderedArchivedDivider = true;
        acBox.appendChild(el("div", { className: "topic-ac-divider small muted", text: "Archived & done (resurfaces on select)" }));
      }
      const row = el(
        "button",
        {
          type: "button",
          role: "option",
          className: `topic-ac-item${idx === acIndex ? " active" : ""}`,
          "aria-selected": idx === acIndex ? "true" : "false",
          onmousedown: (ev) => {
            ev.preventDefault();
            applyAutocompleteItem(t);
          },
        },
        el("span", { className: topicDotClass(t.attention_state) }),
        el("code", { className: "inline-code small", text: `$${t.slug}` }),
        el("span", { className: "topic-ac-title", text: t.title || "" }),
      );
      applyTopicTone(row, t.id);
      acBox.appendChild(row);
    });
  };

  const updateAutocompleteFromCaret = () => {
    if (isEventsFeed || channelTopics.length === 0) {
      hideAutocomplete();
      return;
    }
    const trig = findTopicTrigger(inputEl.value, inputEl.selectionStart);
    if (!trig) {
      hideAutocomplete();
      return;
    }
    acState = trig;
    renderAutocomplete();
  };

  inputEl.addEventListener("input", updateAutocompleteFromCaret);
  inputEl.addEventListener("click", updateAutocompleteFromCaret);
  sendBtn.addEventListener("click", () => sendMessage(null));
  inputEl.addEventListener("keydown", (ev) => {
    const action = classifyChatComposerKey(ev, { autocompleteOpen: Boolean(acState && acItems.length > 0) });
    if (action === "ac_next") {
      ev.preventDefault();
      acIndex = (acIndex + 1) % acItems.length;
      renderAutocomplete();
    } else if (action === "ac_prev") {
      ev.preventDefault();
      acIndex = (acIndex - 1 + acItems.length) % acItems.length;
      renderAutocomplete();
    } else if (action === "ac_apply") {
      ev.preventDefault();
      applyAutocompleteItem(acItems[acIndex]);
    } else if (action === "ac_close") {
      ev.preventDefault();
      hideAutocomplete();
    } else if (action === "newline") {
      if (acState) {
        hideAutocomplete();
      }
    } else if (action === "send") {
      ev.preventDefault();
      sendMessage(null);
    }
  });

  const topbar = el(
    "header",
    { className: "chat-topbar" },
    el(
      "div",
      { className: "chat-topbar-left" },
      el(
        "button",
        {
          type: "button",
          className: "btn btn-sm btn-ghost chat-menu-btn",
          "aria-label": "Open Fleet menu",
          title: "Open Fleet menu",
          onclick: () => ctx.openMenu && ctx.openMenu(),
        },
        svgIcon(["M4 6h16", "M4 12h16", "M4 18h16"], "chat-topbar-icon"),
      ),
      channelSelect,
      statusDot,
    ),
    el(
      "div",
      { className: "chat-topbar-right" },
      topicsBtn,
      workBtn,
      el(
        "button",
        {
          type: "button",
          className: "btn btn-sm btn-ghost chat-topbar-btn chat-new-btn",
          title: "Clear this chat thread & start fresh context (long-term memory stays intact)",
          "aria-label": "New Chat",
          onclick: async () => {
            try {
              await api("POST", `/v1/assistant/channels/${encodeURIComponent(activeChannel)}/reset`, { clear_history: true });
              optimisticMsgs = [];
              confirmedSentMsgs.clear();
              clearAllStreams();
              focusedTopicID = "";
              localStorage.removeItem(`fleet_chat_topic:${activeChannel}`);
              await loadChannelData();
              toast("Chat cleared — long-term memory preserved", "ok");
            } catch (err) {
              toast(err.message, "error");
            }
          },
        },
        svgIcon(["M12 5v14", "M5 12h14"], "chat-topbar-icon"),
        el("span", { className: "chat-btn-label", text: "New Chat" }),
      ),
      moreWrap,
    ),
  );

  const composerBox = el(
    "div",
    { className: "chat-composer" },
    el(
      "div",
      { className: "chat-composer-inner" },
      acBox,
      actionsMenuEl,
      activityStripEl,
      sandboxModeChipEl,
      recChipEl,
      replyChipEl,
      attachListEl,
      fileInput,
      el(
        "div",
        { className: "chat-composer-row" },
        attachBtn,
        locBtn,
        inputEl,
        sendBtn,
      ),
    ),
  );
  composerBox.addEventListener("dragover", (ev) => {
    ev.preventDefault();
  });
  composerBox.addEventListener("drop", (ev) => {
    ev.preventDefault();
    const files = Array.from((ev.dataTransfer && ev.dataTransfer.files) || []);
    if (files.length > 0) {
      uploadSelectedFiles(files);
    }
  });

  const shell = el(
    "div",
    { className: "chat-shell" },
    topbar,
    statusBar,
    focusBar,
    msgListEl,
    composerBox,
    sessionsEdgeBtn,
    topicsDrawer.backdropEl,
    topicsDrawer.drawerEl,
  );
  main.appendChild(shell);
  syncDrawerCombinedBadge();
  if (drawerPrefs.open) {
    topicsDrawer.setOpen(true);
    syncTopicsToggleUI();
  }

  await loadChannelData({ skipScroll: Boolean(parsedSub.msgId) });
  if (signal && signal.aborted) {
    return;
  }
  let jumpedToMsg = false;
  if (parsedSub.msgId) {
    const safeID = typeof CSS !== "undefined" && typeof CSS.escape === "function" ? CSS.escape(parsedSub.msgId) : parsedSub.msgId.replace(/"/g, '\\"');
    const targetEl = msgItemsEl.querySelector(`[data-msg-id="${safeID}"]`);
    if (targetEl) {
      jumpedToMsg = true;
      scrollMessageIntoContainer(msgListEl, targetEl, { behavior: "auto" });
      targetEl.classList.add("chat-msg-highlight");
      setTimeout(() => targetEl.classList.remove("chat-msg-highlight"), 2000);
    } else {
      scrollMessagesToBottom();
    }
    clearDeepLinkHash();
  }
  void fetchLocationStatus();

  const kbTimers = new Set();
  const syncViewport = (opts = {}) => {
    const vv = window.visualViewport;
    const vh = vv ? vv.height : window.innerHeight;
    const vt = vv ? vv.offsetTop : 0;
    const kbOpen = vv ? window.innerHeight - vv.height > 110 : false;
    const nearBottom = isNearBottom(msgListEl);
    document.documentElement.style.setProperty("--vvh", `${Math.round(vh)}px`);
    document.documentElement.style.setProperty("--vvt", `${Math.round(vt)}px`);
    document.documentElement.classList.toggle("kb-open", kbOpen);
    const ae = typeof document !== "undefined" ? document.activeElement : null;
    let inDrawer = false;
    let curNode = ae;
    while (curNode) {
      if (curNode === topicsDrawer.drawerEl) {
        inDrawer = true;
        break;
      }
      curNode = curNode.parentNode;
    }
    topicsDrawer.drawerEl.classList.toggle("drawer-kb-active", Boolean(kbOpen && topicsDrawer.isOpen() && inDrawer));
    if (kbOpen) {
      window.scrollTo(0, 0);
    }
    if (!opts.preserveScroll && (kbOpen || nearBottom)) {
      scrollMessagesToBottom();
    }
  };
  const onFocusInput = () => {
    syncViewport();
    for (const delay of [80, 260]) {
      const id = setTimeout(() => {
        kbTimers.delete(id);
        syncViewport();
        scrollMessagesToBottom();
      }, delay);
      kbTimers.add(id);
    }
  };
  syncViewport({ preserveScroll: jumpedToMsg });
  window.addEventListener("resize", syncViewport);
  inputEl.addEventListener("focus", onFocusInput);
  if (window.visualViewport) {
    window.visualViewport.addEventListener("resize", syncViewport);
    window.visualViewport.addEventListener("scroll", syncViewport);
  }

  const setStatus = (txt) => {
    const info = classifyStreamStatusDot(txt);
    statusDot.className = info.dotClass;
    statusDot.title = info.title;
    statusDot.setAttribute("aria-label", info.ariaLabel);
    if (info.bannerText) {
      connectionBannerPill.textContent = info.bannerText;
      connectionBannerPill.className = `badge badge-${info.bannerVariant || "warn"}`;
    } else {
      connectionBannerPill.textContent = "";
      connectionBannerPill.className = "badge hidden";
    }
    syncStatusBarVisibility();
  };
  if (state.sseStatus === "live") {
    setStatus("live");
  } else if (state.sseStatus === "reconnecting") {
    setStatus("reconnecting");
  } else {
    setStatus("connecting");
  }
  syncStatusBarVisibility();
  let channelAttentionTimer = null;
  const refreshChannelsNow = async () => {
    try {
      const res = await api("GET", "/v1/assistant/channels", undefined, { signal });
      if (signal && signal.aborted) {
        return;
      }
      renderChannelAttentionUI(res.channels || []);
    } catch {
      // non-fatal channel refresh
    }
  };
  const scheduleChannelAttentionRefresh = () => {
    if (channelAttentionTimer) {
      return;
    }
    channelAttentionTimer = setTimeout(() => {
      channelAttentionTimer = null;
      void refreshChannelsNow();
    }, 400);
  };

  let lastStreamStatus = state.sseStatus || "connecting";
  const onFleetSSE = (ev) => {
    const detail = ev.detail || {};
    const type = detail.type;
    const d = detail.payload || {};
    if (type === "status") {
      lastStreamStatus = d.status || "live";
      setStatus(lastStreamStatus, lastStreamStatus === "live" ? "ok" : "warn");
      return;
    }
    if (type === "ready") {
      const wasDisconnected = lastStreamStatus === "reconnecting" || lastStreamStatus === "disconnected" || lastStreamStatus === "offline";
      lastStreamStatus = "live";
      setStatus("live", "ok");
      if (wasDisconnected) {
        void loadChannelData();
        void refreshChannelsNow();
      }
      return;
    }
    if (type === "run_start") {
      if (d.channel_id !== activeChannel) {
        return;
      }
      const sd = d.data || {};
      const tid = streamKeyOf(d.topic_id || sd.topic_id);
      const entry = ensureStreamEntry(tid);
      if (entry.raf) {
        cancelAnimationFrame(entry.raf);
        entry.raf = 0;
      }
      const rt = routingRevealTimers.get(tid);
      if (rt) {
        clearTimeout(rt);
        routingRevealTimers.delete(tid);
      }
      entry.runSeq += 1;
      entry.completing = false;
      entry.text = "";
      entry.reasoning = "";
      entry.notes = [];
      entry.userToggledWork = null;
      entry.openToolIDs.clear();
      entry.routingRevealed = true;
      entry.bodyEl._streamRoot = null;
      clear(entry.bodyEl);
      entry.run = {
        topic_id: tid,
        model: sd.model || "",
        phase: sd.phase || "thinking",
        trigger_preview: sd.trigger_preview || entry.run.trigger_preview || "",
        started_at: sd.started_at || entry.run.started_at || new Date().toISOString(),
        grant_turn: sd.grant_turn || 0,
        grant_max_turns: sd.grant_max_turns || 5,
        round: 1,
        max_rounds: 60,
        tool_calls: 0,
        tool_name: "",
        active_tools: [],
        steps: [],
        stopping: false,
        has_text: false,
      };
      refreshStreamEntry(entry);
      if (isNearBottom(msgListEl)) {
        scrollMessagesToBottom();
      }
      return;
    }
    if (type === "tool_start") {
      if (d.channel_id === activeChannel) {
        const td = d.data || {};
        const tid = streamKeyOf(d.topic_id || td.topic_id);
        const entry = ensureStreamEntry(tid);
        entry.routingRevealed = true;
        const callID = td.call_id || `${td.name || "tool"}-${td.round || 0}-${td.tool_calls || 0}`;
        const prevActive = Array.isArray(entry.run.active_tools) ? entry.run.active_tools : [];
        const nextActive = prevActive.filter((a) => a.call_id !== callID);
        nextActive.push({
          call_id: callID,
          name: td.name || "tool",
          summary: td.summary || "",
          args_preview: td.args_preview || "",
          started_at: td.started_at || new Date().toISOString(),
        });
        entry.run = {
          ...entry.run,
          model: td.model || entry.run.model || "",
          phase: "tool",
          tool_name: td.name || "tool",
          round: td.round || entry.run.round || 0,
          max_rounds: td.max_rounds || entry.run.max_rounds || 60,
          tool_calls: td.tool_calls || (entry.run.tool_calls || 0) + 1,
          active_tools: nextActive,
        };
        const nearBottom = isNearBottom(msgListEl);
        refreshStreamEntry(entry);
        if (nearBottom) {
          scrollMessagesToBottom();
        }
      }
      return;
    }
    if (type === "tool_done") {
      if (d.channel_id === activeChannel) {
        const td = d.data || {};
        const tid = streamKeyOf(d.topic_id || td.topic_id);
        const entry = activeStreams.get(tid);
        if (entry) {
          const prevActive = Array.isArray(entry.run.active_tools) ? entry.run.active_tools : [];
          let nextActive = prevActive;
          if (td.call_id) {
            nextActive = prevActive.filter((a) => a.call_id !== td.call_id);
          } else if (td.name) {
            const idx = prevActive.findIndex((a) => a.name === td.name);
            if (idx >= 0) {
              nextActive = [...prevActive.slice(0, idx), ...prevActive.slice(idx + 1)];
            }
          }
          const prevSteps = Array.isArray(entry.run.steps) ? entry.run.steps : [];
          const stepObj = {
            call_id: td.call_id || "",
            name: td.name || "tool",
            summary: td.summary || "",
            args_preview: td.args_preview || "",
            output_preview: td.output_preview || "",
            status: td.status || "ok",
            duration_ms: td.duration_ms || 0,
            error: td.error || "",
            round: td.round || entry.run.round || 0,
          };
          const deduped = td.call_id ? prevSteps.filter((s) => s.call_id !== td.call_id) : prevSteps;
          const nextSteps = [...deduped, stepObj].slice(-40);
          entry.run = {
            ...entry.run,
            phase: nextActive.length > 0 ? "tool" : entry.run.has_text ? "streaming" : "thinking",
            tool_name: nextActive.length > 0 ? nextActive[0].name : "",
            round: td.round || entry.run.round,
            max_rounds: td.max_rounds || entry.run.max_rounds,
            tool_calls: td.tool_calls || entry.run.tool_calls,
            active_tools: nextActive,
            steps: nextSteps,
          };
          const nearBottom = isNearBottom(msgListEl);
          refreshStreamEntry(entry);
          if (nearBottom) {
            scrollMessagesToBottom();
          }
        }
      }
      return;
    }
    if (type === "code_approval_wait") {
      if (d.channel_id === activeChannel) {
        const td = d.data || {};
        const tid = streamKeyOf(d.topic_id || td.topic_id);
        const entry = activeStreams.get(tid);
        if (entry) {
          entry.run = {
            ...entry.run,
            phase: "approval",
            tool_name: td.tool_name || entry.run.tool_name || "action",
          };
          refreshStreamEntry(entry);
        }
      }
      return;
    }
    if (type === "reasoning_delta") {
      if (d.channel_id === activeChannel) {
        const td = d.data || {};
        const tid = streamKeyOf(d.topic_id || td.topic_id);
        const entry = ensureStreamEntry(tid);
        entry.routingRevealed = true;
        entry.reasoning += td.delta || "";
        if (!entry.run.has_text) {
          entry.run.phase = "thinking";
        }
        if (!entry.workRaf) {
          entry.workRaf = requestAnimationFrame(() => {
            entry.workRaf = 0;
            const nearBottom = isNearBottom(msgListEl);
            refreshStreamEntry(entry);
            if (nearBottom) {
              scrollMessagesToBottom();
            }
          });
        }
      }
      return;
    }
    if (type === "turn_round") {
      if (d.channel_id === activeChannel) {
        const td = d.data || {};
        const tid = streamKeyOf(d.topic_id || td.topic_id);
        const entry = activeStreams.get(tid);
        if (entry) {
          const note = String(td.note || entry.text || "").trim();
          if (note && entry.notes[entry.notes.length - 1] !== note) {
            entry.notes.push(note);
          }
          entry.text = "";
          entry.run.has_text = false;
          entry.bodyEl._streamRoot = null;
          clear(entry.bodyEl);
          refreshStreamEntry(entry);
        }
      }
      return;
    }
    if (type === "delta") {
      if (d.channel_id !== activeChannel) {
        return;
      }
      const td = d.data || {};
      const tid = streamKeyOf(d.topic_id || td.topic_id);
      const entry = ensureStreamEntry(tid);
      entry.routingRevealed = true;
      const hadText = Boolean(entry.run && entry.run.has_text);
      entry.text += td.delta || "";
      if (entry.text.trim().length > 0) {
        entry.run.phase = "streaming";
        entry.run.has_text = true;
      }
      if (!hadText && entry.run.has_text) {
        refreshStreamEntry(entry);
      } else {
        syncStreamBubblesBox();
        renderActivityStrip();
      }
      if (!entry.raf) {
        entry.raf = requestAnimationFrame(() => {
          entry.raf = 0;
          const nearBottom = isNearBottom(msgListEl);
          patchStreamingMarkdownDOM(entry.bodyEl, entry.text, { streaming: true });
          syncStreamBubblesBox();
          if (nearBottom) {
            scrollMessagesToBottom();
          }
        });
      }
      return;
    }
    if (type === "config_updated") {
      const enabled = Boolean(d.data && d.data.auto_approve);
      autoApprovePill.classList.toggle("hidden", !enabled);
      syncStatusBarVisibility();
      void fetchLocationStatus();
      return;
    }
    if (type === "location_updated") {
      serverLocationResolved = d.data || null;
      if (serverLocationResolved && serverLocationResolved.precision) {
        locationPrecision = serverLocationResolved.precision;
      }
      syncLocationButton();
      return;
    }
    if (type === "channels_updated") {
      void refreshChannelsNow();
      return;
    }
    if (type === "session_progress" || type === "attention_updated") {
      sessionsPane.handleSSE(type, d);
      syncDrawerCombinedBadge();
      if (type === "session_progress") {
        return;
      }
    }
    if (type === "topics_updated") {
      scheduleChannelAttentionRefresh();
      if (d.channel_id === activeChannel) {
        loadChannelData();
      }
      return;
    }
    if (type === "message_created" || type === "message_updated" || type === "messages_updated") {
      if (d.channel_id === activeChannel) {
        loadChannelData();
      }
      return;
    }
    if (type === "message" || type === "message_done" || type === "approval" || type === "approval_decided" || type === "channel_reset" || type === "grant_updated" || type === "run_cancelled" || type === "run_silent") {
      if (type === "approval" || type === "approval_decided") {
        scheduleChannelAttentionRefresh();
      }
      const decidedID = type === "approval_decided" && d.data && d.data.id ? String(d.data.id) : "";
      const dismissedLocally = decidedID ? dismissPendingApproval(decidedID) : false;
      if (type === "channel_reset" && d.channel_id === activeChannel) {
        for (const apr of pendingApprovals) {
          if (apr && apr.id) {
            decidedApprovalIDs.add(apr.id);
          }
        }
        trimApprovalSet(decidedApprovalIDs);
        inFlightApprovalIDs.clear();
        pendingApprovals = [];
        renderApprovalsBox();
      }
      if (d.channel_id === activeChannel || dismissedLocally) {
        const tid = streamKeyOf(d.topic_id || (d.data && d.data.topic_id));
        if (type === "message" || type === "message_done") {
          const curEntry = tid ? activeStreams.get(tid) : activeStreams.size === 1 ? Array.from(activeStreams.values())[0] : null;
          const targetKey = curEntry ? curEntry.key : tid;
          const expectedSeq = curEntry ? curEntry.runSeq : 0;
          if (curEntry) {
            curEntry.completing = true;
          }
          void loadChannelData().then(() => {
            if (curEntry) {
              const after = activeStreams.get(targetKey);
              if (after && after.runSeq === expectedSeq) {
                clearStreamEntry(targetKey);
              }
            }
          });
        } else {
          if (type === "channel_reset" || (!tid && activeStreams.size === 1)) {
            if (type === "channel_reset") {
              optimisticMsgs = [];
              confirmedSentMsgs.clear();
            }
            clearAllStreams();
          } else if (tid) {
            clearStreamEntry(tid);
          }
          void loadChannelData();
        }
      }
      return;
    }
    if (type === "error" && d.channel_id === activeChannel && d.data && d.data.error) {
      const tid = streamKeyOf(d.topic_id);
      if (tid) {
        clearStreamEntry(tid);
      } else {
        clearAllStreams();
      }
      toast(d.data.error, "error");
    }
  };
  const onOverviewUpdated = () => syncDrawerCombinedBadge();
  window.addEventListener("fleet-sse", onFleetSSE);
  window.addEventListener("fleet-user-active", emitVisibleChatReceipts);
  window.addEventListener("fleet-overview-updated", onOverviewUpdated);

  const handleWidgetAction = async (rawAction) => {
    const verdict = classifyWidgetAction(rawAction);
    if (verdict.kind === "empty") {
      return;
    }
    if (verdict.kind === "block") {
      toast(`Blocked privileged widget directive (${verdict.directive})`, "warn");
      return;
    }
    if (verdict.kind === "confirm") {
      const ok = await confirmDialog(
        "Confirm Widget Command",
        `A widget requested sending a slash command:\n\n${verdict.action}`,
        "Send Command",
        true,
      );
      if (!ok) {
        return;
      }
    }
    await sendMessage(verdict.action);
  };

  const onWindowMsg = (ev) => {
    if (!ev.data || typeof ev.data !== "object") {
      return;
    }
    const frame = findActiveWidgetFrame(msgListEl, ev.source);
    if (!frame) {
      return;
    }
    if (ev.data.type === "fleet-widget-ready") {
      if (typeof frame._fleetRender === "function") {
        frame._fleetRender();
      }
    } else if (ev.data.type === "fleet-widget-rendered") {
      if (typeof frame._fleetAck === "function") {
        frame._fleetAck();
      }
    } else if (ev.data.type === "fleet-widget-resize" && typeof ev.data.height === "number") {
      const nearBottom = isNearBottom(msgListEl, 120);
      frame.style.height = `${Math.min(Math.max(ev.data.height, 48), 640)}px`;
      if (nearBottom) {
        scrollMessagesToBottom();
      }
    } else if (ev.data.type === "fleet-widget-action" && ev.data.action) {
      if (!shouldHandleWidgetActionMessage(ev)) {
        return;
      }
      void handleWidgetAction(ev.data.action);
    } else if (ev.data.type === "fleet-widget-submit" || ev.data.jsonrpc === "2.0") {
      void handleWidgetBridgeMessage(ev, frame, {
        handleWidgetAction,
        getTheme: currentTheme,
        onResize: () => {
          if (isNearBottom(msgListEl, 120)) {
            scrollMessagesToBottom();
          }
        },
        callWidgetMCPTool: async (meta, toolName, toolArgs) => {
          const resp = await api("POST", "/v1/assistant/widget/mcp-call", {
            channel_id: meta.channelID || activeChannel,
            message_id: meta.msgID || 0,
            widget_index: meta.widgetIndex || 0,
            tool_name: toolName,
            arguments: toolArgs || {},
          });
          return resp.result;
        },
      });
    }
  };
  window.addEventListener("message", onWindowMsg);

  const unsubOAuth = subscribeMCPOAuthDone((payload) => {
    const targetSrv = String(payload.server || "");
    for (const card of msgListEl.querySelectorAll("[data-mcp-oauth-server]")) {
      if ((!targetSrv || card.dataset.mcpOauthServer === targetSrv) && typeof card._onMCPOAuthDone === "function") {
        card._onMCPOAuthDone(payload);
      }
    }
  });

  const syncWidgetThemes = () => {
    const theme = currentTheme();
    for (const fr of msgListEl.querySelectorAll("iframe.gen-widget-frame")) {
      if (typeof fr._fleetSetTheme === "function") {
        fr._fleetSetTheme(theme);
      }
    }
  };
  window.addEventListener("fleet-theme-change", syncWidgetThemes);

  const onKeyShortcut = (ev) => {
    if (ev.key === "Escape") {
      if (!moreMenuEl.classList.contains("hidden")) {
        ev.preventDefault();
        closeMoreMenu();
        moreBtn.focus();
        return;
      }
      if (!actionsMenuEl.classList.contains("hidden")) {
        ev.preventDefault();
        closeActionsMenu();
        attachBtn.focus();
        return;
      }
    }
    if ((ev.metaKey || ev.ctrlKey) && ev.shiftKey && ev.key.toLowerCase() === "s") {
      ev.preventDefault();
      if (topicsDrawer.isOpen() && typeof topicsDrawer.getActiveTab === "function" && topicsDrawer.getActiveTab() === "sessions") {
        topicsDrawer.setOpen(false);
      } else {
        topicsDrawer.setActiveTab("sessions");
        topicsDrawer.setOpen(true);
      }
      syncTopicsToggleUI();
      return;
    }
    if ((ev.metaKey || ev.ctrlKey) && ev.key.toLowerCase() === "j") {
      ev.preventDefault();
      topicsDrawer.toggle();
      syncTopicsToggleUI();
    }
  };
  window.addEventListener("keydown", onKeyShortcut);

  const onFleetOnline = () => {
    void loadChannelData();
    void refreshChannelsNow();
  };
  window.addEventListener("fleet-online", onFleetOnline);

  state.routeCleanup = () => {
    if (channelAttentionTimer) {
      clearTimeout(channelAttentionTimer);
      channelAttentionTimer = null;
    }
    stopActivityTicker();
    stopVoiceRecording();
    sessionsPane.destroy();
    clearAllStreams();
    closeTopicPopover();
    unsubOAuth();
    document.removeEventListener("click", onDocClickActions);
    window.removeEventListener("keydown", onKeyShortcut);
    window.removeEventListener("fleet-sse", onFleetSSE);
    window.removeEventListener("fleet-user-active", emitVisibleChatReceipts);
    window.removeEventListener("fleet-overview-updated", onOverviewUpdated);
    window.removeEventListener("fleet-online", onFleetOnline);
    window.removeEventListener("message", onWindowMsg);
    window.removeEventListener("fleet-theme-change", syncWidgetThemes);
    window.removeEventListener("resize", syncViewport);
    inputEl.removeEventListener("focus", onFocusInput);
    if (window.visualViewport) {
      window.visualViewport.removeEventListener("resize", syncViewport);
      window.visualViewport.removeEventListener("scroll", syncViewport);
    }
    for (const id of kbTimers) {
      clearTimeout(id);
    }
    kbTimers.clear();
    state.activeChatChannel = "";
    state.activeChatTopic = "";
    syncWebPresence();
    document.documentElement.classList.remove("kb-open");
  };
}
