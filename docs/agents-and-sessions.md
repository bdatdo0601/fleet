[← Back to README](../README.md)

# Agents, Sessions & Memory

`fleet` coordinates native **Claude Code**, **Codex CLI**, and **Antigravity** sessions across every Mac in your mesh without wrapping or replacing the underlying harnesses. You can monitor, follow up, and coordinate sessions remotely, then drop directly into the native CLI or app at your desk.

See also: [Chat Sessions Drawer Design](chat-sessions-drawer-design.md) · [Command Reference](commands.md)

## Agent sessions & `fleet node` (MCP)

`fleet serve` brokers live session discovery, ACP v2-shaped filtered events, on-demand artifact/transcript reads, watches, and capability-checked control in `~/.fleet/agents.db` on the lighthouse across all active Macs (`admin` and `managed` alike).

- **`fleet node` per-Mac daemon:** Each Mac runs `fleet node` (`fleet node install`, per-user `gui/<uid>` LaunchAgent `io.github.bdatdo0601.fleet.node`) maintaining a persistent WebSocket control plane (`/v1/node/ws`) to the lighthouse, receiving local UDS lifecycle hooks (`fleet agent-hook`), reconciling live provider state (`claude`, `codex`, `antigravity` across `app`, `rex`, and `tmux` backends), and serving on-demand diff/artifact/transcript RPCs (`node.read_artifact`, `node.follow_up`, `node.respond_pending`, `node.spawn`, `node.close`).
- **Auto-configured everywhere:** `fleet init`, `fleet join`, and `fleet sync` register `fleet mcp bridge --harness <name>` as a thin stdio-to-UDS MCP forwarder alongside lifecycle hook handlers and canonical core skills (`~/.local/share/fleet/skills`) for whichever harnesses exist on each Mac (**Claude Code**, **Codex CLI**, and **Antigravity**). Run `fleet mcp status` or `fleet mcp install` to inspect or refresh manually. In Codex CLI, approve new hook entries once via `/hooks` when prompted.
- **Friendly session names & titles:** Sessions automatically pick up harness titles (Claude `customTitle`/`aiTitle`, Codex `thread_name`, Antigravity `conversation_summaries`) and derive short handles (`name`), or can be renamed anytime with `fleet agents rename`. Peer tools accept `name`, `device/name`, `title`, short ID, or `session_id`.
- **Permission, question & capability tracking:** Sessions report `working`, `waiting_permission`, `waiting_question`, `waiting_process`, `idle`, or `closed`, alongside `pending_action` metadata, last `TurnDigest`, and `effective_capabilities` (`follow_up_idle`, `queue_while_busy`, `steer_mid_turn`, `remote_approve`, `live_stream`, `turn_reply_capture`). Follow-ups validate against live provider capabilities upfront and return structured error JSON (`capability_unsupported`, `capability_unavailable`, `session_blocked`, `device_offline`, `session_closed`, `action_already_resolved`) when a path is unavailable.
- **Slim 7-tool gateway hosted on `fleet node` (`node.sock`):**
  - **Session coordination:** `fleet_peers`, `fleet_message` (follow-up, question reply, permission approval, session note/rename), `fleet_watch`, `fleet_spawn` (also supports `close`)
  - **On-demand skills & dynamic Fleet tools:** `fleet_skill` (reads synced skill instructions/scripts and attaches any declared `mcp_tools`), `fleet_tools_search`, `fleet_tool_call` (proxies tag-matched external MCP tools through `/v1/fleet/mcp/*`, gated by node tags via `fleet set-tags`)
  - **CLI & core skills:** Core capabilities (`fleet-agents`, `fleet-browser`, `fleet-memory`, `fleet-slack`) use progressive-disclosure skills backed by `fleet` CLI commands so session startup stays compact.
  - **Shared agent browser (`fleet browser`):** Run `fleet browser setup` to have `fleet node` supervise a single prompt-free Chrome instance on CDP `127.0.0.1:9222` (non-default `--user-data-dir`) shared by Claude Code, Codex CLI, Antigravity, and Playwright MCP (`fleet browser status|ensure|open|restart|stop`).
- **CLI inspection & control:** Run `fleet agents providers` to check node/backend capabilities, `fleet agents ls [--waiting] [--state ...]` to list sessions, `fleet agents inspect TARGET` / `fleet agents events TARGET` / `fleet agents artifacts TARGET` to inspect state and transcripts, `fleet agents follow-up TARGET "..."` or `fleet agents handoff "..."` to send follow-ups or hand off back to `assistant`, `fleet agents ask TARGET "..."` to wait on a `TurnDigest` reply, `fleet agents rename [TARGET] NAME` to rename a session, or `fleet agents watch TARGET [--wait]` to subscribe or block on lifecycle transitions.

### Syncing Claude and ChatGPT/Codex app sessions

When you spawn a chat in the ChatGPT app or Codex Desktop (`codex app-server`), `fleet node` creates a matching Fleet session and opens an attached Rex terminal (`codex resume --remote unix://`) when Rex is running. When you spawn a session in Claude Desktop (`Claude.app`) or `claude remote-control`, Fleet hooks track it as a `claude:app` session with live JSONL streaming.

Archiving or deleting a thread in Codex/ChatGPT or archiving a Claude session (`~/.claude/projects/<project>/<id>/archived.json` or Claude Desktop metadata) closes the matching Fleet session and stops any managed Rex or tmux terminal. Closing a Codex or Claude session in Fleet (including `fleet session <harness> kill` and `kill-all`) archives the matching thread or transcript mark while keeping history on disk. Closing a Fleet-managed Codex Rex session (killing the Rex session or exiting Codex) also closes the matching Fleet session and archives the Codex thread. Closing the Codex window without archiving or closing only a Rex window leaves managed sessions running.

To archive a Codex chat from Fleet, the node needs a thread UUID and access to the local Codex app server. If the archive request fails, Fleet logs a warning and still closes the terminal. An offline node cannot archive a Codex thread.

Fleet waits 25 seconds before reporting a Codex permission request. Requests that resolve during that time do not require your attention. Codex questions appear immediately.

## Shared agent memory

`fleet serve` stores a shared, cross-harness agent memory space in `~/.fleet/memory.db` (SQLite + FTS5 + revision history) on the lighthouse, scoped by `global`, `repo:<name>` (resolved from `git origin` so checkouts and worktrees share one scope), and `device:<name>`.

- **Automatic `SessionStart` injection:** Every new `claude`, `codex`, or `antigravity` session receives standing `always` preferences and a compact index of recent `searchable` notes at `SessionStart`, cached locally in `~/.fleet-cache/` for offline fallback.
- **Cross-harness memory tools:** All three harnesses can discover `fleet_memory_search`, `fleet_memory_get`, `fleet_memory_set`, and `fleet_memory_delete` on demand via `fleet_tools_search` / `fleet_tool_call` alongside the `fleet-memory` skill (`fleet memory` CLI).
- **One-way local backup:** `fleet memory import` (and automatic `fleet sync`) harvests local `~/.claude/projects/*/memory/*.md` (and `~/.codex/memories/*.md`) up to the lighthouse without overwriting `human`-edited or `locked` entries.
- **Async LLM curator (optional):** Configure an OpenRouter or OpenAI-compatible curator on the lighthouse from an admin Mac using 1Password (`fleet memory curator setup --provider openrouter --model openai/gpt-6-luna --op-ref "op://Vault/OpenRouter/credential"`). It runs automatically in the background to filter noise, merge duplicates, and auto-apply `global` promotions by default (opt out of any rule with `fleet memory rm`, or pass `--review-global` during setup to stage `global` promotions into `fleet memory review` / `approve` / `reject`).
- **Human CLI curation:** `fleet memory ls|search|get|set|edit|rm|promote|history|revert|context`.

## Shared communication style guide (`fleet style`)

The lighthouse stores a canonical communication style guide at `_agent/STYLE.md` in the Assistant vault (seeded with an engineering-adapted ASD-STE100 guide and included in the Assistant's system prompt).

- **View or update from any admin Mac or the Web Console:** Edit `_agent/STYLE.md` in Web UI `#skills` (`Agent` tab) or use `fleet style show|set|edit` (`GET /v1/style-guide` and admin `PUT /v1/style-guide`).
- **One-off machine rollout with conflict detection:**
  ```sh
  fleet style check               # inspect local targets and flag drift or existing style rules
  fleet style diff                # preview unified diffs before writing
  fleet style install             # inject into ~/.claude/CLAUDE.md, ~/.codex/AGENTS.md, and Antigravity plugin
  fleet style uninstall           # cleanly remove Fleet-managed blocks and plugin
  ```
- **Safe coexistence:** Claude and Codex use fenced `<!-- fleet:style-guide:start -->` ... `<!-- fleet:style-guide:end -->` blocks that preserve surrounding rules, while Antigravity installs a dedicated `fleet-style` global plugin (`~/.gemini/config/plugins/fleet-style/`). Conflicts prompt interactively (`[a]pply`, `[e]dit`, `[s]kip`, `[q]uit`) or require `--force` in non-interactive mode.

## Session management (`fleet session`)

`fleet session` replaces the chezmoi `claude-session` and `agy-session` shell scripts with native Go session management for **Claude Code** (`claude`), **Antigravity** (`agy` / `antigravity`), and **Codex CLI** (`codex`).

- **Prerequisite check & setup:**
  ```bash
  fleet session setup --check    # inspect tmux, rex, CLIs, tmux extended-keys, and hooks
  fleet session setup            # install missing tmux via brew and configure hooks
  ```
- **Interactive sessions (`agy` defaults to the Antigravity desktop app so sessions sync to desktop & phone, with `--rex` / `--tmux` optional; `claude` and `codex` default to Rex with a split terminal pane in the same directory, or `--tmux`):**
  ```bash
  fleet session agy start my-task ~/workspace/repo       # Antigravity app (syncs to desktop & phone)
  fleet session agy start --rex my-task ~/workspace/repo # Rex CLI session (optional)
  fleet session claude start my-task ~/workspace/repo
  fleet session codex start --tmux my-task ~/workspace/repo
  fleet session claude attach my-task
  fleet session claude list
  fleet session claude resume my-task ~/workspace/repo <SESSION_UUID>
  fleet session claude kill my-task
  fleet session claude kill-all
  fleet session claude upgrade   # stops sessions, upgrades CLI, resumes exact conversations in place
  ```
- **Task-seeded sessions (`start-task`):** Reads a multiline prompt from stdin and launches safely:
  - `claude`: `--permission-mode manual --remote-control <NAME>` (manual tool approvals)
  - `agy`: submits a native conversation to the Antigravity app by default (or `--sandbox --mode plan --remote-control --prompt-interactive <PROMPT>` with `--rex` / `--tmux`)
  - `codex`: `-s workspace-write -a on-request` (workspace-write sandbox, on-request approvals) and automatically starts `codex remote-control` (sharing `codex app-server daemon` with the mobile app; disable Remote Control in Codex Desktop Settings if Desktop holds the host's slot)

### Cutover from shell launchers (`claude-session` / `agy-session`)

`fleet session` preserves the exact tmux session prefixes (`claude-`, `agy-`), Rex labels, and pane metadata options (`@claude_session`, `@agy_session`, `@claude_exit_option`, `@agy_exit_option`, `@agy_managed`) used by the chezmoi scripts.

1. Upgrade `fleet` everywhere (`fleet sync` on the lighthouse and target Macs).
2. Run `fleet session setup` on each Mac to update `~/.gemini/config/hooks.json` (`agy-session` entry) to call `fleet session agy __hook`.
3. Replace `~/.customscripts/claude-session` and `~/.customscripts/agy-session` (or add shell aliases/shims):
   ```sh
   alias claude-session='fleet session claude'
   alias agy-session='fleet session agy'
   ```
   Once `fleet session` is verified, remove the old bash scripts from `~/.local/share/chezmoi/dot_customscripts/` and apply chezmoi.
