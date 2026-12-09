import { api, badge, clear, closeModal, confirmDialog, el, field, isUserActivelyViewing, openModal, sendReadReceipt, state, svgIcon, syncWebPresence, toast } from "./lib.js";
import { buildClientContextPayload, createChatLocationController, loadLocationOptIn } from "./chat_location.js";
import { subscribeMCPOAuthDone } from "./chat_oauth.js";
import { openAssistantPermissionsModal } from "./chat_permissions.js";
import { openAssistantSettingsModal } from "./chat_settings.js";
import { openInboxModal } from "./inbox.js";
import { openSandboxWorkspaceModal } from "./chat_workspace.js";
import {
  TOPIC_COLOR_PALETTE,
  applyTopicTone,
  createTopicsDrawer,
  loadChatDrawerPrefs,
  loadTopicToneOverride,
  mergeChannelTopicsSnapshot,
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
import { createSchedulesDrawerPane } from "./chat_schedules.js";
import {
  DETAIL_VISIBILITY_OPTIONS,
  formatElapsedSince,
  formatToolDuration,
  loadDetailVisibility,
  renderToolStepsDisclosure,
  saveDetailVisibility,
} from "./chat_work.js";
import {
  classifyWidgetAction,
  handleWidgetBridgeMessage,
  requestWidgetPromptConfirmation,
  shouldHandleWidgetActionMessage,
} from "./chat_widget_bridge.js";
import {
  classifyStreamStatusDot,
  createChatStreamController,
  formatActivityHeadline,
  mergeChatMessages,
  reconcileMessageNodes,
  shortModelName,
} from "./chat_stream.js";
import {
  classifyChatComposerKey,
  computeComposerHeight,
  createChatComposer,
  formatSandboxModeLabel,
  isSlashRevoke,
  nextSandboxMode,
  parseSlashGrant,
} from "./chat_composer.js";
import {
  buildMessageBubble,
  currentTheme,
  formatChannelOptionLabel,
  formatMessageTime,
  messageDOMKey,
  messageRenderKey,
  renderApprovalCard,
  renderSandboxRunCard,
  renderWidgetNode,
} from "./chat_messages.js";

export {
  classifyChatComposerKey,
  classifyStreamStatusDot,
  classifyWidgetAction,
  computeComposerHeight,
  formatActivityHeadline,
  formatChannelOptionLabel,
  formatElapsedSince,
  formatMessageTime,
  formatSandboxModeLabel,
  formatToolDuration,
  mergeChatMessages,
  nextSandboxMode,
  reconcileMessageNodes,
  renderSandboxRunCard,
  renderToolStepsDisclosure,
  renderWidgetNode,
  shouldHandleWidgetActionMessage,
};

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
  const hostExecGrantPill = el("button", {
    type: "button",
    className: "badge badge-warn grant-pill hidden",
    title: "Active host_exec grant — click to revoke",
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
      title: "Toggle Topics, Sessions & Scheduled Jobs drawer (⌘J / Ctrl+J)",
      "aria-label": "Topics and Sessions drawer",
      "aria-expanded": "false",
    },
    topicsBtnDot,
    topicsBtnIcon,
    topicsBtnLabel,
    topicsBtnCount,
  );
  const inboxBtnCount = el("span", { className: "jobs-btn-count hidden" });
  const inboxBtn = el(
    "button",
    {
      type: "button",
      className: "btn btn-sm btn-ghost chat-topbar-btn inbox-toggle-btn",
      title: "Attention Inbox & Digest (⌘⇧I / Ctrl+Shift+I)",
      "aria-label": "Inbox & Digest",
      onclick: () => openInboxModal(ctx),
    },
    svgIcon(["M4 4h16v12H5.17L4 17.17V4z", "M8 10h8", "M8 14h5"], "chat-topbar-icon"),
    el("span", { className: "chat-btn-label", text: "Inbox" }),
    inboxBtnCount,
  );
  const jobsBtnCount = el("span", { className: "jobs-btn-count hidden" });
  const jobsBtn = el(
    "button",
    {
      type: "button",
      className: "btn btn-sm btn-ghost chat-topbar-btn jobs-toggle-btn",
      title: "Scheduled & recurring jobs (⌘⇧J / Ctrl+Shift+J)",
      "aria-label": "Scheduled Jobs",
      "aria-expanded": "false",
    },
    svgIcon(["M12 22c5.5 0 10-4.5 10-10S17.5 2 12 2 2 6.5 2 12s4.5 10 10 10z", "M12 6v6l4 2"], "chat-topbar-icon"),
    el("span", { className: "chat-btn-label", text: "Jobs" }),
    jobsBtnCount,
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
    hostExecGrantPill,
    modelOverridePill,
  );
  const syncStatusBarVisibility = () => {
    const hasVisible = [connectionBannerPill, attentionStripEl, autoApprovePill, grantPill, hostExecGrantPill, modelOverridePill].some(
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
  const permissionsMenuItem = el(
    "button",
    {
      type: "button",
      className: "chat-more-item",
      role: "menuitem",
      onclick: () => {
        closeMoreMenu();
        void openAssistantPermissionsModal(() => ctx.refresh());
      },
    },
    svgIcon(
      ["M12 2l7 4v6c0 5-3.5 9.7-7 11-3.5-1.3-7-6-7-11V6l7-4z"],
      "chat-topbar-icon",
    ),
    el("span", { text: "Permissions & Trust" }),
  );
  const inboxMenuItem = el(
    "button",
    {
      type: "button",
      className: "chat-more-item",
      role: "menuitem",
      onclick: () => {
        closeMoreMenu();
        openInboxModal(ctx);
      },
    },
    svgIcon(["M4 4h16v12H5.17L4 17.17V4z", "M8 10h8", "M8 14h5"], "chat-topbar-icon"),
    el("span", { text: "Inbox & Digest" }),
  );
  const jobsMenuItem = el(
    "button",
    {
      type: "button",
      className: "chat-more-item",
      role: "menuitem",
      onclick: () => {
        closeMoreMenu();
        topicsDrawer.setActiveTab("jobs");
        topicsDrawer.setOpen(true);
        syncTopicsToggleUI();
      },
    },
    svgIcon(["M12 22c5.5 0 10-4.5 10-10S17.5 2 12 2 2 6.5 2 12s4.5 10 10 10z", "M12 6v6l4 2"], "chat-topbar-icon"),
    el("span", { text: "Scheduled Jobs" }),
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
    el("div", { className: `chat-more-section${isEventsFeed ? " hidden" : ""}` }, modelLabelEl, modelSelect),
    el("div", { className: `chat-more-section${isEventsFeed ? " hidden" : ""}` }, el("div", { className: "chat-more-label", text: "Details" }), detailSelect),
    el("div", { className: `chat-more-divider${isEventsFeed ? " hidden" : ""}` }),
    workMenuItem,
    permissionsMenuItem,
    inboxMenuItem,
    jobsMenuItem,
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
    composer.closeActionsMenu();
    const willOpen = moreMenuEl.classList.contains("hidden");
    moreMenuEl.classList.toggle("hidden", !willOpen);
    moreBtn.setAttribute("aria-expanded", String(willOpen));
    moreBtn.classList.toggle("active", willOpen);
  });

  const activityStripEl = el("div", { className: "chat-activity-strip hidden", role: "status", "aria-live": "polite" });

  let channelTopics = [];
  let allTopics = [];
  let allTopicsLoaded = false;
  let allTopicsLoadSeq = 0;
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
  let lastLoadedMsgs = [];
  let msgByID = new Map();
  let optimisticMsgs = [];
  let optimisticSeq = 0;
  const confirmedSentMsgs = new Map();

  const scrollMessagesToBottom = () => {
    msgListEl.scrollTop = msgListEl.scrollHeight;
  };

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

  let activeAuthGrants = [];
  const updateHostExecGrantPill = (grant, legacyHostGrant = null, grantsList = null) => {
    const list = Array.isArray(grantsList) && grantsList.length > 0 ? grantsList : grant ? [grant] : legacyHostGrant ? [legacyHostGrant] : [];
    activeAuthGrants = list;
    if (list.length === 0) {
      hostExecGrantPill.classList.add("hidden");
      hostExecGrantPill.textContent = "";
      syncStatusBarVisibility();
      return;
    }
    const primary = list[0];
    let scopeLabel = primary.mode || "session";
    if (scopeLabel === "session") {
      scopeLabel = "Session";
    } else if (scopeLabel === "topic") {
      scopeLabel = "Topic";
    } else if (primary.expires_at) {
      const remMin = Math.max(1, Math.ceil((Date.parse(primary.expires_at) - Date.now()) / 60000));
      scopeLabel = Number.isFinite(remMin) ? `${remMin}m left` : scopeLabel.replace("ttl_", "");
    } else {
      scopeLabel = scopeLabel.replace("ttl_", "");
    }
    const domainTag = list.length > 1 ? `${list.length} domains` : primary.domain || (legacyHostGrant ? "host" : "auth");
    const purposePart = primary.purpose ? `: ${primary.purpose}` : "";
    hostExecGrantPill.title = `Active ${domainTag} grant${purposePart} — click to revoke`;
    hostExecGrantPill.textContent = `Auth (${domainTag}) · ${scopeLabel} ×`;
    hostExecGrantPill.classList.remove("hidden");
    syncStatusBarVisibility();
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

  let openPopoverCleanup = null;
  const closeTopicPopover = () => {
    if (openPopoverCleanup) {
      openPopoverCleanup();
      openPopoverCleanup = null;
    }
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

  const openMessageTopicPopover = (anchorBtn, m, top) => {
    closeTopicPopover();
    const overrideTone = loadTopicToneOverride(top.id);
    const activeTone = resolveTopicTone(top.id);
    const applySelectedTone = (toneOrNull) => {
      saveTopicToneOverride(top.id, toneOrNull);
      closeTopicPopover();
      syncFocusAndDrawerUI();
      streamCtrl.refreshAllStreamHeaders();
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
          composer.setReplyTarget(m);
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

  const renderedMsgs = new Map();
  const removeOptimisticMessage = (clientID) => {
    optimisticMsgs = optimisticMsgs.filter((m) => m._clientID !== clientID);
    renderTranscript({ skipScroll: true });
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

  const dispatchOptimisticSend = async (optMsg, msgPayloadBase, needsLocation) => {
    let clientContext = msgPayloadBase.client_context || null;
    if (needsLocation) {
      try {
        const locFix = await locCtrl.acquireQuickLocationForSend();
        clientContext = buildClientContextPayload({
          optIn: loadLocationOptIn(),
          cached: locFix,
          precision: locCtrl.getPrecision(),
          timezone: locCtrl.browserTimezone(),
        });
      } catch {
        clientContext = buildClientContextPayload({ optIn: false, timezone: locCtrl.browserTimezone() });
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
      (m) => messageRenderKey(m, { topicByID, isEventsFeed, detailVisibility, resolveTopicTone }),
      (m) =>
        buildMessageBubble(m, {
          activeChannel,
          isEventsFeed,
          topicByID,
          msgByID,
          detailVisibility,
          resolveTopicTone,
          openMessageTopicPopover,
          setReplyTarget: (msg) => composer.setReplyTarget(msg),
          scrollToMessageID: (id) => {
            const targetEl = msgItemsEl.querySelector(`[data-msg-id="${id}"]`);
            if (targetEl) {
              scrollMessageIntoContainer(msgListEl, targetEl, { behavior: "smooth" });
              targetEl.classList.add("chat-msg-highlight");
              setTimeout(() => targetEl.classList.remove("chat-msg-highlight"), 1400);
            }
          },
          patchTopic,
          setFocusedTopic,
          mergeTopics,
          handleWidgetAction,
          retryWithFrontier,
          openLocationModal: (followUp) => locCtrl.openLocationModal(followUp),
          retryOptimisticMessage,
          removeOptimisticMessage,
        }),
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

  const renderTranscript = (opts = {}) => {
    const merged = mergeChatMessages(lastLoadedMsgs, optimisticMsgs, confirmedSentMsgs, focusedTopicID);
    msgByID = new Map(merged.filter((m) => typeof m.id === "number" && m.id > 0).map((m) => [m.id, m]));
    renderMessages(merged, opts);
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

  const patchTopic = async (topicID, patch, topicChannel = activeChannel) => {
    try {
      await api("PATCH", `/v1/assistant/topics/${encodeURIComponent(topicID)}`, patch);
      const isActiveChannel = !topicChannel || topicChannel === activeChannel;
      if (!isActiveChannel) {
        await loadAllTopics();
        void streamCtrl.refreshChannelsNow();
        return;
      }
      if (patch.status && patch.status !== "ongoing" && focusedTopicID === topicID) {
        focusedTopicID = "";
        localStorage.removeItem(`fleet_chat_topic:${activeChannel}`);
      }
      await loadChannelData();
      void loadAllTopics();
    } catch (err) {
      toast(err.message, "error");
    }
  };

  const openCreateTopicModal = () => {
    const titleIn = el("input", { type: "text", placeholder: "e.g. TLS cert renewal" });
    const writableChannels = channels.filter((c) => c && c.id && c.id !== "events");
    const channelChoices = writableChannels.length > 0 ? writableChannels : [{ id: "general", title: "General" }];
    const drawerChFilter = typeof topicsDrawer.getChannelFilter === "function" ? topicsDrawer.getChannelFilter() : "all";
    const defaultCh =
      drawerChFilter && drawerChFilter !== "all" && channelChoices.some((c) => c.id === drawerChFilter)
        ? drawerChFilter
        : channelChoices.some((c) => c.id === activeChannel)
          ? activeChannel
          : channelChoices[0].id;
    const chSel = el(
      "select",
      { "aria-label": "Channel" },
      ...channelChoices.map((c) =>
        el("option", { value: c.id, text: `#${c.id}`, selected: c.id === defaultCh }),
      ),
    );
    chSel.value = defaultCh;
    openModal(
      "New Topic",
      el(
        "div",
        { className: "stack" },
        field("Channel", chSel),
        field("Topic Title", titleIn),
        el("button", {
          type: "button",
          className: "btn btn-primary",
          text: "Create & Focus",
          onclick: async () => {
            const targetCh = chSel.value || activeChannel || "general";
            try {
              const res = await api("POST", "/v1/assistant/topics", { channel: targetCh, title: titleIn.value.trim() });
              closeModal();
              if (res && res.topic) {
                if (targetCh !== activeChannel && ctx && typeof ctx.navigate === "function") {
                  ctx.navigate(`#chat/${encodeURIComponent(targetCh)}?topic=${encodeURIComponent(res.topic.id)}`);
                  return;
                }
                await setFocusedTopic(res.topic.id);
                void loadAllTopics();
              } else {
                await loadChannelData();
                void loadAllTopics();
              }
            } catch (err) {
              toast(err.message, "error");
            }
          },
        }),
      ),
    );
  };

  const mergeTopics = async (sourceID, targetID, topicChannel = activeChannel) => {
    if (!sourceID || !targetID || sourceID === targetID) {
      return;
    }
    try {
      const res = await api("POST", `/v1/assistant/topics/${encodeURIComponent(sourceID)}/merge`, {
        target_topic_id: targetID,
      });
      const merged = res && res.topic;
      const isActiveChannel = !topicChannel || topicChannel === activeChannel;
      if (isActiveChannel && focusedTopicID === sourceID) {
        focusedTopicID = (merged && merged.id) || targetID;
        localStorage.setItem(`fleet_chat_topic:${activeChannel}`, focusedTopicID);
      }
      toast(`Merged into "${(merged && merged.title) || targetID}"`, "ok");
      if (!isActiveChannel) {
        await loadAllTopics();
        return;
      }
      await loadChannelData();
      void loadAllTopics();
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

  const sendMessage = async (overrideText = null) => {
    const isComposer = overrideText === null;
    const draft = isComposer ? composer.getDraftState() : { rawText: "", pendingFiles: [], replyTarget: null, sandboxMode: "auto" };
    const prevFiles = isComposer ? draft.pendingFiles : [];
    const prevReply = isComposer ? draft.replyTarget : null;
    const text = (isComposer ? draft.rawText : String(overrideText)).trim();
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
        composer.clearReplyAndInput();
      }
      await mergeTopics(srcTop.id, dstTop.id);
      return;
    }
    const grantCmd = parseSlashGrant(text);
    if (grantCmd) {
      const grantTopicID = focusedTopicID || (prevReply && prevReply.topicId) || "";
      if (isComposer) {
        composer.clearReplyAndInput();
      }
      try {
        await api("POST", `/v1/assistant/channels/${encodeURIComponent(activeChannel)}/auth-grant`, {
          topic_id: grantTopicID,
          domain: grantCmd.domain || "vault",
          mode: grantCmd.mode,
          purpose: grantCmd.purpose || "manual slash grant",
        });
        toast(`Domain authorization granted (${grantCmd.domain || "vault"} · ${grantCmd.mode})`, "ok");
        await loadChannelData();
      } catch (err) {
        toast((err && err.message) || "Failed to activate grant", "error");
      }
      return;
    }
    if (isSlashRevoke(text)) {
      const revokeTopicID = focusedTopicID || (prevReply && prevReply.topicId) || "";
      if (isComposer) {
        composer.clearReplyAndInput();
      }
      try {
        const q = revokeTopicID ? `?topic_id=${encodeURIComponent(revokeTopicID)}` : "";
        await api("DELETE", `/v1/assistant/channels/${encodeURIComponent(activeChannel)}/auth-grant${q}`);
        toast("Domain authorization grant revoked", "info");
        await loadChannelData();
      } catch (err) {
        toast((err && err.message) || "Failed to revoke grant", "error");
      }
      return;
    }
    if (isComposer) {
      composer.clearAfterSend();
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
    if (draft.sandboxMode !== "auto") {
      msgPayloadBase.sandbox_mode = draft.sandboxMode;
    }
    await dispatchOptimisticSend(optMsg, msgPayloadBase, true);
  };

  const syncTopicsToggleUI = () => {
    const open = topicsDrawer.isOpen();
    const curTab = typeof topicsDrawer.getActiveTab === "function" ? topicsDrawer.getActiveTab() : "topics";
    shell.classList.toggle("topics-drawer-open", open);
    topicsBtn.classList.toggle("active", open);
    topicsBtn.setAttribute("aria-expanded", String(open));
    jobsBtn.classList.toggle("active", open && curTab === "jobs");
    jobsBtn.setAttribute("aria-expanded", String(open && curTab === "jobs"));
    sessionsEdgeBtn.setAttribute(
      "aria-expanded",
      String(open && curTab === "sessions"),
    );
  };

  const getDrawerTopics = () => {
    const base = allTopicsLoaded ? allTopics : channelTopics;
    if (pendingTopicModelPatch.size === 0) {
      return base;
    }
    return base.map((t) => {
      if (!t || !pendingTopicModelPatch.has(t.id)) {
        return t;
      }
      return { ...t, model: pendingTopicModelPatch.get(t.id).model };
    });
  };

  const stopOtherChannelTopic = async (topicID, targetChannel) => {
    try {
      const res = await api("POST", `/v1/assistant/channels/${encodeURIComponent(targetChannel)}/cancel`, {
        topic_id: topicID,
        clear_queued: false,
      });
      if (res && (res.cancelled_run || res.cancelled_queued > 0)) {
        toast("Stopping run…", "info");
      } else {
        toast("Run already finished", "info");
      }
      void loadAllTopics();
    } catch (err) {
      toast((err && err.message) || "Failed stopping run", "error");
    }
  };

  let sessionsListCache = null;
  let lastDrawerSummary = null;
  let lastTopicsNeeds = false;
  const syncDrawerCombinedBadge = () => {
    const activeTopics = getDrawerTopics();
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

  const schedulesPane = createSchedulesDrawerPane({
    signal,
    activeChannel,
    onNavigate: (h) => ctx.navigate(h),
    onPrefillChat: (promptText) => {
      if (typeof window !== "undefined" && window.innerWidth <= 900) {
        topicsDrawer.setOpen(false);
        syncTopicsToggleUI();
      }
      composer.prefillText(promptText);
    },
    onOpenSettings: (tab) => openAssistantSettingsModal(() => ctx.refresh(), (h) => ctx.navigate(h), { initialTab: tab }),
    onBadgeChange: ({ count }) => {
      syncJobsCountUI(count);
    },
  });

  let schedulesCountLoaded = false;
  const syncJobsCountUI = (count) => {
    schedulesCountLoaded = true;
    const n = Math.max(0, Number(count || 0));
    jobsBtnCount.textContent = n > 0 ? String(n) : "";
    jobsBtnCount.classList.toggle("hidden", n === 0);
    topicsDrawer.setSchedulesBadge({ count: n });
  };
  const syncJobsCountFromOverview = () => {
    if (schedulesCountLoaded) {
      return;
    }
    const asst = state.overview && state.overview.assistant;
    if (!asst) {
      return;
    }
    const fallback = typeof asst.active_schedules === "number" ? asst.active_schedules : Number(asst.enabled_timers || 0);
    const n = Math.max(0, Number(fallback || 0));
    jobsBtnCount.textContent = n > 0 ? String(n) : "";
    jobsBtnCount.classList.toggle("hidden", n === 0);
    topicsDrawer.setSchedulesBadge({ count: n });
  };
  const syncInboxCountFromOverview = () => {
    const asst = state.overview && state.overview.assistant;
    if (!asst) {
      return;
    }
    const n = Math.max(0, Number(asst.attention_count || 0) + Number(asst.unread_digest || 0));
    inboxBtnCount.textContent = n > 0 ? String(n) : "";
    inboxBtnCount.classList.toggle("hidden", n === 0);
  };

  const topicsDrawer = createTopicsDrawer({
    onFocusTopic: (tid, topicObj) => {
      const targetCh = (topicObj && topicObj.channel_id) || "";
      if (tid && targetCh && targetCh !== activeChannel && ctx && typeof ctx.navigate === "function") {
        if (typeof window !== "undefined" && window.innerWidth <= 900) {
          topicsDrawer.setOpen(false);
        }
        ctx.navigate(`#chat/${encodeURIComponent(targetCh)}?topic=${encodeURIComponent(tid)}`);
        return;
      }
      void setFocusedTopic(tid);
    },
    onCreateTopic: openCreateTopicModal,
    onToggleStatus: (t, nextStatus) => void patchTopic(t.id, { status: nextStatus }, t.channel_id),
    onTogglePin: (t) => void patchTopic(t.id, { pinned: !t.pinned }, t.channel_id),
    onStopTopic: (tid, topicObj) => {
      const targetCh = (topicObj && topicObj.channel_id) || "";
      if (targetCh && targetCh !== activeChannel) {
        void stopOtherChannelTopic(tid, targetCh);
        return;
      }
      void streamCtrl.cancelStreamRun(tid, null);
    },
    onMergeTopic: (src, dst) => void mergeTopics(src.id, dst.id, src.channel_id),
    onRenameTopic: (t, title) => void patchTopic(t.id, { title }, t.channel_id),
    onClose: () => syncTopicsToggleUI(),
    sessionsPane,
    schedulesPane,
    initialTab: drawerPrefs.tab,
    hideTopicsTab: false,
    onTabChange: (tab) => {
      saveChatDrawerTab(tab);
      syncTopicsToggleUI();
    },
    onOpenChange: (open) => saveChatDrawerOpen(open),
  });

  const syncFocusAndDrawerUI = () => {
    syncDrawerCombinedBadge();
    topicsDrawer.update({ channel: activeChannel, topics: getDrawerTopics(), focusedTopicID });
    if (state.activeChatTopic !== focusedTopicID) {
      state.activeChatTopic = focusedTopicID;
      syncWebPresence();
    }
    streamCtrl.syncStreamBubblesBox();
    streamCtrl.renderActivityStrip();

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

  jobsBtn.addEventListener("click", () => {
    if (topicsDrawer.isOpen() && typeof topicsDrawer.getActiveTab === "function" && topicsDrawer.getActiveTab() === "jobs") {
      topicsDrawer.setOpen(false);
    } else {
      topicsDrawer.setActiveTab("jobs");
      topicsDrawer.setOpen(true);
    }
    syncTopicsToggleUI();
  });

  sessionsEdgeBtn.addEventListener("click", () => {
    topicsDrawer.setActiveTab("sessions");
    topicsDrawer.setOpen(true);
    syncTopicsToggleUI();
  });

  const loadAllTopics = async () => {
    const seq = ++allTopicsLoadSeq;
    try {
      const res = await api("GET", "/v1/assistant/topics?channel=all", undefined, { signal });
      if (seq !== allTopicsLoadSeq || (signal && signal.aborted)) {
        return;
      }
      allTopics = Array.isArray(res && res.topics) ? res.topics : [];
      allTopicsLoaded = true;
      for (const [tid, pending] of pendingTopicModelPatch) {
        const idx = allTopics.findIndex((t) => t && t.id === tid);
        if (idx >= 0) {
          allTopics[idx] = { ...allTopics[idx], model: pending.model };
        }
      }
      syncFocusAndDrawerUI();
    } catch {
      // non-fatal fallback to active channel topics
    }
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
      if (allTopicsLoaded) {
        allTopics = mergeChannelTopicsSnapshot(allTopics, activeChannel, channelTopics);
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
      updateHostExecGrantPill(msgRes.auth_grant || null, msgRes.host_exec_grant || null, msgRes.auth_grants || null);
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
      streamCtrl.setQueuedCount(Number(msgRes.queued_count || 0));
      const serverRuns = Array.isArray(msgRes.active_runs) ? msgRes.active_runs : msgRes.active_run ? [msgRes.active_run] : [];
      streamCtrl.syncServerActiveRuns(serverRuns);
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

  const locCtrl = createChatLocationController({
    isEventsFeed,
    initialPrecision: (cfgView.location && cfgView.location.precision) || "coarse",
    signal,
    sendMessage,
  });

  const streamCtrl = createChatStreamController({
    signal,
    activeChannel,
    isEventsFeed,
    streamsBox,
    activityStripEl,
    statusDot,
    connectionBannerPill,
    autoApprovePill,
    getFocusedTopicID: () => focusedTopicID,
    getTopicByID: () => topicByID,
    getDetailVisibility: () => detailVisibility,
    isNearBottom: (threshold) => isNearBottom(msgListEl, threshold),
    scrollMessagesToBottom,
    setFocusedTopic,
    syncStatusBarVisibility,
    loadChannelData,
    refreshAllTopics: loadAllTopics,
    renderChannelAttentionUI,
    fetchLocationStatus: locCtrl.fetchLocationStatus,
    onLocationUpdated: locCtrl.handleLocationUpdated,
    sessionsPane,
    schedulesPane,
    syncDrawerCombinedBadge,
    dismissPendingApproval,
    onChannelReset: () => {
      for (const apr of pendingApprovals) {
        if (apr && apr.id) {
          decidedApprovalIDs.add(apr.id);
        }
      }
      trimApprovalSet(decidedApprovalIDs);
      inFlightApprovalIDs.clear();
      pendingApprovals = [];
      optimisticMsgs = [];
      confirmedSentMsgs.clear();
      renderApprovalsBox();
    },
  });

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

  const composer = createChatComposer({
    signal,
    activeChannel,
    isEventsFeed,
    sandboxEnabled,
    transcribeEnabled,
    activityStripEl,
    locBtn: locCtrl.locBtn,
    getFocusedTopicID: () => focusedTopicID,
    getChannelTopics: () => channelTopics,
    getTopicByID: () => topicByID,
    onSend: sendMessage,
    onBeforeOpenActionsMenu: closeMoreMenu,
    onWorkspaceMutated: () => void refreshWorkspaceCount(),
    onFocusInput,
  });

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
        topicsDrawer.update({ channel: activeChannel, topics: getDrawerTopics(), focusedTopicID });
      }
      try {
        const res = await api("PATCH", `/v1/assistant/topics/${encodeURIComponent(tid)}`, { model: nextModel });
        const curPending = pendingTopicModelPatch.get(tid);
        if (curPending && curPending.seq === seq) {
          pendingTopicModelPatch.delete(tid);
          if (res && res.topic && topicByID.has(tid)) {
            topicByID.get(tid).model = res.topic.model || "";
            if (allTopicsLoaded) {
              allTopics = allTopics.map((t) => (t && t.id === tid ? { ...t, model: res.topic.model || "" } : t));
            }
            topicsDrawer.update({ channel: activeChannel, topics: getDrawerTopics(), focusedTopicID });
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
    streamCtrl.refreshAllStreamHeaders();
  });
  modelOverridePill.addEventListener("click", () => {
    void applyModelSelection("");
  });
  syncModelSelectForActiveView();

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
  hostExecGrantPill.addEventListener("click", async () => {
    try {
      const params = new URLSearchParams();
      if (focusedTopicID) {
        params.set("topic_id", focusedTopicID);
      }
      if (activeAuthGrants.length === 1 && activeAuthGrants[0] && activeAuthGrants[0].domain) {
        params.set("domain", activeAuthGrants[0].domain);
      }
      const qs = params.toString();
      await api("DELETE", `/v1/assistant/channels/${encodeURIComponent(activeChannel)}/auth-grant${qs ? `?${qs}` : ""}`);
      toast("Domain authorization grant revoked", "info");
      await loadChannelData();
    } catch (err) {
      toast(err.message, "error");
    }
  });

  const openWorkspaceModal = () =>
    openSandboxWorkspaceModal({
      activeChannel,
      focusedTopicID,
      channelTopics,
      fileInput: composer.fileInput,
      signal,
      onMutated: () => void refreshWorkspaceCount(),
      onFocusTopic: (tid) => {
        closeModal();
        void setFocusedTopic(tid);
      },
    });
  workBtn.addEventListener("click", () => void openWorkspaceModal());

  const onDocClickActions = (ev) => {
    if (!composer.actionsMenuEl.classList.contains("hidden") && !composer.actionsMenuEl.contains(ev.target) && ev.target !== composer.attachBtn) {
      composer.closeActionsMenu();
    }
    if (!moreMenuEl.classList.contains("hidden") && !moreWrap.contains(ev.target)) {
      closeMoreMenu();
    }
  };
  document.addEventListener("click", onDocClickActions);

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
      inboxBtn,
      topicsBtn,
      jobsBtn,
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
              streamCtrl.clearAllStreams();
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

  const shell = el(
    "div",
    { className: "chat-shell" },
    topbar,
    statusBar,
    focusBar,
    msgListEl,
    composer.composerBox,
    sessionsEdgeBtn,
    topicsDrawer.backdropEl,
    topicsDrawer.drawerEl,
  );
  main.appendChild(shell);
  syncDrawerCombinedBadge();
  syncJobsCountFromOverview();
  syncInboxCountFromOverview();
  if (drawerPrefs.open) {
    topicsDrawer.setOpen(true);
    syncTopicsToggleUI();
  }

  void loadAllTopics();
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
  void locCtrl.fetchLocationStatus();

  syncViewport({ preserveScroll: jumpedToMsg });
  window.addEventListener("resize", syncViewport);
  if (window.visualViewport) {
    window.visualViewport.addEventListener("resize", syncViewport);
    window.visualViewport.addEventListener("scroll", syncViewport);
  }

  const onOverviewUpdated = () => {
    syncDrawerCombinedBadge();
    syncJobsCountFromOverview();
    syncInboxCountFromOverview();
  };
  window.addEventListener("fleet-user-active", emitVisibleChatReceipts);
  window.addEventListener("fleet-overview-updated", onOverviewUpdated);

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
    } else if (ev.data.type === "fleet-widget-action" || ev.data.type === "fleet-widget-submit" || ev.data.jsonrpc === "2.0") {
      void handleWidgetBridgeMessage(ev, frame, {
        confirmPrompt: (text, info) => requestWidgetPromptConfirmation(frame, text, info),
        onBlocked: (directive) => toast(`Blocked privileged widget directive (${directive})`, "warn"),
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
      if (!composer.actionsMenuEl.classList.contains("hidden")) {
        ev.preventDefault();
        composer.closeActionsMenu();
        composer.attachBtn.focus();
        return;
      }
    }
    if ((ev.metaKey || ev.ctrlKey) && ev.shiftKey && ev.key.toLowerCase() === "i") {
      ev.preventDefault();
      openInboxModal(ctx);
      return;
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
    if ((ev.metaKey || ev.ctrlKey) && ev.shiftKey && ev.key.toLowerCase() === "j") {
      ev.preventDefault();
      if (topicsDrawer.isOpen() && typeof topicsDrawer.getActiveTab === "function" && topicsDrawer.getActiveTab() === "jobs") {
        topicsDrawer.setOpen(false);
      } else {
        topicsDrawer.setActiveTab("jobs");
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

  state.routeCleanup = () => {
    for (const fr of msgListEl.querySelectorAll("iframe.gen-widget-frame")) {
      if (typeof fr._fleetCancelPendingConfirm === "function") {
        fr._fleetCancelPendingConfirm();
      }
    }
    composer.destroy();
    streamCtrl.destroy();
    sessionsPane.destroy();
    schedulesPane.destroy();
    closeTopicPopover();
    unsubOAuth();
    document.removeEventListener("click", onDocClickActions);
    window.removeEventListener("keydown", onKeyShortcut);
    window.removeEventListener("fleet-user-active", emitVisibleChatReceipts);
    window.removeEventListener("fleet-overview-updated", onOverviewUpdated);
    window.removeEventListener("message", onWindowMsg);
    window.removeEventListener("fleet-theme-change", syncWidgetThemes);
    window.removeEventListener("resize", syncViewport);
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
