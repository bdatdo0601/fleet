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

1. Producers emit payloads matching `fleet.event.v1` (`schema_version`, `type`, `kind`, `visibility`, `severity`, `source`, `tags`, `entity`, `items`, `triage_hints`, `payload`).
2. `ValidateEventV1` / `NormalizeEventV1` (`internal/events/schema.go`) and `triage_hints.go` validate and normalize typed `items[]` and `triage_hints` (`archetype`, `rolling_key`, `category`, `group_key`, `group_label`, `urgency`) alongside freeform `entity` and `payload`.
3. Failures during webhook auth/parse, schema validation, or consumer processing record structured rows in `dead_events` (`internal/events/dlq.go`) with `stage`, `consumer`, `error_code` (`validation_failed` | `handler_error` | `max_retries` | `auth_failed`), `attempts`, and raw payload/headers.
4. Admins inspect, replay, or discard dead events via `GET /v1/events/dead`, `POST /v1/events/dead/{id}/replay`, `POST /v1/events/dead/{id}/discard`, Assistant tools (`fleet_events_dead_list`, `fleet_events_dead_action`), or the **Dead Events** tab in **Overview -> Event Stream** (`DeadEventsPanel.svelte`).

### 2. Single-Path Event Router (`internal/assistant/event_router.go`)

1. `events.RunConsumer` (`filter_stream`) advances monotonically using a SQLite-persisted cursor (`event_consumers.last_event_id`) so missed restarts resume cleanly without duplicates or skips. Route resolution matches each event against the tiered **Stream Profile Registry** (`builtin` -> plugin `events.stream_profiles` -> user `events.triage.stream_profiles`) in `internal/assistant/stream_profiles.go` to stamp canonical `archetype` (`work_item` | `rolling_digest` | `ephemeral_alert`), `rolling_key`, `group_key`, `group_label`, and `tracks[].kind_label`.
2. There are zero ingress `noise`/`silent`/`escalate` bypasses or hardcoded event drops:
   - `agent.transition` updates live session UI (`attention_updated` SSE, stale `fleet_respond_agent` approval cancellation, and clearing Topic `needs_user` without closing Topics), while preserving `#257` (never resolving agent Briefings on routine `working <-> waiting_process` transitions; waiting-only `needs_input` Briefings resolve only on `waiting_permission|waiting_question -> working` or `-> closed`).
   - `agent.handoff` with `status = "progress"` silently updates the owning `ongoing` Topic (`source = "agent_progress"`) or live owned/explicit Briefing (`live_status`), dropping unowned progress updates as noise.
   - `agent.waiting_dwell` (`severity = "warn"`) replaces legacy dwell `agent.transition` sweeps so waiting dwell enters Digest packeting and obeys unified Policy #2 routing.
   - `kind == "audit"` events are skipped only when `events.triage.ingest_audit_events` is `false` (default).
   - Every remaining event enters one path into Digest packeting (`assistant_digests` + `assistant_digest_events`), logging `assistant_event_decisions` (`stage = "digest"`).

### 3. Bounded Digest Packeting (`internal/assistant/triage_digest_store.go`)

1. Events group by canonical `trace_key` (fallback `category + subject`) into `assistant_digests` and link raw event IDs in `assistant_digest_events`. Digest performs zero filtering, zero silencing, and zero LLM synthesis.
2. While `packet_state == "collecting"`, arrivals update `event_count`, `latest_event_id`, `max_severity`, monotonic `trusted` (`AND` with untrusted flag propagation), `untrusted_events_json`, `bindings_json`, `external_links_json`, and `settle_until` (using visible Triage Settle Tiers and `max_events_per_packet`).
3. When Triage claims a due packet (`collecting` with `settle_until <= now`, `deferred` with `defer_until <= now`, or manual Force Triage), it atomically seals the packet (`collecting -> triaging`, `sealed_at = now`). Any new event for the same `trace_key` arriving after sealing opens a fresh `collecting` packet; sealed packets never mutate raw events.

### 4. Three-Stage Triage Engine (`internal/assistant/event_triage.go`, `triage_rules.go`, `triage_compaction.go`, `triage_context.go`, `triage_batch.go`, `triage_dispatch.go`)

1. **Stage 0 — Opt-In Deterministic Triage Rules (`assistant_triage_rules`):** `assistant_triage_rules` starts empty (zero built-in rules) so all packets reach Stage 2 unless the user or assistant creates explicit opt-in rules via `#agent/triage` or `assistant_config_alerts`. Ordered `user` and `agent` rules evaluate first with 0 LLM tokens inside `TriageRuleEvalContext` (`session_owner_kind`, `session_owner_id`, `has_active_topic`, `active_topic_id`). Terminal actions (`noise`, `resolve_briefing`, `surface_briefing`, `escalate_topic`, `defer_to_schedule`) commit immediately; `pass_to_llm` attaches explicit prompt/safety constraints (`cannot_mark_noise`, `min_urgency`). **Policy #2** (`session_owner_kind`, `has_active_topic`, `active_topic_id`) is passed directly into both Stage 0 evaluation context and Stage 2 LLM triage payloads, keeping active-topic agent alerts routed to their owning topic and unowned/briefing-owned alerts on Briefing without creating or reviving a topic.
2. **Stage 1 — On-Demand Packet Compaction:** Packets with `event_count <= compact_min_events` and serialized payload `<= compact_max_chars` bypass compaction. Larger packets (when compaction mode != `off`) run trust-partitioned `compaction_model` into `packet_summary_json` (`headline`, `facts[]`, `open_loops[]`, `actors[]`, `signal_hint`), using `CompleteTextStrict` and falling back to `triage_model` if the primary compaction call fails.
3. **Stage 2 — Editorial Triage LLM & Evidence Workers (`topic_router.go`):** Stage 2 evaluates remaining packets in bounded sequential chunks (up to 8 packets per batch) using `CompleteTextJSONSchema` (`response_format` JSON Schema via `triage_schema.go` with automatic strip-and-retry fallback on 400/422 rejection and `CompleteTextStrict` fallback when disabled) and split-retry on truncation or parse errors, refreshing live active Briefing board state between chunks. Each call injects user context (unified `memory.db` triage context via `MemoryTriageContext`, `_agent/memory/STREAM_PREFS.md`, two-section `_agent/memory/TRIAGE_POLICY.md` with user-pinned `## Always Follow` and auto-distilled `## Learned from Feedback` via `triage_policy_distill.go`, and recent user Briefing feedback) plus quantitative per-source precision metrics (`source_signal` from `triage_precision.go`) and indexed typed `items[]` / `triage_hints` highlights (`extractPromptPayloadHighlightsIndexed`, with untrusted input isolated inside `<untrusted_event_data>` tags). On mixed digests, `keep_item_indices` filters `external_links` in `triage_dispatch.go` so dropped items' URLs are stripped from Briefing cards. Packets with `archetype == "rolling_digest"` bypass semantic Jev correlation (`skip_jev_correlation`) and deterministically fold into one Briefing per `rolling_key`. Read-only Triage Evidence Workers (`briefing_worker.go`) emit findings back as `triage.research_finding` Digest packets on the same `trace_key` and re-trigger Triage.

### 5. Multi-Track Briefing Board, 1:N Topics & Session Ownership (`internal/assistant/briefing_store.go`, `briefing_tracks_*.go`, `briefing_correlation.go`, `briefing_sync.go`, `session_ownership.go`, `alert_policy.go`)

1. **Two-Level Multi-Track Model (`assistant_briefing_items` -> `assistant_briefing_tracks`):** `assistant_briefing_items` stores 1 durable user-facing Briefing per closable goal, fed by `1..N` independent upstream `assistant_briefing_tracks` (`slack`, `mail`, `calendar`, `agent`, `pr`, `ci`, `release`, `incident`, `other`), `assistant_briefing_digests(briefing_id, digest_id, role, track_id, linked_at)`, and `1..N` linked Topics via `assistant_briefing_topics(briefing_id, topic_id, created_at)`. Primary domain grouping assigns canonical `owner/repo` (`gh:owner/repo`) once code, PR, or repo-session attaches (keeping origin domain before attachment and exposing all Track links). Closing a Topic never auto-resolves linked Briefings (`investigating` returns to `watching`/`active`, displaying all tied `ongoing`, `needs_user`, `done`, and `archived` Topics).
2. **Three-Tier Cross-Stream Correlation & Guardrails (`briefing_correlation.go`, `correlation_rules_store.go`):**
   - **Stage 0 Deterministic Keys (`assistant_briefing_keys`):** Extracts narrow entity keys (`agent:<sid>`, `gh:pr:<owner/repo>#<n>`, non-default `gh:branch:<owner/repo>:<branch>`, repo-scoped `gh:commit:<owner/repo>@<sha>`, plus opt-in `assistant_correlation_rules` actions `extract_key` / `group_by_key` / `never_group`) at 0 LLM tokens, excluding default branches (`main`/`master`), bare commit SHAs, and negative pairs in `assistant_briefing_exclusions`. CI checks (`github.workflow_*`) fold into matching PR Tracks.
   - **Jev System-1 Semantic Classifier (`DecideState`):** Evaluates candidate live Briefings when deterministic keys miss, enforcing three confidence bands: auto-attach at `>= jev_auto_attach_threshold` (default `0.85`) with margin `>= jev_auto_attach_margin` (`0.15`), emit 1-click pending `assistant_briefing_link_suggestions` between `jev_suggest_threshold` (`0.55`) and auto-attach, and keep separate below `0.55`. Competing PR numbers and untrusted streams (`untrusted_semantic_mode: suggest_only`) are capped to suggestions unless trusted correlation keys match.
   - **Stage 2 Triage LLM:** Can absorb intra-sweep Digests into one Briefing (`absorb_briefing_ids`) or attach/suggest when Jev abstains.
3. **Session Ownership & User Controls:** Each Fleet session has 0 (`standalone`) or 1 direct owner (`topic:<id>` or `briefing:<id>`) in `assistant_session_owners`. Opening a thread (`open_thread`) promotes direct Briefing sessions onto the Topic and seeds `**Tracks:**` plus all Track entity keys onto `assistant_topic_keys`; closing a Topic runs **Policy #1** (`DemoteTopicSessionsOnClose`, demoting live/watched sessions back to a linked or newly created `watching` Briefing unless `allowCreateBriefing=false` from closing/clearing the Briefing). Resolving/expiring a Briefing detaches direct session owners.
4. **Visible Feedback & Calibration Ledger (`assistant_briefing_link_events`):** Every auto-attach, suggestion, user merge, track split (`Split` creates negative exclusions in `assistant_briefing_exclusions`), and suggestion accept/dismiss logs to `assistant_briefing_link_events` for calibration summaries, recommendations, and Jev prompt lessons (`assistant_config_alerts`, `#agent/triage`). Marking a Briefing `done` or clearing the board acts only as a neutral read acknowledgment (`closure_kind="user_acknowledged"`; excluded from `dismiss_rate`, `low_signal`, `recent_user_feedback`, and distillation counts) so future events on the same thread or source continue to resurface; only `mark_noise`, `drop_item`, and Stage 0 rules teach noise suppression. Delivery (`alert_policy.go`) applies only visible Delivery Policy (quiet hours, critical bypass, Web UI active suppression, read-receipt grace, Discord `flags: 4096`) to Triage's `notify_mode`.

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
  - `GET/POST/PUT/DELETE /v1/assistant/triage/rules*` (plus `/reorder`, `/simulate`), `GET/POST/PUT/DELETE /v1/assistant/triage/correlation-rules*` (plus `/simulate`), `GET /v1/assistant/triage/grouping/feedback`, `GET /v1/assistant/triage/intelligence`, `POST /v1/assistant/triage/policy/distill`, `PUT /v1/assistant/triage/policy/memory`, `GET/POST /v1/assistant/triage/digests*`, `POST /v1/assistant/triage/run`, `GET /v1/assistant/triage/status`, `GET /v1/assistant/triage/prompt-preview`, `GET /v1/assistant/triage/decisions`, `GET /v1/assistant/triage/suggestions*`.
  - `GET /v1/assistant/briefing`, `GET /v1/assistant/briefing/{id}/digests`, `POST /v1/assistant/briefing/{id}/action`, `POST /v1/assistant/briefing/{id}/merge`, `POST /v1/assistant/briefing/{id}/tracks/{trackId}/split`, `POST /v1/assistant/briefing/{id}/suggestions/{sugId}/accept|dismiss`, `POST /v1/assistant/briefing/clear`, `POST/DELETE /v1/assistant/briefing/{id}/sessions`, `POST /v1/assistant/events/{id}/escalate`.
  - `POST /v1/assistant/topics/{id}/reopen`, `POST/DELETE /v1/assistant/topics/{id}/sessions`, `GET /v1/assistant/session-owners`.
  - `GET /v1/assistant/events/decisions`, `GET /v1/assistant/events/{id}/trace`, `GET /v1/assistant/approvals/{id}/trace`.
- **Web UI**:
  - **Triage Workspace** (`#agent/triage`, `TriageView.svelte` + `web/src/components/triage/`): **Rules** (opt-in ordered user/agent/temp rules, empty by default, Dry-Run Simulator), **Digests & Queue** (live packets, archetype/`rolling_key` badges, `source_signal` summary, typed `items[]`, highlighted reasoning, Run Triage Now, Force Triage, `+ Rule from Digest`, pending workers/approvals), **Policy & Prompt** (Settle Tiers, Compaction, Triage/Research models, Briefing Lifecycle including RSS TTL, `structured_output`, `distill_policy_enabled`, Delivery Mechanics, Multi-Track Grouping Policy + Correlation Rules & Simulator + Grouping Calibration in `TriageGroupingSection.svelte`, verbatim System Prompt Preview, editable Triage Instructions, opt-in Rule Suggestions), **Streams & Learning** (`TriageIntelligenceTab.svelte`: active Stream Profiles, Source Signal Precision tracking `user_noise` with `+ Noise Rule`, and editable two-section `_agent/memory/TRIAGE_POLICY.md` with `## Always Follow`, `## Learned from Feedback`, and `Distill Now`), and **Decision Log** (including `user` feedback stage filter with `user_noise` / `item_dropped`, `briefing_id`, `trust_verdict`, and `+ Override with Rule`). Legacy `#inbox*` and `#overview/inbox*` routes redirect to `#agent/triage*`.
  - **Briefing, Topics & Sessions Drawers** (`ChatBriefingDrawer.svelte`, `BriefingItemRow.svelte`, `BriefingNoiseModal.svelte`, `BriefingRollingItems.svelte`, `BriefingTracksSection.svelte`, `BriefingLinkedChips.svelte`, `TopicItemRow.svelte`, `SessionOwnershipBar.svelte`): render Multi-Track Briefings (collapsed live Track pills + 1-click **Link to …** suggestion chips; expanded Track rows with status, links, provenance, untrusted badge, and `Split`; `Noise` / `Noise / Teach…` opening `BriefingNoiseModal` for `mark_noise` with preset categories, pinned policy rule, and optional Stage 0 `mute_source`; expanded `rolling_digest` per-item `×` pruning via `drop_item` without closing the Briefing; card menu `Merge into Briefing`, `facts[]`, `open_loops[]`, 1:N linked Topics, live `attached_sessions`, `Timeline (N Digests)`), explicit Topic **Reopen** (`/reopen`), and 0-or-1 session ownership assignment.
  - **Events View** (`EventsView.svelte`, `EventRowCard.svelte`, `EventTraceTimeline.svelte`, `DeadEventsPanel.svelte`): inline decision badges linking raw events to Digest + Triage decision traces, plus DLQ replay/discard.

---

## Formal Verification (`specs/tla/`)

Pipeline safety and liveness (single-path Digest packeting, atomic seal-on-consume, split Briefing linkage, bounded defer termination, monotonic trust propagation, untrusted HITL gating, and DLQ head-of-line isolation) are modeled and checked in [`specs/tla/EventPipeline.tla`](../specs/tla/EventPipeline.tla) via `make tla` (see [`specs/tla/REPORT.md`](../specs/tla/REPORT.md)).
