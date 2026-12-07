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
  tab: "sessions", // sessions | nodes | paths | routing
  viewMode: (typeof localStorage !== "undefined" && localStorage.getItem("fleet_agents_view")) || "board",
  showStale: false,
  stateChip: "live", // live | waiting | working | waiting_process | idle | all
  device: "",
  harness: "",
  repo: "",
  query: "",
};

export function bucketAgentSessions(sessions) {
  const waiting = [];
  const working = [];
  const waitingProcess = [];
  const idle = [];
  const stale = [];
  for (const s of sessions || []) {
    if (!s.live || s.state === "closed" || s.state === "exited") {
      stale.push(s);
    } else if (s.state === "waiting_permission" || s.state === "waiting_question") {
      waiting.push(s);
    } else if (s.state === "working") {
      working.push(s);
    } else if (s.state === "waiting_process") {
      waitingProcess.push(s);
    } else {
      idle.push(s);
    }
  }
  waiting.sort((a, b) => (b.waiting_seconds || 0) - (a.waiting_seconds || 0));
  waitingProcess.sort((a, b) => (b.waiting_seconds || 0) - (a.waiting_seconds || 0));
  return { waiting, working, waitingProcess, idle, stale };
}

function stateVariant(st, live) {
  if (!live || st === "closed" || st === "exited") {
    return st === "closed" || st === "exited" ? "danger" : "neutral";
  }
  if (st === "working" || st === "waiting_process") {
    return "info";
  }
  if (st === "waiting_permission" || st === "waiting_question") {
    return "warn";
  }
  return "neutral";
}

function canControlSession(ag) {
  return state.isAdmin || (state.caller && ag.device === state.caller.name);
}

function isNodeOnline(nodes, devName) {
  return Boolean((nodes || []).find((n) => n.device === devName && n.online));
}

export function renderCapErrorBox(err) {
  const d = (err && err.data) || null;
  if (!d || (!d.reason && !d.capability)) {
    return el("div", { className: "alert-banner alert-danger", text: err ? err.message : "Request failed" });
  }
  const alts = Array.isArray(d.supported_alternatives) && d.supported_alternatives.length > 0
    ? ` · alternatives: ${d.supported_alternatives.join(", ")}`
    : "";
  return el(
    "div",
    { className: "alert-banner alert-warn" },
    el(
      "div",
      null,
      el("strong", { className: "mono", text: d.error || "capability_error" }),
      d.capability ? el("span", { className: "mono small", text: ` (${d.capability})` }) : null,
      el("div", { className: "small mt-1", text: `${d.reason || err.message}${alts}` }),
    ),
  );
}

export function sessionCaps(ag) {
  return (ag && (ag.effective_capabilities || ag.capabilities)) || {};
}

export function formatLiveProgressSummary(lp) {
  if (!lp || typeof lp !== "object") {
    return "";
  }
  const parts = [];
  if (lp.phase) {
    parts.push(lp.phase);
  }
  if (Array.isArray(lp.steps) && lp.steps.length > 0) {
    const done = lp.steps.filter((s) => s.status === "done" || s.status === "completed").length;
    parts.push(`${done}/${lp.steps.length} steps`);
  }
  if (Array.isArray(lp.files_touched) && lp.files_touched.length > 0) {
    parts.push(`${lp.files_touched.length} file${lp.files_touched.length === 1 ? "" : "s"}`);
  }
  if (lp.last_error) {
    parts.push(`err: ${lp.last_error}`);
  }
  if (parts.length === 0 && lp.recent_text) {
    parts.push(lp.recent_text);
  }
  return parts.join(" · ");
}

function renderCapabilityBadges(caps = {}) {
  const items = [
    ["Idle FU", caps.follow_up_idle],
    ["Queue", caps.queue_while_busy],
    ["Steer", caps.steer_mid_turn],
    ["Stream", caps.live_stream],
    ["Approve", caps.remote_approve],
    ["Ask", caps.turn_reply],
    ["Artifacts", caps.read_artifacts],
  ];
  return items.map(([label, st]) => {
    const ok = Boolean(st && st.ok);
    const title = (st && (st.via || st.reason || st.code)) || (ok ? "available" : "unavailable");
    return el(
      "span",
      {
        className: `badge badge-${ok ? "ok" : "neutral"}`,
        title,
        text: ok ? `${label}: ${st.via || "ok"}` : `${label}: no`,
      },
    );
  });
}

function buildFollowUpForm(target, sessionObj = null, onSent = null) {
  const sid = typeof target === "string" ? target : target.session_id;
  const label = typeof target === "string" ? target : target.name || target.session_id;
  const msgInput = el("textarea", {
    rows: 3,
    placeholder: `Send follow-up instruction to ${label}…`,
  });
  const modeSel = el(
    "select",
    { "aria-label": "Delivery mode" },
    el("option", { value: "auto", text: "Auto (best supported path)" }),
    el("option", { value: "wake_idle", text: "wake_idle (idle prompt)" }),
    el("option", { value: "queue_next", text: "queue_next (while busy)" }),
    el("option", { value: "steer", text: "steer (mid-turn)" }),
  );
  const reportBox = el("div");
  const sendBtn = el("button", { type: "submit", className: "btn btn-primary", text: "Send Follow-Up" });

  msgInput.addEventListener("input", () => {
    state.editing = Boolean(msgInput.value.trim());
  });

  const caps = sessionObj ? sessionCaps(sessionObj) : null;
  const capHint = caps && Object.keys(caps).length > 0
    ? el("div", { className: "actions-row" }, ...renderCapabilityBadges(caps))
    : null;

  return el(
    "form",
    {
      className: "form-grid",
      onsubmit: async (ev) => {
        ev.preventDefault();
        const message = msgInput.value.trim();
        if (!message) {
          toast("Follow-up message is required", "warn");
          return;
        }
        sendBtn.disabled = true;
        clear(reportBox);
        try {
          const res = await api("POST", `/v1/sessions/${encodeURIComponent(sid)}/follow-up`, {
            message,
            mode: modeSel.value,
          });
          msgInput.value = "";
          state.editing = false;
          reportBox.appendChild(
            el("div", {
              className: "alert-banner alert-ok",
              text: `Delivered to ${res.session_id} via ${res.via} (mode=${res.mode})`,
            }),
          );
          toast(`Follow-up delivered via ${res.via}`, "ok");
          if (onSent) {
            onSent(res);
          }
        } catch (err) {
          reportBox.appendChild(renderCapErrorBox(err));
          toast(err.message, "warn");
        } finally {
          sendBtn.disabled = false;
        }
      },
    },
    capHint,
    field("Delivery Mode", modeSel),
    field("Follow-Up Prompt", msgInput),
    el("div", { className: "actions-row flex-end" }, sendBtn),
    reportBox,
  );
}

export function openFollowUpModal(sessionOrID, onSent = null) {
  const sid = typeof sessionOrID === "string" ? sessionOrID : sessionOrID.session_id;
  const name = typeof sessionOrID === "string" ? sessionOrID : sessionOrID.name || sessionOrID.session_id;
  const form = buildFollowUpForm(sessionOrID, typeof sessionOrID === "object" ? sessionOrID : null, (res) => {
    closeModal();
    if (onSent) {
      onSent(res);
    }
  });
  openModal(`Follow-Up: ${name}`, form, {
    onClose: () => {
      state.editing = false;
    },
  });
}

export async function openSpawnSessionModal(onSpawned = null, initial = {}) {
  let provRes;
  let devicesRes;
  let pathsCatalog;
  try {
    [provRes, devicesRes, pathsCatalog] = await Promise.all([
      api("GET", "/v1/providers"),
      api("GET", "/v1/devices"),
      fetchPathsCatalog(),
    ]);
  } catch (err) {
    toast(err.message, "error");
    return;
  }

  const cfg = provRes.config || {};
  const nodes = provRes.nodes || [];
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
    el("option", { value: "agy", text: "agy (antigravity)" }),
    el("option", { value: "codex", text: "codex" }),
  );
  const backendSel = el(
    "select",
    null,
    el("option", { value: "auto", text: "Auto (provider default: app for agy, rex for CLI)" }),
    el("option", { value: "rex", text: "Rex (interactive terminal / remote control)" }),
    el("option", { value: "tmux", text: "tmux (detached session)" }),
    el("option", { value: "app", text: "Antigravity App" }),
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
    placeholder: "subpath (e.g. fleet), ~/path, or blank=~/workspace/<session>",
  });
  const repoChipsRow = el("div", { className: "chips-row mt-1" });
  const nameIn = el("input", { type: "text", placeholder: "auto-generated if blank" });
  const promptIn = el("textarea", { rows: 4, placeholder: "Optional prompt (leave blank for an interactive session)" });
  const errBox = el("div");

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
      const node = nodes.find((n) => n.device === devName);
      const count = node ? node.live_sessions || 0 : 0;
      const online = Boolean(node && node.online);
      return `${devName} (${count})${online ? " · online" : " · offline"}`;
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
        clear(errBox);
        try {
          const res = await api("POST", "/v1/sessions/spawn", {
            source: "ui",
            harness: harnessSel.value,
            backend: backendSel.value,
            name: nameIn.value.trim(),
            devices: selectedDevices,
            strategy: stratSel.value,
            policy: policySel.value,
            repo_path: repoIn.value.trim(),
            prompt: promptIn.value.trim(),
          });
          toast(`Spawned ${res.harness}:${res.backend} session ${res.session_name} on ${res.target_device}`, "ok");
          state.editing = false;
          closeModal();
          if (onSpawned) {
            onSpawned(res);
          }
        } catch (err) {
          errBox.appendChild(renderCapErrorBox(err));
          toast(err.message, "error");
        } finally {
          spawnBtn.disabled = false;
        }
      },
    },
    el(
      "div",
      { className: "form-row-2" },
      field("Provider / Harness", harnessSel),
      field("Backend", backendSel),
    ),
    el(
      "div",
      { className: "form-row-2" },
      field("Permission Policy", policySel),
      field("Routing Strategy", stratSel),
    ),
    el(
      "div",
      { className: "field" },
      el("span", { className: "field-label", text: "Target Machine(s)" }),
      deviceChipsBox,
    ),
    field("Session Name (optional)", nameIn),
    field(
      "Directory / Repo",
      repoIn,
      el("div", null, repoDatalist, repoChipsRow, wsHints.length > 0 ? el("div", { className: "field-hint mono mt-1", text: `Workspaces: ${wsHints.join(" · ")}` }) : null),
    ),
    field("Initial Prompt (optional)", promptIn),
    errBox,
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

async function closeSession(ag, onDone) {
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
    const res = await api("POST", `/v1/sessions/${encodeURIComponent(ag.session_id)}/close`, {});
    toast(
      res.worker_online
        ? `Closed ${ag.name || ag.session_id} on ${ag.device}`
        : `Marked ${ag.name || ag.session_id} closed (node offline)`,
      res.worker_online ? "ok" : "warn",
    );
    onDone();
  } catch (err) {
    toast(err.message, "error");
  }
}

async function closeAllAgents(harness, label, deviceFilter, liveCount, onDone) {
  const scopeDev = deviceFilter ? `on ${deviceFilter}` : state.isAdmin ? "across all devices" : `on ${state.caller ? state.caller.name : "this device"}`;
  const countTxt = liveCount > 0 ? ` (${liveCount} live)` : "";
  const ok = await confirmDialog(
    `Close ${label}?`,
    `Close ${label.toLowerCase()} ${scopeDev}${countTxt}?`,
    `Close ${label}`,
    true,
  );
  if (!ok) {
    return;
  }
  try {
    const res = await api("POST", "/v1/sessions/close-all", { harness, device: deviceFilter || "" });
    const devs = (res.devices || []).join(", ") || "none";
    toast(`Closed ${res.closed || 0} ${label.toLowerCase()} (${devs})`, "ok");
    onDone();
  } catch (err) {
    toast(err.message, "error");
  }
}

export async function respondToPendingSession(sid, payload, onDone) {
  try {
    const res = await api("POST", `/v1/sessions/${encodeURIComponent(sid)}/respond`, payload);
    toast(`Sent ${res.decision} via ${res.via}`, "ok");
    if (onDone) {
      await onDone(res);
    }
    return true;
  } catch (err) {
    const code = err && err.data && err.data.error;
    if (code === "action_already_resolved" || err.status === 409) {
      toast("Already resolved locally", "info");
      if (onDone) {
        await onDone(null);
      }
      return false;
    }
    toast(err.message || "Failed to send response", "error");
    return false;
  }
}

export async function openAgentInspectModal(sessionID, onDone) {
  let detail;
  let artRes;
  try {
    const [dRes, aRes] = await Promise.all([
      api("GET", `/v1/sessions/${encodeURIComponent(sessionID)}`),
      api("GET", `/v1/sessions/${encodeURIComponent(sessionID)}/artifacts`),
    ]);
    detail = dRes.session;
    artRes = aRes;
  } catch (err) {
    toast(err.message, "error");
    return;
  }

  const root = el("div", { className: "form-grid" });
  const detailCaps = sessionCaps(detail);
  const pending = detail.pending_action || null;
  if (pending) {
    const isWait = detail.state === "waiting_permission" || detail.state === "waiting_question";
    const remoteApproveOK = isWait && Boolean(detailCaps.remote_approve && detailCaps.remote_approve.ok);
    const bannerClass = detail.state === "waiting_process" ? "alert-banner alert-info" : "alert-banner alert-warn";
    const actionRow = el("div", { className: "actions-row mt-2" });
    if (isWait && canControlSession(detail)) {
      const refreshAll = async () => {
        closeModal();
        if (onDone) {
          await onDone();
        }
      };
      let busy = false;
      const setRowBusy = (v) => {
        busy = v;
        for (const node of actionRow.querySelectorAll("button, input")) {
          node.disabled = v;
        }
      };
      const sendAction = async (payload) => {
        if (busy) {
          return;
        }
        setRowBusy(true);
        const ok = await respondToPendingSession(detail.session_id, payload, refreshAll);
        if (!ok) {
          setRowBusy(false);
        }
      };
      if (remoteApproveOK && detail.state === "waiting_permission") {
        actionRow.appendChild(
          el("button", {
            type: "button",
            className: "btn btn-sm btn-primary",
            text: "Approve",
            onclick: () => sendAction({ action_id: pending.action_id || "", decision: "approve" }),
          }),
        );
        actionRow.appendChild(
          el("button", {
            type: "button",
            className: "btn btn-sm btn-danger",
            text: "Deny",
            onclick: () => sendAction({ action_id: pending.action_id || "", decision: "deny" }),
          }),
        );
      } else if (remoteApproveOK && detail.state === "waiting_question") {
        let qOpts = [];
        if (pending.options) {
          try {
            const parsed = JSON.parse(pending.options);
            if (Array.isArray(parsed)) {
              qOpts = parsed.slice(0, 4);
            }
          } catch {
            qOpts = [];
          }
        }
        qOpts.forEach((opt, idx) => {
          actionRow.appendChild(
            el("button", {
              type: "button",
              className: "btn btn-sm btn-primary",
              text: String(opt),
              onclick: () => sendAction({ action_id: pending.action_id || "", decision: "answer", option_index: idx + 1, answer: String(opt) }),
            }),
          );
        });
        const ansInput = el("input", { type: "text", className: "grow", placeholder: "Reply to question…" });
        actionRow.appendChild(ansInput);
        actionRow.appendChild(
          el("button", {
            type: "button",
            className: "btn btn-sm",
            text: "Send Answer",
            onclick: () => {
              const txt = ansInput.value.trim();
              if (!txt) {
                toast("Answer text is required", "warn");
                return;
              }
              sendAction({ action_id: pending.action_id || "", decision: "answer", answer: txt });
            },
          }),
        );
      } else {
        const uiHint = (detailCaps.remote_ui || "provider app").replace(/_/g, " ");
        actionRow.appendChild(badge(`Approve in ${uiHint}`, "neutral"));
      }
    }
    root.appendChild(
      el(
        "div",
        { className: bannerClass },
        el(
          "div",
          null,
          el("strong", { text: `${detail.state} (${formatDuration(detail.waiting_seconds || 0)})` }),
          " · ",
          el("span", { className: "mono", text: [pending.kind, pending.tool, pending.event].filter(Boolean).join(" / ") }),
          pending.detail ? el("div", { className: "mono small mt-1", text: pending.detail }) : null,
          actionRow.childNodes.length > 0 ? actionRow : null,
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
          badge(`${detail.harness}:${detail.backend || "rex"}`, "neutral"),
          badge(`${detail.state}${detail.live ? "" : " (stale)"}`, stateVariant(detail.state, detail.live)),
          makeCopyBtn(detail.session_id, "Copy ID"),
        ),
      ),
      el(
        "dl",
        { className: "kv-list" },
        el("dt", { className: "kv-label", text: "Session ID" }),
        el("dd", { className: "kv-value mono", text: detail.session_id }),
        el("dt", { className: "kv-label", text: "Device / Backend" }),
        el("dd", { className: "kv-value", text: `${detail.device} · ${detail.harness}:${detail.backend}${detail.pid ? ` (pid ${detail.pid})` : ""}` }),
        el("dt", { className: "kv-label", text: "Repo / Branch" }),
        el("dd", { className: "kv-value mono", text: detail.repo ? `${detail.repo}${detail.branch ? `@${detail.branch}` : ""}` : "-" }),
        el("dt", { className: "kv-label", text: "Working Dir" }),
        el("dd", { className: "kv-value mono", text: detail.cwd || "-" }),
        detail.close_reason ? el("dt", { className: "kv-label", text: "Close Reason" }) : null,
        detail.close_reason ? el("dd", { className: "kv-value mono", text: detail.close_reason }) : null,
        el("dt", { className: "kv-label", text: "Updated" }),
        el("dd", { className: "kv-value", text: `${relTime(detail.updated_at)} (started ${relTime(detail.started_at)})` }),
      ),
      el("div", { className: "actions-row mt-2" }, ...renderCapabilityBadges(detailCaps)),
    ),
  );

  if (detail.live_progress) {
    const lp = detail.live_progress;
    const lpCard = el(
      "div",
      { className: "card" },
      el("div", { className: "card-header" }, el("h3", { className: "card-title", text: "Live Progress" }), lp.updated_at ? el("span", { className: "small muted", text: relTime(lp.updated_at) }) : null),
    );
    if (lp.phase) {
      lpCard.appendChild(el("div", { className: "small", text: lp.phase }));
    }
    if (Array.isArray(lp.steps) && lp.steps.length > 0) {
      lpCard.appendChild(
        el(
          "ul",
          { className: "small mt-1" },
          ...lp.steps.map((st) => el("li", { text: `[${st.status || "pending"}] ${st.title}` })),
        ),
      );
    }
    if (Array.isArray(lp.files_touched) && lp.files_touched.length > 0) {
      lpCard.appendChild(el("div", { className: "mono small muted mt-1", text: `Files: ${lp.files_touched.join(", ")}` }));
    }
    if (lp.last_error) {
      lpCard.appendChild(el("div", { className: "alert-banner alert-danger mt-1", text: lp.last_error }));
    }
    if (lp.recent_text) {
      lpCard.appendChild(el("pre", { className: "code-block mt-1", text: lp.recent_text }));
    }
    root.appendChild(lpCard);
  }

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
            const res = await api("POST", `/v1/sessions/${encodeURIComponent(detail.session_id)}/rename`, { name: renameInput.value.trim() });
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
      detail.state !== "closed" && detail.state !== "exited"
        ? el("button", {
            type: "button",
            className: "btn btn-sm btn-danger",
            text: "Close Session",
            onclick: () => closeSession(detail, () => {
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

  let modalTab = "digest";
  const tabBody = el("div", { className: "ui-stack" });
  const modalTabs = [
    ["digest", "TurnDigest"],
    ["followup", "Follow-Up"],
    ["artifacts", `Artifacts (${(artRes.artifacts || []).length})`],
    ["events", `Events (${(detail.events || []).length})`],
    ["notes", `Notes (${(detail.notes || []).length})`],
  ];

  const drawModalTab = () => {
    clear(tabBody);
    for (const btn of tabBar.children) {
      const active = btn.dataset.tab === modalTab;
      btn.classList.toggle("active", active);
      btn.setAttribute("aria-selected", active ? "true" : "false");
    }

    if (modalTab === "digest") {
      const d = detail.last_digest;
      const digestCard = el("div", { className: "card" }, el("h3", { className: "card-title mb-2", text: d ? `Last Turn (#${d.turn_number}, stop=${d.stop_reason || "-"})` : "Last TurnDigest" }));
      if (!d) {
        digestCard.appendChild(el("div", { className: "muted small", text: detail.summary || "No TurnDigest captured yet." }));
      } else {
        if (d.user_prompt) {
          digestCard.appendChild(el("div", { className: "small muted mb-1", text: `Prompt: ${d.user_prompt}` }));
        }
        if (d.final_assistant) {
          digestCard.appendChild(el("pre", { className: "code-block mt-1", text: d.final_assistant }));
        }
        if (d.git_diff_stat || detail.git_diff_stat) {
          digestCard.appendChild(el("pre", { className: "code-block mt-2", text: d.git_diff_stat || detail.git_diff_stat }));
        }
      }
      tabBody.appendChild(digestCard);
      if (detail.git_status) {
        tabBody.appendChild(
          el("details", { className: "details-box m-0" }, el("summary", { text: "Git Status" }), el("pre", { className: "code-block mt-2", text: detail.git_status })),
        );
      }
      return;
    }

    if (modalTab === "followup") {
      tabBody.appendChild(
        el(
          "div",
          { className: "card" },
          el("h3", { className: "card-title mb-2", text: "Send Capability-Checked Follow-Up" }),
          buildFollowUpForm(detail, detail, () => {
            if (onDone) {
              onDone();
            }
          }),
        ),
      );
      return;
    }

    if (modalTab === "artifacts") {
      const artOut = el("div");
      const readRemote = async (query) => {
        clear(artOut);
        artOut.appendChild(el("div", { className: "muted small", text: "Reading from fleet node…" }));
        try {
          const res = await api("GET", `/v1/sessions/${encodeURIComponent(detail.session_id)}/artifacts/read?${query}`);
          clear(artOut);
          artOut.appendChild(el("pre", { className: "code-block", text: res.content || "(empty)" }));
        } catch (err) {
          clear(artOut);
          artOut.appendChild(renderCapErrorBox(err));
        }
      };
      const artCard = el(
        "div",
        { className: "card" },
        el(
          "div",
          { className: "card-header" },
          el("h3", { className: "card-title", text: "Indexed Artifacts & On-Demand Reads" }),
          el(
            "div",
            { className: "actions-row" },
            el("button", { type: "button", className: "btn btn-sm", text: "Git Diff", onclick: () => readRemote("kind=git_diff") }),
            el("button", { type: "button", className: "btn btn-sm", text: "Final Reply", onclick: () => readRemote("kind=transcript&final_only=1") }),
            el("button", { type: "button", className: "btn btn-sm", text: "Transcript (Last 12)", onclick: () => readRemote("kind=transcript&last_n=12") }),
          ),
        ),
      );
      const arts = artRes.artifacts || [];
      if (arts.length === 0) {
        artCard.appendChild(el("div", { className: "muted small", text: "No indexed artifact files yet." }));
      } else {
        for (const a of arts) {
          artCard.appendChild(
            el(
              "div",
              { className: "actions-row flex-between mt-1" },
              el("span", { className: "mono small", text: `[${a.kind}] ${a.path} (${a.size_bytes}B)` }),
              el("button", {
                type: "button",
                className: "btn btn-sm",
                text: "Read",
                onclick: () => readRemote(`kind=artifact&path=${encodeURIComponent(a.path)}`),
              }),
            ),
          );
        }
      }
      tabBody.appendChild(artCard);
      tabBody.appendChild(artOut);
      return;
    }

    if (modalTab === "events") {
      const evCard = el("div", { className: "card" }, el("h3", { className: "card-title mb-2", text: "Filtered ACP Events" }));
      const evs = detail.events || [];
      if (evs.length === 0) {
        evCard.appendChild(el("div", { className: "muted small", text: "No filtered events recorded yet." }));
      } else {
        for (const ev of evs) {
          evCard.appendChild(
            el(
              "div",
              { className: "message-card" },
              el("div", { className: "message-meta" }, badge(ev.kind, "info"), el("span", { text: relTime(ev.created_at) })),
              el("div", { className: "message-body small mono", text: ev.summary }),
            ),
          );
        }
      }
      tabBody.appendChild(evCard);
      return;
    }

    const noteInput = el("input", { type: "text", className: "grow", placeholder: "Add shared session note (does not wake agent)…" });
    const notesCard = el("div", { className: "card" }, el("h3", { className: "card-title mb-2", text: "Shared Session Notes" }));
    notesCard.appendChild(
      el(
        "form",
        {
          className: "actions-row mb-2",
          onsubmit: async (ev) => {
            ev.preventDefault();
            const body = noteInput.value.trim();
            if (!body) {
              return;
            }
            try {
              const res = await api("POST", `/v1/sessions/${encodeURIComponent(detail.session_id)}/notes`, { body });
              detail.notes = [res.note, ...(detail.notes || [])];
              noteInput.value = "";
              toast("Note added", "ok");
              drawModalTab();
            } catch (err) {
              toast(err.message, "error");
            }
          },
        },
        noteInput,
        el("button", { type: "submit", className: "btn btn-sm btn-primary", text: "Add Note" }),
      ),
    );
    const notes = detail.notes || [];
    if (notes.length === 0) {
      notesCard.appendChild(el("div", { className: "muted small", text: "No notes attached yet." }));
    } else {
      for (const n of notes) {
        notesCard.appendChild(
          el(
            "div",
            { className: "message-card" },
            el("div", { className: "message-meta" }, el("strong", { text: n.author }), el("span", { text: relTime(n.created_at) })),
            el("div", { className: "message-body small", text: n.body }),
          ),
        );
      }
    }
    tabBody.appendChild(notesCard);
  };

  const tabBar = el(
    "div",
    { className: "sub-tabs", role: "tablist" },
    ...modalTabs.map(([id, label]) =>
      el("button", {
        type: "button",
        role: "tab",
        dataset: { tab: id },
        className: `sub-tab${modalTab === id ? " active" : ""}`,
        text: label,
        onclick: () => {
          modalTab = id;
          drawModalTab();
        },
      }),
    ),
  );

  root.appendChild(tabBar);
  root.appendChild(tabBody);
  drawModalTab();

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
  const caps = sessionCaps(ag);
  const idleFU = caps.follow_up_idle;
  const lpText = formatLiveProgressSummary(ag.live_progress);

  const cardActions = el(
    "div",
    { className: "actions-row" },
    el("button", {
      type: "button",
      className: "btn btn-sm",
      text: "Follow-Up",
      onclick: (ev) => {
        ev.stopPropagation();
        openFollowUpModal(ag, () => ctx.refresh());
      },
    }),
  );
  if (canControlSession(ag) && ag.state !== "closed" && ag.state !== "exited") {
    cardActions.appendChild(
      el("button", {
        type: "button",
        className: "btn btn-sm btn-danger",
        text: "Close",
        onclick: (ev) => {
          ev.stopPropagation();
          closeSession(ag, () => ctx.refresh());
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
      badge(`${ag.harness}:${ag.backend || "rex"}`, "neutral"),
    ),
    el(
      "div",
      { className: "kanban-card-meta mono" },
      el("span", { text: ag.device }),
      repoLabel ? el("span", { text: `· ${repoLabel}` }) : null,
    ),
    ag.title || ag.summary || lpText ? el("div", { className: "kanban-card-summary", text: lpText || ag.title || ag.summary }) : null,
    isWaiting || (ag.live && ag.state === "waiting_process") || pendingText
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
        idleFU && idleFU.ok ? badge(`idle:${idleFU.via || "ok"}`, "ok") : badge("no idle FU", "neutral"),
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
          text: cnt > 0 ? `Close ${label} (${cnt})` : `Close ${label}`,
          onclick: () => {
            const latest = computeScopeStats();
            closeAllAgents(h, `${label} Sessions`, latest.scopeDevice, latest.liveByHarness[h], () => ctx.refresh());
          },
        }),
      );
    }
    killButtonsRow.appendChild(
      el("button", {
        type: "button",
        className: "btn btn-sm btn-danger",
        text: totalLiveForScope > 0 ? `Close All (${totalLiveForScope})` : "Close All",
        onclick: () => {
          const latest = computeScopeStats();
          closeAllAgents("all", "All Sessions", latest.scopeDevice, latest.totalLiveForScope, () => ctx.refresh());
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
    return [s.name, s.title, s.summary, s.repo, s.branch, s.cwd, s.session_id, s.device, s.harness, s.backend].some((v) =>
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
          text: `Show closed (${staleCount})`,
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
        ["waiting_process", "Waiting on Process"],
        ["idle", "Idle"],
        ["all", "All (incl. closed)"],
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
          id: "waiting_process",
          title: "Waiting on Process",
          variant: "info",
          items: buckets.waitingProcess,
          emptyText: "No sessions waiting on processes",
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
          title: "Closed",
          variant: "neutral",
          items: buckets.stale,
          emptyText: "No closed sessions",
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
      if (agentsFilter.stateChip === "waiting_process" && (!s.live || s.state !== "waiting_process")) {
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
      const repoLabel = ag.repo ? (ag.branch ? `${ag.repo}@${ag.branch}` : ag.repo) : ag.cwd || "-";
      const idleFU = sessionCaps(ag).follow_up_idle;
      const actions = el(
        "div",
        { className: "actions-row" },
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Follow-Up",
          onclick: (ev) => {
            ev.stopPropagation();
            openFollowUpModal(ag, () => ctx.refresh());
          },
        }),
      );
      if (canControlSession(ag) && ag.state !== "closed" && ag.state !== "exited") {
        actions.appendChild(
          el("button", {
            type: "button",
            className: "btn btn-sm btn-danger",
            text: "Close",
            onclick: (ev) => {
              ev.stopPropagation();
              closeSession(ag, () => ctx.refresh());
            },
          }),
        );
      }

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
            el("div", { className: "strong", text: ag.name || ag.session_id }),
            el("div", { className: "small muted mono", text: `${ag.device} · ${ag.harness}:${ag.backend || "rex"} · ${repoLabel}` }),
          ),
          cell("State", null, badge(ag.state, stateVariant(ag.state, ag.live))),
          cell("Follow-Up Idle", null, idleFU && idleFU.ok ? badge(idleFU.via || "ok", "ok") : badge("no", "neutral")),
          cell("Updated", { className: "small muted", text: relTime(ag.updated_at) }),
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
              el("th", { text: "State" }),
              el("th", { text: "Follow-Up Idle" }),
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

async function renderNodesAndProvidersView(root, ctx) {
  const signal = ctx && ctx.signal;
  const provRes = await api("GET", "/v1/providers", undefined, { signal });
  if (signal && signal.aborted) {
    return;
  }
  const nodes = provRes.nodes || [];
  const profiles = provRes.profiles || [];

  const nodesBody = el("tbody");
  for (const n of nodes) {
    const provBadges = (n.providers || []).map((p) =>
      badge(`${p.provider}:${p.backend}${p.available ? "" : " (off)"}`, p.available ? "ok" : "neutral"),
    );
    const issues = n.health_issues || [];
    let healthNode = badge(n.health_status || "unknown", "neutral");
    if (n.health_status === "ok") {
      healthNode = badge("ok", "ok");
    } else if (n.health_status === "degraded") {
      const detail = issues.map((it) => `${it.code}: ${it.summary}`).join("; ");
      healthNode = el(
        "div",
        { className: "stack-xs" },
        badge(`degraded (${issues.length || 1})`, "warn"),
        detail ? el("div", { className: "small muted", text: detail, title: detail }) : null,
      );
    }
    nodesBody.appendChild(
      el(
        "tr",
        null,
        cell("Device", { className: "cell-primary mono", text: n.device }),
        cell("Status", null, badge(n.online ? "online" : "offline", n.online ? "ok" : "danger")),
        cell("Health", null, healthNode),
        cell("Default Backend", { className: "mono small", text: n.default_backend || "auto" }),
        cell("Live Sessions", { className: "mono small", text: String(n.live_sessions || 0) }),
        cell("Version", { className: "mono small", text: n.version || "-" }),
        cell("Available Providers", null, el("div", { className: "actions-row" }, ...provBadges)),
      ),
    );
  }
  root.appendChild(
    section(
      "Connected Mac Nodes (`fleet node`)",
      { className: "ui-section" },
      nodes.length === 0
        ? el("div", { className: "empty-state", text: "No fleet node daemons registered yet." })
        : el(
            "div",
            { className: "table-wrap" },
            el(
              "table",
              { className: "responsive-table" },
              el("thead", null, el("tr", null, el("th", { text: "Device" }), el("th", { text: "Status" }), el("th", { text: "Health" }), el("th", { text: "Backend" }), el("th", { text: "Sessions" }), el("th", { text: "Version" }), el("th", { text: "Providers" }))),
              nodesBody,
            ),
          ),
    ),
  );

  const profBody = el("tbody");
  const ruleBadge = (r) => {
    if (!r || !r.supported) {
      return badge("no", "neutral");
    }
    if (r.requires_runtime_check) {
      return badge(`probe (${r.mechanism})`, "warn");
    }
    return badge(r.mechanism || "yes", "ok");
  };
  for (const p of profiles) {
    profBody.appendChild(
      el(
        "tr",
        null,
        cell("Provider / Backend", { className: "cell-primary mono", text: `${p.provider}:${p.backend}` }),
        cell("Follow-Up Idle", null, ruleBadge(p.follow_up_idle)),
        cell("Queue Busy", null, ruleBadge(p.queue_while_busy)),
        cell("Steer", null, ruleBadge(p.steer_mid_turn)),
        cell("Ask / Reply", null, ruleBadge(p.turn_reply_capture)),
        cell("Archive Reconcile", null, ruleBadge(p.archive_reconcile)),
      ),
    );
  }
  root.appendChild(
    section(
      "Provider Capability Matrix",
      { className: "ui-section" },
      el(
        "div",
        { className: "table-wrap" },
        el(
          "table",
          { className: "responsive-table" },
          el("thead", null, el("tr", null, el("th", { text: "Provider:Backend" }), el("th", { text: "Idle Follow-Up" }), el("th", { text: "Queue Busy" }), el("th", { text: "Steer" }), el("th", { text: "Ask" }), el("th", { text: "Archive Sync" }))),
          profBody,
        ),
      ),
    ),
  );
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
        subtitle: "Captured automatically from active sessions, spawns, and routing configs",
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

async function renderRoutingView(root, ctx, pathsCatalog) {
  if (!state.isAdmin) {
    root.appendChild(el("div", { className: "empty-state", text: "Admin privileges required to configure agent routing." }));
    return;
  }
  const signal = ctx && ctx.signal;
  const [provRes, devicesRes] = await Promise.all([
    api("GET", "/v1/providers", undefined, { signal }),
    api("GET", "/v1/devices", undefined, { signal }),
  ]);
  if (signal && signal.aborted) {
    return;
  }
  const cfg = provRes.config || {};
  const nodes = provRes.nodes || [];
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
    { onchange: (ev) => { defaultStrategy = ev.target.value; } },
    el("option", { value: "least_agents", text: "Least agents", selected: defaultStrategy === "least_agents" }),
    el("option", { value: "round_robin", text: "Round-robin", selected: defaultStrategy === "round_robin" }),
  );
  let defaultPolicy = cfg.default_policy || "auto";
  const policySel = el(
    "select",
    { onchange: (ev) => { defaultPolicy = ev.target.value; } },
    el("option", { value: "auto", text: "Auto (bypass for tmux, default otherwise)", selected: defaultPolicy === "auto" }),
    el("option", { value: "bypass", text: "Bypass", selected: defaultPolicy === "bypass" }),
    el("option", { value: "safe", text: "Safe (manual / plan)", selected: defaultPolicy === "safe" }),
  );

  const tbody = el("tbody");
  for (const row of rowState) {
    const defChk = el("input", {
      type: "checkbox",
      checked: row.inDefault,
      onchange: (ev) => { row.inDefault = ev.target.checked; },
    });
    const wsIn = el("input", {
      type: "text",
      list: `agent-ws-list-${row.name}`,
      value: row.workspaceDir,
      placeholder: "~/workspace (required before repo spawns)",
      oninput: (ev) => { row.workspaceDir = ev.target.value; },
    });
    const wsList = el("datalist", { id: `agent-ws-list-${row.name}` }, ...(wsCatalog[row.name] || []).map((w) => el("option", { value: w })));
    const online = isNodeOnline(nodes, row.name);
    const node = nodes.find((n) => n.device === row.name);
    const liveN = node ? node.live_sessions || 0 : 0;

    tbody.appendChild(
      el(
        "tr",
        null,
        cell("Default Pool / Machine", { className: "cell-primary" }, el("label", { className: "checkbox-row" }, defChk, el("span", { className: "mono", text: row.name }))),
        cell(
          "Node & Load",
          null,
          el(
            "div",
            { className: "actions-row" },
            badge(online ? "node online" : "node offline", online ? "ok" : "neutral"),
            badge(`${liveN} session${liveN === 1 ? "" : "s"}`, liveN > 0 ? "info" : "neutral"),
          ),
        ),
        cell("Workspace Dir", null, wsIn, wsList),
      ),
    );
  }

  const saveBtn = el("button", { type: "submit", className: "btn btn-primary", text: "Save Machines & Defaults" });
  root.appendChild(
    section(
      "Machine Workspaces & Default Pool",
      { subtitle: "Global spawn routing defaults shared by UI, CLI, MCP, Assistant, and Slacker", className: "ui-section" },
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
              el("table", { className: "responsive-table" }, el("thead", null, el("tr", null, el("th", { text: "Default Pool / Machine" }), el("th", { text: "Node & Load" }), el("th", { text: "Default Workspace Dir" }))), tbody),
            ),
        el("div", { className: "form-row-2" }, field("Default Routing Strategy", stratSel), field("Default Permission Policy", policySel)),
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
  } else if (subRoute === "nodes" || subRoute === "providers") {
    agentsFilter.tab = "nodes";
  } else if (subRoute === "paths" || subRoute === "usage") {
    agentsFilter.tab = "paths";
  } else if (subRoute === "routing") {
    agentsFilter.tab = state.isAdmin ? "routing" : "sessions";
  } else if (subRoute === "sessions") {
    agentsFilter.tab = "sessions";
  }

  let sessions = [];
  let pathsCatalog = { paths: [], repos: [], workspaces: {} };
  try {
    const [res, cat] = await Promise.all([
      api("GET", "/v1/sessions?include_closed=true", undefined, { signal }),
      fetchPathsCatalog("", { signal }),
    ]);
    if (signal && signal.aborted) {
      return;
    }
    sessions = res.sessions || [];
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
      ["nodes", "Nodes & Providers", "#agents/nodes"],
      ["paths", "Directories", "#agents/paths"],
    ];
    if (state.isAdmin) {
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

    if (agentsFilter.tab === "nodes") {
      await renderNodesAndProvidersView(root, ctx);
    } else if (agentsFilter.tab === "paths") {
      renderDirectoriesView(root, sessions, ctx, pathsCatalog);
    } else if (agentsFilter.tab === "routing") {
      await renderRoutingView(root, ctx, pathsCatalog);
    } else {
      renderSessionsView(root, sessions, ctx, pathsCatalog, highlightWaiting);
    }
  };

  await draw();

  let sseTimer = null;
  let reloadSeq = 0;
  let needReload = false;
  const refreshSessionsAndDraw = async () => {
    if (needReload) {
      needReload = false;
      const seq = ++reloadSeq;
      try {
        const res = await api("GET", "/v1/sessions?include_closed=true", undefined, { signal });
        if (seq !== reloadSeq || (signal && signal.aborted)) {
          return;
        }
        sessions = res.sessions || [];
      } catch (err) {
        if ((err && err.name === "AbortError") || (signal && signal.aborted)) {
          return;
        }
      }
    }
    if (!state.modalOpen && !state.editing && agentsFilter.tab === "sessions" && !(signal && signal.aborted)) {
      draw();
    }
  };
  const onSSE = (ev) => {
    const t = ev && ev.detail ? ev.detail.type : "";
    if (t !== "session_progress" && t !== "attention_updated") {
      return;
    }
    if (agentsFilter.tab !== "sessions" || state.modalOpen || state.editing) {
      return;
    }
    if (t === "session_progress") {
      const updated = ev.detail.payload && ev.detail.payload.data;
      if (updated && updated.session_id) {
        const idx = sessions.findIndex((s) => s.session_id === updated.session_id);
        if (idx >= 0) {
          sessions[idx] = { ...sessions[idx], ...updated };
        } else {
          needReload = true;
        }
      } else {
        needReload = true;
      }
    } else {
      needReload = true;
    }
    if (sseTimer) {
      clearTimeout(sseTimer);
    }
    sseTimer = setTimeout(() => {
      sseTimer = null;
      refreshSessionsAndDraw();
    }, 350);
  };
  if (typeof window !== "undefined") {
    window.addEventListener("fleet-sse", onSSE);
    const cleanup = () => {
      window.removeEventListener("fleet-sse", onSSE);
      if (sseTimer) {
        clearTimeout(sseTimer);
        sseTimer = null;
      }
    };
    if (ctx && ctx.signal) {
      ctx.signal.addEventListener("abort", cleanup, { once: true });
    }
    state.routeCleanup = cleanup;
  }
}
