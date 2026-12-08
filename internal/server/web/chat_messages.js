import { api, badge, copyText, el, formatBytes, svgIcon, toast } from "./lib.js";
import { loadLocationOptIn } from "./chat_location.js";
import { renderMarkdownDOM } from "./chat_markdown.js";
import { renderA2UISurface } from "./chat_a2ui.js";
import { renderMCPOAuthCard } from "./chat_oauth.js";
import { shortModelName } from "./chat_stream.js";
import { applyTopicTone, topicDotClass } from "./chat_topics.js";
import { formatToolDuration, renderWorkTimeline } from "./chat_work.js";

export function currentTheme() {
  const explicit = document.documentElement.getAttribute("data-theme");
  if (explicit === "dark" || explicit === "light") {
    return explicit;
  }
  return window.matchMedia && window.matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light";
}

export function formatChannelOptionLabel(ch) {
  const base = (ch && (ch.title || `#${ch.id}`)) || "";
  const count = Number((ch && ch.attention_count) || 0);
  return count > 0 ? `${base} (${count})` : base;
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
    const confirmSlot = el("div", { className: "gen-widget-confirm-slot hidden" });
    const widgetCard = el(
      "div",
      { className: "gen-widget-card is-loading" },
      w.title ? el("div", { className: "gen-widget-title", text: w.title }) : null,
      loadingEl,
      frame,
      confirmSlot,
    );
    frame._fleetConfirmSlot = confirmSlot;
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
    return renderWorkTimeline({
      steps,
      toolCalls: typeof data.tool_calls === "number" ? data.tool_calls : undefined,
      innerToolCalls: typeof data.inner_tool_calls === "number" ? data.inner_tool_calls : undefined,
      reasoning,
      notes,
      title: w.title || "",
    });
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

export function parseHostExecApprovalDetails(argsJSON) {
  let parsed = null;
  try {
    parsed = JSON.parse(String(argsJSON || "{}").trim() || "{}");
  } catch {
    return null;
  }
  if (!parsed || typeof parsed !== "object") {
    return null;
  }
  const meta = parsed._host_exec_meta && typeof parsed._host_exec_meta === "object" ? parsed._host_exec_meta : {};
  const cmd = meta.command_preview || (Array.isArray(parsed.argv) && parsed.argv.length > 0 ? parsed.argv.join(" ") : String(parsed.command || ""));
  const loc = meta.mount || (parsed.mount ? `${parsed.mount}${parsed.subpath ? `:${parsed.subpath}` : ""}` : meta.work_dir || "(default workdir)");
  const writable = typeof meta.writable === "boolean" ? meta.writable : Boolean(parsed.writable);
  const network = typeof meta.network === "boolean" ? meta.network : Boolean(parsed.network);
  const tier = meta.tier || "tier1";
  const purpose = String(meta.purpose || parsed.purpose || parsed.reason || "").trim();
  const jevLabel = String(meta.jev_label || meta.jev_verdict || "").trim();
  return { cmd, loc, writable, network, tier, purpose, jevLabel };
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
      const info = parseHostExecApprovalDetails(argsJSON);
      if (info) {
        const flags = [info.tier, info.writable ? "writable" : "read-only", info.network ? "network" : "offline"].join(", ");
        const lines = [`[${flags}] ${info.loc}`];
        if (info.purpose) {
          lines.push(`Purpose: ${info.purpose}`);
        }
        if (info.jevLabel) {
          lines.push(`jev: ${info.jevLabel}`);
        }
        lines.push(`$ ${info.cmd}`);
        return lines.join("\n");
      }
    }
  }
  return `${toolName}(${JSON.stringify(parsed, null, 2)})`;
}

export function renderApprovalCard(apr, onDecided, opts = {}) {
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
        : apr.risk_level === "hitl_policy"
          ? decision === "approve"
            ? "Policy confirmed — resuming"
            : "Declined"
          : decision === "approve"
            ? scope === "ttl_15m"
              ? "Full authorization granted for 15 minutes — resuming"
              : scope === "ttl_30m"
                ? "Full authorization granted for 30 minutes — resuming"
                : scope === "ttl_2h"
                  ? "Full authorization granted for 2 hours — resuming"
                  : scope === "topic"
                    ? "Full authorization granted for this topic — resuming"
                    : scope === "session"
                      ? "Full authorization granted for session — resuming"
                      : "Approved — resuming"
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
    const optsList = Array.isArray(elicArgs.options) && elicArgs.options.length > 0
      ? elicArgs.options
      : [
          { value: "ALLOW_ONCE", label: "Allow once" },
          { value: "DENY_ONCE", label: "Don't allow" },
        ];
    let allowPrimaryUsed = false;
    actionsRow = el(
      "div",
      { className: "actions-row" },
      ...optsList.map((opt) => {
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
  const isHostExec = apr.tool_name === "host_exec";
  const hostInfo = isHostExec ? parseHostExecApprovalDetails(apr.args_json) : null;
  const card = el(
    "div",
    { className: "approval-card" },
    el(
      "div",
      { className: "approval-head" },
      badge(apr.risk_level || "approval", "warn"),
      el("strong", { text: apr.summary || apr.tool_name }),
    ),
    hostInfo
      ? el("div", {
          className: "small muted approval-meta",
          text: [
            hostInfo.tier,
            hostInfo.writable ? "writable" : "read-only",
            hostInfo.loc,
            hostInfo.purpose ? `Purpose: ${hostInfo.purpose}` : "",
            hostInfo.jevLabel ? `jev: ${hostInfo.jevLabel}` : "",
          ].filter(Boolean).join(" · "),
        })
      : null,
    el("pre", { className: "code-block small approval-args" }, el("code", { text: formatApprovalArgs(apr.tool_name, apr.args_json) })),
  );
  if (apr.status !== "pending") {
    card.appendChild(el("div", { className: "approval-status" }, badge(apr.status, apr.status === "executed" || apr.status === "approved" ? "ok" : "danger")));
    return card;
  }
  const isOnceOnly =
    apr.risk_level === "host_exec" ||
    apr.risk_level === "host_acl_grant" ||
    apr.risk_level === "host_write" ||
    apr.risk_level === "lighthouse_spawn" ||
    apr.tool_name === "host_exec" ||
    apr.tool_name === "host_request_path_access" ||
    Boolean(apr.web_only) ||
    Boolean(apr.untrusted_turn);

  if (apr.risk_level === "hitl_policy") {
    actionsRow = el(
      "div",
      { className: "actions-row" },
      el("button", { type: "button", className: "btn btn-sm btn-primary", text: "Confirm", onclick: () => decide("approve", "once") }),
      el("button", { type: "button", className: "btn btn-sm btn-danger", text: "Deny", onclick: () => decide("deny") }),
    );
  } else if (isOnceOnly) {
    actionsRow = el(
      "div",
      { className: "actions-row" },
      el("button", { type: "button", className: "btn btn-sm btn-primary", text: "Approve once", onclick: () => decide("approve", "once") }),
      el("button", { type: "button", className: "btn btn-sm btn-danger", text: "Deny", onclick: () => decide("deny") }),
    );
  } else {
    const dom = apr.domain ? `${apr.domain} ` : "";
    const btns = [
      el("button", { type: "button", className: "btn btn-sm btn-primary", text: "Approve", onclick: () => decide("approve", "once") }),
      el("button", { type: "button", className: "btn btn-sm", text: dom ? `Allow ${apr.domain} (30m)` : "Allow for 30 minutes", onclick: () => decide("approve", "ttl_30m") }),
    ];
    if (apr.topic_id) {
      btns.push(el("button", { type: "button", className: "btn btn-sm", text: dom ? `Allow ${apr.domain} (topic)` : "Allow for topic", onclick: () => decide("approve", "topic") }));
    }
    btns.push(
      el("button", { type: "button", className: "btn btn-sm", text: dom ? `Allow ${apr.domain} (session)` : "Allow for session", onclick: () => decide("approve", "session") }),
      el("button", { type: "button", className: "btn btn-sm btn-danger", text: "Deny", onclick: () => decide("deny") }),
    );
    actionsRow = el("div", { className: "actions-row" }, ...btns);
  }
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

export function messageDOMKey(m, i) {
  return m && m._clientID ? `client:${m._clientID}` : m && m.id !== undefined && m.id !== null ? `id:${m.id}` : `idx:${i}`;
}

export function buildMessageBubble(m, deps) {
  const {
    activeChannel,
    isEventsFeed,
    topicByID,
    msgByID,
    detailVisibility,
    resolveTopicTone,
    openMessageTopicPopover,
    setReplyTarget,
    scrollToMessageID,
    patchTopic,
    setFocusedTopic,
    mergeTopics,
    handleWidgetAction,
    retryWithFrontier,
    openLocationModal,
    retryOptimisticMessage,
    removeOptimisticMessage,
  } = deps;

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
          onclick: () => scrollToMessageID(m.reply_to_id),
        }),
      );
    }
  }

  const widgets = Array.isArray(m.widgets) ? m.widgets : [];
  const otherWidgets = [];
  let workSteps = [];
  let workTopCalls = 0;
  let workInnerCalls = 0;
  let hasWorkTopCalls = false;
  let hasWorkInnerCalls = false;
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
      if (typeof wData.tool_calls === "number") {
        workTopCalls += wData.tool_calls;
        hasWorkTopCalls = true;
      } else if (Array.isArray(wData.steps)) {
        workTopCalls += wData.steps.filter((s) => s && !s.inner).length;
      }
      if (typeof wData.inner_tool_calls === "number") {
        workInnerCalls += wData.inner_tool_calls;
        hasWorkInnerCalls = true;
      } else if (Array.isArray(wData.steps)) {
        workInnerCalls += wData.steps.filter((s) => s && s.inner).length;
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
      toolCalls: hasWorkTopCalls ? workTopCalls : undefined,
      innerToolCalls: hasWorkInnerCalls ? workInnerCalls : undefined,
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
}

export function messageRenderKey(m, { topicByID, isEventsFeed, detailVisibility, resolveTopicTone }) {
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
}
