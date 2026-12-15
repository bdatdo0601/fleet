---
name: fleet-slack
description: >-
  Interact with Slack and configure Slack-to-agent dispatch through builtin:slacker
  MCP tools (list accounts/channels, read history/threads/search, send messages,
  add reactions, and configure channel/emoji spawn mappings and device ACLs). Use
  when investigating Slack threads, replying on Slack, reacting to messages,
  handling slack.reaction_unmapped events, or setting up Slack channel/emoji rules.
sync_to_fleet: true
fleet_delivery: disk
mcp_servers: [slacker]
---

# Fleet Slacker (MCP)

Slack access and dispatch configuration run through the `builtin:slacker` MCP server (`mcp__slacker__*`), standalone UI (`https://slacker.<mesh-domain>`), and `fleet plugin setup slacker --profile <id>`.

## Messaging & Reaction Tools (Caller-ACL Scoped)

All connected Fleet devices can invoke these tools within their permitted channels (admin devices see all configured accounts/channels; managed devices are scoped by `allow_agent_read`, `allow_agent_send`, and `allowed_devices`):

- **`mcp__slacker__list_accounts`**: List Slack accounts visible to the caller.
- **`mcp__slacker__list_channels`**: `{account?, include_all?, limit?}` — List mapped channels (set `include_all: true` on admin to list all workspace channels) with channel URLs.
- **`mcp__slacker__read_messages`**: `{account?, channel?, thread_ts?, query?, oldest?, limit?}` — Read channel history, thread replies, or search messages. Accepts channel ID, `#channel-name`, `@username` (DM), or a Slack channel/message/thread URL; resolves user names, channel names, mentions, and message links using a persistent SQLite identity cache.
- **`mcp__slacker__send_message`**: `{account?, channel, text, thread_ts?}` — Post a message or thread reply (`bot_token` when configured, else `user_token`). Accepts channel ID, `#channel-name`, `@username` (DM), or Slack URL. Requires a mapped channel or `allow_unmapped_send: true`.
- **`mcp__slacker__add_reaction`**: `{account?, channel, timestamp?, emoji}` — React to a Slack message (requires `reactions:write` scope). Accepts channel ID, `#channel-name`, `@username`, or a Slack message permalink URL (`timestamp` is extracted from the URL when omitted).

## Configuration & Admin Tools (Admin Only)

- **`mcp__slacker__get_status`**: Inspect accounts, Socket Mode listener status, and tracked binding counts.
- **`mcp__slacker__list_mappings`**: `{account?}` — List all channel mappings and emoji-to-harness rules.
- **`mcp__slacker__set_channel_mapping`**: `{account?, channel, channel_name?, enabled?, devices?, harness?, backend?, strategy?, policy?, repo_path?, use_tmux?, allow_agent_read?, allow_agent_send?, allowed_devices?, reaction_emojis?, prompt_template?}` — Create or update a channel mapping by ID, `#channel-name`, or Slack channel URL.
- **`mcp__slacker__delete_channel_mapping`**: `{account?, channel}` — Remove a channel mapping by ID, `#channel-name`, or Slack channel URL.
- **`mcp__slacker__set_emoji_mapping`**: `{emoji, harness, backend?, prompt_prefix?, policy?}` — Map a reaction emoji (e.g. `claude`, `agy`, `codex`, or custom) to an agent harness.
- **`mcp__slacker__delete_emoji_mapping`**: `{emoji}` — Remove an emoji mapping.
- **`mcp__slacker__get_manifest`**: `{format?}` — Get the Slack App Manifest (`yaml` or `json`) with Socket Mode and `reactions:write` scopes.

## Workflows

### Natural-Language Channel & Emoji Setup

When the user asks to configure Slack dispatch (for example, *"setup my default reaction to claude in #agent-alert on laptop"*):
1. Call `mcp__slacker__list_mappings` and `mcp__slacker__list_channels` (`include_all: true` if needed) to inspect existing rules and resolve `#channel-name`.
2. Call `mcp__slacker__set_channel_mapping` with the resolved `channel`, target `devices`, default `harness`, optional `repo_path`, `policy`, `reaction_emojis`, and device ACLs (`allow_agent_read`, `allow_agent_send`, `allowed_devices`).
3. If the request introduces a custom reaction name, also call `mcp__slacker__set_emoji_mapping`.

### Handling Proactive `slack.reaction_unmapped` Events

When `slack.reaction_unmapped` arrives:
1. Check `unmapped_reason` (`channel_not_mapped` or `emoji_not_mapped`), `reaction`, `channel_id`/`channel_name`, and `message_id`.
2. Read the surrounding message with `mcp__slacker__read_messages` so you understand the context.
3. Ask the user concisely whether to configure that channel (`set_channel_mapping`) or emoji (`set_emoji_mapping`) for future reactions, or handle the message right away.

## Account Credentials & Multi-Workspace Profiles

Secrets live in 1Password item `plugin-slacker` per profile (for example `--profile purplefish` or `--profile work`):
- Add/update credentials: `fleet plugin setup slacker --profile <id>`
- Inspect runtime & Web UI: `https://slacker.<mesh-domain>` or `fleet plugin doctor slacker`
