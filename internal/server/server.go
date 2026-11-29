// Package server implements `fleet serve`: the lighthouse's mesh-only HTTP API.
package server

import (
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/events"
	"github.com/bdatdo0601/fleet/internal/paths"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/tlsdns"
)

const MaxBody = 256 * 1024

type statusError interface {
	error
	HTTPStatus() int
}

type callerReq struct {
	Harness   string  `json:"harness"`
	CWD       string  `json:"cwd"`
	PID       *int    `json:"pid"`
	SessionID *string `json:"session_id"`
}

func (c callerReq) callerInfo() callerReq { return c }

func decodeCaller[T interface{ callerInfo() callerReq }](r *http.Request, fleet *core.Fleet, dev string) (T, string, error) {
	var req T
	if err := readJSONBody(r, &req); err != nil {
		return req, "", err
	}
	c := req.callerInfo()
	sid, err := fleet.Agents.ResolveCallerSession(dev, c.Harness, c.SessionID, c.CWD, c.PID)
	return req, sid, err
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		http.Error(w, `{"error":"internal encode error"}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func readJSONBody(r *http.Request, dst any) error {
	return readJSONBodyLimit(r, dst, MaxBody)
}

func readJSONBodyLimit(r *http.Request, dst any, maxBytes int64) error {
	if r.ContentLength > maxBytes {
		return &core.FleetError{Msg: "request too large", Status: http.StatusRequestEntityTooLarge}
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return &core.FleetError{Msg: "failed to read body", Status: http.StatusBadRequest}
	}
	if int64(len(data)) > maxBytes {
		return &core.FleetError{Msg: "request too large", Status: http.StatusRequestEntityTooLarge}
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		data = []byte("{}")
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return &core.FleetError{Msg: "invalid JSON", Status: http.StatusBadRequest}
	}
	return nil
}

func clientIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err == nil && host != "" {
		return host
	}
	return remoteAddr
}

func handleError(w http.ResponseWriter, r *http.Request, err error, quiet bool) {
	if se, ok := errors.AsType[statusError](err); ok {
		writeJSON(w, se.HTTPStatus(), map[string]string{"error": se.Error()})
		return
	}
	if !quiet {
		_, _ = fmt.Fprintf(os.Stderr, "%s internal error: %v\n", clientIP(r.RemoteAddr), err)
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error (see serve log)"})
}

func rawAgentTarget(r *http.Request) string {
	rawTarget := strings.TrimPrefix(r.URL.EscapedPath(), "/v1/agents/")
	if target, err := url.PathUnescape(rawTarget); err == nil {
		return target
	}
	return strings.TrimPrefix(r.URL.Path, "/v1/agents/")
}

func optBoolDefaultTrue(p *bool) bool {
	return p == nil || *p
}

func optFloat(p *float64, def float64) float64 {
	if p == nil {
		return def
	}
	return *p
}

func optInt(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

func hostWithoutPort(rawHost string) string {
	if h, _, err := net.SplitHostPort(rawHost); err == nil {
		return strings.Trim(h, "[]")
	}
	return strings.Trim(rawHost, "[]")
}

func allowedRequestHost(rawHost string, fleet *core.Fleet) bool {
	host := strings.ToLower(strings.TrimSpace(hostWithoutPort(rawHost)))
	if host == "" || host == "localhost" {
		return true
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		if addr.IsLoopback() {
			return true
		}
		if meshPrefix, pErr := netip.ParsePrefix(paths.MeshCIDR); pErr == nil && meshPrefix.Contains(addr) {
			return true
		}
	}
	if settings, err := fleet.Settings(); err == nil {
		for _, k := range []string{"lighthouse_host", "lighthouse_lan_ip", "tls_domain"} {
			if v := strings.ToLower(strings.TrimSpace(settings[k])); v != "" && host == v {
				return true
			}
		}
	}
	if lh, err := fleet.Registry.Lighthouse(); err == nil && lh != nil {
		name := strings.ToLower(strings.TrimSpace(lh.Name))
		if name != "" && (host == name || host == name+".local") {
			return true
		}
	}
	return false
}

func checkBrowserOrigin(r *http.Request, fleet *core.Fleet) error {
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
		if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" && sfs != "same-origin" && sfs != "none" {
			return &core.FleetError{Msg: "cross-site request blocked", Status: http.StatusForbidden}
		}
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
			return &core.FleetError{Msg: "cross-origin request blocked", Status: http.StatusForbidden}
		}
	}
	if !allowedRequestHost(r.Host, fleet) {
		return &core.FleetError{Msg: "disallowed Host header", Status: http.StatusForbidden}
	}
	return nil
}

func hasEdgeProxyHeaders(r *http.Request) bool {
	return len(r.Header.Values(tlsdns.HeaderEdgeToken)) > 0 ||
		len(r.Header.Values(tlsdns.HeaderClientIP)) > 0 ||
		len(r.Header.Values("X-Forwarded-Proto")) > 0
}

func resolvePeerIP(r *http.Request, edgeToken string) (string, error) {
	raw := clientIP(r.RemoteAddr)
	addr, err := netip.ParseAddr(raw)
	if err != nil || !addr.Unmap().IsLoopback() {
		if err == nil && addr.IsValid() {
			return addr.Unmap().String(), nil
		}
		return raw, nil
	}
	if !hasEdgeProxyHeaders(r) {
		return addr.Unmap().String(), nil
	}
	if edgeToken == "" {
		return "", &core.FleetError{Msg: "edge proxy token is not configured", Status: http.StatusForbidden}
	}
	gotTok := r.Header.Get(tlsdns.HeaderEdgeToken)
	if len(gotTok) != len(edgeToken) || subtle.ConstantTimeCompare([]byte(gotTok), []byte(edgeToken)) != 1 {
		return "", &core.FleetError{Msg: "invalid edge proxy token", Status: http.StatusForbidden}
	}
	fwd := strings.TrimSpace(r.Header.Get(tlsdns.HeaderClientIP))
	fwdAddr, fErr := netip.ParseAddr(fwd)
	if fErr != nil || !fwdAddr.IsValid() {
		return "", &core.FleetError{Msg: "invalid forwarded client IP", Status: http.StatusForbidden}
	}
	return fwdAddr.Unmap().String(), nil
}

func makeAuthRoute(fleet *core.Fleet, quiet bool) func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
	return func(adminOnly bool, fn func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("X-Frame-Options", "DENY")
			w.Header().Set("Referrer-Policy", "no-referrer")

			peerIP, err := resolvePeerIP(r, fleet.EdgeToken)
			if err != nil {
				handleError(w, r, err, quiet)
				return
			}
			if !quiet {
				_, _ = fmt.Fprintf(os.Stderr, "%s %s %s\n", peerIP, r.Method, r.URL.RequestURI())
			}
			caller, err := fleet.Identify(peerIP)
			if err != nil {
				handleError(w, r, err, quiet)
				return
			}
			if caller == nil {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": "not a member of this fleet"})
				return
			}
			if adminOnly && !core.IsAdmin(caller) {
				writeJSON(w, http.StatusForbidden, map[string]string{"error": fmt.Sprintf("%s is not an admin device", caller.Name)})
				return
			}
			if err := checkBrowserOrigin(r, fleet); err != nil {
				handleError(w, r, err, quiet)
				return
			}
			if err := fn(w, r, caller); err != nil && !errors.Is(err, context.Canceled) {
				handleError(w, r, err, quiet)
			}
		}
	}
}

func registerDeviceRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/devices", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		devs, err := fleet.List()
		if err != nil {
			return err
		}
		caID, err := fleet.CAID()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"devices": devs, "ca_id": caID})
		return nil
	}))
	mux.HandleFunc("POST /v1/approve", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req core.ApproveOpts
		if err := readJSONBody(r, &req); err != nil {
			return err
		}
		res, err := fleet.Approve(req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/revoke", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Name string `json:"name"`
		}
		if err := readJSONBody(r, &req); err != nil {
			return err
		}
		if err := fleet.Revoke(req.Name); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}))
	mux.HandleFunc("POST /v1/set-group", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Name       string `json:"name"`
			Group      string `json:"group"`
			Passphrase string `json:"passphrase"`
		}
		if err := readJSONBody(r, &req); err != nil {
			return err
		}
		res, err := fleet.SetGroup(req.Name, req.Group, req.Passphrase)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/set-profile", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var req struct {
			Name    string `json:"name"`
			Profile string `json:"profile"`
		}
		if err := readJSONBody(r, &req); err != nil {
			return err
		}
		dev, err := fleet.SetProfile(req.Name, req.Profile)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"name":    dev.Name,
			"profile": dev.Profile,
			"group":   dev.Grp,
			"kind":    dev.Kind,
		})
		return nil
	}))
}

// NewHandler returns the HTTP handler for the lighthouse API.
// Watchdogs and an optional *tlsdns.Manager may be passed via extras.
func NewHandler(fleet *core.Fleet, quiet bool, extras ...any) http.Handler {
	var watchdog *NebulaWatchdog
	var tlsMgr *tlsdns.Manager
	for _, x := range extras {
		switch v := x.(type) {
		case *NebulaWatchdog:
			if v != nil {
				watchdog = v
			}
		case *tlsdns.Manager:
			if v != nil {
				tlsMgr = v
			}
		}
	}
	startedAt := time.Now().UTC()
	mux := http.NewServeMux()
	route := makeAuthRoute(fleet, quiet)

	mux.HandleFunc("GET /v1/sync", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		q := r.URL.Query()
		res, err := fleet.Sync(c, r.Header.Get("X-Fleet-Client"), q.Get("os"), q.Get("arch"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("GET /v1/binary", route(false, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		binPath, shaHex, ver, err := fleet.BinaryForPlatform(q.Get("os"), q.Get("arch"))
		if err != nil {
			return err
		}
		f, err := os.Open(binPath)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		info, err := f.Stat()
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Fleet-SHA256", shaHex)
		if ver != "" {
			w.Header().Set("X-Fleet-Version", ver)
		}
		http.ServeContent(w, r, filepath.Base(binPath), info.ModTime(), f)
		return nil
	}))

	registerAgentRoutes(mux, fleet, route)
	registerAgentJobRoutes(mux, fleet, route)
	registerMemoryRoutes(mux, fleet, route)
	registerSlackerRoutes(mux, fleet, route)
	registerAssistantRoutes(mux, fleet, route)
	registerEventRoutes(mux, fleet, route)
	registerPersonalRoutes(mux, fleet, route)
	registerAdminRoutes(mux, fleet, startedAt, watchdog, tlsMgr, route)
	registerWebRoutes(mux, route)
	registerDeviceRoutes(mux, fleet, route)

	mux.HandleFunc("/", route(false, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return nil
	}))
	return mux
}

func registerAgentRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/agents", route(false, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		inc := strings.ToLower(q.Get("include_stale"))
		list, err := fleet.Agents.ListSessions(q.Get("device"), q.Get("repo"), q.Get("harness"), q.Get("state"), inc == "1" || inc == "true")
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"agents": list})
		return nil
	}))
	mux.HandleFunc("GET /v1/agents/{target...}", route(false, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		detail, err := fleet.Agents.GetSession(rawAgentTarget(r))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"agent": detail})
		return nil
	}))
	mux.HandleFunc("POST /v1/agents/heartbeat", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req agents.HeartbeatParams
		if err := readJSONBody(r, &req); err != nil {
			return err
		}
		req.Device = c.Name
		if req.Harness == "" {
			req.Harness = "claude"
		}
		if req.State == "" {
			req.State = "working"
		}
		res, err := fleet.Agents.Heartbeat(req)
		if err != nil {
			return err
		}
		if req.IncludeMemory && fleet.Memory != nil {
			if ctxRes, mErr := fleet.Memory.RenderContext(cmp.Or(req.MemoryRepo, req.Repo), c.Name); mErr == nil {
				res.MemoryContext = ctxRes.Rendered
			}
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/agents/deregister", route(false, handleAgentDeregister(fleet)))
	registerAgentMessageRoutes(mux, fleet, route)
	registerAgentWatchRoutes(mux, fleet, route)
	registerAgentPathRoutes(mux, fleet, route)
}

func handleAgentDeregister(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			SessionID *string `json:"session_id"`
			Harness   *string `json:"harness"`
			PID       *int    `json:"pid"`
		}
		if err := readJSONBody(r, &req); err != nil {
			return err
		}
		if core.IsAdmin(c) && req.SessionID != nil && *req.SessionID != "" && !strings.HasPrefix(*req.SessionID, c.Name+":") {
			if _, err := fleet.Agents.DeregisterAnyWithInfo(*req.SessionID); err != nil {
				return err
			}
			writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
			return nil
		}
		if _, err := fleet.Agents.DeregisterWithInfo(c.Name, req.SessionID, req.Harness, req.PID); err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
		return nil
	}
}

func registerAgentMessageRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/agents/messages", route(false, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		q := r.URL.Query()
		msgs, err := fleet.Agents.ListMessages(q.Get("session"), q.Get("thread"), q.Get("device"), queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"messages": msgs})
		return nil
	}))
	mux.HandleFunc("POST /v1/agents/messages", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		return handleAgentMessagesPost(w, r, fleet, c.Name)
	}))
	mux.HandleFunc("POST /v1/agents/send", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		req, fromSID, err := decodeCaller[struct {
			callerReq
			To       string  `json:"to"`
			Body     string  `json:"body"`
			ThreadID *string `json:"thread_id"`
			ReplyTo  *int64  `json:"reply_to"`
		}](r, fleet, c.Name)
		if err != nil {
			return err
		}
		known, err := fleet.ActiveDeviceNames()
		if err != nil {
			return err
		}
		res, err := fleet.Agents.SendMessageWithReport(c.Name, fromSID, req.To, req.Body, req.ThreadID, req.ReplyTo, known)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
	mux.HandleFunc("POST /v1/agents/inbox", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		req, sid, err := decodeCaller[struct {
			callerReq
			UnreadOnly *bool `json:"unread_only"`
			MarkRead   *bool `json:"mark_read"`
		}](r, fleet, c.Name)
		if err != nil {
			return err
		}
		msgs, err := fleet.Agents.FetchInbox(c.Name, sid, optBoolDefaultTrue(req.UnreadOnly), optBoolDefaultTrue(req.MarkRead), 50)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"session_id": sid, "messages": msgs})
		return nil
	}))
	mux.HandleFunc("POST /v1/agents/ask", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		return handleAgentAsk(w, r, fleet, c.Name)
	}))
	mux.HandleFunc("POST /v1/agents/wait", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		return handleAgentWait(w, r, fleet, c.Name)
	}))
	mux.HandleFunc("POST /v1/agents/wait-harness", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		return handleAgentWaitHarness(w, r, fleet, c.Name)
	}))
	mux.HandleFunc("POST /v1/agents/ack", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		req, sid, err := decodeCaller[struct {
			callerReq
			MessageIDs *[]int64 `json:"message_ids"`
		}](r, fleet, c.Name)
		if err != nil {
			return err
		}
		if req.MessageIDs == nil {
			return &agents.AgentError{Msg: "message_ids list is required", Status: 400}
		}
		acked, err := fleet.Agents.AckMessages(c.Name, sid, *req.MessageIDs)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "acked": acked})
		return nil
	}))
	mux.HandleFunc("POST /v1/agents/rename", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		return handleAgentRename(w, r, fleet, c)
	}))
	mux.HandleFunc("GET /v1/usage", route(false, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		list, err := fleet.Agents.ListUsage()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"usage": list})
		return nil
	}))
	mux.HandleFunc("POST /v1/usage", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		return handleUsagePost(w, r, fleet, c)
	}))
}

func registerAgentWatchRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/agents/watches", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		q := r.URL.Query()
		watcherDev := strings.TrimSpace(q.Get("watcher_device"))
		watcherSess := strings.TrimSpace(q.Get("watcher"))
		if watcherSess == "assistant" {
			watcherDev = agents.AssistantDevice
			watcherSess = ""
		} else if watcherDev == "" && !core.IsAdmin(c) {
			watcherDev = c.Name
		}
		watches, err := fleet.Agents.ListWatches(watcherDev, watcherSess, strings.TrimSpace(q.Get("target")))
		if err != nil {
			return err
		}
		if watches == nil {
			watches = []agents.Watch{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"watches": watches})
		return nil
	}))
	mux.HandleFunc("POST /v1/agents/watch", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		return handleAgentWatchCreate(w, r, fleet, c.Name)
	}))
	mux.HandleFunc("DELETE /v1/agents/watch", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		q := r.URL.Query()
		removed, err := fleet.Agents.DeleteWatch(c.Name, core.IsAdmin(c), q.Get("id"), q.Get("session_id"), q.Get("target"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
		return nil
	}))
	mux.HandleFunc("POST /v1/agents/watch-wait", route(false, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		return handleAgentWatchWait(w, r, fleet)
	}))
	mux.HandleFunc("POST /v1/agents/watches", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var raw struct {
			Harness      string   `json:"harness"`
			CWD          string   `json:"cwd"`
			PID          *int     `json:"pid"`
			SessionID    *string  `json:"session_id"`
			Channel      string   `json:"channel"`
			Target       string   `json:"target"`
			TargetDevice string   `json:"target_device"`
			TargetName   string   `json:"target_name"`
			Events       []string `json:"events"`
			Once         bool     `json:"once"`
			AllowPending bool     `json:"allow_pending"`
		}
		if err := readJSONBody(r, &raw); err != nil {
			return err
		}
		watcherDev := c.Name
		watcherSess := ""
		if raw.SessionID != nil {
			watcherSess = strings.TrimSpace(*raw.SessionID)
		}
		if raw.Channel != "" && core.IsAdmin(c) {
			watcherDev = agents.AssistantDevice
			watcherSess = agents.AssistantSessionID(raw.Channel)
		} else if watcherSess == "" {
			resolved, rErr := fleet.Agents.ResolveCallerSession(c.Name, cmp.Or(raw.Harness, "claude"), nil, raw.CWD, raw.PID)
			if rErr != nil {
				return rErr
			}
			watcherSess = resolved
		}
		watch, err := fleet.Agents.CreateWatch(agents.CreateWatchParams{
			WatcherDevice:  watcherDev,
			WatcherSession: watcherSess,
			Target:         raw.Target,
			TargetDevice:   raw.TargetDevice,
			TargetName:     raw.TargetName,
			Events:         raw.Events,
			Once:           raw.Once,
			AllowPending:   raw.AllowPending,
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"watch": watch})
		return nil
	}))
	mux.HandleFunc("DELETE /v1/agents/watches/{id}", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		id := strings.TrimSpace(r.PathValue("id"))
		if id == "by-target" {
			id = ""
		}
		deleted, err := fleet.Agents.DeleteWatch(c.Name, core.IsAdmin(c), id, r.URL.Query().Get("watcher"), r.URL.Query().Get("target"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": deleted})
		return nil
	}))
}

func handleUsagePost(w http.ResponseWriter, r *http.Request, fleet *core.Fleet, caller *registry.Device) error {
	var raw json.RawMessage
	if err := readJSONBody(r, &raw); err != nil {
		return err
	}
	var batch struct {
		Usage []agents.HarnessUsage `json:"usage"`
	}
	if err := json.Unmarshal(raw, &batch); err != nil {
		return &core.FleetError{Msg: "invalid usage JSON", Status: http.StatusBadRequest}
	}
	items := batch.Usage
	if items == nil {
		var single agents.HarnessUsage
		if err := json.Unmarshal(raw, &single); err != nil {
			return &core.FleetError{Msg: "invalid usage JSON", Status: http.StatusBadRequest}
		}
		if single.Harness == "" {
			return &core.FleetError{Msg: "harness or usage list is required", Status: http.StatusBadRequest}
		}
		items = []agents.HarnessUsage{single}
	}
	isAdmin := core.IsAdmin(caller)
	for _, u := range items {
		if !isAdmin || u.Device == "" {
			u.Device = caller.Name
		}
		if _, err := fleet.Agents.UpsertUsage(u); err != nil {
			return err
		}
	}
	list, err := fleet.Agents.ListUsage()
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"usage": list})
	return nil
}

func handleAgentMessagesPost(w http.ResponseWriter, r *http.Request, fleet *core.Fleet, dev string) error {
	var req struct {
		To       string  `json:"to"`
		Body     string  `json:"body"`
		ThreadID *string `json:"thread_id"`
		ReplyTo  *int64  `json:"reply_to"`
	}
	if err := readJSONBody(r, &req); err != nil {
		return err
	}
	known, err := fleet.ActiveDeviceNames()
	if err != nil {
		return err
	}
	res, err := fleet.Agents.SendMessageWithReport(dev, dev+":web:ui", req.To, req.Body, req.ThreadID, req.ReplyTo, known)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

func handleAgentRename(w http.ResponseWriter, r *http.Request, fleet *core.Fleet, c *registry.Device) error {
	var req struct {
		callerReq
		Name string `json:"name"`
	}
	if err := readJSONBody(r, &req); err != nil {
		return err
	}
	if core.IsAdmin(c) && req.SessionID != nil && *req.SessionID != "" && !strings.HasPrefix(*req.SessionID, c.Name+":") {
		slug, err := fleet.Agents.RenameSessionAny(*req.SessionID, req.Name)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]string{"session_id": *req.SessionID, "name": slug})
		return nil
	}
	sid, err := fleet.Agents.ResolveCallerSession(c.Name, req.Harness, req.SessionID, req.CWD, req.PID)
	if err != nil {
		return err
	}
	slug, err := fleet.Agents.RenameSession(c.Name, sid, req.Name)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]string{"session_id": sid, "name": slug})
	return nil
}

func handleAgentAsk(w http.ResponseWriter, r *http.Request, fleet *core.Fleet, dev string) error {
	req, fromSID, err := decodeCaller[struct {
		callerReq
		To         string   `json:"to"`
		Body       string   `json:"body"`
		Timeout    *float64 `json:"timeout"`
		WaitIfIdle bool     `json:"wait_if_idle"`
	}](r, fleet, dev)
	if err != nil {
		return err
	}
	known, err := fleet.ActiveDeviceNames()
	if err != nil {
		return err
	}
	res, err := fleet.Agents.Ask(r.Context(), agents.AskParams{
		Device: dev, FromSession: fromSID, To: req.To, Body: req.Body,
		Timeout: optFloat(req.Timeout, 30.0), WaitIfIdle: req.WaitIfIdle, KnownDevices: known,
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

func handleAgentWait(w http.ResponseWriter, r *http.Request, fleet *core.Fleet, dev string) error {
	req, sid, err := decodeCaller[struct {
		callerReq
		Timeout       *float64 `json:"timeout"`
		MarkRead      *bool    `json:"mark_read"`
		Limit         *int     `json:"limit"`
		RequireFullID bool     `json:"require_full_id"`
	}](r, fleet, dev)
	if err != nil {
		return err
	}
	res, err := fleet.Agents.WaitForMessages(r.Context(), agents.WaitParams{
		Device: dev, SessionID: sid, Timeout: optFloat(req.Timeout, 55.0),
		MarkRead: optBoolDefaultTrue(req.MarkRead), Limit: optInt(req.Limit, 50), RequireFullID: req.RequireFullID,
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

func handleAgentWaitHarness(w http.ResponseWriter, r *http.Request, fleet *core.Fleet, dev string) error {
	var req struct {
		Harness       string   `json:"harness"`
		Timeout       *float64 `json:"timeout"`
		MarkRead      *bool    `json:"mark_read"`
		Limit         *int     `json:"limit"`
		RequireFullID bool     `json:"require_full_id"`
		ExcludeIDs    []string `json:"exclude_ids"`
	}
	if err := readJSONBody(r, &req); err != nil {
		return err
	}
	res, err := fleet.Agents.WaitForHarnessMessages(r.Context(), agents.HarnessWaitParams{
		Device:        dev,
		Harness:       req.Harness,
		Timeout:       optFloat(req.Timeout, 55.0),
		MarkRead:      req.MarkRead != nil && *req.MarkRead,
		Limit:         optInt(req.Limit, 50),
		RequireFullID: req.RequireFullID,
		ExcludeIDs:    req.ExcludeIDs,
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

func handleAgentWatchCreate(w http.ResponseWriter, r *http.Request, fleet *core.Fleet, dev string) error {
	req, watcherSID, err := decodeCaller[struct {
		callerReq
		Target       string   `json:"target"`
		TargetDevice string   `json:"target_device"`
		TargetName   string   `json:"target_name"`
		Events       []string `json:"events"`
		Once         bool     `json:"once"`
		AllowPending bool     `json:"allow_pending"`
	}](r, fleet, dev)
	if err != nil {
		return err
	}
	watch, err := fleet.Agents.CreateWatch(agents.CreateWatchParams{
		WatcherDevice:  dev,
		WatcherSession: watcherSID,
		Target:         req.Target,
		TargetDevice:   req.TargetDevice,
		TargetName:     req.TargetName,
		Events:         req.Events,
		Once:           req.Once,
		AllowPending:   req.AllowPending,
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"watch": watch})
	return nil
}

func handleAgentWatchWait(w http.ResponseWriter, r *http.Request, fleet *core.Fleet) error {
	var req struct {
		Target         string   `json:"target"`
		TargetDevice   string   `json:"target_device"`
		TargetName     string   `json:"target_name"`
		Events         []string `json:"events"`
		Timeout        *float64 `json:"timeout"`
		IncludeCurrent bool     `json:"include_current"`
		AllowPending   bool     `json:"allow_pending"`
	}
	if err := readJSONBody(r, &req); err != nil {
		return err
	}
	res, err := fleet.Agents.WaitForSessionEvent(r.Context(), agents.WatchWaitParams{
		Target:         req.Target,
		TargetDevice:   req.TargetDevice,
		TargetName:     req.TargetName,
		Events:         req.Events,
		Timeout:        optFloat(req.Timeout, 55.0),
		IncludeCurrent: req.IncludeCurrent,
		AllowPending:   req.AllowPending,
	})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, res)
	return nil
}

// NewServer constructs an *http.Server configured with safe mesh timeouts.
// WriteTimeout is intentionally omitted so long-poll /v1/agents/wait and /v1/agents/ask
// requests can stay open up to 120 seconds.
func NewServer(fleet *core.Fleet, addr string, quiet bool, extras ...any) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           NewHandler(fleet, quiet, extras...),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    64 * 1024,
	}
}

// Serve runs the lighthouse HTTP API server until SIGINT or SIGTERM.
func Serve(port int, host string) error {
	if host == "" {
		host = "0.0.0.0"
	}
	fleet, err := core.Open("")
	if err != nil {
		return err
	}
	defer func() { _ = fleet.Close() }()

	tok, err := tlsdns.EnsureEdgeToken(fleet.Root)
	if err != nil {
		return fmt.Errorf("ensure edge token: %w", err)
	}
	fleet.EdgeToken = tok

	addr := fmt.Sprintf("%s:%d", host, port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	watchdog := NewNebulaWatchdog(fleet.Root)
	watchdog.OnTrigger = func(reason string) {
		if fleet.Events == nil {
			return
		}
		_, _, _ = fleet.Events.Publish(events.Event{
			Type:      "infra.nebula_restart",
			Severity:  "warn",
			Source:    "infra",
			Subject:   "nebula",
			DedupeKey: fmt.Sprintf("nebula-restart:%d", time.Now().UTC().Unix()/60),
			Title:     "Nebula relay restart queued",
			Summary:   reason,
			Payload:   map[string]any{"reason": reason},
		})
	}
	tlsMgr := tlsdns.NewManager(fleet.Root, fleet.TLSConfig, tlsdns.ACMEDeps{
		Logf: func(format string, args ...any) {
			_, _ = fmt.Fprintf(os.Stderr, format+"\n", args...)
		},
		OnRenewalResult: func(domain string, renewed bool, cert tlsdns.CertStatus, rErr error) {
			if fleet.Events == nil {
				return
			}
			if rErr != nil {
				_, _, _ = fleet.Events.Publish(events.Event{
					Type:      "infra.tls_error",
					Severity:  "error",
					Source:    "infra",
					Subject:   domain,
					DedupeKey: fmt.Sprintf("tls-err:%s:%s", domain, time.Now().UTC().Format("2006-01-02")),
					Title:     "TLS certificate renewal failed: " + domain,
					Summary:   rErr.Error(),
					Payload:   map[string]any{"domain": domain, "error": rErr.Error()},
				})
				return
			}
			if renewed {
				_, _, _ = fleet.Events.Publish(events.Event{
					Type:      "infra.tls_renewed",
					Severity:  "info",
					Source:    "infra",
					Subject:   domain,
					DedupeKey: fmt.Sprintf("tls-renewed:%s:%s", domain, cert.NotAfter),
					Title:     "TLS certificate renewed: " + domain,
					Summary:   fmt.Sprintf("Valid until %s (%d days remaining)", cert.NotAfter, cert.DaysRemaining),
					Payload:   map[string]any{"domain": domain, "not_after": cert.NotAfter},
				})
			}
		},
	})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := NewServer(fleet, addr, false, watchdog, tlsMgr)
	_, _ = fmt.Fprintf(os.Stderr, "fleet serve listening on %s\n", addr)

	watchdog.Start(ctx)
	defer watchdog.Stop()
	tlsMgr.Start(ctx)
	defer tlsMgr.Stop()
	if fleet.Curator != nil {
		fleet.Curator.Start(ctx)
		defer fleet.Curator.Stop()
	}
	if fleet.Embedder != nil {
		fleet.Embedder.Start(ctx)
		defer fleet.Embedder.Stop()
	}
	if fleet.Assistant != nil {
		fleet.Assistant.Start(ctx)
		defer fleet.Assistant.Stop()
	}

	return serveUntilCanceled(ctx, srv, ln)
}

func serveUntilCanceled(ctx context.Context, srv *http.Server, ln net.Listener) error {
	srv.BaseContext = func(net.Listener) context.Context { return ctx }

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutCtx); err != nil {
			_ = srv.Close()
		}
		return <-errCh
	case err := <-errCh:
		return err
	}
}
