# Event Stream, Triage & Targeted HITL Architecture

Fleet routes operational, integration, and agent events through a unified, auditable pipeline built around uniform schemas, deterministic ingress filtering, a zero-LLM Digest Generator, EDF Priority Debounce Triage, and Effect-Class HITL gating.

## Canonical Glossary

- **Pipeline Stages**: `ingest` -> `ingress` -> `digest` -> `triage` -> `delivery` -> `hitl` -> `user`
- **Event Schema**: `fleet.event.v1` ([`internal/events/fleet-event-v1.schema.json`](../internal/events/fleet-event-v1.schema.json))
- **Event Kind**: `signal` (actionable operational/external event) | `audit` (internal diagnostic/state record)
- **Event Visibility**: `user` | `internal`
- **Ingress Sinks**: `noise` (dropped before Digest) | `digest` (staged in `assistant_digest_items`) | `escalate` (immediate wakeup/alert; legacy `"immediate"` normalizes to `"escalate"`)
- **Digest Statuses**: `open` | `notified` | `investigating` | `handled` | `noise`
- **Dead Event Statuses**: `dead` | `replayed` | `discarded`
- **Tool Effect Classes**: `read_only` | `internal_write` | `external_effect` | `host_privileged`

---

## End-to-End Pipeline

### 1. Uniform Ingestion & Dead-Letter Queue (`internal/events/`)

1. Producers emit payloads matching `fleet.event.v1` (`schema_version`, `type`, `kind`, `visibility`, `severity`, `source`, `tags`, `entity`, `payload`).
2. `ValidateEventV1` / `NormalizeEventV1` (`internal/events/schema.go`) validate and populate defaults while allowing freeform JSON inside `entity` and `payload`.
3. Failures during webhook auth/parse, schema validation, or consumer processing record structured rows in `dead_events` (`internal/events/dlq.go`) with `stage`, `consumer`, `error_code` (`validation_failed` | `handler_error` | `max_retries` | `auth_failed`), `attempts`, and raw payload/headers.
4. Admins inspect, replay, or discard dead events via `GET /v1/events/dead`, `POST /v1/events/dead/{id}/replay`, `POST /v1/events/dead/{id}/discard`, Assistant tools (`fleet_events_dead_list`, `fleet_events_dead_action`), or the **Dead Events** tab in the Web UI (`DeadEventsPanel.svelte`).

### 2. Durable Consumer & Deterministic Ingress (`internal/assistant/event_router.go`)

1. `events.RunConsumer` (`filter_stream`) advances monotonically using a SQLite-persisted cursor (`event_consumers.last_event_id`) so missed restarts resume cleanly without duplicates or skips.
2. Each event evaluates:
   - **Ordered `events.ingress_rules`** (first-match-wins via `parseStreamQuery`): routes to `noise`, `digest`, or `escalate`, supporting optional `reason` and RFC3339 `expires_at` auto-expiry. Critical system events override `noise` rules.
   - **Static drops & mutes**: `.self` echoes (`slack.self`, `imessage.self`, `signal.self`), expired rules, permanent mute rules, and handoff-aware idle suppression.
   - **Unmatched events**: enter the Digest Generator (`digest`).
3. Every ingress outcome appends an immutable row to `assistant_event_decisions` (`stage = "ingress"`).

### 3. Digest staging and conversation history (`internal/assistant/event_digest.go`, `digest_triage_store.go`)

1. Staging groups events by exact conversation, mail thread, calendar event, PR, issue or agent session. Other events can use category and subject. Staging links raw event IDs in `assistant_digest_events` without calling a model.
2. Trust propagation sets `trusted = false` whenever any coalesced raw event came from an untrusted source (`github:webhook`, plugins, webhooks).
3. Coalescing bumps `event_count`, increments optimistic `revision`, recomputes `triage_tier` (`immediate` | `fast` | `bursty` | `low`), and updates `settle_until = min(now + tier.debounce, first_unreviewed_at + tier.max_wait)`.

After the debounce interval, Fleet combines the latest six events with up to ten earlier events and the previous factual summary. It matches exact trace keys and separates trust levels. History provides context only. It does not increase event counts or reopen cleared cards. A new reply to a cleared thread goes through ingress rules.

Agent session results (`agent.transition` to `idle`) use the trace key `agent:<session_id>`. A new result coalesces into the session's live briefing card, and a silent recheck refreshes the card without a new ping. When the user resumes a session (`idle`, `waiting_question` or `waiting_permission` to `working`), Fleet closes only untriaged results and cards that only report the wait. Background work (`waiting_process`) closes nothing. Waiting states stay `noise` at ingress, and the dwell sweep reports a long wait as a separate `error` digest, so transient approvals do not notify.

Digest synthesis records the objective, participants, attempts, results, recipient and open question. The same transaction saves the brief and the latest event ID in `assistant_trace_state`. Earlier completions cannot overwrite newer state. Research workers can record verified findings with their revision-checked updates. Digest retention also prunes conversation state.

### 4. EDF Priority Debounce Triage (`internal/assistant/event_triage.go`, `triage_dispatch.go`)

1. A lightweight sweep loop runs **Earliest-Deadline-First (EDF)** debouncing across unsettled/ready `open` cards (`settle_until <= now`, expired/empty `hold_until`, `revision > reviewed_revision`). Legacy fixed-interval mode (`mode: "interval"`, `interval_minutes`) is removed.
2. **CAS Concurrency Safety**: Sweeps snapshot `(id, revision)` before calling the Triage model and apply results with a compare-and-swap check on `revision` (`stale_conflicts_count` increments if new events arrive concurrently so updates are never silently overwritten).
3. Triage decides ownership, disposition and priority in one batch. It can request a read-only research check for missing evidence. Fleet no longer runs a separate scoring model before triage or after worker updates. The old `jev_scoring_enabled` setting has no effect.
4. Deferrals increment `hold_count`. A sweep permits up to two deferrals. A scheduled briefing requires a decision.
5. **Dispositions**:
   - `direct_notify` -> `notified`: 0-turn posting to a matched open topic or a per-channel `triage_briefing` card (merged within `briefing_merge_minutes`).
   - `investigate` -> `investigating`: opens/resumes a topic and enqueues an `event_batch` turn (`untrusted_event = !trusted`).
   - `research_brief` queues silent research and updates the live briefing.
   - `defer` -> keeps `open` with updated `hold_until` and `hold_count`.
   - `handled` / `noise` -> closes silently.

### 5. Targeted HITL & 4 Tool Effect Classes (`internal/assistant/hitl.go`)

Every tool evaluation computes `HITLDecision` (`Action`, `Reason`, `Domain`, `Rule`, `EffectClass`):

| Effect Class | Examples | Untrusted Event Behavior |
|---|---|---|
| `read_only` | `sandbox_exec` (offline ephemeral), read tools | Autonomous (`read_only_sandbox`) unless policy asks/denies |
| `internal_write` | `vault_write`, `vault_delete`, agent lifecycle, `custom_tool_exec` | Asks HITL (`untrusted_internal_write`) |
| `external_effect` | MCP external writes, credentials, `code_exec` | Asks HITL (`untrusted_external_effect`) |
| `host_privileged` | `host_exec`, `host_write`, `host_acl_grant`, `lighthouse_spawn`, `hitl_policy` | Strictly direct-chat only (`once_only_host` / `direct_chat_only`) |

Pending `Approval` records persist full provenance (`hitl_reason`, `hitl_rule`, `hitl_effect_class`, `trigger_source`, `trigger_actor`, `trigger_digest_id`, `trigger_event_ids`, `untrusted_events`) and log `hitl` / `user` rows to `assistant_event_decisions`.

---

## Observability, Tracing & Self-Configuration

- **HTTP Endpoints**:
  - `GET /v1/events/schema`: returns `fleet.event.v1` JSON Schema.
  - `GET /v1/events` (admin): enriches events with their latest `decision`; supports `?kind=`, `?visibility=`, and `?order=asc` alongside `?type=`, `?source=`, `?after_id=`, `?before_id=`, and `?limit=`.
  - `GET /v1/events/stream`: emits `id: <event_id>\nevent: event\ndata: <fleet.event.v1>` frames for cursor-aware consumers.
  - `GET /v1/events/consumers/{name}` and `PUT /v1/events/consumers/{name}` (admin): read or monotonically advance named plugin/subsystem consumer cursors in `event_consumers`.
  - `GET /v1/events/dead`, `POST /v1/events/dead/{id}/replay`, `POST /v1/events/dead/{id}/discard`: DLQ operations (including malformed `plugin_stream:<plugin>:<source>` payloads quarantined during SSE ingestion).
  - `GET /v1/assistant/events/decisions`, `GET /v1/assistant/events/{id}/trace`, `GET /v1/assistant/digest/{id}/trace`, `GET /v1/assistant/approvals/{id}/trace`: full decision timeline across stages.
- **Assistant Self-Configuration Tools**:
  - `assistant_config_alerts`, `assistant_config_get`, `fleet_events_trace`, `fleet_events_dead_list`, `fleet_events_dead_action`, `fleet_events_mute`.
- **Web UI**:
  - **Events View** (`EventsView.svelte`, `EventRowCard.svelte`, `EventTraceTimeline.svelte`, `DeadEventsPanel.svelte`): inline decision badges, expandable decision traces, and DLQ replay/discard.
  - **Inbox View** (`DigestCard.svelte`, `InboxApprovalCard.svelte`, `ApprovalProvenanceBox.svelte`, `InboxTriageSettingsSection.svelte`, `IngressRuleEditor.svelte`): canonical statuses, `max_holds`/`max_hold_hours` controls, 3-sink ingress rules with expiry/reason, and why-flagged HITL provenance cards.

---

## Formal Verification (`specs/tla/`)

Pipeline safety and liveness (consumer cursor monotonicity, CAS race detection, bounded hold termination, critical-event bypass of `noise`, and untrusted external HITL gating) are modeled and checked in [`specs/tla/EventPipeline.tla`](../specs/tla/EventPipeline.tla) via `make tla` (see [`specs/tla/REPORT.md`](../specs/tla/REPORT.md)).
