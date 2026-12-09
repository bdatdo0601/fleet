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

## Five Event Filter Stream Exit Actions

Every automated signal passes through `HandleBusEvent`:
- Global `Events.Enabled` check, idle-flap suppression, and global `eventMatchesMutes` gate (critical system alerts bypass mutes; muted non-idle transitions still clean up pending idle state).
- Exit actions:
  1. **Drop**: logged to `#events` only (`routeEventsOnly`), 0 LLM tokens.
  2. **Zero-token critical alert**: `EscalateToGeneral` posts directly to `#general` + `assistant_outbox` (`routeEscalateGeneral`), 0 LLM tokens.
  3. **Silent topic update**: appends `event_context` note or resolves a bound topic (`attach_context` / `resolve`), 0 LLM tokens.
  4. **Event Digest proxy**: records informational, sub-threshold, or wake-budget-deferred updates into `assistant_digest_items` for later user review or manual escalation.
  5. **Direct or batched `assistant_inbox` wakeup**: exact due user timers, trusted `agent.handoff` / `slack.delegation`, urgent blockers, and triaged actionable partitions.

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
