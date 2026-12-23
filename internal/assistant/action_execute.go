package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"
)

// ListComposerActions lists all registered actions after syncing built-ins and plugin manifests.
func (e *Engine) ListComposerActions(ctx context.Context) ([]ComposerAction, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant engine unavailable", http.StatusServiceUnavailable)
	}
	e.ensureActionsSynced(ctx)
	return e.store.ListActions(false)
}

// PrepareComposerAction runs Stage 2 extraction and builds a hydrated A2UI form for an action.
func (e *Engine) PrepareComposerAction(ctx context.Context, req ActionPrepareRequest) (ActionPrepareResponse, error) {
	if e == nil || e.store == nil {
		return ActionPrepareResponse{}, newErr("assistant engine unavailable", http.StatusServiceUnavailable)
	}
	channelID := cmp.Or(strings.TrimSpace(req.Channel), "general")
	if channelID == "events" {
		return ActionPrepareResponse{}, newErr("#events is read-only", http.StatusBadRequest)
	}
	ch, err := e.store.GetChannel(channelID)
	if err != nil {
		return ActionPrepareResponse{}, err
	}
	e.ensureActionsSynced(ctx)
	act, err := e.store.GetAction(req.ActionID)
	if err != nil {
		return ActionPrepareResponse{}, err
	}
	cfg, cfgErr := e.resolveRuntimeConfig(ctx)
	if cfgErr != nil {
		cfg = e.Config()
	}

	focused := cmp.Or(strings.TrimSpace(req.FocusedTopicID), strings.TrimSpace(req.TopicID))
	actx := e.buildActionExtractContext(cfg, *ch, focused, req.ReplyToID, req.Content, req.Timezone)
	args, missing, valErrs := e.extractActionInputs(ctx, cfg, act, actx, req.Args, false)
	dynOpts := buildActionDynamicOptions(act, actx)

	needsConfirm, confirmReason, _ := e.evaluateActionExecutionGate(ctx, cfg, *ch, act, actx, args)
	if req.ForceConfirm || e.isUntrustedBriefingID(req.BriefingID) {
		needsConfirm = true
		confirmReason = cmp.Or(confirmReason, "Confirm running "+act.Label+" from untrusted Briefing")
	}
	note := confirmReason
	if len(missing) > 0 {
		note = ""
	}
	surface, sErr := buildActionFormSurface(act, args, missing, valErrs, dynOpts, note)
	var surfPtr *WidgetPayload
	if sErr == nil {
		surfPtr = &surface
	}

	return ActionPrepareResponse{
		ActionID:        act.ID,
		Label:           act.Label,
		Description:     act.Description,
		ExecutionPolicy: act.ExecutionPolicy,
		TargetKind:      act.TargetKind,
		Args:            args,
		MissingFields:   missing,
		Ready:           len(missing) == 0 && len(valErrs) == 0,
		RequiresConfirm: needsConfirm,
		Reason:          cmp.Or(confirmReason, strings.Join(valErrs, "; ")),
		UISurface:       surfPtr,
	}, nil
}

// ExecuteComposerAction runs Stage 2 extraction/validation and Stage 3 direct execution for a registered action.
func (e *Engine) ExecuteComposerAction(ctx context.Context, req ActionExecuteRequest) (ActionExecuteResponse, error) {
	if e == nil || e.store == nil {
		return ActionExecuteResponse{}, newErr("assistant engine unavailable", http.StatusServiceUnavailable)
	}
	channelID := cmp.Or(strings.TrimSpace(req.Channel), "general")
	if channelID == "events" {
		return ActionExecuteResponse{
			Handled:  false,
			Status:   "fallback",
			ActionID: req.ActionID,
			Fallback: "chat",
			Reason:   "#events is read-only",
		}, nil
	}
	ch, err := e.store.GetChannel(channelID)
	if err != nil {
		return ActionExecuteResponse{}, err
	}
	e.ensureActionsSynced(ctx)
	act, err := e.store.GetAction(req.ActionID)
	if err != nil {
		return ActionExecuteResponse{}, err
	}
	if !act.Enabled {
		return ActionExecuteResponse{}, newErr(fmt.Sprintf("action %q is disabled", act.ID), http.StatusBadRequest)
	}

	cfg, cfgErr := e.resolveRuntimeConfig(ctx)
	if cfgErr != nil {
		cfg = e.Config()
	}

	focused := cmp.Or(strings.TrimSpace(req.FocusedTopicID), strings.TrimSpace(req.TopicID))
	actx := e.buildActionExtractContext(cfg, *ch, focused, req.ReplyToID, req.Content, req.Timezone)
	args, missing, valErrs := e.extractActionInputs(ctx, cfg, act, actx, req.Args, req.SkipExtract)
	dynOpts := buildActionDynamicOptions(act, actx)

	if len(missing) > 0 || len(valErrs) > 0 {
		var surfPtr *WidgetPayload
		if surface, sErr := buildActionFormSurface(act, args, missing, valErrs, dynOpts, ""); sErr == nil {
			surfPtr = &surface
		}
		reason := strings.Join(valErrs, "; ")
		if len(missing) > 0 {
			reason = "Missing required input: " + strings.Join(missing, ", ")
		}
		return ActionExecuteResponse{
			Handled:       false,
			Status:        "needs_input",
			ActionID:      act.ID,
			Label:         act.Label,
			Reason:        reason,
			Args:          args,
			MissingFields: missing,
			UISurface:     surfPtr,
		}, nil
	}

	needsConfirm, confirmReason, gateErr := e.evaluateActionExecutionGate(ctx, cfg, *ch, act, actx, args)
	if gateErr != nil {
		return ActionExecuteResponse{}, gateErr
	}
	if req.ForceConfirm || e.isUntrustedBriefingID(req.BriefingID) {
		needsConfirm = true
		confirmReason = cmp.Or(confirmReason, "Confirm running "+act.Label+" from untrusted Briefing")
	}
	if needsConfirm && !req.Confirmed {
		var surfPtr *WidgetPayload
		if surface, sErr := buildActionFormSurface(act, args, nil, nil, dynOpts, confirmReason); sErr == nil {
			surfPtr = &surface
		}
		return ActionExecuteResponse{
			Handled:   false,
			Status:    "needs_confirm",
			ActionID:  act.ID,
			Label:     act.Label,
			Reason:    confirmReason,
			Args:      args,
			UISurface: surfPtr,
		}, nil
	}

	return e.dispatchRegisteredActionStage3(ctx, cfg, *ch, req, act, actx, args)
}

func (e *Engine) evaluateActionExecutionGate(
	ctx context.Context,
	cfg Config,
	ch Channel,
	act ComposerAction,
	actx actionExtractContext,
	args map[string]any,
) (bool, string, error) {
	if act.TargetKind == ActionTargetClient {
		return false, "", nil
	}
	if act.ExecutionPolicy == ActionPolicyForm {
		return true, "Review form inputs before running " + act.Label, nil
	}
	if act.ExecutionPolicy == ActionPolicyConfirm {
		return true, "Confirm running " + act.Label, nil
	}

	switch act.TargetKind {
	case ActionTargetMCP:
		return e.evaluateMCPActionGate(ctx, cfg, ch, act)
	case ActionTargetCustomTool:
		return e.evaluateCustomToolActionGate(cfg, ch, act)
	case ActionTargetBuiltin:
		return evaluateSpawnActionGate(act, actx, args)
	case ActionTargetToolPlane:
		return act.ExecutionPolicy != ActionPolicyAuto, "Confirm running Tool Plane action " + act.Label, nil
	}
	return false, "", nil
}

func (e *Engine) isUntrustedBriefingID(briefingID string) bool {
	cleanID := strings.TrimSpace(briefingID)
	if cleanID == "" || e == nil || e.store == nil {
		return false
	}
	brief, err := e.store.GetBriefingItem(cleanID)
	return err == nil && brief != nil && !brief.Trusted
}

func (e *Engine) evaluateMCPActionGate(ctx context.Context, cfg Config, ch Channel, act ComposerAction) (bool, string, error) {
	srvName, _, ok := parseActionMCPTarget(act.TargetRef)
	if !ok {
		return false, "", newErr(fmt.Sprintf("invalid MCP target_ref %q on action %q", act.TargetRef, act.ID), http.StatusBadRequest)
	}
	if e.mcp != nil && !e.mcp.IsConnected(srvName) {
		_ = e.mcp.WarmServer(ctx, srvName)
	}
	fullName := mcpFullToolName(act.TargetRef)
	if dec := e.EvaluateHITL(cfg, &toolExecContext{ChannelID: ch.ID, Source: "chat", Config: cfg}, "external", fullName); dec.Action == hitlActionDeny {
		return false, "", newErr(fmt.Sprintf("action %q (%s) is denied by HITL policy", act.ID, fullName), http.StatusForbidden)
	}
	if e.mcp != nil {
		if ext, found := e.mcp.FindTool(ctx, fullName); found && ext.RequireApproval {
			return true, fmt.Sprintf("MCP tool %s requires confirmation", fullName), nil
		}
	}
	if srvCfg, found := e.findEffectiveMCPServer(srvName); found {
		if srvCfg.ApprovalPolicy == MCPApprovalPolicyAll || slices.Contains(srvCfg.RequireApprovalTools, mcpRemoteToolName(act.TargetRef)) {
			return true, fmt.Sprintf("MCP server %s requires confirmation", srvName), nil
		}
	}
	if effectiveHITLRule(cfg.HITL, ch.ID, "external") == hitlActionAsk {
		return true, fmt.Sprintf("External MCP tool %s requires confirmation", fullName), nil
	}
	return false, "", nil
}

func (e *Engine) evaluateCustomToolActionGate(cfg Config, ch Channel, act ComposerAction) (bool, string, error) {
	toolName := strings.TrimPrefix(strings.TrimSpace(act.TargetRef), "custom.")
	bundle, err := e.verifyApprovedCustomTool(toolName)
	if err != nil {
		return false, "", err
	}
	if dec := e.EvaluateHITL(cfg, &toolExecContext{ChannelID: ch.ID, Source: "chat", Config: cfg}, "custom_tool_exec", "custom__"+bundle.Manifest.Name); dec.Action == hitlActionDeny {
		return false, "", newErr(fmt.Sprintf("custom tool %q is denied by HITL policy", bundle.Manifest.Name), http.StatusForbidden)
	}
	if bundle.Manifest.RequireApproval || bundle.Manifest.Internet || effectiveHITLRule(cfg.HITL, ch.ID, "custom_tool_exec") == hitlActionAsk {
		return true, fmt.Sprintf("Custom tool %q requires confirmation", bundle.Manifest.Name), nil
	}
	return false, "", nil
}

func evaluateSpawnActionGate(act ComposerAction, actx actionExtractContext, args map[string]any) (bool, string, error) {
	if act.TargetRef != "spawn_session" {
		return false, "", nil
	}
	dev := strArg(args, "device")
	if actx.Fleet.LighthouseDevice != "" && strings.EqualFold(strings.TrimSpace(dev), actx.Fleet.LighthouseDevice) {
		return true, "Lighthouse spawns require confirmation", nil
	}
	onlyLH := len(actx.Fleet.OnlineDevices) == 1 && actx.Fleet.LighthouseDevice != "" && strings.EqualFold(actx.Fleet.OnlineDevices[0], actx.Fleet.LighthouseDevice)
	if len(actx.Fleet.OnlineDevices) == 0 || onlyLH {
		return true, "No online workstation device available; confirm spawn settings", nil
	}
	return false, "", nil
}

func (e *Engine) findEffectiveMCPServer(name string) (MCPServerConfig, bool) {
	for _, raw := range e.EffectiveMCPServers() {
		srv := NormalizeMCPServerConfig(raw)
		if strings.EqualFold(srv.Name, strings.TrimSpace(name)) {
			return srv, true
		}
	}
	return MCPServerConfig{}, false
}

func parseActionMCPTarget(ref string) (server, tool string, ok bool) {
	clean := strings.TrimSpace(ref)
	if rest, hasDot := strings.CutPrefix(clean, "mcp."); hasDot {
		srv, tl, found := strings.Cut(rest, ".")
		return strings.TrimSpace(srv), strings.TrimSpace(tl), found && strings.TrimSpace(srv) != "" && strings.TrimSpace(tl) != ""
	}
	if rest, hasDunder := strings.CutPrefix(clean, "mcp__"); hasDunder {
		srv, tl, found := strings.Cut(rest, "__")
		return strings.TrimSpace(srv), strings.TrimSpace(tl), found && strings.TrimSpace(srv) != "" && strings.TrimSpace(tl) != ""
	}
	srv, tl, found := strings.Cut(clean, ".")
	return strings.TrimSpace(srv), strings.TrimSpace(tl), found && strings.TrimSpace(srv) != "" && strings.TrimSpace(tl) != ""
}

func mcpFullToolName(ref string) string {
	srv, tl, ok := parseActionMCPTarget(ref)
	if !ok {
		return ref
	}
	return "mcp__" + srv + "__" + tl
}

func mcpRemoteToolName(ref string) string {
	_, tl, _ := parseActionMCPTarget(ref)
	return tl
}

func (e *Engine) dispatchRegisteredActionStage3(
	ctx context.Context,
	cfg Config,
	ch Channel,
	req ActionExecuteRequest,
	act ComposerAction,
	actx actionExtractContext,
	args map[string]any,
) (ActionExecuteResponse, error) {
	switch act.TargetKind {
	case ActionTargetClient:
		return ActionExecuteResponse{
			Handled:       true,
			Status:        "client_action",
			ActionID:      act.ID,
			Label:         act.Label,
			ToastOnly:     true,
			ClientCommand: act.TargetRef,
			Args:          args,
		}, nil

	case ActionTargetBuiltin:
		return e.executeBuiltinComposerAction(ctx, cfg, ch, req, act, actx, args)

	case ActionTargetMCP:
		if e.mcp == nil {
			return ActionExecuteResponse{}, newErr("MCP manager unavailable", http.StatusServiceUnavailable)
		}
		srv, _, ok := parseActionMCPTarget(act.TargetRef)
		if !ok {
			return ActionExecuteResponse{}, newErr(fmt.Sprintf("invalid MCP target %q", act.TargetRef), http.StatusBadRequest)
		}
		if err := e.mcp.WarmServer(ctx, srv); err != nil {
			return ActionExecuteResponse{}, err
		}
		res, err := e.mcp.CallTool(ctx, mcpFullToolName(act.TargetRef), args)
		if err != nil {
			return ActionExecuteResponse{}, err
		}
		summary := formatActionResultSummary(act.Label, res)
		return e.finalizeActionResponse(ch, req, act, summary, res, "")

	case ActionTargetCustomTool:
		toolName := strings.TrimPrefix(strings.TrimSpace(act.TargetRef), "custom.")
		rawArgsBytes, _ := json.Marshal(args)
		tctx := &toolExecContext{
			ChannelID:      ch.ID,
			TopicID:        cmp.Or(strings.TrimSpace(req.TopicID), actx.FocusedTopicID),
			Source:         "chat",
			Config:         cfg,
			ApprovedReplay: req.Confirmed,
		}
		res, err := e.dispatchCustomToolExec(ctx, "custom__"+toolName, args, string(rawArgsBytes), tctx)
		if err != nil {
			return ActionExecuteResponse{}, err
		}
		summary := formatActionResultSummary(act.Label, res)
		return e.finalizeActionResponse(ch, req, act, summary, res, "")

	case ActionTargetHTTP:
		res, err := e.executePluginHTTPAction(ctx, act, args)
		if err != nil {
			return ActionExecuteResponse{}, err
		}
		summary := formatActionResultSummary(act.Label, res)
		return e.finalizeActionResponse(ch, req, act, summary, res, "")

	case ActionTargetToolPlane:
		if e.toolPlane == nil {
			return ActionExecuteResponse{}, newErr("Tool Plane client unavailable", http.StatusServiceUnavailable)
		}
		trustTier := "trusted"
		if e.isUntrustedBriefingID(req.BriefingID) {
			trustTier = "untrusted"
		}
		var (
			res any
			err error
		)
		if req.Autonomous {
			res, err = e.toolPlane.CallToolAutonomous(ctx, ch.ID, req.TopicID, "", trustTier, act.TargetRef, args)
		} else {
			res, err = e.toolPlane.CallTool(ctx, ch.ID, req.TopicID, "", trustTier, act.TargetRef, args)
		}
		if err != nil {
			return ActionExecuteResponse{}, err
		}
		summary := formatActionResultSummary(act.Label, res)
		return e.finalizeActionResponse(ch, req, act, summary, res, "")

	default:
		return ActionExecuteResponse{}, newErr(fmt.Sprintf("unsupported action target_kind %q", act.TargetKind), http.StatusBadRequest)
	}
}

func (e *Engine) executeBuiltinComposerAction(
	ctx context.Context,
	cfg Config,
	ch Channel,
	req ActionExecuteRequest,
	act ComposerAction,
	actx actionExtractContext,
	args map[string]any,
) (ActionExecuteResponse, error) {
	switch act.TargetRef {
	case "spawn_session":
		return e.executeSpawnBuiltinAction(ctx, cfg, ch, req, act, actx, args)
	case "follow_up_peer":
		return e.executeFollowUpBuiltinAction(ctx, cfg, ch, req, act, actx, args)
	case "reminder_create":
		return e.executeReminderBuiltinAction(cfg, ch, req, act, actx, args)
	case "slash_done", "slash_archive":
		return e.executeTopicResolveBuiltinAction(ctx, cfg, ch, req, act, actx, args)
	case "slash_merge":
		return e.executeTopicMergeBuiltinAction(ctx, ch, req, act, actx, args)
	default:
		return ActionExecuteResponse{}, newErr(fmt.Sprintf("unknown builtin action %q", act.TargetRef), http.StatusBadRequest)
	}
}

func (e *Engine) executeSpawnBuiltinAction(ctx context.Context, cfg Config, ch Channel, req ActionExecuteRequest, act ComposerAction, actx actionExtractContext, args map[string]any) (ActionExecuteResponse, error) {
	fpReq := ComposerFastPathRequest{
		Channel:  ch.ID,
		TopicID:  cmp.Or(strings.TrimSpace(req.TopicID), actx.FocusedTopicID),
		Content:  cmp.Or(strings.TrimSpace(req.Content), strArg(args, "prompt")),
		Kind:     "spawn_session",
		Device:   strArg(args, "device"),
		Harness:  strArg(args, "harness"),
		RepoPath: strArg(args, "repo_path"),
	}
	res, err := e.executeSpawnFastPathWithArgs(ctx, cfg, ch, fpReq, strArg(args, "prompt"), strArg(args, "name"), req.Confirmed)
	if err != nil {
		return ActionExecuteResponse{}, err
	}
	if !res.Handled {
		return ActionExecuteResponse{
			Handled:      false,
			Status:       "fallback",
			ActionID:     act.ID,
			Label:        act.Label,
			Fallback:     res.Fallback,
			Reason:       res.Reason,
			ModalPrefill: res.ModalPrefill,
		}, nil
	}
	return ActionExecuteResponse{
		Handled:          true,
		Status:           "executed",
		ActionID:         act.ID,
		Label:            act.Label,
		Summary:          res.Summary,
		TopicID:          res.TopicID,
		Message:          res.Message,
		AssistantMessage: res.AssistantMessage,
		Spawn:            res.Spawn,
		EventSeq:         res.EventSeq,
	}, nil
}

func (e *Engine) executeFollowUpBuiltinAction(ctx context.Context, cfg Config, ch Channel, req ActionExecuteRequest, act ComposerAction, actx actionExtractContext, args map[string]any) (ActionExecuteResponse, error) {
	fpReq := ComposerFastPathRequest{
		Channel:       ch.ID,
		TopicID:       cmp.Or(strings.TrimSpace(req.TopicID), actx.FocusedTopicID),
		Content:       cmp.Or(strings.TrimSpace(req.Content), strArg(args, "message")),
		Kind:          "follow_up_peer",
		PeerSessionID: strArg(args, "peer_session_id"),
	}
	res, err := e.executeFollowUpFastPath(ctx, cfg, ch, fpReq, strArg(args, "message"))
	if err != nil {
		return ActionExecuteResponse{}, err
	}
	if !res.Handled {
		return ActionExecuteResponse{
			Handled:  false,
			Status:   "fallback",
			ActionID: act.ID,
			Label:    act.Label,
			Fallback: res.Fallback,
			Reason:   res.Reason,
		}, nil
	}
	return ActionExecuteResponse{
		Handled:          true,
		Status:           "executed",
		ActionID:         act.ID,
		Label:            act.Label,
		Summary:          res.Summary,
		TopicID:          res.TopicID,
		Message:          res.Message,
		AssistantMessage: res.AssistantMessage,
		EventSeq:         res.EventSeq,
	}, nil
}

func (e *Engine) executeReminderBuiltinAction(cfg Config, ch Channel, req ActionExecuteRequest, act ComposerAction, actx actionExtractContext, args map[string]any) (ActionExecuteResponse, error) {
	title := strArg(args, "title")
	timerArgs := map[string]any{
		"name":          "reminder-" + makeTopicSlugBase(cmp.Or(title, "task")),
		"prompt":        "Reminder: " + title,
		"schedule_kind": "once",
		"scope":         "channel",
		"channel_id":    ch.ID,
	}
	if fireAt := strArg(args, "fire_at"); fireAt != "" {
		timerArgs["fire_at"] = fireAt
	}
	if delay := intArg(args, "delay_seconds", 0); delay > 0 {
		timerArgs["delay_seconds"] = delay
	}
	tmr, err := e.execTimerScheduleTool(timerArgs, &toolExecContext{ChannelID: ch.ID, Source: "chat", Config: cfg})
	if err != nil {
		return ActionExecuteResponse{}, err
	}
	whenLabel := strArg(args, "fire_at")
	if tObj, ok := tmr.(Timer); ok && tObj.FireAt != "" {
		if parsed, pErr := time.Parse(time.RFC3339, tObj.FireAt); pErr == nil {
			whenLabel = parsed.In(actx.Location).Format("Jan 2, 3:04 PM MST")
		} else {
			whenLabel = tObj.FireAt
		}
	}
	summary := fmt.Sprintf("Reminder set: %q for %s.", title, cmp.Or(whenLabel, "scheduled time"))
	return e.finalizeActionResponse(ch, req, act, summary, tmr, "")
}

func (e *Engine) executeTopicResolveBuiltinAction(ctx context.Context, cfg Config, ch Channel, req ActionExecuteRequest, act ComposerAction, actx actionExtractContext, args map[string]any) (ActionExecuteResponse, error) {
	targetStatus := TopicStatusDone
	verb := "Closed"
	if act.TargetRef == "slash_archive" {
		targetStatus = TopicStatusArchived
		verb = "Archived"
	}
	tid := strArg(args, "topic_id")
	res, err := e.execTopicResolveTool(ctx, map[string]any{
		"topic_id": tid,
		"status":   targetStatus,
	}, &toolExecContext{ChannelID: ch.ID, TopicID: actx.FocusedTopicID, Source: "chat", Config: cfg})
	if err != nil {
		return ActionExecuteResponse{}, err
	}
	summary := verb + " topic."
	if m, ok := res.(map[string]any); ok {
		if slug := strArg(m, "slug"); slug != "" {
			summary = fmt.Sprintf("%s topic `$%s`.", verb, slug)
		}
	}
	return e.finalizeActionResponse(ch, req, act, summary, res, tid)
}

func (e *Engine) executeTopicMergeBuiltinAction(ctx context.Context, ch Channel, req ActionExecuteRequest, act ComposerAction, actx actionExtractContext, args map[string]any) (ActionExecuteResponse, error) {
	srcID := actx.FocusedTopicID
	dstID := strArg(args, "target_topic_id")
	if srcID == "" {
		for _, t := range actx.Ongoing {
			if t.ID != dstID {
				srcID = t.ID
				break
			}
		}
	}
	dst, merged, err := e.MergeTopicsBatch(ctx, []string{srcID}, dstID, "")
	if err != nil {
		return ActionExecuteResponse{}, err
	}
	summary := fmt.Sprintf("Merged %d topic(s) into `$%s`.", len(merged), dst.Slug)
	return e.finalizeActionResponse(ch, req, act, summary, dst, dst.ID)
}

func (e *Engine) finalizeActionResponse(
	ch Channel,
	req ActionExecuteRequest,
	act ComposerAction,
	summary string,
	result any,
	resolvedTopicID string,
) (ActionExecuteResponse, error) {
	if act.TranscriptMode == ActionTranscriptSilentToast {
		return ActionExecuteResponse{
			Handled:   true,
			Status:    "executed",
			ActionID:  act.ID,
			Label:     act.Label,
			Summary:   summary,
			ToastOnly: true,
			TopicID:   resolvedTopicID,
			Result:    result,
			EventSeq:  e.CurrentEventSeq(),
		}, nil
	}

	tid := cmp.Or(resolvedTopicID, strings.TrimSpace(req.TopicID), strings.TrimSpace(req.FocusedTopicID))
	var err error
	tid, err = e.resolveExplicitFastPathTopic(ch, tid, cmp.Or(strings.TrimSpace(req.Content), act.Label))
	if err != nil {
		return ActionExecuteResponse{}, err
	}
	userText := cmp.Or(strings.TrimSpace(req.Content), act.Label)
	userMsg, asstMsg := e.recordFastPathMessages(ch, tid, userText, summary, fastPathActionMeta{
		ActionID: act.ID,
		Label:    act.Label,
	})
	return ActionExecuteResponse{
		Handled:          true,
		Status:           "executed",
		ActionID:         act.ID,
		Label:            act.Label,
		Summary:          summary,
		ToastOnly:        false,
		TopicID:          tid,
		Result:           result,
		Message:          userMsg,
		AssistantMessage: asstMsg,
		EventSeq:         e.CurrentEventSeq(),
	}, nil
}

func (e *Engine) executePluginHTTPAction(ctx context.Context, act ComposerAction, args map[string]any) (any, error) {
	snap := e.currentPluginSnapshot()
	var upstream string
	for _, mf := range snap.Plugins {
		if strings.EqualFold(mf.Name, act.PluginName) && mf.Service != nil {
			upstream = strings.TrimRight(strings.TrimSpace(mf.Service.Upstream), "/")
			break
		}
	}
	if upstream == "" {
		return nil, newErr(fmt.Sprintf("plugin %q HTTP service unavailable", act.PluginName), http.StatusServiceUnavailable)
	}
	u, err := url.Parse(upstream)
	if err != nil {
		return nil, err
	}
	host := strings.ToLower(strings.Trim(strings.TrimSpace(u.Hostname()), "[]"))
	if host != "localhost" {
		addr, aErr := netip.ParseAddr(host)
		if aErr != nil || !addr.Unmap().IsLoopback() {
			return nil, newErr("plugin HTTP action must target loopback", http.StatusForbidden)
		}
	}
	targetPath := "/" + strings.TrimLeft(strings.TrimSpace(act.TargetRef), "/")
	bodyBytes, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	hCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	httpReq, err := http.NewRequestWithContext(hCtx, http.MethodPost, upstream+targetPath, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if resp.StatusCode >= 400 {
		return nil, newErr(fmt.Sprintf("plugin action HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBytes))), http.StatusBadGateway)
	}
	var parsed any
	if json.Unmarshal(respBytes, &parsed) == nil {
		return parsed, nil
	}
	return map[string]any{"output": strings.TrimSpace(string(respBytes))}, nil
}

func formatActionResultSummary(label string, res any) string {
	v, ok := res.(map[string]any)
	if !ok {
		return label + " completed."
	}
	if s := strArg(v, "summary"); s != "" {
		return s
	}
	if s := strArg(v, "message"); s != "" {
		return s
	}
	if r, ok := v["result"]; ok && r != nil {
		if rm, ok := r.(map[string]any); ok {
			if s := strArg(rm, "summary"); s != "" {
				return s
			}
		}
		if b, err := json.Marshal(r); err == nil && len(b) > 0 {
			return fmt.Sprintf("%s completed: `%s`", label, truncateText(string(b), 140))
		}
	}
	return label + " completed."
}
