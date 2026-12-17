package slackerplugin

import (
	"slices"
)

type mcpToolSpec struct {
	Annotations map[string]bool `json:"annotations,omitempty"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema map[string]any  `json:"inputSchema"`
}

func slackerMCPTools() []mcpToolSpec {
	return slices.Concat(messagingMCPTools(), configMCPTools())
}

func messagingMCPTools() []mcpToolSpec {
	return []mcpToolSpec{
		{
			Name:        "list_accounts",
			Description: "List configured Slack workspace accounts visible to the caller.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "list_channels",
			Description: "List mapped Slack channels (and optionally all Slack workspace channels for admins with include_all=true).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"account":     map[string]any{"type": "string", "description": "Optional Slack account ID."},
					"include_all": map[string]any{"type": "boolean", "description": "Admin only: also query Slack users.conversations."},
					"limit":       map[string]any{"type": "integer", "description": "Max workspace channels when include_all=true."},
					"detail":      map[string]any{"type": "string", "enum": []string{"concise", "full"}, "description": "Response detail: concise (default) or full."},
				},
			},
		},
		{
			Name:        "read_messages",
			Annotations: map[string]bool{"readOnlyHint": true},
			Description: "Read Slack channel history, thread replies, or workspace search results (managed devices require an authorized channel).",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"account":    map[string]any{"type": "string", "description": "Optional Slack account ID."},
					"channel":    map[string]any{"type": "string", "description": "Channel ID (e.g. C123), #channel-name, @username (DM), or Slack channel/message/thread URL."},
					"thread_ts":  map[string]any{"type": "string", "description": "Optional thread root timestamp (extracted automatically when channel is a Slack thread/message URL)."},
					"query":      map[string]any{"type": "string", "description": "Optional search/filter text."},
					"extract_ts": map[string]any{"type": "string", "description": "Admin only. Read one exact message and extract local screenshot text, if available."},
					"oldest":     map[string]any{"type": "string", "description": "Optional oldest Slack timestamp."},
					"limit":      map[string]any{"type": "integer", "description": "Max messages to return (default 20, max 100)."},
					"detail":     map[string]any{"type": "string", "enum": []string{"concise", "full"}, "description": "Response detail: concise (default) or full."},
				},
			},
		},
		{
			Name:        "send_message",
			Description: "Send a message or thread reply to a Slack channel.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"channel", "text"},
				"properties": map[string]any{
					"account":   map[string]any{"type": "string", "description": "Optional Slack account ID."},
					"channel":   map[string]any{"type": "string", "description": "Target channel ID, #channel-name, @username (DM), or Slack channel/message/thread URL."},
					"text":      map[string]any{"type": "string", "description": "Slack message text."},
					"thread_ts": map[string]any{"type": "string", "description": "Optional thread_ts to reply in thread (extracted automatically when channel is a Slack thread/message URL)."},
				},
			},
		},
		{
			Name:        "add_reaction",
			Description: "Add an emoji reaction to a Slack message (requires reactions:write scope).",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"channel", "emoji"},
				"properties": map[string]any{
					"account":   map[string]any{"type": "string", "description": "Optional Slack account ID."},
					"channel":   map[string]any{"type": "string", "description": "Channel ID, #channel-name, @username (DM), or Slack message/thread URL."},
					"timestamp": map[string]any{"type": "string", "description": "Target message Slack timestamp (ts); optional when channel is a Slack message permalink URL."},
					"emoji":     map[string]any{"type": "string", "description": "Emoji name (e.g. white_check_mark or eyes)."},
				},
			},
		},
		{
			Name:        "resolve_identities",
			Description: "Resolve Slack channel IDs (C/G/D...), user IDs (U/W...), and inline <@U...> / <#C...> mentions into readable names from the SQLite identity cache.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"account":     map[string]any{"type": "string", "description": "Optional Slack account ID."},
					"channel_ids": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Slack channel or DM IDs to resolve."},
					"user_ids":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Slack user IDs to resolve."},
					"texts":       map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Text snippets containing Slack <@U...> or <#C...> tokens."},
				},
			},
		},
	}
}

func configMCPTools() []mcpToolSpec {
	return []mcpToolSpec{
		{
			Name:        "get_status",
			Description: "Admin only: inspect Slacker accounts, Socket Mode listener runtimes, and mapping/tracked counts.",
			InputSchema: map[string]any{
				"type":       "object",
				"properties": map[string]any{},
			},
		},
		{
			Name:        "list_mappings",
			Description: "Admin only: list all configured Slack channel mappings and emoji-to-harness mappings.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"account": map[string]any{"type": "string", "description": "Optional Slack account ID filter."},
				},
			},
		},
		{
			Name:        "set_channel_mapping",
			Description: "Admin only: create or update a Slack channel mapping (spawn devices, default harness, repo_path, policy, reaction emojis, and per-device ACLs). Accepts channel ID, #channel-name, or Slack URL.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"channel"},
				"properties": map[string]any{
					"account":          map[string]any{"type": "string", "description": "Slack account ID (default resolved automatically if unambiguous)."},
					"channel":          map[string]any{"type": "string", "description": "Channel ID (C...), #channel-name, or Slack channel/message URL."},
					"channel_name":     map[string]any{"type": "string", "description": "Optional display name."},
					"enabled":          map[string]any{"type": "boolean", "description": "Enable/disable channel dispatch & ACLs (default true)."},
					"devices":          map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Target Fleet devices for spawns."},
					"harness":          map[string]any{"type": "string", "description": "Default harness for non-emoji-mapped reactions (claude|agy|codex)."},
					"backend":          map[string]any{"type": "string", "description": "Optional harness backend (e.g. app|rex|tmux)."},
					"strategy":         map[string]any{"type": "string", "description": "Device pick strategy (least_agents|round_robin)."},
					"policy":           map[string]any{"type": "string", "description": "Spawn permission policy (auto|bypass|safe)."},
					"repo_path":        map[string]any{"type": "string", "description": "Local repo path or workspace on target devices."},
					"use_tmux":         map[string]any{"type": "boolean", "description": "Prefer tmux session."},
					"allow_agent_read": map[string]any{"type": "boolean", "description": "Allow managed devices to read this channel (default true)."},
					"allow_agent_send": map[string]any{"type": "boolean", "description": "Allow managed devices to send/react in this channel (default true)."},
					"allowed_devices":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Device whitelist for MCP read/send/react (empty = all devices when allowed)."},
					"reaction_emojis":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Reaction emoji whitelist triggering channel default harness."},
					"prompt_template":  map[string]any{"type": "string", "description": "Optional instruction prefix prepended to spawned tasks."},
				},
			},
		},
		{
			Name:        "delete_channel_mapping",
			Description: "Admin only: remove a Slack channel mapping.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"channel"},
				"properties": map[string]any{
					"account": map[string]any{"type": "string", "description": "Optional Slack account ID."},
					"channel": map[string]any{"type": "string", "description": "Channel ID, #channel-name, or Slack channel URL."},
				},
			},
		},
		{
			Name:        "set_emoji_mapping",
			Description: "Admin only: map a Slack emoji reaction name to an agent harness (claude|agy|codex) and optional backend/policy/prompt prefix.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"emoji", "harness"},
				"properties": map[string]any{
					"emoji":         map[string]any{"type": "string", "description": "Slack emoji name (with or without colons)."},
					"harness":       map[string]any{"type": "string", "description": "Target harness: claude, agy, or codex."},
					"backend":       map[string]any{"type": "string", "description": "Optional backend override."},
					"prompt_prefix": map[string]any{"type": "string", "description": "Optional prompt prefix for this reaction."},
					"policy":        map[string]any{"type": "string", "description": "Optional permission policy override (auto|bypass|safe)."},
				},
			},
		},
		{
			Name:        "delete_emoji_mapping",
			Description: "Admin only: delete a Slack emoji mapping.",
			InputSchema: map[string]any{
				"type":     "object",
				"required": []string{"emoji"},
				"properties": map[string]any{
					"emoji": map[string]any{"type": "string", "description": "Slack emoji name."},
				},
			},
		},
		{
			Name:        "get_manifest",
			Description: "Admin only: return the Slack App Manifest (YAML or JSON) required for Socket Mode and reactions:write.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"format": map[string]any{"type": "string", "description": "yaml (default) or json."},
				},
			},
		},
	}
}
