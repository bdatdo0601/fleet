# Event Filter Stream & Digest-First Triage Design

Fleet uses a unified **Digest-first Triage** pipeline to filter noisy event streams, batch related updates, and escalate or brief the user without per-event LLM overhead.

## Pipeline Stages

1. **Deterministic Ingress (`internal/assistant/event_router.go`)**
   - Ordered `events.ingress_rules` evaluate first-match-wins against each event using the stream query parser (`parseStreamQuery` / `matchStreamQueryTerms`).
   - Rule sinks:
     - `noise`: dropped before touching the LLM or Digest.
     - `digest`: written directly into `assistant_digest_items` (`recordUnreadDigest`) with trust propagation and subject coalescing.
     - `immediate`: escalates immediately when no rule holds the event back.
   - Events matching no rule fall back to static channel routes, `NotifyJobs`, mute rules, and urgent/salience fast-path checks before staging into `assistant_digest_items` (no per-event Haiku compaction or in-memory `pendingBatch`).

2. **Staging Ledger (`assistant_digest_items`)**
   - Conversation-like sources coalesce by normalized `(category, channel, subject)` and append chronological bullets rather than spawning duplicate rows.
   - If any coalesced event is untrusted, the digest item downgrades to `trusted = false`.
   - Each item tracks `reviewed_event_count`, `last_reviewed_at`, `hold_until`, `triage_note`, `briefing_message_id`, and `bindings_json`.

3. **Cadenced Triage Sweep (`internal/assistant/event_triage.go`)**
   - A lightweight 30-second ticker triggers `RunTriageSweep` when due (configurable `events.triage.interval_minutes`, early salience trigger `min_salience_early_trigger`, or scheduled `events.proactive.digest_times` in `briefing` mode).
   - Evaluates due items (`status = 'unread'`, expired/empty `hold_until`, or new `event_count > reviewed_event_count`) in one batched JSON LLM call guided by `STREAM_PREFS.md` and `events.proactive.triage_notes` (with offline deterministic fallback).
   - Dispositions:
     - `direct_notify`: 0-turn, 0-tool post (`Source = "triage"`) to `#general` or `#work` — either directly into a matched open topic or batched per `(channel_id, trusted)` as a topicless briefing with a `triage_briefing` widget (and interactive Discord buttons).
     - `investigate`: grouped by `(channel_id, trusted, matched_topic_id || group_key || item.ID)`, creating or resuming a dedicated topic with accumulated `TopicBinding`s and enqueueing an `event_batch` inbox turn (`untrusted_event: !trusted`).
     - `hold`: keeps the item buffered until `hold_until` or a new coalesced event arrives.
     - `handled` / `noise`: closes the item silently.
   - Enforces quiet hours and hourly escalation budget (`max_escalations_per_hour`).

4. **Lazy Per-Item Topic Seeding**
   - Topicless briefing items remain isolated until acted on (`Open thread`, `Investigate`, `Done`, `Snooze 4h` in Web UI/Discord via `POST /v1/assistant/digest/{id}/action`, or freeform reply in Web Chat/Discord matching the virtual `triage:<digest_id>` candidate).
   - Spawning a topic seeds **only that item's** summary, bullets, and `TopicBinding`s into the new topic and updates its row/pill in the `triage_briefing` widget without affecting sibling briefing items.

5. **Unified Triage & Events UI**
   - **Inbox → Digest** (`TriageToolbar.svelte`, `DigestCard.svelte`): live Triage status, **Run Triage now**, **Configure**, triage notes, hold badges, and quick per-item actions.
   - **Settings → Triage & Events** (`SettingsTriageTab.svelte`, `IngressRuleEditor.svelte`): cadence/budget settings, ordered ingress rules with live **Test rule** preview (`POST /v1/assistant/events/rules/test`), `STREAM_PREFS.md` editor (`GET/PUT /v1/assistant/stream-prefs`), and active mutes.
   - **Chat Widgets** (`ChatTriageBriefingCard.svelte`): inline interactive briefing cards with independent per-item resolution and `$slug` topic pills.
