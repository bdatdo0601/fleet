# Durable Turns & Tool-Round Limit Analysis (`assistant`)

Investigation and architectural proposal for crash-recoverable agent execution in Fleet (`internal/assistant`), modeled after `@earendil-works/pi-durable` (`earendil-works/pi`), plus findings on the `maxToolRounds` (`1000`) boundary.

> **Status:** Proposal-only for full crash-recoverable turn durability (Task 2). A targeted, safe UX and context-preservation improvement for `maxToolRounds` (`1000`) was implemented alongside this document (Task 3).

---

## 1. Reference Architecture: What `pi-durable` Provides

Inspected from `earendil-works/pi/packages/durable`:

1. **Transactional SQLite State (`src/storage/sqlite/migrations.ts`, `schema.ts`):**
   - `entries`: append-only, tree-structured conversation log (`id`, `conversation_id`, `head`, `commit_seq`, `record` JSON). Every user message, assistant message, tool result, system entry, compaction, and reset is an immutable entry.
   - `tasks`: durable state machine records (`pending` → `running` → `waiting` | `sleeping` | `completing` → `terminal`) with JSON `checkpoint` payloads.
   - `submissions`: durable input queue (`queued` → `placed` → `done` | `unanswered`) with `request_id` idempotency.
   - `documents` + `document_revisions`: scoped state snapshots/deltas (e.g., `LiveDoc` for streaming partial text/tool slots, `AgentDoc`, `UsageDoc`).
2. **Phase-Checkpointed Generation Loop (`src/harness/generation.ts`):**
   - `GenerationTask` persists explicit checkpoints across phases: `prepare` → `request` / `poll` / `retry` → `tools` → `afterTools` → `finish` → `drain` / `yield`.
   - `phase: "tools"` persists `assistant` (the tool-calling `EntryId`), `tools` (`TaskId<ToolTaskResult>[]`), and `pending` call IDs before running tools.
   - A `turn_limit` (`AgentState.maxTurns`) records a structured `RunFailure` (`reason: "turn_limit"`) in `LiveDoc` while all tool-calling assistant entries and tool-result entries remain committed in `entries`, so a follow-up `continue` resumes directly on the exact tool results.
3. **Intent-First Tool Execution & Replay Policy (`src/harness/tool.ts`):**
   - `ToolTask` separates **resolution/validation/intent** from **execution** (`phase: "call"` commits `phase: "execute"` with validated `arguments` and `replay: "safe" | "unsafe"` *before* calling `execute()`).
   - On crash recovery at `phase: "execute"`, only tools explicitly marked `replay === "safe"` rerun automatically. Tools marked `"unsafe"` (default) do **not** double-execute; instead they settle cleanly as `interrupted` (`"Tool <name> was interrupted and may have partially run"`) so the model decides how to recover.
   - Completed tool calls write a `ToolResultEntry` atomically as they finish, acting as durable cache hits on recovery.
   - Nested calls inside Code Mode (`NestedCallDoc`) are persisted per caller task key so a rerun skips already-completed nested calls.
4. **Durable Parking for Approvals & Waits (`phase: "parked"`):**
   - Gates/approvals park the task in SQLite (`status: "sleeping" | "waiting"`) rather than blocking an in-memory promise or Go channel, surviving process restarts cleanly.

---

## 2. What Fleet Currently Persists (`internal/assistant`)

Fleet already persists coarse-grained queue, conversation, and feature state in SQLite (`~/.fleet/assistant.db`, `internal/assistant/store.go`):

| Primitive | Table / Location | What Survives Restart |
|---|---|---|
| Channel & context epoch | `assistant_channels` (`store.go:28-36`) | Channel metadata, model override, `context_epoch`. |
| Final chat messages | `assistant_messages` (`store.go:38-56`) | User prompts and **final** assistant replies (`content`, `widgets_json`, token/cost totals). Columns `tool_calls_json` and `tool_call_id` exist in the schema (`store.go:49-50`) but are never written or read. |
| Inbox queue | `assistant_inbox` (`store.go:64-77`) | Queued events with `dedupe_key`. On startup `Engine.Start` calls `RecoverRunningInbox()` (`engine.go:355`, `store.go:851-863`), resetting `status = 'running'` rows to `'queued'`. Graceful shutdown (`engine.go:1510-1513`) intentionally leaves `status = 'running'` so interrupted events requeue on restart. |
| HITL approvals | `assistant_approvals` (`store.go:102-118`) | Pending/decided approval payloads, decision note, and `result_json`. |
| Topics & active MCPs | `assistant_topics` (`store.go:146-167`) | Topic metadata, `needs_user`, and `active_mcp_servers`. |
| Timers, notify jobs, grants, files, OAuth | `assistant_timers`, `assistant_notify_jobs`, `assistant_frontier_grants`, `assistant_files`, `assistant_sandbox_files`, `assistant_mcp_oauth_tokens` | All persisted in SQLite. |
| Active run progress | `Engine.activeRuns` (`engine.go:144-167,264`) | **In-memory only** (`Round`, `Steps`, `ActiveTools`, `Reasoning`, `Notes`, `cancel`). |
| Code Mode approval waiters | `Engine.codeAprWaiters` (`engine.go:268`) | **In-memory Go channel map** (`map[string]chan codeApprovalDecision`). |
| Multi-round LLM context | `msgs []ChatMessage` in `runAgentTurn` (`engine.go:2553-2633`) | **In-memory slice only** (`assistant` tool-call turns, `tool` results, and injected media parts). |

---

## 3. Gap Analysis: If `lighthouse` Dies Mid-Turn

1. **In-flight tool calls & multi-round progress are lost:**
   - `runAgentTurn` (`engine.go:2590-2633`) appends `assistant` tool-call messages and `tool` result messages only to the local `msgs` slice (`engine.go:2618,2628`).
   - On restart, `RecoverRunningInbox()` (`store.go:851`) resets the `assistant_inbox` row to `'queued'`, and `processInboxEvent` restarts `runAgentTurn` **from round 1** with zero memory of rounds `1..N-1`.
2. **Duplicate execution of side-effecting tools:**
   - Because completed tool calls in rounds `1..N-1` are not checkpointed, a restarted turn re-executes tools from round 1—including external writes (`fleet_slack_send`, `vault_write` in auto-write folders, HTTP mutations, or sandbox edits) if `AutoApprove`/`BypassHITL` was active.
3. **Mid-round tool crashes have no `safe` vs `unsafe` replay contract:**
   - If the process is killed between `tool_start` (`engine.go:3003`) and `tool_done` (`engine.go:3074`), Fleet has no persisted intent record indicating which tool was mid-flight or whether it is safe to retry.
4. **Partial assistant text and reasoning are lost:**
   - `streamTurnRound` (`engine.go:2451-2519`) pushes `delta` and `reasoning_delta` exclusively over SSE (`e.publishEvent`) and into in-memory `ActiveRun.Reasoning`. Reloading `#chat` or restarting loses all unfinalized output.
5. **Code Mode HITL approvals break across restarts:**
   - Standard tool approvals (`pauseForApproval`, `engine.go:3445`) persist `assistant_approvals` and exit `runAgentTurn` cleanly (`status = 'done'` on the inbox event). However, **`handleApprovalResume` (`engine.go:2104-2169`)** only injects the single approved tool result (`EphemeralToolResult`) and a `[approval_result]` message; all earlier tool rounds from the paused turn are missing from `tail`.
   - Worse, **Code Mode inline approvals** (`code_bridge.go:580`, `engine.go:268`) block a sandbox goroutine on an in-memory `codeAprWaiters` channel. If `lighthouse` dies while waiting, the sandbox script dies, the inbox item restarts from round 1 on boot, and any subsequent decision on the old approval card (`DecideApprovalWithScope`, `engine.go:1044`) falls through to `EnqueueInboxTopic(..., "approval", ...)` without the dead sandbox script context.
6. **Why we must NOT simply insert `role='tool'` rows into `assistant_messages`:**
   - `ListMessagesByTopic` (`store_topics.go:814-850`) serves `GET /v1/assistant/messages` (`internal/server/assistant.go:511`) without filtering `role`, so `role='tool'` rows would render in `#chat`.
   - `ListTopicContextMessages` (`store_topics.go:853-887`) caps context at `LIMIT 40`. Persisting 100+ round tool loops directly in `assistant_messages` would evict the user's original prompt from the 40-message tail.

---

## 4. Proposed Design: Durable Turns in Fleet

Rather than overloading `assistant_messages`, add a lightweight run ledger in `assistant.db` modeled on `pi-durable`'s separation of **run execution state** from **user-visible chat messages**.

### 4.1 Schema Additions (`internal/assistant/store.go`)

1. **`assistant_runs` (one row per inbox execution / logical turn):**
   - `id TEXT PRIMARY KEY` (UUID), `inbox_event_id INTEGER NOT NULL UNIQUE`, `channel_id TEXT NOT NULL`, `topic_id TEXT NOT NULL DEFAULT ''`, `context_epoch INTEGER NOT NULL`.
   - `status TEXT NOT NULL` (`running` | `waiting_approval` | `completed` | `failed` | `cancelled` | `paused_limit`).
   - `model TEXT NOT NULL`, `round INTEGER NOT NULL DEFAULT 0`, `last_message_id INTEGER NOT NULL DEFAULT 0`.
   - `usage_json TEXT NOT NULL DEFAULT '{}'`, `notes_json TEXT NOT NULL DEFAULT '[]'`, `reasoning TEXT NOT NULL DEFAULT ''`.
   - `created_at TEXT NOT NULL`, `updated_at TEXT NOT NULL`.

2. **`assistant_run_steps` (append-only per-round & per-tool checkpoint log):**
   - `id INTEGER PRIMARY KEY AUTOINCREMENT`, `run_id TEXT NOT NULL`, `round INTEGER NOT NULL`, `seq INTEGER NOT NULL`.
   - `kind TEXT NOT NULL` (`assistant_calls` | `tool_intent` | `tool_result` | `media_user` | `partial_text`).
   - `call_id TEXT NOT NULL DEFAULT ''`, `tool_name TEXT NOT NULL DEFAULT ''`, `replay_policy TEXT NOT NULL DEFAULT 'unsafe'` (`safe` | `unsafe`).
   - `payload_json TEXT NOT NULL` (assistant `content` + `tool_calls`, validated args, or shaped tool result / error).
   - `idempotency_key TEXT NOT NULL DEFAULT ''` (`run_id + ":" + round + ":" + call_id`).
   - `UNIQUE(run_id, round, kind, call_id)`.

### 4.2 Execution & Recovery Flow (`internal/assistant/engine.go`)

1. **Turn Start / Resume (`runAgentTurn`):**
   - Look up an active/paused `assistant_runs` row for `ev.ID` (or `opts.ResumeRunID`).
   - If resuming: rebuild `msgs` by combining `prepareTurnMessages(...)` with all ordered `assistant_calls` and `tool_result` rows from `assistant_run_steps`, restore `totalUsage`, `turnSteps`, `turnNotes`, `turnReasoning`, and continue from `round = run.Round + 1`.
   - If a `tool_intent` row has no matching `tool_result` row:
     - If `replay_policy == "safe"`, re-execute the tool call using its stored validated arguments.
     - If `replay_policy == "unsafe"`, synthesize a deterministic tool result (`{"error":"interrupted by daemon restart before completion; may have partially executed"}`) so the model sees the interruption and does not silently double-mutate external state.
2. **Per-Round Checkpointing:**
   - When `streamTurnRound` returns tool calls (`len(turn.ToolCalls) > 0`), commit the `assistant_calls` row and `tool_intent` rows (with `replay_policy` resolved from a tool metadata table: read-only `vault_read`, `vault_search`, `fleet_agents`, etc. = `safe`; mutating/MCP/sandbox tools = `unsafe` unless flagged idempotent) **before** invoking `executeToolBatch`.
   - As each tool in `executeToolBatch` finishes, commit its `tool_result` row immediately (`payload_json` = formatted LLM content + `ToolStep` metadata).
3. **Approval Pause & Resume (`pauseForApproval` & `handleApprovalResume`):**
   - Persist `run_id` on `assistant_approvals` (`run_id TEXT NOT NULL DEFAULT ''`) and set `assistant_runs.status = 'waiting_approval'`.
   - On `handleApprovalResume`, resume from `run_id` so the LLM retains all `1..N-1` rounds of tool context leading up to the approval instead of only `EphemeralToolResult`.
   - For Code Mode (`code_bridge.go`), persist nested bridged call results keyed by `(run_id, round, parent_call_id, seq)` (mirroring `pi-durable`'s `NestedCallDoc`) and treat Code Mode approval suspension as a restartable pause rather than a live in-memory Go channel wait (or replay completed bridged calls from cache on resume).
4. **Retention & Compaction:**
   - Prune `assistant_run_steps` for terminal runs (`completed` / `cancelled`) after a configurable window (e.g., 7 days or when `context_epoch` advances), keeping `paused_limit` / `waiting_approval` runs until resolved or superseded.

### 4.3 Follow-Up Implementation Plan

- **Phase 1 (Schema + Read/Write Ledger):** Add `assistant_runs` and `assistant_run_steps` tables + `Store` helpers + `replay_policy` classification on tool definitions (`safe` vs `unsafe`).
- **Phase 2 (Loop Checkpointing & Startup Resume):** Update `runAgentTurn` and `executeToolBatch` to commit `assistant_calls`, `tool_intent`, and `tool_result` per round, and reconstruct `msgs` on `RecoverRunningInbox()`.
- **Phase 3 (Approval & Limit Continuation):** Link `assistant_approvals.run_id` and `paused_limit` runs so both HITL approval resumes and `maxToolRounds` `"Continue"` turns resume the exact prior `assistant_runs` state (with full prior tool outputs).
- **Phase 4 (Code Mode Replay Cache):** Cache bridged tool calls in `assistant_run_steps` and convert `codeAprWaiters` to durable park/resume.

---

## 5. Task 3 Findings: What Happens When `maxToolRounds` (`1000`) Is Hit

### 5.1 Behavior Observed in Existing Code (Before Fix)

In `internal/assistant/engine.go`:
- `maxToolRounds = 1000` (`engine.go:26`, raised from `60` in PR #41).
- `runAgentTurn` runs `for round := range toolLimit` (`engine.go:2593`).
- Previously (`engine.go:2633`), if round `1000` still returned tool calls:
  1. **What persisted:** `finalizeAgentTurn` → `finishTurnSuccess` (`engine.go:3348`) wrote a single `assistant` row in `assistant_messages` with the bare string `"Stopped after reaching max tool rounds (1000)."` and a `tool_steps` widget capped to the **last 40 steps** (`maxRunStepsTracked = 40` in `buildToolStepsWidget`, `engine.go:3002-3006`), `turnNotes` capped to the first 6 notes (`maxTurnNotesTracked = 6`, `engine.go:2667`), and `turnReasoning` capped to 4000 bytes (`maxReasoningStoredBytes = 4000`, `engine.go:2638`). Token usage and cost were recorded on that message, and `assistant_inbox` was marked `status = 'done'` (`engine.go:1508-1509`).
  2. **Was there an error?** No error was returned and no `error` SSE event was emitted; `message_done` fired normally.
  3. **What was lost / could the agent continue?**
     - All intermediate `ChatMessage` tool-call and tool-result messages lived only in the local `msgs` slice and were discarded when `runAgentTurn` returned.
     - `buildChatTurnMessages` (`internal/assistant/prompts.go:527-572`) skips `tool_steps`, `reasoning`, and `sandbox_run` widgets (`prompts.go:570`) and never reads `tool_calls_json` / `tool_call_id`.
     - Consequently, if the user replied `"continue"`, the LLM saw only `"Stopped after reaching max tool rounds (1000)."` with **zero knowledge** of any of the 1000 rounds of tool calls or results.

### 5.2 Small Safe Fix Implemented Now vs Deferred Durable Replay

- **Implemented now (`internal/assistant/engine.go`):**
  - Replaced the bare stop string with `buildMaxToolRoundsStopContent` (`engine.go:2662`), which persists the round/tool count, recent progress notes (up to last 3), the last up to 5 tool calls (round, tool name, status, error/summary), and explicit resume instructions. Because this text lives in the persisted `assistant` message's `content`, both the user and the LLM on a follow-up `"continue"` turn see where work stopped.
  - Attached a 1-tap `Continue` `choices` widget (`buildMaxToolRoundsChoiceWidget`), which renders as an interactive Continue button in `#chat` and Discord and sets `needs_user = true` on autonomous/background topic runs (`turnRequiresUserAttention`, `engine.go:3373`).
  - Added `TestMaxToolRoundsLimitPersistsSummaryAndContinueChoice` in `internal/assistant/assistant_test.go`.
- **Deferred (requires Phase 1–3 of §4):** Replaying full 1000-round raw tool outputs across a `Continue` turn without polluting `assistant_messages` requires the `assistant_runs` / `assistant_run_steps` ledger proposed above.
