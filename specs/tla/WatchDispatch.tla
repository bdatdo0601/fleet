--------------------------- MODULE WatchDispatch ---------------------------
(***************************************************************************)
(* Persistent session watches: one watch on one target session.            *)
(*                                                                         *)
(* Code mapped:                                                            *)
(*   stateChanged + state_changed_at ... internal/agents/sessions.go       *)
(*   nowISO is truncated to seconds .... internal/agents/sessions.go       *)
(*   dispatchWatchesLocked ............. internal/agents/watch.go          *)
(*     current: notifyKey = sid|new_state|e<session_events id>             *)
(*     pre-fix (66d6d1d): sid|new_state|changed_at                         *)
(*     skip if key == last_notified_key ............. watch.go             *)
(*     delete on Once or closed, else store key ..... watch.go             *)
(*   default events (no "working") ..... internal/agents/watch.go          *)
(*                                                                         *)
(* `owed` counts the transitions the watch must report: each committed     *)
(* state change into a watched state while the watch exists. `delivered`   *)
(* counts watch triggers that dispatchWatchesLocked returns.               *)
(*                                                                         *)
(* Knob (TRUE = current code, FALSE = pre-fix):                            *)
(*   UniqueKey: notifyKey carries the session_events row id written in the *)
(*              same transaction, instead of a 1-second timestamp.         *)
(***************************************************************************)
EXTENDS Naturals

CONSTANTS
    MaxSteps,     \* bound on hub upserts for the session
    MaxTime,      \* bound on the wall clock, in seconds
    WatchEvents,  \* the watch's event set
    Once,         \* watch.Once
    Pendings,     \* distinct pending-action payloads (permission prompts)
    UniqueKey     \* fix knob

States  == {"working", "waiting_permission", "waiting_question", "idle", "closed"}
Waiting == {"waiting_permission", "waiting_question"}
NoPending == "none"

VARIABLES
    state, pending, changedAt, now, steps, seq,
    watchActive, lastKey, owed, delivered

vars == <<state, pending, changedAt, now, steps, seq, watchActive, lastKey, owed, delivered>>

Key(s, t, n) == IF UniqueKey THEN <<s, n>> ELSE <<s, t>>

TypeOK ==
    /\ state \in States
    /\ pending \in Pendings \cup {NoPending}
    /\ changedAt \in 0..MaxTime
    /\ now \in 0..MaxTime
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
    /\ watchActive = TRUE
    /\ lastKey = <<"", 0>>
    /\ owed = 0
    /\ delivered = 0

(* One upsertSnapshotLocked commit with new state s and pending payload pa. *)
Upsert(s, pa) ==
    /\ steps < MaxSteps
    /\ state # "closed"
    /\ (s \in Waiting) = (pa # NoPending)
    /\ LET changed == state # s \/ (s \in Waiting /\ pa # pending)
           key     == Key(s, now, seq + 1)
           fires   == watchActive /\ s \in WatchEvents /\ key # lastKey
       IN /\ changed
          /\ steps' = steps + 1
          /\ seq' = seq + 1
          /\ state' = s
          /\ pending' = pa
          /\ changedAt' = now
          /\ owed' = IF watchActive /\ s \in WatchEvents THEN owed + 1 ELSE owed
          /\ delivered' = IF fires THEN delivered + 1 ELSE delivered
          /\ watchActive' = IF fires /\ (Once \/ s = "closed") THEN FALSE ELSE watchActive
          /\ lastKey' = IF fires /\ ~(Once \/ s = "closed") THEN key ELSE lastKey
    /\ UNCHANGED now

Tick ==
    /\ now < MaxTime
    /\ now' = now + 1
    /\ UNCHANGED <<state, pending, changedAt, steps, seq, watchActive, lastKey, owed, delivered>>

Next ==
    \/ \E s \in States, pa \in Pendings \cup {NoPending} : Upsert(s, pa)
    \/ Tick

Spec == Init /\ [][Next]_vars

-----------------------------------------------------------------------------
(* Safety: the watch reports every transition it subscribed to. *)
NoLostNotification == delivered = owed

(* Safety: a Once watch fires at most once. *)
OnceFiresAtMostOnce == Once => delivered <= 1

(* Safety: a fired watch on "closed" is removed, so nothing fires after close. *)
NothingAfterClose == state = "closed" /\ "closed" \in WatchEvents => ~watchActive
=============================================================================
