import { api, badge, clear, closeModal, el, formatDuration, isUserActivelyViewing, openModal, relTime, section, sendReadReceipt, state, syncWebPresence, toast } from "./lib.js";
import { openAgentInspectModal, openFollowUpModal } from "./agents.js";
import { renderNotifyJobsSection } from "./notify_jobs.js";
import { applyTopicTone } from "./chat_topics.js";
import { parseHostExecApprovalDetails } from "./chat_messages.js";

const FILTER_TABS = [
  { id: "all", label: "All" },
  { id: "digest", label: "Digest" },
  { id: "sessions", label: "Sessions" },
  { id: "topics", label: "Action Items" },
  { id: "approvals", label: "Approvals" },
  { id: "notify", label: "Notify Jobs" },
  { id: "mutes", label: "Mutes" },
];

let savedInboxTab = "all";

export function formatAttentionStateBadge(st) {
  const s = String(st || "").toLowerCase();
  switch (s) {
    case "waiting_permission":
      return { label: "Needs Approval", variant: "warn" };
    case "waiting_question":
      return { label: "Needs Answer", variant: "warn" };
    case "idle":
    case "idle_finished":
      return { label: "Idle · Ready", variant: "info" };
    case "needs_user":
      return { label: "Needs Action", variant: "warn" };
    default:
      return { label: st || "Open", variant: "neutral" };
  }
}

export function canRemoteApproveAgent(ag) {
  const caps = (ag && (ag.effective_capabilities || ag.capabilities)) || null;
  return Boolean(caps && caps.remote_approve && caps.remote_approve.ok);
}

export function formatSessionLatestText(item) {
  if (!item) {
    return "";
  }
  const pa = item.pending_action;
  if (pa && (pa.tool || pa.detail)) {
    const tool = pa.tool ? `${pa.tool}: ` : "";
    return `${tool}${pa.detail || ""}`.trim();
  }
  const lp = item.live_progress;
  if (lp && (lp.phase || lp.recent_text || lp.last_error)) {
    return String(lp.last_error || lp.phase || lp.recent_text).trim();
  }
  if (item.last_assistant) {
    return String(item.last_assistant).trim();
  }
  return String(item.summary || "").trim();
}

export function groupAttentionItems(feed) {
  const src = feed && typeof feed === "object" ? feed : {};
  const agents = Array.isArray(src.agents) ? src.agents : [];
  const topics = Array.isArray(src.topics) ? src.topics : [];
  const approvals = Array.isArray(src.approvals) ? src.approvals : [];
  const digest = Array.isArray(src.digest) ? src.digest : [];
  const mutes = Array.isArray(src.mutes) ? src.mutes : [];
  const notifyJobs = Array.isArray(src.notify_jobs) ? src.notify_jobs : [];
  const retiredNotifyJobs = Array.isArray(src.retired_notify_jobs) ? src.retired_notify_jobs : [];

  const waitingAgents = [];
  const idleAgents = [];
  for (const ag of agents) {
    if (!ag) {
      continue;
    }
    if (ag.state === "waiting_permission" || ag.state === "waiting_question") {
      waitingAgents.push(ag);
    } else {
      idleAgents.push(ag);
    }
  }

  const unreadDigest = src.counts && typeof src.counts.unread_digest === "number"
    ? src.counts.unread_digest
    : digest.length;

  const counts = src.counts || {
    total: waitingAgents.length + idleAgents.length + topics.length + approvals.length,
    waiting_agents: waitingAgents.length,
    idle_agents: idleAgents.length,
    topics: topics.length,
    approvals: approvals.length,
    unread_digest: unreadDigest,
  };

  return { approvals, waitingAgents, idleAgents, topics, digest, mutes, notifyJobs, retiredNotifyJobs, counts };
}

export function filterAttentionFeed(feed, tab = "all") {
  const grouped = groupAttentionItems(feed);
  const t = String(tab || "all").toLowerCase();
  switch (t) {
    case "digest":
      return {
        approvals: [],
        waitingAgents: [],
        idleAgents: [],
        topics: [],
        digest: grouped.digest,
        mutes: [],
        notifyJobs: [],
        retiredNotifyJobs: [],
      };
    case "sessions":
      return {
        approvals: [],
        waitingAgents: grouped.waitingAgents,
        idleAgents: grouped.idleAgents,
        topics: [],
        digest: [],
        mutes: [],
        notifyJobs: [],
        retiredNotifyJobs: [],
      };
    case "topics":
      return {
        approvals: [],
        waitingAgents: [],
        idleAgents: [],
        topics: grouped.topics,
        digest: [],
        mutes: [],
        notifyJobs: [],
        retiredNotifyJobs: [],
      };
    case "approvals":
      return {
        approvals: grouped.approvals,
        waitingAgents: [],
        idleAgents: [],
        topics: [],
        digest: [],
        mutes: [],
        notifyJobs: [],
        retiredNotifyJobs: [],
      };
    case "notify":
      return {
        approvals: [],
        waitingAgents: [],
        idleAgents: [],
        topics: [],
        digest: [],
        mutes: [],
        notifyJobs: grouped.notifyJobs,
        retiredNotifyJobs: grouped.retiredNotifyJobs,
      };
    case "mutes":
      return {
        approvals: [],
        waitingAgents: [],
        idleAgents: [],
        topics: [],
        digest: [],
        mutes: grouped.mutes,
        notifyJobs: [],
        retiredNotifyJobs: [],
      };
    default:
      return {
        approvals: grouped.approvals,
        waitingAgents: grouped.waitingAgents,
        idleAgents: grouped.idleAgents,
        topics: grouped.topics,
        digest: grouped.digest,
        mutes: grouped.mutes,
        notifyJobs: grouped.notifyJobs,
        retiredNotifyJobs: grouped.retiredNotifyJobs,
      };
  }
}

function sourceBadgeVariant(source) {
  switch (String(source || "").toLowerCase()) {
    case "slack":
      return "info";
    case "github":
      return "neutral";
    case "infra":
      return "warn";
    default:
      return "neutral";
  }
}

export function buildApprovalCardActions(apr) {
  const toolName = apr && apr.tool_name ? String(apr.tool_name) : "";
  if (toolName === "mcp_elicitation") {
    let args = {};
    try {
      args = JSON.parse((apr && apr.args_json) || "{}");
    } catch {
      args = {};
    }
    const opts = Array.isArray(args.options) && args.options.length > 0
      ? args.options
      : [
          { value: "ALLOW_ONCE", label: "Allow once" },
          { value: "DENY_ONCE", label: "Don't allow" },
        ];
    let allowPrimaryUsed = false;
    return opts.map((opt) => {
      const val = String((opt && opt.value) || "").trim();
      const label = String((opt && opt.label) || val || "Confirm");
      const isDeny = /^DENY_/i.test(val);
      let className = "btn btn-sm";
      if (isDeny) {
        className = "btn btn-sm btn-danger";
      } else if (val === "ALLOW_ONCE" || !allowPrimaryUsed) {
        className = "btn btn-sm btn-primary";
        allowPrimaryUsed = true;
      }
      return {
        label,
        className,
        decision: isDeny ? "deny" : "approve",
        scope: val,
      };
    });
  }
  if (toolName === "frontier_escalation") {
    return [
      { label: "Approve (topic)", className: "btn btn-sm btn-primary", decision: "approve", scope: "topic" },
      { label: "Once", className: "btn btn-sm", decision: "approve", scope: "once" },
      { label: "Deny", className: "btn btn-sm btn-danger", decision: "deny", scope: "" },
    ];
  }
  if (apr && apr.risk_level === "hitl_policy") {
    return [
      { label: "Confirm", className: "btn btn-sm btn-primary", decision: "approve", scope: "once" },
      { label: "Deny", className: "btn btn-sm btn-danger", decision: "deny", scope: "" },
    ];
  }
  const isOnceOnly = Boolean(
    apr &&
      (apr.risk_level === "host_exec" ||
        apr.risk_level === "host_acl_grant" ||
        apr.risk_level === "host_write" ||
        apr.risk_level === "lighthouse_spawn" ||
        toolName === "host_exec" ||
        toolName === "host_request_path_access" ||
        apr.web_only ||
        apr.untrusted_turn),
  );
  if (isOnceOnly) {
    return [
      { label: "Approve once", className: "btn btn-sm btn-primary", decision: "approve", scope: "once" },
      { label: "Deny", className: "btn btn-sm btn-danger", decision: "deny", scope: "" },
    ];
  }
  const dom = apr && apr.domain ? String(apr.domain) : "";
  const actions = [
    { label: "Approve", className: "btn btn-sm btn-primary", decision: "approve", scope: "once" },
    { label: dom ? `Allow ${dom} (30m)` : "Allow for 30 minutes", className: "btn btn-sm", decision: "approve", scope: "ttl_30m" },
  ];
  if (apr && apr.topic_id) {
    actions.push({ label: dom ? `Allow ${dom} (topic)` : "Allow for topic", className: "btn btn-sm", decision: "approve", scope: "topic" });
  }
  actions.push(
    { label: dom ? `Allow ${dom} (session)` : "Allow for session", className: "btn btn-sm", decision: "approve", scope: "session" },
    { label: "Deny", className: "btn btn-sm btn-danger", decision: "deny", scope: "" },
  );
  return actions;
}

function setCardButtonsDisabled(actionsEl, disabled) {
  if (!actionsEl || typeof actionsEl.querySelectorAll !== "function") {
    return;
  }
  for (const btn of actionsEl.querySelectorAll("button")) {
    btn.disabled = disabled;
  }
}

function renderApprovalCard(apr, onChanged, onDismiss = null) {
  const busy = { v: false };
  const actionsRow = el("div", { className: "inbox-actions" });

  const finishDecided = async (msg, kind) => {
    toast(msg, kind);
    if (onDismiss) {
      onDismiss(apr.id);
    }
    try {
      await onChanged();
    } catch {
      // Approval is already decided on server; keep card dismissed.
    }
  };

  const decide = async (decision, scope = "") => {
    if (busy.v) {
      return;
    }
    busy.v = true;
    setCardButtonsDisabled(actionsRow, true);
    try {
      await api("POST", `/v1/assistant/approvals/${encodeURIComponent(apr.id)}/decide`, { decision, scope });
      await finishDecided(decision === "approve" ? "Approved" : "Denied", decision === "approve" ? "ok" : "info");
    } catch (err) {
      if (err && err.status === 409) {
        await finishDecided("Approval already decided", "info");
        return;
      }
      toast((err && err.message) || "Failed to decide approval", "error");
      busy.v = false;
      setCardButtonsDisabled(actionsRow, false);
    }
  };

  for (const act of buildApprovalCardActions(apr)) {
    actionsRow.appendChild(
      el("button", {
        type: "button",
        className: act.className,
        text: act.label,
        onclick: () => decide(act.decision, act.scope),
      }),
    );
  }
  actionsRow.appendChild(
    el("a", {
      href: `#chat/${encodeURIComponent(apr.channel_id || "general")}${apr.topic_id ? `?topic=${encodeURIComponent(apr.topic_id)}` : ""}`,
      className: "btn btn-sm",
      text: "Open Chat",
    }),
  );

  const hostInfo = apr && apr.tool_name === "host_exec" ? parseHostExecApprovalDetails(apr.args_json) : null;
  const hostDetailLine = hostInfo
    ? [
        hostInfo.tier,
        hostInfo.writable ? "writable" : "read-only",
        hostInfo.loc,
        hostInfo.purpose ? `Purpose: ${hostInfo.purpose}` : "",
        hostInfo.jevLabel ? `jev: ${hostInfo.jevLabel}` : "",
        hostInfo.cmd ? `$ ${hostInfo.cmd}` : "",
      ].filter(Boolean).join(" · ")
    : "";

  return el(
    "article",
    { className: "card inbox-card inbox-card-waiting" },
    el(
      "div",
      { className: "inbox-card-top" },
      el("div", { className: "inbox-card-title-row" }, badge("Approval", "danger"), el("strong", { text: apr.tool_name || "Tool Approval" })),
      el("span", { className: "inbox-meta", text: `#${apr.channel_id || "general"} · ${relTime(apr.created_at)}` }),
    ),
    apr.summary ? el("div", { className: "inbox-excerpt", text: apr.summary }) : null,
    hostDetailLine ? el("div", { className: "small muted", text: hostDetailLine }) : null,
    actionsRow,
  );
}

function renderAgentCard(ag, ctx, onChanged) {
  const isWaiting = ag.state === "waiting_permission" || ag.state === "waiting_question";
  const stBadge = formatAttentionStateBadge(ag.state);
  const latestText = formatSessionLatestText(ag);
  const repoLabel = ag.repo ? `${ag.repo}${ag.branch ? `@${ag.branch}` : ""}` : "";
  const ageSecs = isWaiting && typeof ag.waiting_seconds === "number" ? ag.waiting_seconds : ag.state_age_seconds;

  const metaParts = [
    `${ag.harness || "agent"} · ${ag.device || "unknown"}`,
    repoLabel,
    ag.git_diff_stat || "",
    typeof ageSecs === "number" && ageSecs > 0 ? formatDuration(ageSecs) : relTime(ag.updated_at),
  ].filter(Boolean);

  const busy = { v: false };
  const actionsRow = el("div", { className: "inbox-actions" });

  const runCardAction = async (fn) => {
    if (busy.v) {
      return;
    }
    busy.v = true;
    setCardButtonsDisabled(actionsRow, true);
    try {
      await fn();
    } finally {
      busy.v = false;
      setCardButtonsDisabled(actionsRow, false);
    }
  };

  const ackSession = () =>
    runCardAction(async () => {
      try {
        await api("POST", `/v1/assistant/attention/sessions/${encodeURIComponent(ag.session_id)}/ack`, {
          state_changed_at: ag.state_changed_at || ag.updated_at || "",
        });
        await onChanged();
      } catch (err) {
        toast((err && err.message) || "Failed to acknowledge session", "error");
      }
    });

  const askAssistant = () =>
    runCardAction(async () => {
      try {
        const res = await api("POST", `/v1/assistant/attention/sessions/${encodeURIComponent(ag.session_id)}/investigate`);
        const targetCh = (res && res.channel_id) || "general";
        toast(`Queued inspection in #${targetCh}`, "ok");
        if (res && res.topic_id) {
          ctx.navigate(`#chat/${encodeURIComponent(targetCh)}?topic=${encodeURIComponent(res.topic_id)}`);
        }
      } catch (err) {
        toast((err && err.message) || "Failed to start investigation", "error");
      }
    });

  const respondSession = (payload) =>
    runCardAction(async () => {
      try {
        const res = await api("POST", `/v1/sessions/${encodeURIComponent(ag.session_id)}/respond`, {
          action_id: (ag.pending_action && ag.pending_action.action_id) || "",
          ...payload,
        });
        toast(`Sent ${res.decision} via ${res.via}`, "ok");
        await onChanged();
      } catch (err) {
        const code = err && err.data && err.data.error;
        if (code === "action_already_resolved" || err.status === 409) {
          toast("Already resolved locally", "info");
          await onChanged();
          return;
        }
        toast((err && err.message) || "Failed to respond to session", "error");
      }
    });

  const remoteApproveOK = isWaiting && canRemoteApproveAgent(ag);
  let questionOptions = [];
  if (isWaiting && ag.state === "waiting_question" && ag.pending_action && ag.pending_action.options) {
    try {
      const parsed = JSON.parse(ag.pending_action.options);
      if (Array.isArray(parsed)) {
        questionOptions = parsed.slice(0, 4);
      }
    } catch {
      questionOptions = [];
    }
  }

  if (remoteApproveOK && ag.state === "waiting_permission") {
    actionsRow.append(
      el("button", { type: "button", className: "btn btn-sm btn-primary", text: "Approve", onclick: () => respondSession({ decision: "approve" }) }),
      el("button", { type: "button", className: "btn btn-sm btn-danger", text: "Deny", onclick: () => respondSession({ decision: "deny" }) }),
    );
  } else if (remoteApproveOK && ag.state === "waiting_question" && questionOptions.length > 0) {
    questionOptions.forEach((opt, idx) => {
      actionsRow.appendChild(
        el("button", {
          type: "button",
          className: "btn btn-sm btn-primary",
          text: String(opt),
          onclick: () => respondSession({ decision: "answer", option_index: idx + 1, answer: String(opt) }),
        }),
      );
    });
    actionsRow.appendChild(
      el("button", {
        type: "button",
        className: "btn btn-sm",
        text: "Other…",
        onclick: () => openAgentInspectModal(ag.session_id, () => onChanged()),
      }),
    );
  } else if (remoteApproveOK && ag.state === "waiting_question") {
    actionsRow.appendChild(
      el("button", {
        type: "button",
        className: "btn btn-sm btn-primary",
        text: "Answer",
        onclick: () => openAgentInspectModal(ag.session_id, () => onChanged()),
      }),
    );
  } else if (isWaiting && !remoteApproveOK) {
    const uiHint = ((ag.effective_capabilities || ag.capabilities || {}).remote_ui || "provider app").replace(/_/g, " ");
    actionsRow.appendChild(badge(`Approve in ${uiHint}`, "neutral"));
  }

  if (!isWaiting) {
    actionsRow.appendChild(
      el("button", {
        type: "button",
        className: "btn btn-sm btn-primary",
        text: "Reply",
        onclick: () => openFollowUpModal(ag, () => onChanged()),
      }),
    );
  }
  actionsRow.append(
    el("button", {
      type: "button",
      className: isWaiting && !remoteApproveOK ? "btn btn-sm btn-primary" : "btn btn-sm",
      text: "Inspect",
      onclick: () => openAgentInspectModal(ag.session_id, () => onChanged()),
    }),
    el("button", {
      type: "button",
      className: "btn btn-sm",
      text: "Ask Assistant",
      onclick: askAssistant,
    }),
    el("button", {
      type: "button",
      className: "btn btn-sm",
      text: "Done",
      onclick: ackSession,
    }),
  );

  return el(
    "article",
    { className: `card inbox-card ${isWaiting ? "inbox-card-waiting" : "inbox-card-idle"}` },
    el(
      "div",
      { className: "inbox-card-top" },
      el(
        "div",
        { className: "inbox-card-title-row" },
        badge(stBadge.label, stBadge.variant),
        el("strong", { text: ag.name || ag.title || ag.session_id }),
      ),
      el("span", { className: "inbox-meta", text: metaParts.join(" · ") }),
    ),
    latestText ? el("div", { className: "inbox-excerpt", text: latestText }) : null,
    actionsRow,
  );
}

function renderTopicCard(top, ctx, onChanged) {
  const act = async (action, hours = 0) => {
    try {
      await api("POST", `/v1/assistant/attention/topics/${encodeURIComponent(top.topic_id)}/action`, { action, hours });
      await onChanged();
    } catch (err) {
      toast(err.message || "Topic action failed", "error");
    }
  };

  const chatHash = `#chat/${encodeURIComponent(top.channel_id || "general")}?topic=${encodeURIComponent(top.topic_id)}`;
  const card = el(
    "article",
    { className: "card inbox-card" },
    el(
      "div",
      { className: "inbox-card-top" },
      el(
        "div",
        { className: "inbox-card-title-row" },
        badge(top.source || "ops", sourceBadgeVariant(top.source)),
        el("strong", { text: top.title || top.slug || top.topic_id }),
      ),
      el("span", { className: "inbox-meta", text: `#${top.channel_id} · ${relTime(top.updated_at)}` }),
    ),
    top.summary ? el("div", { className: "inbox-excerpt", text: top.summary }) : null,
    el(
      "div",
      { className: "inbox-actions" },
      el("button", {
        type: "button",
        className: "btn btn-sm btn-primary",
        text: "Open",
        onclick: () => ctx.navigate(chatHash),
      }),
      el("button", {
        type: "button",
        className: "btn btn-sm",
        text: "Done",
        onclick: () => act("done"),
      }),
      top.can_mute
        ? el("button", {
            type: "button",
            className: "btn btn-sm",
            text: "Snooze 4h",
            onclick: () => act("snooze", 4),
          })
        : null,
      top.can_mute
        ? el("button", {
            type: "button",
            className: "btn btn-sm",
            text: top.mute_label || "Mute",
            onclick: () => act("mute"),
          })
        : null,
    ),
  );
  applyTopicTone(card, top.topic_id);
  return card;
}

function renderMuteCard(rule, onChanged) {
  const unmute = async () => {
    try {
      await api("DELETE", `/v1/assistant/mutes/${encodeURIComponent(rule.id)}`);
      toast("Mute removed", "ok");
      await onChanged();
    } catch (err) {
      toast(err.message || "Failed to remove mute", "error");
    }
  };
  const target = [rule.pattern ? `pattern:${rule.pattern}` : "", rule.subject || "", rule.actor ? `actor:${rule.actor}` : ""]
    .filter(Boolean)
    .join(" · ");
  const expiryText = rule.until ? `Snoozed until ${relTime(rule.until)}` : "Permanent mute";

  return el(
    "article",
    { className: "card inbox-card" },
    el(
      "div",
      { className: "inbox-card-top" },
      el("div", { className: "inbox-card-title-row" }, badge(rule.until ? "Snooze" : "Muted", "neutral"), el("strong", { text: target || rule.id })),
      el("span", { className: "inbox-meta", text: expiryText }),
    ),
    rule.reason ? el("div", { className: "inbox-excerpt", text: rule.reason }) : null,
    el("div", { className: "inbox-actions" }, el("button", { type: "button", className: "btn btn-sm", text: "Unmute", onclick: unmute })),
  );
}

function renderDigestCard(item, ctx, onChanged) {
  const busy = { v: false };
  const actionsRow = el("div", { className: "inbox-actions" });
  const channelSel = el(
    "select",
    { className: "input input-sm", "aria-label": "Target channel" },
    el("option", { value: "general", text: "#general" }),
    el("option", { value: "work", text: "#work" }),
  );
  channelSel.value = item && item.target_channel === "work" ? "work" : "general";

  const noteInput = el("textarea", {
    className: "input digest-escalate-note",
    placeholder: "Optional prompt/instructions (e.g., focus only on one item or ask assistant to investigate)...",
  });

  const submitBtn = el("button", { type: "button", className: "btn btn-sm btn-primary", text: "Send to Assistant" });
  const cancelBtn = el("button", { type: "button", className: "btn btn-sm", text: "Cancel" });
  const escalateBox = el(
    "div",
    { className: "digest-escalate-box hidden" },
    el("div", { className: "digest-escalate-row" }, el("span", { className: "small muted", text: "Escalate to:" }), channelSel),
    noteInput,
    el("div", { className: "digest-escalate-row" }, submitBtn, cancelBtn),
  );

  const setBusy = (on) => {
    busy.v = on;
    for (const b of actionsRow.querySelectorAll("button")) {
      b.disabled = on;
    }
    submitBtn.disabled = on;
    cancelBtn.disabled = on;
  };

  submitBtn.addEventListener("click", async () => {
    if (busy.v) {
      return;
    }
    setBusy(true);
    try {
      const ch = channelSel.value || "general";
      const res = await api("POST", `/v1/assistant/digest/${encodeURIComponent(item.id)}/escalate`, {
        channel_id: ch,
        note: noteInput.value.trim(),
      });
      toast(`Escalated to #${(res && res.channel_id) || ch}`, "ok");
      await onChanged();
      if (res && res.topic_id && typeof ctx.navigate === "function") {
        ctx.navigate(`#chat/${encodeURIComponent(res.channel_id || ch)}?topic=${encodeURIComponent(res.topic_id)}`);
      }
    } catch (err) {
      toast((err && err.message) || "Failed to escalate digest item", "error");
    } finally {
      setBusy(false);
    }
  });

  cancelBtn.addEventListener("click", () => {
    escalateBox.classList.add("hidden");
  });

  actionsRow.appendChild(
    el("button", {
      type: "button",
      className: "btn btn-sm btn-primary",
      text: "Escalate",
      onclick: () => {
        escalateBox.classList.toggle("hidden");
        if (!escalateBox.classList.contains("hidden")) {
          noteInput.focus();
        }
      },
    }),
  );
  actionsRow.appendChild(
    el("button", {
      type: "button",
      className: "btn btn-sm",
      text: "Dismiss",
      onclick: async () => {
        if (busy.v) {
          return;
        }
        setBusy(true);
        try {
          await api("POST", `/v1/assistant/digest/${encodeURIComponent(item.id)}/dismiss`);
          toast("Dismissed digest item", "ok");
          await onChanged();
        } catch (err) {
          toast((err && err.message) || "Failed to dismiss digest item", "error");
        } finally {
          setBusy(false);
        }
      },
    }),
  );

  const metaParts = [item.source || "", relTime(item.updated_at || item.created_at)].filter(Boolean);
  const bullets = Array.isArray(item.bullets) && item.bullets.length > 0
    ? el("ul", { className: "digest-bullets" }, ...item.bullets.map((b) => el("li", { text: String(b) })))
    : null;

  return el(
    "article",
    { className: "card inbox-card" },
    el(
      "div",
      { className: "inbox-card-top" },
      el(
        "div",
        { className: "inbox-card-title-row" },
        badge(item.category || item.source || "digest", sourceBadgeVariant(item.source || item.category)),
        item.event_count > 1 ? badge(`${item.event_count} events`, "neutral") : null,
        el("strong", { text: item.title || item.id }),
      ),
      el("span", { className: "inbox-meta", text: metaParts.join(" · ") }),
    ),
    item.summary ? el("div", { className: "inbox-excerpt", text: item.summary }) : null,
    bullets,
    actionsRow,
    escalateBox,
  );
}

export async function renderInbox(container, ctx, sub = "", opts = {}) {
  const isModal = Boolean(opts && opts.isModal);
  const initial = (opts && opts.initialTab) || sub;
  let activeTab = FILTER_TABS.some((t) => t.id === initial) ? initial : savedInboxTab;
  savedInboxTab = activeTab;
  let feed = null;
  let refreshTimer = null;
  let pollTimer = null;
  let loadSeq = 0;
  let lastFilteredApprovals = [];
  const decidedApprovalIDs = new Set();
  syncWebPresence();

  const emitVisibleInboxReceipts = () => {
    if (!isUserActivelyViewing() || activeTab === "notify" || lastFilteredApprovals.length === 0) {
      return;
    }
    const approvalIDs = lastFilteredApprovals.map((a) => a && a.id).filter(Boolean);
    if (approvalIDs.length > 0) {
      void sendReadReceipt({ approvalIDs });
    }
  };

  const loadFeed = async (showErr = true) => {
    const seq = ++loadSeq;
    try {
      const nextFeed = await api("GET", "/v1/assistant/attention", undefined, { signal: ctx.signal });
      if (seq !== loadSeq || (ctx.signal && ctx.signal.aborted)) {
        return;
      }
      if (nextFeed && Array.isArray(nextFeed.approvals)) {
        const beforeLen = nextFeed.approvals.length;
        nextFeed.approvals = nextFeed.approvals.filter((a) => a && !decidedApprovalIDs.has(a.id));
        const removed = beforeLen - nextFeed.approvals.length;
        if (removed > 0 && nextFeed.counts) {
          if (typeof nextFeed.counts.approvals === "number") {
            nextFeed.counts.approvals = nextFeed.approvals.length;
          }
          if (typeof nextFeed.counts.total === "number") {
            nextFeed.counts.total = Math.max(0, nextFeed.counts.total - removed);
          }
        }
      }
      feed = nextFeed;
      draw();
    } catch (err) {
      if ((err && err.name === "AbortError") || (ctx.signal && ctx.signal.aborted) || seq !== loadSeq) {
        return;
      }
      if (showErr) {
        clear(container);
        container.appendChild(el("div", { className: "alert-banner alert-danger", text: `Unable to load Attention Inbox: ${err.message}` }));
      }
    }
  };

  const dismissApprovalLocally = (approvalID) => {
    const cleanID = String(approvalID || "").trim();
    if (!cleanID) {
      return;
    }
    decidedApprovalIDs.add(cleanID);
    while (decidedApprovalIDs.size > 200) {
      const oldest = decidedApprovalIDs.values().next().value;
      if (oldest === undefined) {
        break;
      }
      decidedApprovalIDs.delete(oldest);
    }
    if (!feed || !Array.isArray(feed.approvals)) {
      return;
    }
    const prevLen = feed.approvals.length;
    feed.approvals = feed.approvals.filter((a) => a && a.id !== cleanID);
    const removed = prevLen - feed.approvals.length;
    if (removed > 0) {
      if (feed.counts) {
        if (typeof feed.counts.approvals === "number") {
          feed.counts.approvals = feed.approvals.length;
        }
        if (typeof feed.counts.total === "number") {
          feed.counts.total = Math.max(0, feed.counts.total - removed);
        }
      }
      draw();
    }
  };

  const refreshAfterAction = async () => {
    if (typeof window !== "undefined") {
      window.dispatchEvent(new CustomEvent("fleet-overview-refresh"));
    }
    await loadFeed(false);
  };

  const tabCount = (id, counts, mutesCount, notifyCount, digestCount) => {
    switch (id) {
      case "all":
        return (counts.total || 0) + digestCount;
      case "digest":
        return digestCount;
      case "sessions":
        return (counts.waiting_agents || 0) + (counts.idle_agents || 0);
      case "topics":
        return counts.topics || 0;
      case "approvals":
        return counts.approvals || 0;
      case "notify":
        return notifyCount;
      case "mutes":
        return mutesCount;
      default:
        return 0;
    }
  };

  const draw = () => {
    if (ctx.signal && ctx.signal.aborted) {
      return;
    }
    const grouped = groupAttentionItems(feed);
    const filtered = filterAttentionFeed(feed, activeTab);
    clear(container);

    const digestCount = grouped.counts && typeof grouped.counts.unread_digest === "number"
      ? grouped.counts.unread_digest
      : grouped.digest.length;

    const filterButtons = FILTER_TABS.map((t) => {
      const cnt = tabCount(t.id, grouped.counts, grouped.mutes.length, grouped.notifyJobs.length, digestCount);
      return el(
        "button",
        {
          type: "button",
          className: `chip${activeTab === t.id ? " chip-active" : ""}`,
          onclick: () => {
            activeTab = t.id;
            savedInboxTab = t.id;
            draw();
          },
        },
        el("span", { text: t.label }),
        cnt > 0 ? el("span", { className: "chip-count", text: String(cnt) }) : null,
      );
    });

    container.appendChild(
      el(
        "div",
        { className: "inbox-toolbar" },
        el(
          "div",
          { className: "inbox-toolbar-head" },
          isModal ? el("span", { className: "small muted", text: "Triage approvals, idle sessions, action items, and digest summaries" }) : el("h2", { className: "page-title", text: "Attention Inbox" }),
          el(
            "div",
            { className: "inbox-toolbar-actions" },
            el("button", {
              type: "button",
              className: "btn btn-sm",
              text: "Audit Log (#events)",
              onclick: () => ctx.navigate("#chat/events"),
            }),
            el("button", { type: "button", className: "btn btn-sm", text: "Refresh", onclick: () => loadFeed(true) }),
          ),
        ),
        el("div", { className: "inbox-filters" }, ...filterButtons),
      ),
    );

    if (activeTab === "notify") {
      lastFilteredApprovals = [];
      container.appendChild(renderNotifyJobsSection(filtered.notifyJobs, filtered.retiredNotifyJobs, refreshAfterAction));
      return;
    }
    lastFilteredApprovals = filtered.approvals;

    const hasAny =
      filtered.approvals.length > 0 ||
      filtered.waitingAgents.length > 0 ||
      filtered.idleAgents.length > 0 ||
      filtered.topics.length > 0 ||
      filtered.digest.length > 0 ||
      (activeTab === "mutes" && filtered.mutes.length > 0) ||
      (activeTab === "all" && filtered.mutes.length > 0);

    if (!hasAny) {
      container.appendChild(
        el("div", {
          className: "card empty-state",
          text: activeTab === "mutes"
            ? "No active snoozes or mutes."
            : activeTab === "digest"
              ? "Digest clear — no batched background items waiting."
              : "Inbox clear — no sessions, action items, digest updates, or approvals need your attention.",
        }),
      );
      return;
    }

    if (filtered.approvals.length > 0) {
      container.appendChild(
        section(
          `Approvals (${filtered.approvals.length})`,
          { className: "inbox-section" },
          el("div", { className: "inbox-list" }, ...filtered.approvals.map((a) => renderApprovalCard(a, refreshAfterAction, dismissApprovalLocally))),
        ),
      );
    }

    const sessions = [...filtered.waitingAgents, ...filtered.idleAgents];
    if (sessions.length > 0) {
      container.appendChild(
        section(
          `Live Sessions (${sessions.length})`,
          { className: "inbox-section" },
          el("div", { className: "inbox-list" }, ...sessions.map((ag) => renderAgentCard(ag, ctx, refreshAfterAction))),
        ),
      );
    }

    if (filtered.topics.length > 0) {
      container.appendChild(
        section(
          `Action Items (${filtered.topics.length})`,
          { className: "inbox-section" },
          el("div", { className: "inbox-list" }, ...filtered.topics.map((top) => renderTopicCard(top, ctx, refreshAfterAction))),
        ),
      );
    }

    if (filtered.digest.length > 0) {
      container.appendChild(
        section(
          `Digest (${filtered.digest.length})`,
          { className: "inbox-section" },
          el("div", { className: "inbox-list" }, ...filtered.digest.map((d) => renderDigestCard(d, ctx, refreshAfterAction))),
        ),
      );
    }

    if (filtered.mutes.length > 0 && (activeTab === "mutes" || activeTab === "all")) {
      container.appendChild(
        section(
          `Active Mutes (${filtered.mutes.length})`,
          { className: "inbox-section" },
          el("div", { className: "inbox-list" }, ...filtered.mutes.map((r) => renderMuteCard(r, refreshAfterAction))),
        ),
      );
    }
    emitVisibleInboxReceipts();
  };

  const onSSE = (ev) => {
    const t = ev && ev.detail ? ev.detail.type : "";
    const payload = ev && ev.detail ? ev.detail.payload : null;
    if (t === "approval_decided" && payload && payload.data && payload.data.id) {
      dismissApprovalLocally(payload.data.id);
    }
    const isReconnect = t === "status" && payload && payload.status === "live";
    if (!isReconnect && !["attention_updated", "digest_updated", "notify_jobs_updated", "session_progress", "topics_updated", "approval", "approval_decided", "event_routed", "channel_reset"].includes(t)) {
      return;
    }
    if (refreshTimer) {
      clearTimeout(refreshTimer);
    }
    refreshTimer = setTimeout(() => {
      refreshTimer = null;
      loadFeed(false);
    }, 300);
  };

  const onVisibility = () => {
    if (!document.hidden) {
      loadFeed(false);
    }
  };

  pollTimer = setInterval(() => {
    if (document.hidden || state.modalOpen || (typeof navigator !== "undefined" && navigator.onLine === false)) {
      return;
    }
    loadFeed(false);
  }, 30000);

  window.addEventListener("fleet-sse", onSSE);
  window.addEventListener("fleet-user-active", emitVisibleInboxReceipts);
  document.addEventListener("visibilitychange", onVisibility);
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
  if (ctx.signal) {
    ctx.signal.addEventListener("abort", cleanup, { once: true });
  }
  if (!isModal) {
    state.routeCleanup = cleanup;
  }

  await loadFeed(true);
  return cleanup;
}

export function openInboxModal(ctx = {}, opts = {}) {
  const ac = new AbortController();
  const body = el("div", { className: "inbox-modal-body" });
  const modalCtx = {
    ...ctx,
    signal: ac.signal,
    navigate: (hash) => {
      closeModal();
      if (ctx && typeof ctx.navigate === "function") {
        ctx.navigate(hash);
      } else if (typeof window !== "undefined") {
        window.location.hash = hash;
      }
    },
  };
  openModal("Attention Inbox & Digest", body, {
    fullscreen: true,
    onClose: () => ac.abort(),
  });
  const initialTab = (opts && (opts.tab || opts.initialTab)) || "";
  void renderInbox(body, modalCtx, initialTab, { isModal: true, initialTab });
}
