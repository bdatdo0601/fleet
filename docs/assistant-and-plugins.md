[← Back to README](../README.md)

# Assistant & Plugins (Layers 2 & 3)

This guide covers Fleet's two optional layers after **Layer 1 (Fleet Core)** is set up (see [Setup & Operations](setup.md)). Check readiness across all layers anytime with `fleet setup status`, and see [Command Reference](commands.md) for the full `fleet setup`, `fleet assistant`, and `fleet plugin` CLI commands.

> **Note:** Core Passkey SSO (`pocket-id`) and Observability (`VictoriaMetrics`/`VictoriaLogs`) are **Layer 1 Core modules** configured via `fleet setup core --with-auth --with-observability`, not Layer 3 plugins.

## Layer 2 — Fleet Assistant

Fleet runs an always-on chief-of-staff assistant inside an isolated OS user space (`fleet-assistant`) for digest, triage, briefing, chat, actions, and Seatbelt Code Mode.

**Design docs:**
- [Always-On Assistant Design](assistant-design.md) — OS user-space isolation (`fleet-assistant`), System 1/2 routing, Markdown vault skills, native macOS Seatbelt Code Mode, Permissions & Event Trust UI, and proactive ingestion
- [Durable Turns Design](durable-turns-design.md) — crash-recoverable assistant runs (`assistant_runs` / `assistant_run_steps`), replay policies, and Code Mode approval continuity
- [Unified Event Filter Stream & Wakeup Queue Design](event-filter-stream-design.md) — two-lane wakeup queue, 4-state digest ledger, trust-isolated batching, and inbox coalescing
- [Chat Sessions Drawer Design](chat-sessions-drawer-design.md) — unified `Topics | Sessions` drawer in `#chat` and ACP-shaped session projection/control over `/v1/node/ws`

### OS User Space & Onboarding (`fleet setup assistant` / `fleet assistant user`)

On the lighthouse, the always-on assistant runs in its own unprivileged macOS user space (`fleet-assistant`, state in `~fleet-assistant/.fleet-assistant/`) separate from the owner's `fleet serve` daemon:

- **Provision & onboard on the lighthouse (recommended):**
  ```sh
  fleet setup assistant --vault ~/Documents/Vault --api-key-op-ref 'op://FleetAgent/OpenRouter/api_key'
  ```
- **Or run the granular user-space commands:**
  ```sh
  fleet assistant user create --vault ~/Documents/Vault            # creates fleet-assistant user, Python venv, LaunchDaemon, and vault ACL (any Markdown folder works, including an Obsidian vault)
  fleet assistant user status [--json]                             # inspect OS user, shared sockets, tokens, venv, and ACL grants
  fleet assistant user grant-path ~/Projects/notes --mode read_write
  fleet assistant user revoke-path ~/Projects/notes
  fleet assistant user update                                      # repair permissions, Python packages, and LaunchDaemons
  fleet assistant user remove --yes [--purge]                      # unload daemons, revoke POSIX ACLs, and delete OS user
  ```
- **Hardened local boundary & secrets:** `fleet serve` holds `~/.fleet/admin.token`, `op-service-account.token`, `assistant-approval.key`, and `assistant-rpc.token` (`0600`), resolves `op://` secrets strictly in memory over `fleet-rpc.sock` (`0660`), proxies assistant HTTP/SSE traffic over `assistant.sock` (`0660`), and gates loopback/`10.213.0.1` API calls behind `X-Fleet-Admin-Token` or the `fleet_admin_session` cookie (`fleet assistant open`).
- **Native Seatbelt Code Mode & Event Trust:** Trusted turns get full assistant-workspace r/w and outbound internet by default; untrusted event turns run in ephemeral temp dirs with outbound internet blocked unless `untrusted_allow_network` is toggled on. Manage event trust rules (`Scan & Suggest (jev)`), host POSIX ACLs, active domain grants, and untrusted network access in **Permissions & Trust** (`#chat` → `•••` → **Permissions & Trust**).

## Layer 3 — Fleet Plugins

Domain plugins extend Fleet with Manifest v2 `packs[]`, Event Stream sources, secrets onboarding, and optional mesh-exposed UIs (see [Fleet Tool Plane Design](tool-plane-design.md)). Install, configure secrets, and run diagnostics for any plugin in one guided step:

```bash
fleet setup plugin <name|manifest-or-dir|github:owner/repo[@tag]> [--profile personal]
```

### Slack reaction dispatcher (`slacker` built-in plugin)

Slack Socket Mode listening, reaction-triggered session dispatch, `@bot` delegation, and Slack MCP tools run through the built-in `slacker` plugin (`internal/slackerplugin/`, installed via `fleet plugin install slacker`), supervised on the lighthouse and exposed over the mesh at `https://slacker.<mesh-domain>` and in Web UI `#plugins`.

#### Setup

For a single guided flow (install, secret setup, and doctor), run `fleet setup plugin slacker --profile personal`. Or run each step manually:

1. **Install the built-in plugin and print the Slack App Manifest:**
   ```bash
   fleet plugin install slacker
   ```
   Use the `fleet-slack` skill (`mcp__slacker__get_manifest`) or the `#plugins` / `https://slacker.<mesh-domain>` UI to copy the Slack App Manifest. The manifest configures Socket Mode, a Bot User (`Fleet Assistant` with `app_mention`, `app_mentions:read`, `chat:write`, and `reactions:write`), `reaction_added`, and User OAuth scopes (`reactions:read`, `reactions:write`, `channels:history`, `groups:history`, `im:history`, `mpim:history`, `channels:read`, `groups:read`, `users:read`, `chat:write`, `search:read`, `files:read`).
2. **Create the Slack app and store credentials in 1Password:**
   - Open `https://api.slack.com/apps` -> **Create New App** -> **From a manifest** -> pick the workspace -> paste the manifest -> create.
   - Generate an App-Level Token (`xapp-...`) with `connections:write`, install the app to obtain the User OAuth Token (`xoxp-...`) and Bot User OAuth Token (`xoxb-...`), and invite the bot into target channels (`/invite @Fleet Assistant`).
   - Store `app_token`, `user_token`, and optional `bot_token` / `signing_secret` in the 1Password `FleetAgent` vault under `plugin-slacker` (or pass `--vault` / `--item` / `--profile`).
3. **Configure accounts, channel mappings, and emoji rules:**
   ```bash
   fleet plugin setup slacker --profile personal
   fleet plugin config get slacker
   fleet plugin doctor slacker
   ```
   Configure workspace accounts, channel-to-device/repo mappings, emoji-to-harness mappings, and `allow_unmapped_send` via `fleet plugin config set slacker ...`, the Web UI (`https://slacker.<mesh-domain>` / `#plugins`), or the `mcp__slacker__*` admin tools.
4. **React in Slack:**
   React to a message in a mapped channel with `:claude:`, `:agy:`, or `:codex:`. The `slacker` plugin validates `authorized_user_id`, persists the job in its plugin data directory before acknowledging Socket Mode, emits `slack.*` events into the Fleet Event Bus (`plugin_streams`), and dispatches `fleet session` via Fleet's plugin `spawn` capability.

#### Screenshot evidence

For an existing installation, add the user scope [`files:read`](https://docs.slack.dev/reference/scopes/files.read/), reinstall the Slack app and update its user token if Slack rotates it. Restart Slacker after replacing the token. Text history works without this scope.

The listener records file IDs, names and media types, including file-only messages. It keeps private download URLs out of events. The assistant can request one screenshot for a short message or direct mention. Slacker checks admin access, reads the exact message, and downloads only a Slack-hosted PNG or JPEG. It rejects redirects, images over 4 MiB and images over 12 megapixels.

Slacker uses Apple Vision on macOS or the `tesseract` executable on Linux. The image stays local. Fleet stores up to 800 characters of extracted text with the digest event. That text can reach configured model providers like other message content. If access or recognition fails, the reference remains available for investigation.

#### Agent Slack tools & delegation

- **MCP tools (`mcp__slacker__*`, `fleet-slack` skill):** `list_accounts`, `list_channels`, `read_messages`, `send_message`, and `add_reaction` (scoped by device ACLs on managed nodes), plus admin mapping tools (`get_status`, `list_mappings`, `set_channel_mapping`, `delete_channel_mapping`, `set_emoji_mapping`, `delete_emoji_mapping`, `get_manifest`).
- **Owner `@bot` delegation to assistant:** When an account's `authorized_user_id` `@`-mentions the bot (`@Fleet Assistant ...`) in a channel, `slacker` emits a trusted `slack.delegation` event into the Event Bus to wake the always-on Fleet assistant directly.
