package assistant

import (
	"cmp"
	"context"
	"net/http"
	"strings"
)

func configToolSpecs() []ToolSpec {
	return []ToolSpec{
		makeToolSpec(
			"assistant_config_get",
			"Inspect the assistant's current live configuration and settings from assistant.json (secret-free: models, aliases, recommended model defaults, routing, observer/reflector intervals, topics, events/quiet hours, triage policy, local_llm, embeddings, transcribe, sandbox, host_access, vaults, notifications, discord, auto_approve, zdr, and current channel model override).",
			schemaObj(map[string]any{}),
		),
		makeToolSpec(
			"assistant_config_update",
			"Modify the assistant's own persistent configuration and settings in assistant.json (always use this instead of host_* or fleet_spawn_agent; direct user chat only; approval-gated unless auto-approve is on). Pass only the top-level sections/fields to change (partial deep merge — omitted fields are preserved). Model slots accept configured aliases (e.g. haiku, sonnet, mini, inkling, sol, opus, gemini, neon, ember, local) or full provider/model slugs, and newly selected models are verified live before saving unless verify_models=false. Plaintext secrets, credentials policies, and discord.authorized_user_id cannot be changed here; use mcp_configure/mcp_remove for MCP servers.",
			schemaObj(map[string]any{
				"models": map[string]any{
					"type":        "object",
					"description": "Model slots (default_chat, fast, frontier, observer, reflector, decision) and/or aliases map (set alias to null or \"\" to remove)",
					"properties": map[string]any{
						"default_chat": strProp("Default balanced chat model (alias or provider/model slug)"),
						"fast":         strProp("Fast utility model (alias or provider/model slug)"),
						"frontier":     strProp("Frontier escalation model (alias or provider/model slug)"),
						"observer":     strProp("Observational Memory observer model (alias or provider/model slug)"),
						"reflector":    strProp("Observational Memory reflector model (alias or provider/model slug)"),
						"ui":           strProp("Optional UI subagent model for render_ui (alias, provider/model, or local/<model>; empty = Fast model)"),
						"decision":     strProp("OpenRouter Decisions API routing model slug"),
						"extraction":   strProp("OpenRouter Extractions API model slug (e.g. cloudflare/clairic; \"\" or \"off\" disables)"),
						"aliases":      map[string]any{"type": "object", "description": "Slash alias -> model slug overrides"},
					},
				},
				"routing": map[string]any{
					"type":        "object",
					"description": "Auto frontier routing settings (mode: hybrid|gate|auto|off, borderline_prob, gate_prob, grant_max_turns, grant_max_cost_usd, grant_idle_minutes, daily_soft_cap_usd, decision_timeout_ms)",
				},
				"enabled":                   boolProp("Enable/disable always-on scheduler"),
				"zdr":                       boolProp("Enforce OpenRouter Zero Data Retention"),
				"data_collection":           strProp("OpenRouter data collection policy: deny or allow"),
				"observer_threshold_tokens": intProp("Unobserved token threshold before running Observer"),
				"observer_idle_minutes":     intProp("Idle minutes before flushing Observer (0 disables)"),
				"reflector_threshold_bytes": intProp("Observations size threshold before running Reflector"),
				"git_auto_commit":           boolProp("Auto-commit assistant vault changes"),
				"auto_write_dirs":           map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Primary vault auto-writable directories"},
				"topics":                    map[string]any{"type": "object", "description": "Topic routing/auto-archive settings (auto_archive_minutes, auto_archive_prob, smart_continue_prob)"},
				"events":                    map[string]any{"type": "object", "description": "Event router, quiet hours, triage policy, and SQS/pull inbox settings (enabled, quiet_hours_start, quiet_hours_end, timezone, waiting_dwell_minutes, escalation_cooldown_minutes, channel_routes, triage). trust_rules and inbox require Settings/CLI."},
				"local_llm":                 map[string]any{"type": "object", "description": "Local Ollama/MLX LLM settings (enabled, base_url, model, keep_alive, num_ctx)"},
				"embeddings":                map[string]any{"type": "object", "description": "Semantic vault embeddings settings (enabled, provider, base_url, model, keep_alive)"},
				"transcribe":                map[string]any{"type": "object", "description": "Local whisper audio transcription settings (enabled, command, model_path, language, auto_transcribe)"},
				"sandbox":                   map[string]any{"type": "object", "description": "Code workspace settings (enabled, code_mode: code_only|hybrid|off, code_approval_timeout_sec: 15-600, max_timeout_sec: 15-1800, retention_days: 0-365 (default 7, 0 disables auto cleanup), max_file_mb)"},
				"notifications":             map[string]any{"type": "object", "description": "Outbound notification settings (enabled, fleet_base_url, discord_webhook_op_ref, discord_channel_op_refs, notify_approvals, min_priority)"},
				"discord":                   map[string]any{"type": "object", "description": "Discord bot settings (enabled, category_name, auto_sync_channels, channels, allow_approvals, auto_approve, mirror_web_turns, silent_web_mirrors, async_ping_min_seconds, fleet_base_url)"},
				"channel_model":             strProp("Optional per-channel model override for the current channel (alias, provider/model, \"auto\", or \"\" to clear override and use global default_chat)"),
				"verify_models":             boolProp("Probe newly selected models before saving (default true)"),
			}),
		),
		makeToolSpec(
			"assistant_config_alerts",
			"Inspect or update smart alerting, per-channel Discord ping/notification policies, quiet hours, Triage Policy settings (max_pending_packets, triage_instructions, grouping policy), opt-in Stage 0 Triage Rules, and cross-stream Correlation Rules / Grouping Calibration.",
			schemaObj(map[string]any{
				"action":                      strProp("get, simulate_triage_rule, get_grouping_feedback, simulate_correlation_rule, set_channel, remove_channel, set_global, set_quiet_hours, add_triage_rule, update_triage_rule, remove_triage_rule, reorder_triage_rules, add_correlation_rule, update_correlation_rule, remove_correlation_rule (default get)"),
				"channel_id":                  strProp("Target Fleet channel ID (e.g. general, work) or \"default\" for default_policy"),
				"discord_ping":                strProp("Discord notification mode (controlled via flags: 4096): opt_in | smart | always | action_only | urgent_only | never"),
				"channel_notify":              strProp("Per-channel Discord notification override: smart | silent | loud | off"),
				"allow_quiet_hours_bypass":    boolProp("Allow urgent alerts in this channel to bypass quiet hours"),
				"mention_on_urgent":           boolProp("Tag the user (<@user_id>) when an urgent alert fires in this channel"),
				"notes":                       strProp("Channel alert notes"),
				"smart_ping_gate":             boolProp("Enable/disable smart delivery gating"),
				"read_receipt_grace_seconds":  intProp("Seconds to wait for a Web Console read receipt before pushing Discord/webhook alerts when actively viewing (0-30, default 3)"),
				"quiet_hours_start":           strProp("Quiet hours start HH:MM (24h)"),
				"quiet_hours_end":             strProp("Quiet hours end HH:MM (24h)"),
				"timezone":                    strProp("IANA timezone, Local, or UTC"),
				"waiting_dwell_minutes":       intProp("Minutes before stuck waiting_* sessions alert"),
				"escalation_cooldown_minutes": intProp("Cooldown minutes between repeat escalations"),
				"triage_instructions":         strProp("Explicit instructions appended to the Triage LLM system prompt"),
				"grouping_enabled":            boolProp("Enable/disable multi-track Briefing grouping"),
				"jev_grouping_enabled":        boolProp("Enable/disable Jev System-1 semantic grouping classifier"),
				"jev_auto_attach_threshold":   map[string]any{"type": "number", "description": "Jev P(same) auto-attach threshold (0.10-0.99, default 0.85)"},
				"jev_auto_attach_margin":      map[string]any{"type": "number", "description": "Minimum Jev probability margin above runner-up (0.0-0.5, default 0.15)"},
				"jev_suggest_threshold":       map[string]any{"type": "number", "description": "Minimum Jev P(same) to emit a 1-click Link suggestion chip (0.10-0.99, default 0.55)"},
				"untrusted_semantic_mode":     strProp("Untrusted semantic correlation gating: suggest_only | high_jev"),
				"max_tracks_per_briefing":     intProp("Maximum Tracks allowed per Briefing before suggesting instead of merging (1-20, default 8)"),
				"grouping_instructions":       strProp("Explicit natural-language instructions guiding how Tracks group into Briefings"),
				"grouping":                    map[string]any{"type": "object", "description": "Visible Multi-Track Grouping config object"},
				"async_ping_min_seconds":      intProp("Minimum turn seconds before web/chat async completion pings Discord"),
				"silent_web_mirrors":          boolProp("Suppress notifications on web/chat Discord mirrors"),
				"agent_notify_states":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Default agent.transition watch states"},
				"max_pending_packets":         intProp("Flush triage immediately when collecting packets reach this cap (1-200, default 10)"),
				"rule_id":                     strProp("Triage rule ID (for update_triage_rule, remove_triage_rule)"),
				"correlation_rule_id":         strProp("Correlation rule ID (for update_correlation_rule, remove_correlation_rule; falls back to rule_id)"),
				"rule_name":                   strProp("Human-friendly label for a Triage or Correlation rule"),
				"position":                    intProp("Optional ascending order position for a Triage or Correlation rule (e.g. 10, 20)"),
				"match_expr":                  strProp("Deterministic filter expr expression or field:value terms for a Triage or Correlation rule"),
				"action_type":                 strProp("Triage rule action: noise | resolve_briefing | surface_briefing | escalate_topic | defer_to_schedule | pass_to_llm"),
				"correlation_action":          strProp("Correlation rule action: extract_key | group_by_key | never_group"),
				"key_prefix":                  strProp("Narrow entity key prefix (e.g. ticket, conv, pr) for extract_key/group_by_key correlation rules"),
				"extract_regex":               strProp("Regex with capture group (or full match) to extract a narrow entity key from packet text/entity"),
				"target_kind":                 strProp("Target track kind for never_group correlation rules (e.g. ci, mail, calendar)"),
				"rule_enabled":                boolProp("Enable/disable Triage rule"),
				"priority":                    intProp("Action param priority_score (1-100) for surface_briefing or escalate_topic"),
				"notify_mode":                 strProp("Action param delivery mode: silent | notify | urgent"),
				"urgency":                     strProp("Action param urgency for surface_briefing: action | fyi"),
				"defer_minutes":               intProp("Action param defer minutes for defer_to_schedule"),
				"cannot_mark_noise":           boolProp("Action param constraint for pass_to_llm preventing Stage 2 from marking noise"),
				"min_urgency":                 strProp("Action param minimum urgency constraint for pass_to_llm: action | fyi"),
				"resolution_reason":           strProp("Action param resolution reason for resolve_briefing"),
				"note":                        strProp("Action param prompt constraint note for pass_to_llm"),
				"headline":                    strProp("Action param optional override headline"),
				"rule_ids":                    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Ordered list of rule IDs for reorder_triage_rules"},
				"limit":                       intProp("Optional max packets/events checked by simulate_triage_rule (default 50, max 200)"),
				"expires_at":                  strProp("Optional RFC3339 expiry timestamp for a temporary rule"),
				"hours":                       intProp("Optional convenience duration in hours to compute expires_at"),
				"reason":                      strProp("Reason note for a Triage rule"),
				"channel_routes":              map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "Ordered channel routing rules: [{event_prefix, source, subject, repo, channel_id}]"},
				"triage":                      map[string]any{"type": "object", "description": "Visible Triage Policy config"},
			}),
		),
		hitlPolicyToolSpec(),
	}
}

func (e *Engine) dispatchConfigTool(ctx context.Context, name string, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	switch name {
	case "assistant_config_get":
		return e.execAssistantConfigGetTool(tctx), nil
	case "assistant_config_update":
		return e.execAssistantConfigUpdateTool(ctx, args, rawArgs, tctx)
	case "assistant_config_alerts":
		return e.execAssistantConfigAlertsTool(ctx, args, tctx)
	case "assistant_hitl_policy":
		return e.execAssistantHITLPolicyTool(ctx, args, rawArgs, tctx)
	default:
		return nil, newErr("unknown assistant config tool "+name, http.StatusBadRequest)
	}
}

func (e *Engine) execAssistantConfigGetTool(tctx *toolExecContext) map[string]any {
	view := e.ConfigView()
	defModels := DefaultConfig().Models
	var chModel string
	if tctx != nil && tctx.ChannelID != "" && e.store != nil {
		if ch, err := e.store.GetChannel(tctx.ChannelID); err == nil && ch != nil {
			chModel = strings.TrimSpace(ch.Model)
		}
	}
	out := map[string]any{
		"config": view,
		"recommended_model_defaults": map[string]string{
			"default_chat": defModels.DefaultChat,
			"fast":         defModels.Fast,
			"frontier":     defModels.Frontier,
			"decision":     defModels.Decision,
			"extraction":   defModels.Extraction,
			"observer":     defModels.Observer,
			"reflector":    defModels.Reflector,
		},
	}
	if tctx != nil && tctx.ChannelID != "" {
		out["channel_id"] = tctx.ChannelID
		out["channel_model"] = chModel
	}
	return out
}

func hasGlobalConfigPatch(args map[string]any) bool {
	for k := range args {
		if k != "verify_models" && k != "channel_model" {
			return true
		}
	}
	return false
}

func (e *Engine) execAssistantConfigUpdateTool(ctx context.Context, args map[string]any, rawArgs string, tctx *toolExecContext) (any, error) {
	if tctx.Source != "chat" && tctx.Source != "approval" {
		return nil, newErr("assistant_config_update is only allowed during direct user chat", http.StatusForbidden)
	}
	// Match case-insensitively: json.Decoder folds key case, so "HITL" would still reach Config.HITL.
	for k := range args {
		if strings.EqualFold(strings.TrimSpace(k), "hitl") {
			return nil, newErr("hitl cannot be modified via assistant_config_update; use assistant_hitl_policy or Assistant Settings", http.StatusForbidden)
		}
	}
	prep, err := e.prepareConfigPatch(e.Config(), args)
	if err != nil {
		return nil, err
	}
	verifyModels := true
	if v, ok := args["verify_models"].(bool); ok {
		verifyModels = v
	}
	if err := e.checkToolHITL(tctx, "assistant_config", "assistant_config_update", "Update assistant config ("+strings.Join(prep.changes, ", ")+")", cmp.Or(rawArgs, "{}")); err != nil {
		return nil, err
	}

	var view ConfigView
	if hasGlobalConfigPatch(args) {
		if view, prep.changes, err = e.PatchConfig(ctx, args, verifyModels); err != nil {
			return nil, err
		}
	} else {
		if verifyModels {
			if err := e.probeCandidateModels(ctx, prep.next, prep.probeModels, prep.probeDecision, prep.probeExtraction); err != nil {
				return nil, err
			}
		}
		view = e.ConfigView()
	}

	if prep.channelModel != nil {
		if err := e.applyChannelModelUpdate(ctx, tctx.ChannelID, prep.channelModel); err != nil {
			return nil, err
		}
	}

	tctx.Config = e.Config()
	res := map[string]any{
		"status":          "saved",
		"changes":         prep.changes,
		"verified_models": verifyModels && (len(prep.probeModels) > 0 || prep.probeDecision != ""),
		"config":          view,
	}
	if prep.channelModel != nil {
		res["channel_id"] = tctx.ChannelID
		res["channel_model"] = *prep.channelModel
	} else if tctx.ChannelID != "" && e.store != nil {
		if ch, cErr := e.store.GetChannel(tctx.ChannelID); cErr == nil && ch != nil && strings.TrimSpace(ch.Model) != "" {
			res["channel_model_override"] = ch.Model
		}
	}
	return res, nil
}
