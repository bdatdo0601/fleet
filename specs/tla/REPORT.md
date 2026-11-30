# TLA+ verification pass: fleet session, watch, queue, and lock protocols

Found on `66d6d1d`; fixes rebased onto `f15daa9`. Branch: `verify/tlaplus`.

Model checker: [everystate](https://github.com/mattzcarey/everystate) 0.4.3. It is a TLC-compatible
checker: it reads the same `.tla` and `.cfg` files, gives the same exit codes (0 pass, 12 safety,
13 liveness), and prints TLC-format traces. Java TLC was not installed, so this pass uses
everystate instead.

**Status:** The pass found 6 bugs (F1–F6). Commit `f15daa9` fixed F1, and this branch fixes
F2–F6. Every `*_current`
config (current code) passes all of its properties. Every `*_prefix` config (code at `66d6d1d`)
still reproduces its bug. `WaitForNextTurnDigest` had no bug and did not change.

## How to run

```sh
npm install -g everystate@0.4.3      # or: brew install mattzcarey/tap/everystate
cd specs/tla
./run.sh                             # every config -> results/<config>.txt, results/SUMMARY.txt
./run-per-property.sh                # each property on its own -> results/per-property.txt
```

Config names:

- `*_current`: the current code.
- `*_prefix`: the code at `66d6d1d`.
- `SessionSync_offline`: the current code without the stale-reopen guard. It shows that the guard is needed.
- `TurnWait_mutant`: a deliberate bug. It shows that the property can fail.

## Results per property

| Config | Property | Result | States (gen / distinct) |
|---|---|---|---|
| SessionSync_current | QuiescentConsistent, NoReopenAfterNodeClose, EventuallyConsistent | pass | 1,462,713 / 551,040 |
| SessionSync_offline | QuiescentConsistent | FAIL (expected) | 1,670 / 999 |
| SessionSync_offline | EventuallyConsistent | FAIL (expected) | 2,544 / 1,311 |
| SessionSync_offline | NoReopenAfterNodeClose | pass | 2,544 / 1,311 |
| SessionSync_prefix_hooks | QuiescentConsistent / EventuallyConsistent | **FAIL** / **FAIL** (F3) | 11,487 / 7,271 |
| SessionSync_prefix_close | all 3 | **FAIL** (F2) | 369 / 240 |
| SessionSync_prefix_sweep | QuiescentConsistent / EventuallyConsistent | **FAIL** / **FAIL** (F1) | 355 / 247 |
| WatchDispatch_current, _current_once | NoLostNotification, OnceFiresAtMostOnce, NothingAfterClose | pass | 1,488 / 369; 918 / 165 |
| WatchDispatch_prefix | NoLostNotification | **FAIL** (F4) | 14 / 10 |
| CurationQueue_current | NoLostReview, EventuallyReviewed | pass | 338 / 172 |
| CurationQueue_prefix | both | **FAIL** (F5) | 75 / 61 |
| NodePidLock_current | MutualExclusion, LockNamesRunner | pass | 64 / 47 |
| NodePidLock_prefix | both | **FAIL** (F6) | 138 / 93 |
| TurnWait_current | NoLostWakeup, ReturnsOnlyWhenReady | pass | 843 / 267 |
| TurnWait_mutant | NoLostWakeup | FAIL (expected) | 1,204 / 397 |

The table summarizes `results/per-property.txt`, which also lists the properties that pass inside
the `*_prefix` configs. For a failing property, the state count is the count at the point the
checker stopped.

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

Model knobs: `Heartbeat` (a touch frame) and `StaleReopen`. `SessionSync_offline` shows that the
heartbeat alone does not repair a node that was offline for longer than the TTL.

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

`note` pseudo-transitions (from `f15daa9`) use their `note_update` event id in the same way.

Model knob: `UniqueKey`. Test: `TestWatchFiresForEachTransitionInSameSecond`.

### F5. A memory edit during curation was never curated (medium)

**Bug:** a write during a curation run re-enqueued the same job row as `pending`. Then
`CompleteJob` deleted the row by id. A stale CAS returns `keep` with a nil error, so the
deletion also happened on that path. A Go replay confirmed this.

**Fix:** `CompleteJob(job)` and `FailJob(job, msg)` in `internal/memory/jobs.go` touch the row
only `WHERE status = 'running' AND updated_at = <claim time>`.

Model knob: `GuardedFinish`. Test: `TestJobFinishKeepsReenqueuedJob` (both the complete and
the fail paths).

### F6. The `fleet node` PID lock was not exclusive (low)

**Bug:** the lock did a read, then a check, then `WriteFile` without `O_EXCL`. Two concurrent
starts could both run. Release removed the file without checking the owner.

**Fix:** `AcquirePIDLock` takes `flock(LOCK_EX|LOCK_NB)` on `node.pid`. The kernel releases the
lock when the process exits. The file is never unlinked.

Model knob: `Atomic`. Test: `TestAcquirePIDLockIsExclusive`.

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
   while frames were in flight. `Tick` now requires `Idle`. This is a timing assumption, written
   in the spec: work in flight lasts seconds, and the TTL is 300 s.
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
- Not modeled: the assistant inbox claim and recovery, and node reconnect backoff.

## Evidence files

- `results/<config>.txt`: full checker output for each config, including counterexample traces.
- `results/go-confirm.txt`: Go replays against the pre-fix code at `66d6d1d`. They reproduced
  F1, F2, F4, and F5. The replay sources are in `results/go-confirm-*_test.go.txt`. They use
  the pre-fix API and are kept as a record.
- Repo checks on this branch:
  - `make test`: pass (Go packages with `-race`, plus 34 web tests).
  - `make lint`: 46 issues. All 46 also exist on `f15daa9`, and this branch adds no new ones.
