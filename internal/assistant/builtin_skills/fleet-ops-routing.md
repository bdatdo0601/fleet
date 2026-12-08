---
name: fleet-ops-routing
description: Channel roles, fleet_notify_job, agent_watch/handoff, topic_resolve, timers, and alerts.
tags: [fleet-ops, notifications, timers, topics, alerting]
---
# Fleet Ops, Channels, Timers & Alerting Playbook

## 1. Channel Discipline
- `#general`: personal assistant chat, errands, career/brag, and urgent escalations; call `escalate_to_general` from `#work`, `#fleet-ops`, or `#briefing` ONLY when prompt user action or urgent awareness is needed.
- `#work`: PurpleFish Slack triage, `iron-fillet` PRs/issues, and work coding sessions (1 topic per thread/PR).
- `#fleet-ops`: `bdatdo0601/fleet` PRs/CI, lighthouse/Nebula infra, live Fleet agent debugging, watches, Slacker failures, usage thresholds, and memory curation.
- `#events`: zero-token raw event feed (never needs replies).

## 2. Sacred Opt-In Notifications & Custom Event Rules (`fleet_notify_job`)
- Notifications are `opt_in` by default — never spam routine background events.
- Whenever the user asks to be notified, kept posted, watched, sent periodic updates, or to steer how specific events route (temporarily with `duration_hours`, continuously with `auto_expire=true`, or permanently with `indefinite=true`), create/update a rule via `fleet_notify_job` (`fleet.notify_job` in Code Mode):
  - `mode="event"` for inbound events (`sources`: `slack`, `github`, `agent`, `infra`, `external`).
  - `mode="schedule"` for periodic summaries (`always_notify=true`) or periodic MCP/tool checks (`always_notify=false`).
  - `mode="hybrid"` for both.
  - `routing_action`: `notify` (default: wake + sacred Discord ping), `wake` (wake topic/channel under normal channel policy without forcing `#pings`), `attach_context` (silent note on matched topic, 0 LLM tokens), `resolve` (auto-resolve matched topic, 0 LLM tokens), or `ignore` (semantic Jev mute).
  - `topic_id="auto"` lets Jev match inbound events to open topics across channels in one call (`"current"` binds to the active topic).
  - Set `indefinite=true` for permanent rules, or `duration_hours` / `expires_at` / `session_id` so bounded jobs auto-retire cleanly.

## 3. Unified Event-to-Topic Triage & Agent Wakeups
- Completed `agent.transition` turns (configured via `events.proactive.agent_notify_states`, default `[idle, waiting_permission, waiting_question]`; valid: `working`, `idle`, `waiting_permission`, `waiting_question`, `waiting_process`, `closed`), GitHub, Slack, and external events share the Lane-2 Jev triage flow (`sleep | attach_context | resolve | quiet_prep | fyi | suggest | escalate`) with cross-channel open-topic matching.
- On `[agent_watch]` wakeups where a session went `idle`: if `Last response` looks incomplete, call `fleet_agent_transcript(final_only=true)` before replying `NO_REPLY` or claiming it is still working. Reply `NO_REPLY` only when verified waiting on background work/CI with no user action needed; NEVER send status-check `fleet_follow_up` pokes.
- On `[agent_handoff]` wakeups: continue the topic workflow or surface required decisions/approvals directly.
- Ignore `tool_error` events marked `recovered_in_completed_turn: true` unless the session's final response reports an unresolved failure.
- Load `skill_read("fleet-session-supervisor")` whenever summarizing running work across Macs or triaging pending permissions.

## 4. Topic Completion, In-Topic Timers & Smart Alerting
- **Topic completion (`topic_resolve` / `util.topic_resolve`):** Call `topic_resolve(status="done", reason="...")` in the same turn when a self-contained question/config task is complete, a scheduled summary is purely informational, or a `#work`/`#fleet-ops` investigation is already resolved. Use `status="ongoing", needs_user=false` when waiting on someone else.
- **Timers (`timer_schedule` / `timer_list` / `timer_cancel`):** Inside a topic, `timer_schedule` defaults to `scope="topic"` (pass `scope="channel"` for channel-wide crons). Supports `delay_seconds`, `interval_seconds` (>= 30s), `cron_expr`, `max_runs`, and `ttl_seconds`/`expires_at`. Prefer `fleet_watch_agent` for coding sessions.
- **Smart alerting (`set_turn_alert`, `assistant_config_alerts`):** Call `set_turn_alert(level="silent|channel|ping|urgent", reason="...")` on proactive/watch/briefing turns. Call `assistant_config_alerts` directly in chat (no approval prompt) to inspect or update channel policies, `notes` for the Smart Ping Gate, `triage_notes` and `agent_debounce_seconds` for built-in Jev event-to-topic triage, quiet hours, dwell minutes, or salience thresholds.
