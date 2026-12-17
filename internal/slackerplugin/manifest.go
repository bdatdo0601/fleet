package slackerplugin

import (
	"encoding/json"
	"fmt"
	"strings"
)

var manifestUserScopes = []string{
	"reactions:read",
	"reactions:write",
	"channels:history",
	"files:read",
	"groups:history",
	"im:history",
	"mpim:history",
	"channels:read",
	"groups:read",
	"im:read",
	"mpim:read",
	"users:read",
	"chat:write",
	"search:read",
}

var manifestBotScopes = []string{
	"app_mentions:read",
	"chat:write",
	"reactions:write",
}

var manifestBotEvents = []string{
	"app_mention",
}

var manifestUserEvents = []string{
	"reaction_added",
	"message.im",
	"message.mpim",
	"message.channels",
	"message.groups",
}

// ManifestYAML returns the Slack App Manifest YAML for Socket Mode, bot mentions,
// reaction dispatch, reactions:write, and agent read/send.
func ManifestYAML() string {
	var b strings.Builder
	b.WriteString(`display_information:
  name: Fleet Slacker
  description: Dispatch Fleet agent sessions from Slack reactions, route @bot delegations to the Fleet assistant, and let agents read/send Slack context
features:
  bot_user:
    display_name: Fleet Assistant
    always_online: true
settings:
  event_subscriptions:
    bot_events:
`)
	for _, ev := range manifestBotEvents {
		fmt.Fprintf(&b, "      - %s\n", ev)
	}
	b.WriteString(`    user_events:
`)
	for _, ev := range manifestUserEvents {
		fmt.Fprintf(&b, "      - %s\n", ev)
	}
	b.WriteString(`  interactivity:
    is_enabled: false
  org_deploy_enabled: false
  socket_mode_enabled: true
  token_rotation_enabled: false
oauth_config:
  scopes:
    bot:
`)
	for _, sc := range manifestBotScopes {
		fmt.Fprintf(&b, "      - %s\n", sc)
	}
	b.WriteString(`    user:
`)
	for _, sc := range manifestUserScopes {
		fmt.Fprintf(&b, "      - %s\n", sc)
	}
	return b.String()
}

// ManifestJSON returns the Slack App Manifest JSON.
func ManifestJSON() string {
	obj := map[string]any{
		"display_information": map[string]any{
			"name":        "Fleet Slacker",
			"description": "Dispatch Fleet agent sessions from Slack reactions, route @bot delegations to the Fleet assistant, and let agents read/send Slack context",
		},
		"features": map[string]any{
			"bot_user": map[string]any{
				"display_name":  "Fleet Assistant",
				"always_online": true,
			},
		},
		"settings": map[string]any{
			"event_subscriptions": map[string]any{
				"bot_events":  manifestBotEvents,
				"user_events": manifestUserEvents,
			},
			"interactivity":          map[string]any{"is_enabled": false},
			"org_deploy_enabled":     false,
			"socket_mode_enabled":    true,
			"token_rotation_enabled": false,
		},
		"oauth_config": map[string]any{
			"scopes": map[string]any{
				"bot":  manifestBotScopes,
				"user": manifestUserScopes,
			},
		},
	}
	b, _ := json.MarshalIndent(obj, "", "  ")
	return string(b) + "\n"
}
