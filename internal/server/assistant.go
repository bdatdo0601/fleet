package server

import (
	"cmp"
	"encoding/json"
	"fmt"
	"html"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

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

func buildAssistantSummary(eng *assistant.Engine) map[string]any {
	if eng == nil {
		return map[string]any{"enabled": false, "configured": false}
	}
	view := eng.ConfigView()
	sc := eng.Store().Summary()
	skillsCount := 0
	if v, err := eng.Vault(); err == nil {
		if list, lErr := v.ListSkills(); lErr == nil {
			skillsCount = len(list)
		}
	}
	todayStart := time.Now().UTC().Format("2006-01-02") + "T00:00:00+00:00"
	inf24h, _ := eng.InferenceSummary24h()
	return map[string]any{
		"enabled":             view.Enabled,
		"configured":          view.Configured,
		"default_model":       view.Models.DefaultChat,
		"routing_mode":        view.Routing.Mode,
		"zdr":                 view.ZDR,
		"auto_approve":        view.AutoApprove,
		"channels":            sc.Channels,
		"pending_approvals":   sc.PendingApprovals,
		"needs_user_topics":   sc.NeedsUserTopics,
		"unread_digest":       sc.UnreadDigest,
		"attention_count":     eng.AttentionBadgeCount(),
		"channel_attention":   sc.ChannelAttention,
		"enabled_timers":      sc.EnabledTimers,
		"active_schedules":    eng.ActiveScheduleCount(),
		"skills":              skillsCount,
		"sandbox_enabled":     view.Sandbox.Enabled,
		"host_access_enabled": view.HostAccess.Enabled,
		"host_exec_enabled":   view.HostAccess.Enabled && view.HostAccess.AllowExec,
		"inference_24h":       inf24h,
		"daily_spend_usd":     eng.Store().DailySpendUSD(todayStart),
		"daily_soft_cap_usd":  view.Routing.DailySoftCapUSD,
		"active_runs":         len(eng.ActiveRuns()),
		"local_llm_enabled":   view.LocalLLM.Enabled,
	}
}

func registerAssistantRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	if eng == nil {
		return
	}
	registerAssistantAdminRoutes(mux, eng, route)
	registerAssistantVoiceRoutes(mux, eng, route)
	registerAssistantWidgetRoutes(mux, eng, route)
	registerAssistantChatRoutes(mux, eng, route)
	registerAssistantSkillRoutes(mux, eng, route)
	registerAssistantVaultRoutes(mux, eng, route)
	registerAssistantSandboxRoutes(mux, eng, route)
	registerAssistantMCPRoutes(mux, eng, route)
}

func registerAssistantAdminRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/status", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, eng.Status())
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/config", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, map[string]any{"config": eng.ConfigView()})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/config", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			assistant.Config
			ClearAPIKey bool  `json:"clear_api_key"`
			Test        *bool `json:"test"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		view, err := eng.UpdateConfig(req.Config, req.ClearAPIKey)
		if err != nil {
			return err
		}
		if req.Test != nil && *req.Test {
			if tErr := eng.TestConnection(r.Context()); tErr != nil {
				return &core.FleetError{Msg: "saved config but connection test failed: " + tErr.Error(), Status: http.StatusBadRequest}
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"config": view})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/test", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.TestConnection(r.Context()); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/doctor", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, eng.Doctor(r.Context()))
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/discord/sync", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		res, err := eng.SyncDiscordChannels(r.Context())
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sync": res})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/op-token", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if eng.UserSpaceMode() {
			return &core.FleetError{Msg: "manage 1Password token on owner daemon", Status: http.StatusServiceUnavailable}
		}
		var req struct {
			Token string `json:"token"`
			Clear bool   `json:"clear"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		tok := strings.TrimSpace(req.Token)
		if req.Clear {
			tok = ""
		} else if tok == "" {
			return &core.FleetError{Msg: "token or clear=true is required", Status: http.StatusBadRequest}
		}
		if err := eng.SaveOPServiceAccountToken(tok); err != nil {
			return err
		}
		opCheck := eng.CheckOP(r.Context())
		writeJSON(w, http.StatusOK, map[string]any{"ok": opCheck.Status == "ok", "check": opCheck})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/location", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, eng.ResolveUserLocation(nil))
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/location", route(true, func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		var req assistant.UserLocation
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if req.Device == "" && caller != nil {
			req.Device = caller.Name
		}
		req.Source = cmp.Or(strings.TrimSpace(req.Source), "api")
		res, err := eng.SetUserLocation(r.Context(), req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "resolved": res})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/location", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		res, err := eng.ClearUserLocation()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "resolved": res})
		return nil
	}))
}

func registerAssistantVoiceRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/assistant/tts", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req assistant.TTSRequest
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		return eng.StreamSpeech(r.Context(), req, w, func(ct, prov string) {
			w.Header().Set("Content-Type", cmp.Or(ct, "audio/mpeg"))
			w.Header().Set("X-Fleet-TTS-Provider", prov)
			w.WriteHeader(http.StatusOK)
		})
	}))
	mux.HandleFunc("GET /v1/assistant/speech-hints", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusOK, map[string]any{"vocabulary": eng.SpeechHints()})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/speech-hints", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Add []string `json:"add"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		vocab, err := eng.AddSpeechVocabulary(req.Add)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "vocabulary": vocab})
		return nil
	}))
}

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

func registerAssistantChatRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	registerAssistantChannelRoutes(mux, eng, route)
	registerAssistantMessageRoutes(mux, eng, route)
	registerAssistantTopicRoutes(mux, eng, route)
	mux.HandleFunc("GET /v1/assistant/stream", route(true, handleAssistantSSE(eng)))
	registerAssistantRoutingRoutes(mux, eng, route)
	registerAssistantActionRoutes(mux, eng, route)
}

func registerAssistantChannelRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/channels", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		chs, err := eng.Store().ListChannels()
		if err != nil {
			return err
		}
		counts := eng.Store().ChannelAttentionCounts()
		for i := range chs {
			chs[i].AttentionCount = counts[chs[i].ID]
		}
		writeJSON(w, http.StatusOK, map[string]any{"channels": chs})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/channels", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			ID          string `json:"id"`
			Title       string `json:"title"`
			Description string `json:"description"`
			Model       string `json:"model"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		ch, err := eng.UpsertChannel(r.Context(), req.ID, req.Title, req.Description, req.Model)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"channel": ch})
		return nil
	}))
	mux.HandleFunc("PATCH /v1/assistant/channels/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id := r.PathValue("id")
		cur, err := eng.Store().GetChannel(id)
		if err != nil {
			return err
		}
		var req struct {
			Title       *string `json:"title"`
			Description *string `json:"description"`
			Model       *string `json:"model"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		title := cur.Title
		if req.Title != nil {
			title = *req.Title
		}
		desc := cur.Description
		if req.Description != nil {
			desc = *req.Description
		}
		model := cur.Model
		if req.Model != nil {
			model = *req.Model
		}
		ch, err := eng.UpsertChannel(r.Context(), id, title, desc, model)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"channel": ch})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/channels/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id := r.PathValue("id")
		if err := eng.DeleteChannel(r.Context(), id); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": id})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/channels/{id}/reset", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			ClearHistory *bool `json:"clear_history"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		clearHistory := true
		if req.ClearHistory != nil {
			clearHistory = *req.ClearHistory
		}
		ch, err := eng.ResetChannel(r.PathValue("id"), clearHistory)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"channel":                    ch,
			"cleared_history":            clearHistory,
			"long_term_memory_preserved": true,
		})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/channels/{id}/cancel", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			TopicID     string `json:"topic_id"`
			ClearQueued bool   `json:"clear_queued"`
		}
		if r.Body != nil && r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		cancelledRun, cancelledQueued, err := eng.CancelTopicRun(r.PathValue("id"), req.TopicID, req.ClearQueued)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":               true,
			"cancelled_run":    cancelledRun,
			"cancelled_queued": cancelledQueued,
		})
		return nil
	}))
}

func registerAssistantMessageRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/messages", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		ch := cmp.Or(strings.TrimSpace(r.URL.Query().Get("channel")), "general")
		topicID := strings.TrimSpace(r.URL.Query().Get("topic_id"))
		snapshotSeq := eng.CurrentEventSeq()
		msgs, err := eng.Store().ListMessagesByTopic(ch, topicID, queryInt(r, "limit"))
		if err != nil {
			return err
		}
		topics, _ := eng.ListChannelTopics(ch, true)
		writeJSONForRequest(w, r, http.StatusOK, map[string]any{
			"channel":      ch,
			"topic_id":     topicID,
			"snapshot_seq": snapshotSeq,
			"messages":     msgs,
			"topics":       topics,
			"grant":        eng.ActiveTopicFrontierGrant(ch, topicID),
			"auth_grants":  eng.ListActiveAuthGrants(ch),
			"active_run":   eng.ActiveRun(ch),
			"active_runs":  eng.ActiveRunsForChannel(ch),
			"queued_count": eng.Store().CountQueuedInbox(ch),
		})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/messages", route(true, func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		var req struct {
			Channel       string                           `json:"channel"`
			Content       string                           `json:"content"`
			Model         string                           `json:"model"`
			FileIDs       []string                         `json:"file_ids"`
			AutoApprove   bool                             `json:"auto_approve"`
			SandboxMode   string                           `json:"sandbox_mode"`
			DeliveryMode  string                           `json:"delivery_mode"`
			TopicID       string                           `json:"topic_id"`
			ReplyToID     int64                            `json:"reply_to_id"`
			ForceNewTopic bool                             `json:"force_new_topic"`
			ClientContext *assistant.ClientContext         `json:"client_context,omitempty"`
			WidgetAction  *assistant.WidgetActionSelection `json:"widget_action,omitempty"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if caller != nil && caller.Name != "" {
			if req.ClientContext == nil {
				req.ClientContext = &assistant.ClientContext{Device: caller.Name}
			} else if req.ClientContext.Device == "" {
				req.ClientContext.Device = caller.Name
			}
		}
		msg, ev, err := eng.EnqueueUserMessageWithTopic(req.Channel, req.Content, assistant.UserMessageOptions{
			ModelOverride: req.Model,
			FileIDs:       req.FileIDs,
			AutoApprove:   req.AutoApprove,
			SandboxMode:   req.SandboxMode,
			DeliveryMode:  req.DeliveryMode,
			TopicID:       req.TopicID,
			ReplyToID:     req.ReplyToID,
			ForceNewTopic: req.ForceNewTopic,
			Source:        "web",
			ClientContext: req.ClientContext,
			WidgetAction:  req.WidgetAction,
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusAccepted, map[string]any{
			"message":   msg,
			"event":     ev,
			"event_seq": eng.CurrentEventSeq(),
		})
		return nil
	}))
}

func registerAssistantTopicRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/topics", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		rawCh := strings.TrimSpace(r.URL.Query().Get("channel"))
		allFlag := strings.TrimSpace(r.URL.Query().Get("all")) == "1"
		includeArchived := strings.TrimSpace(r.URL.Query().Get("include_archived")) != "0"
		if allFlag || strings.EqualFold(rawCh, "all") || rawCh == "*" {
			topics, err := eng.ListAllTopics(includeArchived)
			if err != nil {
				return err
			}
			writeJSONForRequest(w, r, http.StatusOK, map[string]any{"channel": "all", "topics": topics})
			return nil
		}
		ch := cmp.Or(rawCh, "general")
		topics, err := eng.ListChannelTopics(ch, includeArchived)
		if err != nil {
			return err
		}
		writeJSONForRequest(w, r, http.StatusOK, map[string]any{"channel": ch, "topics": topics})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/topics", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Channel string `json:"channel"`
			Title   string `json:"title"`
			Model   string `json:"model"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		top, err := eng.CreateChannelTopic(req.Channel, req.Title, req.Model)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, map[string]any{"topic": top})
		return nil
	}))
	mux.HandleFunc("PATCH /v1/assistant/topics/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			ChannelID *string `json:"channel_id"`
			Title     *string `json:"title"`
			Model     *string `json:"model"`
			Status    *string `json:"status"`
			Pinned    *bool   `json:"pinned"`
			NeedsUser *bool   `json:"needs_user"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		topicID := r.PathValue("id")
		var top assistant.Topic
		var moved bool
		if req.ChannelID != nil && strings.TrimSpace(*req.ChannelID) != "" {
			var mErr error
			top, mErr = eng.MoveTopicToChannel(r.Context(), topicID, *req.ChannelID)
			if mErr != nil {
				return mErr
			}
			moved = true
		}
		hasPatch := req.Title != nil || req.Model != nil || req.Status != nil || req.Pinned != nil || req.NeedsUser != nil
		if hasPatch || !moved {
			patch := assistant.TopicPatch{
				Title:     req.Title,
				Model:     req.Model,
				Status:    req.Status,
				Pinned:    req.Pinned,
				NeedsUser: req.NeedsUser,
			}
			if req.Title != nil && strings.TrimSpace(*req.Title) != "" {
				locked := true
				patch.TitleLocked = &locked
			}
			var uErr error
			top, uErr = eng.UpdateChannelTopic(r.Context(), topicID, patch)
			if uErr != nil {
				return uErr
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"topic": top})
		return nil
	}))
	registerAssistantTopicBatchRoutes(mux, eng, route)
}

func registerAssistantTopicBatchRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/assistant/topics/{id}/merge", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			TargetTopicID string `json:"target_topic_id"`
			Title         string `json:"title"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		merged, _, err := eng.MergeTopicsBatch(r.Context(), []string{r.PathValue("id")}, req.TargetTopicID, req.Title)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"topic": merged})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/topics/merge", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			SourceTopicIDs []string `json:"source_topic_ids"`
			TargetTopicID  string   `json:"target_topic_id"`
			Title          string   `json:"title"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		merged, sources, err := eng.MergeTopicsBatch(r.Context(), req.SourceTopicIDs, req.TargetTopicID, req.Title)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"topic": merged, "merged_count": len(sources)})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/topics/batch", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			TopicIDs  []string `json:"topic_ids"`
			Status    *string  `json:"status"`
			Pinned    *bool    `json:"pinned"`
			NeedsUser *bool    `json:"needs_user"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if len(req.TopicIDs) == 0 {
			return &core.FleetError{Msg: "topic_ids is required", Status: http.StatusBadRequest}
		}
		patch := assistant.TopicPatch{
			Status:    req.Status,
			Pinned:    req.Pinned,
			NeedsUser: req.NeedsUser,
		}
		updated := make([]assistant.Topic, 0, len(req.TopicIDs))
		for _, tid := range req.TopicIDs {
			cleanID := strings.TrimSpace(tid)
			if cleanID == "" {
				continue
			}
			top, err := eng.UpdateChannelTopic(r.Context(), cleanID, patch)
			if err != nil {
				return err
			}
			updated = append(updated, top)
		}
		writeJSON(w, http.StatusOK, map[string]any{"topics": updated})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/topics/tidy", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		report, err := eng.TriggerTopicLifecycleNow(r.Context())
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "report": report})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/messages/{id}/topic", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		msgID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
		if err != nil || msgID <= 0 {
			return &core.FleetError{Msg: "invalid message id", Status: http.StatusBadRequest}
		}
		var req struct {
			TopicID string `json:"topic_id"`
			Split   bool   `json:"split"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		top, err := eng.ReassignMessageTopic(msgID, req.TopicID, req.Split)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"topic": top})
		return nil
	}))
}

func registerAssistantHITLRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/assistant/channels/{id}/auth-grant", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			TopicID string `json:"topic_id"`
			Domain  string `json:"domain"`
			Mode    string `json:"mode"`
			Purpose string `json:"purpose"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		grant, err := eng.GrantAuth(r.PathValue("id"), req.TopicID, req.Domain, req.Mode, req.Purpose, "", "web")
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "grant": grant})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/channels/{id}/auth-grant", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.RevokeAuthGrant(r.PathValue("id"), r.URL.Query().Get("topic_id"), r.URL.Query().Get("domain"), "revoked"); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/hitl", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		cfg := eng.ConfigView()
		ch := strings.TrimSpace(r.URL.Query().Get("channel"))
		out := map[string]any{
			"hitl":                 cfg.HITL,
			"auto_approve":         cfg.AutoApprove,
			"discord_auto_approve": cfg.Discord.AutoApprove,
		}
		if ch != "" {
			out["active_grants"] = eng.ListActiveAuthGrants(ch)
		}
		writeJSON(w, http.StatusOK, out)
		return nil
	}))
	mux.HandleFunc("PUT /v1/assistant/hitl", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var patch map[string]any
		if err := readJSONBody(w, r, &patch); err != nil {
			return err
		}
		view, changes, err := eng.PatchConfig(r.Context(), map[string]any{"hitl": patch}, false)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"hitl": view.HITL, "changes": changes})
		return nil
	}))
}

func registerAssistantRoutingRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	registerAssistantHITLRoutes(mux, eng, route)
	mux.HandleFunc("POST /v1/assistant/channels/{id}/retry-frontier", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			ReplaceMessageID int64  `json:"replace_message_id"`
			Prompt           string `json:"prompt"`
			GrantTopic       bool   `json:"grant_topic"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		ev, err := eng.RetryWithFrontier(r.PathValue("id"), req.ReplaceMessageID, req.Prompt, req.GrantTopic)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"event": ev})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/channels/{id}/grant", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.RevokeTopicFrontierGrant(r.PathValue("id"), r.URL.Query().Get("topic_id")); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/presence", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Visible   bool   `json:"visible"`
			Active    *bool  `json:"active"`
			Route     string `json:"route"`
			ChannelID string `json:"channel_id"`
			TopicID   string `json:"topic_id"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		active := req.Visible
		if req.Active != nil {
			active = *req.Active
		}
		eng.RecordWebPresenceDetail(req.Visible, active, req.Route, req.ChannelID, req.TopicID)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/receipts", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req assistant.ReadReceiptInput
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		recorded, err := eng.RecordReadReceipt(req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "recorded": recorded})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/receipts", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		list, err := eng.ListReadReceipts(r.URL.Query().Get("channel"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"receipts": list})
		return nil
	}))
}

func serveAssistantSSE(
	w http.ResponseWriter,
	r *http.Request,
	sub <-chan assistant.StreamEvent,
	keepaliveInterval time.Duration,
	startSeq uint64,
) error {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return &core.FleetError{Msg: "streaming unsupported", Status: http.StatusInternalServerError}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if _, err := fmt.Fprintf(w, "event: ready\ndata: {\"seq\":%d}\n\n", startSeq); err != nil {
		return nil
	}
	flusher.Flush()

	keepalive := time.NewTicker(keepaliveInterval)
	defer keepalive.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-keepalive.C:
			if _, err := fmt.Fprintf(w, ": keepalive\n\n"); err != nil {
				return nil
			}
			flusher.Flush()
		case ev, ok := <-sub:
			if !ok {
				return nil
			}
			b, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, b); err != nil {
				return nil
			}
			flusher.Flush()
		}
	}
}

func handleAssistantSSE(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		sub, startSeq := eng.SubscribeWithSeq()
		defer eng.Unsubscribe(sub)
		return serveAssistantSSE(w, r, sub, 25*time.Second, startSeq)
	}
}

func handleListApprovals(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		activeOnly := q.Get("active_only") == "1" || strings.EqualFold(q.Get("active_only"), "true")
		list, err := eng.Store().ListApprovalsFiltered(q.Get("status"), q.Get("channel"), activeOnly, queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"approvals": list})
		return nil
	}
}

func registerAssistantActionRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/approvals", route(true, handleListApprovals(eng)))
	mux.HandleFunc("POST /v1/assistant/approvals/{id}/decide", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Decision string `json:"decision"`
			Approve  *bool  `json:"approve"`
			Scope    string `json:"scope"`
			Note     string `json:"note"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		dec := strings.ToLower(strings.TrimSpace(req.Decision))
		if dec == "" && req.Approve != nil {
			if *req.Approve {
				dec = "approve"
			} else {
				dec = "deny"
			}
		}
		if dec != "approve" && dec != "deny" && dec != "approved" && dec != "denied" {
			return &core.FleetError{Msg: "decision must be approve or deny", Status: http.StatusBadRequest}
		}
		apr, err := eng.DecideApprovalWithScope(r.PathValue("id"), dec == "approve" || dec == "approved", req.Scope, req.Note)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"approval": apr})
		return nil
	}))
	registerAssistantScheduleRoutes(mux, eng, route)
	mux.HandleFunc("GET /v1/assistant/outbox", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		items, err := eng.Store().ListOutbox(queryInt(r, "limit"), queryBool(r, "undelivered"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": items})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/outbox/{id}/ack", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if err != nil || id <= 0 {
			return &core.FleetError{Msg: "invalid outbox id", Status: http.StatusBadRequest}
		}
		if err := eng.Store().MarkOutboxDelivered(id); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	registerAssistantFeedRoutes(mux, eng, route)
}

func registerAssistantScheduleRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/timers", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		list, err := eng.Store().ListTimers()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"timers": list})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/timers", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req assistant.Timer
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if strings.TrimSpace(req.Name) == "" || strings.TrimSpace(req.Prompt) == "" {
			return &core.FleetError{Msg: "name and prompt are required", Status: http.StatusBadRequest}
		}
		req.Enabled = true
		tmr, err := eng.UpsertTimer(req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"timer": tmr})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/timers/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.DeleteTimer(r.PathValue("id")); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("PATCH /v1/assistant/timers/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var patch assistant.TimerPatch
		if err := readJSONBody(w, r, &patch); err != nil {
			return err
		}
		tmr, err := eng.UpdateTimer(r.PathValue("id"), patch)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"timer": tmr})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/schedules", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		sv, err := eng.ListSchedules(queryBool(r, "include_inactive"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, sv)
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/watches/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		deleted, err := eng.DeleteWatch(r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": deleted})
		return nil
	}))
}

func registerAssistantFeedRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/delegations", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		watches, err := eng.ListDelegations()
		if err != nil {
			return err
		}
		if watches == nil {
			watches = []assistant.AgentWatchInfo{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"delegations": watches, "watches": watches})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/inbox", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		items, err := eng.Store().ListInbox(r.URL.Query().Get("status"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		if items == nil {
			items = []assistant.InboxEvent{}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"items":  items,
			"counts": eng.Store().InboxStatusCounts(),
		})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/inbox/{id}/cancel", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		id, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
		if err != nil || id <= 0 {
			return &core.FleetError{Msg: "invalid inbox id", Status: http.StatusBadRequest}
		}
		item, cancelled, err := eng.CancelInboxItem(id, "cancelled from Wakeup Queue")
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"cancelled": cancelled,
			"item":      item,
		})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/pull-sources/{name}/trigger", route(true, handleTriggerPullSource(eng)))
	mux.HandleFunc("GET /v1/assistant/attention", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		feed, err := eng.BuildAttentionFeed(r.Context())
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, feed)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/attention/sessions/{id}/ack", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			StateChangedAt string `json:"state_changed_at"`
		}
		if r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		if err := eng.AckAttentionSession(r.PathValue("id"), req.StateChangedAt); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/attention/sessions/{id}/investigate", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		res, err := eng.InvestigateAttentionSession(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/attention/topics/{id}/action", route(true, handleAttentionTopicAction(eng)))
	mux.HandleFunc("DELETE /v1/assistant/mutes/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		removed, total, err := eng.RemoveEventMute(r.PathValue("id"), "", "", "")
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed, "total": total})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/notifications/test", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.TestNotification(r.Context()); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/events/{id}/escalate", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		eventID, err := strconv.ParseInt(strings.TrimSpace(r.PathValue("id")), 10, 64)
		if err != nil || eventID <= 0 {
			return &core.FleetError{Msg: "invalid event id", Status: http.StatusBadRequest}
		}
		var req struct {
			ChannelID string `json:"channel_id"`
			Note      string `json:"note"`
		}
		if r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		res, err := eng.EscalateBusEvent(r.Context(), eventID, req.ChannelID, req.Note)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	registerAssistantDigestRoutes(mux, eng, route)
	registerAssistantNotifyJobRoutes(mux, eng, route)
}

func handleTriggerPullSource(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		st, err := eng.TriggerPullSource(r.Context(), r.PathValue("name"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":   true,
			"pull": st,
		})
		return nil
	}
}

func registerAssistantDigestRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/digest", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		page, err := eng.ListDigestItemsPage(assistant.DigestListOptions{
			Status:   q.Get("status"),
			Category: q.Get("category"),
			Channel:  q.Get("channel"),
			Before:   q.Get("before"),
			Limit:    queryInt(r, "limit"),
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, page)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/digest/read-all", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		marked, err := eng.MarkAllDigestItemsRead("web")
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "marked": marked})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/digest/{id}/read", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		item, err := eng.MarkDigestItemRead(r.PathValue("id"), "web")
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": item})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/digest/{id}/unread", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		item, err := eng.MarkDigestItemUnread(r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": item})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/digest/{id}/mute", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Hours int `json:"hours"`
		}
		if r.ContentLength != 0 {
			if err := readJSONBody(w, r, &req); err != nil {
				return err
			}
		}
		res, err := eng.MuteDigestItem(r.PathValue("id"), req.Hours)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/digest/{id}/dismiss", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		item, err := eng.DismissDigestItem(r.PathValue("id"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item": item})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/digest/{id}/escalate", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			ChannelID string `json:"channel_id"`
			Note      string `json:"note"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := eng.EscalateDigestItem(r.Context(), r.PathValue("id"), req.ChannelID, req.Note)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
}

func registerAssistantNotifyJobRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/notify-jobs", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		includeInactive := queryBool(r, "include_inactive")
		jobs, err := eng.ListNotifyJobs(includeInactive)
		if err != nil {
			return err
		}
		cfg := eng.ConfigView()
		writeJSON(w, http.StatusOK, map[string]any{
			"jobs":                jobs,
			"default_ping_policy": cfg.Events.Alerting.DefaultPolicy.DiscordPing,
		})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/notify-jobs", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Title           string   `json:"title"`
			Description     string   `json:"description"`
			Mode            string   `json:"mode"`
			RoutingAction   string   `json:"routing_action"`
			Sources         []string `json:"sources"`
			MatchQuery      string   `json:"match_query"`
			Evaluator       string   `json:"evaluator"`
			DebounceSeconds int      `json:"debounce_seconds"`
			AutoComplete    bool     `json:"auto_complete"`
			ChannelID       string   `json:"channel_id"`
			TopicID         string   `json:"topic_id"`
			SessionID       string   `json:"session_id"`
			IntervalSeconds int      `json:"interval_seconds"`
			IntervalMinutes float64  `json:"interval_minutes"`
			AlwaysNotify    bool     `json:"always_notify"`
			Priority        string   `json:"priority"`
			CooldownSeconds int      `json:"cooldown_seconds"`
			Indefinite      bool     `json:"indefinite"`
			ExpiresAt       string   `json:"expires_at"`
			DurationHours   float64  `json:"duration_hours"`
			DurationMinutes float64  `json:"duration_minutes"`
			AutoExpire      *bool    `json:"auto_expire"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		intervalSec := req.IntervalSeconds
		if intervalSec <= 0 && req.IntervalMinutes > 0 {
			intervalSec = int(req.IntervalMinutes * 60)
		}
		expiresAt := strings.TrimSpace(req.ExpiresAt)
		if !req.Indefinite && expiresAt == "" {
			now := time.Now().UTC()
			if req.DurationHours > 0 {
				expiresAt = now.Add(time.Duration(req.DurationHours * float64(time.Hour))).Truncate(time.Second).Format(time.RFC3339)
			} else if req.DurationMinutes > 0 {
				expiresAt = now.Add(time.Duration(req.DurationMinutes * float64(time.Minute))).Truncate(time.Second).Format(time.RFC3339)
			}
		}
		autoExpire := !req.Indefinite
		if req.AutoExpire != nil {
			autoExpire = *req.AutoExpire
		}
		job, err := eng.CreateNotifyJob(assistant.NotifyJob{
			Title:           req.Title,
			Description:     req.Description,
			Mode:            req.Mode,
			RoutingAction:   req.RoutingAction,
			Sources:         req.Sources,
			MatchQuery:      req.MatchQuery,
			Evaluator:       req.Evaluator,
			DebounceSeconds: req.DebounceSeconds,
			AutoComplete:    req.AutoComplete,
			ChannelID:       req.ChannelID,
			TopicID:         req.TopicID,
			SessionID:       req.SessionID,
			IntervalSeconds: intervalSec,
			AlwaysNotify:    req.AlwaysNotify,
			Priority:        req.Priority,
			CooldownSeconds: req.CooldownSeconds,
			Indefinite:      req.Indefinite,
			ExpiresAt:       expiresAt,
			AutoExpire:      autoExpire,
			CreatedBy:       "web",
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, map[string]any{"job": job})
		return nil
	}))
	mux.HandleFunc("PATCH /v1/assistant/notify-jobs/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var patch assistant.NotifyJobPatch
		if err := readJSONBody(w, r, &patch); err != nil {
			return err
		}
		job, err := eng.UpdateNotifyJob(r.PathValue("id"), patch)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"job": job})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/notify-jobs/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.DeleteNotifyJob(r.PathValue("id")); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
}

func handleAttentionTopicAction(eng *assistant.Engine) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Action string `json:"action"`
			Hours  int    `json:"hours"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if strings.TrimSpace(req.Action) == "" {
			return &core.FleetError{Msg: "action is required", Status: http.StatusBadRequest}
		}
		res, err := eng.ActOnAttentionTopic(r.Context(), r.PathValue("id"), req.Action, req.Hours)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}
}

func registerAssistantSkillRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/skills", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		v, err := eng.Vault()
		if err != nil {
			return err
		}
		skills, err := v.ListSkills()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"skills": skills})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/skills/search", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query().Get("q")
		results, err := eng.SearchSkills(r.Context(), q, queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"query": strings.TrimSpace(q), "results": results})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/skills/install", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Source    string `json:"source"`
			Skill     string `json:"skill"`
			Ref       string `json:"ref"`
			Slug      string `json:"slug"`
			Overwrite bool   `json:"overwrite"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		sk, bundle, err := eng.InstallSkill(r.Context(), req.Source, req.Skill, req.Ref, req.Slug, req.Overwrite)
		if err != nil {
			return err
		}
		eng.NotifyCatalogChanged()
		writeJSON(w, http.StatusOK, map[string]any{
			"skill":                  sk,
			"has_scripts":            bundle.HasScripts,
			"skipped_files":          bundle.SkippedFiles,
			"sync_to_fleet_stripped": bundle.SyncToFleetStripped,
		})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/skills/{name}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		v, err := eng.Vault()
		if err != nil {
			return err
		}
		sk, err := v.GetSkill(r.PathValue("name"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"skill": sk})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/skills/{name}/file", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		v, err := eng.Vault()
		if err != nil {
			return err
		}
		name := r.PathValue("name")
		relPath := r.URL.Query().Get("path")
		content, err := v.ReadSkillFile(name, relPath)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"name": name, "path": cmp.Or(strings.TrimSpace(relPath), "SKILL.md"), "content": content})
		return nil
	}))
	mux.HandleFunc("PUT /v1/assistant/skills/{name}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Content string `json:"content"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		v, err := eng.Vault()
		if err != nil {
			return err
		}
		sk, err := v.SaveSkill(r.PathValue("name"), req.Content)
		if err != nil {
			return err
		}
		v.MaybeGitCommit(eng.Config().GitAutoCommit, "ui: save skill "+sk.Name)
		eng.NotifyCatalogChanged()
		writeJSON(w, http.StatusOK, map[string]any{"skill": sk})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/skills/{name}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		v, err := eng.Vault()
		if err != nil {
			return err
		}
		if err := v.DeleteSkill(r.PathValue("name")); err != nil {
			return err
		}
		v.MaybeGitCommit(eng.Config().GitAutoCommit, "ui: delete skill "+r.PathValue("name"))
		eng.NotifyCatalogChanged()
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
}

func registerAssistantVaultRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/vault/file", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		rel := r.URL.Query().Get("path")
		v, mount, err := eng.ResolveVault(r.URL.Query().Get("vault"))
		if err != nil {
			return err
		}
		content, err := v.ReadFile(rel)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]string{"vault": mount.Name, "path": rel, "content": content})
		return nil
	}))
	mux.HandleFunc("PUT /v1/assistant/vault/file", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Vault   string `json:"vault"`
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		v, mount, err := eng.ResolveVault(req.Vault)
		if err != nil {
			return err
		}
		if mount.ReadOnly {
			return &core.FleetError{Msg: fmt.Sprintf("vault %q is read-only", mount.Name), Status: http.StatusForbidden}
		}
		norm, err := v.WriteFile(req.Path, req.Content)
		if err != nil {
			return err
		}
		v.MaybeGitCommit(eng.Config().GitAutoCommit, "ui: update "+norm)
		writeJSON(w, http.StatusOK, map[string]string{"vault": mount.Name, "path": norm, "status": "saved"})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/vault/search", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		hits, err := eng.SearchVaults(r.URL.Query().Get("vault"), r.URL.Query().Get("q"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/vault/files", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		files, err := eng.ListVaultFiles(r.URL.Query().Get("vault"), r.URL.Query().Get("q"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"files": files})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/memory/observe", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Channel string `json:"channel"`
			Reflect bool   `json:"reflect"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if req.Reflect {
			txt, err := eng.RunReflector(r.Context())
			if err != nil {
				return err
			}
			writeJSON(w, http.StatusOK, map[string]any{"reflected": true, "reflections": txt})
			return nil
		}
		res, err := eng.RunObserver(r.Context(), req.Channel)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	registerAssistantVaultGitRoutes(mux, eng, route)
}

func registerAssistantVaultGitRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/vault/history", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		v, mount, err := eng.ResolveVault(r.URL.Query().Get("vault"))
		if err != nil {
			return err
		}
		commits, err := v.GitHistory(queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"vault": mount.Name, "commits": commits})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/vault/diff", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		v, mount, err := eng.ResolveVault(r.URL.Query().Get("vault"))
		if err != nil {
			return err
		}
		sha := r.URL.Query().Get("sha")
		diff, err := v.GitDiff(sha)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"vault": mount.Name, "sha": sha, "diff": diff})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/vault/rollback", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Vault string `json:"vault"`
			SHA   string `json:"sha"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		v, mount, err := eng.ResolveVault(req.Vault)
		if err != nil {
			return err
		}
		if mount.ReadOnly {
			return &core.FleetError{Msg: fmt.Sprintf("vault %q is read-only", mount.Name), Status: http.StatusForbidden}
		}
		commit, err := v.GitRollback(req.SHA)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"vault": mount.Name, "commit": commit})
		return nil
	}))
}

func registerAssistantSandboxRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/assistant/files", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		maxMB := eng.ConfigView().Sandbox.MaxFileMB
		if maxMB <= 0 {
			maxMB = assistant.DefaultSandboxMaxFileMB
		}
		maxLimit := int64(maxMB+1) << 20
		r.Body = http.MaxBytesReader(w, r.Body, maxLimit)
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			return &core.FleetError{Msg: "invalid file upload: " + err.Error(), Status: http.StatusBadRequest}
		}
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()
		ch := cmp.Or(strings.TrimSpace(r.FormValue("channel")), "general")
		topicID := strings.TrimSpace(r.FormValue("topic_id"))
		fh, header, err := r.FormFile("file")
		if err != nil {
			return &core.FleetError{Msg: "multipart field 'file' is required", Status: http.StatusBadRequest}
		}
		defer func() { _ = fh.Close() }()
		rec, err := eng.SaveUploadedFileWithTopic(ch, topicID, header.Filename, header.Header.Get("Content-Type"), fh)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, map[string]any{"file": rec})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/files", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		ch := cmp.Or(strings.TrimSpace(r.URL.Query().Get("channel")), "general")
		files, err := eng.Store().ListChannelFiles(ch, queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"channel": ch, "files": files})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/files/{id}", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		f, fh, err := eng.OpenStoredFile(r.PathValue("id"))
		if err != nil {
			return err
		}
		defer func() { _ = fh.Close() }()
		w.Header().Set("Content-Type", cmp.Or(f.MimeType, "application/octet-stream"))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, no-store")
		disp := "attachment"
		if queryBool(r, "inline") && assistant.IsSafeInlinePreviewMIME(f.MimeType) {
			disp = "inline"
		}
		w.Header().Set("Content-Disposition", mime.FormatMediaType(disp, map[string]string{"filename": f.Name}))
		http.ServeContent(w, r, f.Name, time.Time{}, fh)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/sandbox/reset", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Channel     string `json:"channel"`
			ClearOutput bool   `json:"clear_output"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		ch := cmp.Or(strings.TrimSpace(req.Channel), "general")
		if err := eng.ResetSandbox(r.Context(), ch, req.ClearOutput); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "channel": ch, "clear_output": req.ClearOutput})
		return nil
	}))
	registerAssistantSandboxWorkspaceRoutes(mux, eng, route)
}

func registerAssistantSandboxWorkspaceRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/sandbox/files", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		ch := cmp.Or(strings.TrimSpace(r.URL.Query().Get("channel")), "general")
		topicID := strings.TrimSpace(r.URL.Query().Get("topic_id"))
		listing, err := eng.ListSandboxWorkspace(ch, topicID)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, listing)
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/sandbox/file", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		ch := cmp.Or(strings.TrimSpace(r.URL.Query().Get("channel")), "general")
		relPath := r.URL.Query().Get("path")
		name, mimeType, fh, err := eng.OpenSandboxFile(ch, relPath)
		if err != nil {
			return err
		}
		defer func() { _ = fh.Close() }()
		w.Header().Set("Content-Type", cmp.Or(mimeType, "application/octet-stream"))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, no-store")
		disp := "attachment"
		if queryBool(r, "inline") && assistant.IsSafeInlinePreviewMIME(mimeType) {
			disp = "inline"
		}
		w.Header().Set("Content-Disposition", mime.FormatMediaType(disp, map[string]string{"filename": name}))
		http.ServeContent(w, r, name, time.Time{}, fh)
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/sandbox/file", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		ch := cmp.Or(strings.TrimSpace(r.URL.Query().Get("channel")), "general")
		relPath := r.URL.Query().Get("path")
		if err := eng.DeleteSandboxFile(ch, relPath); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "channel": ch, "path": relPath})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/sandbox/vault-import", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Channel   string `json:"channel"`
			TopicID   string `json:"topic_id"`
			Vault     string `json:"vault"`
			VaultPath string `json:"vault_path"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		ch := cmp.Or(strings.TrimSpace(req.Channel), "general")
		rec, err := eng.ImportVaultFileToSandbox(ch, req.TopicID, req.Vault, req.VaultPath)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, map[string]any{"file": rec})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/sandbox/cleanup", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Channel       string `json:"channel"`
			Scope         string `json:"scope"`
			TopicID       string `json:"topic_id"`
			OlderThanDays int    `json:"older_than_days"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		ch := cmp.Or(strings.TrimSpace(req.Channel), "general")
		scope := cmp.Or(strings.TrimSpace(req.Scope), "stale")
		stats, err := eng.CleanupSandboxWorkspace(ch, scope, req.TopicID, req.OlderThanDays)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":            true,
			"channel":       ch,
			"scope":         scope,
			"removed_files": stats.RemovedFiles,
			"removed_bytes": stats.RemovedBytes,
			"removed_dirs":  stats.RemovedDirs,
		})
		return nil
	}))
}

func writeMCPOAuthCallbackHTML(w http.ResponseWriter, status int, title, detail string, payload map[string]any) {
	payloadJSON, _ := json.Marshal(payload)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>%s</title>
<style>body{font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;max-width:520px;margin:48px auto;padding:0 16px;color:#0f172a;background:#f8fafc;}@media(prefers-color-scheme:dark){body{color:#f1f5f9;background:#0f172a;}.card{background:#1e293b;border-color:#334155;}}.card{background:#fff;border:1px solid #cbd5e1;border-radius:10px;padding:20px;}h2{margin-top:0;font-size:18px;}p{line-height:1.5;word-break:break-word;}</style>
</head><body><div class="card"><h2>%s</h2><p>%s</p><p>You can close this window and return to Fleet Console.</p></div>
<script>(function(){var p=%s;try{if(typeof BroadcastChannel==="function"){var bc=new BroadcastChannel("fleet-mcp-oauth");bc.postMessage(p);bc.close();}}catch(_){}try{if(window.opener){window.opener.postMessage(p,window.location.origin);}}catch(_){}})();</script>
</body></html>`,
		html.EscapeString(title),
		html.EscapeString(title),
		html.EscapeString(detail),
		string(payloadJSON),
	)
}

func registerAssistantMCPRoutes(
	mux *http.ServeMux,
	eng *assistant.Engine,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/assistant/mcp", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		servers, statuses := eng.ListMCPStatuses(r.Context())
		writeJSON(w, http.StatusOK, map[string]any{"servers": servers, "statuses": statuses})
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/mcp/{name}/restart", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		res, err := eng.RestartMCPServer(r.Context(), r.PathValue("name"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/mcp/{name}/oauth/start", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			RedirectURI string `json:"redirect_uri"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := eng.StartMCPOAuth(r.Context(), r.PathValue("name"), req.RedirectURI)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/assistant/mcp/{name}/oauth/exchange", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			State string `json:"state"`
			Code  string `json:"code"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := eng.CompleteMCPOAuth(r.Context(), r.PathValue("name"), req.State, req.Code)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("DELETE /v1/assistant/mcp/{name}/oauth", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		if err := eng.RevokeMCPOAuth(r.PathValue("name")); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("GET /v1/assistant/mcp/oauth/callback", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		if oauthErr := strings.TrimSpace(q.Get("error")); oauthErr != "" {
			detail := cmp.Or(strings.TrimSpace(q.Get("error_description")), oauthErr)
			writeMCPOAuthCallbackHTML(w, http.StatusBadRequest, "MCP OAuth Authorization Failed", detail, map[string]any{
				"type":  "fleet-mcp-oauth-done",
				"ok":    false,
				"error": detail,
			})
			return nil
		}
		res, err := eng.CompleteMCPOAuthByState(r.Context(), q.Get("state"), q.Get("code"))
		if err != nil {
			writeMCPOAuthCallbackHTML(w, http.StatusBadRequest, "MCP OAuth Authorization Failed", err.Error(), map[string]any{
				"type":  "fleet-mcp-oauth-done",
				"ok":    false,
				"error": err.Error(),
			})
			return nil
		}
		detail := fmt.Sprintf("Authorized %s (%d tool(s) ready).", res.ServerName, res.ToolCount)
		if res.TestError != "" {
			detail = fmt.Sprintf("Authorized %s, but handshake test returned: %s", res.ServerName, res.TestError)
		}
		writeMCPOAuthCallbackHTML(w, http.StatusOK, "MCP OAuth Connected", detail, map[string]any{
			"type":       "fleet-mcp-oauth-done",
			"ok":         true,
			"server":     res.ServerName,
			"tool_count": res.ToolCount,
			"test_error": res.TestError,
		})
		return nil
	}))
}
