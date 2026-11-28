import {
  api,
  badge,
  buildRepoSuggestions,
  cell,
  clear,
  closeModal,
  confirmDialog,
  createDevicePoolPicker,
  el,
  fetchPathsCatalog,
  field,
  formatDuration,
  formatMessageTarget,
  isWorkerOnline,
  makeCopyBtn,
  openModal,
  populateDatalist,
  relTime,
  renderKanbanBoard,
  renderTrackedPathsBox,
  renderViewToggle,
  section,
  state,
  toast,
} from "./lib.js";

const agentsFilter = {
  tab: "sessions", // sessions | messages | paths | jobs | routing
  viewMode: (typeof localStorage !== "undefined" && localStorage.getItem("fleet_agents_view")) || "board",
  jobsViewMode: (typeof localStorage !== "undefined" && localStorage.getItem("fleet_agent_jobs_view")) || "board",
  showStale: false,
  stateChip: "live", // live | waiting | working | idle | all
  device: "",
  harness: "",
  repo: "",
  query: "",
  msgSession: "",
  msgDevice: "",
  msgThread: "",
  msgLimit: 50,
};

export function bucketAgentSessions(sessions) {
  const waiting = [];
  const working = [];
  const idle = [];
  const stale = [];
  for (const s of sessions || []) {
    if (!s.live || s.state === "exited") {
      stale.push(s);
    } else if (s.state === "waiting_permission" || s.state === "waiting_question") {
      waiting.push(s);
    } else if (s.state === "working") {
      working.push(s);
    } else {
      idle.push(s);
    }
  }
  waiting.sort((a, b) => (b.waiting_seconds || 0) - (a.waiting_seconds || 0));
  return { waiting, working, idle, stale };
}

function stateVariant(st, live) {
  if (!live || st === "exited") {
    return st === "exited" ? "danger" : "neutral";
  }
  if (st === "working") {
    return "info";
  }
  if (st === "waiting_permission" || st === "waiting_question") {
    return "warn";
  }
  return "neutral";
}

function deliveryVariant(del) {
  switch (del) {
    case "immediate":
      return "ok";
    case "next_hook":
      return "info";
    case "waiting_user":
      return "warn";
    case "offline":
      return "danger";
    default:
      return "neutral";
  }
}

function canControlSession(ag) {
  return state.isAdmin || (state.caller && ag.device === state.caller.name);
}

function buildSendMessageForm(initialTo = "", opts = {}, onSent = null) {
  const datalistID = Array.isArray(opts.targets) && opts.targets.length > 0 ? "send-msg-targets" : "";
  const toInput = el("input", {
    type: "text",
    value: initialTo,
    list: datalistID || null,
    placeholder: "session name/id, device:<name>, repo:<name>, or all",
  });
  const targetList = datalistID
    ? el("datalist", { id: datalistID }, ...opts.targets.map((t) => el("option", { value: t.value, label: t.label || "" })))
    : null;
  const threadInput = el("input", { type: "text", value: opts.thread_id || "", placeholder: "Optional thread_id" });
  const replyToInput = el("input", { type: "number", value: opts.reply_to ? String(opts.reply_to) : "", placeholder: "Optional reply_to message ID" });
  const bodyInput = el("textarea", { rows: 3, placeholder: "Message to deliver to agent inbox / live listener…" });
  const reportBox = el("div");
  const sendBtn = el("button", { type: "submit", className: "btn btn-primary", text: "Send Message" });

  const markEditing = () => {
    state.editing = Boolean(bodyInput.value.trim());
  };
  bodyInput.addEventListener("input", markEditing);

  return el(
    "form",
    {
      className: "form-grid",
      onsubmit: async (ev) => {
        ev.preventDefault();
        const to = toInput.value.trim();
        const body = bodyInput.value.trim();
        if (!to || !body) {
          toast("Recipient and message body are required", "warn");
          return;
        }
        const payload = { to, body };
        if (threadInput.value.trim()) {
          payload.thread_id = threadInput.value.trim();
        }
        if (replyToInput.value.trim()) {
          const rid = Number.parseInt(replyToInput.value.trim(), 10);
          if (!Number.isNaN(rid) && rid > 0) {
            payload.reply_to = rid;
          }
        }
        sendBtn.disabled = true;
        try {
          const res = await api("POST", "/v1/agents/messages", payload);
          bodyInput.value = "";
          state.editing = false;
          clear(reportBox);
          reportBox.appendChild(
            el(
              "div",
              { className: `alert-banner ${res.warning ? "alert-warn" : "alert-ok"}` },
              el(
                "span",
                {
                  text: res.warning
                    ? `${res.delivery}: ${res.warning}`
                    : `Sent (delivery=${res.delivery}, woke=${res.woke_waiters}, thread=${res.message.thread_id})`,
                },
              ),
            ),
          );
          toast(res.warning ? `Sent (${res.delivery}): ${res.warning}` : `Message sent (${res.delivery})`, res.warning ? "warn" : "ok");
          if (onSent) {
            onSent(res);
          }
        } catch (err) {
          toast(err.message, "error");
        } finally {
          sendBtn.disabled = false;
        }
      },
    },
    opts.hideTo ? null : field("To", toInput, targetList),
    opts.compact
      ? null
      : el(
          "div",
          { className: "form-row-2" },
          field("Thread ID (optional)", threadInput),
          field("Reply-To ID (optional)", replyToInput),
        ),
    field("Message Body", bodyInput),
    el("div", { className: "actions-row flex-end" }, sendBtn),
    reportBox,
  );
}

export function openQuickMessageModal(target, opts = {}, onSent = null) {
  const box = buildSendMessageForm(target, opts, () => {
    closeModal();
    if (onSent) {
      onSent();
    }
  });
  openModal(`Message: ${target}`, box, {
    onClose: () => {
      state.editing = false;
    },
  });
}

export async function openSpawnSessionModal(onSpawned = null, initial = {}) {
  let statusRes;
  let devicesRes;
  let pathsCatalog;
  try {
    [statusRes, devicesRes, pathsCatalog] = await Promise.all([
      api("GET", "/v1/agents/workers"),
      api("GET", "/v1/devices"),
      fetchPathsCatalog(),
    ]);
  } catch (err) {
    toast(err.message, "error");
    return;
  }

  const cfg = statusRes.config || {};
  const workers = statusRes.workers || statusRes.runtimes || [];
  const agentCounts = statusRes.agent_counts || {};
  const pendingCounts = statusRes.pending_counts || {};
  const devices = (devicesRes.devices || []).filter((d) => !d.revoked_at && d.kind !== "mobile").map((d) => d.name);
  const defaultDevices = Array.isArray(cfg.default_devices) ? cfg.default_devices : [];
  const globalStrategyLabel = (cfg.default_strategy || "least_agents") === "round_robin" ? "round-robin" : "least agents";
  const globalPolicyLabel = cfg.default_policy || "auto";
  const wsHints = Object.entries(cfg.devices || {})
    .filter(([, dc]) => dc && dc.workspace_dir)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([d, dc]) => `${d}:${dc.workspace_dir}`);

  const harnessSel = el(
    "select",
    null,
    el("option", { value: "claude", text: "claude" }),
    el("option", { value: "agy", text: "agy" }),
    el("option", { value: "codex", text: "codex" }),
  );
  const policySel = el(
    "select",
    null,
    el("option", { value: "", text: `Default (${globalPolicyLabel})` }),
    el("option", { value: "auto", text: "Auto" }),
    el("option", { value: "bypass", text: "Bypass (skip permissions)" }),
    el("option", { value: "safe", text: "Safe (manual / plan)" }),
  );
  const stratSel = el(
    "select",
    null,
    el("option", { value: "", text: `Default (${globalStrategyLabel})` }),
    el("option", { value: "least_agents", text: "Least agents" }),
    el("option", { value: "round_robin", text: "Round-robin" }),
  );
  const repoDatalist = el("datalist", { id: "spawn-repo-list" });
  const repoIn = el("input", {
    type: "text",
    list: "spawn-repo-list",
    value: initial.repo_path || "",
    placeholder: "subpath (e.g. fleet), blank=workspace, or ~/path",
  });
  const repoChipsRow = el("div", { className: "chips-row mt-1" });
  const nameIn = el("input", { type: "text", placeholder: "auto-generated if blank" });
  const promptIn = el("textarea", { rows: 4, placeholder: "Optional prompt (leave blank for an interactive session)" });
  const tmuxChk = el("input", { type: "checkbox" });

  let selectedDevices = initial.device && devices.includes(initial.device)
    ? [initial.device]
    : defaultDevices.length > 0
      ? []
      : devices.length > 0
        ? [devices[0]]
        : [];

  const markEditing = () => {
    state.editing = Boolean(promptIn.value.trim() || repoIn.value.trim() || nameIn.value.trim());
  };

  const syncRepoSuggestions = () => {
    const effDevs = selectedDevices.length > 0 ? selectedDevices : defaultDevices;
    const suggestions = buildRepoSuggestions(pathsCatalog, effDevs, cfg.devices || {});
    populateDatalist(repoDatalist, suggestions);
    clear(repoChipsRow);
    const curVal = repoIn.value.trim();
    for (const s of suggestions.slice(0, 12)) {
      repoChipsRow.appendChild(
        el("button", {
          type: "button",
          className: `chip${curVal === s.value ? " active" : ""}`,
          text: s.label,
          title: s.detail,
          onclick: () => {
            repoIn.value = s.value;
            markEditing();
            syncRepoSuggestions();
          },
        }),
      );
    }
    repoChipsRow.classList.toggle("hidden", suggestions.length === 0);
  };

  const { element: deviceChipsBox } = createDevicePoolPicker({
    pool: devices,
    selected: selectedDevices,
    defaultDevices,
    labelForDevice: (devName) => {
      const load = (agentCounts[devName] || 0) + (pendingCounts[devName] || 0);
      const online = isWorkerOnline(workers, devName);
      return `${devName} (${load})${online ? " · online" : ""}`;
    },
    onChange: (next) => {
      selectedDevices = next;
      syncRepoSuggestions();
    },
  });

  promptIn.addEventListener("input", markEditing);
  repoIn.addEventListener("input", () => {
    markEditing();
    for (const chip of repoChipsRow.children) {
      chip.classList.toggle("active", chip.textContent === repoIn.value.trim() || chip.textContent.startsWith(`${repoIn.value.trim()} (`));
    }
  });
  nameIn.addEventListener("input", markEditing);
  syncRepoSuggestions();
  markEditing();

  const spawnBtn = el("button", { type: "submit", className: "btn btn-primary", text: "Spawn Session" });
  const form = el(
    "form",
    {
      className: "form-grid",
      onsubmit: async (ev) => {
        ev.preventDefault();
        spawnBtn.disabled = true;
        try {
          const res = await api("POST", "/v1/agents/spawn", {
            source: "ui",
            harness: harnessSel.value,
            name: nameIn.value.trim(),
            devices: selectedDevices,
            strategy: stratSel.value,
            policy: policySel.value,
            repo_path: repoIn.value.trim(),
            prompt: promptIn.value.trim(),
            use_tmux: tmuxChk.checked,
          });
          const j = res.job || {};
          const msg = res.worker_online
            ? `Spawned ${j.harness} session ${j.session_name} on ${j.target_device} (${j.repo_path})`
            : `Queued ${j.harness} session ${j.session_name} on ${j.target_device} (${j.repo_path}) — worker offline, will start when connected`;
          toast(msg, res.worker_online ? "ok" : "warn");
          state.editing = false;
          closeModal();
          if (onSpawned) {
            onSpawned(res);
          }
        } catch (err) {
          toast(err.message, "error");
        } finally {
          spawnBtn.disabled = false;
        }
      },
    },
    el(
      "div",
      { className: "form-row-2" },
      field("Harness", harnessSel),
      field("Permission Policy", policySel),
    ),
    el(
      "div",
      { className: "field" },
      el("span", { className: "field-label", text: "Target Machine(s)" }),
      deviceChipsBox,
    ),
    el(
      "div",
      { className: "form-row-2" },
      field("Routing Strategy", stratSel),
      field("Session Name (optional)", nameIn),
    ),
    field(
      "Directory / Repo",
      repoIn,
      el("div", null, repoDatalist, repoChipsRow, wsHints.length > 0 ? el("div", { className: "field-hint mono mt-1", text: `Workspaces: ${wsHints.join(" · ")}` }) : null),
    ),
    field("Initial Prompt (optional)", promptIn),
    el("label", { className: "checkbox-row" }, tmuxChk, "Use tmux"),
    el(
      "div",
      { className: "actions-row flex-end" },
      el("button", { type: "button", className: "btn", text: "Cancel", onclick: closeModal }),
      spawnBtn,
    ),
  );

  openModal("Spawn Agent Session", form, {
    onClose: () => {
      state.editing = false;
    },
  });
}

async function killSession(ag, onDone) {
  const ok = await confirmDialog(
    "Kill Agent Session?",
    `Terminate ${ag.name || ag.session_id} (${ag.harness}) on ${ag.device} and mark it exited?`,
    "Kill Session",
    true,
  );
  if (!ok) {
    return;
  }
  try {
    const res = await api("POST", "/v1/agents/kill", { session_id: ag.session_id });
    toast(
      res.worker_online
        ? `Kill queued for ${ag.name || ag.session_id} on ${ag.device}`
        : `Kill queued for ${ag.name || ag.session_id} on ${ag.device} (worker offline, will run when connected)`,
      res.worker_online ? "ok" : "warn",
    );
    onDone();
  } catch (err) {
    toast(err.message, "error");
  }
}

async function killAllAgents(harness, label, deviceFilter, liveCount, onDone) {
  const scopeDev = deviceFilter ? `on ${deviceFilter}` : state.isAdmin ? "across all devices" : `on ${state.caller ? state.caller.name : "this device"}`;
  const countTxt = liveCount > 0 ? ` (${liveCount} live)` : "";
  const ok = await confirmDialog(
    `Kill ${label}?`,
    `Terminate ${label.toLowerCase()} ${scopeDev}${countTxt}?`,
    `Kill ${label}`,
    true,
  );
  if (!ok) {
    return;
  }
  try {
    const res = await api("POST", "/v1/agents/kill-all", { harness, device: deviceFilter || "" });
    const devs = (res.devices || []).join(", ") || "none";
    const off = res.offline_devices || [];
    const msg =
      off.length > 0
        ? `Killed ${res.deregistered || 0} ${label.toLowerCase()} (queued for ${devs}; offline: ${off.join(", ")})`
        : `Killed ${res.deregistered || 0} ${label.toLowerCase()} (dispatched to ${devs})`;
    toast(msg, off.length > 0 ? "warn" : "ok");
    onDone();
  } catch (err) {
    toast(err.message, "error");
  }
}

export async function openAgentInspectModal(sessionID, onDone) {
  let detail;
  let msgData;
  try {
    const [dRes, mRes] = await Promise.all([
      api("GET", `/v1/agents/${encodeURIComponent(sessionID)}`),
      api("GET", `/v1/agents/messages?session=${encodeURIComponent(sessionID)}&limit=30`),
    ]);
    detail = dRes.agent;
    msgData = mRes.messages || [];
  } catch (err) {
    toast(err.message, "error");
    return;
  }

  const root = el("div", { className: "form-grid" });
  const pending = detail.pending_action || null;
  if (pending) {
    root.appendChild(
      el(
        "div",
        { className: "alert-banner alert-warn" },
        el(
          "div",
          null,
          el("strong", { text: `${detail.state} (${formatDuration(detail.waiting_seconds || 0)})` }),
          " · ",
          el("span", { className: "mono", text: [pending.kind, pending.tool, pending.event].filter(Boolean).join(" / ") }),
          pending.detail ? el("div", { className: "mono small mt-1", text: pending.detail }) : null,
        ),
      ),
    );
  }

  root.appendChild(
    el(
      "div",
      { className: "card" },
      el(
        "div",
        { className: "card-header" },
        el("h3", { className: "card-title", text: detail.name || detail.session_id }),
        el(
          "div",
          { className: "actions-row" },
          badge(`${detail.state}${detail.live ? "" : " (stale)"}`, stateVariant(detail.state, detail.live)),
          badge(detail.delivery, deliveryVariant(detail.delivery)),
          makeCopyBtn(detail.session_id, "Copy ID"),
        ),
      ),
      el(
        "dl",
        { className: "kv-list" },
        el("dt", { className: "kv-label", text: "Session ID" }),
        el("dd", { className: "kv-value mono", text: detail.session_id }),
        el("dt", { className: "kv-label", text: "Device / Harness" }),
        el("dd", { className: "kv-value", text: `${detail.device} / ${detail.harness}${detail.pid ? ` (pid ${detail.pid})` : ""}` }),
        el("dt", { className: "kv-label", text: "Repo / Branch" }),
        el("dd", { className: "kv-value mono", text: detail.repo ? `${detail.repo}${detail.branch ? `@${detail.branch}` : ""}` : "-" }),
        el("dt", { className: "kv-label", text: "Working Dir" }),
        el("dd", { className: "kv-value mono", text: detail.cwd || "-" }),
        el("dt", { className: "kv-label", text: "Title" }),
        el("dd", { className: "kv-value", text: detail.title || detail.summary || "-" }),
        el("dt", { className: "kv-label", text: "Updated" }),
        el("dd", { className: "kv-value", text: `${relTime(detail.updated_at)} (started ${relTime(detail.started_at)})` }),
      ),
    ),
  );

  if (canControlSession(detail)) {
    const renameInput = el("input", { type: "text", className: "grow", "aria-label": "Session handle", value: detail.name || "", placeholder: "session name" });
    const controlRow = el(
      "div",
      { className: "actions-row" },
      renameInput,
      el("button", {
        type: "button",
        className: "btn btn-sm",
        text: "Rename",
        onclick: async () => {
          try {
            const res = await api("POST", "/v1/agents/rename", { session_id: detail.session_id, name: renameInput.value.trim() });
            toast(`Renamed -> ${res.name}`, "ok");
            if (onDone) {
              onDone();
            }
            openAgentInspectModal(detail.session_id, onDone);
          } catch (err) {
            toast(err.message, "error");
          }
        },
      }),
      detail.state !== "exited"
        ? el("button", {
            type: "button",
            className: "btn btn-sm btn-danger",
            text: "Kill Session",
            onclick: () => killSession(detail, () => {
              closeModal();
              if (onDone) {
                onDone();
              }
            }),
          })
        : null,
    );
    root.appendChild(controlRow);
  }

  if (detail.git_status) {
    root.appendChild(
      el(
        "details",
        { className: "details-box m-0" },
        el("summary", { text: "Git Status" }),
        el("pre", { className: "code-block mt-2", text: detail.git_status }),
      ),
    );
  }

  const tailCard = el("div", { className: "card" }, el("h3", { className: "card-title mb-2", text: `Transcript Tail (${(detail.tail || []).length})` }));
  if (!detail.tail || detail.tail.length === 0) {
    tailCard.appendChild(el("div", { className: "muted small", text: "No transcript turns captured." }));
  } else {
    const tailList = el("div", { className: "tail-list" });
    for (const item of detail.tail) {
      tailList.appendChild(
        el("div", { className: "tail-item" }, el("div", { className: "tail-role", text: item.role }), el("div", { className: "tail-text", text: item.text })),
      );
    }
    tailCard.appendChild(tailList);
  }
  root.appendChild(tailCard);

  const msgsCard = el("div", { className: "card" }, el("h3", { className: "card-title mb-2", text: `Messages (${msgData.length})` }));
  if (msgData.length === 0) {
    msgsCard.appendChild(el("div", { className: "muted small", text: "No messages for this session." }));
  } else {
    for (const m of msgData.slice(0, 12)) {
      msgsCard.appendChild(
        el(
          "div",
          { className: "message-card" },
          el(
            "div",
            { className: "message-meta" },
            el("span", { text: `${m.from_name || m.from_session} → ${formatMessageTarget(m)} · thread ${m.thread_id}` }),
            el("span", { text: relTime(m.created_at) }),
          ),
          el("div", { className: "message-body small", text: m.body }),
        ),
      );
    }
  }
  root.appendChild(msgsCard);

  root.appendChild(
    el(
      "div",
      { className: "card" },
      el("h3", { className: "card-title mb-2", text: "Send Message to Session" }),
      buildSendMessageForm(detail.session_id, { hideTo: true, compact: true }, () => {
        openAgentInspectModal(detail.session_id, onDone);
      }),
    ),
  );

  openModal(`Session: ${detail.name || detail.session_id}`, root, {
    onClose: () => {
      state.editing = false;
    },
  });
}

function renderSessionKanbanCard(ag, ctx) {
  const pending = ag.pending_action || {};
  const pendingText = [pending.tool, pending.detail].filter(Boolean).join(": ");
  const repoLabel = ag.repo ? (ag.branch ? `${ag.repo}@${ag.branch}` : ag.repo) : ag.cwd || "";
  const waitStr = ag.waiting_seconds != null ? formatDuration(ag.waiting_seconds) : "";
  const isWaiting = ag.live && (ag.state === "waiting_permission" || ag.state === "waiting_question");

  const cardActions = el(
    "div",
    { className: "actions-row" },
    el("button", {
      type: "button",
      className: "btn btn-sm",
      text: "Message",
      onclick: (ev) => {
        ev.stopPropagation();
        openQuickMessageModal(ag.session_id, {}, () => ctx.refresh());
      },
    }),
  );
  if (canControlSession(ag) && ag.state !== "exited") {
    cardActions.appendChild(
      el("button", {
        type: "button",
        className: "btn btn-sm btn-danger",
        text: "Kill",
        onclick: (ev) => {
          ev.stopPropagation();
          killSession(ag, () => ctx.refresh());
        },
      }),
    );
  }

  return el(
    "article",
    {
      className: "kanban-card",
      onclick: () => openAgentInspectModal(ag.session_id, () => ctx.refresh()),
    },
    el(
      "div",
      { className: "kanban-card-head" },
      el("strong", { className: "kanban-card-title", text: ag.name || ag.session_id }),
      badge(ag.harness, "neutral"),
    ),
    el(
      "div",
      { className: "kanban-card-meta mono" },
      el("span", { text: ag.device }),
      repoLabel ? el("span", { text: `· ${repoLabel}` }) : null,
    ),
    ag.title || ag.summary ? el("div", { className: "kanban-card-summary", text: ag.title || ag.summary }) : null,
    isWaiting || pendingText
      ? el("div", {
          className: "kanban-callout mono",
          text: [waitStr ? `${ag.state} (${waitStr})` : ag.state, pendingText].filter(Boolean).join(" — "),
        })
      : null,
    el(
      "div",
      { className: "kanban-card-foot" },
      el(
        "div",
        { className: "actions-row" },
        el("span", { className: "small muted", text: relTime(ag.updated_at) }),
        ag.listening ? badge("listening", "ok") : null,
        ag.delivery === "offline" ? badge("offline", "danger") : null,
      ),
      cardActions,
    ),
  );
}

function renderSessionsView(root, sessions, ctx, pathsCatalog, highlightWaiting = false) {
  const devices = [...new Set(sessions.map((s) => s.device).filter(Boolean))].sort();
  const harnesses = [...new Set(sessions.map((s) => s.harness).filter(Boolean))].sort();
  const repos = [...new Set([...sessions.map((s) => s.repo), ...(pathsCatalog.repos || [])].filter(Boolean))].sort();

  const viewHost = el("div");
  const modeSlot = el("div");
  const extraControlsSlot = el("div", { className: "chips-row" });

  const devSel = el(
    "select",
    {
      "aria-label": "Filter by device",
      onchange: (ev) => {
        agentsFilter.device = ev.target.value;
        drawView();
      },
    },
    el("option", { value: "", text: "All devices", selected: agentsFilter.device === "" }),
    ...devices.map((d) => el("option", { value: d, text: d, selected: agentsFilter.device === d })),
  );

  const harSel = el(
    "select",
    {
      "aria-label": "Filter by harness",
      onchange: (ev) => {
        agentsFilter.harness = ev.target.value;
        drawView();
      },
    },
    el("option", { value: "", text: "All harnesses", selected: agentsFilter.harness === "" }),
    ...harnesses.map((h) => el("option", { value: h, text: h, selected: agentsFilter.harness === h })),
  );

  const repoSel = el(
    "select",
    {
      "aria-label": "Filter by repo",
      onchange: (ev) => {
        agentsFilter.repo = ev.target.value;
        drawView();
      },
    },
    el("option", { value: "", text: "All repos", selected: agentsFilter.repo === "" }),
    ...repos.map((r) => el("option", { value: r, text: r, selected: agentsFilter.repo === r })),
  );

  const queryInput = el("input", {
    type: "search",
    className: "grow",
    "aria-label": "Search sessions",
    placeholder: "Search name, title, repo, session…",
    value: agentsFilter.query,
    oninput: (ev) => {
      agentsFilter.query = ev.target.value;
      drawView();
    },
  });

  const computeScopeStats = () => {
    const scopeDevice = state.isAdmin ? agentsFilter.device : state.caller ? state.caller.name : "";
    const liveByHarness = { claude: 0, codex: 0, antigravity: 0 };
    let totalLiveForScope = 0;
    for (const s of sessions) {
      if (!s.live) {
        continue;
      }
      if (scopeDevice && s.device !== scopeDevice) {
        continue;
      }
      totalLiveForScope++;
      if (s.harness in liveByHarness) {
        liveByHarness[s.harness]++;
      }
    }
    return { scopeDevice, liveByHarness, totalLiveForScope };
  };

  const killSummary = el("summary");
  const killButtonsRow = el("div", { className: "actions-row mt-2" });
  const killControls = el("details", { className: "details-box m-0" }, killSummary, killButtonsRow);

  const updateBulkControls = () => {
    const { scopeDevice, liveByHarness, totalLiveForScope } = computeScopeStats();
    killSummary.textContent = scopeDevice ? `Bulk Session Controls (${scopeDevice})` : "Bulk Session Controls (all devices)";
    clear(killButtonsRow);
    for (const [h, label] of [
      ["claude", "Claude"],
      ["codex", "Codex"],
      ["antigravity", "Antigravity"],
    ]) {
      const cnt = liveByHarness[h];
      killButtonsRow.appendChild(
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: cnt > 0 ? `Kill ${label} (${cnt})` : `Kill ${label}`,
          onclick: () => {
            const latest = computeScopeStats();
            killAllAgents(h, `${label} Agents`, latest.scopeDevice, latest.liveByHarness[h], () => ctx.refresh());
          },
        }),
      );
    }
    killButtonsRow.appendChild(
      el("button", {
        type: "button",
        className: "btn btn-sm btn-danger",
        text: totalLiveForScope > 0 ? `Kill All Agents (${totalLiveForScope})` : "Kill All Agents",
        onclick: () => {
          const latest = computeScopeStats();
          killAllAgents("all", "All Agents", latest.scopeDevice, latest.totalLiveForScope, () => ctx.refresh());
        },
      }),
    );
  };

  const matchesFacetFilters = (s) => {
    if (agentsFilter.device && s.device !== agentsFilter.device) {
      return false;
    }
    if (agentsFilter.harness && s.harness !== agentsFilter.harness) {
      return false;
    }
    if (agentsFilter.repo && s.repo !== agentsFilter.repo) {
      return false;
    }
    const q = agentsFilter.query.trim().toLowerCase();
    if (!q) {
      return true;
    }
    return [s.name, s.title, s.summary, s.repo, s.branch, s.cwd, s.session_id, s.device, s.harness].some((v) =>
      String(v || "").toLowerCase().includes(q),
    );
  };

  const drawControls = (staleCount) => {
    clear(modeSlot);
    modeSlot.appendChild(
      renderViewToggle(agentsFilter.viewMode, (next) => {
        agentsFilter.viewMode = next;
        if (typeof localStorage !== "undefined") {
          localStorage.setItem("fleet_agents_view", next);
        }
        drawView();
      }),
    );

    clear(extraControlsSlot);
    if (agentsFilter.viewMode === "board") {
      extraControlsSlot.appendChild(
        el("button", {
          type: "button",
          className: `chip${agentsFilter.showStale ? " active" : ""}`,
          text: `Show stale (${staleCount})`,
          onclick: () => {
            agentsFilter.showStale = !agentsFilter.showStale;
            drawView();
          },
        }),
      );
    } else {
      for (const [val, label] of [
        ["live", "Live"],
        ["waiting", "Waiting"],
        ["working", "Working"],
        ["idle", "Idle"],
        ["all", "All (incl. stale)"],
      ]) {
        extraControlsSlot.appendChild(
          el("button", {
            type: "button",
            className: `chip${agentsFilter.stateChip === val ? " active" : ""}`,
            dataset: { state: val },
            text: label,
            onclick: () => {
              agentsFilter.stateChip = val;
              drawView();
            },
          }),
        );
      }
    }
  };

  const drawView = () => {
    updateBulkControls();
    clear(viewHost);

    const facetMatched = sessions.filter(matchesFacetFilters);
    const buckets = bucketAgentSessions(facetMatched);
    drawControls(buckets.stale.length);

    if (agentsFilter.viewMode === "board") {
      const cols = [
        {
          id: "waiting",
          title: "Needs Attention",
          variant: "warn",
          items: buckets.waiting,
          emptyText: "No sessions waiting",
          highlight: highlightWaiting,
          renderCard: (ag) => renderSessionKanbanCard(ag, ctx),
        },
        {
          id: "working",
          title: "Working",
          variant: "info",
          items: buckets.working,
          emptyText: "No sessions working",
          renderCard: (ag) => renderSessionKanbanCard(ag, ctx),
        },
        {
          id: "idle",
          title: "Idle",
          variant: "ok",
          items: buckets.idle,
          emptyText: "No idle sessions",
          renderCard: (ag) => renderSessionKanbanCard(ag, ctx),
        },
      ];
      if (agentsFilter.showStale) {
        cols.push({
          id: "stale",
          title: "Stale / Exited",
          variant: "neutral",
          items: buckets.stale,
          emptyText: "No stale sessions",
          renderCard: (ag) => renderSessionKanbanCard(ag, ctx),
        });
      }
      viewHost.appendChild(renderKanbanBoard(cols));
      return;
    }

    const filtered = facetMatched.filter((s) => {
      if (agentsFilter.stateChip === "live" && !s.live) {
        return false;
      }
      if (agentsFilter.stateChip === "waiting" && (!s.live || (s.state !== "waiting_permission" && s.state !== "waiting_question"))) {
        return false;
      }
      if (agentsFilter.stateChip === "working" && (!s.live || s.state !== "working")) {
        return false;
      }
      if (agentsFilter.stateChip === "idle" && (!s.live || s.state !== "idle")) {
        return false;
      }
      return true;
    });

    if (filtered.length === 0) {
      viewHost.appendChild(el("div", { className: "empty-state", text: "No agent sessions match the current filters." }));
      return;
    }

    const tbody = el("tbody");
    for (const ag of filtered) {
      const pending = ag.pending_action || {};
      const pendingText = [pending.tool, pending.detail].filter(Boolean).join(": ");
      const repoLabel = ag.repo ? (ag.branch ? `${ag.repo}@${ag.branch}` : ag.repo) : ag.cwd || "-";
      const actions = el(
        "div",
        { className: "actions-row" },
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Message",
          onclick: (ev) => {
            ev.stopPropagation();
            openQuickMessageModal(ag.session_id, {}, () => ctx.refresh());
          },
        }),
      );
      if (canControlSession(ag) && ag.state !== "exited") {
        actions.appendChild(
          el("button", {
            type: "button",
            className: "btn btn-sm btn-danger",
            text: "Kill",
            onclick: (ev) => {
              ev.stopPropagation();
              killSession(ag, () => ctx.refresh());
            },
          }),
        );
      }

      const waitStr = ag.waiting_seconds != null ? ` (${formatDuration(ag.waiting_seconds)})` : "";
      tbody.appendChild(
        el(
          "tr",
          {
            className: "row-clickable",
            onclick: () => openAgentInspectModal(ag.session_id, () => ctx.refresh()),
          },
          cell(
            "Session",
            { className: "cell-primary" },
            el("div", null, el("strong", { text: ag.name || ag.session_id })),
            el("div", { className: "mono small muted", text: repoLabel }),
            ag.title || ag.summary ? el("div", { className: "small muted", text: ag.title || ag.summary }) : null,
          ),
          cell("Host", null, el("div", { text: ag.device }), badge(ag.harness, "neutral")),
          cell(
            "State",
            null,
            badge(`${ag.state}${!ag.live ? " (stale)" : waitStr}`, stateVariant(ag.state, ag.live)),
            ag.listening ? el("div", { className: "mt-1" }, badge("listening", "ok")) : null,
            ag.delivery === "offline" ? el("div", { className: "mt-1" }, badge("offline", "danger")) : null,
            pendingText ? el("div", { className: "mono small mt-1", text: pendingText }) : null,
          ),
          cell("Updated", { text: relTime(ag.updated_at) }),
          cell("Actions", { className: "cell-actions" }, actions),
        ),
      );
    }

    viewHost.appendChild(
      el(
        "div",
        { className: "table-wrap" },
        el(
          "table",
          { className: "responsive-table" },
          el(
            "thead",
            null,
            el(
              "tr",
              null,
              el("th", { text: "Session" }),
              el("th", { text: "Host" }),
              el("th", { text: "State" }),
              el("th", { text: "Updated" }),
              el("th", { text: "Actions" }),
            ),
          ),
          tbody,
        ),
      ),
    );
  };

  const toolbarItems = [modeSlot];
  if (devices.length > 1 || agentsFilter.device) {
    toolbarItems.push(devSel);
  }
  if (harnesses.length > 1 || agentsFilter.harness) {
    toolbarItems.push(harSel);
  }
  if (repos.length > 1 || agentsFilter.repo) {
    toolbarItems.push(repoSel);
  }
  toolbarItems.push(queryInput, extraControlsSlot);

  root.appendChild(
    section(
      "Agent Sessions",
      { className: "ui-section" },
      el("div", { className: "toolbar" }, ...toolbarItems),
      viewHost,
    ),
  );

  root.appendChild(section(null, { ariaLabel: "Bulk session controls", className: "ui-section" }, killControls));

  drawView();
}

async function renderMessagesView(root, sessions, ctx, pathsCatalog) {
  const signal = ctx && ctx.signal;
  const liveSessions = sessions.filter((s) => s.live);
  const devices = [...new Set(sessions.map((s) => s.device).filter(Boolean))].sort();
  const repos = [...new Set([...sessions.map((s) => s.repo), ...(pathsCatalog.repos || [])].filter(Boolean))].sort();

  const feedBox = el("div");
  const loadFeed = async () => {
    const q = new URLSearchParams();
    if (agentsFilter.msgSession) {
      q.set("session", agentsFilter.msgSession);
    }
    if (agentsFilter.msgDevice) {
      q.set("device", agentsFilter.msgDevice);
    }
    if (agentsFilter.msgThread) {
      q.set("thread", agentsFilter.msgThread);
    }
    q.set("limit", String(agentsFilter.msgLimit));
    try {
      const res = await api("GET", `/v1/agents/messages?${q.toString()}`, undefined, { signal });
      if (signal && signal.aborted) {
        return;
      }
      renderFeed(res.messages || []);
    } catch (err) {
      if ((err && err.name === "AbortError") || (signal && signal.aborted)) {
        return;
      }
      clear(feedBox);
      feedBox.appendChild(el("div", { className: "alert-banner alert-danger", text: err.message }));
    }
  };

  const renderFeed = (msgs) => {
    clear(feedBox);
    if (msgs.length === 0) {
      feedBox.appendChild(el("div", { className: "empty-state", text: "No messages match the current filters." }));
      return;
    }
    for (const m of msgs) {
      const sender = m.from_name ? `${m.from_name} (${m.from_device})` : m.from_session;
      feedBox.appendChild(
        el(
          "article",
          { className: "message-card" },
          el(
            "div",
            { className: "message-meta" },
            el(
              "span",
              null,
              el("strong", { text: `#${m.id} ${sender}` }),
              " → ",
              el("span", { className: "mono", text: formatMessageTarget(m) }),
              " · thread ",
              el("span", { className: "mono", text: m.thread_id }),
              m.reply_to ? ` (reply to #${m.reply_to})` : "",
            ),
            el("span", { text: relTime(m.created_at) }),
          ),
          el("div", { className: "message-body mb-2", text: m.body }),
          el(
            "div",
            { className: "actions-row" },
            el("button", {
              type: "button",
              className: "btn btn-sm",
              text: "Reply",
              onclick: () => openQuickMessageModal(m.from_session, { thread_id: m.thread_id, reply_to: m.id }, () => loadFeed()),
            }),
            el("button", {
              type: "button",
              className: "btn btn-sm",
              text: "Filter Thread",
              onclick: () => {
                agentsFilter.msgThread = m.thread_id;
                threadFilterInput.value = m.thread_id;
                loadFeed();
              },
            }),
          ),
        ),
      );
    }
  };

  const presetSel = el(
    "select",
    { "aria-label": "Recipient preset" },
    el("option", { value: "", text: "Pick recipient preset…" }),
    el("option", { value: "all", text: "all (broadcast to fleet)" }),
    ...devices.map((d) => el("option", { value: `device:${d}`, text: `device:${d}` })),
    ...repos.map((r) => el("option", { value: `repo:${r}`, text: `repo:${r}` })),
    ...liveSessions.map((s) => el("option", { value: s.session_id, text: `${s.name || s.session_id} (${s.device}/${s.harness})` })),
  );

  const targetSuggestions = [
    { value: "all", label: "broadcast to fleet" },
    ...devices.map((d) => ({ value: `device:${d}`, label: "device" })),
    ...repos.map((r) => ({ value: `repo:${r}`, label: "repo" })),
    ...liveSessions.map((s) => ({ value: s.session_id, label: `${s.name || s.session_id} (${s.device}/${s.harness})` })),
  ];
  const composeForm = buildSendMessageForm("", { targets: targetSuggestions }, () => loadFeed());
  const toField = composeForm.querySelector('input[type="text"]');
  presetSel.addEventListener("change", () => {
    if (presetSel.value && toField) {
      toField.value = presetSel.value;
    }
  });
  const composeDetails = el(
    "details",
    { className: "details-box mb-3 m-0" },
    el("summary", { text: "+ Compose Fleet Message" }),
    el("div", { className: "form-grid mt-2" }, el("div", { className: "actions-row flex-end" }, presetSel), composeForm),
  );

  const sessionFilterInput = el("input", {
    type: "text",
    "aria-label": "Filter by session ID",
    placeholder: "Filter session_id…",
    value: agentsFilter.msgSession,
  });
  const threadFilterInput = el("input", {
    type: "text",
    "aria-label": "Filter by thread ID",
    placeholder: "Filter thread_id…",
    value: agentsFilter.msgThread,
  });
  const devFilterSel = el(
    "select",
    { "aria-label": "Filter messages by device" },
    el("option", { value: "", text: "All devices", selected: agentsFilter.msgDevice === "" }),
    ...devices.map((d) => el("option", { value: d, text: d, selected: agentsFilter.msgDevice === d })),
  );
  const applyBtn = el("button", {
    type: "button",
    className: "btn btn-sm btn-primary",
    text: "Apply",
    onclick: () => {
      agentsFilter.msgSession = sessionFilterInput.value.trim();
      agentsFilter.msgThread = threadFilterInput.value.trim();
      agentsFilter.msgDevice = devFilterSel.value;
      loadFeed();
    },
  });
  const clearBtn = el("button", {
    type: "button",
    className: "btn btn-sm",
    text: "Clear",
    onclick: () => {
      agentsFilter.msgSession = "";
      agentsFilter.msgThread = "";
      agentsFilter.msgDevice = "";
      sessionFilterInput.value = "";
      threadFilterInput.value = "";
      devFilterSel.value = "";
      loadFeed();
    },
  });

  root.appendChild(
    section(
      "Message Feed",
      { className: "ui-section" },
      composeDetails,
      el("div", { className: "toolbar" }, devFilterSel, sessionFilterInput, threadFilterInput, applyBtn, clearBtn),
      feedBox,
    ),
  );
  await loadFeed();
}

function renderDirectoriesView(root, sessions, ctx, pathsCatalog) {
  const devices = [...new Set(sessions.map((s) => s.device).filter(Boolean))].sort();
  root.appendChild(
    el(
      "div",
      { className: "alert-banner alert-info mb-3" },
      el("span", { text: "Harness quotas and usage tiles are tracked on Overview." }),
      el("a", { href: "#overview", className: "btn btn-sm", text: "View Quotas →" }),
    ),
  );
  root.appendChild(
    section(
      "Known Directories & Repos",
      {
        subtitle: "Captured automatically from heartbeats, spawns, and routing configs",
        className: "ui-section",
      },
      renderTrackedPathsBox(
        pathsCatalog,
        {
          open: true,
          devices,
          onUse: state.isAdmin
            ? (p) => openSpawnSessionModal(() => ctx.refresh(), { device: p.device, repo_path: p.subpath || p.tilde_path || p.path })
            : null,
          useLabel: "Spawn",
        },
        () => ctx.refresh(),
      ),
    ),
  );
}

export function bucketAgentJobs(jobs) {
  const active = [];
  const launched = [];
  const failed = [];
  for (const j of jobs || []) {
    if (j.status === "queued" || j.status === "claimed") {
      active.push(j);
    } else if (j.status === "launched") {
      launched.push(j);
    } else {
      failed.push(j);
    }
  }
  return { active, launched, failed };
}

export function buildAgentJobActionButtons(j, ctx) {
  const acts = el("div", { className: "actions-row" });
  if (state.isAdmin && (j.status === "failed" || j.status === "cancelled" || j.status === "claimed")) {
    acts.appendChild(
      el("button", {
        type: "button",
        className: "btn btn-sm",
        text: "Retry",
        onclick: async () => {
          try {
            await api("POST", `/v1/agents/jobs/${encodeURIComponent(j.id)}/retry`, {});
            ctx.refresh();
          } catch (err) {
            toast(err.message, "error");
          }
        },
      }),
    );
  }
  if (state.isAdmin && (j.status === "queued" || j.status === "claimed")) {
    acts.appendChild(
      el("button", {
        type: "button",
        className: "btn btn-sm btn-danger",
        text: "Cancel",
        onclick: async () => {
          try {
            await api("POST", `/v1/agents/jobs/${encodeURIComponent(j.id)}/cancel`, {});
            ctx.refresh();
          } catch (err) {
            toast(err.message, "error");
          }
        },
      }),
    );
  }
  return acts;
}

export function renderAgentJobsPanel(jobs, workersRes, ctx, opts = {}) {
  const { title = "Recent Agent Jobs", emptyText = "No agent spawn/kill jobs recorded yet.", pruneSource = "" } = opts;
  const host = el("div");
  const viewKey = opts.viewKey || "fleet_agent_jobs_view";
  let viewMode = (typeof localStorage !== "undefined" && localStorage.getItem(viewKey)) || agentsFilter.jobsViewMode || "board";

  const triggerLabel = (j) => {
    const src = j.source || "api";
    if (src === "slack" && j.meta && j.meta.reaction) {
      return `slack :${j.meta.reaction}: #${j.meta.channel_name || j.meta.channel_id || ""}`;
    }
    return `${src} · ${j.action || "spawn"}`;
  };

  const renderCard = (j) => {
    const variant = j.status === "launched" ? "ok" : j.status === "failed" ? "danger" : j.status === "queued" || j.status === "claimed" ? "warn" : "neutral";
    return el(
      "article",
      { className: "kanban-card" },
      el("div", { className: "kanban-card-head" }, el("strong", { className: "mono small kanban-card-title", text: j.session_name }), badge(j.status, variant)),
      el("div", { className: "kanban-card-meta mono", text: `${j.target_device}/${j.harness} · ${j.source || "api"}` }),
      el("div", { className: "small muted mono", text: `${triggerLabel(j)}${j.backend ? ` · ${j.backend}` : ""}` }),
      j.error ? el("div", { className: "kanban-callout mono", text: j.error }) : null,
      el("div", { className: "kanban-card-foot" }, el("span", { className: "small muted", text: relTime(j.updated_at) }), buildAgentJobActionButtons(j, ctx)),
    );
  };

  const draw = () => {
    clear(host);
    if (jobs.length === 0) {
      host.appendChild(el("div", { className: "empty-state", text: emptyText }));
      return;
    }
    if (viewMode !== "list") {
      const { active, launched, failed } = bucketAgentJobs(jobs);
      host.appendChild(
        renderKanbanBoard([
          { id: "active", title: "Queued / Claimed", variant: "warn", items: active, emptyText: "Queue empty", renderCard },
          { id: "launched", title: "Launched", variant: "ok", items: launched, emptyText: "None launched", renderCard },
          { id: "failed", title: "Failed / Cancelled", variant: "danger", items: failed, emptyText: "No failures", renderCard },
        ]),
      );
      return;
    }
    const tbody = el("tbody");
    for (const j of jobs) {
      const acts = buildAgentJobActionButtons(j, ctx);
      const variant = j.status === "launched" ? "ok" : j.status === "failed" ? "danger" : j.status === "queued" || j.status === "claimed" ? "warn" : "neutral";
      tbody.appendChild(
        el(
          "tr",
          null,
          cell("Session", { className: "mono small cell-primary", text: j.session_name }),
          cell("Target", { className: "mono small", text: `${j.target_device}/${j.harness}` }),
          cell("Source", { className: "mono small", text: triggerLabel(j) }),
          cell("Status", null, badge(j.status, variant)),
          cell("Detail", { className: "small", text: `${j.backend || "-"} · ${relTime(j.updated_at)}${j.error ? ` (${j.error})` : ""}` }),
          cell("Actions", { className: acts.childElementCount > 0 ? "cell-actions" : "cell-actions cell-empty" }, acts),
        ),
      );
    }
    host.appendChild(
      el(
        "div",
        { className: "table-wrap" },
        el(
          "table",
          { className: "responsive-table" },
          el("thead", null, el("tr", null, el("th", { text: "Session" }), el("th", { text: "Target" }), el("th", { text: "Source" }), el("th", { text: "Status" }), el("th", { text: "Detail" }), el("th", { text: "Actions" }))),
          tbody,
        ),
      ),
    );
  };
  draw();

  const headerActions = el(
    "div",
    { className: "actions-row" },
    renderViewToggle(viewMode, (next) => {
      viewMode = next;
      agentsFilter.jobsViewMode = next;
      if (typeof localStorage !== "undefined") {
        localStorage.setItem(viewKey, next);
      }
      draw();
    }),
  );
  if (state.isAdmin) {
    headerActions.appendChild(
      el("button", {
        type: "button",
        className: "btn btn-sm",
        text: "Prune Completed",
        onclick: async () => {
          if (!(await confirmDialog("Prune terminal jobs", "Delete launched, failed, and cancelled job records? Active sessions and repos are untouched.", "Prune"))) {
            return;
          }
          try {
            const payload = { all_terminal: true };
            if (pruneSource) {
              payload.source = pruneSource;
            }
            const res = await api("POST", "/v1/agents/jobs/cleanup", payload);
            toast(`Pruned ${res.pruned_jobs || 0} job(s)`, "ok");
            ctx.refresh();
          } catch (err) {
            toast(err.message, "error");
          }
        },
      }),
    );
  }

  const wrapper = el("div", { className: "ui-stack" });
  if (workersRes) {
    const workers = workersRes.workers || [];
    const counts = workersRes.counts || {};
    const workerChips = workers.length > 0
      ? workers.map((w) => badge(`${w.device} (${relTime(w.last_poll_at || w.updated_at)})`, isWorkerOnline(workers, w.device) ? "ok" : "neutral"))
      : [el("span", { className: "small muted", text: "no workers seen" })];
    wrapper.appendChild(
      section(
        "Mac Workers",
        { className: "ui-section" },
        el(
          "div",
          { className: "card" },
          el(
            "div",
            { className: "actions-row flex-between" },
            el("div", { className: "actions-row" }, el("strong", { className: "small", text: "Workers:" }), ...workerChips),
            el(
              "div",
              { className: "small muted" },
              `${counts.queued || 0} queued · ${counts.claimed || 0} claimed · ${counts.launched || 0} launched · ${counts.failed || 0} failed`,
            ),
          ),
        ),
      ),
    );
  }
  wrapper.appendChild(section(title, { className: "ui-section", actions: headerActions }, host));
  return wrapper;
}

async function renderJobsView(root, ctx) {
  const signal = ctx && ctx.signal;
  const [jobsRes, workersRes] = await Promise.all([
    api("GET", "/v1/agents/jobs?limit=50", undefined, { signal }),
    api("GET", "/v1/agents/workers", undefined, { signal }),
  ]);
  if (signal && signal.aborted) {
    return;
  }
  root.appendChild(renderAgentJobsPanel(jobsRes.jobs || [], workersRes, ctx));
}

async function renderRoutingView(root, ctx, pathsCatalog) {
  if (!state.isAdmin) {
    root.appendChild(el("div", { className: "empty-state", text: "Admin privileges required to configure agent routing." }));
    return;
  }
  const signal = ctx && ctx.signal;
  const [workersRes, devicesRes] = await Promise.all([
    api("GET", "/v1/agents/workers", undefined, { signal }),
    api("GET", "/v1/devices", undefined, { signal }),
  ]);
  if (signal && signal.aborted) {
    return;
  }
  const cfg = workersRes.config || {};
  const workers = workersRes.workers || [];
  const agentCounts = workersRes.agent_counts || {};
  const pendingCounts = workersRes.pending_counts || {};
  const knownDevices = (devicesRes.devices || []).filter((d) => !d.revoked_at && d.kind !== "mobile").map((d) => d.name);
  const deviceCfg = cfg.devices || {};
  const defaultDevices = Array.isArray(cfg.default_devices) ? cfg.default_devices : [];
  const allDevs = Array.from(new Set([...knownDevices, ...Object.keys(deviceCfg), ...defaultDevices])).sort();
  const wsCatalog = (pathsCatalog && pathsCatalog.workspaces) || {};

  const rowState = allDevs.map((name) => ({
    name,
    inDefault: defaultDevices.includes(name),
    workspaceDir: (deviceCfg[name] && deviceCfg[name].workspace_dir) || "",
  }));

  let defaultStrategy = cfg.default_strategy || "least_agents";
  const stratSel = el(
    "select",
    { onchange: (e) => { defaultStrategy = e.target.value; } },
    el("option", { value: "least_agents", text: "Least agents (round-robin tie-break)", selected: defaultStrategy === "least_agents" }),
    el("option", { value: "round_robin", text: "Round-robin", selected: defaultStrategy === "round_robin" }),
  );
  let defaultPolicy = cfg.default_policy || "auto";
  const policySel = el(
    "select",
    { onchange: (e) => { defaultPolicy = e.target.value; } },
    el("option", { value: "auto", text: "Auto", selected: defaultPolicy === "auto" }),
    el("option", { value: "bypass", text: "Bypass (skip permissions)", selected: defaultPolicy === "bypass" }),
    el("option", { value: "safe", text: "Safe (manual / plan)", selected: defaultPolicy === "safe" }),
  );

  const tbody = el("tbody");
  for (const row of rowState) {
    const online = isWorkerOnline(workers, row.name);
    const liveN = agentCounts[row.name] || 0;
    const pendN = pendingCounts[row.name] || 0;
    const defChk = el("input", {
      type: "checkbox",
      checked: row.inDefault,
      onchange: (e) => { row.inDefault = e.target.checked; },
    });
    const wsListID = `agent-ws-${row.name}`;
    const wsChoices = Array.from(new Set([...(wsCatalog[row.name] || []), row.workspaceDir].filter(Boolean)));
    const wsDatalist = el("datalist", { id: wsListID }, ...wsChoices.map((w) => el("option", { value: w })));
    const wsIn = el("input", {
      type: "text",
      className: "w-full",
      list: wsListID,
      "aria-label": `Default workspace for ${row.name}`,
      value: row.workspaceDir,
      placeholder: "~/workspace",
      oninput: (e) => { row.workspaceDir = e.target.value; },
    });
    tbody.appendChild(
      el(
        "tr",
        null,
        cell("Default Pool / Machine", { className: "cell-primary" }, el("label", { className: "checkbox-row" }, defChk, el("span", { className: "mono", text: row.name }))),
        cell(
          "Worker & Load",
          null,
          el(
            "div",
            { className: "actions-row" },
            badge(online ? "worker online" : "worker offline", online ? "ok" : "neutral"),
            badge(`${liveN} agent${liveN === 1 ? "" : "s"}${pendN > 0 ? ` + ${pendN} queued` : ""}`, liveN + pendN > 0 ? "info" : "neutral"),
          ),
        ),
        cell("Workspace Dir", null, wsIn, wsDatalist),
      ),
    );
  }

  const saveBtn = el("button", { type: "submit", className: "btn btn-primary", text: "Save Machines & Defaults" });
  root.appendChild(
    section(
      "Machine Workspaces & Default Pool",
      {
        subtitle: "Global spawn routing defaults shared by UI, CLI, Assistant, and Slacker",
        className: "ui-section",
      },
      el(
        "form",
        {
          className: "card form-grid",
          onsubmit: async (ev) => {
            ev.preventDefault();
            saveBtn.disabled = true;
            try {
              const devicesPayload = {};
              const defaultList = [];
              for (const row of rowState) {
                const ws = row.workspaceDir.trim();
                if (ws) {
                  devicesPayload[row.name] = { workspace_dir: ws };
                }
                if (row.inDefault) {
                  defaultList.push(row.name);
                }
              }
              await api("POST", "/v1/agents/config", {
                devices: devicesPayload,
                default_devices: defaultList,
                default_strategy: defaultStrategy,
                default_policy: defaultPolicy,
              });
              toast("Saved machine workspaces & defaults", "ok");
              ctx.refresh();
            } catch (err) {
              toast(err.message, "error");
            } finally {
              saveBtn.disabled = false;
            }
          },
        },
        el("div", { className: "card-header" }, el("h3", { className: "card-title", text: "Active Mac & Desktop Pool" }), badge(`${rowState.filter((r) => r.inDefault).length} in default pool`, "info")),
        allDevs.length === 0
          ? el("div", { className: "muted small", text: "No active Mac/desktop devices registered yet." })
          : el(
              "div",
              { className: "table-wrap" },
              el("table", { className: "responsive-table" }, el("thead", null, el("tr", null, el("th", { text: "Default Pool / Machine" }), el("th", { text: "Worker & Load" }), el("th", { text: "Default Workspace Dir" }))), tbody),
            ),
        el(
          "div",
          { className: "form-row-2" },
          field("Default Routing Strategy", stratSel),
          field("Default Permission Policy", policySel),
        ),
        el("div", { className: "actions-row flex-end" }, saveBtn),
      ),
    ),
  );
}

export async function renderAgents(root, ctx, subRoute = "") {
  const signal = ctx && ctx.signal;
  const highlightWaiting = subRoute === "waiting";
  if (subRoute === "waiting") {
    agentsFilter.tab = "sessions";
    agentsFilter.stateChip = "waiting";
  } else if (subRoute === "messages") {
    agentsFilter.tab = "messages";
  } else if (subRoute === "paths" || subRoute === "usage") {
    agentsFilter.tab = "paths";
  } else if (subRoute === "jobs") {
    agentsFilter.tab = state.isAdmin ? "jobs" : "sessions";
  } else if (subRoute === "routing") {
    agentsFilter.tab = state.isAdmin ? "routing" : "sessions";
  } else if (subRoute === "sessions") {
    agentsFilter.tab = "sessions";
  }

  let sessions = [];
  let pathsCatalog = { paths: [], repos: [], workspaces: {} };
  try {
    const [res, cat] = await Promise.all([
      api("GET", "/v1/agents?include_stale=true", undefined, { signal }),
      fetchPathsCatalog("", { signal }),
    ]);
    if (signal && signal.aborted) {
      return;
    }
    sessions = res.agents || [];
    pathsCatalog = cat;
  } catch (err) {
    if ((err && err.name === "AbortError") || (signal && signal.aborted)) {
      return;
    }
    clear(root);
    root.appendChild(el("div", { className: "alert-banner alert-danger", text: err.message }));
    return;
  }

  const draw = async () => {
    clear(root);
    const liveCount = sessions.filter((s) => s.live).length;
    const waitCount = sessions.filter((s) => s.live && (s.state === "waiting_permission" || s.state === "waiting_question")).length;

    const headerActions = el("div", { className: "actions-row" });
    if (state.isAdmin) {
      headerActions.appendChild(
        el("button", {
          type: "button",
          className: "btn btn-primary",
          text: "+ Spawn Session",
          onclick: () => openSpawnSessionModal(() => ctx.refresh()),
        }),
      );
    }
    headerActions.appendChild(
      el("button", {
        type: "button",
        className: state.isAdmin ? "btn" : "btn btn-primary",
        text: "Broadcast / Compose",
        onclick: () => openQuickMessageModal("all", {}, () => ctx.refresh()),
      }),
    );

    root.appendChild(
      el(
        "header",
        { className: "page-header" },
        el(
          "div",
          null,
          el("h1", { className: "page-title", text: "AI Agents" }),
          el("p", { className: "page-subtitle", text: `${liveCount} live · ${waitCount} waiting · ${sessions.length} retained` }),
        ),
        headerActions,
      ),
    );

    const tabDefs = [
      ["sessions", `Sessions (${liveCount})`, "#agents"],
      ["messages", "Messages", "#agents/messages"],
      ["paths", "Directories", "#agents/paths"],
    ];
    if (state.isAdmin) {
      tabDefs.splice(1, 0, ["jobs", "Jobs & Workers", "#agents/jobs"]);
      tabDefs.push(["routing", "Routing & Workspaces", "#agents/routing"]);
    }
    root.appendChild(
      el(
        "div",
        { className: "sub-tabs", role: "tablist", "aria-label": "Agent views" },
        ...tabDefs.map(([id, label, hash]) =>
          el("button", {
            type: "button",
            role: "tab",
            "aria-selected": agentsFilter.tab === id ? "true" : "false",
            className: `sub-tab${agentsFilter.tab === id ? " active" : ""}`,
            text: label,
            onclick: () => {
              agentsFilter.tab = id;
              ctx.navigate(hash);
            },
          }),
        ),
      ),
    );

    if (agentsFilter.tab === "messages") {
      await renderMessagesView(root, sessions, ctx, pathsCatalog);
    } else if (agentsFilter.tab === "paths") {
      renderDirectoriesView(root, sessions, ctx, pathsCatalog);
    } else if (agentsFilter.tab === "jobs") {
      await renderJobsView(root, ctx);
    } else if (agentsFilter.tab === "routing") {
      await renderRoutingView(root, ctx, pathsCatalog);
    } else {
      renderSessionsView(root, sessions, ctx, pathsCatalog, highlightWaiting);
    }
  };

  await draw();
}
