---
name: fleet-agents
description: >-
  Coordinate across AI agent sessions on the Fleet Nebula mesh: inspect node
  provider capabilities (`claude`, `codex`, `antigravity` across `app`, `rex`,
  and `tmux` backends), send capability-checked follow-ups, ask questions,
  read filtered ACP events, indexed artifacts/diffs, and shared session notes,
  watch lifecycle transitions, and spawn or close sessions across devices.
---

# Fleet Agents v2

Every Mac runs a single `fleet node` daemon over a persistent WebSocket to the lighthouse (`fleet node install|status|logs`).
MCP tools use the same capability-checked v2 API (`fleet_providers`, `fleet_list_agents`, `fleet_inspect_agent`, `fleet_session_events`, `fleet_session_artifacts`, `fleet_session_note`, `fleet_follow_up`, `fleet_handoff`, `fleet_ask_agent`, `fleet_spawn_agent`, `fleet_kill_agent`, `fleet_set_name`, `fleet_watch_agent`, `fleet_events_emit`, `fleet_events_list`). Pass `--json` to any CLI command for structured output.

## Capability Discovery & Session Inspection

- **Check connected nodes, providers, and backend capabilities upfront:**
  `fleet agents providers [--device D] [--json]` (or MCP `fleet_providers`)
- **List active or closed sessions:**
  `fleet agents ls [--device D] [--repo R] [--harness claude|codex|antigravity] [--state working|waiting|waiting_permission|waiting_question|waiting_process|idle|closed] [--waiting] [--all] [--json]`
- **Inspect one session (backend, effective capabilities, pending prompt, last TurnDigest, events, artifacts, notes):**
  `fleet agents inspect TARGET [--event-limit N] [--json]`
  (`TARGET` accepts friendly name, `device/name`, title, short ID, or full `session_id`.)
- **Read filtered ACP v2 events (`state_update`, `turn_digest`, `plan_update`, `artifact_update`, `diff_summary`, `tool_error`, `note_update`) without waking the session:**
  `fleet agents events TARGET [--kinds a,b] [--limit N] [--json]`
- **List or read indexed artifacts, git diff, or bounded transcript on demand:**
  `fleet agents artifacts TARGET [--kind artifact|git_diff|transcript] [--path FILE] [--final-only] [--last-n N] [--max-chars N] [--json]`
- **Read or append shared session notes without waking the session:**
  `fleet agents note TARGET [BODY] [--author NAME] [--limit N] [--json]`
- **List known directories and repos across devices:**
  `fleet agents paths [--device D] [--q TEXT] [--json]`

## Follow-ups, Handoff, Asking & Naming

- **Hand off back to the always-on assistant for the next step (especially when spawned/watched by the assistant):**
  `fleet agents handoff [--session SID] (--message TEXT | --stdin) [--next-step TEXT] [--status ready|done|blocked|needs_input|progress] [--channel CH] [--topic ID] [--json]` (or MCP `fleet_handoff`)
  (Routes automatically to the originating assistant channel and topic when watched, or `#fleet-ops` otherwise.)
- **Send a capability-checked follow-up prompt via `fleet node` (or target `assistant` / `assistant:<channel>`):**
  `fleet agents follow-up TARGET (--message TEXT | --stdin) [--mode auto|wake_idle|queue_next|steer] [--from LABEL] [--json]`
  (Fails fast with structured JSON `capability_unsupported`, `capability_unavailable`, `session_blocked`, `device_offline`, or `session_closed` if the provider/backend cannot deliver in its current state.)
- **Ask a session a question and wait for its next TurnDigest reply:**
  `fleet agents ask TARGET (--question TEXT | --stdin) [--timeout 30] [--from LABEL] [--json]`
- **Rename a session:**
  `fleet agents rename TARGET NAME [--json]`

## Watching & Event Bus

- **Subscribe to session lifecycle transitions:**
  `fleet agents watch TARGET --session SID [--on idle,waiting,closed] [--once] [--device D] [--pending] [--json]`
- **Block until a target session transitions:**
  `fleet agents watch TARGET --wait [--on idle,waiting,closed] [--timeout S] [--include-current] [--device D] [--pending] [--json]`
- **List or remove watches:**
  `fleet agents watches [--target TARGET] [--json]`
  `fleet agents unwatch WATCH_ID_OR_TARGET [--json]`
- **Event Bus CLI:**
  `fleet events [ls|tail|emit]` or MCP `fleet_watch_agent`, `fleet_events_emit`, `fleet_events_list`.

## Spawning & Closing Sessions

- **Spawn a new provider session on any online `fleet node`:**
  `fleet agents spawn --harness claude|agy|codex [--backend auto|app|rex|tmux] [--name NAME] [--device DEV] [--repo PATH] [--prompt TEXT | --prompt-file PATH | --stdin] [--policy auto|bypass|safe] [--model MODEL] [--strategy ORDER] [--json]`
  - `--backend`: `auto` picks provider default (`app` for Antigravity, `rex` for Claude/Codex); pass `--backend rex` or `--backend tmux` to force terminal execution.
  - `--repo` defaults to the current working directory when omitted on local machine.
  - Offline devices fail fast with `device_offline`.
- **Close a single session:**
  `fleet agents close TARGET [--json]`
- **Close all matching live sessions (destructive — confirm intent first):**
  `fleet agents close-all --yes [--harness claude|agy|codex|all] [--device DEV] [--json]`
