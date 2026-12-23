package assistant

import "strings"

type builtInToolDef struct {
	Name          string
	ReplayPolicy  string
	ReplayFn      func(rawArgs string) string
	CodeNamespace string
	CodeMethod    string
	CodeExcluded  bool
	DirectOnly    bool
	SummarizeArgs func(parsed map[string]any) (string, bool)
}

func summarizeExecToolArgsOpt(parsed map[string]any) (string, bool) {
	return summarizeExecToolArgs(parsed), true
}

func summarizeCodeExecToolArgs(parsed map[string]any) (string, bool) {
	lang := normalizeCodeLang(strArg(parsed, "lang"))
	firstLine := ""
	for line := range strings.SplitSeq(strings.ReplaceAll(strArg(parsed, "code"), "\r\n", "\n"), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			firstLine = trimmed
			break
		}
	}
	if firstLine == "" {
		return lang, true
	}
	return cleanToolArgSummary(lang + ": " + firstLine), true
}

var builtInToolDefs = []builtInToolDef{
	// Code mode & utility
	{Name: "tools_search", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "util", CodeExcluded: true},
	{Name: "tools_info", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "util", CodeExcluded: true},
	{Name: "code_exec", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "util", CodeExcluded: true, SummarizeArgs: summarizeCodeExecToolArgs},
	{Name: "tool_output_read", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "util"},
	{Name: "transcribe_audio", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "util"},
	{Name: "escalate_to_general", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "util"},
	{Name: "outbox_notify", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "util"},
	{Name: "topic_list", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "util"},
	{Name: "topic_read", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "util"},
	{Name: "topic_recall", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "util"},
	{Name: "memory_remember", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},
	{Name: "memory_suppress", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},
	{Name: "memory_evidence", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "topic_merge", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "util"},
	{Name: "topic_reassign", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "util"},
	{Name: "topic_update", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "util"},
	{Name: "topic_resolve", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "util"},
	{Name: "set_turn_alert", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "util"},
	{Name: "speech_vocabulary_add", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "util"},

	// Fleet agents, events, memory, slack
	{Name: "fleet_providers", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "fleet_list_agents", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "fleet_inspect_agent", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "fleet_session_events", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "fleet_session_artifacts", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "fleet_session_note", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},
	{Name: "fleet_agent_transcript", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "fleet_follow_up", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},
	{Name: "fleet_respond_agent", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},
	{Name: "fleet_ask_agent", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},
	{Name: "fleet_watch_agent", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},
	{Name: "fleet_spawn_agent", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},
	{Name: "fleet_kill_agent", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},
	{Name: "fleet_events_list", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "fleet_events_trace", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "fleet_events_dead_list", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "fleet_events_dead_action", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},
	{Name: "fleet_digest_list", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "fleet_digest_act", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},
	{Name: "fleet_briefing_list", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "fleet_briefing_upsert", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},
	{Name: "fleet_briefing_act", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},
	{Name: "fleet_workstream_list", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "fleet_workstream_upsert", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},
	{Name: "report_triage_evidence", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet", DirectOnly: true},
	{Name: "fleet_system_health", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "fleet_list_paths", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "fleet_memory_search", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "fleet_memory_get", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "fleet_memory_set", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},
	{Name: "fleet_memory_link", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},
	{Name: "fleet_memory_feedback", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},
	{Name: "fleet_memory_graph", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},

	// Timers
	{Name: "timer_schedule", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "timer"},
	{Name: "timer_list", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "timer"},
	{Name: "timer_cancel", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "timer"},

	// Goals, Discovery, Roles
	{Name: "goal_create", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "timer"},
	{Name: "goal_list", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "timer"},
	{Name: "goal_control", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "timer"},
	{Name: "goal_report", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "timer"},
	{Name: "discovery_propose", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "timer"},
	{Name: "discovery_list", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "timer"},
	{Name: "discovery_control", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "timer"},
	{Name: "discovery_complete", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "timer"},
	{Name: "role_list", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "role_read", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "fleet"},
	{Name: "role_save", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},
	{Name: "role_delete", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "fleet"},

	// Vault
	{Name: "vault_list", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "vault"},
	{Name: "vault_search", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "vault"},
	{Name: "vault_read", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "vault"},
	{Name: "vault_append", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "vault"},
	{Name: "vault_write", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "vault"},
	{Name: "vault_delete", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "vault"},
	{Name: "wiki_search", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "vault"},
	{Name: "wiki_route", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "vault"},

	// UI
	{Name: "ask_form", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "ui"},
	{Name: "render_table", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "ui"},
	{Name: "render_dashboard", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "ui"},
	{Name: "render_ui", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "ui"},
	{Name: "render_a2ui", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "ui"},
	{Name: "render_card", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "ui"},
	{Name: "render_widget", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "ui"},

	// Skills
	{Name: "skill_list", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "skill"},
	{Name: "skill_read", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "skill"},
	{Name: "skill_search", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "skill"},
	{Name: "skill_fetch", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "skill"},
	{Name: "skill_write", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "skill"},
	{Name: "skill_install", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "skill"},
	{Name: "skill_remove", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "skill"},

	// Credentials & 1Password
	{Name: "credential_list_aliases", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "creds"},
	{Name: "onepassword_list_vaults", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "creds"},
	{Name: "onepassword_list_items", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "creds"},
	{Name: "onepassword_get_item_meta", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "creds"},
	{Name: "onepassword_store_item", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "creds"},
	{Name: "http_request_with_credential", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "creds"},

	// MCP administration
	{Name: "mcp_list", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "mcp_admin"},
	{Name: "mcp_activate", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "mcp_admin"},
	{Name: "mcp_test", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "mcp_admin"},
	{Name: "mcp_restart", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "mcp_admin"},
	{Name: "mcp_configure", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "mcp_admin"},
	{Name: "mcp_remove", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "mcp_admin"},
	{Name: "mcp_oauth_connect", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "mcp_admin"},

	// Assistant configuration
	{Name: "assistant_config_get", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "config"},
	{Name: "assistant_config_update", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "config"},
	{Name: "assistant_config_alerts", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "config"},
	{Name: "assistant_hitl_policy", ReplayFn: summarizeHITLPolicyReplayPolicy, CodeNamespace: "config"},

	// Custom tool administration
	{Name: "custom_tool_list", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "custom_admin"},
	{Name: "custom_tool_read", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "custom_admin"},
	{Name: "custom_tool_write", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "custom_admin"},
	{Name: "custom_tool_approve", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "custom_admin"},
	{Name: "custom_tool_remove", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "custom_admin"},

	// Composer action library administration
	{Name: "action_list", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "action_admin"},
	{Name: "action_read", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "action_admin"},
	{Name: "action_write", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "action_admin"},
	{Name: "action_test", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "action_admin"},
	{Name: "action_remove", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "action_admin"},

	// Host access
	{Name: "host_request_path_access", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "host"},
	{Name: "host_list_dir", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "host"},
	{Name: "host_read_file", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "host", SummarizeArgs: summarizeFileToolArgs},
	{Name: "host_edit_file", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "host", SummarizeArgs: summarizeFileToolArgs},
	{Name: "host_write_file", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "host", SummarizeArgs: summarizeFileToolArgs},

	// Sandbox
	{Name: "sandbox_reset", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "sandbox", DirectOnly: true},
	{Name: "sandbox_exec", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "sandbox", CodeExcluded: true, SummarizeArgs: summarizeExecToolArgsOpt},
	{Name: "sandbox_list_files", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "sandbox"},
	{Name: "sandbox_read_file", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "sandbox"},
	{Name: "sandbox_view_media", ReplayPolicy: ReplayPolicySafe, CodeNamespace: "sandbox"},
	{Name: "sandbox_write_file", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "sandbox"},
	{Name: "sandbox_publish_file", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "sandbox"},
	{Name: "sandbox_vault_bridge", ReplayPolicy: ReplayPolicyUnsafe, CodeNamespace: "sandbox"},
}

var builtInToolIndex = func() map[string]builtInToolDef {
	idx := make(map[string]builtInToolDef, len(builtInToolDefs))
	for _, def := range builtInToolDefs {
		idx[def.Name] = def
	}
	return idx
}()

var toolNamespacePrefixes = []struct {
	prefix string
	ns     string
}{
	{"assistant_config_", "config"},
	{"custom_tool_", "custom_admin"},
	{"action_", "action_admin"},
	{"fleet_", "fleet"},
	{"vault_", "vault"},
	{"host_", "host"},
	{"sandbox_", "sandbox"},
	{"skill_", "skill"},
	{"mcp_", "mcp_admin"},
	{"timer_", "timer"},
	{"onepassword_", "creds"},
}

func defaultCodeMethod(ns, name string) string {
	for _, p := range toolNamespacePrefixes {
		if p.ns == ns {
			if rest, ok := strings.CutPrefix(name, p.prefix); ok && rest != "" {
				return rest
			}
		}
	}
	return name
}

func lookupToolArgSummarizer(toolName string) func(map[string]any) (string, bool) {
	if def, ok := builtInToolIndex[toolName]; ok && def.SummarizeArgs != nil {
		return def.SummarizeArgs
	}
	switch toolName {
	case "exec":
		return summarizeExecToolArgsOpt
	case "read_file", "write_file", "list_files":
		return summarizeFileToolArgs
	default:
		return nil
	}
}
