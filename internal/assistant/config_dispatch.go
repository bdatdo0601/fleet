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
			"Inspect the assistant's current live configuration and settings from assistant.json (secret-free: models, aliases, recommended model defaults, routing, observer/reflector intervals, topics, events/quiet hours, ingress_rules, triage, local_llm, embeddings, transcribe, sandbox, host_access, vaults, notifications, discord, auto_approve, zdr, and current channel model override), plus current _agent/memory/STREAM_PREFS.md preferences.",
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
				"events":                    map[string]any{"type": "object", "description": "Event router, quiet hours, triage sweep, ingress rules, proactive briefings/notes, and SQS/pull inbox settings (enabled, quiet_hours_start, quiet_hours_end, timezone, waiting_dwell_minutes, escalation_cooldown_minutes, channel_routes, ingress_rules, triage, proactive). trust_rules and inbox require Settings/CLI."},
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
			"Inspect or update smart alerting, per-channel Discord ping/notification policies, quiet hours, EDF triage settings (max_pending_digests, triage_notes), incremental ingress rules (add/update/remove), and _agent/memory/STREAM_PREFS.md directly from user chat (applies immediately in trusted direct user chat).",
			schemaObj(map[string]any{
				"action":                      strProp("get, set_channel, remove_channel, set_global, set_quiet_hours, add_ingress_rule, update_ingress_rule, remove_ingress_rule, or set_stream_prefs (default get)"),
				"channel_id":                  strProp("Target Fleet channel ID (e.g. general, work) or \"default\" for default_policy"),
				"discord_ping":                strProp("Discord notification mode (controlled via flags: 4096): opt_in (default, sacred) | smart | always | action_only | urgent_only | never"),
				"channel_notify":              strProp("Per-channel Discord notification override: smart | silent | loud | off"),
				"allow_quiet_hours_bypass":    boolProp("Allow urgent alerts in this channel to bypass quiet hours"),
				"mention_on_urgent":           boolProp("Tag the user (<@user_id>) when an urgent alert fires in this channel"),
				"notes":                       strProp("Natural-language hint for System-1 Smart Ping Gate (e.g. \"Only ping if CI fails on main or needs my approval\")"),
				"smart_ping_gate":             boolProp("Enable/disable System-1 LLM gating on smart discord_ping decisions"),
				"read_receipt_grace_seconds":  intProp("Seconds to wait for a Web Console read receipt before pushing Discord/webhook alerts when actively viewing (0-30, default 3)"),
				"quiet_hours_start":           strProp("Quiet hours start HH:MM (24h)"),
				"quiet_hours_end":             strProp("Quiet hours end HH:MM (24h)"),
				"timezone":                    strProp("IANA timezone, Local, or UTC"),
				"waiting_dwell_minutes":       intProp("Minutes before stuck waiting_* sessions alert"),
				"escalation_cooldown_minutes": intProp("Cooldown minutes between repeat escalations"),
				"triage_notes":                strProp("Natural-language guidance injected into built-in Jev event-to-topic triage"),
				"digest_ping":                 boolProp("Always ping on scheduled digest notifications"),
				"async_ping_min_seconds":      intProp("Minimum turn seconds before web/chat async completion pings Discord"),
				"silent_web_mirrors":          boolProp("Suppress notifications on web/chat Discord mirrors"),
				"agent_notify_states":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Actionable agent.transition target states for default routing (working, idle, waiting_permission, waiting_question, waiting_process, closed; default [idle, waiting_permission, waiting_question])"},
				"max_pending_digests":         intProp("Flush triage immediately when this many unreviewed open digests accumulate (1-100, default 10)"),
				"rule_id":                     strProp("Ingress rule ID (for add_ingress_rule, update_ingress_rule, remove_ingress_rule)"),
				"rule_name":                   strProp("Human-friendly label for an ingress rule"),
				"match_query":                 strProp("Deterministic filter expression or field:value terms for an ingress rule (e.g. 'type:github.push' or 'source == \"github\" && severity == \"warn\"')"),
				"sink":                        strProp("Ingress rule sink: noise | digest | escalate"),
				"priority":                    strProp("Ingress rule priority: normal | urgent | immediate | fast | bursty | low"),
				"rule_enabled":                boolProp("Enable/disable ingress rule (for add_ingress_rule / update_ingress_rule)"),
				"expires_at":                  strProp("Optional RFC3339 expiry timestamp for temporary noise/mute ingress rule"),
				"hours":                       intProp("Optional convenience duration in hours to compute expires_at on add_ingress_rule / update_ingress_rule"),
				"reason":                      strProp("Reason note for an ingress rule"),
				"stream_prefs":                strProp("Full replacement text for _agent/memory/STREAM_PREFS.md"),
				"stream_prefs_append":         strProp("Single preference bullet/rule to append to _agent/memory/STREAM_PREFS.md (e.g. 'Prefer digest briefings once daily unless urgent')"),
				"channel_routes":              map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "Ordered channel routing rules: [{event_prefix, source, subject, repo, channel_id}]"},
				"ingress_rules":               map[string]any{"type": "array", "items": map[string]any{"type": "object"}, "description": "Full replacement ordered deterministic ingress rules: [{id, name, enabled, match_query, sink (noise|digest|escalate), channel_id, priority, expires_at, reason}]"},
				"triage":                      map[string]any{"type": "object", "description": "EDF Triage config (enabled, max_pending_digests, fast_debounce_seconds, fast_max_wait_seconds, bursty_debounce_seconds, bursty_max_wait_seconds, low_debounce_seconds, low_max_wait_seconds, briefing_merge_minutes, respect_quiet_hours, model, digest_model, briefing_model)"},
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
		"config":       view,
		"stream_prefs": e.loadLearnedStreamPrefs(),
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
