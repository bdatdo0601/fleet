import { api, badge, clear, el, formatDuration, formatMessageTarget, relTime, section, shortDate, state, toast } from "./lib.js";
import { openAgentInspectModal, openQuickMessageModal } from "./agents.js";
import { renderUsageCard } from "./usage.js";

function summaryCard(title, value, subtitle, href, badgeNode = null) {
  return el(
    "a",
    {
      href,
      className: "card card-clickable card-link",
    },
    el("div", { className: "card-header" }, el("h3", { className: "card-title", text: title }), badgeNode),
    el("div", { className: "stat-value", text: String(value) }),
    el("div", { className: "stat-sub", text: subtitle }),
  );
}

function buildAlerts(ov, navigate) {
  const rows = [];
  const pushAlert = (variant, label, text, btnLabel, hash) => {
    rows.push(
      el(
        "div",
        { className: "attention-row" },
        el("div", { className: "attention-row-text" }, badge(label, variant), el("span", { text })),
        el("button", { type: "button", className: "btn btn-sm", text: btnLabel, onclick: () => navigate(hash) }),
      ),
    );
  };

  if (ov.agents && ov.agents.waiting > 0) {
    pushAlert(
      "warn",
      "Agents",
      `${ov.agents.waiting} agent session(s) waiting for permission or user question.`,
      "View Waiting",
      "#agents/waiting",
    );
  }
  if (ov.memory && ov.memory.pending_proposals > 0) {
    pushAlert(
      "info",
      "Proposals",
      `${ov.memory.pending_proposals} memory curator proposal(s) awaiting review.`,
      "Review",
      "#memory/proposals",
    );
  }
  if (ov.devices && ov.devices.expiring_soon > 0) {
    pushAlert(
      "warn",
      "Certs",
      `${ov.devices.expiring_soon} active device certificate(s) expire within 30 days.`,
      "Manage",
      "#devices",
    );
  }
  if (ov.devices && ov.devices.outdated > 0) {
    pushAlert(
      "warn",
      "Binaries",
      `${ov.devices.outdated} Mac device(s) have not yet synced to the latest published binary.`,
      "View Devices",
      "#devices",
    );
  }
  if (ov.agent_jobs && ov.agent_jobs.failed_jobs > 0) {
    pushAlert(
      "warn",
      "Spawn Jobs",
      `${ov.agent_jobs.failed_jobs} agent spawn/kill job(s) failed.`,
      "Inspect Jobs",
      "#agents/jobs",
    );
  }
  if (ov.curator && ov.curator.last_error) {
    pushAlert("danger", "Curator", `Curator last error: ${ov.curator.last_error}`, "Open Curator", "#memory/curator");
  } else if (ov.curator && ov.curator.failed_jobs > 0) {
    pushAlert(
      "warn",
      "Curator",
      `${ov.curator.failed_jobs} memory curation job(s) failed after retries.`,
      "Inspect",
      "#memory/curator",
    );
  }
  if (rows.length === 0) {
    return null;
  }
  return el("section", { className: "attention-strip", "aria-label": "Attention required" }, ...rows);
}

function renderWaitingCard(waiting, ctx) {
  const card = el(
    "article",
    { className: "card" },
    el(
      "div",
      { className: "card-header" },
      el("h3", { className: "card-title", text: "Waiting Agents" }),
      el("a", { href: "#agents/waiting", className: "small", text: "Open board" }),
    ),
  );
  for (const ag of waiting.slice(0, 6)) {
    const pending = ag.pending_action || {};
    const detail = [pending.tool, pending.detail].filter(Boolean).join(": ");
    const waitText = ag.waiting_seconds != null ? formatDuration(ag.waiting_seconds) : "";
    card.appendChild(
      el(
        "div",
        { className: "message-card" },
        el(
          "div",
          { className: "message-meta" },
          el(
            "span",
            null,
            el("strong", { text: ag.name || ag.session_id }),
            " · ",
            el("span", { className: "mono", text: `${ag.device}/${ag.harness}` }),
          ),
          badge(`${ag.state}${waitText ? ` (${waitText})` : ""}`, "warn"),
        ),
        detail ? el("div", { className: "small mono mb-2", text: detail }) : null,
        ag.title ? el("div", { className: "small muted mb-2", text: ag.title }) : null,
        el(
          "div",
          { className: "actions-row" },
          el("button", {
            type: "button",
            className: "btn btn-sm",
            text: "Inspect",
            onclick: () => openAgentInspectModal(ag.session_id, () => ctx.refresh()),
          }),
          el("button", {
            type: "button",
            className: "btn btn-sm",
            text: "Message",
            onclick: () => openQuickMessageModal(ag.session_id, {}, () => ctx.refresh()),
          }),
        ),
      ),
    );
  }
  return card;
}

function renderMessagesCard(messages) {
  const card = el(
    "article",
    { className: "card" },
    el(
      "div",
      { className: "card-header" },
      el("h3", { className: "card-title", text: "Recent Fleet Messages" }),
      el("a", { href: "#agents/messages", className: "small", text: "Open Messages" }),
    ),
  );
  if (!messages || messages.length === 0) {
    card.appendChild(el("div", { className: "muted small", text: "No agent messages recorded yet." }));
    return card;
  }
  for (const m of messages.slice(0, 6)) {
    const sender = m.from_name ? `${m.from_name} (${m.from_device})` : m.from_session;
    const snippet = m.body.length > 180 ? `${m.body.slice(0, 180)}…` : m.body;
    card.appendChild(
      el(
        "div",
        { className: "message-card" },
        el(
          "div",
          { className: "message-meta" },
          el("span", null, el("strong", { text: sender }), " → ", el("span", { className: "mono", text: formatMessageTarget(m) })),
          el("span", { text: relTime(m.created_at) }),
        ),
        el("div", { className: "message-body small", text: snippet }),
      ),
    );
  }
  return card;
}

export async function renderOverview(root, ctx) {
  const signal = ctx && ctx.signal;
  const ov = state.overview;
  if (!ov) {
    root.appendChild(el("div", { className: "loading-box", text: "Loading overview…" }));
    return;
  }

  let waiting = [];
  let messages = [];
  try {
    const [wRes, mRes] = await Promise.all([
      api("GET", "/v1/agents?state=waiting", undefined, { signal }),
      api("GET", "/v1/agents/messages?limit=8", undefined, { signal }),
    ]);
    if (signal && signal.aborted) {
      return;
    }
    waiting = wRes.agents || [];
    messages = mRes.messages || [];
  } catch (err) {
    if ((err && err.name === "AbortError") || (signal && signal.aborted)) {
      return;
    }
    toast(`Failed loading overview details: ${err.message}`, "warn");
  }
  if (signal && signal.aborted) {
    return;
  }

  clear(root);
  root.appendChild(
    el(
      "header",
      { className: "page-header" },
      el(
        "div",
        null,
        el("h1", { className: "page-title", text: "Fleet Overview" }),
        el("p", {
          className: "page-subtitle",
          text: `Lighthouse ${ov.server.version} (${ov.server.commit}) · up ${formatDuration(ov.server.uptime_seconds)}`,
        }),
      ),
    ),
  );

  const alerts = buildAlerts(ov, ctx.navigate);
  if (alerts) {
    root.appendChild(alerts);
  }

  const curLabel = ov.curator.enabled ? "Enabled" : ov.curator.configured ? "Disabled" : "Not set";
  const curBadge = ov.memory.pending_proposals > 0
    ? badge(`${ov.memory.pending_proposals} proposals`, "info")
    : ov.curator.last_error
      ? badge("curator error", "danger")
      : badge(`Curator ${curLabel}`, ov.curator.enabled ? "ok" : "neutral");

  const summaryGrid = el(
    "div",
    { className: "cards-grid" },
    summaryCard(
      "AI Agents",
      `${ov.agents.live} live`,
      `${ov.agents.working} working · ${ov.agents.waiting} waiting · ${ov.agents.idle} idle`,
      "#agents",
      ov.agents.waiting > 0 ? badge(`${ov.agents.waiting} waiting`, "warn") : badge(`${ov.agents.stale} stale`, "neutral"),
    ),
    summaryCard(
      "Shared Memory",
      `${ov.memory.active} active`,
      `${ov.memory.always_count} always · ${ov.memory.searchable_count} searchable · Curator: ${curLabel}${ov.curator.pending_jobs ? ` (${ov.curator.pending_jobs} queued)` : ""}`,
      "#memory",
      curBadge,
    ),
  );

  if (state.isAdmin && ov.devices) {
    const devWarn = (ov.devices.expiring_soon || 0) + (ov.devices.outdated || 0);
    const devBadge = devWarn > 0
      ? badge(`${devWarn} attention`, "warn")
      : ov.devices.revoked > 0
        ? badge(`${ov.devices.revoked} revoked`, "neutral")
        : badge("healthy", "ok");
    summaryGrid.appendChild(
      summaryCard(
        "Devices",
        `${ov.devices.active} active`,
        `${ov.devices.admins} admin · ${ov.devices.managed} managed · ${ov.devices.mobiles} mobile`,
        "#devices",
        devBadge,
      ),
    );
  }
  if (state.isAdmin && ov.slacker) {
    const slk = ov.slacker;
    const slkLabel = slk.enabled ? (slk.listener_connected ? "Online" : "Enabled") : slk.configured ? "Disabled" : "Not set";
    const jobsSummary = ov.agent_jobs ? `${ov.agent_jobs.online_workers || 0} worker(s)` : `${slk.queued_jobs || 0} queued`;
    summaryGrid.appendChild(
      summaryCard(
        "Slacker",
        slkLabel,
        `${slk.accounts || 0} acct · ${slk.channels || 0} ch · ${jobsSummary}`,
        "#slacker",
        badge(slkLabel, slk.listener_connected ? "ok" : slk.enabled ? "warn" : "neutral"),
      ),
    );
  }
  if (state.isAdmin && ov.ca) {
    const host = (ov.settings && ov.settings.lighthouse_host) || ov.server.lighthouse_ip;
    const port = (ov.settings && ov.settings.lighthouse_port) || "443";
    summaryGrid.appendChild(
      summaryCard(
        "Lighthouse & PKI",
        `CA ${ov.ca.ca_id}`,
        `${host}:${port} · expires ${shortDate(ov.ca.not_after)}`,
        "#system",
        ov.ddns && ov.ddns.configured ? badge("DDNS on", "ok") : badge("DDNS off", "neutral"),
      ),
    );
  }

  root.appendChild(section("Fleet Status", { className: "ui-section" }, summaryGrid));

  root.appendChild(
    section(
      "Harness Usage & Quotas",
      {
        subtitle: "Claude statusLine · Codex app-server · Antigravity",
        className: "ui-section",
      },
      renderUsageCard(ov.usage || [], { omitHeader: true }),
    ),
  );

  root.appendChild(
    section(
      "Live Activity",
      {
        className: "ui-section",
        actions: waiting.length === 0 ? badge("No agents waiting", "ok") : null,
      },
      waiting.length > 0
        ? el("div", { className: "split-grid" }, renderWaitingCard(waiting, ctx), renderMessagesCard(messages))
        : renderMessagesCard(messages),
    ),
  );
}
