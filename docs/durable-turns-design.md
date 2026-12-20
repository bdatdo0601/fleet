# Durable Turns & Tool-Round Limit Analysis (`assistant`)

Investigation and architectural proposal for crash-recoverable agent execution in Fleet (`internal/assistant`), modeled after `@earendil-works/pi-durable` (`earendil-works/pi`), plus findings on the `maxToolRounds` (`1000`) boundary.

> **Status:** **Implemented (Phases 1–4 + crash-loop `restart_count` protection)** in `internal/assistant/store_runs.go`, `internal/assistant/durable.go`, `internal/assistant/engine.go`, `internal/assistant/code_bridge.go`, and `internal/assistant/store.go`.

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

## 4. Implemented Design: Crash-Only Durable Turns in Fleet

Rather than overloading `assistant_messages`, Fleet uses a dedicated run ledger in `assistant.db` modeled on `pi-durable`'s separation of **run execution state** from **user-visible chat messages**. All recovery is crash-only: `fleet sync` restarts, `SIGTERM`, `SIGKILL`, and power loss share the exact same startup recovery path with no external coordination.

### 4.1 Schema (`internal/assistant/store_runs.go`, `internal/assistant/store.go`)

1. **`assistant_runs` (one row per inbox execution / logical turn):**
   - `id TEXT PRIMARY KEY` (`run-...`), `inbox_event_id INTEGER NOT NULL UNIQUE`, `channel_id TEXT NOT NULL`, `topic_id TEXT NOT NULL DEFAULT ''`, `context_epoch INTEGER NOT NULL DEFAULT 1`.
   - `status TEXT NOT NULL` (`running` | `waiting_approval` | `paused_limit` | `completed` | `failed` | `cancelled`).
   - `model TEXT NOT NULL`, `round INTEGER NOT NULL DEFAULT 0`, `restart_count INTEGER NOT NULL DEFAULT 0`.
   - `usage_json`, `notes_json`, `reasoning`, `widgets_json`, `last_ui_text`, `topic_resolved`.
   - `created_at TEXT NOT NULL`, `updated_at TEXT NOT NULL`.

2. **`assistant_run_steps` (append-only per-round & per-tool checkpoint log):**
   - `id INTEGER PRIMARY KEY AUTOINCREMENT`, `run_id TEXT NOT NULL`, `round INTEGER NOT NULL`, `seq INTEGER NOT NULL`.
   - `kind TEXT NOT NULL` (`assistant_calls` | `tool_intent` | `tool_result` | `code_call_intent` | `code_call_result`).
   - `call_id TEXT NOT NULL DEFAULT ''`, `tool_name TEXT NOT NULL DEFAULT ''`, `replay_policy TEXT NOT NULL DEFAULT 'unsafe'` (`safe` | `unsafe`).
   - `payload_json TEXT NOT NULL` (assistant `content` + `tool_calls`, validated args, or shaped tool result / error).
   - `idempotency_key TEXT NOT NULL DEFAULT ''` (`run_id + ":" + round + ":" + call_id`).
   - `UNIQUE(run_id, round, kind, call_id)`.

3. **Approval linkage (`assistant_approvals`):**
   - Additive columns `run_id TEXT NOT NULL DEFAULT ''`, `run_round INTEGER NOT NULL DEFAULT 0`, and `call_id TEXT NOT NULL DEFAULT ''` migrated via `migrateRunsSchema`.

### 4.2 Execution, Replay Policy & Recovery Flow (`internal/assistant/durable.go`, `engine.go`, `code_bridge.go`)

1. **Turn Start, Resume & Crash-Loop Circuit Breaker (`acquireTurnRun`, `runAgentTurn`):**
   - `CreateOrResumeRun` creates a row for `inbox_event_id` or increments `restart_count` when `RecoverRunningInbox()` requeues an interrupted event.
   - If `run.Status == "completed"` (crash happened between `AppendMessage`/`FinishRun` and `FinishInbox`), `runAgentTurn` returns immediately without duplicating replies.
   - If `run.RestartCount >= defaultMaxRunRestarts` (`5`), the run transitions to `failed` and posts a clear crash-loop message so poison turns cannot boot-loop `fleet serve`.
2. **Per-Round Checkpointing (`checkpointRoundIntents`, `executeSingleToolCall`):**
   - Before invoking `executeToolBatch`, `RecordRoundIntents` atomically writes `assistant_calls`, one `tool_intent` per call (with `toolReplayPolicy` = `safe` for strictly read-only built-ins and `unsafe` by default), and updated `assistant_runs` state.
   - Each finished tool writes its `tool_result` row immediately on completion (skipped on `ctx.Err()` / shutdown so unfinished intents remain recoverable).
3. **Mid-Turn Recovery (`reconstructRunHistory`, `resolveInterruptedRound`):**
   - Completed rounds rebuild `assistant(tool_calls)` + `tool` pairs into `msgs` without re-executing tools.
   - For an incomplete round: cached `tool_result` rows act as cache hits; missing `safe` tools rerun automatically; missing `unsafe` tools settle as deterministic `interrupted` tool errors without double-executing side effects.
   - If pending `assistant_approvals` exist for that `(run_id, round)` (e.g., `code_exec` crashed while awaiting approval), the run marks `waiting_approval` and leaves the approval card live.
4. **Approval & `maxToolRounds` Continuation (`ReopenRunForResume`, `handleApprovalResume`):**
   - `pauseForApproval` sets `status = 'waiting_approval'` and saves `run_id`, `run_round`, and `call_id` on `Approval`.
   - `handleApprovalResume` / `handleMCPElicitationResume` reconstructs prior rounds `1..run_round-1` (plus any completed siblings in `run_round`) before the approval pause marker, while preserving `[approval_result]` and `EphemeralToolResult`.
   - Reaching `maxToolRounds` sets `status = 'paused_limit'`; a follow-up `"continue"` / `"resume"` / `"keep going"` turn reopens the run and replays up to `maxReplayRoundsOnContinue` (`40`) / `maxReplayPayloadBytes` (`256 KiB`) of prior rounds before the stop summary.
5. **Code Mode Bridged Call Cache & Shutdown-Safe Approvals (`code_bridge.go`):**
   - `codeToolBridge.invokeTool` assigns deterministic `stepKey`s (`<parentCallID>:<seq>`), commits `code_call_intent`, caches `code_call_result` on completion, and returns cached results on replay.
   - `awaitSingleApproval` preserves pending approvals in SQLite when `e.isStopping()` is true (daemon restart/`fleet sync`), only cancelling on explicit user cancellation.
6. **Retention (`PruneOldRuns`):**
   - `runSchedulerTick` prunes `assistant_run_steps` for terminal runs older than 24h and terminal `assistant_runs` older than 7d while preserving `running`, `waiting_approval`, and `paused_limit` runs.

### 4.3 Implementation Phases (Completed)

- **Phase 1 (Schema + Read/Write Ledger):** `assistant_runs`, `assistant_run_steps`, `assistant_approvals` linkage, `restart_count`, and `toolReplayPolicy` (`store_runs.go`, `store.go`, `durable.go`).
- **Phase 2 (Loop Checkpointing & Startup Resume):** Per-round intent commit, per-tool result checkpointing, and startup `reconstructRunHistory` / `resolveInterruptedRound` (`engine.go`).
- **Phase 3 (Approval & Limit Continuation):** `waiting_approval` and `paused_limit` reconstruction across restarts (`engine.go`).
- **Phase 4 (Code Mode Replay Cache):** Bridged call caching + shutdown-safe `code_bridge.go` approval preservation.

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

### 5.2 Small Safe Fix & Durable Continuation Implemented

- **Summary + Continue button (`internal/assistant/engine.go`):**
  - Replaced the bare stop string with `buildMaxToolRoundsStopContent`, persisting the round/tool count, recent progress notes (up to last 3), the last up to 5 tool calls (round, tool name, status, error/summary), and explicit resume instructions.
  - Attached a 1-tap `Continue` `choices` widget (`buildMaxToolRoundsChoiceWidget`), which renders as an interactive Continue button in `#chat` and Discord and sets `needs_user = true` on autonomous/background topic runs (`turnRequiresUserAttention`).
- **Durable raw history replay (`internal/assistant/durable.go`, `engine.go`):**
  - Reaching `maxToolRounds` marks the run `paused_limit`; replying `"continue"` / `"resume"` / `"keep going"` reopens that run and replays up to `maxReplayRoundsOnContinue` (`40`) / `maxReplayPayloadBytes` (`256 KiB`) of prior `assistant` + `tool` rounds from `assistant_run_steps`.
- **Two-axis `Outcome × Cleanup` receipts (`durable_receipts.go`, `sandbox_cleanup_reconciler.go`):**
  - Unsafe tool steps record `outcome` (`not_executed -> unknown -> returned`), `cleanup_status` (`unconfirmed -> confirmed | failed`), `cleanup_ref_json` (`pgid`, `ephemeral_dir`, `session_id`), and `evidence_pinned`.
  - `PruneOldRuns` and `CleanupStaleEphemeralWorkDirsExcept` never remove pinned, `outcome='unknown'`, or unconfirmed rows/directories.
  - `ReconcilePendingCleanups` verifies dead PGIDs and removes orphaned ephemeral directories on startup and every scheduler tick (2m backoff on failures, surfaced by `Doctor` check `step_cleanup`).
  - `RunStepCompactionAdopted` records mid-turn compaction boundaries for replay, and `RunStepOutcomeObserved` monotonically resolves `outcome='unknown'` from external events such as `agent.transition`.
