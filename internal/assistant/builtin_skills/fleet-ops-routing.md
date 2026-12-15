---
name: fleet-ops-routing
description: Channel roles, Event Filter Stream (noise/digest/escalate), EDF Triage, agent_watch/handoff, provenance traces, timers, and self-configuration.
tags: [routing, digest, notifications, timers, topics, alerting, provenance]
---
# Channels, Event Stream, Digest, Timers & Alerting Playbook

## 1. Channel Discipline
- `#general`: personal assistant chat, errands, `bdatdo0601/fleet` / lighthouse ops, and urgent escalations; call `escalate_to_general` from `#work` or background runs ONLY when prompt user action or urgent awareness is needed.
- `#work`: PurpleFish Slack triage, `iron-fillet` PRs/issues, and work coding sessions (1 topic per thread/PR).
- `#events`: zero-token raw ingest log (never needs replies).
- **Event Filter Stream & Event Digest (`assistant_digest_items`):** Deterministic ingress routes each normalized `fleet.event.v1` event into `noise`, `digest` (0-LLM coalescing), or `escalate` (immediate Assistant Inbox turn).

## 2. Interacting with the Event Digest (`fleet_digest_list` / `fleet_digest_act`)
- Canonical digest statuses: `open` (Settling / Ready), `notified`, `investigating`, `handled`, `noise`. Viewing items in the Attention Inbox does not mark them handled automatically; items leave `open` via triage or explicit actions (`Done`, `Mark all read`, `Ignore Matching Events`, or `fleet_digest_act`).
- When the user asks *"how's my digest?"*, *"anything need flagging?"*, or *"anything open?"*, call `fleet_digest_list(status="open")` (`fleet.digest_list` in Code Mode) first, group high-signal items concisely, and offer to escalate, mark read/done, or ignore future matching events at Ingress.
- Use `fleet_digest_act(action="escalate"|"mark_read"|"mark_unread"|"mute", id=..., channel_id="general"|"work", note="...", hours=...)` to act on a digest card (`status="handled"` or `"all"` inspects earlier ledger entries).
- When a turn starts with `[Escalated from Event Digest]`, inspect the `User prompt / focus:` block carefully and focus your investigation/action on that exact request using read-only tools (`fleet_inspect_agent`, `fleet_events_list`, or external `mcp__*` read tools) before replying.

## 3. Deterministic Ingress Rules, Provenance Traces & Self-Configuration
- **Why was an event surfaced, silenced, or approval-gated?** Call `fleet_events_trace(event_id=..., digest_id=..., approval_id=...)` to inspect the full `assistant_event_decisions` timeline (`ingress -> digest -> triage -> inbox -> hitl -> notify`), trust verdict (`trusted` / `untrusted` + `trust_source`), and HITL effect class (`read_only`, `internal_write`, `external_effect`, `host_privileged`).
- **DLQ Inspection:** Call `fleet_events_dead_list` to inspect quarantined `dead_events` (poison pills or invalid ingestion webhooks); use `fleet_events_dead_action(action="replay"|"discard", id=...)` in direct user chat to recover or discard.
- **Self-Configuration on user request** (e.g. *"show me less of these briefings"*, *"stop alerting me on pushes"*, *"only notify me for urgent CI failures"*):
  - Prefer `assistant_config_alerts` (in trusted direct user chat):
    - `add_ingress_rule` / `update_ingress_rule` / `remove_ingress_rule` with `match_query` and `sink="noise"|"digest"|"escalate"` (and optional `hours` / `expires_at` for temporary rules).
    - `stream_prefs_append` / `stream_prefs` to update `_agent/memory/STREAM_PREFS.md` directly.
    - `set_global` with `triage_notes`, `max_pending_digests`, `digest_times`, `quiet_hours_start`, `quiet_hours_end`, or `set_channel` for channel ping policy.
  - Or use `fleet_events_mute(action="mute"|"snooze"|"unmute", ...)` which stores expiring `sink: "noise"` ingress rules.
  - **Immutable security boundaries:** `events.trust_rules`, `events.inbox`, `host_access`, and `auto_approve` cannot be altered from chat tools.

## 4. Watches, Timers & Topic Completion
- **Watching a Fleet session:** Prefer `fleet_watch_agent(target=...)` inside an active chat topic. On `[agent_watch]` idle wakeups: if `Last response` looks incomplete, call `fleet_agent_transcript(final_only=true)` before replying `NO_REPLY`.
- **Cross-channel Topic Board & Tools (`topic_*`):** `topic_list`, `topic_read`, `topic_reassign`, `topic_merge`, `topic_update`, `topic_resolve`. Do NOT resolve a topic while watched sessions or active timers on the same topic are still running.
- **Timers (`timer_schedule` / `timer_list` / `timer_cancel`):** Use for timed reminders or non-Fleet polling; defaults to `scope="topic"` inside a topic.
- **Smart alerting (`set_turn_alert`, `assistant_config_alerts`):** Use `set_turn_alert(level="silent|channel|ping|urgent")` on proactive turns.
