package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/bdatdo0601/fleet/internal/assistant/openrouter"
	"github.com/bdatdo0601/fleet/internal/assistant/uidsl"
	"github.com/bdatdo0601/fleet/internal/telemetry"
)

func actionAdminToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec(
			"action_list",
			"List registered Composer Actions from the SQLite Action Library (builtin, plugin, custom) with trigger phrases, target refs, policies, and schemas.",
			schemaObj(map[string]any{
				"source":       strProp("Optional source filter: builtin, plugin, custom, or all (default all)"),
				"enabled_only": boolProp("Only include enabled actions (default false)"),
			}),
		),
		makeToolSpec(
			"action_read",
			"Inspect the full definition, JSON Schema, extraction fields, embedded A2UI ui_dsl, and SHA-256 digest of one Composer Action.",
			schemaObj(map[string]any{
				"id": strProp("Action ID to inspect"),
			}, "id"),
		),
		makeToolSpec(
			"action_write",
			"Create or update a custom Composer Action in SQLite (direct user chat only; approval-gated; validates target, JSON Schema, extraction fields, and A2UI ui_dsl).",
			schemaObj(map[string]any{
				"id":               strProp("Unique action identifier matching ^[a-z0-9][a-z0-9._-]{1,79}$ (e.g. 'reminders.add' or 'weight_log')"),
				"label":            strProp("Short human-readable chip label (e.g. 'Create reminder')"),
				"description":      strProp("Concise description of what this quick action does"),
				"trigger":          strProp("Intent trigger description evaluated by Jev Stage 1"),
				"examples":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Sample user utterances for FTS5/vector narrowing"},
				"when":             map[string]any{"type": "object", "description": "Preconditions: {requires_focused_topic, requires_ongoing_topics, min_ongoing_topics, requires_active_run, requires_live_peers, requires_online_devices, channels}"},
				"input_schema":     map[string]any{"type": "object", "description": "JSON Schema object for structured inputs"},
				"extract_fields":   map[string]any{"type": "object", "description": "Optional Clairic extraction field specs keyed by input name"},
				"ui_dsl":           strProp("Optional A2UI Express DSL form template shown when inputs are missing or the Form chip is clicked"),
				"target_kind":      strProp("Execution target kind: mcp, custom_tool, builtin, or client"),
				"target_ref":       strProp("Execution target reference (e.g. 'mcp.<server>.<tool>' or 'custom.<name>')"),
				"execution_policy": strProp("auto (execute immediately when inputs valid), confirm (always confirm), or form (always open form)"),
				"transcript_mode":  strProp("silent_toast (no chat messages) or compact_log (append user + summary message, default)"),
				"enabled":          boolProp("Whether the action is enabled (default true)"),
			}, "id", "label", "trigger", "target_kind", "target_ref"),
		),
		makeToolSpec(
			"action_test",
			"Dry-run Stage 1 (retrieval + Jev intent match) and Stage 2 (Clairic/Jev/Fast extraction + A2UI compilation) for sample utterances without executing Stage 3.",
			schemaObj(map[string]any{
				"id":               strProp("Action ID to test"),
				"utterances":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "1 to 10 sample user messages to test"},
				"channel":          strProp("Optional channel context (default general)"),
				"focused_topic_id": strProp("Optional focused topic ID for context binding tests"),
			}, "id", "utterances"),
		),
		makeToolSpec(
			"action_remove",
			"Delete a custom Composer Action from SQLite (direct user chat only; approval-gated; builtin and plugin actions cannot be deleted).",
			schemaObj(map[string]any{
				"id": strProp("Custom action ID to remove"),
			}, "id"),
		),
	}
}

func (e *Engine) dispatchActionAdmin(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if e == nil || e.store == nil {
		return nil, newErr("assistant store unavailable", http.StatusServiceUnavailable)
	}
	e.ensureActionsSynced(ctx)
	switch name {
	case "action_list":
		return e.execActionListTool(args)
	case "action_read":
		return e.execActionReadTool(args)
	case "action_write":
		return e.execActionWriteTool(ctx, args, rawArgs, tctx)
	case "action_test":
		return e.execActionTestTool(ctx, args)
	case "action_remove":
		return e.execActionRemoveTool(ctx, args, rawArgs, tctx)
	default:
		return nil, newErr("unknown action admin tool "+name, http.StatusBadRequest)
	}
}

func (e *Engine) execActionListTool(args map[string]any) (any, error) {
	srcFilter := strings.ToLower(strings.TrimSpace(strArg(args, "source")))
	enabledOnly := boolArg(args, "enabled_only")
	all, err := e.store.ListActions(enabledOnly)
	if err != nil {
		return nil, err
	}
	var filtered []ComposerAction
	for _, a := range all {
		if srcFilter != "" && srcFilter != "all" && a.Source != srcFilter {
			continue
		}
		filtered = append(filtered, a)
	}
	return map[string]any{"actions": filtered, "count": len(filtered)}, nil
}

func (e *Engine) execActionReadTool(args map[string]any) (any, error) {
	id := strings.ToLower(strings.TrimSpace(strArg(args, "id")))
	if id == "" {
		return nil, newErr("id is required", http.StatusBadRequest)
	}
	act, err := e.store.GetAction(id)
	if err != nil {
		return nil, err
	}
	return act, nil
}

func parseActionWriteInput(args map[string]any) (ComposerAction, error) {
	id := strings.ToLower(strings.TrimSpace(strArg(args, "id")))
	if !composerActionIDRE.MatchString(id) {
		return ComposerAction{}, newErr(fmt.Sprintf("invalid action id %q (must match ^[a-z0-9][a-z0-9._-]{1,79}$)", id), http.StatusBadRequest)
	}
	label := strings.TrimSpace(strArg(args, "label"))
	trigger := strings.TrimSpace(strArg(args, "trigger"))
	targetKind := strings.ToLower(strings.TrimSpace(strArg(args, "target_kind")))
	targetRef := strings.TrimSpace(strArg(args, "target_ref"))
	if label == "" || trigger == "" || targetKind == "" || targetRef == "" {
		return ComposerAction{}, newErr("id, label, trigger, target_kind, and target_ref are required", http.StatusBadRequest)
	}
	switch targetKind {
	case ActionTargetMCP, ActionTargetCustomTool, ActionTargetBuiltin, ActionTargetClient:
	default:
		return ComposerAction{}, newErr(fmt.Sprintf("unsupported target_kind %q (expected mcp, custom_tool, builtin, or client)", targetKind), http.StatusBadRequest)
	}
	policy := cmp.Or(strings.ToLower(strings.TrimSpace(strArg(args, "execution_policy"))), ActionPolicyConfirm)
	switch policy {
	case ActionPolicyAuto, ActionPolicyConfirm, ActionPolicyForm:
	default:
		return ComposerAction{}, newErr(fmt.Sprintf("unsupported execution_policy %q (expected auto, confirm, or form)", policy), http.StatusBadRequest)
	}
	tMode := cmp.Or(strings.ToLower(strings.TrimSpace(strArg(args, "transcript_mode"))), ActionTranscriptCompactLog)
	switch tMode {
	case ActionTranscriptSilentToast, ActionTranscriptCompactLog:
	default:
		return ComposerAction{}, newErr(fmt.Sprintf("unsupported transcript_mode %q (expected silent_toast or compact_log)", tMode), http.StatusBadRequest)
	}

	enabled := true
	if rawEn, ok := args["enabled"].(bool); ok {
		enabled = rawEn
	}
	var when ActionWhen
	if rawWhen, ok := args["when"].(map[string]any); ok {
		if b, err := json.Marshal(rawWhen); err == nil {
			_ = json.Unmarshal(b, &when)
		}
	}
	var schema map[string]any
	if rawSchema, ok := args["input_schema"].(map[string]any); ok {
		schema = rawSchema
	}
	var extractFields map[string]any
	if rawExt, ok := args["extract_fields"].(map[string]any); ok {
		extractFields = rawExt
	}
	act := ComposerAction{
		ID:              id,
		Source:          ActionSourceCustom,
		Enabled:         enabled,
		Label:           label,
		Description:     strings.TrimSpace(strArg(args, "description")),
		Trigger:         trigger,
		Examples:        strSliceArg(args, "examples"),
		When:            when,
		InputSchema:     schema,
		ExtractFields:   extractFields,
		UIDSL:           strings.TrimSpace(strArg(args, "ui_dsl")),
		TargetKind:      targetKind,
		TargetRef:       targetRef,
		ExecutionPolicy: policy,
		TranscriptMode:  tMode,
	}
	act.ContentSHA256 = ComputeActionHash(act)
	return act, nil
}

func (e *Engine) validateActionDefinition(ctx context.Context, act ComposerAction) error {
	if existing, err := e.store.GetAction(act.ID); err == nil && existing.Source != ActionSourceCustom {
		return newErr(fmt.Sprintf("cannot overwrite %s action %q via action_write", existing.Source, act.ID), http.StatusConflict)
	}
	switch act.TargetKind {
	case ActionTargetCustomTool:
		toolName := strings.TrimPrefix(strings.TrimSpace(act.TargetRef), "custom.")
		if _, err := e.verifyApprovedCustomTool(toolName); err != nil {
			return err
		}
	case ActionTargetMCP:
		srv, _, ok := parseActionMCPTarget(act.TargetRef)
		if !ok {
			return newErr(fmt.Sprintf("invalid MCP target_ref %q (expected mcp.<server>.<tool>)", act.TargetRef), http.StatusBadRequest)
		}
		if _, found := e.findEffectiveMCPServer(srv); !found {
			return newErr(fmt.Sprintf("MCP server %q is not configured", srv), http.StatusBadRequest)
		}
		if e.mcp != nil && e.mcp.IsConnected(srv) {
			if _, found := e.mcp.FindTool(ctx, mcpFullToolName(act.TargetRef)); !found {
				return newErr(fmt.Sprintf("MCP tool %q not found on connected server %q", mcpRemoteToolName(act.TargetRef), srv), http.StatusBadRequest)
			}
		}
	}
	if len(act.ExtractFields) > 0 {
		specs := buildExtractionSpecsFromAction(act, map[string]bool{})
		if err := openrouter.ValidateExtractionFields(specs); err != nil {
			return newErr("invalid extract_fields: "+err.Error(), http.StatusBadRequest)
		}
	}
	if strings.TrimSpace(act.UIDSL) != "" {
		if _, err := uidsl.CompileUIDSL(act.UIDSL, act.Label, act.Description); err != nil {
			return newErr("invalid ui_dsl: "+err.Error(), http.StatusBadRequest)
		}
	}
	return nil
}

func (e *Engine) execActionWriteTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx == nil || (tctx.Source != "chat" && tctx.Source != "approval") {
		return nil, newErr("action_write is only allowed during direct user chat", http.StatusForbidden)
	}
	act, err := parseActionWriteInput(args)
	if err != nil {
		return nil, err
	}
	if err := e.validateActionDefinition(ctx, act); err != nil {
		return nil, err
	}
	summary := fmt.Sprintf("Save Composer Action %q (%s -> %s:%s, policy=%s, sha256=%s)",
		act.ID, act.Label, act.TargetKind, act.TargetRef, act.ExecutionPolicy, truncateText(act.ContentSHA256, 12))
	if err := e.checkToolHITL(tctx, "custom_tool", "action_write", summary, cmp.Or(rawArgs, "{}")); err != nil {
		return nil, err
	}
	act.ApprovedBy = cmp.Or(tctx.Source, "chat")
	saved, err := e.store.UpsertAction(act)
	if err != nil {
		return nil, err
	}
	e.invalidateActionVectorCache()
	e.triggerActionEmbeddingBackfill(ctx)
	return saved, nil
}

func (e *Engine) execActionRemoveTool(_ context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx == nil || (tctx.Source != "chat" && tctx.Source != "approval") {
		return nil, newErr("action_remove is only allowed during direct user chat", http.StatusForbidden)
	}
	id := strings.ToLower(strings.TrimSpace(strArg(args, "id")))
	if id == "" {
		return nil, newErr("id is required", http.StatusBadRequest)
	}
	existing, err := e.store.GetAction(id)
	if err != nil {
		return nil, err
	}
	if existing.Source != ActionSourceCustom {
		return nil, newErr(fmt.Sprintf("cannot delete %s action %q; only custom actions can be removed", existing.Source, id), http.StatusBadRequest)
	}
	if err := e.checkToolHITL(tctx, "custom_tool", "action_remove", fmt.Sprintf("Remove Composer Action %q", id), cmp.Or(rawArgs, "{}")); err != nil {
		return nil, err
	}
	if err := e.store.DeleteAction(id); err != nil {
		return nil, err
	}
	e.invalidateActionVectorCache()
	return map[string]any{"removed": id}, nil
}

func (e *Engine) execActionTestTool(ctx context.Context, args map[string]any) (any, error) {
	id := strings.ToLower(strings.TrimSpace(strArg(args, "id")))
	if id == "" {
		return nil, newErr("id is required", http.StatusBadRequest)
	}
	act, err := e.store.GetAction(id)
	if err != nil {
		return nil, err
	}
	utterances := strSliceArg(args, "utterances")
	if len(utterances) == 0 {
		return nil, newErr("utterances must contain at least one sample string", http.StatusBadRequest)
	}
	if len(utterances) > 10 {
		utterances = utterances[:10]
	}
	channelID := cmp.Or(strings.TrimSpace(strArg(args, "channel")), "general")
	ch, err := e.store.GetChannel(channelID)
	if err != nil {
		return nil, err
	}
	focused := strings.TrimSpace(strArg(args, "focused_topic_id"))
	cfg, cfgErr := e.resolveRuntimeConfig(ctx)
	if cfgErr != nil {
		cfg = e.Config()
	}

	results := make([]ActionTestCaseResult, 0, len(utterances))
	passedAll := true
	for _, utt := range utterances {
		req := ComposerAssistRequest{
			Channel:        ch.ID,
			Draft:          utt,
			FocusedTopicID: focused,
		}
		assistCtx := e.gatherComposerAssistContext(ctx, cfg, *ch, req, utt)
		_, retrieved := findCandidateAction(assistCtx.CandidateActions, act.ID)

		res := ActionTestCaseResult{
			Utterance:    utt,
			RetrievedTop: retrieved,
		}
		if retrieved && e.llm != nil && strings.TrimSpace(cfg.APIKey) != "" && strings.TrimSpace(cfg.Models.Decision) != "" {
			fpCriteria := map[string]string{"none": "Normal assistant prompt or question requiring an LLM reply"}
			for _, cand := range assistCtx.CandidateActions {
				fpCriteria[cand.ID] = cmp.Or(cand.Trigger, cand.Label)
			}
			dCtx := telemetry.WithInferenceMeta(ctx, telemetry.InferenceMeta{
				Lane:      "foreground",
				Module:    "composer",
				Stream:    "composer.action_test",
				ChannelID: ch.ID,
			})
			ans, dErr := e.llm.DecideState(dCtx, cfg, map[string]any{"input": utt, "focused_topic_id": focused}, []DecisionQuestion{{
				ID:           "fast_path",
				Type:         "choice",
				Instructions: "Does the user message directly map to an immediate Fleet action rather than a normal assistant turn?",
				Criteria:     fpCriteria,
			}})
			if dErr != nil {
				res.Error = dErr.Error()
			} else if fp, ok := ans["fast_path"]; ok {
				res.MatchedActionID = fp.Value
				res.MatchedConfidence = fp.Prob(fp.Value)
				res.Stage1Passed = fp.Value == act.ID && res.MatchedConfidence >= 0.80
			}
		}
		extCtx := e.buildActionExtractContext(cfg, *ch, focused, utt, "")
		extArgs, missing, valErrs := e.extractActionInputs(ctx, cfg, act, extCtx, nil, false)
		res.ExtractedArgs = extArgs
		res.MissingFields = missing
		res.ValidationErrors = valErrs

		dynOpts := buildActionDynamicOptions(act, extCtx)
		if _, uiErr := buildActionFormSurface(act, extArgs, missing, valErrs, dynOpts, ""); uiErr == nil {
			res.UICompiled = true
		} else {
			res.Error = cmp.Or(res.Error, uiErr.Error())
		}
		if !res.RetrievedTop || !res.Stage1Passed || !res.UICompiled {
			passedAll = false
		}
		results = append(results, res)
	}
	return map[string]any{
		"action_id":  act.ID,
		"all_passed": passedAll,
		"cases":      results,
	}, nil
}
