package assistant

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/bdatdo0601/fleet/internal/memory"
)

func (e *Engine) dispatchFleetTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if e.deps == nil {
		return nil, newErr("fleet dependencies unavailable", http.StatusServiceUnavailable)
	}
	if res, handled, err := e.dispatchFleetSessionTool(ctx, name, args, rawArgs, tctx); handled {
		return res, err
	}
	return e.dispatchFleetAuxTool(ctx, name, args, rawArgs, tctx)
}

func fleetTargetArg(args map[string]any, primary string) string {
	return cmp.Or(
		strArg(args, primary),
		strArg(args, "agent_id"),
		strArg(args, "session_id"),
		strArg(args, "to"),
		strArg(args, "target"),
	)
}

func (e *Engine) dispatchFleetSessionTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, bool, error) {
	switch name {
	case "fleet_providers":
		res, err := e.deps.ListProviders()
		return res, true, err
	case "fleet_list_agents":
		res, err := e.deps.ListAgents(strArg(args, "device"), strArg(args, "repo"), strArg(args, "harness"), strArg(args, "state"), boolArg(args, "include_stale"))
		return res, true, err
	case "fleet_inspect_agent":
		res, err := e.deps.InspectAgent(fleetTargetArg(args, "agent_id"))
		return res, true, err
	case "fleet_session_events":
		res, err := e.deps.ListSessionEvents(fleetTargetArg(args, "agent_id"), strSliceArg(args, "kinds"), intArg(args, "limit", 30))
		return res, true, err
	case "fleet_session_artifacts":
		return e.execFleetSessionArtifactsTool(ctx, args)
	case "fleet_session_note":
		return e.execFleetSessionNoteTool(args, tctx)
	case "fleet_agent_transcript":
		res, err := e.deps.FetchAgentTranscript(ctx, AgentTranscriptRequest{
			Target:    fleetTargetArg(args, "agent_id"),
			LastN:     intArg(args, "last_n", 0),
			Offset:    intArg(args, "offset", 0),
			Limit:     intArg(args, "limit", 0),
			Roles:     strSliceArg(args, "roles"),
			MaxChars:  intArg(args, "max_chars", 48000),
			FinalOnly: boolArg(args, "final_only"),
		})
		return res, true, err
	case "fleet_follow_up":
		if isUntrustedEventTurn(tctx) {
			return nil, true, newErr("fleet_follow_up is forbidden during event-triggered turns", http.StatusForbidden)
		}
		res, err := e.deps.FollowUpAgent(ctx, tctx.ChannelID, fleetTargetArg(args, "to"), strArg(args, "message"), strArg(args, "mode"))
		return res, true, err
	case "fleet_respond_agent":
		res, err := e.execFleetRespondTool(ctx, args, rawArgs, tctx)
		return res, true, err
	case "fleet_ask_agent":
		if isUntrustedEventTurn(tctx) {
			return nil, true, newErr("fleet_ask_agent is forbidden during event-triggered turns", http.StatusForbidden)
		}
		res, err := e.deps.AskAgent(ctx, tctx.ChannelID, fleetTargetArg(args, "to"), strArg(args, "question"), float64(intArg(args, "timeout_sec", 30)))
		return res, true, err
	case "fleet_watch_agent":
		res, err := e.execFleetWatchTool(args, tctx)
		return res, true, err
	case "fleet_spawn_agent":
		res, err := e.execFleetSpawnTool(ctx, args, rawArgs, tctx)
		return res, true, err
	case "fleet_kill_agent":
		res, err := e.execFleetKillTool(ctx, args, rawArgs, tctx)
		return res, true, err
	default:
		return nil, false, nil
	}
}

func (e *Engine) execFleetSessionArtifactsTool(ctx context.Context, args map[string]any) (any, bool, error) {
	target := fleetTargetArg(args, "agent_id")
	kind := strArg(args, "kind")
	if kind == "" && strArg(args, "path") == "" && !boolArg(args, "final_only") && intArg(args, "last_n", 0) == 0 {
		res, err := e.deps.ListSessionArtifacts(target)
		return res, true, err
	}
	res, err := e.deps.ReadSessionArtifact(ctx, target, cmp.Or(kind, "artifact"), strArg(args, "path"), boolArg(args, "final_only"), intArg(args, "last_n", 0), intArg(args, "max_chars", 0))
	return res, true, err
}

func (e *Engine) execFleetSessionNoteTool(args map[string]any, tctx *toolExecContext) (any, bool, error) {
	target := fleetTargetArg(args, "agent_id")
	body := strArg(args, "body")
	action := strings.ToLower(cmp.Or(strArg(args, "action"), ""))
	if action == "add" || (action == "" && body != "") {
		res, err := e.deps.AddSessionNote(target, "assistant:"+cmp.Or(tctx.ChannelID, "general"), body)
		return res, true, err
	}
	res, err := e.deps.ListSessionNotes(target, intArg(args, "limit", 30))
	return res, true, err
}

func (e *Engine) dispatchFleetMemoryTool(name string, args map[string]any, tctx *toolExecContext) (any, bool, error) {
	switch name {
	case "fleet_memory_link":
		if isUntrustedEventTurn(tctx) {
			return nil, true, newErr("fleet_memory_link is forbidden during event-triggered turns", http.StatusForbidden)
		}
		v2, ok := e.deps.(MemoryV2Deps)
		if !ok {
			return nil, true, newErr("memory graph unavailable", http.StatusServiceUnavailable)
		}
		res, err := v2.MemoryAddEdge(strArg(args, "src_scope"), strArg(args, "src_key"), strArg(args, "rel"), strArg(args, "dst_scope"), strArg(args, "dst_key"), strArg(args, "reason"))
		return res, true, err
	case "fleet_memory_feedback":
		v2, ok := e.deps.(MemoryV2Deps)
		if !ok {
			return nil, true, newErr("memory feedback unavailable", http.StatusServiceUnavailable)
		}
		res, err := v2.MemoryRecordUsage(memory.UsageParams{
			Scope:   strArg(args, "scope"),
			Key:     strArg(args, "key"),
			TopicID: tctxTopicID(tctx),
			Mode:    "manual",
			Outcome: strArg(args, "outcome"),
			Note:    strArg(args, "note"),
		})
		return res, true, err
	case "fleet_memory_graph":
		v2, ok := e.deps.(MemoryV2Deps)
		if !ok {
			return nil, true, newErr("memory graph unavailable", http.StatusServiceUnavailable)
		}
		res, err := v2.MemoryGetGraph(memory.GraphFilter{
			Scope:          strArg(args, "scope"),
			Kind:           strArg(args, "kind"),
			Rel:            strArg(args, "rel"),
			CenterScope:    strArg(args, "center_scope"),
			CenterKey:      strArg(args, "center_key"),
			MaxHops:        intArg(args, "max_hops", 2),
			IncludeDormant: boolArg(args, "include_dormant"),
			Limit:          intArg(args, "limit", 60),
		})
		return res, true, err
	case "fleet_memory_search":
		if v2, ok := e.deps.(MemoryV2Deps); ok {
			if pol, err := v2.MemoryPolicy(); err == nil && (!pol.Enabled || !pol.AgentReadEnabled) {
				return map[string]any{"read_disabled": true, "memories": []any{}}, true, nil
			}
		}
		res, err := e.deps.MemorySearch(strArg(args, "query"), cmp.Or(strArg(args, "scope"), "all"), strArg(args, "kind"), strArg(args, "tier"), intArg(args, "limit", 20))
		return res, true, err
	case "fleet_memory_get":
		if v2, ok := e.deps.(MemoryV2Deps); ok {
			if pol, err := v2.MemoryPolicy(); err == nil && (!pol.Enabled || !pol.AgentReadEnabled) {
				return map[string]any{"read_disabled": true}, true, nil
			}
		}
		res, err := e.deps.MemoryGet(strArg(args, "scope"), strArg(args, "key"))
		return res, true, err
	case "fleet_memory_set":
		if isUntrustedEventTurn(tctx) {
			return nil, true, newErr("fleet_memory_set is forbidden during event-triggered turns", http.StatusForbidden)
		}
		res, err := e.deps.MemorySet(strArg(args, "scope"), strArg(args, "key"), strArg(args, "kind"), strArg(args, "tier"), strArg(args, "summary"), strArg(args, "body"))
		return res, true, err
	default:
		return nil, false, nil
	}
}

func (e *Engine) dispatchFleetAuxTool(ctx context.Context, name string, args map[string]any, _ string, tctx *toolExecContext) (any, error) {
	if res, handled, err := e.dispatchFleetMemoryTool(name, args, tctx); handled {
		return res, err
	}
	switch name {
	case "fleet_events_list":
		return e.execFleetEventsListTool(args)
	case "fleet_events_trace":
		return e.execFleetEventsTraceTool(args)
	case "fleet_events_dead_list":
		return e.execFleetEventsDeadListTool(args)
	case "fleet_events_dead_action":
		return e.execFleetEventsDeadActionTool(ctx, args, tctx)
	case "fleet_system_health":
		return e.deps.SystemHealth()
	case "fleet_list_paths":
		return e.deps.ListPaths(strArg(args, "device"), strArg(args, "query"), intArg(args, "limit", 30))
	default:
		return nil, newErr("unknown fleet tool "+name, http.StatusBadRequest)
	}
}

func (e *Engine) execFleetSpawnTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	req := SpawnAgentRequest{
		Harness:  strArg(args, "harness"),
		Backend:  strArg(args, "backend"),
		Name:     strArg(args, "name"),
		Device:   strArg(args, "device"),
		RepoPath: strArg(args, "repo_path"),
		Prompt:   strArg(args, "prompt"),
		Model:    strArg(args, "model"),
		Policy:   strArg(args, "policy"),
		UseTmux:  boolArg(args, "use_tmux"),
		Role:     strArg(args, "role"),
	}
	frozenRoleJSON, rErr := e.applySpawnRole(&req, tctx)
	if rErr != nil {
		return nil, rErr
	}
	if req.Backend == "" && req.UseTmux {
		req.Backend = "tmux"
	}
	lh := e.deps.LighthouseWorkerStatus()
	isLighthouse := lh.Device != "" && strings.EqualFold(req.Device, lh.Device)
	if err := e.checkSpawnHITL(rawArgs, &req, lh, isLighthouse, tctx); err != nil {
		return nil, err
	}
	res, err := e.deps.SpawnAgent(ctx, req)
	if err != nil {
		return nil, err
	}
	watchTarget := res.SessionName
	if res.TargetDevice != "" && res.SessionName != "" {
		watchTarget = res.TargetDevice + "/" + res.SessionName
	}
	notifyStates := normalizeEventProactiveConfig(e.Config().Events.Proactive).AgentNotifyStates
	watchEvents := append(slices.Clone(notifyStates), "note")
	explicitFalse := false
	watch, wErr := e.deps.WatchAgent(AgentWatchRequest{
		ChannelID:      tctx.ChannelID,
		TopicID:        tctx.TopicID,
		Target:         watchTarget,
		Events:         watchEvents,
		ExplicitEvents: &explicitFalse,
		PendingOnly:    true,
	})
	if wErr == nil {
		e.publishEvent(StreamEvent{Type: "watch_created", ChannelID: tctx.ChannelID, Data: watch})
	}
	if tctx.TopicID != "" {
		e.bindTopicSession(tctx.TopicID, res.SessionID, watchTarget)
	}
	if frozenRoleJSON != "" && res.SessionID != "" && e.store != nil {
		_ = e.store.SetSessionOwnerAppliedRole(res.SessionID, frozenRoleJSON)
	}
	out := map[string]any{"spawn": res, "watch": watch}
	if isLighthouse && !res.WorkerOnline {
		out["hint"] = "Lighthouse fleet node is currently offline; run `fleet node install` on the lighthouse so host tasks execute."
	}
	if hints := e.toolMemoryHints(ctx, "spawn session merge"); len(hints) > 0 {
		out["relevant_memory"] = hints
	}
	return out, nil
}

func (e *Engine) checkSpawnHITL(rawArgs string, req *SpawnAgentRequest, lh LighthouseWorkerStatus, isLighthouse bool, tctx *toolExecContext) error {
	if isLighthouse {
		if tctx.Source != "chat" && tctx.Source != "approval" {
			return newErr("spawning a worker on the lighthouse is only allowed during direct user chat", http.StatusForbidden)
		}
		req.Harness = cmp.Or(req.Harness, "agy")
		req.RepoPath = cmp.Or(req.RepoPath, "~")
		summary := fmt.Sprintf("Spawn %s worker on lighthouse %s (%s)", req.Harness, lh.Device, req.RepoPath)
		if p := truncateText(req.Prompt, 100); p != "" {
			summary += ": " + p
		}
		return e.checkToolHITL(tctx, "lighthouse_spawn", "fleet_spawn_agent", summary, cmp.Or(rawArgs, "{}"))
	}
	if req.Harness == "" {
		return newErr("harness is required for non-lighthouse devices (expected claude, agy, or codex)", http.StatusBadRequest)
	}
	target := cmp.Or(req.Device, "auto")
	repoDisplay := req.RepoPath
	if repoDisplay == "" {
		repoDisplay = "~/workspace/<session-name>"
		if req.Name != "" {
			repoDisplay = "~/workspace/" + req.Name
		}
	}
	return e.checkToolHITL(tctx, "agent_spawn", "fleet_spawn_agent", fmt.Sprintf("Spawn %s session on %s (%s)", req.Harness, target, repoDisplay), cmp.Or(rawArgs, "{}"))
}

func (e *Engine) applySpawnRole(req *SpawnAgentRequest, tctx *toolExecContext) (string, error) {
	if req.Role == "" {
		return "", nil
	}
	resolvedRole, rErr := e.ResolveAgentRole(req.Role, req.RepoPath)
	if rErr != nil {
		return "", rErr
	}
	ceiling := RolePermissions{Mode: cmp.Or(tctx.ApprovalPolicy, req.Policy)}
	_, frozenRoleJSON := FreezeRoleSnapshot(*resolvedRole, ceiling)
	req.Role = resolvedRole.Slug
	req.RoleSnapshot = frozenRoleJSON
	if req.Model == "" && resolvedRole.Model != "" {
		req.Model = resolvedRole.Model
	}
	if req.Harness == "" && resolvedRole.Harness != "" {
		req.Harness = resolvedRole.Harness
	}
	return frozenRoleJSON, nil
}

func (e *Engine) cleanupKilledSessionWatchesAndInbox(channelID string, targets []string) {
	if e == nil {
		return
	}
	norm := make(map[string]struct{}, len(targets))
	cleanTargets := make([]string, 0, len(targets))
	for _, raw := range targets {
		clean := strings.TrimSpace(raw)
		if clean == "" {
			continue
		}
		low := strings.ToLower(clean)
		if _, seen := norm[low]; seen {
			continue
		}
		norm[low] = struct{}{}
		cleanTargets = append(cleanTargets, clean)
	}
	if len(cleanTargets) == 0 {
		return
	}
	if e.deps != nil {
		if watches, err := e.deps.ListWatches(""); err == nil {
			for _, w := range watches {
				wSess := strings.ToLower(strings.TrimSpace(w.TargetSession))
				wName := strings.ToLower(strings.TrimSpace(w.TargetName))
				wDevName := strings.ToLower(strings.TrimSpace(w.TargetDevice + "/" + w.TargetName))
				matched := false
				for t := range norm {
					if t == wSess || t == wDevName || (wName != "" && (t == wName || strings.HasSuffix(t, ":"+wName))) {
						matched = true
						break
					}
				}
				if matched {
					if wSess != "" {
						norm[wSess] = struct{}{}
						cleanTargets = append(cleanTargets, w.TargetSession)
					}
					if n, dErr := e.deps.DeleteWatch(cmp.Or(w.ChannelID, channelID), w.ID); dErr == nil && n > 0 {
						e.publishEvent(StreamEvent{
							Type:      "watch_deleted",
							ChannelID: cmp.Or(w.ChannelID, channelID),
							Data:      map[string]any{"id": w.ID, "deleted": n},
						})
					}
				}
			}
		}
	}
	if e.store != nil {
		for _, t := range cleanTargets {
			_ = e.store.DeleteSessionOwner(t)
		}
		_, _ = e.store.CancelQueuedAgentWatchInbox(cleanTargets, "session killed by assistant")
	}
}

func (e *Engine) execFleetKillTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	sid := fleetTargetArg(args, "session_id")
	if err := e.checkToolHITL(tctx, "agent_kill", "fleet_kill_agent", fmt.Sprintf("Terminate Fleet agent session %s", sid), cmp.Or(rawArgs, "{}")); err != nil {
		return nil, err
	}
	res, err := e.deps.KillAgent(ctx, sid)
	if err != nil {
		return nil, err
	}
	targets := []string{sid}
	if m, ok := res.(map[string]any); ok {
		if resolved := strArg(m, "session_id"); resolved != "" {
			targets = append(targets, resolved)
		}
		if name := strArg(m, "name"); name != "" {
			targets = append(targets, name)
		}
	}
	chID := ""
	if tctx != nil {
		chID = tctx.ChannelID
	}
	e.cleanupKilledSessionWatchesAndInbox(chID, targets)
	if hints := e.toolMemoryHints(ctx, "kill session merge cleanup"); len(hints) > 0 {
		if m, ok := res.(map[string]any); ok {
			out := maps.Clone(m)
			out["relevant_memory"] = hints
			return out, nil
		}
		return map[string]any{"kill": res, "relevant_memory": hints}, nil
	}
	return res, nil
}

func (e *Engine) execEscalateToGeneralTool(ctx context.Context, args map[string]any) (any, error) {
	return e.EscalateToGeneral(
		ctx,
		strArg(args, "title"),
		strArg(args, "body"),
		strArg(args, "priority"),
		strArg(args, "cooldown_key"),
	)
}

func (e *Engine) execFleetWatchTool(args map[string]any, tctx *toolExecContext) (any, error) {
	action := strings.ToLower(cmp.Or(strArg(args, "action"), "create"))
	chID := cmp.Or(tctx.ChannelID, "general")
	switch action {
	case "list":
		return e.deps.ListWatches("")
	case "delete":
		idOrTarget := cmp.Or(strArg(args, "watch_id"), strArg(args, "target"))
		if idOrTarget == "" {
			return nil, newErr("watch_id or target is required for delete", http.StatusBadRequest)
		}
		n, err := e.deps.DeleteWatch(chID, idOrTarget)
		if err != nil {
			return nil, err
		}
		if n > 0 {
			e.publishEvent(StreamEvent{
				Type:      "watch_deleted",
				ChannelID: chID,
				Data:      map[string]any{"id": idOrTarget, "deleted": n},
			})
		}
		return map[string]any{"deleted": n}, nil
	case "create":
		target := strArg(args, "target")
		if target == "" {
			return nil, newErr("target is required for watch creation", http.StatusBadRequest)
		}
		rawEvents := strSliceArg(args, "events")
		explicit := len(rawEvents) > 0
		watchEvents := rawEvents
		if !explicit {
			notifyStates := normalizeEventProactiveConfig(e.Config().Events.Proactive).AgentNotifyStates
			if len(notifyStates) > 0 {
				watchEvents = slices.Clone(notifyStates)
			} else {
				watchEvents = []string{"note"}
			}
		}
		watch, err := e.deps.WatchAgent(AgentWatchRequest{
			ChannelID:      chID,
			TopicID:        tctx.TopicID,
			Target:         target,
			Events:         watchEvents,
			ExplicitEvents: &explicit,
			Once:           boolArg(args, "once"),
		})
		if err != nil {
			return nil, err
		}
		if tctx.TopicID != "" {
			if sid := cmp.Or(strings.TrimSpace(watch.TargetSession), target); sid != "" {
				_ = e.AttachSessionToTopic(sid, tctx.TopicID, "watch", true)
			}
		}
		e.publishEvent(StreamEvent{
			Type:      "watch_created",
			ChannelID: chID,
			Data:      watch,
		})
		return watch, nil
	default:
		return nil, newErr(fmt.Sprintf("unsupported fleet_watch_agent action %q", action), http.StatusBadRequest)
	}
}

func (e *Engine) execFleetEventsListTool(args map[string]any) (any, error) {
	return e.execFleetEventsListCompact(args)
}

func tctxTopicID(tctx *toolExecContext) string {
	if tctx == nil {
		return ""
	}
	return tctx.TopicID
}
