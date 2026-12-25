---
name: fleet-agents
description: >-
  Coordinate across AI agent sessions on the Fleet Nebula mesh: inspect node
  provider capabilities (`claude`, `codex`, `antigravity` across `app` and `rex`
  backends), send capability-checked follow-ups, ask questions, read filtered
  ACP events, indexed artifacts/diffs, and shared session notes, watch
  lifecycle transitions, and spawn or close sessions across devices.
---

# Fleet Agents v3

Every Mac runs a single `fleet node` daemon over a persistent WebSocket to the lighthouse (`fleet node install|status|logs`) and serves the slim 7-tool MCP gateway (`fleet_peers`, `fleet_message`, `fleet_watch`, `fleet_spawn`, `fleet_skill`, `fleet_tools_search`, `fleet_tool_call`) over `node.sock` via `fleet mcp bridge`. Pass `--json` to any CLI command for structured output.

## Capability Discovery & Session Inspection

- **Check connected nodes, providers, and backend capabilities upfront:**
  `fleet agents providers [--device D] [--json]` (or MCP `fleet_peers(action="providers")`)
- **List active or closed sessions:**
  `fleet agents ls [--device D] [--repo R] [--harness claude|codex|antigravity] [--state working|waiting|waiting_permission|waiting_question|waiting_process|idle|closed] [--waiting] [--all] [--json]` (or MCP `fleet_peers(action="list")`)
- **Inspect one session (backend, effective capabilities, pending prompt, last TurnDigest, events, artifacts, notes):**
  `fleet agents inspect TARGET [--event-limit N] [--json]` (or MCP `fleet_peers(action="inspect", agent_id=TARGET)`)
  (`TARGET` accepts friendly name, `device/name`, title, short ID, or full `session_id`.)
- **Read filtered ACP v2 events (`state_update`, `turn_digest`, `plan_update`, `artifact_update`, `diff_summary`, `tool_error`, `note_update`) without waking the session:**
  `fleet agents events TARGET [--kinds a,b] [--limit N] [--json]` (or MCP `fleet_peers(action="events", agent_id=TARGET)`)
- **List or read indexed artifacts, git diff, or bounded transcript on demand:**
  `fleet agents artifacts TARGET [--kind artifact|git_diff|transcript] [--path FILE] [--final-only] [--last-n N] [--max-chars N] [--json]` (or MCP `fleet_peers(action="artifacts", agent_id=TARGET)`)
- **Read or append shared session notes without waking the session:**
  `fleet agents note TARGET [BODY] [--author NAME] [--limit N] [--json]` (or MCP `fleet_message(action="note", agent_id=TARGET)`)
- **List known directories and repos across devices:**
  `fleet agents paths [--device D] [--q TEXT] [--json]`

## Follow-ups, Handoff, Asking & Naming

- **Hand off back to the always-on assistant for the next step (especially when spawned/watched by the assistant):**
  `fleet agents handoff [--session SID] (--message TEXT | --stdin) [--next-step TEXT] [--status ready|done|blocked|needs_input|progress] [--channel CH] [--topic ID] [--json]` (or MCP `fleet_message(action="handoff")` with optional typed `decisions`, `constraints`, `open_questions`, `artifact_refs`, `outcome`, `idempotency_key`)
  (Routes automatically to the originating assistant channel and topic when watched, or `#general` otherwise.)
- **Send a capability-checked follow-up prompt via `fleet node` (or target `assistant` / `assistant:<channel>`):**
  `fleet agents follow-up TARGET (--message TEXT | --stdin) [--mode auto|wake_idle|queue_next|steer] [--from LABEL] [--json]` (or MCP `fleet_message(action="follow_up")` with optional `idempotency_key`)
  (Fails fast with structured JSON `capability_unsupported`, `capability_unavailable`, `session_blocked`, `device_offline`, or `session_closed` plus one-click `fallback_links` if the provider/backend cannot deliver in its current state.)
- **Ask a session a question and wait for its next TurnDigest reply:**
  `fleet agents ask TARGET (--question TEXT | --stdin) [--timeout 30] [--from LABEL] [--json]` (or MCP `fleet_message(action="ask")`)
- **Rename a session:**
  `fleet agents rename TARGET NAME [--json]` (or MCP `fleet_message(action="rename")`)

## Watching, Skills, Extended Tools & Event Bus

- **Subscribe to or wait on session lifecycle transitions:**
  `fleet agents watch TARGET --session SID [--on idle,waiting,closed] [--once] [--device D] [--pending] [--json]` (or MCP `fleet_watch`)
- **Block until a target session transitions:**
  `fleet agents watch TARGET --wait [--on idle,waiting,closed] [--timeout S] [--include-current] [--device D] [--pending] [--json]` (or MCP `fleet_watch(action="wait")`)
- **Read synced skills + companion script paths + declared MCP schemas on demand:**
  MCP `fleet_skill(action="list" | "read", slug=...)`
- **Search and invoke extended tools (Memory, Slack, Event Bus, tagged MCP/personal tools):**
  MCP `fleet_tools_search` + `fleet_tool_call` (or `fleet events [ls|tail|emit]`)

## Spawning & Closing Sessions

- **Spawn a new provider session on any online `fleet node`:**
  `fleet agents spawn --harness claude|agy|codex [--backend auto|app|rex] [--name NAME] [--device DEV] [--repo PATH] [--prompt TEXT | --prompt-file PATH | --stdin] [--policy auto|bypass|safe] [--model MODEL] [--strategy ORDER] [--json]` (or MCP `fleet_spawn`)
  - `--backend`: `auto` picks provider default (`app` for Antigravity, `rex` for Claude/Codex); pass `--backend rex` to force Rex terminal execution.
  - `--repo` defaults to the current working directory when omitted on local machine.
  - Offline devices fail fast with `device_offline`.
- **Close a single session:**
  `fleet agents close TARGET [--json]` (or MCP `fleet_spawn(action="close", agent_id=TARGET)`)
- **Close all matching live sessions (destructive — confirm intent first):**
  `fleet agents close-all --yes [--harness claude|agy|codex|all] [--device DEV] [--json]` (or MCP `fleet_spawn(action="close_all")`)

## Remote Mesh Recovery (`fleet recover`)

When a remote Mac's Nebula certificate expires or loses mesh connectivity, use an agent session backchannel (`claude` / `antigravity`) to recover non-interactively in three steps:

1. **On the stranded remote Mac**, print a compact recovery request block:
   `fleet recover request`
2. **On the lighthouse or an admin Mac**, approve the block (rejects revoked devices with 403 and mismatched keys with 409):
   `fleet recover approve --block /tmp/recover.req` (or `--block -` via stdin; add `--passphrase-stdin` if piping passphrase)
3. **On the remote Mac**, apply the returned `FLEET RECOVER RESPONSE` block, run `nebula -test`, reload Nebula, and verify lighthouse reachability:
   `sudo fleet recover apply --block /tmp/recover.resp` (or pipe via `--block -`)
