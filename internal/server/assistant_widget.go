package server

import (
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/assistant"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
)

const assistantWidgetHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1">
<style>
:root { color-scheme: light dark; --bg: transparent; --text: #172A31; --muted: #566D75; --border: #D3C8B8; --accent: #0E7C95; --surface: #FFFDF9; }
:root[data-theme="dark"] { --text: #EEF4F5; --muted: #859EA6; --border: #293F4F; --accent: #2AD1C9; --surface: #15212A; }
*, *::before, *::after { box-sizing: border-box; }
html, body { margin: 0; padding: 0; background: var(--bg); color: var(--text); font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; font-size: 13px; line-height: 1.45; overflow-wrap: anywhere; word-break: break-word; }
#root { padding: 8px 10px; max-width: 100%; overflow-x: auto; }
button { font: inherit; cursor: pointer; border-radius: 6px; border: 1px solid var(--border); background: var(--surface); color: var(--text); padding: 4px 10px; max-width: 100%; }
button:hover { border-color: var(--accent); }
pre, code { white-space: pre-wrap; overflow-wrap: anywhere; word-break: break-word; max-width: 100%; }
img { max-width: 100%; height: auto; }
svg, canvas { max-width: 100%; display: block; }
svg[viewBox] { height: auto; }
table { width: 100%; border-collapse: collapse; }
th, td { text-align: left; padding: 4px 6px; border-bottom: 1px solid var(--border); }
.widget-err { color: #e93d3d; font-size: 12px; padding: 6px 8px; border: 1px solid #e93d3d; border-radius: 6px; }
</style>
</head>
<body>
<div id="root"></div>
<script>
(() => {
const root = document.getElementById("root");
let hasRendered = false;
let currentTheme = "light";
let currentToolInput = null;
let currentToolResult = null;
let nextRpcId = 1;
const themeListeners = new Set();
const pendingRpc = new Map();
function applyTheme(theme) {
  currentTheme = theme === "dark" ? "dark" : "light";
  if (currentTheme === "dark") document.documentElement.setAttribute("data-theme", "dark");
  else document.documentElement.removeAttribute("data-theme");
  for (const fn of themeListeners) {
    try { fn(currentTheme); } catch {}
  }
  window.dispatchEvent(new MessageEvent("message", {
    data: { jsonrpc: "2.0", method: "ui/notifications/host-context-changed", params: { theme: currentTheme } }
  }));
}
window.fleet = {
  submit(action, payload, label) {
    parent.postMessage({ type: "fleet-widget-submit", action: String(action || ""), payload: payload === undefined ? null : payload, label: String(label || "") }, "*");
  },
  sendPrompt(text) {
    parent.postMessage({ type: "fleet-widget-action", action: String(text || "") }, "*");
  },
  callTool(name, args) {
    const id = nextRpcId++;
    return new Promise((resolve, reject) => {
      pendingRpc.set(id, { resolve, reject });
      parent.postMessage({ jsonrpc: "2.0", id, method: "tools/call", params: { name: String(name || ""), arguments: args && typeof args === "object" ? args : {} } }, "*");
    });
  },
  updateContext(context) {
    const id = nextRpcId++;
    parent.postMessage({ jsonrpc: "2.0", id, method: "ui/update-model-context", params: context && typeof context === "object" ? context : { content: context } }, "*");
  },
  getTheme() { return currentTheme; },
  getToolInput() { return currentToolInput; },
  getToolResult() { return currentToolResult; },
  onThemeChange(fn) {
    if (typeof fn === "function") themeListeners.add(fn);
    return () => themeListeners.delete(fn);
  }
};
function sendHeight() {
  const h = Math.max(48, Math.ceil(Math.max(root.scrollHeight, root.getBoundingClientRect().height)));
  parent.postMessage({ type: "fleet-widget-resize", height: h }, "*");
}
function showWidgetError(msg) {
  const box = document.createElement("div");
  box.className = "widget-err";
  box.textContent = "Widget error: " + String(msg || "unknown error");
  root.appendChild(box);
  sendHeight();
}
window.addEventListener("error", (ev) => {
  showWidgetError(ev.message || "script error");
});
window.addEventListener("unhandledrejection", (ev) => {
  const r = ev.reason;
  showWidgetError(r && r.message ? r.message : r || "unhandled rejection");
});
window.addEventListener("message", (ev) => {
  if (window.self === window.top || ev.source !== window.parent) return;
  if (!ev.data) return;
  if (ev.data.jsonrpc === "2.0" && ev.data.id !== undefined && ev.data.id !== null && pendingRpc.has(ev.data.id)) {
    const entry = pendingRpc.get(ev.data.id);
    pendingRpc.delete(ev.data.id);
    if (ev.data.error) entry.reject(new Error(ev.data.error.message || "RPC error"));
    else entry.resolve(ev.data.result);
    return;
  }
  if (ev.data.type === "theme") {
    applyTheme(ev.data.theme);
    return;
  }
  if (ev.data.type !== "render") return;
  if (ev.data.toolInput !== undefined) currentToolInput = ev.data.toolInput;
  if (ev.data.toolResult !== undefined) currentToolResult = ev.data.toolResult;
  applyTheme(ev.data.theme);
  if (hasRendered) {
    parent.postMessage({ type: "fleet-widget-rendered" }, "*");
    sendHeight();
    return;
  }
  hasRendered = true;
  root.innerHTML = String(ev.data.html || "");
  for (const sc of Array.from(root.querySelectorAll("script"))) {
    const srcAttr = (sc.getAttribute("src") || "").trim();
    if (srcAttr) {
      showWidgetError("External script blocked by offline widget CSP: " + srcAttr);
      sc.remove();
      continue;
    }
    const rawType = (sc.getAttribute("type") || "").trim();
    const type = rawType.toLowerCase();
    if (type && !["text/javascript", "application/javascript", "module", "text/ecmascript", "application/ecmascript"].includes(type)) {
      continue;
    }
    try {
      const s = document.createElement("script");
      if (rawType) s.type = rawType;
      s.textContent = sc.textContent;
      sc.replaceWith(s);
    } catch (err) {
      showWidgetError(err && err.message ? err.message : err);
    }
  }
  try {
    document.dispatchEvent(new Event("DOMContentLoaded"));
  } catch (err) {
    showWidgetError(err && err.message ? err.message : err);
  }
  try {
    window.dispatchEvent(new Event("load"));
  } catch (err) {
    showWidgetError(err && err.message ? err.message : err);
  }
  if (currentToolInput !== null) {
    window.dispatchEvent(new CustomEvent("fleet:tool-input", { detail: currentToolInput }));
    window.dispatchEvent(new MessageEvent("message", { data: { jsonrpc: "2.0", method: "ui/notifications/tool-input", params: { arguments: currentToolInput } } }));
  }
  if (currentToolResult !== null) {
    window.dispatchEvent(new CustomEvent("fleet:tool-result", { detail: currentToolResult }));
    window.dispatchEvent(new MessageEvent("message", { data: { jsonrpc: "2.0", method: "ui/notifications/tool-result", params: currentToolResult } }));
  }
  parent.postMessage({ type: "fleet-widget-rendered" }, "*");
  sendHeight();
  requestAnimationFrame(sendHeight);
  setTimeout(sendHeight, 60);
});
root.addEventListener("click", (ev) => {
  const btn = ev.target && ev.target.closest("[data-fleet-action]");
  if (!btn) return;
  parent.postMessage({ type: "fleet-widget-action", action: btn.getAttribute("data-fleet-action") || "" }, "*");
});
if (typeof ResizeObserver !== "undefined") {
  new ResizeObserver(sendHeight).observe(root);
}
parent.postMessage({ type: "fleet-widget-ready" }, "*");
})();
</script>
</body>
</html>`

func registerAssistantWidgetRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /assistant-widget", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if sfd := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Dest"))); sfd != "" && sfd != "iframe" {
			return &core.FleetError{Msg: "widget must be loaded in an iframe", Status: http.StatusForbidden}
		}
		if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" && sfs != "same-origin" && sfs != "same-site" {
			return &core.FleetError{Msg: "cross-site widget load blocked", Status: http.StatusForbidden}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Del("X-Frame-Options")
		w.Header().Set("Content-Security-Policy", "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; form-action 'none'; base-uri 'none'; frame-ancestors 'self'")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(assistantWidgetHTML))
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/widget/mcp-call", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			ChannelID   string         `json:"channel_id"`
			MessageID   int64          `json:"message_id"`
			WidgetIndex int            `json:"widget_index"`
			ToolName    string         `json:"tool_name"`
			Arguments   map[string]any `json:"arguments"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := eng.CallWidgetMCPTool(r.Context(), req.ChannelID, req.MessageID, req.WidgetIndex, req.ToolName, req.Arguments)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "result": res})
		return nil
	}))
}
