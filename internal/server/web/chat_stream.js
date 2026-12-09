import { api, clear, el, state, toast } from "./lib.js";
import { patchStreamingMarkdownDOM } from "./chat_markdown.js";
import { applyTopicTone } from "./chat_topics.js";
import { formatElapsedSince, renderThinkingIndicator, renderWorkTimeline } from "./chat_work.js";

export function shortModelName(slug) {
  const s = String(slug || "").trim();
  const idx = s.indexOf("/");
  return idx >= 0 ? s.slice(idx + 1) : s;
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
  const steps = Array.isArray(run.steps) ? run.steps : [];
  const stepTopCount = steps.filter((s) => s && !s.inner).length;
  const stepInnerCount = steps.filter((s) => s && s.inner).length;
  const topCount = typeof run.tool_calls === "number" ? Math.max(run.tool_calls, stepTopCount) : stepTopCount;
  const innerCount = typeof run.inner_tool_calls === "number" ? Math.max(run.inner_tool_calls, stepInnerCount) : stepInnerCount;
  const toolsSummary =
    innerCount > 0
      ? topCount > 0
        ? `${topCount} tool${topCount === 1 ? "" : "s"} · ${innerCount} inner call${innerCount === 1 ? "" : "s"}`
        : `${innerCount} inner call${innerCount === 1 ? "" : "s"}`
      : topCount > 0
        ? `${topCount} tool${topCount === 1 ? "" : "s"} used`
        : "";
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
    const toolsPart = toolsSummary ? ` · ${toolsSummary}` : "";
    base = `Writing (${modelLabel || "assistant"}${gt})${toolsPart}`;
  } else if (!run.model || run.phase === "routing") {
    base = "Routing…";
  } else {
    const parts = [`Thinking (${modelLabel}${gt})`];
    if (run.round > 1) {
      parts.push(`round ${run.round}/${run.max_rounds || 60}`);
    }
    if (toolsSummary) {
      parts.push(toolsSummary);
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

export function formatStreamHeadPhase(entry, nowMs = Date.now()) {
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
}

/**
 * Controller managing SSE subscription, reconnection reloads, live active streams, and activity timers.
 */
export function createChatStreamController(deps) {
  const {
    signal,
    activeChannel,
    isEventsFeed,
    streamsBox,
    activityStripEl,
    statusDot,
    connectionBannerPill,
    autoApprovePill,
    getFocusedTopicID,
    getTopicByID,
    getDetailVisibility,
    isNearBottom,
    scrollMessagesToBottom,
    setFocusedTopic,
    syncStatusBarVisibility,
    loadChannelData,
    refreshAllTopics = null,
    renderChannelAttentionUI,
    fetchLocationStatus,
    onLocationUpdated,
    sessionsPane,
    schedulesPane = null,
    syncDrawerCombinedBadge,
    dismissPendingApproval,
    onChannelReset,
  } = deps;

  const activeStreams = new Map();
  const expandedRuns = new Set();
  const routingRevealTimers = new Map();
  const safetyCancelTimers = new Map();
  let activityTickTimer = null;
  let liveActivityRefs = [];
  let queuedCount = 0;
  let channelAttentionTimer = null;
  let allTopicsTimer = null;
  let lastStreamStatus = state.sseStatus || "connecting";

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
    const focusedTopicID = getFocusedTopicID();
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
    const focusedTopicID = getFocusedTopicID();
    const topicByID = getTopicByID();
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

  const renderStreamWorkAndHeader = (entry) => {
    if (!entry) {
      return;
    }
    const focusedTopicID = getFocusedTopicID();
    const topicByID = getTopicByID();
    const detailVisibility = getDetailVisibility();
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
        toolCalls: r.tool_calls,
        innerToolCalls: r.inner_tool_calls,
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
        inner_tool_calls: 0,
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

  const scheduleAllTopicsRefresh = () => {
    if (typeof refreshAllTopics !== "function" || allTopicsTimer) {
      return;
    }
    allTopicsTimer = setTimeout(() => {
      allTopicsTimer = null;
      void refreshAllTopics();
    }, 300);
  };

  const onFleetSSE = (ev) => {
    const detail = ev.detail || {};
    const type = detail.type;
    const d = detail.payload || {};
    if (type === "status") {
      lastStreamStatus = d.status || "live";
      setStatus(lastStreamStatus);
      return;
    }
    if (type === "ready") {
      const wasDisconnected = lastStreamStatus === "reconnecting" || lastStreamStatus === "disconnected" || lastStreamStatus === "offline";
      lastStreamStatus = "live";
      setStatus("live");
      if (wasDisconnected) {
        void loadChannelData();
        void refreshChannelsNow();
        if (typeof refreshAllTopics === "function") {
          void refreshAllTopics();
        }
      }
      if (schedulesPane && schedulesPane.handleSSE) {
        schedulesPane.handleSSE("ready", d);
      }
      return;
    }
    if (type === "run_start") {
      if (d.channel_id !== activeChannel) {
        scheduleAllTopicsRefresh();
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
        inner_tool_calls: 0,
        tool_name: "",
        active_tools: [],
        steps: [],
        stopping: false,
        has_text: false,
      };
      refreshStreamEntry(entry);
      if (isNearBottom()) {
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
        const isInner = Boolean(td.inner);
        const callID = td.call_id || `${td.name || "tool"}-${td.round || 0}-${td.tool_calls || 0}-${td.inner_tool_calls || 0}`;
        const prevActive = Array.isArray(entry.run.active_tools) ? entry.run.active_tools : [];
        const nextActive = prevActive.filter((a) => a.call_id !== callID);
        nextActive.push({
          call_id: callID,
          name: td.name || "tool",
          summary: td.summary || "",
          args_preview: td.args_preview || "",
          started_at: td.started_at || new Date().toISOString(),
          inner: isInner,
        });
        entry.run = {
          ...entry.run,
          model: td.model || entry.run.model || "",
          phase: "tool",
          tool_name: td.name || "tool",
          round: td.round || entry.run.round || 0,
          max_rounds: td.max_rounds || entry.run.max_rounds || 60,
          tool_calls:
            typeof td.tool_calls === "number"
              ? td.tool_calls
              : isInner
                ? entry.run.tool_calls || 0
                : (entry.run.tool_calls || 0) + 1,
          inner_tool_calls:
            typeof td.inner_tool_calls === "number"
              ? td.inner_tool_calls
              : isInner
                ? (entry.run.inner_tool_calls || 0) + 1
                : entry.run.inner_tool_calls || 0,
          active_tools: nextActive,
        };
        const nearBottom = isNearBottom();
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
            inner: Boolean(td.inner),
          };
          const deduped = td.call_id ? prevSteps.filter((s) => s.call_id !== td.call_id) : prevSteps;
          const nextSteps = [...deduped, stepObj].slice(-40);
          entry.run = {
            ...entry.run,
            phase: nextActive.length > 0 ? "tool" : entry.run.has_text ? "streaming" : "thinking",
            tool_name: nextActive.length > 0 ? nextActive[0].name : "",
            round: td.round || entry.run.round,
            max_rounds: td.max_rounds || entry.run.max_rounds,
            tool_calls: typeof td.tool_calls === "number" ? td.tool_calls : entry.run.tool_calls,
            inner_tool_calls:
              typeof td.inner_tool_calls === "number" ? td.inner_tool_calls : entry.run.inner_tool_calls,
            active_tools: nextActive,
            steps: nextSteps,
          };
          const nearBottom = isNearBottom();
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
            const nearBottom = isNearBottom();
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
          const nearBottom = isNearBottom();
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
      if (schedulesPane && schedulesPane.handleSSE) {
        schedulesPane.handleSSE("config_updated", d);
      }
      return;
    }
    if (type === "timers_updated" || type === "notify_jobs_updated") {
      if (schedulesPane && schedulesPane.handleSSE) {
        schedulesPane.handleSSE(type, d);
      }
      return;
    }
    if (type === "location_updated") {
      onLocationUpdated(d.data || null);
      return;
    }
    if (type === "channels_updated") {
      void refreshChannelsNow();
      scheduleAllTopicsRefresh();
      return;
    }
    if (type === "session_progress" || type === "attention_updated") {
      sessionsPane.handleSSE(type, d);
      syncDrawerCombinedBadge();
      if (type === "session_progress") {
        return;
      }
      scheduleAllTopicsRefresh();
    }
    if (type === "topics_updated") {
      scheduleChannelAttentionRefresh();
      if (d.channel_id === activeChannel) {
        void loadChannelData();
      } else {
        scheduleAllTopicsRefresh();
      }
      return;
    }
    if (type === "message_created" || type === "message_updated" || type === "messages_updated") {
      if (d.channel_id === activeChannel) {
        void loadChannelData();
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
        onChannelReset();
      }
      if (d.channel_id !== activeChannel && type !== "grant_updated") {
        scheduleAllTopicsRefresh();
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

  const onFleetOnline = () => {
    void loadChannelData();
    void refreshChannelsNow();
    if (typeof refreshAllTopics === "function") {
      void refreshAllTopics();
    }
  };

  if (typeof window !== "undefined") {
    window.addEventListener("fleet-sse", onFleetSSE);
    window.addEventListener("fleet-online", onFleetOnline);
  }

  return {
    handleSSE: onFleetSSE,
    syncServerActiveRuns,
    syncStreamBubblesBox,
    renderActivityStrip,
    refreshAllStreamHeaders: () => {
      for (const entry of activeStreams.values()) {
        renderStreamWorkAndHeader(entry);
      }
    },
    setQueuedCount: (n) => {
      queuedCount = Number(n || 0);
    },
    clearAllStreams,
    clearStreamEntry,
    cancelStreamRun,
    refreshChannelsNow,
    setStatus,
    destroy: () => {
      if (channelAttentionTimer) {
        clearTimeout(channelAttentionTimer);
        channelAttentionTimer = null;
      }
      if (allTopicsTimer) {
        clearTimeout(allTopicsTimer);
        allTopicsTimer = null;
      }
      stopActivityTicker();
      clearAllStreams();
      if (typeof window !== "undefined") {
        window.removeEventListener("fleet-sse", onFleetSSE);
        window.removeEventListener("fleet-online", onFleetOnline);
      }
    },
  };
}
