import { api, badge, closeModal, el, field, formatDuration, openModal, relTime, section, toast } from "./lib.js";
import { formatFutureRelTime } from "./chat_schedules.js";

export function formatNotifyJobMode(job) {
  const j = job || {};
  const mode = String(j.mode || "event").toLowerCase();
  const sec = Number(j.interval_seconds || 0);
  const cad = sec > 0 ? `Every ${formatDuration(sec)}` : "Scheduled";
  switch (mode) {
    case "schedule":
      return j.always_notify ? `${cad} (summary)` : cad;
    case "hybrid":
      return `Events + ${cad}`;
    default:
      return "Events";
  }
}

export function formatNotifyJobLifetime(job, nowMs = Date.now()) {
  const j = job || {};
  if (j.status && j.status !== "active") {
    return j.status === "completed" ? "Completed" : "Expired";
  }
  if (j.indefinite) {
    return "Indefinite";
  }
  if (j.expires_at) {
    const expMs = Date.parse(j.expires_at);
    if (!Number.isNaN(expMs)) {
      const remSec = Math.floor((expMs - nowMs) / 1000);
      if (remSec <= 0) {
        return "Expired";
      }
      return `Expires in ${formatDuration(remSec)}`;
    }
  }
  if (j.auto_expire !== false) {
    return "Auto-retires when done";
  }
  return "Active";
}

export function partitionNotifyJobs(jobs) {
  const active = [];
  const retired = [];
  for (const j of Array.isArray(jobs) ? jobs : []) {
    if (!j) {
      continue;
    }
    if (String(j.status || "active").toLowerCase() === "active") {
      active.push(j);
    } else {
      retired.push(j);
    }
  }
  return { active, retired };
}

export function openCreateNotifyJobModal(onCreated) {
  const titleIn = el("input", { type: "text", placeholder: "e.g. Slack deployment failures" });
  const descIn = el("textarea", {
    rows: "3",
    placeholder: "Describe what Jev/assistant should notify you about...",
  });
  const modeSel = el(
    "select",
    null,
    el("option", { value: "event", text: "Event-driven (Jev evaluates inbound events)" }),
    el("option", { value: "schedule", text: "Scheduled check / summary" }),
    el("option", { value: "hybrid", text: "Hybrid (inbound events + periodic check)" }),
  );
  const routingActionSel = el(
    "select",
    null,
    el("option", { value: "notify", text: "Notify (wake + Discord #pings)" }),
    el("option", { value: "wake", text: "Wake (channel policy only)" }),
    el("option", { value: "attach_context", text: "Attach Context (silent note, 0 LLM)" }),
    el("option", { value: "resolve", text: "Resolve Topic (silent, 0 LLM)" }),
    el("option", { value: "ignore", text: "Ignore (suppress matching event)" }),
  );
  const topicIn = el("input", {
    type: "text",
    placeholder: 'Blank, or "auto" to match open topics',
  });
  const sourcesIn = el("input", {
    type: "text",
    placeholder: "Optional: slack, github, agent, infra (blank = all)",
  });
  const matchQueryIn = el("input", {
    type: "text",
    placeholder: "Optional Tier-0 DSL: e.g. source:github event_type:pull_request",
  });
  const evaluatorSel = el(
    "select",
    null,
    el("option", { value: "", text: "Auto (default triage)" }),
    el("option", { value: "deterministic", text: "Deterministic DSL only (0 tokens)" }),
    el("option", { value: "jev", text: "Jev (fast triage)" }),
    el("option", { value: "haiku", text: "Haiku (summary & escalation)" }),
    el("option", { value: "llm", text: "Full Assistant LLM" }),
  );
  const debounceSecsIn = el("input", {
    type: "number",
    min: "0",
    placeholder: "0 (no debounce)",
  });
  const autoCompleteChk = el("input", { type: "checkbox" });
  const channelIn = el("input", { type: "text", value: "general", placeholder: "general" });
  const intervalMinsIn = el("input", { type: "number", min: "1", value: "30" });
  const alwaysNotifyChk = el("input", { type: "checkbox" });
  const durationHrsIn = el("input", {
    type: "number",
    min: "0.25",
    step: "0.25",
    placeholder: "Blank = auto-retire when irrelevant",
  });
  const indefiniteChk = el("input", { type: "checkbox" });
  const prioritySel = el(
    "select",
    null,
    el("option", { value: "normal", text: "Normal (#pings)" }),
    el("option", { value: "urgent", text: "Urgent (@mention + urgent alert)" }),
  );

  const scheduleOpts = el(
    "div",
    { className: "stack-sm hidden" },
    field("Check Interval (minutes)", intervalMinsIn),
    el(
      "label",
      { className: "check-row" },
      alwaysNotifyChk,
      el("span", { text: "Always send summary on every tick (instead of notify-only-on-match)" }),
    ),
  );
  const syncModeUI = () => {
    const m = modeSel.value;
    scheduleOpts.classList.toggle("hidden", m === "event");
  };
  modeSel.addEventListener("change", syncModeUI);
  indefiniteChk.addEventListener("change", () => {
    durationHrsIn.disabled = indefiniteChk.checked;
    if (indefiniteChk.checked) {
      durationHrsIn.value = "";
    }
  });

  const saveBtn = el("button", {
    type: "button",
    className: "btn btn-primary",
    text: "Create Notify Job",
    onclick: async () => {
      const title = titleIn.value.trim();
      const description = descIn.value.trim();
      if (!title || !description) {
        toast("Title and criteria description are required", "error");
        return;
      }
      const mode = modeSel.value;
      const routingAction = routingActionSel.value || "notify";
      const topicId = topicIn.value.trim();
      const sources = sourcesIn.value
        .split(",")
        .map((s) => s.trim().toLowerCase())
        .filter(Boolean);
      const durHrs = Number.parseFloat(durationHrsIn.value || "0");
      const payload = {
        title,
        description,
        mode,
        routing_action: routingAction,
        sources,
        channel_id: channelIn.value.trim() || "general",
        priority: prioritySel.value || "normal",
        indefinite: indefiniteChk.checked,
      };
      if (topicId) {
        payload.topic_id = topicId;
      }
      const matchQuery = matchQueryIn.value.trim();
      if (matchQuery) {
        payload.match_query = matchQuery;
      }
      if (evaluatorSel.value) {
        payload.evaluator = evaluatorSel.value;
      }
      const debounceSecs = Number.parseInt(debounceSecsIn.value || "0", 10) || 0;
      if (debounceSecs > 0) {
        payload.debounce_seconds = debounceSecs;
      }
      if (autoCompleteChk.checked) {
        payload.auto_complete = true;
      }
      if (mode !== "event") {
        payload.interval_minutes = Math.max(1, Number.parseFloat(intervalMinsIn.value || "30") || 30);
        payload.always_notify = alwaysNotifyChk.checked;
      }
      if (!indefiniteChk.checked && durHrs > 0) {
        payload.duration_hours = durHrs;
      }
      saveBtn.disabled = true;
      try {
        await api("POST", "/v1/assistant/notify-jobs", payload);
        toast(`Created notify job "${title}"`, "ok");
        closeModal();
        if (onCreated) {
          await onCreated();
        }
      } catch (err) {
        toast((err && err.message) || "Failed to create notify job", "error");
      } finally {
        saveBtn.disabled = false;
      }
    },
  });

  const form = el(
    "div",
    { className: "stack" },
    el(
      "div",
      { className: "grid-2" },
      field("Job Title", titleIn),
      field("Target Channel", channelIn),
    ),
    field("Notification Criteria / Instructions", descIn),
    el(
      "div",
      { className: "grid-2" },
      field("Mode", modeSel),
      field("Routing Action", routingActionSel),
    ),
    el(
      "div",
      { className: "grid-2" },
      field("Sources (comma-separated, optional)", sourcesIn),
      field("Topic (optional)", topicIn),
    ),
    el(
      "div",
      { className: "grid-2" },
      field("Tier-0 Query DSL (optional)", matchQueryIn),
      field("Evaluator", evaluatorSel),
    ),
    scheduleOpts,
    el(
      "div",
      { className: "grid-2" },
      field("Debounce Window (seconds, optional)", debounceSecsIn),
      field("Duration Limit (hours, optional)", durationHrsIn),
    ),
    field("Priority", prioritySel),
    el(
      "label",
      { className: "check-row" },
      autoCompleteChk,
      el("span", { text: "Auto-complete rule after first matching trigger (one-shot watch)" }),
    ),
    el(
      "label",
      { className: "check-row" },
      indefiniteChk,
      el("span", { text: "Keep active indefinitely (no time expiry or relevance auto-retirement)" }),
    ),
    el(
      "div",
      { className: "actions-row" },
      el("button", { type: "button", className: "btn", text: "Cancel", onclick: closeModal }),
      saveBtn,
    ),
  );

  openModal("Add Notification Job", form);
}

function renderActiveNotifyJobCard(job, onChanged) {
  const busy = { v: false };
  const removeBtn = el("button", {
    type: "button",
    className: "btn btn-sm btn-danger",
    text: "Remove",
    onclick: async () => {
      if (busy.v) {
        return;
      }
      busy.v = true;
      removeBtn.disabled = true;
      try {
        await api("DELETE", `/v1/assistant/notify-jobs/${encodeURIComponent(job.id)}`);
        toast(`Removed "${job.title}"`, "ok");
        await onChanged();
      } catch (err) {
        toast((err && err.message) || "Failed to remove notify job", "error");
        busy.v = false;
        removeBtn.disabled = false;
      }
    },
  });

  const sourceBadges = (Array.isArray(job.sources) ? job.sources : []).map((s) => badge(s, "neutral"));
  const routingAct = String(job.routing_action || "notify").toLowerCase();
  const routingLabelMap = {
    wake: "Wake",
    attach_context: "Context",
    resolve: "Resolve",
    ignore: "Ignore",
  };
  const routingBadge = routingLabelMap[routingAct] ? badge(routingLabelMap[routingAct], "neutral") : null;
  const evaluatorBadge = job.evaluator ? badge(job.evaluator, "neutral") : null;
  const autoCompleteBadge = job.auto_complete ? badge("Auto-complete", "info") : null;
  const autoTopicBadge = String(job.topic_id || "").toLowerCase() === "auto" ? badge("Auto-topic", "neutral") : null;
  const metaParts = [
    `#${job.channel_id || "general"}`,
    `Triggered ${job.trigger_count || 0}x`,
    Number(job.debounce_seconds || 0) > 0 ? `Debounce ${job.debounce_seconds}s` : "",
    job.match_query ? `Query: ${job.match_query}` : "",
    job.last_matched_at ? `Last ping ${relTime(job.last_matched_at)}` : "",
    job.next_check_at ? `Next check ${formatFutureRelTime(job.next_check_at)}` : "",
  ].filter(Boolean);

  return el(
    "article",
    { className: "card inbox-card" },
    el(
      "div",
      { className: "inbox-card-top" },
      el(
        "div",
        { className: "inbox-card-title-row" },
        badge(formatNotifyJobMode(job), "info"),
        routingBadge,
        evaluatorBadge,
        autoCompleteBadge,
        autoTopicBadge,
        job.priority === "urgent" ? badge("Urgent", "danger") : null,
        ...sourceBadges,
        el("strong", { text: job.title }),
      ),
      el("span", { className: "inbox-meta", text: formatNotifyJobLifetime(job) }),
    ),
    el("div", { className: "inbox-excerpt", text: job.description }),
    el("div", { className: "inbox-meta", text: metaParts.join(" · ") }),
    el("div", { className: "inbox-actions" }, removeBtn),
  );
}

function renderRetiredNotifyJobCard(job, onChanged) {
  const dismissBtn = el("button", {
    type: "button",
    className: "btn btn-sm",
    text: "Dismiss",
    onclick: async () => {
      dismissBtn.disabled = true;
      try {
        await api("DELETE", `/v1/assistant/notify-jobs/${encodeURIComponent(job.id)}`);
        await onChanged();
      } catch (err) {
        toast((err && err.message) || "Failed to dismiss retired job", "error");
        dismissBtn.disabled = false;
      }
    },
  });

  return el(
    "article",
    { className: "card inbox-card" },
    el(
      "div",
      { className: "inbox-card-top" },
      el(
        "div",
        { className: "inbox-card-title-row" },
        badge(job.status === "completed" ? "Completed" : "Expired", "neutral"),
        el("strong", { text: job.title }),
      ),
      el("span", { className: "inbox-meta", text: relTime(job.updated_at) }),
    ),
    job.status_reason ? el("div", { className: "inbox-excerpt", text: job.status_reason }) : null,
    el("div", { className: "inbox-actions" }, dismissBtn),
  );
}

export function renderNotifyJobsSection(activeJobs, retiredJobs, onChanged) {
  const active = Array.isArray(activeJobs) ? activeJobs : [];
  const retired = Array.isArray(retiredJobs) ? retiredJobs : [];

  const headerRow = el(
    "div",
    { className: "notify-job-banner card" },
    el(
      "div",
      { className: "notify-job-banner-text" },
      el("strong", { text: "Sacred Notifications (Opt-in by default)" }),
      el("div", {
        className: "small muted",
        text: "Jev evaluates inbound events and scheduled checks against these requests. Jobs auto-retire on time limits or when work completes.",
      }),
    ),
    el("button", {
      type: "button",
      className: "btn btn-sm btn-primary",
      text: "+ Add Notify Job",
      onclick: () => openCreateNotifyJobModal(onChanged),
    }),
  );

  const children = [headerRow];
  if (active.length === 0) {
    children.push(
      el("div", {
        className: "card empty-state",
        text: "No active notification jobs. Ask your assistant in chat or click + Add Notify Job.",
      }),
    );
  } else {
    children.push(el("div", { className: "inbox-list" }, ...active.map((j) => renderActiveNotifyJobCard(j, onChanged))));
  }

  if (retired.length > 0) {
    children.push(
      el(
        "details",
        { className: "details-box mt-2" },
        el("summary", { text: `Recently Auto-Retired (${retired.length})` }),
        el("div", { className: "inbox-list mt-2" }, ...retired.map((j) => renderRetiredNotifyJobCard(j, onChanged))),
      ),
    );
  }

  return section(`Notification Jobs (${active.length})`, { className: "inbox-section" }, ...children);
}
