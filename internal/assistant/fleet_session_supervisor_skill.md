---
name: fleet-session-supervisor
description: Playbook for live running-work briefings, context-rich follow-ups, and parallel-safe permission triage/escalation across agy, claude, and codex sessions.
tags: [agents, sessions, supervision, permissions, streaming]
---
# Fleet Session Supervisor Playbook

Use this skill whenever the user asks what coding agents are doing, wants to follow up on running or idle work, or when a session transitions to `waiting_permission` / `waiting_question`.

## 1. Running-Work Chat Briefings (Zero-Noise Status)
- **Start with `fleet_list_agents`** (no parameters needed, or filter by `device` / `harness` / `state`).
  - Do **NOT** send status-check `fleet_follow_up` pokes to running or waiting sessions.
  - Read `live_progress` (`phase`, `steps`, `recent_text`, `files_touched`, `commands_run`, `links`, `last_error`), `pending_action`, `git_diff_stat`, `last_digest`, and `effective_capabilities` directly from the snapshot.
  - Treat `state == "idle"` as authoritative that the turn stopped; clearly distinguish `working` (active turn) vs `waiting_process` (waiting on background subagents/processes) vs `idle` (turn finished).
  - When the user asks whether a session finished, or when `last_digest.final_assistant` looks like an in-progress narration or disagrees with `state`/`updated_at`, call `fleet_agent_transcript(agent_id=..., final_only=true)` (or `last_n=6`) to verify ground-truth final output before claiming the session is still working.
- **Organize the briefing by urgency:**
  1. **Needs You (`waiting_permission` / `waiting_question`):** State session name, device/harness, what it is asking (`pending_action.tool` + `pending_action.detail`), how long it has been waiting, and whether remote reply is available (`effective_capabilities.remote_approve.ok`).
  2. **Working (`working`):** Give 1 crisp line per session with current `live_progress.phase`, completed/total `steps` if present, key `files_touched`, and any `last_error` or PR `links`.
  3. **Waiting on Background (`waiting_process`):** Note active subagents or background commands (`pending_action.detail`).
  4. **Recently Idle (`idle`):** Summarize `last_digest.final_assistant` and `git_diff_stat` so the user knows what finished.
- **Drill down only when asked or when `live_progress` is thin:** Call `fleet_inspect_agent`, `fleet_session_artifacts(kind="git_diff")`, or `fleet_agent_transcript(last_n=12)`.

## 2. Context-Rich Follow-Ups
- Before sending `fleet_follow_up`, check `live_progress`, `last_digest`, and `effective_capabilities` so your prompt references the exact current branch, files, or error rather than repeating context.
- Pick the right delivery mode:
  - `mode="steer"` when `effective_capabilities.steer_mid_turn.ok` is true (Codex `app-server` active turn).
  - `mode="queue_next"` when `state == "working"` and `queue_while_busy.ok` is true.
  - `mode="wake_idle"` when `state == "idle"`.
- Note: standalone Claude sessions without Rex or tmux have remote interaction disabled; tell the user to attach or restart the session under Rex/tmux.

## 3. Permission Triage & Escalation (`fleet_respond_agent`)
- **Check `effective_capabilities.remote_approve` first:**
  - If `ok` is false (for example `agy:app`), do **not** call `fleet_respond_agent`. Summarize the pending prompt + `live_progress` context and tell the user to approve in Antigravity App or Web.
- **Low-risk auto-approval (trusted Macs only):**
  - When `waiting_permission` is strictly a read-only file/search tool (`read_file`, `grep`, `glob`) or a clean local test/lint/build/git-read command (`go test`, `go vet`, `make check`, `node --test`, `git status/diff/log`), call `fleet_respond_agent(agent_id=..., decision="approve", action_id=..., reason=...)`. It executes immediately and logs a session note.
- **Escalate everything else with JIT context:**
  - For file writes outside safe checks, `git push`, `rm`, deploys, `approve_session` grants, `waiting_question` choices, or untrusted devices: call `fleet_respond_agent` directly so Fleet pauses with a 1-tap HITL approval card, and provide a 2-line JIT summary (why the agent wants it + what changed so far).
  - If a prompt occurs during a watch turn in `#work` and needs urgent user action, call `escalate_to_general` with the concise blocker and diff summary.

## 4. Parallel Direct-Access Etiquette
- The user may approve or answer directly in Antigravity, Codex, or Rex/tmux at any time.
- If `fleet_respond_agent` returns `action_already_resolved`, treat it as already handled by the user locally and refresh status instead of retrying.
