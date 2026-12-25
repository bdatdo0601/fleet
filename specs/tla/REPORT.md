# TLA+ verification pass: fleet session, watch, queue, and lock protocols

Model checker: Java TLC (`tla2tools.jar` v1.8.0 via `make tla` and `./run.sh`), or [everystate](https://github.com/mattzcarey/everystate) when installed on `PATH` / `EVERYSTATE`. Both read the same `.tla` and `.cfg` files and use the same exit codes (0 pass, 12 safety, 13 liveness).

**Status:** All `*_current*.cfg` configs pass every safety and liveness property. Every negative config (`*_prefix*.cfg`, `SessionSync_offline`, `TurnWait_mutant`) reproduces its expected violation. `run.sh` and `run-per-property.sh` exit non-zero whenever any checked config or property fails.

## How to run

```sh
make tla                             # runs all *_current*.cfg specs via Java TLC or everystate
cd specs/tla
./run.sh SessionSync_current         # run one config -> results/<config>.txt
./run.sh                             # run every config (exits non-zero because negative configs fail)
./run-per-property.sh                # check each INVARIANT/PROPERTY on its own -> results/per-property.txt
```

Config names:

- `*_current`: the current code.
- `*_prefix`: pre-fix baseline (`66d6d1d`) reproducing bugs F1–F6.
- `SessionSync_offline`: current code without the stale-reopen guard (`StaleReopen = FALSE`). Shows the guard is needed.
- `TurnWait_mutant`: deliberate bug (`SubscribeLate = TRUE`). Shows `NoLostWakeup` can fail.

## Results per property

Measured with Java TLC (`tla2tools.jar` v1.8.0 via `run-per-property.sh`):

| Config | Property | Result | States (gen / distinct) |
|---|---|---|---|
| SessionSync_current | QuiescentConsistent, NoReopenAfterNodeClose, EventuallyConsistent | pass | 2,279,860 / 853,820 |
| SessionSync_offline | QuiescentConsistent | FAIL (expected) | 2,297 / 1,324 |
| SessionSync_offline | EventuallyConsistent | FAIL (expected) | 3,483 / 1,766 |
| SessionSync_offline | NoReopenAfterNodeClose | pass | 3,483 / 1,766 |
| SessionSync_prefix_hooks | QuiescentConsistent / EventuallyConsistent | **FAIL** / **FAIL** (F3) | 12,898 / 8,114; 34,511 / 18,373 |
| SessionSync_prefix_close | all 3 | **FAIL** (F2) | 393 / 254; 346 / 227; 577 / 349 |
| SessionSync_prefix_sweep | QuiescentConsistent / EventuallyConsistent | **FAIL** / **FAIL** (F1) | 417 / 294; 3,975 / 1,975 |
| WatchDispatch_current, _current_once | NoLostNotification, OnceFiresAtMostOnce, NothingAfterClose | pass | 7,220 / 1,416; 1,895 / 234 |
| WatchDispatch_prefix | NoLostNotification | **FAIL** (F4) | 21 / 16 |
| CurationQueue_current | NoLostReview, EventuallyReviewed | pass | 868 / 490 |
| CurationQueue_prefix | both | **FAIL** (F5) | 82 / 68; 803 / 484 |
| NodePidLock_current | MutualExclusion, LockNamesRunner | pass | 259 / 141 |
| NodePidLock_prefix | both | **FAIL** (F6) | 399 / 179; 730 / 326 |
| TurnWait_current | NoLostWakeup, ReturnsOnlyWhenReady | pass | 843 / 267 |
| TurnWait_mutant | NoLostWakeup | FAIL (expected) | 1,204 / 397 |
| EventPipeline_current | TypeOK, NoSilentEventLoss, MonotonicTrustTaint, NoAutonomousSideEffectWhenUntrusted, NoLostUpdateOnTriageCommit, SplitBriefingLinked, DecisionTraceComplete, EventuallyResolved, PluginConsumerIndependence, NoHeadOfLinePoisonBlock | pass | 1,084,894 / 381,000 |
| EventPipeline_mutant_no_cas | NoLostUpdateOnTriageCommit | FAIL (expected) | 2,192 / 1,185 |
| EventPipeline_mutant_trust_leak | MonotonicTrustTaint | FAIL (expected) | 31 / 31 |
| EventPipeline_mutant_unbounded_hold | EventuallyResolved | FAIL (expected) | 739 / 443 |
| EventPipeline_mutant_no_dlq | NoHeadOfLinePoisonBlock | FAIL (expected) | 267 / 153 |
| SessionV3_current | TypeOK, QuiescentConsistent, NoReopenAfterClose, NoLostPeerInbox | pass | 35,763 / 11,080 |
| SessionV3_mutant_no_fence | QuiescentConsistent | FAIL (expected) | 401 / 248 |
| SessionV3_mutant_no_inbox | NoLostPeerInbox | FAIL (expected) | 124 / 89 |

The table summarizes `results/per-property.txt`, which also lists the individual properties that pass inside the failing configs. For a failing property, the state count is the count at the point TLC stopped.

## Findings and fixes

### F1. The stale sweep closed quiet live sessions (high)

**Bug:** `SweepStaleSessions` closed any row whose `updated_at` was older than 300 s. Nothing
refreshed a quiet session's row, so an agent idle for 5 minutes, or running one long tool call,
became `closed/stale_timeout`. The hub fired its `closed` watches and deleted them. A reconnect
could not repair the row, because the closed guard blocked every snapshot. A Go replay
confirmed this.

**Fix:** commit `f15daa9` on `main` fixed this, and this branch keeps that fix. It has five parts:

- The node sends a `heartbeat` frame every 60 s that lists its tracked sessions.
- `Hub.TouchDeviceSessions` refreshes `updated_at` for those rows.
- TTLs are longer, and a connected device gets 14,400 s.
- A snapshot may reopen a row closed with `stale_timeout`. This branch keeps that check as
  `snapshotBlockedByClose`.
- A `stale_timeout` close no longer deletes watches.

This branch sends the heartbeat through the ordered outbox (F2/F3). Without that, a heartbeat
could still overtake a close.

Model knobs: `Heartbeat` (a touch frame + 14,400 s online TTL) and `StaleReopen`. `SessionSync_offline` shows that the heartbeat alone does not repair a node that was offline for longer than the TTL. `Tick` fires freely even while online and tracked (no circular `Heartbeat` guard on `Tick`), exercising `HeartbeatSend` and `TouchDeviceSessions`, while `Sweep` models the `isLiveRowForDevice` online TTL grace (`14,400 s >> 60 s` heartbeat interval). `SessionSync.tla` also models `hookSeq`, where fast-path intermediate working hooks and suppressed waiting hooks do not bump `hookSeq` so in-flight commits are not invalidated.

Tests:

- `TestSnapshotReopensOnlyStaleClosedRows` (this branch).
- `TestTouchDeviceSessionsOnlineSweepAndRecoveredErrors` and
  `TestDaemonSendsHeartbeatAndTurnNumberOnToolError` (from `f15daa9`).

### F2. A late node frame reopened a closed session (medium)

### F3. Overlapping hooks could leave the hub on a stale state (medium-low)

**Bug:** `ProcessHook`, `reconcileOne`, and `closeTrackedSession` built their snapshot under
`d.mu`, then sent it after unlocking. Two results followed:

- A slower handler could deliver an older state after a newer one. For example, the hub showed
  `working` while the agent waited on a permission prompt.
- A frame could reopen a session after its close.

Node event frames bypass the closed guard, so the hub applied them. A Go replay confirmed the
hub side of F2.

**Fix:** a new ordered outbox in `internal/node/outbox.go`.

- Every node→hub frame is enqueued inside the same `d.mu` critical section that builds it. One
  writer goroutine per connection drains the queue in order.
- While offline, the outbox drops frames. Each connection starts with a full snapshot. On
  overflow (1,024 frames), the queue collapses to one snapshot.
- RPC responses and heartbeats join the same stream. A spawn's `state_update` therefore reaches the
  hub before its RPC response.
- `Hub.ApplySpawnSnapshot` (used by `internal/core/spawn.go`) no longer overwrites a row that the
  stream already wrote.

Model knob: `SendUnderLock`.

Tests:

- `TestOutboxKeepsCriticalSectionOrder` in `internal/node/outbox_test.go`.
- `TestApplySpawnSnapshotKeepsNewerRow` in `internal/agents/consistency_test.go`.

### F4. A watch dropped a second transition in the same second (medium)

**Bug:** `notifyKey` was `sid|new_state|changed_at`, and `changed_at` has 1-second resolution.
Example: a user approves one permission prompt and gets the next prompt within 1 s. The watcher
was not told about the second prompt. A Go replay confirmed this.

**Fix:** the key is now `sid|new_state|e<session_events id>`, from `transitionNotifyKey` in
`internal/agents/watch.go`. `appendEventLocked` returns the row id it writes in the same
transaction.

`note` pseudo-transitions use their `note_update` event id in the same way. `WatchDispatch.tla` also reflects `defaultWatchEvents` (`idle`, `waiting_permission`, `waiting_question`), `waiting_process`, non-stale closes deleting watches even when `"closed"` is not subscribed, and `stale_timeout` closes preserving non-`Once` watches across reconnect.

Model knob: `UniqueKey`. Test: `TestWatchFiresForEachTransitionInSameSecond`.

### F5. A memory edit during curation was never curated (medium)

**Bug:** a write during a curation run re-enqueued the same job row as `pending`. Then
`CompleteJob` deleted the row by id. A stale CAS returns `keep` with a nil error, so the
deletion also happened on that path. A Go replay confirmed this.

**Design (`CurationQueue`):** `CompleteJob(job)` and `FailJob(job, msg)` in `internal/memory/jobs.go` guard the update/delete on `status = 'running'` and the claimed run token (`claim_gen` / `updated_at`). `CurationQueue.tla` models a monotonic `claim_gen` counter incremented on both `enqueueJobTx` and `ClaimNextJob` so sub-second writes or restarts never collide with an earlier run.

Model knob: `GuardedFinish`. Test: `TestJobFinishKeepsReenqueuedJob` (both the complete and
the fail paths).

### F6. The `fleet node` PID lock was not exclusive (low)

**Bug:** the lock did a read, then a check, then `WriteFile` without `O_EXCL`. Two concurrent
starts could both run. Release removed the file without checking the owner.

**Fix:** `AcquirePIDLock` takes `flock(LOCK_EX|LOCK_NB)` on `node.pid`. The kernel releases the
lock when the process exits (gracefully or via `Crash(p)`). The file is never unlinked.

Model knob: `Atomic` (plus `Crash(p)` action). Test: `TestAcquirePIDLockIsExclusive`.

### F7. Unified Single-Path Event -> Digest -> Triage -> Split Briefing (`EventPipeline.tla`)

`EventPipeline.tla` verifies the seal-on-consume Digest packet and split Briefing model:

- Every non-audit event enters one path from `filter_stream` into a collecting `packets[idx]` row (`collecting -> triaging -> deferred -> triaged`) with monotonic trust (`trusted = @ /\ evTrusted`).
- Triage claim seals the packet atomically (`state = "triaging"`, `GuardedCommit = TRUE`). Subsequent arrivals for the same trace key open a fresh collecting packet so raw events never mutate a sealed packet (`NoLostUpdateOnTriageCommit`).
- Triage owns all state mutations on `briefing` (`SplitBriefingLinked`), linking each Briefing item monotonically back to sealed Digest packet IDs while propagating trust into downstream inbox turns (`NoAutonomousSideEffectWhenUntrusted`).
- Crash recovery (`Restart`) reclaims stuck `"triaging"` packets back to `"collecting"` so liveness (`EventuallyResolved`) holds under `BoundHolds = TRUE`.

Model knobs: `GuardedCommit`, `StampTrustAtIngress`, `BoundHolds`, `EnableDLQ`.

## Deploy and behavior notes

1. **Upgrade the hub and every node.** `fleet sync` does both once this is on `main`. The
   lighthouse pulls, rebuilds, and restarts itself. Each node downloads the new binary, and
   `launchctl kickstart -k` restarts `fleet-node`, all within about 5 minutes. An old node keeps
   F2/F3 for its own sessions.
2. **Stop the old node before you start the new one.** A pre-upgrade node does not hold the
   flock, so a new node could start beside it. `kickstart -k` stops the old process first,
   so `fleet sync` already does this.
3. **Old keys are harmless.** Existing `last_notified_key` values in the old format never match
   a new key, so they need no migration.

## Modeling errors found and fixed

1. **Sweep during in-flight frames.** An early run failed because `Tick` could expire the TTL
   while frames were in flight. `Tick` requires `Idle`. Removing the circular `Heartbeat` guard from `Tick` lets `HeartbeatSend` run when online and tracked while `Sweep` models the `isLiveRowForDevice` online TTL grace.
2. **`NoReopenAfterEnd` was too strong.** It keyed on the node-side `ended` flag. In this trace
   the sweep closed a stale row, a reconnect snapshot in flight reopened it, and the node's
   queued close event closed it again. That replays real history in order. The property is now
   `NoReopenAfterNodeClose`: once the hub has applied the node's own close, the row never reopens.
3. **The hooks config allowed close**, so it found F2 before F3. An `EnableClose` knob keeps each
   config on one mechanism.
4. **Operator precedence in `TurnWait!WCheck`.** `IF ... ELSE "x" /\ lock' = ...` put the unlock
   inside the ELSE branch. Parentheses fix it.

## Limits of these models

- Each spec has one session, and the hub row is one variable. The models do not cover name
  binding for pending watches, or the `WaitForSessionEvent` buffer drop (cap 16, non-blocking).
- Disconnect loses every in-flight frame. The models do not include old and new server
  goroutines running at the same time for one device.
- Hub callbacks (`onTransition`/`onWatchTriggered`) run outside `h.mu`. Concurrent goroutines
  can publish bus events in a different order than their commits. This is not modeled.
- Not modeled: assistant inbox recovery and node reconnect backoff.

## Evidence files

- `results/<config>.txt`: full checker output for each config, including counterexample traces (gitignored under `specs/tla/results/`).
- `results/go-confirm.txt`: historical Go replays against the pre-fix code at `66d6d1d` that reproduced F1, F2, F4, and F5.
- Current verification: `make tla` (all 6 `*_current*.cfg` specs pass), `shellcheck specs/tla/run.sh specs/tla/run-per-property.sh`, and `make check` (`lint-go`, `web-lint`, `test-go`, `build-release-check-go`).
