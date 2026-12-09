import {
  api,
  badge,
  clear,
  closeModal,
  confirmDialog,
  el,
  field,
  formatDuration,
  openModal,
  relTime,
  toast,
} from "./lib.js";

const DAY_NAMES_PLURAL = ["Sundays", "Mondays", "Tuesdays", "Wednesdays", "Thursdays", "Fridays", "Saturdays"];
const DAY_NAMES_SHORT = ["Sun", "Mon", "Tue", "Wed", "Thu", "Fri", "Sat"];

function defaultLocalTZAbbr() {
  try {
    const parts = new Intl.DateTimeFormat(undefined, { timeZoneName: "short" }).formatToParts(new Date());
    const tzPart = parts.find((p) => p.type === "timeZoneName");
    return tzPart ? tzPart.value : "";
  } catch {
    return "";
  }
}

function formatTime12(hour, minute) {
  const h = Number(hour);
  const m = Number(minute);
  const ampm = h >= 12 ? "PM" : "AM";
  const h12 = h % 12 === 0 ? 12 : h % 12;
  return `${h12}:${String(m).padStart(2, "0")} ${ampm}`;
}

function parseCronDOWList(dowRaw) {
  const raw = String(dowRaw || "").trim();
  if (!raw || raw === "*") {
    return null;
  }
  const set = new Set();
  for (const part of raw.split(",")) {
    const p = part.trim();
    if (!p) {
      return null;
    }
    if (/^\d+$/.test(p)) {
      let n = Number.parseInt(p, 10);
      if (n < 0 || n > 7) {
        return null;
      }
      if (n === 7) {
        n = 0;
      }
      set.add(n);
      continue;
    }
    const rangeMatch = /^(\d+)-(\d+)$/.exec(p);
    if (!rangeMatch) {
      return null;
    }
    const lo = Number.parseInt(rangeMatch[1], 10);
    const hi = Number.parseInt(rangeMatch[2], 10);
    if (lo < 0 || hi > 7 || lo > hi) {
      return null;
    }
    for (let v = lo; v <= hi; v += 1) {
      set.add(v === 7 ? 0 : v);
    }
  }
  return Array.from(set).sort((a, b) => a - b);
}

/**
 * Convert a 5-field cron expression into a concise human-readable schedule label.
 */
export function describeCronExpr(cronExpr, tzAbbr = "", localTzAbbr = defaultLocalTZAbbr()) {
  const raw = String(cronExpr || "").trim();
  if (!raw) {
    return "Cron";
  }
  const parts = raw.split(/\s+/);
  if (parts.length !== 5) {
    return `Cron: ${raw}`;
  }
  const [minStr, hrStr, domStr, monStr, dowStr] = parts;
  let base = "";

  const minStep = /^\*\/(\d+)$/.exec(minStr);
  const hrStep = /^\*\/(\d+)$/.exec(hrStr);

  if (minStep && hrStr === "*" && domStr === "*" && monStr === "*" && dowStr === "*") {
    const step = Number.parseInt(minStep[1], 10);
    if (step > 0) {
      base = `Every ${step}m`;
    }
  } else if (minStr === "0" && hrStep && domStr === "*" && monStr === "*" && dowStr === "*") {
    const step = Number.parseInt(hrStep[1], 10);
    if (step > 0) {
      base = `Every ${step}h`;
    }
  } else if (/^\d+$/.test(minStr) && hrStr === "*" && domStr === "*" && monStr === "*" && dowStr === "*") {
    const m = Number.parseInt(minStr, 10);
    if (m >= 0 && m <= 59) {
      base = `Hourly at :${String(m).padStart(2, "0")}`;
    }
  } else if (/^\d+$/.test(minStr) && /^\d+$/.test(hrStr) && monStr === "*") {
    const m = Number.parseInt(minStr, 10);
    const h = Number.parseInt(hrStr, 10);
    if (m >= 0 && m <= 59 && h >= 0 && h <= 23) {
      const timeStr = formatTime12(h, m);
      if (domStr === "*") {
        if (dowStr === "*") {
          base = `Daily at ${timeStr}`;
        } else {
          const days = parseCronDOWList(dowStr);
          if (days && days.length === 5 && days.join(",") === "1,2,3,4,5") {
            base = `Weekdays at ${timeStr}`;
          } else if (days && days.length === 2 && days.join(",") === "0,6") {
            base = `Weekends at ${timeStr}`;
          } else if (days && days.length === 1) {
            base = `${DAY_NAMES_PLURAL[days[0]]} at ${timeStr}`;
          } else if (days && days.length > 1) {
            base = `${days.map((d) => DAY_NAMES_SHORT[d]).join(", ")} at ${timeStr}`;
          }
        }
      } else if (/^\d+$/.test(domStr) && dowStr === "*") {
        const dom = Number.parseInt(domStr, 10);
        if (dom >= 1 && dom <= 31) {
          base = `Monthly on day ${dom} at ${timeStr}`;
        }
      }
    }
  }

  if (!base) {
    return `Cron: ${raw}`;
  }
  const tz = String(tzAbbr || "").trim();
  const localTz = String(localTzAbbr || "").trim();
  if (tz && (!localTz || tz !== localTz) && !base.startsWith("Every ") && !base.startsWith("Hourly")) {
    return `${base} (${tz})`;
  }
  return base;
}

/**
 * Format a future ISO timestamp as a concise relative countdown ("in 2d 23h", "in 14m", "due now").
 */
export function formatFutureRelTime(isoStr, nowMs = Date.now()) {
  if (!isoStr) {
    return "";
  }
  const ms = Date.parse(isoStr);
  if (Number.isNaN(ms)) {
    return String(isoStr);
  }
  const diffSec = Math.floor((ms - nowMs) / 1000);
  if (diffSec <= 0) {
    return "due now";
  }
  if (diffSec < 60) {
    return "in <1m";
  }
  const totalMins = Math.floor(diffSec / 60);
  if (totalMins < 60) {
    return `in ${totalMins}m`;
  }
  const totalHours = Math.floor(totalMins / 60);
  const remMins = totalMins % 60;
  if (totalHours < 24) {
    return remMins > 0 ? `in ${totalHours}h ${remMins}m` : `in ${totalHours}h`;
  }
  const days = Math.floor(totalHours / 24);
  const remHours = totalHours % 24;
  return remHours > 0 ? `in ${days}d ${remHours}h` : `in ${days}d`;
}

function localDayStartMs(ms) {
  const d = new Date(ms);
  return new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime();
}

function formatLocalTimeOnly(d) {
  try {
    return d.toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });
  } catch {
    return formatTime12(d.getHours(), d.getMinutes());
  }
}

function formatLocalDayPrefix(d) {
  try {
    return d.toLocaleDateString(undefined, { weekday: "short", month: "short", day: "numeric" });
  } catch {
    return `${DAY_NAMES_SHORT[d.getDay()]}, ${d.getMonth() + 1}/${d.getDate()}`;
  }
}

/**
 * Format an upcoming timestamp in local time plus a relative countdown.
 */
export function formatNextRun(isoStr, nowMs = Date.now()) {
  if (!isoStr) {
    return { primary: "—", countdown: "", overdue: false, exact: "" };
  }
  const ms = Date.parse(isoStr);
  if (Number.isNaN(ms)) {
    return { primary: String(isoStr), countdown: "", overdue: false, exact: String(isoStr) };
  }
  const d = new Date(ms);
  const dayDiff = Math.round((localDayStartMs(ms) - localDayStartMs(nowMs)) / 86400000);
  const timePart = formatLocalTimeOnly(d);
  let primary = "";
  if (dayDiff === 0) {
    primary = `Today at ${timePart}`;
  } else if (dayDiff === 1) {
    primary = `Tomorrow at ${timePart}`;
  } else {
    primary = `${formatLocalDayPrefix(d)} at ${timePart}`;
  }
  let exact = "";
  try {
    exact = d.toLocaleString();
  } catch {
    exact = d.toISOString();
  }
  const diffSec = Math.floor((ms - nowMs) / 1000);
  return {
    primary,
    countdown: formatFutureRelTime(isoStr, nowMs),
    overdue: diffSec <= 0,
    exact,
  };
}

/**
 * Build a 5-field cron expression from UI preset options.
 */
export function buildCronFromPreset({
  frequency = "daily",
  timeHHMM = "09:00",
  weekdays = [1],
  customCron = "",
} = {}) {
  const freq = String(frequency || "daily").toLowerCase();
  if (freq === "custom") {
    return String(customCron || "").trim();
  }
  const timeParts = String(timeHHMM || "09:00").trim().split(":");
  let hr = Number.parseInt(timeParts[0], 10);
  let min = Number.parseInt(timeParts[1] || "0", 10);
  if (!Number.isInteger(hr) || hr < 0 || hr > 23) {
    hr = 9;
  }
  if (!Number.isInteger(min) || min < 0 || min > 59) {
    min = 0;
  }
  if (freq === "weekdays") {
    return `${min} ${hr} * * 1-5`;
  }
  if (freq === "weekly") {
    const cleanDays = Array.from(
      new Set(
        (Array.isArray(weekdays) ? weekdays : [])
          .map((d) => Number.parseInt(String(d), 10))
          .filter((d) => Number.isInteger(d) && d >= 0 && d <= 6),
      ),
    ).sort((a, b) => a - b);
    const dow = cleanDays.length > 0 ? cleanDays.join(",") : "1";
    return `${min} ${hr} * * ${dow}`;
  }
  return `${min} ${hr} * * *`;
}

function parseCronToPreset(cronExpr) {
  const raw = String(cronExpr || "").trim();
  const parts = raw.split(/\s+/);
  if (parts.length !== 5) {
    return { frequency: "custom", timeHHMM: "09:00", weekdays: [5], customCron: raw };
  }
  const [minStr, hrStr, domStr, monStr, dowStr] = parts;
  if (!/^\d+$/.test(minStr) || !/^\d+$/.test(hrStr) || domStr !== "*" || monStr !== "*") {
    return { frequency: "custom", timeHHMM: "09:00", weekdays: [5], customCron: raw };
  }
  const h = Number.parseInt(hrStr, 10);
  const m = Number.parseInt(minStr, 10);
  if (h < 0 || h > 23 || m < 0 || m > 59) {
    return { frequency: "custom", timeHHMM: "09:00", weekdays: [5], customCron: raw };
  }
  const timeHHMM = `${String(h).padStart(2, "0")}:${String(m).padStart(2, "0")}`;
  if (dowStr === "*") {
    return { frequency: "daily", timeHHMM, weekdays: [5], customCron: raw };
  }
  if (dowStr === "1-5") {
    return { frequency: "weekdays", timeHHMM, weekdays: [1, 2, 3, 4, 5], customCron: raw };
  }
  const days = parseCronDOWList(dowStr);
  if (days && days.length > 0) {
    return { frequency: "weekly", timeHHMM, weekdays: days, customCron: raw };
  }
  return { frequency: "custom", timeHHMM: "09:00", weekdays: [5], customCron: raw };
}

function formatNotifyScheduleCadence(job) {
  const mode = String(job.mode || "schedule").toLowerCase();
  const sec = Number(job.interval_seconds || 0);
  const cad = sec > 0 ? `Every ${formatDuration(sec)}` : "Scheduled";
  if (mode === "hybrid") {
    return `Events + ${cad}`;
  }
  return job.always_notify ? `${cad} (summary)` : cad;
}

/**
 * Normalize /v1/assistant/schedules payload into sorted active and inactive job lists.
 */
export function normalizeScheduleItems(payload) {
  const src = payload && typeof payload === "object" ? payload : {};
  const serverTZAbbr = String(src.server_tz_abbr || "").trim();
  const active = [];
  const inactive = [];

  for (const t of Array.isArray(src.timers) ? src.timers : []) {
    if (!t) {
      continue;
    }
    const subkind = String(t.schedule_kind || "interval").toLowerCase();
    let cadence = "Scheduled";
    if (subkind === "cron") {
      cadence = describeCronExpr(t.cron_expr, serverTZAbbr);
    } else if (subkind === "once") {
      cadence = "One-shot";
    } else if (Number(t.interval_seconds || 0) > 0) {
      cadence = `Every ${formatDuration(t.interval_seconds)}`;
    }
    const item = {
      kind: "timer",
      subkind,
      id: t.id,
      title: t.name || t.id,
      description: t.prompt || "",
      channel_id: t.channel_id || "general",
      topic_id: t.topic_id || "",
      topic_slug: t.topic_slug || "",
      topic_title: t.topic_title || "",
      enabled: Boolean(t.enabled),
      next_run_at: t.next_run_at || "",
      last_run_at: t.last_run_at || "",
      updated_at: t.updated_at || t.created_at || "",
      run_count: Number(t.run_count || 0),
      max_runs: Number(t.max_runs || 0),
      expires_at: t.expires_at || "",
      model: t.model || "",
      cron_expr: t.cron_expr || "",
      interval_seconds: Number(t.interval_seconds || 0),
      fire_at: t.fire_at || "",
      cadence,
      raw: t,
    };
    if (item.enabled) {
      active.push(item);
    } else {
      inactive.push(item);
    }
  }

  for (const j of Array.isArray(src.notify_jobs) ? src.notify_jobs : []) {
    if (!j) {
      continue;
    }
    const status = String(j.status || "active").toLowerCase();
    const isActive = status === "active";
    const item = {
      kind: "notify_job",
      subkind: String(j.mode || "schedule").toLowerCase(),
      id: j.id,
      title: j.title || j.id,
      description: j.description || "",
      channel_id: j.channel_id || "general",
      topic_id: j.topic_id || "",
      topic_slug: "",
      topic_title: "",
      enabled: isActive,
      status,
      next_run_at: j.next_check_at || "",
      last_run_at: j.last_checked_at || j.last_matched_at || "",
      updated_at: j.updated_at || j.created_at || "",
      run_count: Number(j.trigger_count || 0),
      max_runs: 0,
      expires_at: j.expires_at || "",
      model: "",
      cron_expr: "",
      interval_seconds: Number(j.interval_seconds || 0),
      priority: j.priority || "normal",
      always_notify: Boolean(j.always_notify),
      indefinite: Boolean(j.indefinite),
      match_query: j.match_query || "",
      evaluator: j.evaluator || "",
      debounce_seconds: Number(j.debounce_seconds || 0),
      auto_complete: Boolean(j.auto_complete),
      cadence: formatNotifyScheduleCadence(j),
      raw: j,
    };
    if (isActive) {
      active.push(item);
    } else {
      inactive.push(item);
    }
  }

  for (const j of Array.isArray(src.event_rules) ? src.event_rules : []) {
    if (!j) {
      continue;
    }
    const status = String(j.status || "active").toLowerCase();
    const isActive = status === "active";
    const cadenceParts = ["Event rule"];
    if (j.evaluator) {
      cadenceParts.push(j.evaluator);
    }
    if (Number(j.debounce_seconds || 0) > 0) {
      cadenceParts.push(`debounce ${j.debounce_seconds}s`);
    }
    const item = {
      kind: "event_rule",
      subkind: String(j.evaluator || j.routing_action || "event").toLowerCase(),
      id: j.id,
      title: j.title || j.id,
      description: j.description || "",
      channel_id: j.channel_id || "general",
      topic_id: j.topic_id || "",
      topic_slug: "",
      topic_title: "",
      enabled: isActive,
      status,
      next_run_at: "",
      last_run_at: j.last_matched_at || "",
      updated_at: j.updated_at || j.created_at || "",
      run_count: Number(j.trigger_count || 0),
      max_runs: j.auto_complete ? 1 : 0,
      expires_at: j.expires_at || "",
      model: "",
      cron_expr: "",
      interval_seconds: 0,
      priority: j.priority || "normal",
      match_query: j.match_query || "",
      evaluator: j.evaluator || "",
      debounce_seconds: Number(j.debounce_seconds || 0),
      auto_complete: Boolean(j.auto_complete),
      cadence: cadenceParts.join(" · "),
      raw: j,
    };
    if (isActive) {
      active.push(item);
    } else {
      inactive.push(item);
    }
  }

  for (const w of Array.isArray(src.watches) ? src.watches : []) {
    if (!w) {
      continue;
    }
    const evList = Array.isArray(w.events) && w.events.length > 0 ? w.events.join(", ") : "waiting, idle, closed";
    const targetLabel = w.target_name || w.target_session || w.target_device || w.id;
    active.push({
      kind: "watch",
      subkind: w.once ? "once" : "watch",
      id: w.id,
      title: `Watch: ${targetLabel}`,
      description: `Events: ${evList}${w.target_session ? ` (session ${w.target_session})` : ""}`,
      channel_id: w.channel_id || "general",
      topic_id: w.topic_id || "",
      topic_slug: "",
      topic_title: "",
      enabled: true,
      status: "active",
      next_run_at: "",
      last_run_at: w.updated_at || w.created_at || "",
      updated_at: w.updated_at || w.created_at || "",
      run_count: 0,
      max_runs: w.once ? 1 : 0,
      expires_at: "",
      model: "",
      cron_expr: "",
      interval_seconds: 0,
      cadence: w.once ? "One-shot session watch" : "Continuous session watch",
      raw: w,
    });
  }

  for (const b of Array.isArray(src.builtin) ? src.builtin : []) {
    if (!b) {
      continue;
    }
    const isActive = b.enabled !== false;
    const item = {
      kind: "builtin",
      subkind: String(b.kind || "builtin").toLowerCase(),
      id: b.id,
      title: b.name || b.id,
      description: b.description || "",
      channel_id: b.channel_id || "general",
      topic_id: "",
      topic_slug: "",
      topic_title: "",
      enabled: isActive,
      next_run_at: b.next_run_at || "",
      last_run_at: b.last_run_at || "",
      updated_at: "",
      run_count: 0,
      max_runs: 0,
      expires_at: "",
      model: "",
      cron_expr: "",
      interval_seconds: Number(b.interval_seconds || 0),
      timezone: b.timezone || "",
      settings_tab: b.settings_tab || "general",
      cadence: b.schedule_label || "Built-in",
      raw: b,
    };
    if (isActive) {
      active.push(item);
    } else {
      inactive.push(item);
    }
  }

  active.sort((a, b) => {
    const aMs = a.next_run_at ? Date.parse(a.next_run_at) : NaN;
    const bMs = b.next_run_at ? Date.parse(b.next_run_at) : NaN;
    const aValid = Number.isFinite(aMs);
    const bValid = Number.isFinite(bMs);
    if (aValid && bValid && aMs !== bMs) {
      return aMs - bMs;
    }
    if (aValid !== bValid) {
      return aValid ? -1 : 1;
    }
    return String(a.title || "").localeCompare(String(b.title || ""));
  });

  inactive.sort((a, b) => {
    const tA = String(a.updated_at || a.last_run_at || "");
    const tB = String(b.updated_at || b.last_run_at || "");
    if (tA !== tB) {
      return tB.localeCompare(tA);
    }
    return String(a.title || "").localeCompare(String(b.title || ""));
  });

  return { active, inactive };
}

/**
 * Filter normalized schedule items by category chip ("all" | "timer" | "notify_job" | "builtin") and query string.
 */
export function filterScheduleItems(items, { kindFilter = "all", query = "" } = {}) {
  const list = Array.isArray(items) ? items : [];
  const k = String(kindFilter || "all").toLowerCase();
  const q = String(query || "").trim().toLowerCase();
  return list.filter((item) => {
    if (!item) {
      return false;
    }
    if (k !== "all" && item.kind !== k) {
      return false;
    }
    if (!q) {
      return true;
    }
    return [
      item.title,
      item.description,
      item.channel_id,
      item.topic_slug,
      item.topic_title,
      item.cadence,
      item.cron_expr,
      item.match_query,
      item.evaluator,
    ].some((v) => String(v || "").toLowerCase().includes(q));
  });
}

/**
 * Format a short composer prefill string referencing a scheduled job for "Ask in Chat".
 */
export function formatAskAboutJobPrompt(item) {
  const it = item || {};
  const parts = [`schedule=${it.cadence || "scheduled"}`];
  if (it.cron_expr) {
    parts.push(`cron="${it.cron_expr}"`);
  }
  parts.push(`channel=#${it.channel_id || "general"}`);
  if (it.next_run_at) {
    const nextInfo = formatNextRun(it.next_run_at);
    if (nextInfo.primary && nextInfo.primary !== "—") {
      parts.push(`next=${nextInfo.primary}`);
    }
  }
  return `Regarding scheduled job "${it.title || it.id}" (id=${it.id}, ${parts.join(", ")}): `;
}

function toDatetimeLocalValue(isoStr) {
  if (!isoStr) {
    return "";
  }
  const ms = Date.parse(isoStr);
  if (Number.isNaN(ms)) {
    return "";
  }
  const d = new Date(ms);
  const pad = (n) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/**
 * Open a modal to create a new timer or edit an existing timer.
 */
export function openTimerModal({ timer = null, defaultChannel = "general", onSaved = null } = {}) {
  const isEdit = Boolean(timer && timer.id);
  const initKind = isEdit ? String(timer.schedule_kind || "cron").toLowerCase() : "cron";
  const cronPreset = isEdit && initKind === "cron" ? parseCronToPreset(timer.cron_expr) : { frequency: "weekly", timeHHMM: "16:00", weekdays: [5], customCron: "0 16 * * 5" };

  const nameIn = el("input", {
    type: "text",
    value: isEdit ? timer.name || "" : "",
    placeholder: "e.g. weekly-brag",
  });
  const channelIn = el("input", {
    type: "text",
    value: isEdit ? timer.channel_id || "general" : defaultChannel || "general",
    placeholder: "general",
    disabled: Boolean(isEdit && timer.topic_id),
  });
  const kindSel = el(
    "select",
    null,
    el("option", { value: "cron", text: "Recurring (Cron)" }),
    el("option", { value: "interval", text: "Interval" }),
    el("option", { value: "once", text: "One-shot" }),
  );
  kindSel.value = initKind;

  // Cron controls
  const freqSel = el(
    "select",
    null,
    el("option", { value: "daily", text: "Daily" }),
    el("option", { value: "weekdays", text: "Weekdays (Mon–Fri)" }),
    el("option", { value: "weekly", text: "Weekly (pick days)" }),
    el("option", { value: "custom", text: "Custom cron expression" }),
  );
  freqSel.value = cronPreset.frequency;

  const timeIn = el("input", { type: "time", value: cronPreset.timeHHMM || "09:00" });
  const selectedDays = new Set(Array.isArray(cronPreset.weekdays) ? cronPreset.weekdays : [5]);
  const customCronIn = el("input", {
    type: "text",
    className: "mono",
    value: cronPreset.customCron || "0 16 * * 5",
    placeholder: "min hour dom mon dow (e.g. 0 16 * * 5)",
  });
  const cronPreviewEl = el("div", { className: "small muted" });

  const dayBtns = DAY_NAMES_SHORT.map((lbl, idx) => {
    const btn = el("button", {
      type: "button",
      className: `weekday-chip${selectedDays.has(idx) ? " active" : ""}`,
      text: lbl,
      "aria-pressed": selectedDays.has(idx) ? "true" : "false",
      onclick: () => {
        if (selectedDays.has(idx)) {
          if (selectedDays.size > 1) {
            selectedDays.delete(idx);
          }
        } else {
          selectedDays.add(idx);
        }
        btn.classList.toggle("active", selectedDays.has(idx));
        btn.setAttribute("aria-pressed", selectedDays.has(idx) ? "true" : "false");
        syncCronPreview();
      },
    });
    return btn;
  });
  const weekdayPicker = el("div", { className: "weekday-picker" }, ...dayBtns);
  const timeWrap = field("Time (server local)", timeIn);
  const weekdayWrap = field("Days of week", weekdayPicker);
  const customWrap = field("5-field Cron Expression", customCronIn);

  const currentCronValue = () =>
    buildCronFromPreset({
      frequency: freqSel.value,
      timeHHMM: timeIn.value,
      weekdays: Array.from(selectedDays),
      customCron: customCronIn.value,
    });

  const syncCronPreview = () => {
    const f = freqSel.value;
    timeWrap.classList.toggle("hidden", f === "custom");
    weekdayWrap.classList.toggle("hidden", f !== "weekly");
    customWrap.classList.toggle("hidden", f !== "custom");
    const expr = currentCronValue();
    cronPreviewEl.textContent = expr ? `Schedule: ${describeCronExpr(expr)} (${expr})` : "Enter a 5-field cron expression.";
  };
  freqSel.addEventListener("change", syncCronPreview);
  timeIn.addEventListener("input", syncCronPreview);
  customCronIn.addEventListener("input", syncCronPreview);

  const cronSection = el(
    "div",
    { className: "stack-sm" },
    el("div", { className: "grid-2" }, field("Frequency", freqSel), timeWrap),
    weekdayWrap,
    customWrap,
    cronPreviewEl,
  );

  // Interval controls
  const initSec = isEdit ? Number(timer.interval_seconds || 1800) : 1800;
  const initUseHours = initSec >= 3600 && initSec % 3600 === 0;
  const intervalValIn = el("input", {
    type: "number",
    min: "1",
    value: String(initUseHours ? Math.max(1, Math.round(initSec / 3600)) : Math.max(1, Math.round(initSec / 60))),
  });
  const intervalUnitSel = el(
    "select",
    null,
    el("option", { value: "minutes", text: "Minutes" }),
    el("option", { value: "hours", text: "Hours" }),
  );
  intervalUnitSel.value = initUseHours ? "hours" : "minutes";
  const intervalSection = el(
    "div",
    { className: "grid-2 hidden" },
    field("Repeat Every", intervalValIn),
    field("Unit", intervalUnitSel),
  );

  // One-shot controls
  const fireAtIn = el("input", {
    type: "datetime-local",
    value: isEdit && timer.fire_at ? toDatetimeLocalValue(timer.fire_at) : "",
  });
  const onceSection = el("div", { className: "stack-sm hidden" }, field("Run At (local time)", fireAtIn));

  const syncKindUI = () => {
    const k = kindSel.value;
    cronSection.classList.toggle("hidden", k !== "cron");
    intervalSection.classList.toggle("hidden", k !== "interval");
    onceSection.classList.toggle("hidden", k !== "once");
    if (k === "cron") {
      syncCronPreview();
    }
  };
  kindSel.addEventListener("change", syncKindUI);
  syncKindUI();

  const promptIn = el("textarea", {
    rows: "4",
    value: isEdit ? timer.prompt || "" : "",
    placeholder: "Instructions for the assistant when this job fires...",
  });
  const modelIn = el("input", {
    type: "text",
    value: isEdit ? timer.model || "" : "",
    placeholder: "Optional model slug (blank = channel default)",
  });
  const maxRunsIn = el("input", {
    type: "number",
    min: "0",
    value: isEdit && timer.max_runs > 0 ? String(timer.max_runs) : "",
    placeholder: "0 or blank = unlimited",
  });
  const expiresIn = el("input", {
    type: "datetime-local",
    value: isEdit && timer.expires_at ? toDatetimeLocalValue(timer.expires_at) : "",
  });

  const advDetails = el(
    "details",
    { className: "schedule-adv-details" },
    el("summary", { className: "small muted", text: "Advanced options (model, max runs, expiry)" }),
    el(
      "div",
      { className: "stack-sm mt-2" },
      el("div", { className: "grid-2" }, field("Model Override", modelIn), field("Max Runs", maxRunsIn)),
      field("Expires At (optional)", expiresIn),
    ),
  );

  const saveBtn = el("button", {
    type: "button",
    className: "btn btn-primary",
    text: isEdit ? "Save Changes" : "Create Timer",
    onclick: async () => {
      const name = nameIn.value.trim();
      const prompt = promptIn.value.trim();
      if (!name || !prompt) {
        toast("Name and prompt are required", "error");
        return;
      }
      const kind = kindSel.value;
      const payload = {
        name,
        prompt,
        channel_id: channelIn.value.trim() || "general",
        schedule_kind: kind,
        model: modelIn.value.trim(),
        max_runs: Number.parseInt(maxRunsIn.value || "0", 10) || 0,
      };
      if (expiresIn.value) {
        const expMs = Date.parse(expiresIn.value);
        if (!Number.isNaN(expMs)) {
          payload.expires_at = new Date(expMs).toISOString();
        }
      } else if (isEdit) {
        payload.expires_at = "";
      }

      if (kind === "cron") {
        const expr = currentCronValue();
        if (!expr || expr.split(/\s+/).length !== 5) {
          toast("Enter a valid 5-field cron expression", "error");
          return;
        }
        payload.cron_expr = expr;
      } else if (kind === "interval") {
        const rawN = Number.parseFloat(intervalValIn.value || "0");
        if (!Number.isFinite(rawN) || rawN <= 0) {
          toast("Interval must be > 0", "error");
          return;
        }
        payload.interval_seconds = Math.max(60, Math.round(rawN * (intervalUnitSel.value === "hours" ? 3600 : 60)));
      } else {
        if (!fireAtIn.value) {
          toast("Run time is required for one-shot timers", "error");
          return;
        }
        const fireMs = Date.parse(fireAtIn.value);
        if (Number.isNaN(fireMs)) {
          toast("Invalid run timestamp", "error");
          return;
        }
        payload.fire_at = new Date(fireMs).toISOString();
      }

      saveBtn.disabled = true;
      try {
        if (isEdit) {
          await api("PATCH", `/v1/assistant/timers/${encodeURIComponent(timer.id)}`, payload);
          toast(`Updated timer "${name}"`, "ok");
        } else {
          await api("POST", "/v1/assistant/timers", payload);
          toast(`Scheduled timer "${name}"`, "ok");
        }
        closeModal();
        if (onSaved) {
          await onSaved();
        }
      } catch (err) {
        toast((err && err.message) || "Failed to save timer", "error");
      } finally {
        saveBtn.disabled = false;
      }
    },
  });

  const form = el(
    "div",
    { className: "stack" },
    el("div", { className: "grid-2" }, field("Job Name", nameIn), field("Target Channel", channelIn)),
    field("Schedule Type", kindSel),
    cronSection,
    intervalSection,
    onceSection,
    field("Task Prompt", promptIn),
    advDetails,
    el(
      "div",
      { className: "actions-row" },
      el("button", { type: "button", className: "btn", text: "Cancel", onclick: closeModal }),
      saveBtn,
    ),
  );

  openModal(isEdit ? `Edit Timer · ${timer.name}` : "New Scheduled Timer", form);
}

const FILTER_CHIPS = [
  { id: "all", label: "All" },
  { id: "timer", label: "Timers" },
  { id: "notify_job", label: "Notify" },
  { id: "event_rule", label: "Rules" },
  { id: "watch", label: "Watches" },
  { id: "builtin", label: "Built-in" },
];

function kindBadgeLabel(item) {
  if (item.kind === "timer") {
    if (item.subkind === "cron") return "Cron";
    if (item.subkind === "once") return "One-shot";
    return "Interval";
  }
  if (item.kind === "notify_job") {
    return item.subkind === "hybrid" ? "Hybrid Notify" : "Notify";
  }
  if (item.kind === "event_rule") {
    return item.evaluator ? `Rule (${item.evaluator})` : "Event Rule";
  }
  if (item.kind === "watch") {
    return item.subkind === "once" ? "Watch (1x)" : "Watch";
  }
  return "Built-in";
}

function scheduleDotClass(item) {
  if (!item.enabled) {
    return "topic-dot topic-dot-archived";
  }
  if (item.kind === "notify_job" && item.priority === "urgent") {
    return "topic-dot topic-dot-needs";
  }
  return "topic-dot topic-dot-open";
}

/**
 * Create the Scheduled Jobs pane embedded inside the unified chat drawer.
 */
export function createSchedulesDrawerPane({
  signal = null,
  activeChannel = "general",
  onNavigate = null,
  onPrefillChat = null,
  onOpenSettings = null,
  onBadgeChange = null,
} = {}) {
  let loadedOnce = false;
  let loading = false;
  let loadSeq = 0;
  let loadError = "";
  let kindFilter = "all";
  let query = "";
  let showInactive = false;
  let scheduleData = { timers: [], notify_jobs: [], event_rules: [], watches: [], builtin: [], counts: { total_active: 0 } };
  let refreshTimer = null;
  let countdownTicker = null;
  let destroyed = false;
  const expandedPrompts = new Set();

  const searchIn = el("input", {
    type: "search",
    className: "topics-search",
    placeholder: "Filter scheduled jobs…",
    "aria-label": "Filter scheduled jobs",
  });
  const chipsRow = el("div", { className: "sessions-filter-chips" });
  const filterWrapEl = el("div", { className: "topics-drawer-filter stack-xs" }, searchIn, chipsRow);
  const bodyEl = el("div", { className: "topics-drawer-body schedules-drawer-body" });
  const rootEl = el("div", { className: "schedules-drawer-pane hidden" }, filterWrapEl, bodyEl);

  const emitBadge = () => {
    if (!onBadgeChange) {
      return;
    }
    const { active } = normalizeScheduleItems(scheduleData);
    onBadgeChange({ count: active.length, data: scheduleData });
  };

  const renderFilterChips = (allActive) => {
    clear(chipsRow);
    const counts = {
      all: allActive.length,
      timer: allActive.filter((i) => i.kind === "timer").length,
      notify_job: allActive.filter((i) => i.kind === "notify_job").length,
      event_rule: allActive.filter((i) => i.kind === "event_rule").length,
      watch: allActive.filter((i) => i.kind === "watch").length,
      builtin: allActive.filter((i) => i.kind === "builtin").length,
    };
    for (const chip of FILTER_CHIPS) {
      const isAct = kindFilter === chip.id;
      const cnt = counts[chip.id] || 0;
      chipsRow.appendChild(
        el("button", {
          type: "button",
          className: `sessions-chip${isAct ? " active" : ""}`,
          text: cnt > 0 ? `${chip.label} (${cnt})` : chip.label,
          onclick: () => {
            kindFilter = chip.id;
            render();
          },
        }),
      );
    }
  };

  const renderJobCard = (item) => {
    const nextInfo = item.enabled ? formatNextRun(item.next_run_at) : { primary: "Paused", countdown: "", overdue: false, exact: "" };
    const isExpanded = expandedPrompts.has(`${item.kind}:${item.id}`);

    const targetLink = item.topic_id
      ? el("button", {
          type: "button",
          className: "schedule-target-link",
          text: `#${item.channel_id} · $${item.topic_slug || item.topic_id}`,
          title: item.topic_title ? `Open topic: ${item.topic_title}` : "Open bound topic",
          onclick: () => {
            if (onNavigate) {
              onNavigate(`#chat/${encodeURIComponent(item.channel_id)}?topic=${encodeURIComponent(item.topic_id)}`);
            }
          },
        })
      : el("button", {
          type: "button",
          className: "schedule-target-link",
          text: `#${item.channel_id}`,
          title: `Open #${item.channel_id}`,
          onclick: () => {
            if (onNavigate) {
              onNavigate(`#chat/${encodeURIComponent(item.channel_id)}`);
            }
          },
        });

    const metaParts = [];
    if (item.run_count > 0) {
      metaParts.push(item.max_runs > 0 ? `Runs ${item.run_count}/${item.max_runs}` : `Ran ${item.run_count}x`);
    } else if (item.max_runs > 0) {
      metaParts.push(`Max ${item.max_runs} runs`);
    }
    if (item.last_run_at) {
      metaParts.push(`Last ${relTime(item.last_run_at)}`);
    }
    if (item.expires_at) {
      metaParts.push(`Expires ${formatFutureRelTime(item.expires_at)}`);
    }
    if (item.model) {
      metaParts.push(String(item.model).split("/").pop());
    }

    const acts = [];
    if (item.kind === "timer") {
      acts.push(
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: item.enabled ? "Pause" : "Resume",
          onclick: async (ev) => {
            const btn = ev.currentTarget;
            btn.disabled = true;
            try {
              await api("PATCH", `/v1/assistant/timers/${encodeURIComponent(item.id)}`, { enabled: !item.enabled });
              toast(item.enabled ? `Paused "${item.title}"` : `Resumed "${item.title}"`, "ok");
              await refresh();
            } catch (err) {
              toast((err && err.message) || "Failed to update timer", "error");
              btn.disabled = false;
            }
          },
        }),
      );
      acts.push(
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Edit",
          onclick: () => openTimerModal({ timer: item.raw, defaultChannel: item.channel_id || activeChannel, onSaved: refresh }),
        }),
      );
    }

    if (onPrefillChat) {
      acts.push(
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Ask",
          title: "Ask about this scheduled job in chat",
          onclick: () => onPrefillChat(formatAskAboutJobPrompt(item)),
        }),
      );
    }

    if ((item.kind === "notify_job" || item.kind === "event_rule") && onNavigate) {
      acts.push(
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Inbox",
          onclick: () => onNavigate("#inbox"),
        }),
      );
    }

    if (item.kind === "builtin" && onOpenSettings) {
      acts.push(
        el("button", {
          type: "button",
          className: "btn btn-sm",
          text: "Configure",
          onclick: () => onOpenSettings(item.settings_tab || "general"),
        }),
      );
    }

    if (item.kind === "timer") {
      acts.push(
        el("button", {
          type: "button",
          className: "btn btn-sm btn-danger",
          text: "Delete",
          onclick: async () => {
            const ok = await confirmDialog("Delete Timer", `Delete scheduled timer "${item.title}"?`, "Delete", true);
            if (!ok) {
              return;
            }
            try {
              await api("DELETE", `/v1/assistant/timers/${encodeURIComponent(item.id)}`);
              toast(`Deleted "${item.title}"`, "ok");
              await refresh();
            } catch (err) {
              toast((err && err.message) || "Failed to delete timer", "error");
            }
          },
        }),
      );
    } else if (item.kind === "notify_job" || item.kind === "event_rule") {
      acts.push(
        el("button", {
          type: "button",
          className: "btn btn-sm btn-danger",
          text: "Remove",
          onclick: async () => {
            const ok = await confirmDialog("Remove Notify Rule", `Remove rule "${item.title}"?`, "Remove", true);
            if (!ok) {
              return;
            }
            try {
              await api("DELETE", `/v1/assistant/notify-jobs/${encodeURIComponent(item.id)}`);
              toast(`Removed "${item.title}"`, "ok");
              await refresh();
            } catch (err) {
              toast((err && err.message) || "Failed to remove rule", "error");
            }
          },
        }),
      );
    }

    const nextRow = (item.kind === "event_rule" || item.kind === "watch")
      ? el(
          "div",
          { className: "schedule-next-row" },
          el("span", { className: "small muted", text: item.enabled ? "Listening" : (item.status === "completed" ? "Completed" : "Inactive") }),
          item.match_query ? el("code", { className: "schedule-cron-chip mono", text: item.match_query }) : null,
        )
      : item.enabled
      ? el(
          "div",
          { className: "schedule-next-row", title: nextInfo.exact || "" },
          el("span", { className: "schedule-next-label small muted", text: "Next:" }),
          el("span", { className: "schedule-next-time", text: nextInfo.primary }),
          nextInfo.countdown
            ? badge(nextInfo.countdown, nextInfo.overdue ? "warn" : "info")
            : null,
        )
      : el(
          "div",
          { className: "schedule-next-row" },
          el("span", { className: "small muted", text: item.status === "expired" ? "Expired" : item.status === "completed" ? "Completed" : "Paused" }),
        );

    const promptBtn = item.description
      ? el("button", {
          type: "button",
          className: `schedule-prompt-preview${isExpanded ? " expanded" : ""}`,
          text: item.description,
          title: isExpanded ? "Click to collapse" : "Click to expand full prompt",
          onclick: () => {
            const key = `${item.kind}:${item.id}`;
            if (expandedPrompts.has(key)) {
              expandedPrompts.delete(key);
            } else {
              expandedPrompts.add(key);
            }
            render();
          },
        })
      : null;

    return el(
      "article",
      { className: `topic-card schedule-card${item.enabled ? "" : " schedule-card-inactive"}` },
      el(
        "div",
        { className: "topic-card-head" },
        el("span", { className: scheduleDotClass(item) }),
        el("span", { className: "topic-card-title", text: item.title, title: item.title }),
        badge(kindBadgeLabel(item), item.kind === "builtin" ? "neutral" : item.enabled ? "info" : "neutral"),
      ),
      nextRow,
      el(
        "div",
        { className: "schedule-cadence-row small" },
        el("span", { className: "schedule-cadence-text", text: item.cadence }),
        item.cron_expr ? el("code", { className: "schedule-cron-chip mono", text: item.cron_expr }) : null,
      ),
      el(
        "div",
        { className: "topic-card-meta small muted schedule-meta-row" },
        targetLink,
        metaParts.length > 0 ? el("span", { text: ` · ${metaParts.join(" · ")}` }) : null,
      ),
      promptBtn,
      acts.length > 0 ? el("div", { className: "actions-row topic-card-actions" }, ...acts) : null,
    );
  };

  const render = () => {
    const { active, inactive } = normalizeScheduleItems(scheduleData);
    renderFilterChips(active);
    clear(bodyEl);

    if (loadError) {
      bodyEl.appendChild(el("div", { className: "alert-banner alert-danger small", text: loadError }));
    }
    if (!loadedOnce && loading) {
      bodyEl.appendChild(el("div", { className: "small muted topic-empty-note", text: "Loading scheduled jobs…" }));
      return;
    }

    if (scheduleData.server_timezone) {
      const tzParts = [scheduleData.server_timezone, scheduleData.server_tz_abbr, scheduleData.server_tz_offset].filter(Boolean);
      bodyEl.appendChild(
        el("div", {
          className: "schedule-tz-note small muted",
          text: `Cron runs on server time (${tzParts.join(" · ")}) · Next runs shown in local time`,
        }),
      );
    }

    const filteredActive = filterScheduleItems(active, { kindFilter, query });
    const filteredInactive = filterScheduleItems(inactive, { kindFilter, query });

    bodyEl.appendChild(el("div", { className: "topic-section-label small muted", text: `ACTIVE (${filteredActive.length})` }));
    if (filteredActive.length === 0) {
      const msg =
        active.length === 0
          ? "No scheduled or recurring jobs active. Click + New to schedule one."
          : "No active scheduled jobs match this filter.";
      bodyEl.appendChild(el("div", { className: "small muted topic-empty-note", text: msg }));
    } else {
      for (const item of filteredActive) {
        bodyEl.appendChild(renderJobCard(item));
      }
    }

    if (filteredInactive.length > 0) {
      const toggleBtn = el("button", {
        type: "button",
        className: "topic-archive-toggle small muted",
        text: `${showInactive || query.trim() ? "▾" : "▸"} Paused & completed (${filteredInactive.length})`,
        onclick: () => {
          showInactive = !showInactive;
          render();
        },
      });
      bodyEl.appendChild(toggleBtn);
      if (showInactive || query.trim()) {
        for (const item of filteredInactive) {
          bodyEl.appendChild(renderJobCard(item));
        }
      }
    }
  };

  const startCountdownTicker = () => {
    if (destroyed || countdownTicker) {
      return;
    }
    countdownTicker = setInterval(() => {
      if (destroyed) {
        return;
      }
      if (loadedOnce && !rootEl.classList.contains("hidden")) {
        render();
      }
    }, 60000);
  };

  const refresh = async () => {
    if (destroyed) {
      return;
    }
    const seq = ++loadSeq;
    loading = true;
    loadError = "";
    if (!loadedOnce) {
      render();
    }
    try {
      const res = await api("GET", "/v1/assistant/schedules?include_inactive=1", undefined, { signal });
      if (destroyed || seq !== loadSeq || (signal && signal.aborted)) {
        return;
      }
      scheduleData = res && typeof res === "object" ? res : { timers: [], notify_jobs: [], builtin: [] };
      loadedOnce = true;
      startCountdownTicker();
      emitBadge();
      render();
    } catch (err) {
      if (destroyed || (err && err.name === "AbortError") || (signal && signal.aborted)) {
        return;
      }
      if (seq === loadSeq) {
        loadError = (err && err.message) || "Failed to load scheduled jobs";
        render();
      }
    } finally {
      if (seq === loadSeq) {
        loading = false;
      }
    }
  };

  const scheduleDebouncedRefresh = () => {
    if (destroyed || refreshTimer) {
      return;
    }
    refreshTimer = setTimeout(() => {
      refreshTimer = null;
      if (destroyed) {
        return;
      }
      void refresh();
    }, 250);
  };

  searchIn.addEventListener("input", () => {
    query = searchIn.value;
    render();
  });

  return {
    rootEl,
    onActivate: () => {
      void refresh();
    },
    onRefresh: () => {
      void refresh();
    },
    onOpenCreate: () => {
      openTimerModal({
        defaultChannel: activeChannel && activeChannel !== "events" ? activeChannel : "general",
        onSaved: refresh,
      });
    },
    handleSSE: (type) => {
      if (type === "timers_updated" || type === "notify_jobs_updated" || type === "watch_created" || type === "digest_updated" || type === "config_updated" || type === "ready") {
        if (loadedOnce) {
          scheduleDebouncedRefresh();
        }
      }
    },
    destroy: () => {
      destroyed = true;
      if (refreshTimer) {
        clearTimeout(refreshTimer);
        refreshTimer = null;
      }
      if (countdownTicker) {
        clearInterval(countdownTicker);
        countdownTicker = null;
      }
    },
  };
}
