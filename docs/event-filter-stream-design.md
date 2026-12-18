# Single-Path Event, Digest, Triage & Briefing Architecture

Fleet routes operational, integration, and agent events through one auditable path built around `fleet.event.v1`, bounded Digest packets, a 3-stage Triage engine (visible deterministic rules, on-demand Packet Compaction, and Triage LLM reasoning), a split Briefing board, and Effect-Class HITL gating.

## Canonical Glossary

- **Pipeline Stages**: `ingest` -> `digest` -> `triage` -> `briefing` -> `delivery` -> `hitl` -> `user`
- **Event Schema**: `fleet.event.v1` ([`internal/events/fleet-event-v1.schema.json`](../internal/events/fleet-event-v1.schema.json))
- **Event Kind**: `signal` (actionable operational/external event) | `audit` (gated by `events.triage.ingest_audit_events`, default `false`)
- **Event Visibility**: `user` | `internal`
- **Digest Packet States**: `collecting` -> `triaging` -> `deferred` -> `triaged`
- **Digest Triage Outcomes**: `noise` | `surfaced` | `updated_briefing` | `resolved_briefing` | `escalated` | `deferred`
- **Briefing States**: `active` | `needs_input` | `watching` | `investigating` | `snoozed` | `resolved` | `dismissed` | `expired`
- **Dead Event Statuses**: `dead` | `replayed` | `discarded`
- **Tool Effect Classes**: `read_only` | `internal_write` | `external_effect` | `host_privileged`

---

## End-to-End Pipeline

### 1. Uniform Ingestion & Dead-Letter Queue (`internal/events/`)

1. Producers emit payloads matching `fleet.event.v1` (`schema_version`, `type`, `kind`, `visibility`, `severity`, `source`, `tags`, `entity`, `payload`).
2. `ValidateEventV1` / `NormalizeEventV1` (`internal/events/schema.go`) validate and populate defaults while allowing freeform JSON inside `entity` and `payload`.
3. Failures during webhook auth/parse, schema validation, or consumer processing record structured rows in `dead_events` (`internal/events/dlq.go`) with `stage`, `consumer`, `error_code` (`validation_failed` | `handler_error` | `max_retries` | `auth_failed`), `attempts`, and raw payload/headers.
4. Admins inspect, replay, or discard dead events via `GET /v1/events/dead`, `POST /v1/events/dead/{id}/replay`, `POST /v1/events/dead/{id}/discard`, Assistant tools (`fleet_events_dead_list`, `fleet_events_dead_action`), or the **Dead Events** tab in **Overview -> Event Stream** (`DeadEventsPanel.svelte`).

### 2. Single-Path Event Router (`internal/assistant/event_router.go`)

1. `events.RunConsumer` (`filter_stream`) advances monotonically using a SQLite-persisted cursor (`event_consumers.last_event_id`) so missed restarts resume cleanly without duplicates or skips.
2. There are zero ingress `noise`/`silent`/`escalate` bypasses or hardcoded event drops:
   - `agent.transition` updates live session UI (`attention_updated` SSE and stale `fleet_respond_agent` approval cancellation) outside Briefing.
   - `kind == "audit"` events are skipped only when `events.triage.ingest_audit_events` is `false` (default).
   - Every remaining event enters one path into Digest packeting (`assistant_digests` + `assistant_digest_events`), logging `assistant_event_decisions` (`stage = "digest"`).

### 3. Bounded Digest Packeting (`internal/assistant/triage_digest_store.go`)

1. Events group by canonical `trace_key` (fallback `category + subject`) into `assistant_digests` and link raw event IDs in `assistant_digest_events`. Digest performs zero filtering, zero silencing, and zero LLM synthesis.
2. While `packet_state == "collecting"`, arrivals update `event_count`, `latest_event_id`, `max_severity`, monotonic `trusted` (`AND` with untrusted flag propagation), `untrusted_events_json`, `bindings_json`, `external_links_json`, and `settle_until` (using visible Triage Settle Tiers and `max_events_per_packet`).
3. When Triage claims a due packet (`collecting` with `settle_until <= now`, `deferred` with `defer_until <= now`, or manual Force Triage), it atomically seals the packet (`collecting -> triaging`, `sealed_at = now`). Any new event for the same `trace_key` arriving after sealing opens a fresh `collecting` packet; sealed packets never mutate raw events.

### 4. Three-Stage Triage Engine (`internal/assistant/event_triage.go`, `triage_rules.go`, `triage_compaction.go`, `triage_dispatch.go`)

1. **Stage 0 — Deterministic Triage Rules (`assistant_triage_rules`):** Ordered visible built-in and user rules (reordered, toggled, simulated, or reset in `#agent/triage`) evaluate first with 0 LLM tokens. Terminal actions (`noise`, `resolve_briefing`, `surface_briefing`, `escalate_topic`, `defer_to_schedule`) commit immediately; `pass_to_llm` attaches explicit prompt/safety constraints (`cannot_mark_noise`, `min_urgency`).
2. **Stage 1 — On-Demand Packet Compaction:** Packets with `event_count <= compact_min_events` and serialized payload `<= compact_max_chars` bypass compaction. Larger packets (when compaction mode != `off`) run trust-partitioned `compaction_model` into `packet_summary_json` (`headline`, `facts[]`, `open_loops[]`, `actors[]`, `signal_hint`).
3. **Stage 2 — Triage LLM & Evidence Workers:** Triage consumes the Digest packet, matching active Briefing rolling state (`facts[]`, `open_loops[]`, `summary`, `state`, or recent closed Briefing within `prior_context_days`), candidate topics, and `triage_instructions` to choose an explicit action (`noise`, `defer`, `create_briefing`, `update_briefing`, `resolve_briefing`, `research_briefing`, `escalate_topic`) plus `notify_mode` (`silent | notify | urgent`). Read-only Triage Evidence Workers (`briefing_worker.go`) emit findings back as `triage.research_finding` Digest packets on the same `trace_key` and re-trigger Triage.

### 5. Split Briefing Board & Delivery (`internal/assistant/briefing_store.go`, `alert_policy.go`)

1. `assistant_briefing_items` stores durable user-facing status fed by `1..N` sealed Digests via `assistant_briefing_digests(briefing_id, digest_id, role, linked_at)` and linked to chat topics via `assistant_briefing_topics(briefing_id, topic_id, created_at)`.
2. Only Triage mutates Briefing status; user controls (`Done`, `Snooze`, `Open Thread`, `Investigate`, `Create Rule`) execute through Triage action/rule APIs (`POST /v1/assistant/briefing/{id}/action`, `/v1/assistant/triage/rules`).
3. Delivery (`alert_policy.go`) applies only visible Delivery Policy (quiet hours, critical bypass, Web UI active suppression, read-receipt grace, Discord `flags: 4096`) to Triage's `notify_mode`.

### 6. Targeted HITL & 4 Tool Effect Classes (`internal/assistant/hitl.go`)

Every tool evaluation computes `HITLDecision` (`Action`, `Reason`, `Domain`, `Rule`, `EffectClass`):

| Effect Class | Examples | Untrusted Event Behavior |
|---|---|---|
| `read_only` | `sandbox_exec` (offline ephemeral), read tools | Autonomous (`read_only_sandbox`) unless policy asks/denies |
| `internal_write` | `vault_write`, `vault_delete`, agent lifecycle, `custom_tool_exec` | Asks HITL (`untrusted_internal_write`) |
| `external_effect` | MCP external writes, credentials, `code_exec` | Asks HITL (`untrusted_external_effect`) |
| `host_privileged` | `host_exec`, `host_write`, `host_acl_grant`, `lighthouse_spawn`, `hitl_policy` | Strictly direct-chat only (`once_only_host` / `direct_chat_only`) |

Pending `Approval` records persist full provenance (`hitl_reason`, `hitl_rule`, `hitl_effect_class`, `trigger_source`, `trigger_actor`, `trigger_digest_id`, `trigger_event_ids`, `untrusted_events`) and log `hitl` / `user` rows to `assistant_event_decisions`.

---

## Observability, Triage Console & Self-Configuration

- **HTTP Endpoints**:
  - `GET /v1/events/schema`, `GET /v1/events`, `GET /v1/events/stream`, `GET/PUT /v1/events/consumers/{name}`, `GET /v1/events/dead`, `POST /v1/events/dead/{id}/replay|discard`.
  - `GET/POST/PUT/DELETE /v1/assistant/triage/rules*` (plus `/reorder`, `/reset-builtins`, `/simulate`), `GET/POST /v1/assistant/triage/digests*`, `POST /v1/assistant/triage/run`, `GET /v1/assistant/triage/status`, `GET /v1/assistant/triage/prompt-preview`, `GET /v1/assistant/triage/decisions`, `GET /v1/assistant/triage/suggestions*`.
  - `GET /v1/assistant/briefing`, `GET /v1/assistant/briefing/{id}/digests`, `POST /v1/assistant/briefing/{id}/action`, `POST /v1/assistant/briefing/clear`, `POST /v1/assistant/events/{id}/escalate`.
  - `GET /v1/assistant/events/decisions`, `GET /v1/assistant/events/{id}/trace`, `GET /v1/assistant/approvals/{id}/trace`.
- **Web UI**:
  - **Triage Workspace** (`#agent/triage`, `TriageView.svelte` + `web/src/components/triage/`): **Rules** (ordered built-in/user/temp rules, Dry-Run Simulator, Reset Built-ins), **Digests & Queue** (live packets, Run Triage Now, Force Triage, `+ Rule from Digest`, pending workers/approvals), **Policy & Prompt** (Settle Tiers, Compaction, Triage/Research models, Briefing Lifecycle, Delivery Mechanics, verbatim System Prompt Preview, editable Triage Instructions, opt-in Rule Suggestions), and **Decision Log** (`+ Override with Rule`). Legacy `#inbox*` and `#overview/inbox*` routes redirect to `#agent/triage*`.
  - **Briefing Drawer** (`ChatBriefingDrawer.svelte`, `BriefingItemRow.svelte`): renders split Briefing items (`facts[]`, `open_loops[]`, `Timeline (N Digests)`, and inline `CreateTriageRuleModal.svelte`).
  - **Events View** (`EventsView.svelte`, `EventRowCard.svelte`, `EventTraceTimeline.svelte`, `DeadEventsPanel.svelte`): inline decision badges linking raw events to Digest + Triage decision traces, plus DLQ replay/discard.

---

## Formal Verification (`specs/tla/`)

Pipeline safety and liveness (single-path Digest packeting, atomic seal-on-consume, split Briefing linkage, bounded defer termination, monotonic trust propagation, untrusted HITL gating, and DLQ head-of-line isolation) are modeled and checked in [`specs/tla/EventPipeline.tla`](../specs/tla/EventPipeline.tla) via `make tla` (see [`specs/tla/REPORT.md`](../specs/tla/REPORT.md)).
