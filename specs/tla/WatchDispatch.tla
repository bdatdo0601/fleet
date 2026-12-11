--------------------------- MODULE WatchDispatch ---------------------------
(***************************************************************************)
(* Persistent session watches: one watch on one target session.            *)
(*                                                                         *)
(* Code mapped:                                                            *)
(*   stateChanged + state_changed_at ... internal/agents/sessions.go       *)
(*   nowISO is truncated to seconds .... internal/agents/sessions.go       *)
(*   AddSessionNote ("note" events) .... internal/agents/sessions.go       *)
(*   SweepStaleSessions (stale_timeout) . internal/agents/sessions.go      *)
(*   dispatchWatchesLocked ............. internal/agents/watch.go          *)
(*     current: notifyKey = sid|new_state|e<session_events id>             *)
(*     pre-fix (66d6d1d): sid|new_state|changed_at                         *)
(*     skip if key == last_notified_key ............. watch.go             *)
(*     delete on non-stale closed OR (matched /\ Once), else store key     *)
(*   defaultWatchEvents (idle, waiting_permission, waiting_question)       *)
(*                                                                         *)
(* `owed` counts the transitions the watch must report: each committed     *)
(* state change or non-assistant note into a watched event while active.   *)
(* `delivered` counts watch triggers that dispatchWatchesLocked returns.   *)
(*                                                                         *)
(* Knob (TRUE = current code, FALSE = pre-fix):                            *)
(*   UniqueKey: notifyKey carries the session_events row id written in the *)
(*              same transaction, instead of a 1-second timestamp.         *)
(***************************************************************************)
EXTENDS Naturals

CONSTANTS
    MaxSteps,     \* bound on hub upserts / notes / sweeps for the session
    MaxTime,      \* bound on the wall clock, in seconds
    WatchEvents,  \* the watch's event set
    Once,         \* watch.Once
    Pendings,     \* distinct pending-action payloads (permission prompts)
    UniqueKey     \* fix knob

States  == {"working", "waiting_permission", "waiting_question", "waiting_process", "idle", "closed"}
Waiting == {"waiting_permission", "waiting_question"}
NoPending == "none"

VARIABLES
    state, pending, changedAt, now, steps, seq,
    staleClosed, watchActive, lastKey, owed, delivered

vars == <<state, pending, changedAt, now, steps, seq, staleClosed, watchActive, lastKey, owed, delivered>>

Key(s, t, n) == IF UniqueKey THEN <<s, n>> ELSE <<s, t>>

TypeOK ==
    /\ state \in States
    /\ pending \in Pendings \cup {NoPending}
    /\ changedAt \in 0..MaxTime
    /\ now \in 0..MaxTime
    /\ staleClosed \in BOOLEAN
    /\ watchActive \in BOOLEAN
    /\ owed \in Nat /\ delivered \in Nat

(* The watch exists before the first observed transition; the session starts working. *)
Init ==
    /\ state = "working"
    /\ pending = NoPending
    /\ changedAt = 0
    /\ now = 0
    /\ steps = 0
    /\ seq = 0
    /\ staleClosed = FALSE
    /\ watchActive = TRUE
    /\ lastKey = <<"", 0>>
    /\ owed = 0
    /\ delivered = 0

(* One upsertSnapshotLocked or MarkSessionClosed commit (non-stale).     *)
(* A stale-closed session can reopen from a later node snapshot.           *)
Upsert(s, pa) ==
    /\ steps < MaxSteps
    /\ (state # "closed" \/ staleClosed)
    /\ (s \in Waiting) = (pa # NoPending)
    /\ LET changed      == state # s \/ (s \in Waiting /\ pa # pending)
           key          == Key(s, now, seq + 1)
           shouldDelete == s = "closed"
           fires        == watchActive /\ s \in WatchEvents /\ key # lastKey
       IN /\ changed
          /\ steps' = steps + 1
          /\ seq' = seq + 1
          /\ state' = s
          /\ pending' = pa
          /\ changedAt' = now
          /\ staleClosed' = FALSE
          /\ owed' = IF watchActive /\ s \in WatchEvents THEN owed + 1 ELSE owed
          /\ delivered' = IF fires THEN delivered + 1 ELSE delivered
          /\ watchActive' = IF shouldDelete \/ (fires /\ Once) THEN FALSE ELSE watchActive
          /\ lastKey' = IF fires /\ ~(shouldDelete \/ Once) THEN key ELSE lastKey
    /\ UNCHANGED now

(* SweepStaleSessions closes with CloseReason = stale_timeout: fires if    *)
(* "closed" is watched, but preserves non-Once watches across reconnect.   *)
StaleClose ==
    /\ steps < MaxSteps
    /\ state # "closed"
    /\ LET key   == Key("closed", now, seq + 1)
           fires == watchActive /\ "closed" \in WatchEvents /\ key # lastKey
       IN /\ steps' = steps + 1
          /\ seq' = seq + 1
          /\ state' = "closed"
          /\ pending' = NoPending
          /\ changedAt' = now
          /\ staleClosed' = TRUE
          /\ owed' = IF watchActive /\ "closed" \in WatchEvents THEN owed + 1 ELSE owed
          /\ delivered' = IF fires THEN delivered + 1 ELSE delivered
          /\ watchActive' = IF fires /\ Once THEN FALSE ELSE watchActive
          /\ lastKey' = IF fires /\ ~Once THEN key ELSE lastKey
    /\ UNCHANGED now

(* AddSessionNote by a non-assistant author dispatches a "note" pseudo-    *)
(* transition using its note_update event ID.                              *)
Note ==
    /\ steps < MaxSteps
    /\ state # "closed"
    /\ LET key   == Key("note", now, seq + 1)
           fires == watchActive /\ "note" \in WatchEvents /\ key # lastKey
       IN /\ steps' = steps + 1
          /\ seq' = seq + 1
          /\ owed' = IF watchActive /\ "note" \in WatchEvents THEN owed + 1 ELSE owed
          /\ delivered' = IF fires THEN delivered + 1 ELSE delivered
          /\ watchActive' = IF fires /\ Once THEN FALSE ELSE watchActive
          /\ lastKey' = IF fires /\ ~Once THEN key ELSE lastKey
    /\ UNCHANGED <<state, pending, changedAt, staleClosed, now>>

Tick ==
    /\ now < MaxTime
    /\ now' = now + 1
    /\ UNCHANGED <<state, pending, changedAt, steps, seq, staleClosed, watchActive, lastKey, owed, delivered>>

Next ==
    \/ \E s \in States, pa \in Pendings \cup {NoPending} : Upsert(s, pa)
    \/ StaleClose
    \/ Note
    \/ Tick

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Safety: the watch reports every transition it subscribed to. *)
NoLostNotification == delivered = owed

(* Safety: a Once watch fires at most once. *)
OnceFiresAtMostOnce == Once => delivered <= 1

(* Safety: a non-stale close deletes the watch even if "closed" is not watched. *)
NothingAfterClose == (state = "closed" /\ ~staleClosed) => ~watchActive
=============================================================================
