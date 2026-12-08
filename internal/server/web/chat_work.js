import { badge, copyText, el, svgIcon } from "./lib.js";
import { renderMarkdownDOM } from "./chat_markdown.js";

export const DETAIL_VISIBILITY_STORAGE_KEY = "fleet_chat_detail_visibility";

export const DETAIL_VISIBILITY_OPTIONS = [
  { value: "all", label: "All (Tools & Thinking)" },
  { value: "tools", label: "Tools only" },
  { value: "thought", label: "Thinking only" },
  { value: "none", label: "Hidden" },
];

const VALID_VISIBILITY = new Set(DETAIL_VISIBILITY_OPTIONS.map((o) => o.value));

function defaultStorage() {
  try {
    return typeof localStorage !== "undefined" ? localStorage : null;
  } catch {
    return null;
  }
}

/**
 * Load the persisted assistant detail visibility mode ("all" | "tools" | "thought" | "none").
 */
export function loadDetailVisibility(storage = defaultStorage()) {
  if (!storage || typeof storage.getItem !== "function") {
    return "all";
  }
  const raw = String(storage.getItem(DETAIL_VISIBILITY_STORAGE_KEY) || "").trim().toLowerCase();
  return VALID_VISIBILITY.has(raw) ? raw : "all";
}

/**
 * Persist the assistant detail visibility mode.
 */
export function saveDetailVisibility(value, storage = defaultStorage()) {
  const norm = VALID_VISIBILITY.has(String(value || "").trim().toLowerCase())
    ? String(value).trim().toLowerCase()
    : "all";
  if (storage && typeof storage.setItem === "function") {
    storage.setItem(DETAIL_VISIBILITY_STORAGE_KEY, norm);
  }
  return norm;
}

/**
 * Format a tool duration in milliseconds into a compact human label.
 */
export function formatToolDuration(ms) {
  const n = Number(ms);
  if (!Number.isFinite(n) || n < 0) {
    return "";
  }
  if (n < 1000) {
    return `${Math.round(n)}ms`;
  }
  if (n < 10000) {
    return `${(n / 1000).toFixed(1)}s`;
  }
  const totalSec = Math.round(n / 1000);
  if (totalSec < 60) {
    return `${totalSec}s`;
  }
  const mins = Math.floor(totalSec / 60);
  const secs = totalSec % 60;
  return secs > 0 ? `${mins}m ${secs}s` : `${mins}m`;
}

/**
 * Format elapsed whole seconds/minutes since an ISO timestamp.
 */
export function formatElapsedSince(isoStr, nowMs = Date.now()) {
  if (!isoStr) {
    return "";
  }
  const ts = Date.parse(isoStr);
  if (!Number.isFinite(ts)) {
    return "";
  }
  const diffSec = Math.floor((nowMs - ts) / 1000);
  if (diffSec < 1) {
    return "";
  }
  if (diffSec < 60) {
    return `${diffSec}s`;
  }
  const mins = Math.floor(diffSec / 60);
  const secs = diffSec % 60;
  return secs > 0 ? `${mins}m ${secs}s` : `${mins}m`;
}

/**
 * Classify a tool name into a coarse semantic category for compact summaries.
 */
export function classifyToolKind(name) {
  const raw = String(name || "").trim().toLowerCase();
  if (!raw) {
    return "other";
  }
  if (
    raw.includes("search") ||
    raw.includes("grep") ||
    raw.includes("find") ||
    raw.includes("query") ||
    raw.includes("lookup")
  ) {
    return "search";
  }
  if (
    raw.includes("read") ||
    raw.includes("list") ||
    raw.includes("get_") ||
    raw.includes("stat") ||
    raw.includes("inspect") ||
    raw.includes("vault_list") ||
    raw.includes("memory_search") ||
    raw.includes("memory_get")
  ) {
    return "read";
  }
  if (
    raw.includes("write") ||
    raw.includes("edit") ||
    raw.includes("create") ||
    raw.includes("update") ||
    raw.includes("delete") ||
    raw.includes("remove") ||
    raw.includes("patch") ||
    raw.includes("save") ||
    raw.includes("remember") ||
    raw.includes("set_")
  ) {
    return "write";
  }
  if (
    raw.includes("exec") ||
    raw.includes("bash") ||
    raw.includes("shell") ||
    raw.includes("run") ||
    raw.includes("sandbox") ||
    raw.includes("code")
  ) {
    return "command";
  }
  if (raw.includes("fetch") || raw.includes("http") || raw.includes("browse") || raw.includes("open_url")) {
    return "fetch";
  }
  if (raw.includes("agent") || raw.includes("spawn") || raw.includes("handoff") || raw.includes("session")) {
    return "agent";
  }
  return "other";
}

const KIND_PAST_VERB = {
  search: "searched",
  read: "read",
  write: "edited",
  command: "ran",
  fetch: "fetched",
  agent: "delegated",
  other: "used",
};

function capFirst(str) {
  return str ? str[0].toUpperCase() + str.slice(1) : "";
}

/**
 * Produce a concise semantic summary phrase for tool steps and active calls.
 */
export function summarizeToolSteps(steps = [], activeTools = []) {
  const doneList = Array.isArray(steps) ? steps.filter(Boolean) : [];
  const activeList = Array.isArray(activeTools) ? activeTools.filter(Boolean) : [];

  if (doneList.length === 0 && activeList.length === 1) {
    const t = activeList[0];
    return `Calling ${t.name || "tool"}`;
  }
  if (doneList.length === 0 && activeList.length > 1) {
    return `Running ${activeList.length} tools`;
  }
  if (doneList.length === 0) {
    return "";
  }

  const counts = new Map();
  for (const s of doneList) {
    const k = classifyToolKind(s.name);
    counts.set(k, (counts.get(k) || 0) + 1);
  }
  const ordered = Array.from(counts.entries()).sort((a, b) => b[1] - a[1]);
  let base = "";
  if (ordered.length === 1 && ordered[0][0] === "command") {
    const n = ordered[0][1];
    base = `Ran ${n} command${n === 1 ? "" : "s"}`;
  } else {
    const parts = ordered.slice(0, 3).map(([kind, n], idx) => {
      const verb = KIND_PAST_VERB[kind] || "used";
      return `${idx === 0 ? capFirst(verb) : verb} ${n}`;
    });
    if (ordered.length > 3) {
      const rest = ordered.slice(3).reduce((acc, [, n]) => acc + n, 0);
      parts.push(`+${rest} more`);
    }
    base = parts.join(", ");
  }
  if (activeList.length > 0) {
    return `${base} · ${activeList.length} running`;
  }
  return base;
}

function normalizeSandboxRunLang(rawLang) {
  const lang = String(rawLang || "python").toLowerCase().trim();
  if (lang === "sh" || lang === "bash") return "Shell";
  if (lang === "ts" || lang === "typescript" || lang === "js" || lang === "javascript") return "TypeScript";
  if (lang === "python" || lang === "python3" || lang === "") return "Python";
  return "code";
}

/**
 * Produce a compact label for grouped sandbox_run widgets (e.g. "3 Python runs").
 */
export function summarizeSandboxRuns(runs = []) {
  const list = Array.isArray(runs) ? runs.filter((r) => r && r.data && typeof r.data === "object") : [];
  if (list.length === 0) return "";
  const langs = new Set(list.map((r) => normalizeSandboxRunLang(r.data.lang)));
  const label = langs.size === 1 ? Array.from(langs)[0] : "code";
  return `${list.length} ${label} run${list.length === 1 ? "" : "s"}`;
}

function iconOrGlyph(paths, className, fallbackText = "") {
  if (typeof document !== "undefined" && typeof document.createElementNS === "function") {
    return svgIcon(paths, className);
  }
  return el("span", { className, "aria-hidden": "true", text: fallbackText });
}

function stepStatusIcon(status, running) {
  if (running) {
    return iconOrGlyph(
      ["M12 3a9 9 0 1 0 9 9"],
      "tool-step-svg tool-step-running tool-step-spinner",
      "⟳",
    );
  }
  if (status === "error" || status === "denied") {
    return iconOrGlyph(
      ["M12 22c5.5 0 10-4.5 10-10S17.5 2 12 2 2 6.5 2 12s4.5 10 10 10z", "M15 9l-6 6", "M9 9l6 6"],
      "tool-step-svg tool-step-err",
      "✗",
    );
  }
  if (status === "approval") {
    return iconOrGlyph(
      ["M12 22c5.5 0 10-4.5 10-10S17.5 2 12 2 2 6.5 2 12s4.5 10 10 10z", "M10 15V9", "M14 15V9"],
      "tool-step-svg tool-step-warn",
      "⏸",
    );
  }
  return iconOrGlyph(
    ["M20 6L9 17l-5-5"],
    "tool-step-svg tool-step-ok",
    "✓",
  );
}

function buildIOSection(label, text) {
  const copyBtn = el("button", {
    type: "button",
    className: "tool-step-io-copy",
    text: "Copy",
    onclick: (ev) => {
      ev.stopPropagation();
      copyText(text, copyBtn);
    },
  });
  return el(
    "div",
    { className: "tool-step-io-section" },
    el(
      "div",
      { className: "tool-step-io-head" },
      el("span", { className: "tool-step-io-label", text: label }),
      copyBtn,
    ),
    el("pre", { className: "tool-step-pre mono" }, el("code", { text })),
  );
}

/**
 * Render one tool execution row, with an expandable Input/Output drawer when preview payloads exist.
 */
export function renderToolStepItem(step, { running = false, elapsedText = "", isOpen = false, onToggle = null, durRefOut = null } = {}) {
  if (!step) {
    return null;
  }
  const status = String(step.status || "ok");
  const isInner = Boolean(step.inner);
  const argsPreview = String(step.args_preview || "").trim();
  const outputPreview = String(step.output_preview || "").trim();
  const errText = String(step.error || "").trim();
  const durLabel = running ? elapsedText : Number(step.duration_ms) > 0 ? formatToolDuration(step.duration_ms) : "";
  const innerTag = isInner ? el("span", { className: "tool-step-inner-tag mono", text: "inner" }) : null;

  const durEl = running || durLabel
    ? el("span", { className: "tool-step-dur mono muted", text: durLabel })
    : null;
  if (running && durEl && Array.isArray(durRefOut)) {
    durRefOut.push({ el: durEl, startedAt: step.started_at || "" });
  }

  const hasDrawer = Boolean(argsPreview || outputPreview);
  if (!hasDrawer) {
    return el(
      "div",
      { className: `tool-step-entry${running ? " is-running" : ""}${isInner ? " is-inner" : ""}` },
      el(
        "div",
        { className: `tool-step-row${running ? " is-running" : ""}` },
        stepStatusIcon(status, running),
        el("code", { className: "tool-step-name mono", text: step.name || "tool" }),
        step.summary
          ? el("span", { className: "tool-step-summary muted", text: step.summary, title: step.summary })
          : el("span", { className: "tool-step-summary" }),
        innerTag,
        durEl,
      ),
      errText ? el("div", { className: "tool-step-error small", text: errText }) : null,
    );
  }

  const summaryEl = el(
    "summary",
    { className: "tool-step-card-summary" },
    stepStatusIcon(status, running),
    el("code", { className: "tool-step-name mono", text: step.name || "tool" }),
    step.summary
      ? el("span", { className: "tool-step-summary muted", text: step.summary, title: step.summary })
      : el("span", { className: "tool-step-summary" }),
    innerTag,
    durEl,
    iconOrGlyph(["M9 18l6-6-6-6"], "tool-step-chevron"),
  );

  const drawer = el("div", { className: "tool-step-drawer" });
  if (argsPreview) {
    drawer.appendChild(buildIOSection("Input", argsPreview));
  }
  if (outputPreview) {
    drawer.appendChild(buildIOSection("Output", outputPreview));
  }
  if (errText) {
    drawer.appendChild(el("div", { className: "tool-step-error-box small", text: errText }));
  }

  const details = el("details", { className: `tool-step-card${running ? " is-running" : ""}` }, summaryEl, drawer);
  let lastOpen = Boolean(isOpen);
  if (lastOpen) {
    details.setAttribute("open", "");
    details.open = true;
  }
  if (typeof onToggle === "function") {
    details.addEventListener("toggle", () => {
      const curOpen = Boolean(details.open || details.hasAttribute("open"));
      if (curOpen === lastOpen) {
        return;
      }
      lastOpen = curOpen;
      onToggle(curOpen);
    });
  }

  if (errText) {
    return el(
      "div",
      { className: `tool-step-entry${isInner ? " is-inner" : ""}` },
      details,
      el("div", { className: "tool-step-error small", text: errText }),
    );
  }
  return el("div", { className: `tool-step-entry${isInner ? " is-inner" : ""}` }, details);
}

/**
 * Render a unified collapsible work timeline (reasoning, round notes, completed steps, and live tools).
 */
export function renderWorkTimeline({
  steps = [],
  activeTools = [],
  sandboxRuns = [],
  renderSandboxRun = null,
  toolCalls = null,
  innerToolCalls = null,
  reasoning = "",
  notes = [],
  isLive = false,
  headline = "",
  title = "",
  visibility = "all",
  open = false,
  openToolIDs = null,
  nowMs = Date.now(),
  onToggle = null,
  onToolToggle = null,
} = {}) {
  const vis = VALID_VISIBILITY.has(visibility) ? visibility : "all";
  if (vis === "none") {
    return null;
  }
  const showTools = vis === "all" || vis === "tools";
  const showThought = vis === "all" || vis === "thought";

  const visSteps = showTools && Array.isArray(steps) ? steps.filter(Boolean) : [];
  const visActive = showTools && Array.isArray(activeTools) ? activeTools.filter(Boolean) : [];
  const visSandboxRuns =
    showTools && Array.isArray(sandboxRuns) ? sandboxRuns.filter((r) => r && r.data && typeof r.data === "object") : [];
  const visReasoning = showThought ? String(reasoning || "").trim() : "";
  const visNotes = showThought && Array.isArray(notes) ? notes.map((n) => String(n || "").trim()).filter(Boolean) : [];

  if (visSteps.length === 0 && visActive.length === 0 && visSandboxRuns.length === 0 && !visReasoning && visNotes.length === 0) {
    return null;
  }

  let totalMs = visSteps.reduce((acc, s) => acc + (Number(s.duration_ms) || 0), 0);
  let errCount = visSteps.filter((s) => s.status === "error" || s.status === "denied").length;
  if (visSteps.length === 0 && visSandboxRuns.length > 0) {
    totalMs = visSandboxRuns.reduce((acc, r) => acc + (Number(r.data.duration_ms) || 0), 0);
    errCount = visSandboxRuns.filter((r) => Number(r.data.exit_code || 0) !== 0).length;
  }
  const durLabel = !isLive && totalMs > 0 ? formatToolDuration(totalMs) : "";

  const topSteps = visSteps.filter((s) => !s.inner);
  const innerSteps = visSteps.filter((s) => Boolean(s.inner));
  const topCount = showTools && typeof toolCalls === "number" && toolCalls >= 0 ? toolCalls : topSteps.length;
  const innerFromRuns = visSandboxRuns.reduce((acc, r) => acc + Number((r.data && r.data.tool_calls) || 0), 0);
  const innerCount = showTools
    ? typeof innerToolCalls === "number" && innerToolCalls >= 0
      ? innerToolCalls
      : innerSteps.length > 0
        ? innerSteps.length
        : topCount === 0
          ? innerFromRuns
          : 0
    : 0;

  let summaryText = title;
  if (!summaryText) {
    if (isLive) {
      summaryText = headline || summarizeToolSteps(visSteps, visActive) || (visReasoning ? "Thinking…" : "Working…");
    } else if (topCount > 0 || visSteps.length > 0) {
      if (innerCount > 0 || visSandboxRuns.length > 0) {
        const parts = [];
        if (topCount > 0) {
          parts.push(`${topCount} tool${topCount === 1 ? "" : "s"}`);
        }
        if (visSandboxRuns.length > 0) {
          parts.push(`${visSandboxRuns.length} sandbox run${visSandboxRuns.length === 1 ? "" : "s"}`);
        }
        if (innerCount > 0) {
          parts.push(`${innerCount} inner call${innerCount === 1 ? "" : "s"}`);
        }
        summaryText = parts.join(" · ");
      } else {
        const semantic = summarizeToolSteps(topSteps);
        const countLabel = `${topCount} tool${topCount === 1 ? "" : "s"}`;
        summaryText = semantic ? `${semantic} · ${countLabel}` : `${countLabel} used`;
      }
    } else if (visSandboxRuns.length > 0) {
      const base = summarizeSandboxRuns(visSandboxRuns);
      summaryText = innerCount > 0 ? `${base} · ${innerCount} inner call${innerCount === 1 ? "" : "s"}` : base;
    } else {
      summaryText = "Thought process";
    }
  }

  let leadingIcon;
  if (isLive) {
    leadingIcon = el("span", { className: "work-timeline-live-dot", "aria-hidden": "true" });
  } else if (visSteps.length === 0 && visSandboxRuns.length === 0 && visReasoning) {
    leadingIcon = iconOrGlyph(
      [
        "M9.5 4.5a3 3 0 0 0-3 3v.5a2.5 2.5 0 0 0-2 2.45 2.5 2.5 0 0 0 1 2v.05a3 3 0 0 0 3 3h1v4",
        "M14.5 4.5a3 3 0 0 1 3 3v.5a2.5 2.5 0 0 1 2 2.45 2.5 2.5 0 0 1-1 2v.05a3 3 0 0 1-3 3h-1v4",
      ],
      "work-timeline-icon",
      "💭",
    );
  } else {
    leadingIcon = iconOrGlyph(
      ["M14.7 6.3a1 1 0 0 0 0 1.4l1.6 1.6a1 1 0 0 0 1.4 0l3.77-3.77a6 6 0 0 1-7.94 7.94l-6.91 6.91a2.12 2.12 0 0 1-3-3l6.91-6.91a6 6 0 0 1 7.94-7.94l-3.76 3.76z"],
      "work-timeline-icon",
      "⚙",
    );
  }

  const summaryEl = el(
    "summary",
    { className: "tool-steps-summary work-timeline-summary" },
    leadingIcon,
    el("span", { className: "work-timeline-title", text: summaryText }),
    durLabel ? el("span", { className: "muted mono", text: `· ${durLabel}` }) : null,
    errCount > 0 ? badge(`${errCount} failed`, "danger") : null,
    iconOrGlyph(["M9 18l6-6-6-6"], "work-timeline-chevron"),
  );

  const bodyEl = el("div", { className: "tool-steps-list work-timeline-body" });

  if (visReasoning) {
    bodyEl.appendChild(
      el(
        "div",
        { className: "work-reasoning-block" },
        el("div", { className: "work-reasoning-label", text: "Thinking" }),
        el("div", { className: "work-reasoning-text" }, renderMarkdownDOM(visReasoning)),
      ),
    );
  }

  if (visNotes.length > 0) {
    const notesEl = el("div", { className: "work-notes-list" });
    for (const note of visNotes) {
      notesEl.appendChild(el("div", { className: "work-note-item small" }, renderMarkdownDOM(note)));
    }
    bodyEl.appendChild(notesEl);
  }

  const activeDurRefs = [];
  for (let i = 0; i < visSteps.length; i++) {
    const s = visSteps[i];
    const stepKey = s.call_id || `${s.name || "tool"}-${i}`;
    const item = renderToolStepItem(s, {
      running: false,
      isOpen: Boolean(openToolIDs && openToolIDs.has(stepKey)),
      onToggle: onToolToggle ? (nextOpen) => onToolToggle(stepKey, nextOpen) : null,
    });
    if (item) {
      bodyEl.appendChild(item);
    }
  }
  for (let i = 0; i < visActive.length; i++) {
    const at = visActive[i];
    const stepKey = at.call_id || `active-${at.name || "tool"}-${i}`;
    const item = renderToolStepItem(at, {
      running: true,
      elapsedText: formatElapsedSince(at.started_at, nowMs),
      isOpen: Boolean(openToolIDs && openToolIDs.has(stepKey)),
      onToggle: onToolToggle ? (nextOpen) => onToolToggle(stepKey, nextOpen) : null,
      durRefOut: activeDurRefs,
    });
    if (item) {
      bodyEl.appendChild(item);
    }
  }
  if (visSandboxRuns.length > 0 && typeof renderSandboxRun === "function") {
    const runsEl = el("div", { className: "work-sandbox-runs" });
    for (const run of visSandboxRuns) {
      const card = renderSandboxRun(run.data, run.title || "");
      if (card) {
        runsEl.appendChild(card);
      }
    }
    if (runsEl.children.length > 0) {
      bodyEl.appendChild(runsEl);
    }
  }

  const details = el("details", { className: "tool-steps-disclosure work-timeline" }, summaryEl, bodyEl);
  let lastOpen = Boolean(open);
  if (lastOpen) {
    details.setAttribute("open", "");
    details.open = true;
  }
  if (typeof onToggle === "function") {
    details.addEventListener("toggle", () => {
      const curOpen = Boolean(details.open || details.hasAttribute("open"));
      if (curOpen === lastOpen) {
        return;
      }
      lastOpen = curOpen;
      onToggle(curOpen);
    });
  }
  details._activeDurRefs = activeDurRefs;
  return details;
}

/**
 * Render a collapsed <details> disclosure of tool steps executed during a turn.
 */
export function renderToolStepsDisclosure(steps, title = "", opts = {}) {
  if (!Array.isArray(steps) || steps.length === 0) {
    return null;
  }
  const fallbackTitle = title || `${steps.length} tool${steps.length === 1 ? "" : "s"} used`;
  return renderWorkTimeline({
    steps,
    title: fallbackTitle,
    ...opts,
  });
}

/**
 * Render a PicoClaw-style in-thread thinking indicator card before text or tools arrive.
 */
export function renderThinkingIndicator(headline = "Thinking…", modelLabel = "") {
  return el(
    "div",
    { className: "chat-thinking-box", role: "status", "aria-live": "polite" },
    el(
      "div",
      { className: "chat-thinking-dots", "aria-hidden": "true" },
      el("span", { className: "chat-thinking-dot" }),
      el("span", { className: "chat-thinking-dot" }),
      el("span", { className: "chat-thinking-dot" }),
    ),
    el("div", { className: "chat-thinking-shimmer", "aria-hidden": "true" }, el("div", { className: "chat-thinking-shimmer-bar" })),
    el(
      "div",
      { className: "chat-thinking-label small muted" },
      el("span", { text: headline || "Thinking…" }),
      modelLabel ? el("span", { className: "mono", text: ` · ${modelLabel}` }) : null,
    ),
  );
}
