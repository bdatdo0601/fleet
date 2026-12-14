---
name: fleet-ops-routing
description: Channel roles, Event Digest, tiered fleet_notify_job rules, agent_watch/handoff, topic_resolve, timers, and alerts.
tags: [routing, digest, notifications, timers, topics, alerting]
---
# Channels, Event Stream, Digest, Timers & Alerting Playbook

## 1. Channel Discipline
- `#general`: personal assistant chat, errands, `bdatdo0601/fleet` / lighthouse ops, and urgent escalations; call `escalate_to_general` from `#work` or background runs ONLY when prompt user action or urgent awareness is needed.
- `#work`: PurpleFish Slack triage, `iron-fillet` PRs/issues, and work coding sessions (1 topic per thread/PR).
- `#events`: zero-token raw ingest log (never needs replies).
- **Event Digest (Inbox modal / `assistant_digest_items`):** background batches, low-urgency CI/Slack/session completions, and routine ops notices collect here instead of spamming `#general` or `#work`.

## 2. Interacting with the Event Digest (`fleet_digest_list` / `fleet_digest_act`)
- The Event Digest is a 90-day ledger with explicit read/disposition state: viewing items in the Attention Inbox does not mark them read automatically; items leave `unread` via triage or explicit actions (`Done`, `Mark all read`, `Mute similar`, or `fleet_digest_act`), so `fleet_digest_list(status="unread")` lists items still awaiting review.
- When the user asks *"how's my digest?"*, *"anything need flagging?"*, or *"anything unread?"*, call `fleet_digest_list(status="unread")` (`fleet.digest_list` in Code Mode) first, group high-signal items concisely, and offer to escalate, mark read, or mute similar patterns.
- Use `fleet_digest_act(action="escalate"|"mark_read"|"mark_unread"|"mute", id=..., channel_id="general"|"work", note="...", hours=...)` to act on a digest card (`status="read"` or `"all"` inspects earlier ledger entries).
- When a turn starts with `[Escalated from Event Digest]`, inspect the `User prompt / focus:` block carefully and focus your investigation/action on that exact request using read-only tools (`fleet_inspect_agent`, `fleet_events_list`, or external `mcp__*` read tools) before replying.

## 3. Tiered Event Stream Rules (`fleet_notify_job`) & Learned Preferences
- Notifications are `opt_in` by default. Whenever the user asks to be notified, kept posted, watched until complete, or to steer event routing, create/update a rule via `fleet_notify_job` (`fleet.notify_job`):
  - **Tier 0 (`match_query`, 0 tokens):** space-separated AND query with comma-OR, negation (`!=` / `-`), wildcards (`*`), and severity comparisons (`severity>=warn`). Fields: `type`, `source`, `severity`, `actor`, `subject`, `channel`, `repo`, `branch`, `session`, `device`, `harness`, `state`, `old_state`, `close_reason`, `title`, `text`. Example: `type:agent.* session:<id> state:idle,waiting_permission,waiting_question,closed`.
  - **`evaluator`:** `deterministic` (Tier 0 `match_query` only, 0 tokens), `jev` (default fast classifier), `haiku` (fast LLM after Tier 0 + debounce), or `llm` (full model when nuance is required).
  - **`debounce_seconds`** (`0-600`): settle bursty events before invoking `jev`/`haiku`/`llm`.
  - **`auto_complete: true`:** automatically retires the rule (`status="completed"`) once it triggers — ideal for *"watch this until it completes"*.
  - **`mode`:** `event` (inbound stream), `schedule` (periodic check every `interval_minutes`), or `hybrid` (event trigger + periodic fallback check, e.g. *"check every 15m until done"*).
  - **`routing_action`:** `notify` (wake + loud Discord alert), `wake` (channel policy), `attach_context` (silent note, 0 LLM), `resolve` (auto-resolve topic, 0 LLM), or `ignore` (suppress).
- User escalations, dismissals, and mutes feed into `_agent/memory/STREAM_PREFS.md` (readable/editable via `vault_read` / `vault_write`) so Jev adapts salience and channel preferences over time.

## 4. Watches, Timers & Topic Completion
- **Watching a Fleet session:**
  - Prefer `fleet_watch_agent(target=...)` when watching inside an active chat topic (debounced `30s` on `idle` through Jev so mid-turn pauses are suppressed silently, while `waiting_permission`, `waiting_question`, and `closed` wake immediately).
  - Combine with `fleet_notify_job(mode="hybrid", session_id=..., interval_minutes=15, auto_complete=true)` if the user explicitly asks for periodic fallback checks until completion.
- On `[agent_watch]` idle wakeups: if `Last response` looks incomplete, call `fleet_agent_transcript(final_only=true)` before replying `NO_REPLY`. NEVER send status-check `fleet_follow_up` pokes.
- **Cross-channel Topic Board & Tools (`topic_*` / `util.topic_*`):**
  - `topic_list` & `topic_read`: inspect open or archived topics across all channels (`#general`, `#work`, etc.), including recent messages, bound sessions, pending approvals, and Slack bindings.
  - `topic_reassign`: if Jev misrouted a user chat request, call `topic_reassign` before running any side-effecting tool; it moves the message, deletes any empty auto-created topic, requeues into the right topic, and ends the misrouted turn silently (max 1 bounce).
  - `topic_merge`: consolidate duplicate or related alert topics (same or cross-channel) via `source_topic_ids` + `target_topic_id` (defaults to current topic); returns absorbed context inline so you can process everything in the same turn.
  - `topic_update`: rename, pin/unpin, or move a topic to another writable channel.
  - `topic_resolve(status="done"|"archived"|"ongoing", topic_id|topic_ids)`: mark one or batch topics resolved — **EXCEPT** do NOT resolve a topic while other watched sessions or active timers on the same topic are still running!
  - `schedule.topic_lifecycle` runs every 2m via the Event Filter Stream (Tier 0 deterministic ops/Slack/orphan prune -> Tier 1 Jev idle + 4h `needs_user` decay -> Tier 2 fast-model board hygiene).
- **Timers (`timer_schedule` / `timer_list` / `timer_cancel`):** Use for timed reminders or non-Fleet polling; defaults to `scope="topic"` inside a topic (use `scope="channel"` for channel crons).
- **Smart alerting (`set_turn_alert`, `assistant_config_alerts`):** Use `set_turn_alert(level="silent|channel|ping|urgent")` on proactive turns, and `assistant_config_alerts` to inspect or tune channel policies, `triage_notes`, `agent_debounce_seconds`, or quiet hours.
