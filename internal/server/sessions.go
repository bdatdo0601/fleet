package server

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/bdatdo0601/fleet/internal/agents"
	"github.com/bdatdo0601/fleet/internal/core"
	"github.com/bdatdo0601/fleet/internal/registry"
	"github.com/bdatdo0601/fleet/internal/toolplane"
)

func decodedSessionPathParam(r *http.Request) string {
	raw := r.PathValue("id")
	if raw == "" {
		return ""
	}
	if unesc, err := url.PathUnescape(raw); err == nil {
		return unesc
	}
	return raw
}

// visibleSession resolves target and hides sessions that live on another device from non-admin
// callers. It answers 404 (not 403) so a managed device cannot probe which sessions exist.
func visibleSession(fleet *core.Fleet, c *registry.Device, target string) (agents.Session, error) {
	sess, err := fleet.Agents.GetSession(target)
	if err != nil {
		return agents.Session{}, err
	}
	if !core.IsAdmin(c) && sess.Device != c.Name {
		return agents.Session{}, agents.ErrSessionNotFound(target)
	}
	return sess, nil
}

// watchRestrictDevice returns the device a watch target must live on for caller c ("" for admins).
func watchRestrictDevice(c *registry.Device) string {
	if core.IsAdmin(c) {
		return ""
	}
	return c.Name
}

func handleListProviders(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, _ *http.Request, c *registry.Device) error {
		res, err := fleet.ListProviders()
		if err != nil {
			return err
		}
		if !core.IsAdmin(c) {
			nodes := make([]agents.NodeInfo, 0, 1)
			for _, n := range res.Nodes {
				if n.Device == c.Name {
					nodes = append(nodes, n)
				}
			}
			res.Nodes = nodes
			devs := make(map[string]agents.DeviceWorkspace, 1)
			if dc, ok := res.Config.Devices[c.Name]; ok {
				devs[c.Name] = dc
			}
			res.Config.Devices = devs
			defaultDevs := make([]string, 0, 1)
			if slices.Contains(res.Config.DefaultDevices, c.Name) {
				defaultDevs = append(defaultDevs, c.Name)
			}
			res.Config.DefaultDevices = defaultDevs
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}
}

func gateCrossMachineSpawn(ctx context.Context, fleet *core.Fleet, tp *toolplane.Service, caller *registry.Device, req core.SpawnAgentRequest) error {
	if tp == nil || req.Device == "" || caller == nil || req.Device == caller.Name || core.IsAdmin(caller) {
		return nil
	}
	targetProfile := ""
	if fleet.Registry != nil {
		if td, gErr := fleet.Registry.Get(req.Device); gErr == nil && td != nil {
			targetProfile = td.Profile
		}
	}
	grant := ""
	if req.Meta != nil {
		grant = req.Meta["grant"]
	}
	p := principalFromDevice(caller, "", grant)
	dec := tp.EvaluateSecurityGate(ctx, p, "fleet.spawn", map[string]any{
		"device":    req.Device,
		"repo_path": req.RepoPath,
		"prompt":    req.Prompt,
	}, map[string]any{"name": req.Device, "profile": targetProfile})
	if dec.Decision == toolplane.DecisionDeny {
		return &core.FleetError{Msg: dec.Reason, Status: http.StatusForbidden}
	}
	if dec.Decision == toolplane.DecisionAsk {
		apr, aErr := tp.Approvals().Create(toolplane.Approval{
			PrincipalKind: p.Kind,
			PrincipalID:   p.ID,
			Device:        caller.Name,
			ToolID:        "fleet.spawn",
			Pack:          "fleet",
			Summary:       "Cross-machine spawn on " + req.Device,
			Reason:        dec.Reason,
			MatchedRules:  dec.MatchedPolicies,
			JevLabel:      dec.JevLabel,
			JevProb:       dec.JevProb,
			WebOnly:       dec.WebOnly,
		})
		if aErr != nil {
			return aErr
		}
		return &toolplane.ApprovalRequiredError{Approval: apr}
	}
	return nil
}

func registerSessionRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	bridge *AssistantBridge,
	tp *toolplane.Service,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	registerAgentConfigRoutes(mux, fleet, route)
	registerAgentPathRoutes(mux, fleet, route)
	registerSessionWatchRoutes(mux, fleet, bridge, route)
	registerSessionInteractionRoutes(mux, fleet, tp, route)
	registerSessionHandoffRoutes(mux, fleet, route)

	mux.HandleFunc("GET /v1/providers", route(false, handleListProviders(fleet)))

	mux.HandleFunc("GET /v1/sessions", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		q := r.URL.Query()
		inc := strings.ToLower(cmp.Or(q.Get("include_closed"), q.Get("include_stale")))
		deviceFilter := q.Get("device")
		if !core.IsAdmin(c) {
			if d := strings.TrimSpace(deviceFilter); d != "" && d != c.Name {
				writeJSON(w, http.StatusOK, map[string]any{"sessions": []agents.Session{}})
				return nil
			}
			deviceFilter = c.Name
		}
		list, err := fleet.Agents.ListSessions(deviceFilter, q.Get("repo"), q.Get("harness"), q.Get("state"), inc == "1" || inc == "true")
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"sessions": list})
		return nil
	}))

	mux.HandleFunc("POST /v1/sessions/spawn", route(false, func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		var req core.SpawnAgentRequest
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if err := gateCrossMachineSpawn(r.Context(), fleet, tp, caller, req); err != nil {
			return err
		}
		if role := strings.TrimSpace(req.Role); role != "" {
			if req.Meta == nil {
				req.Meta = make(map[string]string)
			}
			req.Meta["role"] = role
		}
		res, err := fleet.SpawnAgent(r.Context(), caller, req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))

	mux.HandleFunc("POST /v1/sessions/close-all", route(false, func(w http.ResponseWriter, r *http.Request, caller *registry.Device) error {
		var req struct {
			Harness string `json:"harness"`
			Device  string `json:"device"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := fleet.KillAllAgents(r.Context(), caller, req.Harness, req.Device)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))

	mux.HandleFunc("GET /v1/sessions/{id}", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		sess, err := visibleSession(fleet, c, decodedSessionPathParam(r))
		if err != nil {
			return err
		}
		detail, err := fleet.Agents.GetSessionDetail(sess.SessionID, queryInt(r, "event_limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"session": detail})
		return nil
	}))

	mux.HandleFunc("POST /v1/sessions/{id}/rename", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Name string `json:"name"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		sid, slug, err := fleet.Agents.RenameSession(c.Name, core.IsAdmin(c), decodedSessionPathParam(r), req.Name)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]string{"session_id": sid, "name": slug})
		return nil
	}))

	mux.HandleFunc("GET /v1/sessions/{id}/events", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var kinds []string
		if raw := strings.TrimSpace(r.URL.Query().Get("kinds")); raw != "" {
			kinds = strings.Split(raw, ",")
		}
		visible, err := visibleSession(fleet, c, decodedSessionPathParam(r))
		if err != nil {
			return err
		}
		sess, evts, err := fleet.Agents.ListSessionEvents(visible.SessionID, kinds, queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"session_id": sess.SessionID, "events": evts})
		return nil
	}))
}

func registerSessionInteractionRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	tp *toolplane.Service,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/sessions/{id}/artifacts", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		visible, err := visibleSession(fleet, c, decodedSessionPathParam(r))
		if err != nil {
			return err
		}
		sess, arts, err := fleet.Agents.ListSessionArtifacts(visible.SessionID)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"session_id": sess.SessionID, "git_diff_stat": sess.GitDiffStat, "artifacts": arts})
		return nil
	}))

	mux.HandleFunc("GET /v1/sessions/{id}/artifacts/read", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		q := r.URL.Query()
		finalOnly := strings.EqualFold(q.Get("final_only"), "true") || q.Get("final_only") == "1"
		res, err := fleet.ReadSessionArtifact(
			r.Context(), c, decodedSessionPathParam(r),
			q.Get("kind"), q.Get("path"), finalOnly, queryInt(r, "last_n"), queryInt(r, "max_chars"),
		)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))

	mux.HandleFunc("GET /v1/sessions/{id}/notes", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		visible, err := visibleSession(fleet, c, decodedSessionPathParam(r))
		if err != nil {
			return err
		}
		sess, notes, err := fleet.Agents.ListSessionNotes(visible.SessionID, queryInt(r, "limit"))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"session_id": sess.SessionID, "notes": notes})
		return nil
	}))

	mux.HandleFunc("POST /v1/sessions/{id}/notes", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Author string `json:"author"`
			Body   string `json:"body"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		target := decodedSessionPathParam(r)
		author := cmp.Or(req.Author, c.Name)
		if !core.IsAdmin(c) {
			if _, err := visibleSession(fleet, c, target); err != nil {
				return err
			}
			author = c.Name
		}
		note, err := fleet.Agents.AddSessionNote(target, author, req.Body)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"note": note})
		return nil
	}))

	registerSessionReplyRoutes(mux, fleet, tp, route)

	mux.HandleFunc("POST /v1/sessions/{id}/close", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		res, err := fleet.KillAgentContext(r.Context(), c, decodedSessionPathParam(r))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))

	registerUsageRoutes(mux, fleet, route)
	registerDeviceHealthRoutes(mux, fleet, route)
}

func registerSessionReplyRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	tp *toolplane.Service,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/sessions/{id}/follow-up", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Message        string `json:"message"`
			Mode           string `json:"mode"`
			From           string `json:"from"`
			Grant          string `json:"grant"`
			IdempotencyKey string `json:"idempotency_key"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		sid := decodedSessionPathParam(r)
		if tp != nil && c != nil && !core.IsAdmin(c) {
			if sess, sErr := fleet.Agents.GetSession(sid); sErr == nil && sess.Device != "" && sess.Device != c.Name {
				targetProfile := ""
				if fleet.Registry != nil {
					if td, gErr := fleet.Registry.Get(sess.Device); gErr == nil && td != nil {
						targetProfile = td.Profile
					}
				}
				p := principalFromDevice(c, "", req.Grant)
				dec := tp.EvaluateSecurityGate(r.Context(), p, "fleet.message", map[string]any{
					"session_id": sid,
					"message":    req.Message,
				}, map[string]any{"name": sess.Device, "profile": targetProfile})
				if dec.Decision == toolplane.DecisionDeny {
					return &core.FleetError{Msg: dec.Reason, Status: http.StatusForbidden}
				}
				if dec.Decision == toolplane.DecisionAsk {
					apr, aErr := tp.Approvals().Create(toolplane.Approval{
						PrincipalKind: p.Kind,
						PrincipalID:   p.ID,
						Device:        c.Name,
						SessionID:     sid,
						ToolID:        "fleet.message",
						Pack:          "fleet",
						Summary:       "Cross-machine follow-up to " + sess.Device,
						Reason:        dec.Reason,
						MatchedRules:  dec.MatchedPolicies,
						JevLabel:      dec.JevLabel,
						JevProb:       dec.JevProb,
						WebOnly:       dec.WebOnly,
					})
					if aErr != nil {
						return aErr
					}
					return &toolplane.ApprovalRequiredError{Approval: apr}
				}
			}
		}
		res, err := fleet.FollowUpSessionIdempotent(r.Context(), c, cmp.Or(req.From, c.Name), sid, req.Message, req.Mode, req.IdempotencyKey)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))

	mux.HandleFunc("POST /v1/sessions/{id}/respond", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req core.RespondPendingRequest
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := fleet.RespondPendingSession(r.Context(), c, cmp.Or(req.From, c.Name), decodedSessionPathParam(r), req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))

	mux.HandleFunc("POST /v1/sessions/{id}/ask", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Question string   `json:"question"`
			Timeout  *float64 `json:"timeout"`
			From     string   `json:"from"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := fleet.AskSession(r.Context(), c, cmp.Or(req.From, c.Name), decodedSessionPathParam(r), req.Question, optFloat(req.Timeout, 30.0))
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
}

func registerDeviceHealthRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/device/health", route(false, func(w http.ResponseWriter, _ *http.Request, c *registry.Device) error {
		if core.IsAdmin(c) {
			list, err := fleet.Agents.ListDeviceHealth()
			if err != nil {
				return err
			}
			writeJSON(w, http.StatusOK, map[string]any{"devices": list})
			return nil
		}
		rep, err := fleet.Agents.GetDeviceHealth(c.Name)
		if err != nil {
			return err
		}
		list := []agents.DeviceHealthReport{}
		if rep != nil {
			list = append(list, *rep)
		}
		writeJSON(w, http.StatusOK, map[string]any{"devices": list})
		return nil
	}))
	mux.HandleFunc("POST /v1/device/health", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req agents.DeviceHealthReport
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		if !core.IsAdmin(c) || strings.TrimSpace(req.Device) == "" {
			req.Device = c.Name
		}
		saved, err := fleet.Agents.UpsertDeviceHealth(req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "health": saved})
		return nil
	}))
}

func registerUsageRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/usage", route(false, func(w http.ResponseWriter, _ *http.Request, c *registry.Device) error {
		list, err := fleet.Agents.ListUsage()
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"usage": filterUsageForCaller(list, c)})
		return nil
	}))
	mux.HandleFunc("POST /v1/usage", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		return handleUsagePost(w, r, fleet, c)
	}))
}

func registerSessionHandoffRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("POST /v1/sessions/handoff", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			SessionID  string `json:"session_id"`
			Harness    string `json:"harness"`
			CWD        string `json:"cwd"`
			Message    string `json:"message"`
			NextStep   string `json:"next_step"`
			Status     string `json:"status"`
			Channel    string `json:"channel"`
			TopicID    string `json:"topic_id"`
			BriefingID string `json:"briefing_id"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		target := strings.TrimSpace(req.SessionID)
		if target == "" {
			resolved, rErr := fleet.Agents.ResolveCallerSession(c.Name, cmp.Or(req.Harness, "claude"), nil, req.CWD)
			if rErr != nil {
				return rErr
			}
			target = resolved
		}
		res, err := fleet.HandoffSession(r.Context(), c, target, core.HandoffRequest{
			Message:    req.Message,
			NextStep:   req.NextStep,
			Status:     req.Status,
			Channel:    req.Channel,
			TopicID:    req.TopicID,
			BriefingID: req.BriefingID,
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))

	mux.HandleFunc("POST /v1/sessions/{id}/handoff", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req core.HandoffRequest
		if err := readJSONBody(w, r, &req); err != nil {
			return err
		}
		res, err := fleet.HandoffSession(r.Context(), c, decodedSessionPathParam(r), req)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
}

func registerAgentConfigRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	var cfgMu sync.Mutex

	mux.HandleFunc("GET /v1/agents/config", route(true, func(w http.ResponseWriter, _ *http.Request, _ *registry.Device) error {
		cfg, err := agents.LoadRoutingConfig(fleet.AgentConfigPath)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"config": cfg})
		return nil
	}))

	mux.HandleFunc("POST /v1/agents/config", route(true, func(w http.ResponseWriter, r *http.Request, _ *registry.Device) error {
		var upd agents.RoutingConfigUpdate
		if err := readJSONBody(w, r, &upd); err != nil {
			return err
		}
		cfgMu.Lock()
		defer cfgMu.Unlock()
		prev, err := agents.LoadRoutingConfig(fleet.AgentConfigPath)
		if err != nil {
			return err
		}
		activeDevs, err := fleet.ActiveDeviceNames()
		if err != nil {
			return err
		}
		next, err := agents.ApplyRoutingUpdate(prev, upd, activeDevs)
		if err != nil {
			return err
		}
		if err := agents.SaveRoutingConfig(fleet.AgentConfigPath, next); err != nil {
			return err
		}
		for dev, dc := range next.Devices {
			if dc.WorkspaceDir != "" {
				_ = fleet.Agents.RecordPath(dev, dc.WorkspaceDir, "", "agent_config", false)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"config": next})
		return nil
	}))
}

func handleListSessionWatches(fleet *core.Fleet) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		q := r.URL.Query()
		watcherDev := strings.TrimSpace(q.Get("watcher_device"))
		watcherSess := strings.TrimSpace(q.Get("watcher"))
		switch {
		case !core.IsAdmin(c):
			watcherDev = c.Name
		case watcherSess == "assistant":
			watcherDev = agents.AssistantDevice
			watcherSess = ""
		}
		watches, err := fleet.Agents.ListWatches(watcherDev, watcherSess, strings.TrimSpace(q.Get("target")))
		if err != nil {
			return err
		}
		if !core.IsAdmin(c) {
			watches = slices.DeleteFunc(watches, func(wt agents.Watch) bool {
				return !strings.EqualFold(wt.TargetDevice, c.Name)
			})
		}
		if watches == nil {
			watches = []agents.Watch{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"watches": watches})
		return nil
	}
}

func validateManagedWatcherSession(fleet *core.Fleet, callerName, watcherSess string) error {
	if strings.HasPrefix(strings.ToLower(watcherSess), "assistant:") {
		return &core.FleetError{Msg: "only admin devices can register assistant watches", Status: http.StatusForbidden}
	}
	if watcherSess == "" {
		return nil
	}
	if detail, dErr := fleet.Agents.GetSessionDetail(watcherSess, 0); dErr == nil {
		if detail.Device != callerName {
			return agents.ErrSessionNotFound(watcherSess)
		}
		return nil
	}
	if devPart, _, hasColon := strings.Cut(watcherSess, ":"); hasColon && devPart != "" && devPart != callerName {
		return agents.ErrSessionNotFound(watcherSess)
	}
	return nil
}

func handleCreateSessionWatch(fleet *core.Fleet, bridge *AssistantBridge) func(http.ResponseWriter, *http.Request, *registry.Device) error {
	return func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var raw struct {
			Harness      string   `json:"harness"`
			CWD          string   `json:"cwd"`
			SessionID    *string  `json:"session_id"`
			Channel      string   `json:"channel"`
			Target       string   `json:"target"`
			TargetDevice string   `json:"target_device"`
			TargetName   string   `json:"target_name"`
			Events       []string `json:"events"`
			Once         bool     `json:"once"`
			AllowPending bool     `json:"allow_pending"`
		}
		if err := readJSONBody(w, r, &raw); err != nil {
			return err
		}
		watcherDev := c.Name
		watcherSess := ""
		if raw.SessionID != nil {
			watcherSess = strings.TrimSpace(*raw.SessionID)
		}
		if !core.IsAdmin(c) {
			if err := validateManagedWatcherSession(fleet, c.Name, watcherSess); err != nil {
				return err
			}
		}
		if raw.Channel != "" && core.IsAdmin(c) {
			watcherDev = agents.AssistantDevice
			watcherSess = agents.AssistantSessionID(raw.Channel)
		} else if watcherSess == "" {
			resolved, rErr := fleet.Agents.ResolveCallerSession(c.Name, cmp.Or(raw.Harness, "claude"), nil, raw.CWD)
			if rErr != nil {
				return rErr
			}
			watcherSess = resolved
		}
		watchEvents := raw.Events
		var explicitPtr *bool
		if raw.Channel != "" && core.IsAdmin(c) && len(watchEvents) == 0 && bridge != nil {
			f := false
			explicitPtr = &f
			watchEvents, _ = bridge.AgentNotifyStates(r.Context())
			if len(watchEvents) == 0 {
				watchEvents = []string{"note"}
			}
		}
		watch, err := fleet.Agents.CreateWatch(agents.CreateWatchParams{
			WatcherDevice:  watcherDev,
			WatcherSession: watcherSess,
			Target:         raw.Target,
			TargetDevice:   raw.TargetDevice,
			TargetName:     raw.TargetName,
			Events:         watchEvents,
			ExplicitEvents: explicitPtr,
			Once:           raw.Once,
			AllowPending:   raw.AllowPending,
			RestrictDevice: watchRestrictDevice(c),
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, map[string]any{"watch": watch})
		return nil
	}
}

func registerSessionWatchRoutes(
	mux *http.ServeMux,
	fleet *core.Fleet,
	bridge *AssistantBridge,
	route func(bool, func(http.ResponseWriter, *http.Request, *registry.Device) error) http.HandlerFunc,
) {
	mux.HandleFunc("GET /v1/sessions/watches", route(false, handleListSessionWatches(fleet)))
	mux.HandleFunc("POST /v1/sessions/watches", route(false, handleCreateSessionWatch(fleet, bridge)))

	mux.HandleFunc("DELETE /v1/sessions/watches/{id}", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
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

	mux.HandleFunc("POST /v1/sessions/watches/wait", route(false, func(w http.ResponseWriter, r *http.Request, c *registry.Device) error {
		var req struct {
			Target         string   `json:"target"`
			TargetDevice   string   `json:"target_device"`
			TargetName     string   `json:"target_name"`
			Events         []string `json:"events"`
			Timeout        *float64 `json:"timeout"`
			IncludeCurrent bool     `json:"include_current"`
			AllowPending   bool     `json:"allow_pending"`
		}
		if err := readJSONBody(w, r, &req); err != nil {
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
			RestrictDevice: watchRestrictDevice(c),
		})
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusOK, res)
		return nil
	}))
}
