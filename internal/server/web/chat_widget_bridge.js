import { clear, confirmDialog, el } from "./lib.js";

const MAX_SUBMISSION_CHARS = 3500;
const PRIVILEGED_WIDGET_DIRECTIVES = new Set(["auto-approve", "autoapprove", "yolo"]);

export function shouldHandleWidgetBridgeMessage(ev) {
  return Boolean(ev && ev.origin === "null" && ev.data && typeof ev.data === "object");
}

export function shouldHandleWidgetActionMessage(ev) {
  return Boolean(
    ev &&
      ev.data &&
      ev.data.type === "fleet-widget-action" &&
      ev.data.action &&
      ev.origin === "null"
  );
}

/**
 * Classify an action string sent from an interactive widget iframe.
 * Privileged directives like /auto-approve or /yolo are blocked; other leading slash commands require confirmation.
 */
export function classifyWidgetAction(action) {
  const trimmed = String(action || "").trim();
  if (!trimmed) {
    return { kind: "empty" };
  }
  const tokens = trimmed.split(/\s+/);
  for (let i = 0; i < tokens.length; i++) {
    const tok = tokens[i];
    if (!tok.startsWith("/")) {
      break;
    }
    const key = tok.slice(1).toLowerCase();
    if (PRIVILEGED_WIDGET_DIRECTIVES.has(key)) {
      return { kind: "block", directive: `/${key}` };
    }
  }
  if (trimmed.startsWith("/")) {
    return { kind: "confirm", action: trimmed };
  }
  return { kind: "allow", action: trimmed };
}

function clampWidgetHeight(raw) {
  const n = Number(raw);
  if (!Number.isFinite(n)) {
    return null;
  }
  return Math.min(Math.max(Math.ceil(n), 48), 640);
}

function truncateText(str, maxLen) {
  const s = String(str || "");
  if (s.length <= maxLen) {
    return s;
  }
  return `${s.slice(0, Math.max(0, maxLen - 1))}…`;
}

export function formatStructuredWidgetSubmission(action, payload, label, extraContext) {
  const act = String(action || "").trim();
  const lbl = String(label || "").trim();
  const body = {};
  if (act) {
    body.action = act;
  }
  if (payload !== undefined && payload !== null && payload !== "") {
    body.payload = payload;
  }
  if (extraContext && typeof extraContext === "object" && Object.keys(extraContext).length > 0) {
    body.context = extraContext;
  }
  const hasBody = Object.keys(body).length > 0;
  const jsonStr = hasBody ? JSON.stringify(body) : "";
  if (act.startsWith("/")) {
    return truncateText(jsonStr && (payload !== undefined || extraContext) ? `${act} ${jsonStr}` : act, MAX_SUBMISSION_CHARS);
  }
  const heading = lbl || act || "Widget submission";
  if (!jsonStr) {
    return heading;
  }
  return truncateText(`[Widget: ${heading}] ${jsonStr}`, MAX_SUBMISSION_CHARS);
}

function postRPCResult(frame, id, result) {
  if (id === undefined || id === null || !frame || !frame.contentWindow) {
    return;
  }
  frame.contentWindow.postMessage({ jsonrpc: "2.0", id, result }, "*");
}

function postRPCError(frame, id, code, message) {
  if (id === undefined || id === null || !frame || !frame.contentWindow) {
    return;
  }
  frame.contentWindow.postMessage({ jsonrpc: "2.0", id, error: { code, message: String(message || "error") } }, "*");
}

function extractUIMessageText(params) {
  if (!params || typeof params !== "object") {
    return "";
  }
  if (typeof params.text === "string" && params.text.trim()) {
    return params.text.trim();
  }
  if (Array.isArray(params.content)) {
    const parts = [];
    for (const item of params.content) {
      if (item && typeof item === "object" && typeof item.text === "string" && item.text.trim()) {
        parts.push(item.text.trim());
      }
    }
    return parts.join("\n").trim();
  }
  if (params.content && typeof params.content === "object" && typeof params.content.text === "string") {
    return params.content.text.trim();
  }
  return "";
}

/**
 * Require explicit parent-side user confirmation before forwarding a sandboxed widget prompt.
 * Renders an inline confirmation bar in frame._fleetConfirmSlot when available, or falls back to confirmDialog.
 */
export function requestWidgetPromptConfirmation(frame, rawText, opts = {}) {
  const verdict = classifyWidgetAction(rawText);
  if (verdict.kind === "empty" || verdict.kind === "block") {
    return Promise.resolve(false);
  }
  const promptText = verdict.action;
  const slot = frame && frame._fleetConfirmSlot;
  if (!slot) {
    if (typeof document !== "undefined" && document.getElementById("modal-backdrop")) {
      return confirmDialog(
        "Confirm Widget Prompt",
        `A widget requested sending a message:\n\n${promptText}`,
        "Send",
        false,
      );
    }
    return Promise.resolve(false);
  }

  if (typeof frame._fleetCancelPendingConfirm === "function") {
    frame._fleetCancelPendingConfirm();
  }

  return new Promise((resolve) => {
    let settled = false;
    const finish = (accepted) => {
      if (settled) {
        return;
      }
      settled = true;
      if (frame._fleetCancelPendingConfirm === cancelFn) {
        frame._fleetCancelPendingConfirm = null;
      }
      clear(slot);
      slot.classList.add("hidden");
      resolve(Boolean(accepted));
    };
    const cancelFn = () => finish(false);
    frame._fleetCancelPendingConfirm = cancelFn;

    const labelText =
      verdict.kind === "confirm"
        ? "Widget requests sending a slash command:"
        : opts.source === "ui/message"
          ? "Widget requests sending a message:"
          : "Widget wants to send prompt:";

    clear(slot);
    slot.classList.remove("hidden");
    slot.appendChild(
      el(
        "div",
        { className: "gen-widget-confirm", role: "region", "aria-label": "Confirm widget prompt" },
        el(
          "div",
          { className: "gen-widget-confirm-body" },
          el("span", { className: "small muted", text: labelText }),
          el("span", { className: "gen-widget-confirm-text mono small", text: truncateText(promptText, 180), title: promptText }),
        ),
        el(
          "div",
          { className: "actions-row" },
          el("button", {
            type: "button",
            className: "btn btn-sm btn-primary",
            text: "Send",
            onclick: () => finish(true),
          }),
          el("button", {
            type: "button",
            className: "btn btn-sm btn-ghost",
            text: "Dismiss",
            onclick: () => finish(false),
          }),
        ),
      ),
    );
  });
}

async function gateAndDispatchWidgetPrompt(frame, rawText, source, deps) {
  const verdict = classifyWidgetAction(rawText);
  if (verdict.kind === "empty") {
    return { status: "empty" };
  }
  if (verdict.kind === "block") {
    if (typeof deps.onBlocked === "function") {
      deps.onBlocked(verdict.directive);
    }
    return { status: "blocked", directive: verdict.directive };
  }
  const confirmFn = typeof deps.confirmPrompt === "function" ? deps.confirmPrompt : null;
  if (!confirmFn) {
    return { status: "unconfirmed" };
  }
  const approved = await confirmFn(verdict.action, { source, frame, verdict });
  if (!approved) {
    return { status: "dismissed" };
  }
  if (typeof deps.handleWidgetAction === "function") {
    await deps.handleWidgetAction(verdict.action);
  }
  return { status: "sent", text: verdict.action };
}

export async function handleWidgetBridgeMessage(ev, frame, deps = {}) {
  if (!shouldHandleWidgetBridgeMessage(ev) || !frame) {
    return false;
  }
  const data = ev.data;
  const getTheme = typeof deps.getTheme === "function" ? deps.getTheme : () => "light";
  const onResize = typeof deps.onResize === "function" ? deps.onResize : null;
  const callTool = typeof deps.callWidgetMCPTool === "function" ? deps.callWidgetMCPTool : null;

  if (data.type === "fleet-widget-action") {
    if (!shouldHandleWidgetActionMessage(ev)) {
      return false;
    }
    await gateAndDispatchWidgetPrompt(frame, data.action, "action", deps);
    return true;
  }

  if (data.type === "fleet-widget-submit") {
    const text = formatStructuredWidgetSubmission(data.action, data.payload, data.label, frame._fleetModelContext || null);
    await gateAndDispatchWidgetPrompt(frame, text, "submit", deps);
    return true;
  }

  if (data.jsonrpc !== "2.0" || typeof data.method !== "string") {
    return false;
  }

  const id = data.id;
  const params = data.params && typeof data.params === "object" ? data.params : {};

  switch (data.method) {
    case "ui/initialize": {
      postRPCResult(frame, id, {
        protocolVersion: "2026-01-26",
        hostInfo: { name: "fleet", version: "1" },
        hostCapabilities: {
          serverTools: frame._fleetMeta && frame._fleetMeta.mcpApp ? {} : undefined,
          message: {},
        },
        hostContext: { theme: getTheme() },
      });
      return true;
    }

    case "ui/message": {
      const text = extractUIMessageText(params);
      if (!text) {
        postRPCError(frame, id, -32602, "ui/message requires non-empty text content");
        return true;
      }
      const outcome = await gateAndDispatchWidgetPrompt(frame, text, "ui/message", deps);
      if (outcome.status === "blocked") {
        postRPCError(frame, id, -32001, `Blocked privileged widget directive (${outcome.directive})`);
        return true;
      }
      if (outcome.status !== "sent") {
        postRPCError(frame, id, -32001, "Widget message requires user confirmation");
        return true;
      }
      postRPCResult(frame, id, { ok: true });
      return true;
    }

    case "ui/update-model-context": {
      frame._fleetModelContext = params;
      postRPCResult(frame, id, { ok: true });
      return true;
    }

    case "ui/notifications/size-changed": {
      const h = clampWidgetHeight(params.height);
      if (h !== null) {
        frame.style.height = `${h}px`;
        if (onResize) {
          onResize(h);
        }
      }
      return true;
    }

    case "tools/call": {
      const meta = frame._fleetMeta;
      if (!meta || !meta.mcpApp || !callTool) {
        postRPCError(frame, id, -32601, "tools/call is only enabled on MCP App widgets");
        return true;
      }
      const toolName = String(params.name || "").trim();
      if (!toolName) {
        postRPCError(frame, id, -32602, "tools/call requires params.name");
        return true;
      }
      const toolArgs = params.arguments && typeof params.arguments === "object" ? params.arguments : {};
      try {
        const res = await callTool(meta, toolName, toolArgs);
        postRPCResult(frame, id, res);
      } catch (err) {
        postRPCError(frame, id, -32000, err && err.message ? err.message : "MCP tool call failed");
      }
      return true;
    }

    default:
      if (id !== undefined && id !== null) {
        postRPCError(frame, id, -32601, `unsupported MCP App method ${data.method}`);
      }
      return true;
  }
}
