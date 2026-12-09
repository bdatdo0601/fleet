# Unified Event Filter Stream & Wakeup Queue Design

## Overview

Fleet separates assistant wakeups into two clear ingress lanes that both converge on a single durable queue (`assistant_inbox`) consumed by `Engine.runWorker`:

1. **Interactive lane** (Web chat, Discord replies/buttons, HITL approvals, Event Digest escalations, Frontier retries, Attention Inspect Session, and multi-topic prompt splits) writes directly to `assistant_inbox` with zero debounce, no mute suppression, and no hourly wake budget.
2. **Automated lane** (bus webhooks, SQS inbox, pull adapters, scheduled `schedule.*` events, settled-idle sweeps, and background Slack reconciliation) routes through `HandleBusEvent` — the **Event Filter Stream**.

```
Interactive UI / Chat / Approvals ─────────────────────────────┐
                                                               ▼
Automated Signals ──► HandleBusEvent (Event Filter Stream) ──► assistant_inbox ──► runWorker ──► runAgentTurn
  (Bus, SQS, Pull,     ├── Drop (#events log only, 0 tokens)
   Timers, Sweeps,     ├── EscalateToGeneral (0-token critical alert)
   Slack Reconcile)    ├── Silent Topic Update (attach_context / resolve)
                       └── Event Digest (FYI / over wake budget)
```

## Four-State Digest Ledger & Exit Actions

Every non-scheduled automated signal entering `HandleBusEvent` exits into one of four states in `assistant_digest_items`, guaranteeing full event accountability while ensuring **Unread Digest strictly means "nothing sent to `#general` or `#work`"**:

- Global `Events.Enabled` check, idle-flap suppression, and global `eventMatchesMutes` gate (critical system alerts bypass mutes; muted non-idle transitions still clean up pending idle state).
- Digest ledger states:
  1. **`unread`** (`read_at = ''`): informational, deferred (`wake_budget_deferred` / `batch_deferred`), `ops_notify`, or fallback updates not sent to `#general` or `#work`. Compacted with Haiku (deterministic fallback) and surfaced expanded in Inbox.
  2. **`escalated`** (`read_at != ''`, auto-read): events that woke `assistant_inbox` or posted via `EscalateToGeneral` (`critical_alert`). Recorded with 0 LLM tokens and linked via `escalated_channel`, `escalated_inbox_id`, and `escalated_topic_id`. `ClaimNextInbox` repoints `escalated_inbox_id` on coalescing, and `resolveTurnTopicAndLock` backfills `escalated_topic_id` once a topic is resolved or created.
  3. **`handled`** (`read_at != ''`, auto-read): zero-token silent filter actions (`attach_context`, `resolve`, notify-job attach/resolve, ops recovery, Slack resolution) linked to the updated topic when available.
  4. **`noise`** (`read_at != ''`, auto-read): muted events, idle flaps, zero-salience events, `routeEventsOnly` archives, `triage_sleep`, `opt_in` suppressions, and ignored notify jobs. Recorded with 0 LLM tokens, coalesced into daily buckets (`noise:<type>:<scope>:<YYYY-MM-DD>`), omitted from `attention_updated`/`digest_updated` SSE churn, and pruned after 14 days (90 days for non-noise).
- Internal `schedule.*` ticks stay in `#events` and Schedules (excluded from Noise Digest).
- In the UI, the **Digest** tab renders a single chronological stream with filter chips (`All`, `Unread`, `Escalated`, `Handled`, `Noise`) where non-unread/noise cards are collapsed by default with tiered opacity and clickable escalation/inbox links.

## Trust Isolation & Topic-Aware Batching

- `pendingBatch` tracks `pendingBatchItem` entries carrying per-event `Trusted`, `Weight` (including `streamSalienceBias`), and `ReceivedAt`.
- Partition keys include `trustKey` (`trusted` vs `untrusted`) and bound `TopicID` (when a bound ongoing topic exists), ensuring:
  - Multiple same-trust events on the same bound topic coalesce into a single batch partition and turn.
  - `trusted` and `untrusted` events never mix in the same `pendingBatch` partition or `assistant_inbox` turn, preserving `isUntrustedEventTurn` isolation without stripping tools from trusted turns.
- Each partition evaluates `BatchDebounceSeconds` (or `AgentDebounceSeconds` for actionable agent completions) and `BatchMaxWaitMinutes` against its own `FirstAt` / `LastAt` timestamps.

## `assistant_inbox` Coalescing & Wakeup Queue UI

- `Store.ClaimNextInbox` coalesces additional queued automated wakeups sharing the same non-empty `(channel_id, topic_id)`, `model_override`, and `untrusted_event` classification inside a single transaction, marking secondary rows `done` with `coalesced into inbox #<id>` while keeping `chosen.ID` as the sole `assistant_runs.inbox_event_id`.
- Interactive sources (`chat`, `approval`, `timer`, `heartbeat`) never coalesce.
- Attention Inbox exposes a **Wakeup Queue** tab backed by `GET /v1/assistant/inbox` and `POST /v1/assistant/inbox/{id}/cancel` with live `inbox_updated` SSE updates.
