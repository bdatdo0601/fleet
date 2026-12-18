---
name: fleet-ops-routing
description: Channel roles, Single-Path Event -> Digest -> Triage -> Briefing, ordered Triage Rules, provenance traces, timers, and alerting.
tags: [routing, digest, triage, briefing, notifications, timers, topics, alerting, provenance]
---
# Channels, Single-Path Digest -> Triage -> Briefing & Alerting Playbook

## 1. Channel Discipline & Single-Path Pipeline
- `#general`: personal assistant chat, errands, `bdatdo0601/fleet` / lighthouse ops, and urgent escalations; call `escalate_to_general` ONLY when prompt user action or urgent awareness is needed.
- `#work`: PurpleFish Slack triage, `iron-fillet` PRs/issues, and work coding sessions (1 topic per thread/PR).
- `#events`: zero-token raw ingest log (never needs replies).
- **Single-Path Architecture (`Event -> Digest -> Triage -> Briefing`):**
  - Every `signal` event (plus `audit` events when `ingest_audit_events=true`) collects into a bounded, sealable `assistant_digests` packet grouped by `trace_key` (fallback `category + subject`) using visible Settle Tiers.
  - Triage atomically seals due packets (`collecting -> triaging`), runs Stage 0 ordered `assistant_triage_rules`, runs Stage 1 On-Demand Packet Compaction when needed, and runs Stage 2 Triage LLM to mutate `assistant_briefing_items`, escalate Topics, or dismiss noise.

## 2. Interacting with Digests & Briefings (`fleet_digest_list` / `fleet_digest_act`)
- Use `fleet_digest_list(packet_state=..., outcome=...)` to inspect Digest packets (`collecting`, `triaging`, `deferred`, `triaged`).
- Use `fleet_digest_act(action="done"|"snooze"|"open_thread"|"investigate"|"add_rule"|"re_triage", id=..., channel_id="general"|"work", note="...", hours=...)` to act on Briefing items or force re-triage of a Digest packet.

## 3. Visible Triage Rules, Provenance Traces & Self-Configuration
- **Why was an event surfaced, silenced, or approval-gated?** Call `fleet_events_trace(event_id=..., digest_id=..., approval_id=...)` to inspect the full `assistant_event_decisions` timeline (`ingestion -> digest -> triage -> hitl -> notify`), rule ID, trust verdict, and HITL effect class.
- **DLQ Inspection:** Call `fleet_events_dead_list` / `fleet_events_dead_action`.
- **Self-Configuration on user request:** Stage 0 Triage Rules (`assistant_triage_rules`) start completely empty (pure opt-in, zero built-in rules) so all non-audit events flow to Stage 2 Triage unless you or the user create rules. Use `assistant_config_alerts`:
  - `action="get"` to list active `triage_rules` and policy config; `action="simulate_triage_rule"` with `match_expr` to dry-run safely before creating a rule.
  - In trusted direct user chat, use `add_triage_rule` / `update_triage_rule` / `reorder_triage_rules` / `remove_triage_rule` with `match_expr` (`expr-lang` syntax), `action_type` (`noise | resolve_briefing | surface_briefing | escalate_topic | defer_to_schedule | pass_to_llm`), and optional params (`position`, `priority`, `notify_mode`, `urgency`, `defer_minutes`, `cannot_mark_noise`, `min_urgency`, `resolution_reason`, `note`, `headline`, `channel_id`, `hours` / `expires_at`).
  - `set_global` with `triage_instructions`, `max_pending_packets`, `quiet_hours_start`, `quiet_hours_end`, or `set_channel` for channel Delivery settings.
  - **Immutable security boundaries:** `events.trust_rules`, `events.inbox`, `host_access`, and `auto_approve` cannot be altered from chat tools, and write actions on `assistant_config_alerts` only succeed during trusted direct user chat.

## 4. Watches, Timers & Topic Completion
- **Watching a Fleet session:** Prefer `fleet_watch_agent(target=...)` inside an active chat topic.
- **Cross-channel Topic Board (`topic_*`):** `topic_list`, `topic_read`, `topic_reassign`, `topic_merge`, `topic_update`, `topic_resolve`.
- **Timers (`timer_schedule` / `timer_list` / `timer_cancel`):** Use for timed reminders or non-Fleet polling.
- **Smart alerting (`set_turn_alert`, `assistant_config_alerts`):** Use `set_turn_alert(level="silent|channel|ping|urgent")` on proactive turns.
